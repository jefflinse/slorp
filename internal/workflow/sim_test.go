package workflow_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

const task = "the task"

// heard is when the sim's sessions have had every end of their turns heard
// since, before any run of its begins.
var heard = time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)

var know = kb.Knowledge{
	Profiles: []kb.Profile{
		{ID: "oc", Name: "OpenCode", Engine: kb.EngineOpenCode},
		{ID: "cc", Name: "Claude Code", Engine: kb.EngineClaude},
		{ID: "spare", Name: "Spare", Engine: kb.EngineCodex},
	},
	Handoffs: []kb.Handoff{
		{ID: "open", Name: "Open", Text: "Do {{input}} in {{directory}}."},
		{ID: "review", Name: "Review", Text: "Review: {{response}}\nEnd with {{phrases.changes_required}} or {{phrases.work_approved}}."},
		{ID: "fix", Name: "Fix", Text: "Fix: {{response}}"},
		{ID: "plain", Name: "Plain", Text: "{{response}}"},
		{ID: "vars", Name: "Vars", Text: "{{response}}|{{prompt}}|{{session}}|{{directory}}|{{branch}}|{{input}}|{{phrases.work_approved}}"},
		{ID: "spare", Name: "Spare", Text: "{{phrases.spare}}"},
		{ID: "close", Name: "Close", Text: "Result of {{session}}: {{response}}"},
	},
	Phrases: []kb.Phrase{changes, approved, {ID: "ph3", Name: "spare", Text: "SPARE"}},
}

func review(response string) string {
	return "Review: " + response + "\nEnd with CHANGES REQUIRED or WORK APPROVED."
}

// loop is an implementer and a reviewer: the implementer's work goes to
// review, and the review back to the implementer when it requires changes,
// back times on its own and then as then says.
func loop(back int, then string) kb.Workflow {
	return kb.Workflow{
		ID: "w1", Name: "Loop", Entry: "impl", Opening: "open",
		Nodes: []kb.Node{{ID: "impl", Label: "Implementer", Profile: "oc"}, {ID: "rev", Label: "Reviewer", Profile: "oc"}},
		Edges: []kb.Edge{
			{ID: "go", From: "impl", To: "rev", Handoff: "review", Limit: 3, Then: kb.ThenAsk},
			{ID: "back", From: "rev", To: "impl", Handoff: "fix", When: changes.ID, Limit: back, Then: then},
		},
	}
}

// ending is the loop with an end, Approved, that an approval reaches through
// the closing handoff, and one for failure, Abandoned, that nothing leads to.
func ending(back int, then, closing string) kb.Workflow {
	w := loop(back, then)
	w.Nodes = append(w.Nodes, kb.Node{ID: "ok", Label: "Approved", End: kb.EndSuccess}, kb.Node{ID: "no", Label: "Abandoned", End: kb.EndFailure})
	w.Edges = append(w.Edges, kb.Edge{ID: "done", From: "rev", To: "ok", Handoff: closing, When: approved.ID})
	return w
}

// branches is a split into a and b, each leading always to an end, x and y,
// of the kinds given.
func branches(x, y string) kb.Workflow {
	w := graph("Branches", []string{"split", "a", "b"}, "split>a", "split>b")
	w.Nodes = append(w.Nodes, kb.Node{ID: "x", Label: "X", End: x}, kb.Node{ID: "y", Label: "Y", End: y})
	w.Edges = append(w.Edges, kb.Edge{ID: "a>x", From: "a", To: "x"}, kb.Edge{ID: "b>y", From: "b", To: "y"})
	return w
}

// graph returns a workflow of nodes on OpenCode, the first its entry and each
// written "+id" gathering, joined by edges written "from>to" that hand the
// response on as it is, always, once on their own and then asking.
func graph(name string, nodes []string, edges ...string) kb.Workflow {
	w := kb.Workflow{ID: "w2", Name: name}
	for _, n := range nodes {
		id, gather := strings.CutPrefix(n, "+")
		w.Nodes = append(w.Nodes, kb.Node{ID: id, Label: strings.ToUpper(id), Profile: "oc", Gather: gather})
	}
	w.Entry = w.Nodes[0].ID
	for _, e := range edges {
		from, to, _ := strings.Cut(e, ">")
		w.Edges = append(w.Edges, kb.Edge{ID: e, From: from, To: to, Handoff: "plain", Limit: 1, Then: kb.ThenAsk})
	}
	return w
}

