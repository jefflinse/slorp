package workflow_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

// boundScenarios are runs begun from an open session, played start to end.
var boundScenarios = []struct {
	name string
	play func(*sim)
}{
	{"an always-edge hands the session's response on, and the reviewer's findings come back to the session", boundLoop},
	{"a phrase edge holds the response for the phrase", boundPhrase},
	{"a response that ends with the phrase an edge waits on goes along it", boundPhraseEnding},
	{"an edge into an end reaches it", boundIntoEnd},
	{"a node with no edge out has nowhere to go", boundNowhere},
	{"a cut response is read whole before it goes", boundCutRead},
	{"a cut response that cannot be read whole is held", boundCutUnread},
	{"the session's harness says what begins with a slash", boundSlash},
	{"stop stops the bound session only while it is at work", boundStop},
}

func TestRunsBegunFromASession(t *testing.T) {
	for _, sc := range boundScenarios {
		t.Run(sc.name, func(t *testing.T) { sc.play(newSim(t)) })
	}
}

func TestARunBegunFromASessionSavedAndLoadedBeforeEveryCallBehavesTheSame(t *testing.T) {
	for _, sc := range boundScenarios {
		t.Run(sc.name, func(t *testing.T) {
			plain, tripped := newSim(t), newSim(t)
			tripped.trip = true
			sc.play(plain)
			sc.play(tripped)
			if !reflect.DeepEqual(plain.all, tripped.all) {
				t.Errorf("acts differ:\n  plain %q\ntripped %q", plain.all, tripped.all)
			}
			if a, b := encode(t, plain.r), encode(t, tripped.r); a != b {
				t.Errorf("runs differ:\n  plain %s\ntripped %s", a, b)
			}
		})
	}
}

// isBound checks that a node is bound to the session s-mine, rests, and was
// never sent its first message.
func (s *sim) isBound(node string) {
	s.t.Helper()
	n := s.node(node)
	if !n.Bound || n.Session != "s-mine" || n.Name != "Mine" || n.Dir != "/mine" || n.Branch != "topic" || n.Job != "" {
		s.t.Errorf("%s is %+v, want it bound to the session", node, n)
	}
	if j := encode(s.t, s.r); !strings.Contains(j, `"bound":true`) {
		s.t.Errorf("the run says nothing of the node being bound: %s", j)
	}
}

func boundLoop(s *sim) {
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("impl", "opencode", "Built it."))
	s.took("start rev: " + review("Built it."))
	s.isBound("impl")
	if n := s.node("impl"); n.State != workflow.Resting || n.Entered != 0 || n.Message.Text != "" || len(n.Waiting) != 0 || n.Agent != "opencode" {
		s.t.Errorf("the entry, bound, is %+v; want it resting and sent nothing", n)
	}
	if s.node("rev").Bound || s.r.Delivered != 1 || s.r.Sent["go"] != 1 {
		s.t.Errorf("rev bound %v, delivered %d, sent %v", s.node("rev").Bound, s.r.Delivered, s.r.Sent)
	}
	s.answer("rev", "Nits.\nCHANGES REQUIRED")
	s.took("queue impl to mine: Fix: Nits.\nCHANGES REQUIRED")
	if n := s.node("impl"); n.State != workflow.Working || s.label(n.Message.ID) != "q1" || n.Entered != 1 {
		s.t.Errorf("the bound node is %+v, want the fix reached its session", n)
	}
	s.ends("impl", hub.Ended{Answer: "Typed by hand.", Outcome: hub.EndAnswered})
	s.took()
	s.answer("impl", "v2")
	s.took("queue rev: " + review("v2"))
	s.answer("rev", "WORK APPROVED")
	s.took()
	s.is(workflow.Finished)
	if !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 2, "back": 1}) || s.r.Delivered != 3 || s.node("impl").Entered != 1 {
		s.t.Errorf("sent %v, delivered %d, impl entered %d", s.r.Sent, s.r.Delivered, s.node("impl").Entered)
	}
}

