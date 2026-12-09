package workflow_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/server"
	"github.com/jefflinse/slorp/internal/store"
	"github.com/jefflinse/slorp/internal/testdb"
	"github.com/jefflinse/slorp/internal/workflow"
)

// kbKeep is where the knowledge base is kept, which fails each write while
// failing is set.
type kbKeep struct {
	*store.Store
	failing atomic.Bool
}

func (k *kbKeep) Put(kind, id string, v any) error {
	if k.failing.Load() {
		return errFailed
	}
	return k.Store.Put(kind, id, v)
}

// ledger is a store that remembers the last of each run it saved, and fails
// a save of runs any of which fail says to.
type ledger struct {
	*store.Store
	mu   sync.Mutex
	runs map[string][]byte
	fail func(workflow.Run) bool
}

var errFailed = errors.New("the disk is full")

func (l *ledger) Put(kind, id string, v any) error {
	return l.PutAll(store.Doc{Kind: kind, ID: id, Value: v})
}

func (l *ledger) PutAll(docs ...store.Doc) error {
	saved := map[string][]byte{}
	for _, d := range docs {
		if d.Kind != "run" || d.Delete {
			continue
		}
		b, err := json.Marshal(d.Value)
		if err != nil {
			return err
		}
		var r workflow.Run
		l.mu.Lock()
		fail := l.fail
		l.mu.Unlock()
		if fail != nil && json.Unmarshal(b, &r) == nil && fail(r) {
			return errFailed
		}
		saved[d.ID] = b
	}
	if err := l.Store.PutAll(docs...); err != nil {
		return err
	}
	l.mu.Lock()
	maps.Copy(l.runs, saved)
	l.mu.Unlock()
	return nil
}

// failing has the ledger fail each save of a run fail says to, or none.
func (l *ledger) failing(fail func(workflow.Run) bool) {
	l.mu.Lock()
	l.fail = fail
	l.mu.Unlock()
}

// saved returns the run by that ID as it was last saved.
func (l *ledger) saved(id string) (workflow.Run, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var r workflow.Run
	b, ok := l.runs[id]
	return r, ok && json.Unmarshal(b, &r) == nil
}

// any reports whether a run as last saved is as is says.
func (l *ledger) any(is func(workflow.Run) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range l.runs {
		var r workflow.Run
		if json.Unmarshal(b, &r) == nil && is(r) {
			return true
		}
	}
	return false
}

// spy is the hub as the engine sees it, checking that the run is saved
// before each reply it queues and remembering what it is told of runs.
type spy struct {
	*hub.Hub
	r *rig
}

func (s spy) EnqueueAs(run, session, id, text string) (hub.Reply, error) {
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	s.r.checks++
	ok := false
	for run := range s.r.led.runs {
		run, _ := s.r.led.saved(run)
		for _, n := range run.Nodes {
			ok = ok || n.Session == session && n.State == workflow.Sending && n.Message.ID == id && n.Message.Text == text
		}
	}
	if !ok {
		s.r.t.Errorf("a reply to %s was queued before the run was saved sending it", session)
	}
	s.r.queues = append(s.r.queues, session+": "+text)
	return s.Hub.EnqueueAs(run, session, id, text)
}

// Observe does what the rig's onObserve says, once, after it observes.
func (s spy) Observe() []hub.Session {
	out := s.Hub.Observe()
	s.r.mu.Lock()
	f := s.r.onObserve
	s.r.onObserve = nil
	s.r.mu.Unlock()
	if f != nil {
		f()
	}
	return out
}

// Reply does what the rig's onReply says, once, before it reads a reply.
func (s spy) Reply(reply string) (hub.Reply, bool) {
	s.r.mu.Lock()
	f := s.r.onReply
	s.r.onReply = nil
	s.r.mu.Unlock()
	if f != nil {
		f(reply)
	}
	return s.Hub.Reply(reply)
}

// Withhold does what the rig's onWithhold says before it withholds replies.
func (s spy) Withhold(replies []string) {
	s.r.mu.Lock()
	f := s.r.onWithhold
	s.r.mu.Unlock()
	if f != nil {
		f(replies)
	}
	s.Hub.Withhold(replies)
}

// Cancel does what the rig's onCancel says, once, before it takes a reply back.
func (s spy) Cancel(reply string) (bool, error) {
	s.r.mu.Lock()
	f, fails := s.r.onCancel, s.r.cancelFails
	s.r.onCancel = nil
	s.r.mu.Unlock()
	if f != nil {
		f(reply)
	}
	if fails {
		return false, errFailed
	}
	return s.Hub.Cancel(reply)
}

// Ends does what the rig's onEnds says, once, before it reads a session's ends.
func (s spy) Ends(session string) []hub.Ended {
	s.r.mu.Lock()
	f := s.r.onEnds
	s.r.onEnds = nil
	s.r.mu.Unlock()
	if f != nil {
		f(session)
	}
	return s.Hub.Ends(session)
}

func (s spy) SetRuns(sessions []string, items []hub.Item) {
	s.r.mu.Lock()
	s.r.running = slices.Clone(sessions)
	s.r.mu.Unlock()
	s.Hub.SetRuns(sessions, items)
}

// managed starts sessions as OpenCode's and Codex's launchers do: each a run
// of Slorp's own, open at once under its id.
type managed struct {
	r     *rig
	agent string
	mu    sync.Mutex
	n     int
	// hold, while set, keeps each start waiting, having said on entered that
	// it began; fail fails each start; published is done with each session's
	// id once it is open and before its job is reported, as OpenCode does.
	hold, entered chan struct{}
	fail          error
	published     func(id string)
	// unknown has each start say, once its session is open, that how its
	// first message went is not known, as Codex does of a lost answer, and
	// unnamed fail so before its checkpoint, as Codex does when the
	// permissions checkpoint before the engine's fails.
	unknown, unnamed bool
	// returns, when set, is the id each start returns having named nothing
	// before, as a launcher that finds its session only once it is listed.
	returns string
	// stopping, while set, keeps each stop waiting, having said on stopEntered
	// that it began.
	stopping, stopEntered chan struct{}
	started               []hub.Launch
	runtime               []bool
	stopped               []string
}

func (l *managed) Start(ctx context.Context, s hub.Launch) (string, error) {
	l.r.starting(s)
	l.mu.Lock()
	l.n++
	id := fmt.Sprintf("%s_%d", l.agent, l.n)
	l.started, l.runtime = append(l.started, s), append(l.runtime, hub.RuntimeStart(ctx))
	hold, entered, fail, published, unknown, unnamed, returns := l.hold, l.entered, l.fail, l.published, l.unknown, l.unnamed, l.returns
	l.mu.Unlock()
	if hold != nil {
		entered <- struct{}{}
		<-hold
	}
	if fail != nil {
		return "", fail
	}
	if returns != "" {
		return returns, nil
	}
	job := "job_" + id
	l.r.given(id, s.Message)
	if unnamed {
		return id, fmt.Errorf("%w: the sandbox and approvals could not be kept", hub.ErrLifecycleUnknown)
	}
	if err := hub.CheckpointLaunch(ctx, id); err != nil {
		return id, fmt.Errorf("%w: %w", hub.ErrLifecycleUnknown, err)
	}
	err := l.r.h.OpenManaged(l.agent, id, job, "token_"+id, func(h *hub.Session) {
		h.Cwd, h.Name, h.Status, h.LastPrompt = s.Dir, s.Name, hub.Working, s.Prompt
	})
	if published != nil {
		published(id)
	}
	hub.ReportLaunchJob(ctx, id, job)
	if err == nil && unknown {
		err = fmt.Errorf("%w: the first prompt's outcome is not known", hub.ErrLifecycleUnknown)
	}
	return id, err
}