// sim drives a run as the engine does: it performs each act the run asks for
// and feeds the result back. Of every call it checks that the run given is
// left as it was and, of Step, that Step given its own run with the same seen
// does nothing more.
type sim struct {
	t        *testing.T
	r        workflow.Run
	now      time.Time
	seen     map[string]workflow.Seen
	log, all []string
	// trip has the run saved as JSON and loaded again before every call.
	trip bool
	// fail is why a node's next start or queue fails; jobs are nodes whose
	// sessions are known by job until listed; keep are nodes whose replies
	// stay queued; later are nodes whose starts and queues the test answers.
	fail              map[string]string
	jobs, keep, later map[string]bool
	starts            map[string]workflow.Act
	replies, turns    int
	// labels names each reply the run queued q1, q2 and on, in the order it
	// asked for them to be queued, and replyOf is the reply whose state a
	// node's seen tells.
	labels, replyOf map[string]string
}

func newSim(t *testing.T) *sim {
	return &sim{
		t: t, now: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), seen: map[string]workflow.Seen{},
		fail: map[string]string{}, jobs: map[string]bool{}, keep: map[string]bool{}, later: map[string]bool{},
		starts: map[string]workflow.Act{}, labels: map[string]string{}, replyOf: map[string]string{},
	}
}

func encode(t *testing.T, r workflow.Run) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func decode(t *testing.T, s string) workflow.Run {
	t.Helper()
	var r workflow.Run
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *sim) begin(w kb.Workflow, input string) {
	s.t.Helper()
	s.r = workflow.Begin("run1", w, know, "/work", "e1", input, s.now)
	s.settle()
}

// mine is an open session of agent's, its latest response said in answer to
// "What I asked", bound to node.
func mine(node, agent, response string) workflow.Binding {
	return workflow.Binding{Node: node, Session: "s-mine", Agent: agent, Name: "Mine", Dir: "/mine", Branch: "topic",
		Prompt: "What I asked", Response: response}
}

// beginFrom begins a run of w from the open session b names, listed as its
// agent lists it, with input.
func (s *sim) beginFrom(w kb.Workflow, input string, b workflow.Binding) {
	s.t.Helper()
	s.seen[b.Node] = workflow.Seen{Listed: true, Session: b.Session, Name: b.Name, Dir: b.Dir, Branch: b.Branch, Heard: heard}
	s.call("BeginFrom", func(workflow.Run) (workflow.Run, []workflow.Act) {
		return workflow.BeginFrom("run1", w, know, "/work", "e1", input, b, s.now)
	})
	s.settle()
}

func (s *sim) call(name string, f func(workflow.Run) (workflow.Run, []workflow.Act)) {
	s.t.Helper()
	in := s.r
	if s.trip {
		in = decode(s.t, encode(s.t, in))
	}
	before := encode(s.t, in)
	out, acts := f(in)
	if encode(s.t, in) != before {
		s.t.Fatalf("%s changed the run it was given", name)
	}
	s.r, s.now = out, s.now.Add(time.Second)
	s.perform(acts)
}

func (s *sim) step() {
	s.t.Helper()
	s.call("Step", func(r workflow.Run) (workflow.Run, []workflow.Act) {
		out, acts := workflow.Step(r, s.seeing(r), s.now)
		again, more := workflow.Step(out, s.seeing(out), s.now)
		if len(more) > 0 || encode(s.t, again) != encode(s.t, out) {
			s.t.Fatalf("Step given its own run did more: %+v", more)
		}
		return out, acts
	})
}

// seeing returns what is seen of r's nodes, each reply's state told only of
// the reply it is the state of.
func (s *sim) seeing(r workflow.Run) map[string]workflow.Seen {
	out := map[string]workflow.Seen{}
	for node, seen := range s.seen {
		if n := r.Nodes[node]; n != nil && n.Message.ID != s.replyOf[node] {
			seen.Reply, seen.Reason = "", ""
		}
		out[node] = seen
	}
	return out
}