func boundPhrase(s *sim) {
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("rev", "codex", "Looks fine to me."))
	s.took()
	s.isBound("rev")
	h := s.only(workflow.HeldPhrase)
	if h.Node != "rev" || h.Turn == nil || h.Turn.Response != "Looks fine to me." || !slices.Equal(h.Turn.Asked, []string{changes.ID}) {
		s.t.Fatalf("held %+v", h)
	}
	if n := s.node("impl"); n.State != workflow.Fresh || len(n.Waiting) != 0 {
		s.t.Errorf("the entry is %+v, want it sent nothing", n)
	}
	s.is(workflow.Running)
	s.choose(h.ID, changes.ID)
	s.took("start impl: Fix: Looks fine to me.")
	if s.r.Sent["back"] != 1 || s.r.Delivered != 1 {
		s.t.Errorf("sent %v, delivered %d", s.r.Sent, s.r.Delivered)
	}
}

func boundPhraseEnding(s *sim) {
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("rev", "codex", "Broken.\n**CHANGES REQUIRED**"))
	s.took("start impl: Fix: Broken.\n**CHANGES REQUIRED**")
	if len(s.r.Held) != 0 {
		s.t.Errorf("held %+v", s.r.Held)
	}
	s.answer("impl", "v2")
	s.took("queue rev to mine: " + review("v2"))
}

func boundIntoEnd(s *sim) {
	s.beginFrom(ending(2, kb.ThenAsk, "close"), "", mine("rev", "claude", "Looks right.\nWORK APPROVED"))
	s.took()
	s.ended(workflow.OutcomeSuccess, "ok")
	equal(s.t, "reached", reached(s), []string{"ok|rev|done|Result of Mine: Looks right.\nWORK APPROVED"})
	if s.node("impl").State != workflow.Fresh || s.r.Delivered != 0 || len(s.r.Sent) != 0 {
		s.t.Errorf("impl %s, delivered %d, sent %v", s.node("impl").State, s.r.Delivered, s.r.Sent)
	}
}

func boundNowhere(s *sim) {
	w := graph("Pair", []string{"a", "b"}, "a>b")
	w.Nodes = append(w.Nodes, kb.Node{ID: "ok", Label: "OK", End: kb.EndSuccess})
	s.beginFrom(w, "", mine("b", "opencode", "Done."))
	s.took()
	h := s.only(workflow.HeldNowhere)
	if h.Node != "b" || h.Turn == nil || h.Turn.Response != "Done." || h.Turn.Session != "Mine" {
		s.t.Errorf("held %+v", h)
	}
	s.is(workflow.Running)
	s.route(h.ID, "", "ok")
	s.ended(workflow.OutcomeSuccess, "ok")
}

// cutTail is a response a bridge cut to the end of it, unmarked.
var cutTail = strings.Repeat("y", hub.ReplyLimit-4) + "\nend"

func boundCutRead(s *sim) {
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("impl", "opencode", cutTail))
	s.took("read impl mine")
	if n := s.node("impl"); !n.Reading || n.State != workflow.Resting || n.Turn == nil || n.Turn.Response != cutTail {
		s.t.Errorf("impl is %+v, want it resting with its response being read", n)
	}
	s.is(workflow.Running)
	s.read("impl", "The whole of it.")
	s.took("start rev: " + review("The whole of it."))
	if n := s.node("impl"); n.Reading || n.Turn != nil {
		s.t.Errorf("impl is %+v once read", n)
	}
}

func boundCutUnread(s *sim) {
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("impl", "opencode", cutTail))
	s.took("read impl mine")
	s.unread("impl", "The record is gone.")
	s.took()
	h := s.only(workflow.HeldCut)
	if h.Node != "impl" || h.Edge != "go" || h.Text != review(cutTail) || h.Why != "The record is gone." || !h.Own {
		s.t.Errorf("held %+v", h)
	}
	s.is(workflow.Running)
}

