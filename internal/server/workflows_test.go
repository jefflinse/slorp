package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/claude"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/integrations"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/testdb"
	"github.com/jefflinse/slorp/internal/workflow"
)

// opener starts sessions of agent as its launcher does, each open at once
// as a run of Slorp's own.
type opener struct {
	h     *hub.Hub
	agent string
	mu    sync.Mutex
	n     int
	// first is the id of the message each session was started with.
	first map[string]string
	// launches are what each session was started with, in order.
	launches []hub.Launch
	resume   func(context.Context, string, string, string) error
}

func (l *opener) Start(ctx context.Context, s hub.Launch) (string, error) {
	l.mu.Lock()
	l.n++
	id := fmt.Sprintf("ses_%d", l.n)
	l.first[id] = s.Message
	l.launches = append(l.launches, s)
	l.mu.Unlock()
	hub.ReportLaunchJob(ctx, id, "job_"+id)
	return id, l.h.OpenManaged(l.agent, id, "job_"+id, "token_"+id, func(h *hub.Session) { h.Cwd, h.Status = s.Dir, hub.Working })
}

func (l *opener) Resume(ctx context.Context, id, dir, prompt string) error {
	if l.resume == nil {
		return errors.New("unexpected reopen")
	}
	return l.resume(ctx, id, dir, prompt)
}

func (l *opener) Stop(_ context.Context, job string) error {
	l.h.CloseManaged("token_" + strings.TrimPrefix(job, "job_"))
	return nil
}

type runFixture struct {
	t       *testing.T
	h       *hub.Hub
	k       *kb.Store
	e       *workflow.Engine
	oc      *opener
	handler http.Handler
	dir     string
	id      map[string]string
	turns   int
}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	return newRunFixtureOn(t, kb.Profile{Name: "OpenCode", Engine: kb.EngineOpenCode})
}

// newRunFixtureOn is newRunFixture with both of the loop's nodes on profile,
// of OpenCode or Codex, kept as "oc".
func newRunFixtureOn(t *testing.T, profile kb.Profile) *runFixture {
	t.Helper()
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	h.SetPlugin("codex", hub.Plugin{Installed: true, Enabled: true, Running: true})
	f := &runFixture{t: t, h: h, k: k, oc: &opener{h: h, agent: profile.Engine, first: map[string]string{}}, dir: t.TempDir(), id: map[string]string{}}
	must := func(name, id string, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		f.id[name] = id
	}
	id, err := k.AddProfile(profile)
	must("oc", id, err)
	id, err = k.AddPhrase(kb.Phrase{Name: "changes_required", Text: "CHANGES REQUIRED"})
	must("changes", id, err)
	id, err = k.AddHandoff(kb.Handoff{Name: "Review", Text: "Review: {{response}}\nEnd with {{phrases.changes_required}}."})
	must("review", id, err)
	id, err = k.AddHandoff(kb.Handoff{Name: "Fix", Text: "Fix: {{response}}"})
	must("fix", id, err)
	id, err = k.AddWorkflow(kb.Workflow{Name: "Loop", Entry: "impl",
		Nodes: []kb.Node{{ID: "impl", Label: "Implementer", Profile: f.id["oc"]}, {ID: "rev", Label: "Reviewer", Profile: f.id["oc"]}},
		Edges: []kb.Edge{
			{ID: "go", From: "impl", To: "rev", Handoff: f.id["review"], Limit: 3, Then: kb.ThenAsk},
			{ID: "back", From: "rev", To: "impl", Handoff: f.id["fix"], When: f.id["changes"], Limit: 1, Then: kb.ThenAsk},
		}})
	must("loop", id, err)

	starter := NewStarter(h, k, map[string]Launcher{profile.Engine: f.oc}, "127.0.0.1:4747")
	history := map[string]History{profile.Engine: {Reply: func(context.Context, string, string) (string, error) {
		return "", errors.New("the record is gone")
	}}}
	nodes := NewRunSessions(starter, history)
	f.e, err = workflow.Open(workflow.Parts{Hub: h, Knowledge: h, Store: st, Starter: nodes, Reader: nodes, Stopper: nodes, Checker: nodes})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.e.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	f.handler = WithRuns(starter, f.e, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, history, nil, nil, nil, nil, nil, Page(nil, ""))
	return f
}

func (f *runFixture) do(method, path, body string) (int, string) {
	f.t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	f.handler.ServeHTTP(w, req)
	f.e.Settle()
	return w.Code, strings.TrimSpace(w.Body.String())
}

func (f *runFixture) run(id string) workflow.Run {
	f.t.Helper()
	code, body := f.do("GET", "/api/runs/"+id, "")
	var r workflow.Run
	if code != http.StatusOK || json.Unmarshal([]byte(body), &r) != nil {
		f.t.Fatalf("GET the run = %d %s", code, body)
	}
	return r
}

// begin starts the loop and returns its id.
func (f *runFixture) begin() string {
	f.t.Helper()
	code, body := f.do("POST", "/api/runs", `{"workflow":"`+f.id["loop"]+`","dir":"`+f.dir+`","input":"the task"}`)
	var out struct{ ID string }
	if code != http.StatusAccepted || json.Unmarshal([]byte(body), &out) != nil || out.ID == "" {
		f.t.Fatalf("POST /api/runs = %d %s, want 202 with an id", code, body)
	}
	return out.ID
}

// end has a node's session take what was sent to it and end the turn it
// began: one that took the replies claimed or, with none, the message the
// session was started with.
func (f *runFixture) end(run, node, outcome, answer string) {
	f.t.Helper()
	session := f.run(run).Nodes[node].Session
	replies, _ := f.h.Claim(session)
	var took []string
	for _, r := range replies {
		f.h.Ack(r.ID, hub.Delivered)
		took = append(took, r.ID)
	}
	f.e.Settle()
	if len(took) == 0 {
		f.oc.mu.Lock()
		took = []string{f.oc.first[session]}
		f.oc.mu.Unlock()
	}
	f.turns++
	turn := fmt.Sprint(f.turns)
	f.h.Apply(f.oc.agent, session, func(s *hub.Session) {
		s.End(hub.Ended{Turn: turn, Replies: took, Answer: answer, Outcome: outcome, At: time.Now()})
		s.Status, s.LastReply = hub.Idle, hub.Tail(answer, hub.ReplyLimit)
	})
	f.e.Settle()
}