func (l *managed) Resume(context.Context, string, string, string) error { return nil }

func (l *managed) Stop(_ context.Context, job string) error {
	l.mu.Lock()
	stopping, entered := l.stopping, l.stopEntered
	l.mu.Unlock()
	if stopping != nil {
		entered <- struct{}{}
		<-stopping
	}
	l.mu.Lock()
	l.stopped = append(l.stopped, job)
	l.mu.Unlock()
	l.r.h.CloseManaged("token_" + strings.TrimPrefix(job, "job_"))
	return nil
}

func (l *managed) texts() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.started {
		out = append(out, s.Prompt)
	}
	return out
}

func (l *managed) halted() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.stopped)
}

// claudeCode starts sessions as Claude Code's launcher does: in the
// background, known by a job at once and listed by the roster, at once or,
// with later, when list says. It does what during says as each starts.
type claudeCode struct {
	r      *rig
	mu     sync.Mutex
	n      int
	later  bool
	during func()
	jobs   map[string]hub.Session
	roster []hub.Session
	// unlisted has each start return its session's id with the roster not
	// yet listing it, and stale has a stop leave the roster listing it;
	// stopped are the jobs stopped. exited, when set, is what each start
	// fails with once it has reported its job and the roster lists it, as
	// Claude Code exiting non-zero after it backgrounded the session.
	unlisted, stale bool
	stopped         []string
	exited          error
	// exitedNamed has a start that fails as exited does return its
	// session's id beside the error, as Claude Code's adapter does once the
	// roster names it.
	exitedNamed bool
	// jobAs, when set, is the job each start reports in place of its own.
	jobAs string
}

func (l *claudeCode) Start(ctx context.Context, s hub.Launch) (string, error) {
	l.r.starting(s)
	l.mu.Lock()
	l.n++
	id, job := fmt.Sprintf("cc_%d", l.n), fmt.Sprintf("cc-job-%d", l.n)
	l.jobs[job] = hub.Session{ID: id, Agent: "claude", Kind: "background", Job: job, Cwd: s.Dir, Name: s.Name, Status: hub.Working, LastPrompt: s.Prompt}
	later, during, unlisted, exited, jobAs, exitedNamed := l.later, l.during, l.unlisted, l.exited, l.jobAs, l.exitedNamed
	l.mu.Unlock()
	l.r.given(id, s.Message)
	hub.ReportLaunchJob(ctx, "", cmp.Or(jobAs, job))
	if during != nil {
		during()
	}
	if exited != nil {
		if !unlisted {
			l.list(job)
		}
		if exitedNamed {
			return id, exited
		}
		return "", exited
	}
	if later {
		return "", nil
	}
	if !unlisted {
		l.list(job)
	}
	return id, nil
}

func (l *claudeCode) Resume(context.Context, string, string, string) error { return nil }

func (l *claudeCode) Stop(_ context.Context, job string) error {
	l.mu.Lock()
	l.stopped = append(l.stopped, job)
	if !l.stale {
		l.roster = slices.DeleteFunc(l.roster, func(s hub.Session) bool { return s.Job == job })
	}
	roster := slices.Clone(l.roster)
	l.mu.Unlock()
	l.r.h.SetRoster("claude", roster)
	return nil
}

// gone has the roster no longer list the session started as job.
func (l *claudeCode) gone(job string) {
	l.mu.Lock()
	l.roster = slices.DeleteFunc(l.roster, func(s hub.Session) bool { return s.Job == job })
	roster := slices.Clone(l.roster)
	l.mu.Unlock()
	l.r.h.SetRoster("claude", roster)
}

func (l *claudeCode) halted() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.stopped)
}

// list has the roster list the session started as job.
func (l *claudeCode) list(job string) {
	l.mu.Lock()
	l.roster = append(l.roster, l.jobs[job])
	roster := slices.Clone(l.roster)
	l.mu.Unlock()
	l.r.h.SetRoster("claude", roster)
}

// rig is an engine over the real hub, a real Starter and launchers that make
// sessions appear in the hub, with the test playing each session's agent.
type rig struct {
	t      *testing.T
	st     *store.Store
	led    *ledger
	k      *kb.Store
	kbs    *kbKeep
	h      *hub.Hub
	oc, cx *managed
	cc     *claudeCode
	// reads reads a session's whole response from its record.
	reads func(ctx context.Context, id, ends string) (string, error)
	e     *workflow.Engine
	halt  func()
	dir   string
	id    map[string]string
	turns int

	mu      sync.Mutex
	checks  int
	queues  []string
	running []string
	// onEnds is done once, the next time the engine reads a session's ends,
	// and onCancel the next time it takes a reply back.
	onEnds   func(session string)
	onCancel func(reply string)
	// onReply is done once the next time the engine reads a reply, and
	// onWithhold each time it withholds replies.
	onReply    func(reply string)
	onWithhold func(replies []string)
	// onObserve is done once, the next time the engine has observed the
	// sessions, after it has.
	onObserve func()
	// cancelFails has every reply the engine takes back fail to be saved so.
	cancelFails bool
	// first is the id of the message each session was started with, as
	// its launcher was given it.
	first map[string]string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st := testdb.Open(t)
	kbs := &kbKeep{Store: st}
	k, err := kb.Open(kbs)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st, led: &ledger{Store: st, runs: map[string][]byte{}}, k: k, kbs: kbs, dir: t.TempDir(), id: map[string]string{}, first: map[string]string{}}
	r.oc, r.cx = &managed{r: r, agent: "opencode"}, &managed{r: r, agent: "codex"}
	r.cc = &claudeCode{r: r, jobs: map[string]hub.Session{}}
	r.reads = func(context.Context, string, string) (string, error) { return "", errors.New("the record is gone") }
	add := func(name string, id string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("adding %s: %v", name, err)
		}
		r.id[name] = id
	}
	for name, engine := range map[string]string{"oc": kb.EngineOpenCode, "cc": kb.EngineClaude, "cx": kb.EngineCodex} {
		id, err := r.k.AddProfile(kb.Profile{Name: name, Engine: engine})
		add(name, id, err)
	}
	for name, text := range map[string]string{"changes_required": "CHANGES REQUIRED", "work_approved": "WORK APPROVED"} {
		id, err := r.k.AddPhrase(kb.Phrase{Name: name, Text: text})
		add(name, id, err)
	}
	for name, text := range map[string]string{
		"open":   "Do {{input}}.",
		"review": "Review: {{response}}\nEnd with {{phrases.changes_required}} or {{phrases.work_approved}}.",
		"fix":    "Fix: {{response}}",
		"plain":  "{{response}}",
	} {
		id, err := r.k.AddHandoff(kb.Handoff{Name: name, Text: text})
		add(name, id, err)
	}
	r.open()
	return r
}