func boundSlash(s *sim) {
	w := graph("Pair", []string{"a", "b"}, "a>b", "b>a")
	s.beginFrom(w, "", mine("a", "claude", "go"))
	s.took("start b: go")
	s.answer("b", "/compact now")
	s.took()
	if h := s.only(workflow.HeldFailed); h.Node != "a" || h.Text != "/compact now" || !strings.Contains(h.Why, `"/"`) {
		s.t.Errorf("held %+v, want the message to the session of Claude Code's held", h)
	}

	s = newSim(s.t)
	w.Nodes[0].Profile = "cc"
	s.beginFrom(w, "", mine("a", "opencode", "go"))
	s.answer("b", "/compact now")
	s.took("start b: go", "queue a to mine: /compact now")
	if len(s.r.Held) != 0 {
		s.t.Errorf("held %+v, want the message to the session of OpenCode's sent", s.r.Held)
	}
}

func boundStop(s *sim) {
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("impl", "opencode", "Built it."))
	s.stop()
	s.took("start rev: "+review("Built it."), "stop rev s-rev")

	s = newSim(s.t)
	s.beginFrom(loop(2, kb.ThenAsk), "", mine("impl", "opencode", "Built it."))
	s.answer("rev", "CHANGES REQUIRED")
	s.stop()
	s.took("start rev: "+review("Built it."), "queue impl to mine: Fix: CHANGES REQUIRED", "stop impl s-mine")
}

func TestTheFirstHandoffFromASessionIsFilledInFromIt(t *testing.T) {
	w := graph("Pair", []string{"a", "b"}, "a>b")
	w.Edges[0].Handoff = "vars"
	for _, tt := range []struct{ name, input, want string }{
		{"with no input", "", "start b: Done.|What I asked|Mine|/mine|topic||WORK APPROVED"},
		{"with an input", "the input", "start b: Done.|What I asked|Mine|/mine|topic|the input|WORK APPROVED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSim(t)
			s.beginFrom(w, tt.input, mine("a", "opencode", "Done."))
			s.took(tt.want)
			if s.r.Input != tt.input {
				t.Errorf("the run's input is %q, want %q", s.r.Input, tt.input)
			}
		})
	}
}

func TestARunIsBegunFromNoNodeThatIsAnEndOrNotOfTheWorkflow(t *testing.T) {
	for _, node := range []string{"ok", "nope"} {
		r, acts := workflow.BeginFrom("run1", ending(2, kb.ThenAsk, ""), know, "/work", "", "", mine(node, "opencode", "Done."), newSim(t).now)
		if len(acts) != 0 || len(r.Held) != 0 {
			t.Errorf("begun from %q: acts %+v, held %+v", node, acts, r.Held)
		}
		for id, n := range r.Nodes {
			if n.Bound || n.State != workflow.Fresh || len(n.Waiting) > 0 {
				t.Errorf("begun from %q, %s is %+v", node, id, n)
			}
		}
	}
}

func TestABoundNodeIsTakenToHaveBeenAskedForEachPhraseItsEdgesWaitOn(t *testing.T) {
	w := graph("Fan", []string{"a", "b", "c"}, "b>a", "b>c", "a>b")
	w.Edges[0].When, w.Edges[1].When, w.Edges[2].When = changes.ID, changes.ID, "ph3"
	w.Edges = append(w.Edges, kb.Edge{ID: "b>c2", From: "b", To: "c", Handoff: "plain", When: approved.ID, Limit: 1, Then: kb.ThenAsk})
	s := newSim(t)
	s.beginFrom(w, "", mine("b", "opencode", "Hmm."))
	if h := s.only(workflow.HeldPhrase); !slices.Equal(h.Turn.Asked, []string{changes.ID, approved.ID}) {
		t.Errorf("asked %v, want each phrase the edges out of it wait on, once", h.Turn.Asked)
	}
}