// settle steps the run until nothing changes.
func (s *sim) settle() {
	s.t.Helper()
	for range 20 {
		before, acted := encode(s.t, s.r), len(s.all)
		s.step()
		if encode(s.t, s.r) == before && len(s.all) == acted {
			return
		}
	}
	s.t.Fatal("the run never settled")
}

func (s *sim) perform(acts []workflow.Act) {
	s.t.Helper()
	for _, a := range acts {
		line := a.Do + " " + a.Node
		switch a.Do {
		case workflow.DoStart:
			line += ": " + a.Text
		case workflow.DoQueue:
			s.labels[a.Reply] = fmt.Sprintf("q%d", len(s.labels)+1)
			if a.Session == "s-mine" {
				line += " to mine"
			}
			line += ": " + a.Text
		case workflow.DoRead:
			if a.Session == "s-mine" {
				line += " mine"
			}
		case workflow.DoCancel:
			line += " " + s.label(a.Reply)
		case workflow.DoStop:
			line += " " + a.Session
		}
		s.log, s.all = append(s.log, line), append(s.all, line)
		switch {
		case a.Do == workflow.DoStart:
			s.starts[a.Node] = a
			if !s.later[a.Node] {
				s.start(a)
			}
		case a.Do == workflow.DoQueue && !s.later[a.Node]:
			s.queue(a)
		}
	}
}

func (s *sim) start(a workflow.Act) {
	s.t.Helper()
	if why, ok := s.fail[a.Node]; ok {
		delete(s.fail, a.Node)
		s.call("StartFailed", func(r workflow.Run) (workflow.Run, []workflow.Act) {
			return workflow.StartFailed(r, a.Node, why, s.now), nil
		})
		return
	}
	if s.jobs[a.Node] {
		s.started(a.Node, "", "job-"+a.Node)
		return
	}
	s.seen[a.Node] = s.session(a.Node)
	s.started(a.Node, "s-"+a.Node, "")
}

func (s *sim) queue(a workflow.Act) {
	s.t.Helper()
	if why, ok := s.fail[a.Node]; ok {
		delete(s.fail, a.Node)
		s.call("QueueFailed", func(r workflow.Run) (workflow.Run, []workflow.Act) {
			return workflow.QueueFailed(r, a.Node, why, s.now), nil
		})
		return
	}
	seen := s.seen[a.Node]
	s.replyOf[a.Node] = a.Reply
	seen.Reply, seen.Reason = hub.Delivered, ""
	if s.keep[a.Node] {
		seen.Reply = hub.Queued
	}
	s.seen[a.Node] = seen
	s.queued(a.Node, a.Reply)
}

// unnamed has a node's reply be as a run saved before replies were named
// before they were queued keeps one that is not yet queued: with no id.
func (s *sim) unnamed(node string) {
	s.r = decode(s.t, encode(s.t, s.r))
	s.r.Nodes[node].Message.ID = ""
}

// label returns what the sim calls the reply by that id.
func (s *sim) label(id string) string {
	return cmp.Or(s.labels[id], id)
}

func (s *sim) session(node string) workflow.Seen {
	return workflow.Seen{Listed: true, Session: "s-" + node, Name: s.starts[node].Name, Dir: "/work", Branch: "main", Heard: heard}
}

// list has a node's session listed, as its agent lists one started by job.
func (s *sim) list(node string) {
	s.t.Helper()
	s.seen[node] = s.session(node)
	s.settle()
}

func (s *sim) started(node, id, job string) {
	s.t.Helper()
	s.call("Started", func(r workflow.Run) (workflow.Run, []workflow.Act) { return workflow.Started(r, node, id, job, s.now) })
}

func (s *sim) queued(node, id string) {
	s.t.Helper()
	s.call("Queued", func(r workflow.Run) (workflow.Run, []workflow.Act) { return workflow.Queued(r, node, id) })
}

// own returns the end of the turn a node's message began, answered.
func (s *sim) own(node, answer string) hub.Ended {
	m := s.r.Nodes[node].Message
	return hub.Ended{Replies: []string{m.ID}, Prompt: m.Text, Answer: answer, Outcome: hub.EndAnswered}
}