// open opens the hub over what the store keeps, and an engine over it.
func (r *rig) open() {
	r.t.Helper()
	r.h = hub.New(r.k, r.st)
	r.h.Rostered("claude")
	r.h.SetPlugin("claude", hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"})
	r.h.SetPlugin("codex", hub.Plugin{Enabled: true})
	starter := server.NewStarter(r.h, r.k, map[string]server.Launcher{"opencode": r.oc, "claude": r.cc, "codex": r.cx}, "127.0.0.1:4747")
	read := server.History{Reply: func(ctx context.Context, id, ends string) (string, error) { return r.reads(ctx, id, ends) }}
	nodes := server.NewRunSessions(starter, map[string]server.History{"opencode": read, "claude": read})
	e, err := workflow.Open(workflow.Parts{Hub: spy{r.h, r}, Knowledge: r.k, Store: r.led, Starter: nodes, Reader: nodes, Stopper: nodes, Checker: nodes})
	if err != nil {
		r.t.Fatal(err)
	}
	if len(r.cc.roster) > 0 {
		r.h.SetRoster("claude", r.cc.roster)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.Run(ctx)
		close(done)
	}()
	r.e, r.halt = e, func() { cancel(); <-done }
	r.t.Cleanup(r.halt)
}

// restart has Slorp start again over the same database.
func (r *rig) restart() {
	r.t.Helper()
	r.halt()
	r.open()
}

func (r *rig) given(session, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.first[session] = message
}

// starting checks that the run is saved starting a node before its session
// is started.
func (r *rig) starting(s hub.Launch) {
	r.mu.Lock()
	r.checks++
	r.mu.Unlock()
	if !r.led.any(func(saved workflow.Run) bool {
		return slices.ContainsFunc(saved.Graph.Nodes, func(n kb.Node) bool {
			m := saved.Nodes[n.ID]
			return m.State == workflow.Starting && m.Message.ID == s.Message && m.Message.Text == s.Prompt
		})
	}) {
		r.t.Errorf("the session for %q was started before the run was saved starting it", s.Message)
	}
}

// loop is an implementer on profile and an OpenCode reviewer: the work goes
// to review, and a review that requires changes back, back times on its own.
func (r *rig) loop(back int, profile string) string {
	r.t.Helper()
	name := fmt.Sprintf("Loop %s %d", profile, back)
	if back == 1 && profile == "oc" {
		name = "Loop"
	}
	if id, ok := r.id[name]; ok {
		return id
	}
	r.id[name] = r.workflow(kb.Workflow{
		Name: name, Entry: "impl", Opening: r.id["open"],
		Nodes: []kb.Node{{ID: "impl", Label: "Implementer", Profile: r.id[profile]}, {ID: "rev", Label: "Reviewer", Profile: r.id["oc"]}},
		Edges: []kb.Edge{
			{ID: "go", From: "impl", To: "rev", Handoff: r.id["review"], Limit: 3, Then: kb.ThenAsk},
			{ID: "back", From: "rev", To: "impl", Handoff: r.id["fix"], When: r.id["changes_required"], Limit: back, Then: kb.ThenAsk},
		},
	})
	return r.id[name]
}

// ends is the loop with ends: an approval reaches Approved, changes required
// reach Abandoned, and a review that says neither goes nowhere.
func (r *rig) ends() string {
	r.t.Helper()
	if id, ok := r.id["Ends"]; ok {
		return id
	}
	r.id["Ends"] = r.workflow(kb.Workflow{
		Name: "Ends", Entry: "impl", Opening: r.id["open"],
		Nodes: []kb.Node{
			{ID: "impl", Label: "Implementer", Profile: r.id["oc"]}, {ID: "rev", Label: "Reviewer", Profile: r.id["oc"]},
			{ID: "ok", Label: "Approved", End: kb.EndSuccess}, {ID: "no", Label: "Abandoned", End: kb.EndFailure},
		},
		Edges: []kb.Edge{
			{ID: "go", From: "impl", To: "rev", Handoff: r.id["review"], Limit: 3, Then: kb.ThenAsk},
			{ID: "done", From: "rev", To: "ok", When: r.id["work_approved"]},
			{ID: "quit", From: "rev", To: "no", When: r.id["changes_required"]},
		},
	})
	return r.id["Ends"]
}

// graph is nodes on OpenCode, the first the entry and each written "+id"
// gathering, joined by edges written "from>to" that hand the response on as
// it is, always, once on their own and then as then says.
func (r *rig) graph(then string, nodes []string, edges ...string) string {
	r.t.Helper()
	w := kb.Workflow{Name: "Deep review"}
	for _, n := range nodes {
		id, gather := strings.CutPrefix(n, "+")
		w.Nodes = append(w.Nodes, kb.Node{ID: id, Label: strings.ToUpper(id), Profile: r.id["oc"], Gather: gather})
	}
	w.Entry = w.Nodes[0].ID
	for _, e := range edges {
		from, to, _ := strings.Cut(e, ">")
		w.Edges = append(w.Edges, kb.Edge{ID: e, From: from, To: to, Handoff: r.id["plain"], Limit: 1, Then: then})
	}
	return r.workflow(w)
}

func (r *rig) workflow(w kb.Workflow) string {
	r.t.Helper()
	id, err := r.k.AddWorkflow(w)
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) begin(workflow, input string) string {
	r.t.Helper()
	id, problems, err := r.e.Begin(workflow, r.dir, "", input, nil, false)
	if err != nil || len(problems) > 0 {
		r.t.Fatalf("Begin = %v, %v", problems, err)
	}
	r.e.Settle()
	return id
}

func (r *rig) run(id string) workflow.Run {
	r.t.Helper()
	run, ok := r.e.Get(id)
	if !ok {
		r.t.Fatalf("no run %s", id)
	}
	return run
}

func (r *rig) node(run, node string) workflow.NodeRun {
	r.t.Helper()
	return *r.run(run).Nodes[node]
}

// answer has a node's session take what was sent to it and end the turn it
// began answered, as its agent would: the turn takes the replies claimed or,
// with none, the message the session was started with.
func (r *rig) answer(run, node, answer string) {
	r.t.Helper()
	r.end(run, node, hub.EndAnswered, answer)
}

func (r *rig) end(run, node, outcome, answer string) {
	r.t.Helper()
	session := r.node(run, node).Session
	took := r.take(session)
	if len(took) == 0 {
		r.mu.Lock()
		took = []string{r.first[session]}
		r.mu.Unlock()
	}
	r.file(session, took, outcome, answer)
}

// take has a session's bridge claim what is queued for it and say each was
// delivered, and returns their ids.
func (r *rig) take(session string) []string {
	r.t.Helper()
	replies, err := r.h.Claim(session)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, reply := range replies {
		if err := r.h.Ack(reply.ID, hub.Delivered); err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, reply.ID)
	}
	r.e.Settle()
	return ids
}