func TestStartingARunAnswersWithItsIDOrWhatKeepsItFromStarting(t *testing.T) {
	f := newRunFixture(t)
	for _, tt := range []struct{ name, body, want string }{
		{"a body that is not JSON", `{`, "bad request body"},
		{"no such workflow", `{"workflow":"nope","dir":"` + f.dir + `","input":"go"}`, `["There is no such workflow."]`},
		{"problems of the moment", `{"workflow":"` + f.id["loop"] + `","dir":"relative","effort":"nope","input":"go"}`,
			`["The directory must be an absolute path, or start with ~.","There is no such effort."]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if code, body := f.do("POST", "/api/runs", tt.body); code != http.StatusBadRequest || body != tt.want {
				t.Errorf("= %d %s, want 400 %s", code, body, tt.want)
			}
		})
	}
	id := f.begin()
	if r := f.run(id); r.State != workflow.Running || r.Nodes["impl"].State != workflow.Working || r.Nodes["impl"].Message.Text != "the task" {
		t.Errorf("the run begun is %s with its entry %s, want running with the input delivered", r.State, r.Nodes["impl"].State)
	}
	if code, _ := f.do("GET", "/api/runs/nope", ""); code != http.StatusNotFound {
		t.Errorf("GET an unknown run = %d, want 404", code)
	}
}

func TestAnsweringWhatARunHolds(t *testing.T) {
	f := newRunFixture(t)
	id := f.begin()
	f.end(id, "impl", hub.EndAnswered, "Built it.")
	f.end(id, "rev", hub.EndAnswered, "Not sure.")
	held := f.run(id).Held
	if len(held) != 1 || held[0].Kind != workflow.HeldPhrase || held[0].Turn.Response != "Not sure." {
		t.Fatalf("held %+v, want a phrase with the response whole", held)
	}
	h := "/api/runs/" + id + "/held/" + held[0].ID
	for _, tt := range []struct {
		name, path, body string
		code             int
	}{
		{"an unknown run", "/api/runs/nope/held/" + held[0].ID, `{"do":"drop"}`, 404},
		{"an unknown thing held", "/api/runs/" + id + "/held/nope", `{"do":"drop"}`, 404},
		{"a body that is not JSON", h, `{`, 400},
		{"something else to do", h, `{"do":"keep"}`, 400},
		{"a phrase sent", h, `{"do":"send","text":"go"}`, 400},
		{"a phrase that was not asked for", h, `{"do":"phrase","phrase":"nope"}`, 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if code, body := f.do("POST", tt.path, tt.body); code != tt.code {
				t.Errorf("= %d %s, want %d", code, body, tt.code)
			}
		})
	}
	if code, body := f.do("POST", h, `{"do":"phrase","phrase":"`+f.id["changes"]+`"}`); code != http.StatusNoContent {
		t.Fatalf("choosing the phrase = %d %s", code, body)
	}
	if n := f.run(id).Nodes["impl"]; n.State != workflow.Sending || n.Message.Text != "Fix: Not sure." {
		t.Errorf("the implementer is %s with %q, want the fix sent", n.State, n.Message.Text)
	}
	f.end(id, "impl", hub.EndAnswered, "Built it again.")
	f.end(id, "rev", hub.EndAnswered, "CHANGES REQUIRED")
	held = f.run(id).Held
	if len(held) != 1 || held[0].Kind != workflow.HeldLimit {
		t.Fatalf("held %+v, want the edge at its limit", held)
	}
	h = "/api/runs/" + id + "/held/" + held[0].ID
	if code, body := f.do("POST", h, `{"do":"send","text":"  "}`); code != http.StatusBadRequest || body != "there is nothing to send" {
		t.Errorf("sending nothing = %d %s, want 400 with why", code, body)
	}
	if code, body := f.do("POST", h, `{"do":"drop"}`); code != http.StatusNoContent {
		t.Fatalf("dropping = %d %s", code, body)
	}
	if r := f.run(id); r.State != workflow.Finished {
		t.Errorf("the run is %s once the last thing it held was dropped, want finished", r.State)
	}
	if code, _ := f.do("POST", h, `{"do":"drop"}`); code != http.StatusNotFound {
		t.Errorf("dropping again = %d, want 404", code)
	}
}

func TestUsingTheLatestResponseByRoute(t *testing.T) {
	f := newRunFixture(t)
	id := f.begin()
	latest := "/api/runs/" + id + "/nodes/impl/latest"
	if code, _ := f.do("POST", "/api/runs/nope/nodes/impl/latest", ""); code != http.StatusNotFound {
		t.Errorf("on an unknown run = %d, want 404", code)
	}
	if code, _ := f.do("POST", "/api/runs/"+id+"/nodes/nope/latest", ""); code != http.StatusNotFound {
		t.Errorf("on an unknown node = %d, want 404", code)
	}
	if code, body := f.do("POST", latest, ""); code != http.StatusBadRequest || body != "Use Latest Response is not offered on that node" {
		t.Errorf("on a node that is not stuck = %d %s, want 400 with why", code, body)
	}
	f.end(id, "impl", hub.EndInterrupted, strings.Repeat("x", hub.ReplyLimit+1))
	if code, body := f.do("POST", latest, ""); code != http.StatusBadGateway || !strings.Contains(body, "the record is gone") {
		t.Errorf("with what it said cut and unreadable = %d %s, want 502 with why", code, body)
	}
	f.h.Apply("opencode", f.run(id).Nodes["impl"].Session, func(s *hub.Session) { s.LastReply = "Done by hand." })
	if code, body := f.do("POST", latest, ""); code != http.StatusNoContent {
		t.Fatalf("= %d %s", code, body)
	}
	if n := f.run(id).Nodes["rev"]; n.State != workflow.Working || n.Message.Text != "Review: Done by hand.\nEnd with CHANGES REQUIRED." {
		t.Errorf("the reviewer is %s with %q, want it given what the implementer last said", n.State, n.Message.Text)
	}
}

func TestStoppingARunByRoute(t *testing.T) {
	f := newRunFixture(t)
	id := f.begin()
	if code, _ := f.do("POST", "/api/runs/nope/stop", ""); code != http.StatusNotFound {
		t.Errorf("an unknown run = %d, want 404", code)
	}
	if code, body := f.do("POST", "/api/runs/"+id+"/stop", ""); code != http.StatusNoContent {
		t.Fatalf("= %d %s", code, body)
	}
	if r := f.run(id); r.State != workflow.Stopped || slices.ContainsFunc(f.h.Sessions(), func(s hub.Session) bool { return s.ID == r.Nodes["impl"].Session }) {
		t.Errorf("the run is %s, want it stopped with its working session stopped", r.State)
	}
	if code, body := f.do("POST", "/api/runs/"+id+"/stop", ""); code != http.StatusBadRequest || body != "the run has ended" {
		t.Errorf("stopping it again = %d %s, want 400 with why", code, body)
	}
}

func TestTheSnapshotCarriesRunsWithoutTheirText(t *testing.T) {
	f := newRunFixture(t)
	older := f.begin()
	f.end(older, "impl", hub.EndAnswered, "secret work")
	f.end(older, "rev", hub.EndAnswered, "secret doubt")
	newer := f.begin()
	code, body := f.do("GET", "/api/sessions", "")
	var got struct {
		Runs  []workflow.Run `json:"runs"`
		Items []hub.Item     `json:"items"`
	}
	var raw struct{ Runs json.RawMessage }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || json.Unmarshal([]byte(body), &raw) != nil {
		t.Fatalf("= %d %s", code, body)
	}
	if len(got.Runs) != 2 || got.Runs[0].ID != newer || got.Runs[1].ID != older {
		t.Fatalf("runs %+v, want both, the latest first", got.Runs)
	}
	if text := string(raw.Runs); strings.Contains(text, "secret") || strings.Contains(text, "the task") {
		t.Errorf("the runs in the snapshot carry text: %s", text)
	}
	if r := got.Runs[1]; len(r.Held) != 1 || r.Held[0].Kind != workflow.HeldPhrase || r.Nodes["rev"].State != workflow.Resting {
		t.Errorf("the run in brief is %+v, want what it holds and where its nodes stand", r)
	}
	if !slices.ContainsFunc(got.Items, func(it hub.Item) bool {
		return it.Kind == hub.KindHandoff && it.Run == older && it.Held == got.Runs[1].Held[0].ID
	}) {
		t.Errorf("items %+v, want what the run holds", got.Items)
	}
	plain := New(f.h, f.k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil, nil, nil, nil, nil, nil, nil, Page(nil, ""))
	w := httptest.NewRecorder()
	plain.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/api/sessions", nil))
	if !strings.Contains(w.Body.String(), `"runs":[]`) {
		t.Error("a server that follows no runs does not say runs is empty")
	}
}

func TestARunKeepsItsDirectoryAsAnAbsolutePath(t *testing.T) {
	f := newRunFixture(t)
	code, body := f.do("POST", "/api/runs", `{"workflow":"`+f.id["loop"]+`","dir":" `+f.dir+`/./ ","input":"the task"}`)
	var out struct{ ID string }
	if code != http.StatusAccepted || json.Unmarshal([]byte(body), &out) != nil || out.ID == "" {
		t.Fatalf("POST /api/runs = %d %s, want 202 with an id", code, body)
	}
	if got := f.run(out.ID).Dir; got != f.dir {
		t.Errorf("the run's directory = %q, want %q", got, f.dir)
	}
}

func TestRoutingWhatHasNowhereToGo(t *testing.T) {
	f := newRunFixture(t)
	flow, err := f.k.AddWorkflow(kb.Workflow{Name: "Ends", Entry: "impl",
		Nodes: []kb.Node{{ID: "impl", Label: "Implementer", Profile: f.id["oc"]}, {ID: "rev", Label: "Reviewer", Profile: f.id["oc"]}, {ID: "ok", Label: "Approved", End: kb.EndSuccess}},
		Edges: []kb.Edge{
			{ID: "go", From: "impl", To: "rev", Handoff: f.id["fix"], Limit: 1, Then: kb.ThenAsk},
			{ID: "fin", From: "rev", To: "ok", Handoff: f.id["fix"], When: f.id["changes"]},
		}})
	if err != nil {
		t.Fatal(err)
	}
	code, body := f.do("POST", "/api/runs", `{"workflow":"`+flow+`","dir":"`+f.dir+`","input":"the task"}`)
	var out struct{ ID string }
	if code != http.StatusAccepted || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("POST /api/runs = %d %s", code, body)
	}
	id := out.ID
	f.end(id, "impl", hub.EndAnswered, "Built it.")
	f.end(id, "rev", hub.EndAnswered, "All good.")
	held := f.run(id).Held
	if len(held) != 1 || held[0].Kind != workflow.HeldNowhere || held[0].Node != "rev" {
		t.Fatalf("held %+v, want the reviewer's response with nowhere to go", held)
	}
	h := "/api/runs/" + id + "/held/" + held[0].ID
	for _, tt := range []struct{ name, body, want string }{
		{"something else to do", `{"do":"keep"}`, `do is "send", "drop", "phrase" or "route"`},
		{"neither an edge nor an end", `{"do":"route"}`, "a response is routed along an edge or to an end, one or the other"},
		{"an edge out of another node", `{"do":"route","edge":"go"}`, "that edge is not out of the node"},
		{"a node that is not an end", `{"do":"route","end":"impl"}`, "that node is not an end"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if code, body := f.do("POST", h, tt.body); code != http.StatusBadRequest || body != tt.want {
				t.Errorf("= %d %s, want 400 %s", code, body, tt.want)
			}
		})
	}
	if code, body := f.do("POST", "/api/runs/"+id+"/held/nope", `{"do":"route","end":"ok"}`); code != http.StatusNotFound {
		t.Errorf("routing what is not held = %d %s, want 404", code, body)
	}
	if code, body := f.do("POST", h, `{"do":"route","edge":"fin"}`); code != http.StatusNoContent {
		t.Fatalf("routing along the edge to the end = %d %s", code, body)
	}
	r := f.run(id)
	if r.State != workflow.Finished || r.Outcome != workflow.OutcomeSuccess || r.End != "ok" || len(r.Reached) != 1 || r.Reached[0].Text != "Fix: All good." || r.Reached[0].Edge != "fin" {
		t.Errorf("the run is %s, %q at %q, having reached %+v", r.State, r.Outcome, r.End, r.Reached)
	}
	_, body = f.do("GET", "/api/sessions", "")
	var raw struct{ Runs json.RawMessage }
	if err := json.Unmarshal([]byte(body), &raw); err != nil || strings.Contains(string(raw.Runs), "All good.") || !strings.Contains(string(raw.Runs), `"outcome":"success"`) {
		t.Errorf("the runs in the snapshot are %s, want the outcome without the result", raw.Runs)
	}
}

func TestReturningHandoffReopensTheSameLaneSession(t *testing.T) {
	for _, engine := range []string{kb.EngineClaude, kb.EngineCodex, kb.EngineOpenCode} {
		t.Run(engine, func(t *testing.T) {
			f := newRunFixtureOn(t, kb.Profile{Name: "Builder", Engine: engine})
			f.h.SetPlugin("claude", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"})
			w := f.k.Knowledge().Workflows[0]
			w.Lanes = []kb.Lane{{ID: "builder", Name: "Builder", Profile: f.id["oc"]}}
			w.Nodes[0].Profile, w.Nodes[0].Lane = "", "builder"
			w.Nodes = append(w.Nodes, kb.Node{ID: "fix", Lane: "builder", Label: "Address feedback"})
			w.Edges[1].To = "fix"
			w.Edges = append(w.Edges, kb.Edge{ID: "again", From: "fix", To: "rev", Handoff: f.id["review"], Limit: 1, Then: kb.ThenAsk})
			if err := f.k.ReplaceWorkflow(w.ID, w); err != nil {
				t.Fatal(err)
			}
			id := f.begin()
			original := f.run(id).Nodes["impl"].Session
			f.end(id, "impl", hub.EndAnswered, "Built it.")
			f.h.CloseManaged("token_" + original)
			reopens := 0
			f.oc.resume = func(ctx context.Context, session, dir, prompt string) error {
				reopens++
				if session != original || dir != f.dir || prompt != "" {
					return fmt.Errorf("unexpected resume of %q in %q with %q", session, dir, prompt)
				}
				if sandbox, approvals := hub.CodexPermissions(ctx); engine == kb.EngineCodex && (sandbox != "" || approvals != kb.CodexAutoReview) {
					return fmt.Errorf("unexpected permissions %q, %q", sandbox, approvals)
				}
				return f.h.OpenManaged(engine, session, "reopened-job", "reopened-token", nil)
			}
			f.end(id, "rev", hub.EndAnswered, "Needs a fix.\nCHANGES REQUIRED")
			r := f.run(id)
			n := r.Nodes["fix"]
			if len(r.Held) != 0 || reopens != 1 || n.Session != original || n.Job != "reopened-job" || n.State != workflow.Sending {
				t.Fatalf("reopens %d, held %+v, fix node %+v", reopens, r.Held, n)
			}
			replies, err := f.h.Claim(original)
			if err != nil || len(replies) != 1 || replies[0].ID != n.Message.ID || replies[0].FromRun != id || replies[0].Text != "Fix: Needs a fix.\nCHANGES REQUIRED" {
				t.Fatalf("reopened session received %+v, %v", replies, err)
			}
			f.h.Ack(replies[0].ID, hub.Delivered)
			f.h.Apply(engine, original, func(s *hub.Session) {
				s.End(hub.Ended{Turn: "fixed", Replies: []string{replies[0].ID}, Answer: "Fixed.", Outcome: hub.EndAnswered, At: time.Now()})
			})
			f.e.Settle()
			if after := f.run(id); after.Nodes["fix"].Entered != 1 || after.Nodes["rev"].Message.Text != "Review: Fixed.\nEnd with CHANGES REQUIRED." {
				t.Fatalf("workflow did not follow the reopened turn: %+v", after.Nodes)
			}
		})
	}
}

func TestStopWhileSessionIsReopeningDoesNotSendTheHandoff(t *testing.T) {
	f := newRunFixture(t)
	id := f.begin()
	session := f.run(id).Nodes["impl"].Session
	f.end(id, "impl", hub.EndAnswered, "Built it.")
	f.h.CloseManaged("token_" + session)
	reopening := make(chan struct{})
	f.oc.resume = func(context.Context, string, string, string) error {
		close(reopening)
		// The command has returned, but the roster has yet to list it.
		return nil
	}
	reviewer := f.run(id).Nodes["rev"]
	f.h.Apply(f.oc.agent, reviewer.Session, func(s *hub.Session) {
		s.End(hub.Ended{Turn: "reviewed", Replies: []string{reviewer.Message.ID}, Answer: "CHANGES REQUIRED", Outcome: hub.EndAnswered, At: time.Now()})
	})
	select {
	case <-reopening:
	case <-time.After(3 * time.Second):
		t.Fatal("the workflow did not try to reopen the session")
	}
	if err := f.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	if err := f.h.OpenManaged(f.oc.agent, session, "late-job", "late-token", nil); err != nil {
		t.Fatal(err)
	}
	f.e.Settle()
	if replies, err := f.h.Claim(session); err != nil || len(replies) != 0 {
		t.Fatalf("sent after stop: %+v, %v", replies, err)
	}
}

func TestFailedWorkflowReopenKeepsThePendingHandoff(t *testing.T) {
	f := newRunFixture(t)
	id := f.begin()
	session := f.run(id).Nodes["impl"].Session
	f.end(id, "impl", hub.EndAnswered, "Built it.")
	f.h.CloseManaged("token_" + session)
	f.oc.resume = func(context.Context, string, string, string) error { return errors.New("conversation unavailable") }
	f.end(id, "rev", hub.EndAnswered, "CHANGES REQUIRED")
	r := f.run(id)
	if len(r.Held) != 1 || r.Held[0].Kind != workflow.HeldFailed || r.Held[0].Text != "Fix: CHANGES REQUIRED" || !strings.Contains(r.Held[0].Why, "conversation unavailable") {
		t.Fatalf("held %+v", r.Held)
	}
}

func TestNewWorkflowSessionsDefaultToNativeAutoPermissions(t *testing.T) {
	for _, tt := range []struct{ engine, mode, approvals string }{
		{kb.EngineClaude, kb.PermissionAuto, ""},
		{kb.EngineCodex, "", kb.CodexAutoReview},
		{kb.EngineOpenCode, "", ""},
	} {
		t.Run(tt.engine, func(t *testing.T) {
			f := newRunFixtureOn(t, kb.Profile{Name: "Builder", Engine: tt.engine})
			f.h.SetPlugin("claude", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"})
			r := f.run(f.begin())
			if len(r.Profiles) != 1 || r.Profiles[0].PermissionMode != tt.mode || r.Profiles[0].CodexApprovals != tt.approvals {
				t.Fatalf("run profiles = %+v", r.Profiles)
			}
			f.oc.mu.Lock()
			defer f.oc.mu.Unlock()
			if len(f.oc.launches) != 1 {
				t.Fatalf("launches = %d, want 1", len(f.oc.launches))
			}
			l := f.oc.launches[0]
			if l.PermissionMode != tt.mode || l.CodexApprovals != tt.approvals || l.CodexSandbox != "" {
				t.Errorf("launched mode %q, approvals %q, sandbox %q", l.PermissionMode, l.CodexApprovals, l.CodexSandbox)
			}
			for _, p := range f.k.Knowledge().Profiles {
				if p.ID == f.id["oc"] && (p.PermissionMode != "" || p.CodexApprovals != "") {
					t.Errorf("starting a run changed the saved profile: %+v", p)
				}
			}
		})
	}
}

// A run's node starts its session with the sandbox and approvals its profile
// had when the run began, whatever the profile says by the time the node
// starts.
func TestARunsNodeStartsWithThePermissionsItsProfileHadWhenTheRunBegan(t *testing.T) {
	f := newRunFixtureOn(t, kb.Profile{Name: "Codex", Engine: kb.EngineCodex, CodexSandbox: kb.CodexWorkspaceWrite, CodexApprovals: kb.CodexNever})
	id := f.begin()
	if err := f.k.EditProfile(f.id["oc"], func(p *kb.Profile) error {
		p.CodexSandbox, p.CodexApprovals = kb.CodexReadOnly, kb.CodexAsk
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.end(id, "impl", hub.EndAnswered, "Built it.")
	if n := f.run(id).Nodes["rev"]; n.Session == "" {
		t.Fatalf("the reviewer did not start: %+v", n)
	}
	f.oc.mu.Lock()
	defer f.oc.mu.Unlock()
	if len(f.oc.launches) != 2 {
		t.Fatalf("started %d sessions, want the implementer's and the reviewer's", len(f.oc.launches))
	}
	for i, l := range f.oc.launches {
		if l.CodexSandbox != kb.CodexWorkspaceWrite || l.CodexApprovals != kb.CodexNever || l.PermissionMode != "" {
			t.Errorf("session %d started with sandbox %q, approvals %q and mode %q; want the profile's as the run began", i+1, l.CodexSandbox, l.CodexApprovals, l.PermissionMode)
		}
	}
}

// mine opens the session "mine" by hand, as OpenCode's launcher and bridge
// would one the user started, done with a turn that answered reply.
func (f *runFixture) mine(reply string) string {
	f.t.Helper()
	if err := f.h.OpenManaged("opencode", "mine", "job_mine", "token_mine", nil); err != nil {
		f.t.Fatal(err)
	}
	f.h.Apply("opencode", "mine", func(s *hub.Session) {
		s.Cwd, s.Status, s.PluginVersion, s.LastPrompt, s.LastReply = f.dir, hub.Idle, "0.9.0", "What I asked", reply
	})
	return "mine"
}

func TestBeginningARunFromASessionByRoute(t *testing.T) {
	f := newRunFixture(t)
	begin := func(from string) (int, string) {
		return f.do("POST", "/api/runs/from", `{"workflow":"`+f.id["loop"]+`","dir":"`+f.dir+`","from":`+from+`}`)
	}
	changed := "That node has changed since it was chosen."
	for _, tt := range []struct {
		name, from string
		code       int
		want       string
	}{
		{"a session that is not open", `{"node":"impl","session":"nope","label":"Implementer"}`, http.StatusBadRequest, `["The session is not open."]`},
		{"no session", `{"node":"impl","label":"Implementer"}`, http.StatusBadRequest, `["The session is not open."]`},
		{"no node", `{"session":"nope","label":"Implementer"}`, http.StatusConflict, changed},
		{"a node by another label", `{"node":"impl","session":"nope","label":"Builder"}`, http.StatusConflict, changed},
		{"no label", `{"node":"impl","session":"nope"}`, http.StatusBadRequest, "the node's label as it was chosen is required"},
		{"from nothing", `null`, http.StatusBadRequest, "a run from a session names the session and its node"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if code, body := begin(tt.from); code != tt.code || body != tt.want {
				t.Errorf("= %d %s, want %d %s", code, body, tt.code, tt.want)
			}
		})
	}
	if code, body := f.do("POST", "/api/runs", `{"workflow":"`+f.id["loop"]+`","dir":"`+f.dir+`","input":"the task","from":{"node":"impl","session":"nope","label":"Implementer"}}`); code != http.StatusBadRequest {
		t.Errorf("a run from a session asked of POST /api/runs = %d %s, want it refused", code, body)
	}
	if len(f.oc.launches) != 0 {
		t.Fatalf("started %d sessions for runs that were refused", len(f.oc.launches))
	}
	mine := f.mine("Built it.")
	code, body := begin(`{"node":"impl","session":"` + mine + `","label":"Implementer"}`)
	var out struct{ ID string }
	if code != http.StatusAccepted || json.Unmarshal([]byte(body), &out) != nil || out.ID == "" {
		t.Fatalf("= %d %s, want 202 with an id", code, body)
	}
	if code, body := begin(`{"node":"impl","session":"` + mine + `","label":"Implementer"}`); code != http.StatusBadRequest || body != `["The session is a node of a run that is running."]` {
		t.Errorf("begun again from the session = %d %s", code, body)
	}
	_, whole := f.do("GET", "/api/runs/"+out.ID, "")
	var raw struct {
		Nodes map[string]json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(whole), &raw); err != nil || !strings.Contains(string(raw.Nodes["impl"]), `"bound":true`) || strings.Contains(string(raw.Nodes["rev"]), `"bound"`) {
		t.Errorf("the run whole is %s, want its implementer alone bound", whole)
	}
	_, snapshot := f.do("GET", "/api/sessions", "")
	var brief struct{ Runs []json.RawMessage }
	if err := json.Unmarshal([]byte(snapshot), &brief); err != nil || len(brief.Runs) != 1 || !strings.Contains(string(brief.Runs[0]), `"bound":true`) {
		t.Errorf("the runs in the snapshot are %s, want the bound node said so", brief.Runs)
	}
	r := f.run(out.ID)
	if r.Nodes["rev"].Message.Text != "Review: Built it.\nEnd with CHANGES REQUIRED." || r.Nodes["impl"].Session != mine {
		t.Errorf("the reviewer was sent %q", r.Nodes["rev"].Message.Text)
	}
	f.end(out.ID, "rev", hub.EndAnswered, "Wrong.\nCHANGES REQUIRED")
	fix, _ := f.h.Claim(mine)
	for _, reply := range fix {
		f.h.Ack(reply.ID, hub.Delivered)
	}
	f.h.Apply("opencode", mine, func(s *hub.Session) {
		s.Status, s.PromptAt, s.LastPrompt = hub.Working, time.Now(), "Fix: Wrong.\nCHANGES REQUIRED"
	})
	f.e.Settle()
	if n := f.run(out.ID).Nodes["impl"]; n.State != workflow.Sending && n.State != workflow.Working || n.Message.Text != "Fix: Wrong.\nCHANGES REQUIRED" {
		t.Fatalf("the implementer is %s with %q, want the fix sent to the session", n.State, n.Message.Text)
	}
	if code, body := f.do("POST", "/api/runs/"+out.ID+"/stop", ""); code != http.StatusNoContent {
		t.Fatalf("stopping = %d %s", code, body)
	}
	if slices.ContainsFunc(f.h.Sessions(), func(s hub.Session) bool { return s.ID == mine }) {
		t.Error("the bound session the fix reached is still open once the run stopped")
	}
}

func TestAnEndHeardBeforeItsSessionIsListedIsFiledOnceItIsListed(t *testing.T) {
	dir := t.TempDir()
	l := &reporter{job: "j1"}
	s, h, _ := newStarter(t, map[string]Launcher{"claude": l}, "")
	h.Rostered("claude")
	srv := httptest.NewServer(Handler(s, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil, nil, nil, nil, nil, nil, Page(nil, "")))
	t.Cleanup(srv.Close)
	told := func(body string) {
		t.Helper()
		res, err := srv.Client().Post(srv.URL+"/api/bridge/event", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if _, _, err := s.Start(context.Background(), StartRequest{Dir: dir, Prompt: "do it", Message: "m1"}); err != nil {
		t.Fatal(err)
	}
	told(`{"sessionId":"s1","type":"turn.start","text":"do it","turnId":"t1"}`)
	told(`{"sessionId":"s1","type":"turn.complete","text":"done","turnId":"t1","reason":"answer"}`)
	h.SetRoster("claude", []hub.Session{{ID: "s1", Agent: "claude", Cwd: dir, Job: "j1", Kind: "background", Status: hub.Working}})
	ends := h.Ends("s1")
	if len(ends) != 1 || !slices.Equal(ends[0].Replies, []string{"m1"}) {
		t.Errorf("once listed, the session's first turn ended as %+v, want its end filed naming the first message", ends)
	}
}

func TestWhichSessionsTellHowTheirTurnsEnd(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	n := NewRunSessions(NewStarter(h, k, nil, "127.0.0.1:4747"), nil)
	told := []hub.Ended{{Turn: "t1", Outcome: hub.EndAnswered}}
	for _, tt := range []struct {
		name   string
		plugin hub.Plugin
		s      hub.Session
		want   string
	}{
		{"Claude Code whose bridge has said nothing, the plugin installed since", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"}, hub.Session{Agent: "claude", CanReply: true}, endsUnseen},
		{"Claude Code whose bridge is too old, the plugin updated since", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"}, hub.Session{Agent: "claude", PluginVersion: "0.1.7"}, endsTooOld},
		{"Claude Code by its bridge's version, the plugin turned off since", hub.Plugin{Installed: true, Version: "0.1.8"}, hub.Session{Agent: "claude", PluginVersion: "0.1.8"}, ""},
		{"Claude Code by an end its bridge told", hub.Plugin{}, hub.Session{Agent: "claude", Ends: told}, ""},
		{"OpenCode by the session's own plugin", hub.Plugin{}, hub.Session{Agent: "opencode", PluginVersion: "0.9.0"}, ""},
		{"OpenCode with an old plugin", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"}, hub.Session{Agent: "opencode", PluginVersion: "0.8.0"}, endsTooOld},
		{"OpenCode whose bridge gave no version", hub.Plugin{}, hub.Session{Agent: "opencode", CanReply: true, Ends: told}, endsTooOld},
		{"OpenCode with no bridge", hub.Plugin{}, hub.Session{Agent: "opencode"}, ""},
		{"Codex", hub.Plugin{}, hub.Session{Agent: "codex"}, ""},
		{"another agent", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"}, hub.Session{Agent: "other", PluginVersion: "9.9.9"}, endsTooOld},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h.SetPlugin("claude", tt.plugin)
			if got := n.UntoldEnds(tt.s); got != tt.want {
				t.Errorf("= %q, want %q", got, tt.want)
			}
		})
	}
}

func TestARunBegunFromAResponseABridgeCutReadsItWholeWhateverItsTailBeginsWith(t *testing.T) {
	f := newRunFixture(t)
	tail := "\n\n" + strings.Repeat("y", hub.ReplyLimit-2)
	at := time.Now().Add(-time.Minute).UnixMilli()
	body, _ := json.Marshal(map[string]any{"agent": "opencode", "sessionId": "mine", "cwd": f.dir, "pluginVersion": "0.9.0",
		"snapshot": map[string]any{"status": "idle", "promptAt": at, "lastPrompt": "What I asked", "lastReply": tail}})
	if code, out := f.do("POST", "/api/bridge/poll", string(body)); code != http.StatusOK {
		t.Fatalf("poll = %d %s", code, out)
	}
	code, out := f.do("POST", "/api/runs/from", `{"workflow":"`+f.id["loop"]+`","dir":"`+f.dir+`","from":{"node":"impl","session":"mine","label":"Implementer"}}`)
	var begun struct{ ID string }
	if code != http.StatusAccepted || json.Unmarshal([]byte(out), &begun) != nil {
		t.Fatalf("POST /api/runs/from = %d %s", code, out)
	}
	r := f.run(begun.ID)
	if len(r.Held) != 1 || r.Held[0].Kind != workflow.HeldCut || len(f.oc.launches) != 0 {
		t.Errorf("the run holds %+v and started %d sessions, want the response held as cut and nothing started", r.Held, len(f.oc.launches))
	}
}

func TestAWholeReplyIsFoundByTheEndOfItThatIsKeptWithoutItsSpace(t *testing.T) {
	said := "Begun.\n" + strings.Repeat("y", hub.ReplyLimit)
	history := map[string]History{"opencode": {Reply: func(_ context.Context, _, ends string) (string, error) {
		if !strings.HasSuffix(said, ends) {
			return "", nil
		}
		return said, nil
	}}}
	kept := strings.Repeat("y", hub.ReplyLimit-2) + "\n\n"
	if text, whole, why := wholeReply(context.Background(), history, hub.Session{ID: "mine", Agent: "opencode"}, kept); !whole || text != said {
		t.Errorf("= %d runes, %v, %q; want the whole reply", len([]rune(text)), whole, why)
	}
}

// unstoppable is an opener whose sessions cannot be stopped.
type unstoppable struct{ *opener }

func (unstoppable) Stop(context.Context, string) error { return errors.New("it would not stop") }

// forgetful is a launcher that does as it says before each start.
type forgetful struct {
	Launcher
	before func()
}

func (l forgetful) Start(ctx context.Context, s hub.Launch) (string, error) {
	l.before()
	return l.Launcher.Start(ctx, s)
}

func TestARunsSessionStartedAndNotFiledIsKeptWhileItIsStillOpen(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	for _, tt := range []struct {
		name     string
		launcher Launcher
		unknown  bool
	}{
		{"stopped", &opener{h: h, agent: "opencode", first: map[string]string{}}, false},
		{"still open", unstoppable{&opener{h: h, agent: "opencode", first: map[string]string{}}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			effort, err := k.Create("Gone by the time it is filed", "")
			if err != nil {
				t.Fatal(err)
			}
			launcher := forgetful{tt.launcher, func() { k.Delete(effort.ID) }}
			n := NewRunSessions(NewStarter(h, k, map[string]Launcher{"opencode": launcher}, "127.0.0.1:4747"), nil)
			id, _, err := n.Start(context.Background(), workflow.Act{Profile: kb.Profile{Engine: kb.EngineOpenCode}, Text: "go"}, t.TempDir(), effort.ID, false)
			if err == nil || id == "" {
				t.Fatalf("Start = %q, %v; want the id and an error", id, err)
			}
			if got := errors.Is(err, hub.ErrLifecycleUnknown); got != tt.unknown {
				t.Errorf("the error %q says how the session stands is not known: %v, want %v", err, got, tt.unknown)
			}
		})
	}
}

// stops is a launcher that remembers the jobs it was asked to stop, and
// answers each as unconfirmed.
type stops struct {
	*opener
	jobs []string
}

func (l *stops) Stop(_ context.Context, job string) error {
	l.jobs = append(l.jobs, job)
	return hub.ErrStopUnconfirmed
}

func TestARunsSessionIsStoppedByTheJobTheRunKeptWhateverIsListed(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	l := &stops{opener: &opener{h: h, agent: "opencode", first: map[string]string{}}}
	n := NewRunSessions(NewStarter(h, k, map[string]Launcher{"opencode": l}, "127.0.0.1:4747"), nil)
	if err := n.Stop(context.Background(), "opencode", "ses_unlisted", "J7"); err != nil {
		t.Errorf("stopping a session by its job = %v, want it taken to be stopped", err)
	}
	if err := n.Stop(context.Background(), "opencode", "ses_unlisted", ""); err == nil {
		t.Error("a session with no job kept and none listed was taken to be stopped")
	}
	if !slices.Equal(l.jobs, []string{"J7"}) {
		t.Errorf("stopped %q, want the job the run kept", l.jobs)
	}
}

func TestAProfilesSessionsStartOnTheAgentItsEngineNames(t *testing.T) {
	for _, engine := range []string{"", kb.EngineClaude, kb.EngineLocal, kb.EngineOpenCode, kb.EngineCodex} {
		in := ProfileRequest(kb.Profile{Engine: engine}, "/work", "", "", "go")
		if got := cmp.Or(in.Agent, claude.Agent); got != kb.AgentOf(engine) {
			t.Errorf("a %q profile starts on %q, and kb.AgentOf says %q", engine, got, kb.AgentOf(engine))
		}
	}
}

func TestAServerWithoutRunsFromASessionAnswersTheirRouteAsNotAllowed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/runs/{id}", func(http.ResponseWriter, *http.Request) {})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "http://127.0.0.1/api/runs/from", strings.NewReader("{}")))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("an older server's routes answer POST /api/runs/from with %d, want 405", w.Code)
	}
	f := newRunFixture(t)
	if code, body := f.do("POST", "/api/runs/from", `{}`); code == http.StatusMethodNotAllowed || code == http.StatusNotFound {
		t.Errorf("this server answers POST /api/runs/from with %d %s, want its own handler", code, body)
	}
}

func TestASessionThatBeganATurnTellingNoPromptIsAtWork(t *testing.T) {
	f := newRunFixture(t)
	told := func(body string) {
		t.Helper()
		if code, out := f.do("POST", "/api/bridge/event", body); code != http.StatusNoContent {
			t.Fatalf("event %s = %d %s", body, code, out)
		}
	}
	told(`{"agent":"claude","sessionId":"cc1","type":"turn.start","text":"What I asked","turnId":"t1"}`)
	if i := slices.IndexFunc(f.h.Sessions(), func(s hub.Session) bool { return s.ID == "cc1" }); i < 0 || f.h.Sessions()[i].TurnAt.IsZero() || !f.h.Sessions()[i].TurnAt.Equal(f.h.Sessions()[i].PromptAt) {
		t.Errorf("a turn begun with a prompt is not told to have begun when it was prompted")
	}
	told(`{"agent":"claude","sessionId":"cc1","type":"turn.complete","text":"Built it.","turnId":"t1","reason":"answer"}`)
	f.h.Apply("claude", "cc1", func(s *hub.Session) { s.Cwd = f.dir })
	told(`{"agent":"claude","sessionId":"cc1","type":"turn.start","turnId":"t2"}`)
	begin := `{"workflow":"` + f.id["loop"] + `","dir":"` + f.dir + `","from":{"node":"impl","session":"cc1","label":"Implementer"}}`
	if code, body := f.do("POST", "/api/runs/from", begin); code != http.StatusBadRequest || body != `["The session is at work."]` {
		t.Errorf("a run begun from a session a turn of which began telling no prompt = %d %s, want it refused as at work", code, body)
	}
	f.h.SetRoster("claude", []hub.Session{{ID: "cc1", Agent: "claude", Kind: "background", Status: hub.Working, Cwd: f.dir}})
	if code, body := f.do("POST", "/api/runs/from", begin); code != http.StatusBadRequest || body != `["The session is at work."]` {
		t.Errorf("once its roster listed it again, a run begun from the session = %d %s, want it refused as at work", code, body)
	}
}

func TestRunTimelineKeepsRepeatVisitsAndDroppedHandoffs(t *testing.T) {
	f := newRunFixture(t)
	id := f.begin()
	f.end(id, "impl", hub.EndAnswered, "First revision")
	f.end(id, "rev", hub.EndAnswered, "CHANGES REQUIRED")
	f.end(id, "impl", hub.EndAnswered, "Second revision")
	f.end(id, "rev", hub.EndAnswered, "Waiting for a decision")
	path := "/api/runs/" + id + "/timeline"
	code, body := f.do("GET", path, "")
	var events []workflow.RunEvent
	if code != http.StatusOK || json.Unmarshal([]byte(body), &events) != nil {
		t.Fatalf("timeline = %d %s", code, body)
	}
	var turns []string
	var previous int
	for i, e := range events {
		switch e.Kind {
		case "turn":
			turns = append(turns, e.Node)
			if previous != 0 && !slices.Equal(e.Parents, []int{previous}) {
				t.Fatalf("visit %d came from %v, want visit %d", i+1, e.Parents, previous)
			}
			previous = i + 1
		case "response":
			if e.Visit != previous || e.Text == "" {
				t.Fatalf("response %+v for visit %d", e, previous)
			}
		}
	}
	if !slices.Equal(turns, []string{"impl", "rev", "impl", "rev"}) || events[len(events)-1].Kind != "held" {
		t.Fatalf("unexpected timeline %+v", events)
	}
	code, body = f.do("POST", "/api/runs/"+id+"/held/h1", `{"do":"drop"}`)
	if code/100 != 2 {
		t.Fatalf("drop = %d %s", code, body)
	}
	code, body = f.do("GET", fmt.Sprintf("%s?after=%d", path, len(events)), "")
	var more []workflow.RunEvent
	if code != http.StatusOK || json.Unmarshal([]byte(body), &more) != nil || len(more) != 1 || more[0].Kind != "dropped" || more[0].Visit != previous {
		t.Fatalf("timeline update = %d %s", code, body)
	}
}

func TestRunsUseTheSelectedLibrary(t *testing.T) {
	f := newRunFixture(t)
	dir := t.TempDir()
	skill := filepath.Join(dir, "skills", "check")
	if err := os.MkdirAll(skill, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\ndescription: Check the result.\n---\nRun tests."), 0600); err != nil {
		t.Fatal(err)
	}
	if code, body := f.do("POST", "/api/settings", `{"libraryDir":"relative"}`); code != 400 {
		t.Fatalf("relative path: %d %s", code, body)
	}
	if code, body := f.do("POST", "/api/settings", fmt.Sprintf(`{"libraryDir":%q}`, dir)); code != 204 {
		t.Fatalf("select directory: %d %s", code, body)
	}
	w := f.k.Knowledge().Workflows[0]
	w.Nodes[0].Instructions = "Use {{skills.check}}."
	if err := f.k.ReplaceWorkflow(w.ID, w); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	f.h.RefreshLibrary()
	request := fmt.Sprintf(`{"workflow":%q,"dir":%q,"input":"the task"}`, w.ID, f.dir)
	if code, body := f.do("POST", "/api/runs", request); code != 400 || !strings.Contains(body, "Library") {
		t.Fatalf("unconfirmed: %d %s", code, body)
	}
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	f.h.RefreshLibrary()
	if got := f.run(f.begin()).Nodes["impl"].Message.Text; got != "Use @slorp-check.\n\nthe task" {
		t.Fatalf("message: %q", got)
	}
}