// ends has turns of a node's session end, each at now unless it says, and
// settles the run.
func (s *sim) ends(node string, ends ...hub.Ended) {
	s.t.Helper()
	seen := s.seen[node]
	for _, e := range ends {
		s.turns++
		e.Turn = fmt.Sprintf("t%d", s.turns)
		if e.At.IsZero() {
			e.At = s.now
		}
		seen.Ends = append(seen.Ends, e)
	}
	s.seen[node] = seen
	s.settle()
}

// delivered has a node's reply be seen to have reached its session, and
// settles the run.
func (s *sim) delivered(node string) {
	s.t.Helper()
	seen := s.seen[node]
	seen.Reply = hub.Delivered
	s.seen[node], s.replyOf[node] = seen, s.r.Nodes[node].Message.ID
	s.settle()
}

func (s *sim) answer(node, answer string) {
	s.t.Helper()
	s.ends(node, s.own(node, answer))
}

func (s *sim) try(name string, f func(workflow.Run) (workflow.Run, []workflow.Act, error)) error {
	s.t.Helper()
	var err error
	s.call(name, func(r workflow.Run) (workflow.Run, []workflow.Act) {
		out, acts, e := f(r)
		if err = e; e != nil && (len(acts) > 0 || encode(s.t, out) != encode(s.t, r)) {
			s.t.Errorf("%s refused and did something all the same", name)
		}
		return out, acts
	})
	return err
}

func (s *sim) must(name string, f func(workflow.Run) (workflow.Run, []workflow.Act, error)) {
	s.t.Helper()
	if err := s.try(name, f); err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
}

func (s *sim) send(held, text string) {
	s.t.Helper()
	s.must("Send", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Send(r, held, text, s.now) })
}

func (s *sim) drop(held string) {
	s.t.Helper()
	s.must("Drop", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Drop(r, held, s.now) })
}

func (s *sim) choose(held, phrase string) {
	s.t.Helper()
	s.must("Choose", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.Choose(r, held, phrase, s.now)
	})
}

func (s *sim) route(held, edge, end string) {
	s.t.Helper()
	s.must("Route", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.Route(r, held, edge, end, s.now)
	})
}

func (s *sim) latest(node, text string) {
	s.t.Helper()
	s.must("UseLatest", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.UseLatest(r, node, text, s.now)
	})
}

func (s *sim) read(node, whole string) {
	s.t.Helper()
	s.call("Read", func(r workflow.Run) (workflow.Run, []workflow.Act) { return workflow.Read(r, node, whole, s.now) })
}

func (s *sim) unread(node, why string) {
	s.t.Helper()
	s.call("ReadFailed", func(r workflow.Run) (workflow.Run, []workflow.Act) { return workflow.ReadFailed(r, node, why, s.now) })
}

func (s *sim) stop() {
	s.t.Helper()
	s.call("Stop", func(r workflow.Run) (workflow.Run, []workflow.Act) { return workflow.Stop(r, s.seen, s.now) })
}

func (s *sim) pause() {
	s.t.Helper()
	s.call("Pause", workflow.Pause)
}

func (s *sim) cancelled(node string, ok bool) {
	s.t.Helper()
	s.call("Cancelled", func(r workflow.Run) (workflow.Run, []workflow.Act) { return workflow.Cancelled(r, node, ok) })
}

// took checks the acts since it was last called.
func (s *sim) took(want ...string) {
	s.t.Helper()
	if !slices.Equal(s.log, want) {
		s.t.Errorf("acts:\n got %q\nwant %q", s.log, want)
	}
	s.log = nil
}

func (s *sim) is(state string) {
	s.t.Helper()
	if s.r.State != state {
		s.t.Errorf("the run is %s, want %s", s.r.State, state)
	}
}

// only returns the one thing the run holds, which must be of that kind.
func (s *sim) only(kind string) workflow.Held {
	s.t.Helper()
	if len(s.r.Held) != 1 || s.r.Held[0].Kind != kind {
		s.t.Fatalf("held %+v, want one of kind %s", s.r.Held, kind)
	}
	return s.r.Held[0]
}

func (s *sim) node(id string) *workflow.NodeRun {
	return s.r.Nodes[id]
}