// file has a session's agent tell that a turn which took replies ended.
func (r *rig) file(session string, replies []string, outcome, answer string) {
	r.t.Helper()
	r.turns++
	turn := fmt.Sprintf("t%d", r.turns)
	agent := "opencode"
	if strings.HasPrefix(session, "cc_") {
		agent = "claude"
	}
	r.h.Apply(agent, session, func(s *hub.Session) {
		s.End(hub.Ended{Turn: turn, Replies: replies, Answer: answer, Outcome: outcome, At: time.Now()})
		s.Status, s.LastReply = hub.Idle, hub.Tail(answer, hub.ReplyLimit)
	})
	r.e.Settle()
}

func (r *rig) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.queues)
}

// only returns the one thing a run holds, which must be of that kind.
func (r *rig) only(run, kind string) workflow.Held {
	r.t.Helper()
	held := r.run(run).Held
	if len(held) != 1 || held[0].Kind != kind {
		r.t.Fatalf("held %+v, want one of kind %s", held, kind)
	}
	return held[0]
}

func (r *rig) is(run, state string) {
	r.t.Helper()
	if got := r.run(run).State; got != state {
		r.t.Errorf("the run is %s, want %s", got, state)
	}
}

func (r *rig) item(id string) (hub.Item, bool) {
	for _, it := range r.h.State().Items {
		if it.ID == id {
			return it, true
		}
	}
	return hub.Item{}, false
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestTheLoopEndsOnAnApprovalInRoundOne(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "oc"), "the task")
	equal(t, "started", r.oc.texts(), []string{"Do the task."})
	r.answer(id, "impl", "Built it.")
	equal(t, "started", r.oc.texts(), []string{"Do the task.", review("Built it.")})
	r.answer(id, "rev", "Looks right.\n\n**WORK APPROVED**")
	r.is(id, workflow.Finished)
	equal(t, "started", r.oc.texts(), []string{"Do the task.", review("Built it.")})
	equal(t, "queued", r.sent(), nil)
	if it, ok := r.item("run-" + id); !ok || it.Kind != hub.KindReview || it.Urgency != "whenever" || it.Title != "Loop" || it.Run != id || it.Ask != "The run has finished." {
		t.Errorf("the finished run is item %+v, %v; want one to review, titled with the workflow", it, ok)
	}
	if r.checks != 2 {
		t.Errorf("%d acts were checked for the run being saved first, want 2", r.checks)
	}
}

func TestTheLoopHoldsAtItsLimitAndGoesOnWhenSent(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "oc"), "the task")
	r.answer(id, "impl", "v1")
	r.answer(id, "rev", "Fix the tests.\nCHANGES REQUIRED")
	impl, rev := r.node(id, "impl").Session, r.node(id, "rev").Session
	r.answer(id, "impl", "v2")
	r.answer(id, "rev", "Still wrong.\nCHANGES REQUIRED")
	equal(t, "queued", r.sent(), []string{impl + ": Fix: Fix the tests.\nCHANGES REQUIRED", rev + ": " + review("v2")})
	held := r.only(id, workflow.HeldLimit)
	it, ok := r.item("run-" + id + "-" + held.ID)
	if !ok || it.Kind != hub.KindHandoff || it.Urgency != "awaiting" || it.Run != id || it.Held != held.ID || it.Title != "Loop" {
		t.Errorf("what the run holds is item %+v, %v; want a handoff awaiting the user, naming the run and what it holds", it, ok)
	}
	if err := r.e.Send(id, held.ID, "  Try once more.  "); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if got := r.sent(); got[len(got)-1] != impl+": Try once more." {
		t.Errorf("sent %q, want the message as the user changed it", got)
	}
	if _, ok := r.item("run-" + id + "-" + held.ID); ok {
		t.Error("what was sent is still an item")
	}
	r.answer(id, "impl", "v3")
	r.answer(id, "rev", "WORK APPROVED")
	r.is(id, workflow.Finished)
}

func TestAResponseWithNoPhraseHoldsAndIsAnswered(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "oc"), "the task")
	r.answer(id, "impl", "v1")
	r.answer(id, "rev", "I am not sure.")
	held := r.only(id, workflow.HeldPhrase)
	equal(t, "queued", r.sent(), nil)
	if err := r.e.Choose(id, held.ID, "nonsense"); err == nil {
		t.Error("a phrase that was not asked for was taken")
	}
	if err := r.e.Choose(id, held.ID, r.id["changes_required"]); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	equal(t, "queued", r.sent(), []string{r.node(id, "impl").Session + ": Fix: I am not sure."})
	if len(r.run(id).Held) != 0 {
		t.Errorf("still held: %+v", r.run(id).Held)
	}
}

func TestAStuckNodeGoesOnWithTheLatestResponse(t *testing.T) {
	for _, tt := range []struct{ name, outcome, answer, stuck string }{
		{"interrupted", hub.EndInterrupted, "Half of it", hub.EndInterrupted},
		{"no answer", hub.EndAnswered, "", workflow.StuckNoAnswer},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			id := r.begin(r.loop(1, "oc"), "the task")
			if err := r.e.UseLatest(context.Background(), id, "impl"); err == nil {
				t.Error("Use Latest Response was taken on a node that is not stuck")
			}
			r.end(id, "impl", tt.outcome, tt.answer)
			if n := r.node(id, "impl"); n.State != workflow.Working || n.Stuck != tt.stuck || !n.Latest {
				t.Errorf("the node is %s, stuck %q, latest %v; want it working, stuck %q, with Use Latest Response", n.State, n.Stuck, n.Latest, tt.stuck)
			}
			equal(t, "started", r.oc.texts(), []string{"Do the task."})
			r.file(r.node(id, "impl").Session, nil, hub.EndAnswered, "Done by hand.")
			equal(t, "started", r.oc.texts(), []string{"Do the task."})
			if err := r.e.UseLatest(context.Background(), id, "impl"); err != nil {
				t.Fatal(err)
			}
			r.e.Settle()
			equal(t, "started", r.oc.texts(), []string{"Do the task.", review("Done by hand.")})
		})
	}
}