func TestARunLetsGoOfASessionGivenToAnotherAndNeverReachesItAgain(t *testing.T) {
	r := workflow.Run{ID: "r1", State: workflow.Paused, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}}},
		Nodes: map[string]*workflow.NodeRun{
			"a": {State: workflow.Working, Session: "s1", Job: "j1"},
			"b": {State: workflow.Starting, Job: "j1"},
			"c": {State: workflow.Sending, Session: "s1", MayHaveBegun: true},
			"d": {State: workflow.Working, Session: "other", Message: workflow.Message{SentAt: heard.Add(time.Hour)}},
			"e": {State: workflow.Starting, Session: "s2", Job: "j1"},
		}}
	r = workflow.LetGo(r, "s1", "j1")
	for id, want := range map[string]workflow.NodeRun{
		"a": {State: workflow.Resting}, "b": {State: workflow.Fresh}, "c": {State: workflow.Resting},
		"d": {State: workflow.Working, Session: "other", Message: workflow.Message{SentAt: heard.Add(time.Hour)}}, "e": {State: workflow.Starting, Session: "s2", Job: "j1"},
	} {
		if got := *r.Nodes[id]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s is %+v, want %+v", id, got, want)
		}
	}
	stopped, acts := workflow.Stop(r, map[string]workflow.Seen{"d": {Listed: true, Session: "other", Heard: heard}}, time.Now())
	if want := []workflow.Act{{Do: workflow.DoStop, Node: "d", Session: "other", Agent: kb.EngineClaude}}; !reflect.DeepEqual(acts, want) {
		t.Errorf("stopping it did %+v, want %+v", acts, want)
	}
	if _, acts := workflow.Started(stopped, "b", "s1", "j1", time.Now()); len(acts) > 0 {
		t.Errorf("its start returning did %+v", acts)
	}
	if _, acts := workflow.Step(stopped, map[string]workflow.Seen{"b": {Listed: true, Session: "s1"}}, time.Now()); slices.ContainsFunc(acts, func(a workflow.Act) bool { return a.Node == "b" }) {
		t.Errorf("seeing the session did %+v", acts)
	}
}

func TestStopStopsOnlyASessionSeenInTheRunsTurn(t *testing.T) {
	now := heard.Add(time.Hour)
	sent := now.Add(-time.Second)
	working := workflow.NodeRun{State: workflow.Working, Session: "s1", Job: "j1", Message: workflow.Message{ID: "m1", SentAt: sent}}
	long := working
	long.Message.SentAt = now.Add(-time.Hour / 2)
	inTurn := workflow.Seen{Listed: true, Heard: heard}
	for _, tt := range []struct {
		name  string
		n     workflow.NodeRun
		s     workflow.Seen
		stop  bool
		state string
		stuck string
	}{
		{"working, its session in its turn", working, inTurn, true, workflow.Resting, ""},
		{"working, its session not yet listed", working, workflow.Seen{Closed: true}, false, workflow.Working, ""},
		{"working, its session not listed for long", long, workflow.Seen{Closed: true}, false, workflow.Resting, workflow.StuckClosed},
		{"working, its session idle", working, workflow.Seen{Listed: true, Idle: true, Heard: heard}, false, workflow.Resting, ""},
		{"working, its turn ended", working, workflow.Seen{Listed: true, Heard: heard, Ends: []hub.Ended{{Turn: "t1", Replies: []string{"m1"}}}}, false, workflow.Resting, ""},
		{"working, its message sent before every end was heard", working, workflow.Seen{Listed: true, Heard: sent.Add(time.Second)}, false, workflow.Resting, workflow.StuckUntold},
		{"working, its ends not heard", working, workflow.Seen{Listed: true}, false, workflow.Resting, workflow.StuckUntold},
		{"working, its first message perhaps not gone", workflow.NodeRun{State: workflow.Working, Session: "s1", MayHaveBegun: true, Message: working.Message}, inTurn, false, workflow.Resting, workflow.StuckUntold},
		{"its turn may have begun, its session in one", workflow.NodeRun{State: workflow.Sending, Session: "s1", MayHaveBegun: true, Message: workflow.Message{SentAt: sent}}, inTurn, false, workflow.Resting, workflow.StuckUntold},
		{"its turn may have begun, its session idle", workflow.NodeRun{State: workflow.Sending, Session: "s1", MayHaveBegun: true}, workflow.Seen{Listed: true, Idle: true}, false, workflow.Resting, ""},
	} {
		r := workflow.Run{ID: "r1", State: workflow.Paused, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a", Profile: "oc"}}}, Profiles: know.Profiles,
			Nodes: map[string]*workflow.NodeRun{"a": &tt.n}}
		stopped, acts := workflow.Stop(r, map[string]workflow.Seen{"a": tt.s}, now)
		want := []workflow.Act{{Do: workflow.DoStop, Node: "a", Session: "s1", Job: "j1", Agent: kb.EngineOpenCode}}
		if !tt.stop {
			want = nil
		}
		if !reflect.DeepEqual(acts, want) {
			t.Errorf("%s: did %+v, want %+v", tt.name, acts, want)
		}
		if n := stopped.Nodes["a"]; n.State != tt.state || n.Stuck != tt.stuck || n.State == workflow.Resting && n.MayHaveBegun {
			t.Errorf("%s: the node is %s, stuck %q, may have begun %v; want it %s, stuck %q", tt.name, n.State, n.Stuck, n.MayHaveBegun, tt.state, tt.stuck)
		}
	}
}