func TestBothDeepReviewsGatherOnceAndFinish(t *testing.T) {
	t.Run("a separate aggregator", func(t *testing.T) {
		r := newRig(t)
		id := r.begin(r.graph(kb.ThenAsk, []string{"lead", "r1", "r2", "r3", "+agg"},
			"lead>r1", "lead>r2", "lead>r3", "r1>agg", "r2>agg", "r3>agg"), "Review the change.")
		r.answer(id, "lead", "Look at x.")
		equal(t, "started", r.oc.texts(), []string{"Review the change.", "Look at x.", "Look at x.", "Look at x."})
		r.answer(id, "r1", "one")
		r.answer(id, "r3", "three")
		if n := r.node(id, "agg"); n.State != workflow.Fresh {
			t.Fatalf("the aggregator is %s before the last review, want fresh", n.State)
		}
		r.answer(id, "r2", "two")
		equal(t, "started", r.oc.texts()[4:], []string{"one\n\ntwo\n\nthree"})
		r.answer(id, "agg", "All fine.")
		r.is(id, workflow.Finished)
		equal(t, "started", r.oc.texts()[4:], []string{"one\n\ntwo\n\nthree"})
	})
	t.Run("the coordinator re-entered", func(t *testing.T) {
		r := newRig(t)
		id := r.begin(r.graph(kb.ThenStop, []string{"+coord", "r1", "r2"}, "coord>r1", "coord>r2", "r1>coord", "r2>coord"), "Review the change.")
		r.answer(id, "coord", "Split.")
		equal(t, "started", r.oc.texts(), []string{"Review the change.", "Split.", "Split."})
		r.answer(id, "r2", "b")
		equal(t, "queued", r.sent(), nil)
		r.answer(id, "r1", "a")
		coord := r.node(id, "coord").Session
		equal(t, "queued", r.sent(), []string{coord + ": a\n\nb"})
		r.answer(id, "coord", "All fine.")
		r.is(id, workflow.Finished)
		equal(t, "queued", r.sent(), []string{coord + ": a\n\nb"})
	})
}

func TestAMessageTypedIntoANodesSessionSendsNothing(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "oc"), "the task")
	r.file(r.node(id, "impl").Session, nil, hub.EndAnswered, "What I was told by hand.\nWORK APPROVED")
	equal(t, "started", r.oc.texts(), []string{"Do the task."})
	if n := r.node(id, "impl"); n.State != workflow.Working || !n.Latest {
		t.Errorf("the node is %s with latest %v, want it working with Use Latest Response offered", n.State, n.Latest)
	}
	r.answer(id, "impl", "Built it.")
	equal(t, "started", r.oc.texts(), []string{"Do the task.", review("Built it.")})
}

// queuedBack has the loop's reviewer require changes, so that a reply is
// queued for the implementer, and returns the run and that reply.
func (r *rig) queuedBack(profile string) (string, string) {
	r.t.Helper()
	id := r.begin(r.loop(1, profile), "the task")
	r.answer(id, "impl", "v1")
	r.answer(id, "rev", "No.\nCHANGES REQUIRED")
	n := r.node(id, "impl")
	if n.State != workflow.Sending || n.Message.ID == "" {
		r.t.Fatalf("the implementer is %s with reply %q, want a reply queued", n.State, n.Message.ID)
	}
	return id, n.Message.ID
}

func TestAStoppedRunDeliversNothingQueuedBeforeIt(t *testing.T) {
	r := newRig(t)
	id, reply := r.queuedBack("oc")
	impl, rev := r.node(id, "impl").Session, r.node(id, "rev").Session
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	r.is(id, workflow.Stopped)
	if got, _ := r.h.Reply(reply); got.State != hub.Dropped || got.Reason != hub.ReasonCancelled {
		t.Errorf("the reply is %s with %q, want it taken back", got.State, got.Reason)
	}
	if got, err := r.h.Claim(impl); len(got) != 0 || err != nil {
		t.Errorf("the session was handed %+v, %v after the run stopped", got, err)
	}
	equal(t, "stopped", r.oc.halted(), nil)
	open := map[string]bool{}
	for _, s := range r.h.Sessions() {
		open[s.ID] = true
	}
	if !open[impl] || !open[rev] {
		t.Errorf("open sessions %v, want both resting sessions left open", open)
	}
	if n := r.node(id, "impl"); n.State != workflow.Resting {
		t.Errorf("the implementer is %s, want resting", n.State)
	}
	if err := r.e.Stop(id); err == nil {
		t.Error("a run that ended was stopped again")
	}
}

func TestAStoppedRunStopsASessionOnceItsReplyIsSeenToReachIt(t *testing.T) {
	r := newRig(t)
	id, reply := r.queuedBack("oc")
	impl := r.node(id, "impl").Session
	if _, err := r.h.Claim(impl); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if got, _ := r.h.Reply(reply); got.Reason == hub.ReasonCancelled {
		t.Errorf("the reply claimed was %s as taken back", got.State)
	}
	equal(t, "stopped while claimed", r.oc.halted(), nil)
	if n := r.node(id, "impl"); n.State != workflow.Sending {
		t.Errorf("the implementer is %s, want it sending until its reply is seen to reach the session", n.State)
	}
	if err := r.h.Ack(reply, hub.Delivered); err != nil {
		t.Fatal(err)
	}
	fix := r.node(id, "impl").Message.Text
	r.h.Apply("opencode", impl, func(s *hub.Session) { s.Status, s.PromptAt, s.LastPrompt = hub.Working, time.Now(), fix })
	r.e.Settle()
	equal(t, "stopped", r.oc.halted(), []string{"job_" + impl})
	if n := r.node(id, "impl"); n.State != workflow.Resting || n.Stuck != "" {
		t.Errorf("the implementer is %s, stuck %q; want it resting", n.State, n.Stuck)
	}
}

func TestAStoppedRunStopsASessionStillStarting(t *testing.T) {
	r := newRig(t)
	r.oc.hold, r.oc.entered = make(chan struct{}), make(chan struct{}, 1)
	id, problems, err := r.e.Begin(r.loop(1, "oc"), r.dir, "", "the task", nil, false)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	<-r.oc.entered
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	if n := r.node(id, "impl"); r.run(id).State != workflow.Stopped || n.State != workflow.Starting {
		t.Errorf("the run is %s and its node %s, want it stopped with the node starting", r.run(id).State, n.State)
	}
	close(r.oc.hold)
	r.e.Settle()
	equal(t, "stopped", r.oc.halted(), []string{"job_opencode_1"})
}

func TestARestartPausesEveryRunAndDeliversNothingAfterwards(t *testing.T) {
	for _, profile := range []string{"oc", "cc"} {
		t.Run(profile, func(t *testing.T) {
			r := newRig(t)
			queued, reply := r.queuedBack(profile)
			impl := r.node(queued, "impl").Session
			working := r.begin(r.loop(1, profile), "another task")
			claimed, _ := r.queuedBack("oc")
			if _, err := r.h.Claim(r.node(claimed, "impl").Session); err != nil {
				t.Fatal(err)
			}
			starts, sent := len(r.oc.texts())+r.cc.n, r.sent()

			r.restart()
			for _, run := range []string{queued, working, claimed} {
				r.is(run, workflow.Paused)
			}
			if n := r.node(queued, "impl"); n.State != workflow.Resting || n.MayHaveBegun {
				t.Errorf("the node whose reply was queued is %s, may have begun %v; want it resting", n.State, n.MayHaveBegun)
			}
			if n := r.node(claimed, "impl"); n.State != workflow.Working || !n.MayHaveBegun {
				t.Errorf("the node whose reply was claimed is %s, may have begun %v; want it working and said to have maybe begun", n.State, n.MayHaveBegun)
			}
			if got, _ := r.h.Reply(reply); got.State != hub.Dropped || got.Reason != hub.ReasonCancelled {
				t.Errorf("the queued reply is %s with %q, want it taken back", got.State, got.Reason)
			}
			if saved, _ := r.led.saved(queued); saved.State != workflow.Paused || saved.Nodes["impl"].State != workflow.Resting {
				t.Errorf("the run was saved %s with its node %s, want paused and resting", saved.State, saved.Nodes["impl"].State)
			}
			if got, err := r.h.Claim(impl); len(got) != 0 || err != nil {
				t.Errorf("after the restart the session was handed %+v, %v", got, err)
			}
			r.answer(working, "impl", "Built it.")
			r.e.Settle()
			if len(r.oc.texts())+r.cc.n != starts || !slices.Equal(r.sent(), sent) {
				t.Errorf("a paused run went on: started %q, queued %q", r.oc.texts(), r.sent())
			}
			if err := r.e.Send(claimed, "h1", "go"); err == nil {
				t.Error("a paused run was answered")
			}
			if err := r.e.Stop(queued); err != nil {
				t.Fatal(err)
			}
			r.is(queued, workflow.Stopped)
		})
	}
}

func TestAStartKnownByItsJobIsFoundOnceListed(t *testing.T) {
	r := newRig(t)
	r.cc.later = true
	id := r.begin(r.loop(1, "cc"), "the task")
	if n := r.node(id, "impl"); n.State != workflow.Starting || n.Job != "cc-job-1" || n.Session != "" {
		t.Fatalf("the node is %s as %q by job %q, want it starting, known by its job alone", n.State, n.Session, n.Job)
	}
	r.cc.list("cc-job-1")
	r.e.Settle()
	if n := r.node(id, "impl"); n.State != workflow.Working || n.Session != "cc_1" {
		t.Fatalf("the node is %s as %q, want it working in the session listed", n.State, n.Session)
	}
	r.answer(id, "impl", "Built it.")
	equal(t, "started", r.oc.texts(), []string{review("Built it.")})
}

func TestADroppedReplyIsHeldAsFailed(t *testing.T) {
	r := newRig(t)
	id, reply := r.queuedBack("oc")
	impl := r.node(id, "impl").Session
	if _, err := r.h.Claim(impl); err != nil {
		t.Fatal(err)
	}
	if err := r.h.AckDropped(reply, "Unknown command"); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	held := r.only(id, workflow.HeldFailed)
	if held.Why != "Unknown command" || held.Text != "Fix: No.\nCHANGES REQUIRED" {
		t.Errorf("held %+v, want the message with why it was dropped", held)
	}
	if it, ok := r.item("run-" + id + "-" + held.ID); !ok || it.Summary != "Unknown command" {
		t.Errorf("item %+v, %v; want why it was dropped", it, ok)
	}
	if err := r.e.Send(id, held.ID, "Fix it."); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if got := r.sent(); got[len(got)-1] != impl+": Fix it." {
		t.Errorf("queued %q, want the message sent again", got)
	}
}

func TestAStartThatFailsIsHeldAsFailed(t *testing.T) {
	r := newRig(t)
	r.oc.fail = errors.New("OpenCode would not start")
	id := r.begin(r.loop(1, "oc"), "the task")
	if held := r.only(id, workflow.HeldFailed); held.Why != "OpenCode would not start" || held.Text != "Do the task." {
		t.Errorf("held %+v, want the first message with why", held)
	}
	r.oc.fail = nil
	if err := r.e.Send(id, r.run(id).Held[0].ID, "Do the task."); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if n := r.node(id, "impl"); n.State != workflow.Working {
		t.Errorf("the node is %s after trying again, want working", n.State)
	}
}

func TestAWholeResponseIsReadWhenCut(t *testing.T) {
	long := strings.Repeat("x", hub.ReplyLimit+100)
	t.Run("read", func(t *testing.T) {
		r := newRig(t)
		var asked string
		r.reads = func(_ context.Context, _, ends string) (string, error) {
			asked = ends
			return long, nil
		}
		id := r.begin(r.loop(1, "oc"), "the task")
		r.answer(id, "impl", long)
		if asked != strings.Repeat("x", hub.ReplyLimit) {
			t.Errorf("asked for what ends with %d runes, want the turn's own answer", len(asked))
		}
		if got := r.oc.texts(); len(got) != 2 || got[1] != review(long) {
			t.Errorf("the reviewer was not given the whole response")
		}
	})
	t.Run("not read", func(t *testing.T) {
		r := newRig(t)
		id := r.begin(r.loop(1, "oc"), "the task")
		r.answer(id, "impl", long)
		held := r.only(id, workflow.HeldCut)
		if held.Why != "the record is gone" || !strings.HasPrefix(held.Text, "Review: …") {
			t.Errorf("held %q with %.20q, want what stood in the way and what there is", held.Why, held.Text)
		}
		equal(t, "started", r.oc.texts(), []string{"Do the task."})
	})
}

func TestTheFiftyFirstRunToEndRemovesTheOldest(t *testing.T) {
	r := newRig(t)
	w := r.graph(kb.ThenAsk, []string{"one"})
	var ids []string
	for i := range 51 {
		id := r.begin(w, fmt.Sprintf("task %d", i))
		r.answer(id, "one", "Done.")
		r.is(id, workflow.Finished)
		ids = append(ids, id)
	}
	if _, ok := r.e.Get(ids[0]); ok {
		t.Error("the oldest run to end is still kept")
	}
	if found, _ := r.st.Get("run", ids[0], &workflow.Run{}); found {
		t.Error("the oldest run to end is still in the database")
	}
	n := 0
	if err := r.st.Each("run", func(string, []byte) { n++ }); err != nil {
		t.Fatal(err)
	}
	if got := len(r.e.Runs()); n != 50 || got != 50 {
		t.Errorf("%d runs saved and %d kept, want 50", n, got)
	}
	if runs := r.e.Runs(); runs[0].ID != ids[50] || runs[49].ID != ids[1] {
		t.Errorf("runs from %s to %s, want the latest first", runs[0].ID, runs[49].ID)
	}
}