func TestStopLeavesANodeWhoseTurnTheRunKeptNoLongerReading(t *testing.T) {
	r := workflow.Run{ID: "r1", State: workflow.Running, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}},
		Nodes: map[string]*workflow.NodeRun{"a": {State: workflow.Working, Session: "s1", Reading: true, Turn: &workflow.Turn{Response: "…the end"}, Message: workflow.Message{ID: "m1", SentAt: heard.Add(time.Hour)}}}}
	stopped, acts := workflow.Stop(r, map[string]workflow.Seen{"a": {Listed: true, Heard: heard}}, heard.Add(time.Hour))
	if n := stopped.Nodes["a"]; len(acts) > 0 || n.State != workflow.Resting || n.Reading || n.Stuck != "" {
		t.Errorf("the node is %s, reading %v, stuck %q, and did %+v; want it resting, reading no more", n.State, n.Reading, n.Stuck, acts)
	}
}

func TestAStoppedRunGivesUpOnAStartNeverListedAMinuteAfterItReturned(t *testing.T) {
	returned := heard.Add(time.Hour)
	stopped := func() workflow.Run {
		r := workflow.Run{ID: "r1", State: workflow.Stopped, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}},
			Nodes: map[string]*workflow.NodeRun{"a": {State: workflow.Starting, Message: workflow.Message{ID: "m1", SentAt: returned.Add(-time.Minute)}}}}
		r, _ = workflow.Started(r, "a", "", "j1", returned)
		return r
	}
	for _, tt := range []struct {
		name  string
		s     workflow.Seen
		at    time.Duration
		state string
	}{
		{"within the minute", workflow.Seen{}, 30 * time.Second, workflow.Starting},
		{"past the minute", workflow.Seen{}, 61 * time.Second, workflow.Resting},
		{"past the minute, its start not yet kept", workflow.Seen{Launching: true}, 61 * time.Second, workflow.Starting},
	} {
		r, acts := workflow.Step(stopped(), map[string]workflow.Seen{"a": tt.s}, returned.Add(tt.at))
		if n := r.Nodes["a"]; n.State != tt.state || len(acts) > 0 {
			t.Errorf("%s: the node is %s and did %+v, want it %s", tt.name, n.State, acts, tt.state)
		}
		if n := r.Nodes["a"]; n.State == workflow.Resting && n.Stuck != workflow.StuckUntold {
			t.Errorf("%s: the node rests stuck %q, want %q", tt.name, n.Stuck, workflow.StuckUntold)
		}
	}
}