func TestStartingARunIsRefusedForWhatKeepsItFromStarting(t *testing.T) {
	r := newRig(t)
	w := r.graph(kb.ThenAsk, []string{"one"})
	broken := r.workflow(kb.Workflow{Name: "Broken", Nodes: []kb.Node{{ID: "a", Profile: r.id["oc"]}}})
	codex := r.workflow(kb.Workflow{Name: "Codex", Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: r.id["cx"]}}})
	for _, tt := range []struct {
		name, workflow, dir, effort, input string
		want                               []string
	}{
		{"no such workflow", "nope", r.dir, "", "go", []string{"There is no such workflow."}},
		{"an error the check finds", broken, r.dir, "", "go", []string{"The workflow has no entry node."}},
		{"no input", w, r.dir, "", " ", []string{"The run needs an input."}},
		{"no directory", w, r.dir + "/nope", "", "go", []string{r.dir + "/nope is not a directory."}},
		{"no such effort", w, r.dir, "nope", "go", []string{"There is no such effort."}},
		{"Codex not running", codex, r.dir, "", "go", []string{"Codex is not running. Choose to start its app server, or open Codex in a terminal first."}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, problems, err := r.e.Begin(tt.workflow, tt.dir, tt.effort, tt.input, nil, false)
			if id != "" || err != nil || !slices.Equal(problems, tt.want) {
				t.Errorf("Begin = %q, %q, %v; want %q", id, problems, err, tt.want)
			}
		})
	}
	if len(r.e.Runs()) != 0 || len(r.oc.texts()) != 0 {
		t.Error("a run refused was begun")
	}
}

func TestConsentToStartCodexReachesEachCodexStart(t *testing.T) {
	r := newRig(t)
	w := r.workflow(kb.Workflow{Name: "Mixed", Entry: "a",
		Nodes: []kb.Node{{ID: "a", Profile: r.id["cx"]}, {ID: "b", Profile: r.id["oc"]}},
		Edges: []kb.Edge{{ID: "e", From: "a", To: "b", Handoff: r.id["plain"], Limit: 1, Then: kb.ThenAsk}}})
	id, problems, err := r.e.Begin(w, r.dir, "", "go", nil, true)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	r.answer(id, "a", "Done.")
	if !slices.Equal(r.cx.runtime, []bool{true}) || !slices.Equal(r.oc.runtime, []bool{false}) || r.node(id, "b").State != workflow.Working {
		t.Errorf("Codex started with consent %v, OpenCode %v; want it given to Codex alone", r.cx.runtime, r.oc.runtime)
	}
}

func TestARunsSessionsAskOnlyWhenStoppedWhileItRuns(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "oc"), "the task")
	impl := r.node(id, "impl").Session
	running := func() []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(r.running)
	}
	equal(t, "running sessions", running(), []string{impl})
	r.answer(id, "impl", "Built it.")
	rev := r.node(id, "rev").Session
	equal(t, "running sessions", running(), []string{impl, rev})
	r.h.Ask("opencode", rev, hub.Pending{ID: "p1", Tool: "Bash", Summary: "rm x"}, true)
	r.e.Settle()
	if !slices.ContainsFunc(r.h.State().Items, func(it hub.Item) bool { return it.SessionID == rev && it.Kind == hub.KindPermission }) {
		t.Error("a run's session waiting on a permission prompt does not ask")
	}
	if n := r.node(id, "rev"); n.Stuck != workflow.StuckWaiting {
		t.Errorf("the node waiting on a prompt is stuck %q, want %q", n.Stuck, workflow.StuckWaiting)
	}
	r.answer(id, "rev", "WORK APPROVED")
	equal(t, "running sessions", running(), nil)
}

func TestTheSnapshotOfRunsCarriesNoText(t *testing.T) {
	r := newRig(t)
	phrase := r.begin(r.loop(1, "oc"), "the secret task")
	r.answer(phrase, "impl", "secret work")
	r.answer(phrase, "rev", "secret doubt")
	limit, _ := r.queuedBack("oc")
	r.answer(limit, "impl", "more secret work")
	r.answer(limit, "rev", "secret refusal\nCHANGES REQUIRED")
	if r.only(phrase, workflow.HeldPhrase).Turn == nil || r.only(limit, workflow.HeldLimit).Text == "" {
		t.Fatal("want a phrase held with its turn, and a message held at its limit")
	}
	b, err := json.Marshal(r.e.Runs())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "task") {
		t.Errorf("the runs in brief carry text: %s", b)
	}
	for id, text := range map[string]string{phrase: "secret doubt", limit: "Fix: secret refusal"} {
		if whole, _ := json.Marshal(r.run(id)); !strings.Contains(string(whole), text) {
			t.Errorf("the run whole lacks %q", text)
		}
	}
}

func TestAClaudeCodeSessionStartedAndNotFiledGoesOn(t *testing.T) {
	r := newRig(t)
	e, err := r.k.Create("Effort", "")
	if err != nil {
		t.Fatal(err)
	}
	w := r.workflow(kb.Workflow{Name: "Handed to Claude Code", Entry: "a",
		Nodes: []kb.Node{{ID: "a", Profile: r.id["oc"]}, {ID: "b", Profile: r.id["cc"]}},
		Edges: []kb.Edge{{ID: "e", From: "a", To: "b", Handoff: r.id["plain"], Limit: 1, Then: kb.ThenAsk}}})
	id, problems, err := r.e.Begin(w, r.dir, e.ID, "go", nil, false)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	r.cc.during = func() {
		if err := r.k.Delete(e.ID); err != nil {
			t.Error(err)
		}
	}
	r.answer(id, "a", "Done.")
	if n := r.node(id, "b"); n.State != workflow.Working || n.Session != "cc_1" || len(r.run(id).Held) != 0 {
		t.Errorf("the node is %s in %q holding %+v, want it working in the session started", n.State, n.Session, r.run(id).Held)
	}
}

func TestASessionThatReadsDoneBetweenTurnsStillTakesAReply(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "cc"), "the task")
	r.answer(id, "impl", "Built it.")
	impl := r.node(id, "impl").Session
	r.h.Apply("claude", impl, func(s *hub.Session) { s.Status = hub.Done })
	r.e.Settle()
	if n := r.node(id, "impl"); n.State != workflow.Resting || n.Stuck != "" {
		t.Fatalf("a resting node whose session reads done is %s, stuck %q", n.State, n.Stuck)
	}

	r.answer(id, "rev", "No.\nCHANGES REQUIRED")
	if n := r.node(id, "impl"); n.State != workflow.Sending || n.Stuck != "" {
		t.Fatalf("with a reply queued for a session that reads done, the node is %s, stuck %q; want it sending and not stuck", n.State, n.Stuck)
	}
	r.answer(id, "impl", "Fixed it.")
	if n := r.node(id, "impl"); n.State != workflow.Resting || n.Entered != 2 {
		t.Errorf("after the reply's turn the node is %s, entered %d times", n.State, n.Entered)
	}
}