func TestStopTakesAPromptForTheRunsOnlyWhenItIsTheRunsMessageWholeOrCut(t *testing.T) {
	long := strings.Repeat("x", hub.PromptLimit+10)
	wide := strings.Repeat("😀", hub.PromptLimit)
	for _, tt := range []struct {
		name, agent, message, prompt string
		stop                         bool
	}{
		{"the run's message", "claude", "Fix: CHANGES REQUIRED", "Fix: CHANGES REQUIRED", true},
		{"a prompt the run's message begins with, typed by hand", "claude", "Fix: CHANGES REQUIRED", "Fix", false},
		{"the run's message cut where OpenCode's bridge cuts it", "opencode", long, long[:hub.PromptLimit], true},
		{"the run's message cut and marked", "claude", long, long[:hub.PromptLimit] + "…", true},
		{"the run's message cut by its UTF-16 units", "opencode", wide, wide[:len(wide)/2], true},
		{"another prompt cut and marked", "claude", long, strings.Repeat("y", hub.PromptLimit) + "…", false},
		{"a prompt typed by hand ending in a mark", "claude", "Fix: CHANGES REQUIRED", "Fix…", false},
		{"the run's message cut, not marked, on an agent that marks a cut", "claude", long, long[:hub.PromptLimit], false},
	} {
		sent := heard.Add(time.Hour)
		r := workflow.Run{ID: "r1", State: workflow.Running, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a", Profile: "oc"}}}, Profiles: know.Profiles,
			Nodes: map[string]*workflow.NodeRun{"a": {State: workflow.Working, Session: "s1", Message: workflow.Message{ID: "m1", Text: tt.message, SentAt: sent}}}}
		_, acts := workflow.Stop(r, map[string]workflow.Seen{"a": {Listed: true, Heard: heard, Agent: tt.agent, Prompt: tt.prompt, Prompted: sent.Add(time.Second)}}, sent.Add(time.Minute))
		if stopped := len(acts) > 0; stopped != tt.stop {
			t.Errorf("%s: stopped %v, want %v", tt.name, stopped, tt.stop)
		}
	}
}

func TestAStartTriedAgainIsNotTakenAsUnsureAsTheOneBeforeIt(t *testing.T) {
	s := newSim(t)
	s.later["one"] = true
	s.begin(graph("One", []string{"one"}), task)
	s.call("StartedUnknown", func(r workflow.Run) (workflow.Run, []workflow.Act) {
		return workflow.StartedUnknown(r, "one", "", "job-1", s.now)
	})
	s.seen["one"] = workflow.Seen{Taken: true}
	s.settle()
	if n := s.node("one"); n.State != workflow.Fresh || n.MayHaveBegun {
		t.Fatalf("one is %s, may have begun %v; want it fresh and nothing unsure kept", n.State, n.MayHaveBegun)
	}
	delete(s.seen, "one")
	h := s.only(workflow.HeldFailed)
	s.send(h.ID, h.Text)
	s.started("one", "s-one", "")
	if n := s.node("one"); n.State != workflow.Working || n.MayHaveBegun {
		t.Errorf("tried again, one is %s, may have begun %v; want it working and its first message known to have gone", n.State, n.MayHaveBegun)
	}
}

func TestStopLeavesASessionThatBeganATurnSinceTheRunsMessageTellingNoPrompt(t *testing.T) {
	sent := heard.Add(time.Hour)
	prompted := sent.Add(time.Second)
	for _, tt := range []struct {
		name   string
		turned time.Time
		untold bool
		stop   bool
	}{
		{"the turn the run's message began", prompted, false, true},
		{"the turn the run's message began, told after the roster read its prompt", prompted.Add(time.Minute), false, true},
		{"no turn start told", time.Time{}, false, true},
		{"a turn begun since, telling no prompt", prompted.Add(time.Minute), true, false},
	} {
		r := workflow.Run{ID: "r1", State: workflow.Running, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a", Profile: "oc"}}}, Profiles: know.Profiles,
			Nodes: map[string]*workflow.NodeRun{"a": {State: workflow.Working, Session: "s1", Message: workflow.Message{ID: "m1", Text: "Fix: CHANGES REQUIRED", SentAt: sent}}}}
		seen := workflow.Seen{Listed: true, Heard: heard, Agent: "claude", Prompt: "Fix: CHANGES REQUIRED", Prompted: prompted, Turned: tt.turned, Untold: tt.untold}
		_, acts := workflow.Stop(r, map[string]workflow.Seen{"a": seen}, sent.Add(time.Hour))
		if stopped := len(acts) > 0; stopped != tt.stop {
			t.Errorf("%s: stopped %v, want %v", tt.name, stopped, tt.stop)
		}
	}
}