func TestAFinishedRunsItemSaysHowItEnded(t *testing.T) {
	r := newRig(t)
	reviewed := func(answer string) string {
		t.Helper()
		id := r.begin(r.ends(), "the task")
		r.answer(id, "impl", "Built it.")
		r.answer(id, "rev", answer)
		return id
	}
	for _, c := range []struct{ answer, outcome, end, ask, urgency string }{
		{"WORK APPROVED", workflow.OutcomeSuccess, "ok", `The run ended at "Approved".`, "whenever"},
		{"CHANGES REQUIRED", workflow.OutcomeFailure, "no", `The run ended at "Abandoned".`, "awaiting"},
	} {
		id := reviewed(c.answer)
		if run := r.run(id); run.State != workflow.Finished || run.Outcome != c.outcome || run.End != c.end {
			t.Errorf("after %q the run is %s, %q at %q", c.answer, run.State, run.Outcome, run.End)
		}
		if it, ok := r.item("run-" + id); !ok || it.Kind != hub.KindReview || it.Ask != c.ask || it.Urgency != c.urgency || it.Title != "Ends" {
			t.Errorf("after %q the item is %+v, %v", c.answer, it, ok)
		}
	}

	nowhere := func() (string, workflow.Held) {
		t.Helper()
		id := reviewed("Unsure.")
		if err := r.e.Choose(id, r.only(id, workflow.HeldPhrase).ID, ""); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		return id, r.only(id, workflow.HeldNowhere)
	}
	id, held := nowhere()
	it, ok := r.item("run-" + id + "-" + held.ID)
	if !ok || it.Ask != "Reviewer's response has nowhere to go. Say where to send it." || it.Kind != hub.KindHandoff || it.Urgency != "awaiting" || it.Held != held.ID {
		t.Errorf("what has nowhere to go is item %+v, %v", it, ok)
	}
	if err := r.e.Drop(id, held.ID); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if it, ok := r.item("run-" + id); !ok || it.Ask != "The run ended without reaching an end." || it.Urgency != "awaiting" || r.run(id).Outcome != workflow.OutcomeIncomplete {
		t.Errorf("the run that reached no end is item %+v, %v", it, ok)
	}

	id, held = nowhere()
	if err := r.e.Route("nope", held.ID, "", "ok"); !errors.Is(err, workflow.ErrNoSuchRun) {
		t.Errorf("routing in a run that is not there = %v", err)
	}
	if err := r.e.Route(id, "nope", "", "ok"); !errors.Is(err, workflow.ErrNoSuchHeld) {
		t.Errorf("routing what is not held = %v", err)
	}
	if err := r.e.Route(id, held.ID, "", "rev"); err == nil {
		t.Error("a response was routed to a node that is not an end")
	}
	if err := r.e.Route(id, held.ID, "", "ok"); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if run := r.run(id); run.Outcome != workflow.OutcomeSuccess || len(run.Reached) != 1 || run.Reached[0].Text != "Unsure." || run.Reached[0].Edge != "" {
		t.Errorf("routed to its end, the run is %q having reached %+v", run.Outcome, run.Reached)
	}
	if saved, ok := r.led.saved(id); !ok || saved.Outcome != workflow.OutcomeSuccess || saved.End != "ok" {
		t.Errorf("the run routed was saved %q at %q", saved.Outcome, saved.End)
	}
}

func TestReviewLoopKeepsOneConversationPerLane(t *testing.T) {
	r := newRig(t)
	w := kb.Workflow{Name: "Review loop", Entry: "implement",
		Lanes: []kb.Lane{{ID: "builder", Name: "Builder", Profile: r.id["oc"]}, {ID: "reviewer", Name: "Pre-Reviewer", Profile: r.id["cx"]}},
		Nodes: []kb.Node{
			{ID: "implement", Lane: "builder", Instructions: "Implement the change."},
			{ID: "review", Lane: "reviewer"},
			{ID: "fix", Lane: "builder", Instructions: "Address the feedback."},
			{ID: "recheck", Lane: "reviewer", Instructions: "Check the revision."},
			{ID: "ok", End: kb.EndSuccess},
		},
		Edges: []kb.Edge{
			{ID: "submit", From: "implement", To: "review", Handoff: r.id["review"], Limit: 1},
			{ID: "reject", From: "review", To: "fix", When: r.id["changes_required"], Handoff: r.id["fix"], Limit: 3},
			{ID: "approve", From: "review", To: "ok", When: r.id["work_approved"]},
			{ID: "resubmit", From: "fix", To: "recheck", Handoff: r.id["review"], Limit: 3},
			{ID: "rejectAgain", From: "recheck", To: "fix", When: r.id["changes_required"], Handoff: r.id["fix"], Limit: 3},
			{ID: "accept", From: "recheck", To: "ok", When: r.id["work_approved"]},
		},
	}
	id, problems, err := r.e.Begin(r.workflow(w), r.dir, "", "Add a cache", nil, true)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	builder := r.node(id, "implement").Session
	r.answer(id, "implement", "v1")
	reviewer := r.node(id, "review").Session
	r.answer(id, "review", "Missing eviction.\nCHANGES REQUIRED")
	if s := r.node(id, "fix").Session; s != builder || s == "" {
		t.Fatalf("repair session %q, want %q", s, builder)
	}
	r.answer(id, "fix", "v2")
	if s := r.node(id, "recheck").Session; s != reviewer || s == "" {
		t.Fatalf("recheck session %q, want %q", s, reviewer)
	}
	r.answer(id, "recheck", "WORK APPROVED")
	r.is(id, workflow.Finished)
	equal(t, "OpenCode starts", r.oc.texts(), []string{"Implement the change.\n\nAdd a cache"})
	equal(t, "Codex starts", r.cx.texts(), []string{review("v1")})
	equal(t, "continued turns", r.sent(), []string{
		builder + ": Address the feedback.\n\nFix: Missing eviction.\nCHANGES REQUIRED",
		reviewer + ": Check the revision.\n\n" + review("v2"),
	})
	run := r.run(id)
	if run.End != "ok" || run.Outcome != workflow.OutcomeSuccess || run.Sent["reject"] != 1 || run.Sent["resubmit"] != 1 {
		t.Errorf("unexpected review outcome %q at %q, handoffs %v", run.Outcome, run.End, run.Sent)
	}
}

func TestParallelHandoffsSerializeWithinOneLane(t *testing.T) {
	r := newRig(t)
	w := kb.Workflow{Name: "Parallel reviews", Entry: "submit",
		Lanes: []kb.Lane{{ID: "reviewer", Name: "Reviewer", Profile: r.id["oc"]}},
		Nodes: []kb.Node{{ID: "submit", Profile: r.id["oc"]}, {ID: "code", Lane: "reviewer"}, {ID: "tests", Lane: "reviewer"}},
		Edges: []kb.Edge{{ID: "a", From: "submit", To: "code", Handoff: r.id["plain"], Limit: 1}, {ID: "b", From: "submit", To: "tests", Handoff: r.id["plain"], Limit: 1}},
	}
	id := r.begin(r.workflow(w), "build")
	r.answer(id, "submit", "ready")
	session := r.node(id, "code").Session
	if n := r.node(id, "tests"); len(n.Waiting) != 1 || n.Session != "" || session == "" || session == r.node(id, "submit").Session {
		t.Fatalf("second review should wait, got %+v", n)
	}
	r.answer(id, "code", "reviewed code")
	if got := r.node(id, "tests").Session; got != session {
		t.Fatalf("second review session %q, want %q", got, session)
	}
	r.answer(id, "tests", "reviewed tests")
	r.is(id, workflow.Finished)
	equal(t, "starts", r.oc.texts(), []string{"build", "ready"})
	equal(t, "continuation", r.sent(), []string{session + ": ready"})
}
