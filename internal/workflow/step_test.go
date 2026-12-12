package workflow_test

import (
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

// plainID is an id an agent can keep wherever it keeps a name or a path.
var plainID = regexp.MustCompile(`^[a-z0-9]{8,64}$`)

// scenarios are runs played start to end, each checking itself as it goes.
var scenarios = []struct {
	name string
	play func(*sim)
}{
	{"the loop ends on an approval in round one", loopApproved},
	{"the loop holds at its limit and goes on when sent", loopHeld},
	{"the separate aggregator is delivered to once", gatherSeparate},
	{"a gather waits for a late branch and a stuck one, and not one that never goes", gatherLateNeverStuck},
	{"the re-entrant coordinator finishes after its second turn", gatherReentrant},
	{"a cut answer is read whole", cutRead},
	{"a cut answer that cannot be read whole is held", cutUnread},
	{"a failed start and a dropped reply are tried again", failedAndRetried},
	{"messages wait behind a turn and behind one that failed", waitingBehind},
	{"the loop reaches its success end on an approval", endApproved},
	{"a failure end reached first outranks a success end reached after, once the other branch finishes", failureFirst},
	{"a response with nowhere to go is routed along an edge to a node", routedAlong},
	{"a cut response on an edge into an end is held and sent", cutIntoEnd},
	{"an edge that stops at its limit loses its handoff, and the run ends incomplete", lostAtLimit},
}

func TestScenarios(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) { sc.play(newSim(t)) })
	}
}

func TestARunSavedAndLoadedBeforeEveryCallBehavesTheSame(t *testing.T) {
	for _, sc := range scenarios {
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

func loopApproved(s *sim) {
	s.begin(loop(2, kb.ThenAsk), task)
	s.took("start impl: Do the task in /work.")
	s.answer("impl", "Built it.")
	s.took("start rev: " + review("Built it."))
	s.answer("rev", "Looks right.\n**WORK APPROVED**")
	s.took()
	s.is(workflow.Finished)
	if s.r.EndedAt.IsZero() || len(s.r.Held) != 0 {
		s.t.Errorf("finished at %v holding %+v", s.r.EndedAt, s.r.Held)
	}
	if s.node("impl").Entered != 1 || s.node("rev").Entered != 1 || !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 1}) || s.r.Delivered != 1 {
		s.t.Errorf("entered %d and %d, sent %v, delivered %d", s.node("impl").Entered, s.node("rev").Entered, s.r.Sent, s.r.Delivered)
	}
	for _, key := range []string{`"reached"`, `"lost"`, `"outcome"`, `"end"`} {
		if j := encode(s.t, s.r); strings.Contains(j, key) {
			s.t.Errorf("a run of a workflow with no end has %s: %s", key, j)
		}
	}
}

// reached is what ends a run came to, as end, node, edge and text, each
// having said when.
func reached(s *sim) []string {
	s.t.Helper()
	out := []string{}
	for _, r := range s.r.Reached {
		if r.At.IsZero() {
			s.t.Errorf("the end %s was reached at no time", r.End)
		}
		out = append(out, r.End+"|"+r.Node+"|"+r.Edge+"|"+r.Text)
	}
	return out
}

// lost is what a run lost, as kind, node and edge.
func lost(s *sim) []string {
	out := []string{}
	for _, l := range s.r.Lost {
		out = append(out, l.Kind+"|"+l.Node+"|"+l.Edge)
	}
	return out
}

// ended checks how a run ended.
func (s *sim) ended(outcome, end string) {
	s.t.Helper()
	s.is(workflow.Finished)
	if s.r.Outcome != outcome || s.r.End != end {
		s.t.Errorf("the run ended %q at %q, want %q at %q", s.r.Outcome, s.r.End, outcome, end)
	}
}

func endApproved(s *sim) {
	s.begin(ending(2, kb.ThenAsk, "close"), task)
	s.answer("impl", "Built it.")
	s.answer("rev", "Looks right.\nWORK APPROVED")
	s.took("start impl: Do the task in /work.", "start rev: "+review("Built it."))
	s.ended(workflow.OutcomeSuccess, "ok")
	equal(s.t, "reached", reached(s), []string{"ok|rev|done|Result of Loop · Reviewer: Looks right.\nWORK APPROVED"})
	if !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 1}) || s.r.Delivered != 1 || len(s.r.Held) != 0 || len(s.r.Lost) != 0 {
		s.t.Errorf("sent %v, delivered %d, held %+v, lost %+v", s.r.Sent, s.r.Delivered, s.r.Held, s.r.Lost)
	}
	if n := s.node("ok"); n.State != workflow.Fresh || n.Entered != 0 || len(n.Waiting) != 0 || n.Message.Text != "" {
		s.t.Errorf("the end is %+v, want it untouched", n)
	}
}

func failureFirst(s *sim) {
	s.begin(branches(kb.EndSuccess, kb.EndFailure), task)
	s.answer("split", "go")
	s.answer("b", "bad")
	s.took("start split: the task", "start a: go", "start b: go")
	s.is(workflow.Running)
	if s.node("a").State != workflow.Working || s.r.Outcome != "" {
		s.t.Errorf("with a still at work, a is %s and the run's outcome %q", s.node("a").State, s.r.Outcome)
	}
	s.answer("a", "good")
	s.took()
	s.ended(workflow.OutcomeFailure, "y")
	equal(s.t, "reached", reached(s), []string{"y|b|b>y|bad", "x|a|a>x|good"})
}

func routedAlong(s *sim) {
	s.begin(ending(2, kb.ThenAsk, "close"), task)
	s.answer("impl", "v1")
	s.answer("rev", "Unsure.")
	s.choose(s.only(workflow.HeldPhrase).ID, "")
	s.took("start impl: Do the task in /work.", "start rev: "+review("v1"))
	h := s.only(workflow.HeldNowhere)
	if h.Node != "rev" || h.Edge != "" || h.Turn == nil || h.Turn.Response != "Unsure." {
		s.t.Fatalf("held %+v", h)
	}
	s.is(workflow.Running)
	s.route(h.ID, "back", "")
	equal(s.t, "traversed", s.r.Traversed, []string{"go", "back"})
	s.took("queue impl: Fix: Unsure.")
	if !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 1}) || s.r.Delivered != 2 || len(s.r.Held) != 0 {
		s.t.Errorf("sent %v, delivered %d, held %+v", s.r.Sent, s.r.Delivered, s.r.Held)
	}
	s.answer("impl", "v2")
	s.answer("rev", "WORK APPROVED")
	s.took("queue rev: " + review("v2"))
	s.ended(workflow.OutcomeSuccess, "ok")
}

// longApproved is an answer cut as hub.Tail cuts one, that ends with an
// approval.
var longApproved = "…" + strings.Repeat("y", hub.ReplyLimit-len("\nWORK APPROVED")) + "\nWORK APPROVED"

func cutIntoEnd(s *sim) {
	s.begin(ending(2, kb.ThenAsk, ""), task)
	s.answer("impl", "v1")
	s.answer("rev", longApproved)
	s.took("start impl: Do the task in /work.", "start rev: "+review("v1"), "read rev")
	s.unread("rev", "The record is gone.")
	h := s.only(workflow.HeldCut)
	if h.Node != "rev" || h.Edge != "done" || h.Text != longApproved || h.Why != "The record is gone." || h.Own {
		s.t.Errorf("held %+v", h)
	}
	s.is(workflow.Running)
	s.send(h.ID, "The result, by hand.")
	s.took()
	s.ended(workflow.OutcomeSuccess, "ok")
	equal(s.t, "reached", reached(s), []string{"ok|rev|done|The result, by hand."})
	if !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 1}) || s.r.Delivered != 1 {
		s.t.Errorf("sent %v, delivered %d", s.r.Sent, s.r.Delivered)
	}
}

func lostAtLimit(s *sim) {
	s.begin(ending(0, kb.ThenStop, "close"), task)
	s.answer("impl", "v1")
	s.answer("rev", "CHANGES REQUIRED")
	s.took("start impl: Do the task in /work.", "start rev: "+review("v1"))
	s.ended(workflow.OutcomeIncomplete, "")
	equal(s.t, "lost", lost(s), []string{"limit|rev|back"})
	if len(s.r.Held) != 0 || len(s.r.Reached) != 0 {
		s.t.Errorf("held %+v, reached %+v", s.r.Held, s.r.Reached)
	}
}

func loopHeld(s *sim) {
	s.begin(loop(1, kb.ThenAsk), task)
	s.answer("impl", "v1")
	s.answer("rev", "Nits.\nCHANGES REQUIRED")
	s.took("start impl: Do the task in /work.", "start rev: "+review("v1"), "queue impl: Fix: Nits.\nCHANGES REQUIRED")
	s.answer("impl", "v2")
	s.answer("rev", "More.\nCHANGES REQUIRED")
	s.took("queue rev: " + review("v2"))
	h := s.only(workflow.HeldLimit)
	if h.Node != "rev" || h.Edge != "back" || h.Text != "Fix: More.\nCHANGES REQUIRED" || h.Own {
		s.t.Errorf("held %+v", h)
	}
	s.is(workflow.Running)
	s.send(h.ID, "Fix: More, and the tests.")
	s.took("queue impl: Fix: More, and the tests.")
	if s.r.Sent["back"] != 1 || s.r.Delivered != 4 {
		s.t.Errorf("after sending what the limit held: sent %v, delivered %d", s.r.Sent, s.r.Delivered)
	}
	s.answer("impl", "v3")
	s.answer("rev", "WORK APPROVED")
	s.took("queue rev: " + review("v3"))
	s.is(workflow.Finished)
	if s.node("impl").Entered != 3 || s.node("rev").Entered != 3 || !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 3, "back": 1}) {
		s.t.Errorf("entered %d and %d, sent %v", s.node("impl").Entered, s.node("rev").Entered, s.r.Sent)
	}
}

func gatherSeparate(s *sim) {
	s.begin(graph("Deep review", []string{"split", "r1", "r2", "r3", "+agg"},
		"split>r1", "split>r2", "split>r3", "r1>agg", "r2>agg", "r3>agg"), task)
	s.answer("split", "plan")
	s.took("start split: the task", "start r1: plan", "start r2: plan", "start r3: plan")
	s.answer("r2", "from r2")
	s.answer("r1", "from r1")
	s.took()
	if n := s.node("agg"); n.State != workflow.Fresh || len(n.Waiting) != 2 {
		s.t.Errorf("the aggregator is %s with %d waiting", n.State, len(n.Waiting))
	}
	s.answer("r3", "from r3")
	s.took("start agg: from r1\n\nfrom r2\n\nfrom r3")
	s.answer("agg", "summary")
	s.took()
	s.is(workflow.Finished)
	if s.node("agg").Entered != 1 || s.r.Delivered != 6 {
		s.t.Errorf("the aggregator was entered %d times, %d delivered", s.node("agg").Entered, s.r.Delivered)
	}
	visit := s.r.Timeline[s.node("agg").Visit-1]
	want := []int{s.node("r2").Visit, s.node("r1").Visit, s.node("r3").Visit}
	if !slices.Equal(visit.Parents, want) {
		s.t.Errorf("gather turn came from %v, want the three reviewer visits %v", visit.Parents, want)
	}
}

func gatherLateNeverStuck(s *sim) {
	w := graph("Deep review", []string{"split", "r1", "r2", "r3", "+agg"},
		"split>r1", "split>r2", "split>r3", "r1>agg", "r2>agg", "r3>agg")
	w.Edges[1].Handoff, w.Edges[4].When = "review", approved.ID
	s.begin(w, task)
	s.answer("split", "plan")
	s.took("start split: the task", "start r1: plan", "start r2: "+review("plan"), "start r3: plan")
	s.answer("r1", "from r1")
	s.answer("r2", "No.\nCHANGES REQUIRED")
	s.ends("r3", func() hub.Ended { e := s.own("r3", "half"); e.Outcome = hub.EndInterrupted; return e }())
	s.took()
	if s.node("r3").Stuck != hub.EndInterrupted || s.node("agg").State != workflow.Fresh {
		s.t.Errorf("r3 stuck %q, the aggregator %s", s.node("r3").Stuck, s.node("agg").State)
	}
	s.latest("r3", "from r3, by hand")
	s.took("start agg: from r1\n\nfrom r3, by hand")
	s.answer("agg", "summary")
	s.is(workflow.Finished)
}

func gatherReentrant(s *sim) {
	w := graph("Deep review", []string{"+coord", "r1", "r2", "r3"},
		"coord>r1", "coord>r2", "coord>r3", "r1>coord", "r2>coord", "r3>coord")
	for i := range 3 {
		w.Edges[i].Then = kb.ThenStop
	}
	s.begin(w, task)
	s.took("start coord: the task")
	s.answer("coord", "split")
	s.took("start r1: split", "start r2: split", "start r3: split")
	s.answer("r3", "c")
	s.answer("r1", "a")
	s.took()
	s.answer("r2", "b")
	s.took("queue coord: a\n\nb\n\nc")
	s.answer("coord", "done")
	s.took()
	s.is(workflow.Finished)
	if s.node("coord").Entered != 2 || len(s.r.Held) != 0 {
		s.t.Errorf("the coordinator was entered %d times, holding %+v", s.node("coord").Entered, s.r.Held)
	}
}

// long is an answer cut as hub.Tail cuts one.
var long = "…" + strings.Repeat("y", hub.ReplyLimit-4) + "\nend"

func cutRead(s *sim) {
	s.begin(loop(2, kb.ThenAsk), task)
	s.answer("impl", long)
	s.took("start impl: Do the task in /work.", "read impl")
	if !s.node("impl").Reading || s.node("impl").State != workflow.Working {
		s.t.Errorf("impl is %+v", s.node("impl"))
	}
	s.read("impl", "The whole of it.")
	s.took("start rev: " + review("The whole of it."))
}

func cutUnread(s *sim) {
	s.begin(loop(2, kb.ThenAsk), task)
	s.answer("impl", long)
	s.took("start impl: Do the task in /work.", "read impl")
	s.unread("impl", "The record is gone.")
	s.took()
	h := s.only(workflow.HeldCut)
	if h.Node != "impl" || h.Edge != "go" || h.Text != review(long) || h.Why != "The record is gone." || !h.Own {
		s.t.Errorf("held %+v", h)
	}
	s.send(h.ID, h.Text)
	s.took("start rev: " + review(long))
	if s.r.Sent["go"] != 1 || s.r.Delivered != 1 {
		s.t.Errorf("sent %v, delivered %d", s.r.Sent, s.r.Delivered)
	}
}

func failedAndRetried(s *sim) {
	s.fail["impl"] = "The agent is not installed."
	s.begin(loop(2, kb.ThenAsk), task)
	s.took("start impl: Do the task in /work.")
	first := s.starts["impl"].Message
	h := s.only(workflow.HeldFailed)
	if h.Node != "impl" || h.Why != "The agent is not installed." || h.Text != "Do the task in /work." || len(h.Via) != 0 || s.node("impl").State != workflow.Fresh {
		s.t.Errorf("held %+v with impl %s", h, s.node("impl").State)
	}
	s.send(h.ID, h.Text)
	s.took("start impl: Do the task in /work.")
	if n := s.node("impl"); n.State != workflow.Working || n.Message.ID != first || s.starts["impl"].Message != n.Message.ID || len(n.Message.Via) != 0 {
		s.t.Errorf("impl is %s with message %q", n.State, n.Message.ID)
	}
	s.answer("impl", "v1")
	s.keep["impl"] = true
	s.answer("rev", "CHANGES REQUIRED")
	s.took("start rev: "+review("v1"), "queue impl: Fix: CHANGES REQUIRED")
	seen := s.seen["impl"]
	seen.Reply, seen.Reason = hub.Dropped, "Claude Code refused it."
	s.seen["impl"] = seen
	s.settle()
	s.took()
	h = s.only(workflow.HeldFailed)
	if h.Node != "impl" || h.Why != "Claude Code refused it." || !slices.Equal(h.Via, []string{"back"}) || s.node("impl").State != workflow.Resting {
		s.t.Errorf("held %+v with impl %s", h, s.node("impl").State)
	}
	s.keep["impl"] = false
	s.send(h.ID, h.Text)
	s.took("queue impl: Fix: CHANGES REQUIRED")
	if via := s.node("impl").Message.Via; !slices.Equal(via, []string{"back"}) || !slices.Equal(s.node("rev").Message.Via, []string{"go"}) {
		s.t.Errorf("impl's message came along %v, rev's along %v", via, s.node("rev").Message.Via)
	}
	s.fail["rev"] = "The session is gone."
	s.answer("impl", "v2")
	s.took("queue rev: " + review("v2"))
	h = s.only(workflow.HeldFailed)
	if h.Node != "rev" || s.node("rev").State != workflow.Resting {
		s.t.Errorf("held %+v with rev %s", h, s.node("rev").State)
	}
	s.drop(h.ID)
	s.took()
	s.is(workflow.Finished)
	if s.r.Delivered != 3 {
		s.t.Errorf("delivered %d, want 3: trying again is not another handoff", s.r.Delivered)
	}
}

func waitingBehind(s *sim) {
	s.begin(graph("Fan", []string{"s", "b", "c", "d"}, "s>b", "s>c", "s>d", "c>b", "d>b"), task)
	s.answer("s", "go")
	s.took("start s: the task", "start b: go", "start c: go", "start d: go")
	s.answer("c", "from c")
	s.answer("d", "from d")
	s.took()
	if n := s.node("b"); n.State != workflow.Working || len(n.Waiting) != 2 {
		s.t.Errorf("b is %s with %d waiting", n.State, len(n.Waiting))
	}
	s.fail["b"] = "The bridge is gone."
	s.answer("b", "b1")
	s.took("queue b: from c")
	h := s.only(workflow.HeldFailed)
	if n := s.node("b"); n.State != workflow.Resting || len(n.Waiting) != 1 {
		s.t.Errorf("b is %s with %d waiting behind what failed", n.State, len(n.Waiting))
	}
	s.send(h.ID, "from c, again")
	s.took("queue b: from c, again")
	s.answer("b", "b2")
	s.took("queue b: from d")
	s.answer("b", "b3")
	s.took()
	s.is(workflow.Finished)
	if s.node("b").Entered != 3 {
		s.t.Errorf("b was entered %d times", s.node("b").Entered)
	}
}

func TestBeginCopiesWhatTheWorkflowUsesAndOpensWithTheEntry(t *testing.T) {
	w := loop(2, kb.ThenAsk)
	r := workflow.Begin("run1", w, know, "/work", "e1", task, time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	w.Nodes[0].Label, w.Edges[0].Limit = "changed after", 9
	if r.Graph.Nodes[0].Label != "Implementer" || r.Graph.Edges[0].Limit != 3 {
		t.Error("the run shares its graph with the workflow it was begun from")
	}
	var handoffs, phrases, profiles []string
	for _, h := range r.Handoffs {
		handoffs = append(handoffs, h.ID)
	}
	for _, p := range r.Phrases {
		phrases = append(phrases, p.ID)
	}
	for _, p := range r.Profiles {
		profiles = append(profiles, p.ID)
	}
	if strings.Join(handoffs, ",") != "open,review,fix" || strings.Join(phrases, ",") != "ph1,ph2" || strings.Join(profiles, ",") != "oc" {
		t.Errorf("copied handoffs %v, phrases %v, profiles %v", handoffs, phrases, profiles)
	}
	if r.State != workflow.Running || r.Ceiling != kb.DefaultCeiling || r.Delivered != 0 || len(r.Held) != 0 {
		t.Errorf("began %+v", r)
	}

	s := newSim(t)
	s.begin(loop(2, kb.ThenAsk), task)
	a := s.starts["impl"]
	if a.Name != "Loop · Implementer" || !plainID.MatchString(a.Message) || a.Profile.ID != "oc" || a.Text != "Do the task in /work." {
		t.Errorf("the first start is %+v", a)
	}
	if s.r.Delivered != 0 {
		t.Errorf("the run's first message counts as delivered")
	}

	asking := loop(2, kb.ThenAsk)
	asking.Opening, asking.Ceiling = "review", 7
	s = newSim(t)
	s.begin(asking, "  my input \n")
	s.took("start impl: " + review("{{response}}"))
	if got := s.node("impl").Message.Asked; !reflect.DeepEqual(got, []string{"ph1", "ph2"}) || s.r.Ceiling != 7 {
		t.Errorf("asked %v, ceiling %d", got, s.r.Ceiling)
	}

	every := loop(2, kb.ThenAsk)
	every.Opening = "vars"
	s = newSim(t)
	s.begin(every, "  my input \n")
	s.took("start impl: {{response}}|  my input \n|{{session}}|/work|{{branch}}|  my input \n|WORK APPROVED")

	bare := loop(2, kb.ThenAsk)
	bare.Opening = ""
	s = newSim(t)
	s.begin(bare, "  my input \n")
	s.took("start impl: my input")

	named := graph(strings.Repeat("n", 79), []string{"a"})
	s = newSim(t)
	s.begin(named, task)
	if got := s.starts["a"].Name; got != strings.Repeat("n", 79) {
		t.Errorf("a long name is %q", got)
	}
}

func TestAHandoffIsFilledInFromTheTurnItFollows(t *testing.T) {
	w := graph("Vars", []string{"a", "b"}, "a>b")
	w.Edges[0].Handoff = "vars"
	s := newSim(t)
	s.begin(w, task)
	s.answer("a", "resp")
	s.took("start a: the task", "start b: resp|the task|Vars · A|/work|main|the task|WORK APPROVED")
}

func TestAResponseEndingWithNoPhraseAskedForIsHeldUntilTheUserSaysWhich(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer func(*sim, workflow.Held)
		want   []string
		state  string
	}{
		{"changes required", func(s *sim, h workflow.Held) { s.choose(h.ID, changes.ID) }, []string{"queue impl: Fix: I am not sure."}, workflow.Running},
		{"work approved", func(s *sim, h workflow.Held) { s.choose(h.ID, approved.ID) }, nil, workflow.Finished},
		{"none", func(s *sim, h workflow.Held) { s.choose(h.ID, "") }, nil, workflow.Finished},
		{"dropped", func(s *sim, h workflow.Held) { s.drop(h.ID) }, nil, workflow.Finished},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim(t)
			s.begin(loop(2, kb.ThenAsk), task)
			s.answer("impl", "v1")
			s.answer("rev", "I am not sure.")
			s.took("start impl: Do the task in /work.", "start rev: "+review("v1"))
			h := s.only(workflow.HeldPhrase)
			if h.Node != "rev" || h.Turn == nil || h.Turn.Response != "I am not sure." || s.node("rev").State != workflow.Resting {
				t.Fatalf("held %+v", h)
			}
			s.is(workflow.Running)
			if err := s.try("Choose", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
				return workflow.Choose(r, h.ID, "ph3", s.now)
			}); err == nil {
				t.Error("a phrase that was not asked for was taken")
			}
			if err := s.try("Send", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Send(r, h.ID, "x", s.now) }); err == nil {
				t.Error("a held phrase was sent")
			}
			c.answer(s, h)
			s.took(c.want...)
			s.is(c.state)
		})
	}
}

func TestOnlyAHeldPhraseIsAnsweredWithAPhrase(t *testing.T) {
	s := newSim(t)
	s.begin(loop(0, kb.ThenAsk), task)
	s.answer("impl", "v1")
	s.answer("rev", "CHANGES REQUIRED")
	h := s.only(workflow.HeldLimit)
	if err := s.try("Choose", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Choose(r, h.ID, "", s.now) }); err == nil {
		t.Error("a held limit was answered with a phrase")
	}
	if err := s.try("Send", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Send(r, h.ID, "  ", s.now) }); err == nil {
		t.Error("nothing was sent")
	}
	if err := s.try("Drop", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Drop(r, "nope", s.now) }); err == nil {
		t.Error("something not held was dropped")
	}
}

func TestATurnThatWasNotAnsweredLeavesItsNodeStuckUntilUseLatestResponse(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(hub.Ended) hub.Ended
		why  string
	}{
		{"interrupted", func(e hub.Ended) hub.Ended { e.Outcome, e.Answer = hub.EndInterrupted, "Built half."; return e }, hub.EndInterrupted},
		{"refused", func(e hub.Ended) hub.Ended { e.Outcome = hub.EndRefused; return e }, hub.EndRefused},
		{"failed", func(e hub.Ended) hub.Ended { e.Outcome = hub.EndFailed; return e }, hub.EndFailed},
		{"joined", func(e hub.Ended) hub.Ended { e.Joined = true; return e }, workflow.StuckJoined},
		{"no answer", func(e hub.Ended) hub.Ended { e.Answer = ""; return e }, workflow.StuckNoAnswer},
		{"an answer of only space", func(e hub.Ended) hub.Ended { e.Answer = " \n\t"; return e }, workflow.StuckNoAnswer},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim(t)
			s.begin(loop(2, kb.ThenAsk), task)
			s.took("start impl: Do the task in /work.")
			s.ends("impl", c.end(s.own("impl", "Built it.")))
			s.took()
			if n := s.node("impl"); n.State != workflow.Working || n.Stuck != c.why || !n.Latest {
				t.Fatalf("impl is %s, stuck %q, latest %v", n.State, n.Stuck, n.Latest)
			}
			s.is(workflow.Running)
			s.latest("impl", "Built it after all.")
			s.took("start rev: " + review("Built it after all."))
			if n := s.node("impl"); n.State != workflow.Resting || n.Stuck != "" || n.Latest {
				t.Errorf("after Use Latest Response impl is %s, stuck %q, latest %v", n.State, n.Stuck, n.Latest)
			}
		})
	}
}

func TestANodeIsStuckWhileItsSessionWaitsHasFailedOrHasClosed(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*workflow.Seen)
		why  string
	}{
		{"waiting", func(s *workflow.Seen) { s.Waiting = true }, workflow.StuckWaiting},
		{"failed", func(s *workflow.Seen) { s.Failed = true }, workflow.StuckSessionFailed},
		{"closed", func(s *workflow.Seen) { s.Closed = true }, workflow.StuckClosed},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim(t)
			s.begin(loop(2, kb.ThenAsk), task)
			seen := s.seen["impl"]
			c.set(&seen)
			s.seen["impl"] = seen
			s.settle()
			if n := s.node("impl"); n.Stuck != c.why || !n.Latest {
				t.Errorf("impl stuck %q, latest %v", n.Stuck, n.Latest)
			}
			s.seen["impl"] = s.session("impl")
			s.settle()
			if n := s.node("impl"); n.Stuck != "" || n.Latest {
				t.Errorf("once its session is well, impl stuck %q, latest %v", n.Stuck, n.Latest)
			}
			s.answer("impl", "v1")
			s.took("start impl: Do the task in /work.", "start rev: "+review("v1"))
		})
	}
}

func TestOnlyATurnOfTheRunsOwnMovesItsNode(t *testing.T) {
	s := newSim(t)
	s.begin(loop(2, kb.ThenAsk), task)
	s.took("start impl: Do the task in /work.")
	s.ends("impl", hub.Ended{Replies: []string{"typed"}, Answer: "By hand.\nWORK APPROVED", Outcome: hub.EndAnswered})
	s.ends("impl", hub.Ended{Answer: "Compacted.", Outcome: hub.EndAnswered})
	s.took()
	if n := s.node("impl"); n.State != workflow.Working || n.Stuck != "" || !n.Latest {
		t.Errorf("after turns not its own impl is %s, stuck %q, latest %v", n.State, n.Stuck, n.Latest)
	}
	own := s.own("impl", "Built it.")
	own.At = s.now
	s.ends("impl", own, hub.Ended{Answer: "Compacted again.", Outcome: hub.EndAnswered, At: own.At.Add(5 * time.Millisecond)})
	s.took("start rev: " + review("Built it."))
}

func TestUseLatestResponseIsOfferedOnlyOnceAnotherTurnHasEndedSinceTheMessageReachedItsSession(t *testing.T) {
	s := newSim(t)
	s.begin(loop(2, kb.ThenAsk), task)
	reached := s.node("impl").Message.ReachedAt
	s.ends("impl", hub.Ended{Replies: []string{"earlier"}, Answer: "Before.", Outcome: hub.EndAnswered, At: reached.Add(-time.Minute)})
	if s.node("impl").Latest || reached.IsZero() {
		t.Errorf("Use Latest Response is offered for a turn that ended before the message reached its session at %v", reached)
	}
	if err := s.try("UseLatest", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.UseLatest(r, "impl", "Before.", s.now)
	}); err == nil {
		t.Error("Use Latest Response was taken where it is not offered")
	}
	s.ends("impl", hub.Ended{Answer: "By hand.", Outcome: hub.EndAnswered})
	if err := s.try("UseLatest", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.UseLatest(r, "impl", " ", s.now)
	}); err == nil {
		t.Error("Use Latest Response took no response")
	}
	s.latest("impl", "By hand.")
	s.took("start impl: Do the task in /work.", "start rev: "+review("By hand."))
	s.answer("impl", "The run's own, late.")
	s.took()
}

func TestTheRunsOwnTurnEndingMovesANodeWhoseReplyStillReadsClaimed(t *testing.T) {
	s := newSim(t)
	s.begin(loop(2, kb.ThenAsk), task)
	s.answer("impl", "v1")
	s.keep["impl"] = true
	s.answer("rev", "CHANGES REQUIRED")
	s.took("start impl: Do the task in /work.", "start rev: "+review("v1"), "queue impl: Fix: CHANGES REQUIRED")
	seen := s.seen["impl"]
	seen.Reply = hub.Claimed
	s.seen["impl"] = seen
	s.settle()
	if s.node("impl").State != workflow.Sending {
		t.Fatalf("impl is %s while its reply is claimed", s.node("impl").State)
	}
	s.answer("impl", "v2")
	s.took("queue rev: " + review("v2"))
	if s.node("impl").Entered != 2 {
		t.Errorf("impl entered %d times", s.node("impl").Entered)
	}
}

func TestAnEdgeGoesOnItsOwnUpToItsLimitAndThenAsksOrStops(t *testing.T) {
	for _, limit := range []int{0, 1, 2} {
		for _, then := range []string{kb.ThenAsk, kb.ThenStop} {
			t.Run(strconv.Itoa(limit)+" then "+then, func(t *testing.T) {
				w := graph("Again", []string{"a"}, "a>a")
				w.Edges[0].Limit, w.Edges[0].Then = limit, then
				s := newSim(t)
				s.begin(w, task)
				s.took("start a: the task")
				for i := 1; i <= limit; i++ {
					s.answer("a", "r"+strconv.Itoa(i))
					s.took("queue a: r" + strconv.Itoa(i))
				}
				s.answer("a", "at")
				s.took()
				if s.r.Sent["a>a"] != limit {
					t.Errorf("sent %d", s.r.Sent["a>a"])
				}
				if then == kb.ThenStop {
					s.is(workflow.Finished)
					if len(s.r.Held) != 0 {
						t.Errorf("held %+v", s.r.Held)
					}
					return
				}
				h := s.only(workflow.HeldLimit)
				if h.Text != "at" || h.Edge != "a>a" || h.Node != "a" {
					t.Errorf("held %+v", h)
				}
				s.send(h.ID, "at, sent")
				s.took("queue a: at, sent")
				s.answer("a", "past")
				s.took()
				if h := s.only(workflow.HeldLimit); h.Text != "past" || s.r.Sent["a>a"] != limit {
					t.Errorf("past its limit: held %+v, sent %d", h, s.r.Sent["a>a"])
				}
			})
		}
	}
}

func TestTheCeilingHoldsAHandoffAndSendingItRaisesTheCeiling(t *testing.T) {
	w := graph("Again", []string{"a"}, "a>a")
	w.Edges[0].Limit, w.Ceiling = 20, 2
	s := newSim(t)
	s.begin(w, task)
	s.answer("a", "r1")
	s.answer("a", "r2")
	s.took("start a: the task", "queue a: r1", "queue a: r2")
	s.answer("a", "r3")
	s.took()
	h := s.only(workflow.HeldCeiling)
	if h.Text != "r3" || !h.Own || s.r.Delivered != 2 || s.r.Sent["a>a"] != 2 {
		t.Errorf("held %+v, delivered %d, sent %v", h, s.r.Delivered, s.r.Sent)
	}
	s.send(h.ID, "r3")
	s.took("queue a: r3")
	if s.r.Ceiling != 4 || s.r.Delivered != 3 || s.r.Sent["a>a"] != 3 {
		t.Errorf("ceiling %d, delivered %d, sent %v", s.r.Ceiling, s.r.Delivered, s.r.Sent)
	}
	s.answer("a", "r4")
	s.took("queue a: r4")
	s.answer("a", "r5")
	s.took()
	h = s.only(workflow.HeldCeiling)
	s.drop(h.ID)
	s.is(workflow.Finished)
}

func TestAGatherDoesNotWaitOnANodeThatCannotReachIt(t *testing.T) {
	s := newSim(t)
	s.begin(graph("Deep review", []string{"split", "r1", "r2", "log", "+agg"},
		"split>r1", "split>r2", "split>log", "r1>agg", "r2>agg"), task)
	s.answer("split", "plan")
	s.took("start split: the task", "start r1: plan", "start r2: plan", "start log: plan")
	s.ends("log", func() hub.Ended { e := s.own("log", ""); e.Outcome = hub.EndFailed; return e }())
	s.answer("r1", "a")
	s.answer("r2", "b")
	s.took("start agg: a\n\nb")
}

func TestAGatherWaitsOnWhatIsHeldUpstream(t *testing.T) {
	w := graph("Deep review", []string{"split", "r1", "r2", "+agg"}, "split>r1", "split>r2", "r1>agg", "r2>agg")
	w.Edges[3].Limit = 0
	s := newSim(t)
	s.begin(w, task)
	s.answer("split", "plan")
	s.answer("r1", "a")
	s.answer("r2", "b")
	s.took("start split: the task", "start r1: plan", "start r2: plan")
	h := s.only(workflow.HeldLimit)
	s.send(h.ID, "b, sent")
	s.took("start agg: a\n\nb, sent")
}

func TestACutAnswerIsOneOfExactlyTheLengthATailIsCutTo(t *testing.T) {
	s := newSim(t)
	s.begin(loop(2, kb.ThenAsk), task)
	s.answer("impl", "…and so on.")
	s.took("start impl: Do the task in /work.", "start rev: "+review("…and so on."))
}

func TestAMessageClaudeCodeWouldTakeAsACommandIsHeld(t *testing.T) {
	w := graph("Slash", []string{"a", "b"}, "a>b")
	w.Nodes[1].Profile = "cc"
	s := newSim(t)
	s.begin(w, task)
	s.answer("a", "/compact now")
	s.took("start a: the task")
	h := s.only(workflow.HeldFailed)
	if h.Node != "b" || h.Text != "/compact now" || !strings.Contains(h.Why, `"/"`) || !slices.Equal(h.Via, []string{"a>b"}) || s.node("b").State != workflow.Fresh {
		t.Errorf("held %+v with b %s", h, s.node("b").State)
	}
	s.send(h.ID, "/compact still")
	s.took()
	h = s.only(workflow.HeldFailed)
	s.send(h.ID, "Please /compact now")
	s.took("start b: Please /compact now")
	if via := s.node("b").Message.Via; !slices.Equal(via, []string{"a>b"}) {
		t.Errorf("b's message came along %v", via)
	}

	s = newSim(t)
	s.begin(graph("Slash", []string{"a", "b"}, "a>b"), task)
	s.answer("a", "/compact now")
	s.took("start a: the task", "start b: /compact now")

	entry := graph("Slash", []string{"a"})
	entry.Nodes[0].Profile = "cc"
	s = newSim(t)
	s.begin(entry, " /review")
	s.took()
	if h := s.only(workflow.HeldFailed); h.Text != "/review" {
		t.Errorf("held %+v", h)
	}
}

func TestAFirstMessageOverTwoHundredThousandBytesIsHeld(t *testing.T) {
	s := newSim(t)
	s.begin(graph("Big", []string{"a"}), strings.Repeat("x", 200_001))
	s.took()
	h := s.only(workflow.HeldFailed)
	if !strings.Contains(h.Why, "200,000") {
		t.Errorf("held %q", h.Why)
	}
	s.send(h.ID, "smaller")
	s.took("start a: smaller")

	s = newSim(t)
	s.begin(graph("Big", []string{"a"}), strings.Repeat("x", 200_000))
	if len(s.r.Held) != 0 || s.node("a").State != workflow.Working {
		t.Errorf("a message of 200,000 bytes was held: %+v", s.r.Held)
	}
}

func TestStopTakesBackWhatIsQueuedAndStopsWhatIsWorking(t *testing.T) {
	t.Run("working and fresh", func(t *testing.T) {
		s := newSim(t)
		s.begin(loop(2, kb.ThenAsk), task)
		s.took("start impl: Do the task in /work.")
		s.stop()
		s.took("stop impl s-impl")
		s.is(workflow.Stopped)
		if s.r.EndedAt.IsZero() {
			t.Error("a stopped run has no end")
		}
		s.answer("impl", "v1")
		s.took()
		s.stop()
		s.took()
	})
	t.Run("starting and resting", func(t *testing.T) {
		s := newSim(t)
		s.jobs["rev"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.answer("impl", "v1")
		s.took("start impl: Do the task in /work.", "start rev: "+review("v1"))
		if n := s.node("rev"); n.State != workflow.Starting || n.Job != "job-rev" {
			t.Fatalf("rev is %s by job %q", n.State, n.Job)
		}
		s.stop()
		s.took()
		s.list("rev")
		s.took("stop rev s-rev")
		s.answer("rev", "CHANGES REQUIRED")
		s.took()
	})
	for _, taken := range []bool{false, true} {
		t.Run("sending, taken back "+strconv.FormatBool(taken), func(t *testing.T) {
			s := newSim(t)
			s.keep["impl"] = true
			s.begin(loop(2, kb.ThenAsk), task)
			s.answer("impl", "v1")
			s.answer("rev", "CHANGES REQUIRED")
			s.took("start impl: Do the task in /work.", "start rev: "+review("v1"), "queue impl: Fix: CHANGES REQUIRED")
			s.stop()
			s.took("cancel impl q1")
			s.cancelled("impl", taken)
			s.took()
			if !taken {
				if n := s.node("impl"); n.State != workflow.Sending {
					t.Errorf("impl, its reply not taken back, is %s before the reply is seen to reach its session", n.State)
				}
				s.delivered("impl")
				s.took("stop impl s-impl")
			}
			s.cancelled("impl", taken)
			s.answer("impl", "v2")
			s.took()
		})
	}
	t.Run("a reply the queue has not answered for when the run stops", func(t *testing.T) {
		s := newSim(t)
		s.later["impl"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.started("impl", "s-impl", "")
		s.seen["impl"] = s.session("impl")
		s.answer("impl", "v1")
		s.answer("rev", "CHANGES REQUIRED")
		s.took("start impl: Do the task in /work.", "start rev: "+review("v1"), "queue impl: Fix: CHANGES REQUIRED")
		s.stop()
		s.took("cancel impl q1")
		s.queued("impl", s.node("impl").Message.ID)
		s.took("cancel impl q1")
		s.cancelled("impl", true)
		s.took()
	})
	t.Run("a session started after the run stopped", func(t *testing.T) {
		s := newSim(t)
		s.later["rev"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.answer("impl", "v1")
		s.took("start impl: Do the task in /work.", "start rev: "+review("v1"))
		s.stop()
		s.took()
		s.started("rev", "s-rev", "")
		s.took()
		s.seen["rev"] = s.session("rev")
		s.settle()
		s.took("stop rev s-rev")
		s.started("rev", "s-rev", "")
		s.took()
	})
	t.Run("a session started after the run stopped, its first turn over", func(t *testing.T) {
		s := newSim(t)
		s.later["rev"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.answer("impl", "v1")
		s.stop()
		s.started("rev", "s-rev", "")
		s.seen["rev"] = s.session("rev")
		s.log = nil
		s.answer("rev", "Done.")
		s.took()
		if n := s.node("rev"); n.State != workflow.Resting || n.Stuck != "" {
			t.Errorf("rev is %s, stuck %q; want it resting", n.State, n.Stuck)
		}
	})
	t.Run("a reply dropped though it could not be taken back", func(t *testing.T) {
		s := newSim(t)
		s.keep["impl"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.answer("impl", "v1")
		s.answer("rev", "CHANGES REQUIRED")
		s.stop()
		s.cancelled("impl", false)
		s.log = nil
		seen := s.seen["impl"]
		seen.Reply = hub.Dropped
		s.seen["impl"] = seen
		s.settle()
		s.took()
		if n := s.node("impl"); n.State != workflow.Resting {
			t.Errorf("impl is %s, want it resting", n.State)
		}
	})
	t.Run("held", func(t *testing.T) {
		s := newSim(t)
		s.begin(loop(2, kb.ThenAsk), task)
		s.answer("impl", "v1")
		s.answer("rev", "Unsure.")
		h := s.only(workflow.HeldPhrase)
		s.log = nil
		s.stop()
		s.took()
		if len(s.r.Held) != 0 {
			t.Errorf("a stopped run holds %+v", s.r.Held)
		}
		if err := s.try("Choose", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
			return workflow.Choose(r, h.ID, changes.ID, s.now)
		}); err == nil {
			t.Error("a stopped run took an answer")
		}
	})
}

func TestAPausedRunTakesBackItsRepliesAndDoesNothingMore(t *testing.T) {
	for _, taken := range []bool{false, true} {
		t.Run("taken back "+strconv.FormatBool(taken), func(t *testing.T) {
			s := newSim(t)
			s.keep["impl"] = true
			s.begin(loop(2, kb.ThenAsk), task)
			s.answer("impl", "v1")
			s.answer("rev", "CHANGES REQUIRED")
			s.log = nil
			s.pause()
			s.took("cancel impl q1")
			s.is(workflow.Paused)
			s.cancelled("impl", taken)
			if n := s.node("impl"); n.MayHaveBegun == taken {
				t.Errorf("impl may have begun a turn: %v", n.MayHaveBegun)
			}
			s.answer("impl", "v2")
			s.took()
			s.stop()
			s.took()
			if n := s.node("impl"); n.State != workflow.Resting {
				t.Errorf("impl, its session's turn over, is %s once stopped", n.State)
			}
		})
		t.Run("stopped before it is taken back "+strconv.FormatBool(taken), func(t *testing.T) {
			s := newSim(t)
			s.keep["impl"] = true
			s.begin(loop(2, kb.ThenAsk), task)
			s.answer("impl", "v1")
			s.answer("rev", "CHANGES REQUIRED")
			s.log = nil
			s.pause()
			s.stop()
			s.took("cancel impl q1")
			s.cancelled("impl", taken)
			s.took()
			if !taken {
				s.delivered("impl")
				s.took("stop impl s-impl")
			}
		})
	}
	t.Run("a reply with no id yet, then stopped", func(t *testing.T) {
		s := newSim(t)
		s.later["impl"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.started("impl", "s-impl", "")
		s.seen["impl"] = s.session("impl")
		s.answer("impl", "v1")
		s.answer("rev", "CHANGES REQUIRED")
		s.unnamed("impl")
		s.log = nil
		s.pause()
		s.stop()
		s.took()
		if n := s.node("impl"); n.State != workflow.Resting || n.Stuck != workflow.StuckUntold {
			t.Errorf("impl, whose turn may have begun, is %s, stuck %q", n.State, n.Stuck)
		}
	})
	t.Run("a reply with no id yet", func(t *testing.T) {
		s := newSim(t)
		s.later["impl"] = true
		s.begin(loop(2, kb.ThenAsk), task)
		s.started("impl", "s-impl", "")
		s.seen["impl"] = s.session("impl")
		s.answer("impl", "v1")
		s.answer("rev", "CHANGES REQUIRED")
		s.unnamed("impl")
		s.log = nil
		s.pause()
		s.took()
		if !s.node("impl").MayHaveBegun {
			t.Error("a reply whose id is not known is taken not to have begun")
		}
	})
	t.Run("a run that is not running", func(t *testing.T) {
		s := newSim(t)
		loopApproved(s)
		s.pause()
		s.is(workflow.Finished)
	})
}

func TestAStartThatGivesNeitherIDNorJobHasFailed(t *testing.T) {
	s := newSim(t)
	s.later["impl"] = true
	s.begin(loop(2, kb.ThenAsk), task)
	s.started("impl", "", "")
	h := s.only(workflow.HeldFailed)
	if h.Node != "impl" || s.node("impl").State != workflow.Fresh {
		t.Errorf("held %+v with impl %s", h, s.node("impl").State)
	}
}

func TestAGatheredMessageAsksForWhatEachOfItsPartsAskedFor(t *testing.T) {
	w := graph("Deep review", []string{"split", "r1", "r2", "+agg"}, "split>r1", "split>r2", "r1>agg", "r2>agg")
	w.Edges[2].Handoff = "review"
	s := newSim(t)
	s.begin(w, task)
	s.answer("split", "plan")
	s.answer("r2", "b")
	s.answer("r1", "a")
	s.took("start split: the task", "start r1: plan", "start r2: plan", "start agg: "+review("a")+"\n\nb")
	if got := s.node("agg").Message.Asked; !reflect.DeepEqual(got, []string{"ph1", "ph2"}) {
		t.Errorf("the gathered message asks for %v", got)
	}
	if got := s.node("agg").Message.Via; !slices.Equal(got, []string{"r2>agg", "r1>agg"}) {
		t.Errorf("the gathered message came along %v", got)
	}
	s.answer("agg", "A summary.")
	s.only(workflow.HeldPhrase)
}

func TestAReplyClaudeCodeWouldTakeAsACommandIsHeld(t *testing.T) {
	w := graph("Slash", []string{"a", "b"}, "a>b", "b>a")
	w.Nodes[1].Profile, w.Edges[0].Limit = "cc", 2
	s := newSim(t)
	s.begin(w, task)
	s.answer("a", "x")
	s.answer("b", "y")
	s.answer("a", "/z")
	s.took("start a: the task", "start b: x", "queue a: y")
	if h := s.only(workflow.HeldFailed); h.Node != "b" || h.Text != "/z" || s.node("b").State != workflow.Resting {
		t.Errorf("held %+v with b %s", h, s.node("b").State)
	}
}

func TestAResultForANodeThatNoLongerAwaitsItChangesNothing(t *testing.T) {
	s := newSim(t)
	s.begin(loop(2, kb.ThenAsk), task)
	before := encode(t, s.r)
	r, acts := workflow.Read(s.r, "impl", "whole", s.now)
	r, more := workflow.Queued(r, "impl", "q1")
	r = workflow.QueueFailed(r, "impl", "why", s.now)
	r = workflow.StartFailed(r, "impl", "why", s.now)
	r, cancels := workflow.Cancelled(r, "impl", false)
	r, again := workflow.Started(r, "rev", "s-rev", "", s.now)
	if len(acts)+len(more)+len(cancels)+len(again) > 0 || encode(t, r) != before {
		t.Errorf("stale results changed the run: %+v %+v %+v", acts, more, again)
	}
}

func TestATurnThatEndedBeforeAQueuedReplyReachedItsSessionDoesNotOfferUseLatestResponse(t *testing.T) {
	s := newSim(t)
	s.keep["impl"] = true
	s.begin(loop(2, kb.ThenAsk), task)
	s.answer("impl", "v1")
	s.answer("rev", "CHANGES REQUIRED")
	s.took("start impl: Do the task in /work.", "start rev: "+review("v1"), "queue impl: Fix: CHANGES REQUIRED")
	s.ends("impl", hub.Ended{Answer: "Typed by hand while the reply waited.", Outcome: hub.EndAnswered})
	seen := s.seen["impl"]
	seen.Reply = hub.Delivered
	s.seen["impl"] = seen
	s.settle()
	if n := s.node("impl"); n.State != workflow.Working || n.Latest {
		t.Fatalf("once the reply reached its session impl is %s, latest %v", n.State, n.Latest)
	}
	if err := s.try("UseLatest", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.UseLatest(r, "impl", "Typed by hand while the reply waited.", s.now)
	}); err == nil {
		t.Error("Use Latest Response took a turn that ended before the reply reached its session")
	}
	s.ends("impl", hub.Ended{Answer: "Typed by hand again.", Outcome: hub.EndAnswered})
	if !s.node("impl").Latest {
		t.Error("Use Latest Response is not offered after a turn that ended since the reply reached its session")
	}
}

func TestASendingNodeWhoseSessionClosedOrFailedIsStuck(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*workflow.Seen)
		why  string
	}{
		{"closed", func(s *workflow.Seen) { s.Closed = true }, workflow.StuckClosed},
		{"failed", func(s *workflow.Seen) { s.Failed = true }, workflow.StuckSessionFailed},
		{"waiting", func(s *workflow.Seen) { s.Waiting = true }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim(t)
			s.keep["impl"] = true
			s.begin(loop(2, kb.ThenAsk), task)
			s.answer("impl", "v1")
			s.answer("rev", "CHANGES REQUIRED")
			s.log = nil
			seen := s.seen["impl"]
			c.set(&seen)
			s.seen["impl"] = seen
			s.settle()
			s.took()
			if n := s.node("impl"); n.State != workflow.Sending || n.Stuck != c.why || n.Latest {
				t.Fatalf("impl is %s, stuck %q, latest %v", n.State, n.Stuck, n.Latest)
			}
			if err := s.try("UseLatest", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
				return workflow.UseLatest(r, "impl", "Anything.", s.now)
			}); err == nil {
				t.Error("Use Latest Response was taken on a sending node")
			}
			seen.Reply, seen.Reason = hub.Dropped, "The session is gone."
			s.seen["impl"] = seen
			s.settle()
			if n, h := s.node("impl"), s.only(workflow.HeldFailed); n.State != workflow.Resting || n.Stuck != "" || h.Why != "The session is gone." {
				t.Errorf("once its reply is dropped impl is %s, stuck %q, holding %+v", n.State, n.Stuck, h)
			}
		})
	}
}

func TestEachReasonANodeIsStuckReadsDifferently(t *testing.T) {
	seen := map[string]bool{}
	for _, why := range []string{
		hub.EndInterrupted, hub.EndRefused, hub.EndFailed, workflow.StuckJoined, workflow.StuckNoAnswer,
		workflow.StuckWaiting, workflow.StuckSessionFailed, workflow.StuckClosed,
	} {
		if why == "" || seen[why] {
			t.Errorf("the reason %q is empty or read twice", why)
		}
		seen[why] = true
	}
}

func TestAFirstMessagesIDIsPlainAndItsOwn(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ids := map[string]bool{}
	for _, run := range []string{"run1", "run2"} {
		r, acts := workflow.Step(workflow.Begin(run, loop(2, kb.ThenAsk), know, "/work", "", task, now), nil, now)
		again, _ := workflow.Step(workflow.Begin(run, loop(2, kb.ThenAsk), know, "/work", "", task, now), nil, now)
		if len(acts) != 1 || acts[0].Do != workflow.DoStart {
			t.Fatalf("a run begun gives %+v, want one start", acts)
		}
		id := acts[0].Message
		if !plainID.MatchString(id) {
			t.Errorf("the first message's id %q is not letters and digits alone", id)
		}
		if id != r.Nodes["impl"].Message.ID || id != again.Nodes["impl"].Message.ID {
			t.Errorf("the id %q is not the node's, or not the same when made again", id)
		}
		if ids[id] {
			t.Errorf("two runs gave their first message the id %q", id)
		}
		ids[id] = true

		other := loop(2, kb.ThenAsk)
		other.Entry = "rev"
		if _, acts := workflow.Step(workflow.Begin(run, other, know, "/work", "", task, now), nil, now); len(acts) != 1 || acts[0].Node != "rev" || acts[0].Message == id {
			t.Errorf("another node's first message in the same run: %+v, want an id of its own", acts)
		}
	}
}

func TestAnEdgeIntoAnEndWithNoHandoffReachesItWithTheResponseAsWritten(t *testing.T) {
	s := newSim(t)
	s.begin(ending(2, kb.ThenAsk, ""), task)
	s.answer("impl", "Built it.")
	s.answer("rev", "  Looks right.\nWORK APPROVED\n")
	s.ended(workflow.OutcomeSuccess, "ok")
	equal(t, "reached", reached(s), []string{"ok|rev|done|Looks right.\nWORK APPROVED"})
}

func TestAFailureEndOutranksASuccessEndAndTheLastOfAKindIsTheOne(t *testing.T) {
	for _, c := range []struct {
		name, x, y string
		first      string
		outcome    string
		end        string
	}{
		{"success then failure", kb.EndSuccess, kb.EndFailure, "a", workflow.OutcomeFailure, "y"},
		{"failure then success", kb.EndSuccess, kb.EndFailure, "b", workflow.OutcomeFailure, "y"},
		{"two successes", kb.EndSuccess, kb.EndSuccess, "b", workflow.OutcomeSuccess, "x"},
		{"two successes the other way", kb.EndSuccess, kb.EndSuccess, "a", workflow.OutcomeSuccess, "y"},
		{"two failures", kb.EndFailure, kb.EndFailure, "a", workflow.OutcomeFailure, "y"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim(t)
			s.begin(branches(c.x, c.y), task)
			s.answer("split", "go")
			second := map[string]string{"a": "b", "b": "a"}[c.first]
			s.answer(c.first, "first")
			s.is(workflow.Running)
			s.answer(second, "second")
			s.ended(c.outcome, c.end)
		})
	}
}

func TestAResponseIsHeldWithNowhereToGoOnlyInAWorkflowThatHasAnEnd(t *testing.T) {
	s := newSim(t)
	s.begin(graph("Pair", []string{"a", "b"}, "a>b"), task)
	s.answer("a", "from a")
	s.answer("b", "from b")
	s.ended("", "")
	if len(s.r.Held) != 0 || len(s.r.Lost) != 0 {
		t.Errorf("with no end: held %+v, lost %+v", s.r.Held, s.r.Lost)
	}

	w := graph("Pair", []string{"a", "b"}, "a>b")
	w.Nodes = append(w.Nodes, kb.Node{ID: "z", Label: "Z", End: kb.EndSuccess})
	w.Edges = append(w.Edges, kb.Edge{ID: "a>z", From: "a", To: "z", When: approved.ID})
	s = newSim(t)
	s.begin(w, task)
	s.answer("a", "from a")
	s.took("start a: the task", "start b: from a")
	if len(s.r.Held) != 0 {
		t.Errorf("a response an edge went with was held: %+v", s.r.Held)
	}
	s.answer("b", "from b")
	if h := s.only(workflow.HeldNowhere); h.Node != "b" || h.Turn.Response != "from b" {
		t.Errorf("held %+v", h)
	}
	s.is(workflow.Running)

	s = newSim(t)
	s.begin(ending(0, kb.ThenAsk, ""), task)
	s.answer("impl", "v1")
	s.answer("rev", "CHANGES REQUIRED")
	s.only(workflow.HeldLimit)
}

// nowhere returns a sim of the loop with ends holding the reviewer's response
// with nowhere to go, and what it holds.
func nowhere(t *testing.T) (*sim, workflow.Held) {
	s := newSim(t)
	s.begin(ending(2, kb.ThenAsk, "close"), task)
	s.answer("impl", "v1")
	s.answer("rev", " Unsure. ")
	s.choose(s.only(workflow.HeldPhrase).ID, "")
	s.log = nil
	return s, s.only(workflow.HeldNowhere)
}

func TestARouteGoesToAnEndAlongAnEdgeOrStraight(t *testing.T) {
	s, h := nowhere(t)
	s.route(h.ID, "done", "")
	s.took()
	s.ended(workflow.OutcomeSuccess, "ok")
	equal(t, "reached", reached(s), []string{"ok|rev|done|Result of Loop · Reviewer:  Unsure."})
	if !reflect.DeepEqual(s.r.Sent, map[string]int{"go": 1}) || s.r.Delivered != 1 {
		t.Errorf("sent %v, delivered %d", s.r.Sent, s.r.Delivered)
	}

	s, h = nowhere(t)
	s.route(h.ID, "", "no")
	s.took()
	s.ended(workflow.OutcomeFailure, "no")
	equal(t, "reached", reached(s), []string{"no|rev||Unsure."})
}

func TestARouteIsRefusedForWhatItCannotDo(t *testing.T) {
	s, h := nowhere(t)
	for _, c := range []struct{ name, held, edge, end string }{
		{"nothing held by that id", "nope", "back", ""},
		{"neither an edge nor an end", h.ID, "", ""},
		{"both an edge and an end", h.ID, "back", "ok"},
		{"an edge out of another node", h.ID, "go", ""},
		{"an edge the workflow lacks", h.ID, "nope", ""},
		{"a node that is not an end", h.ID, "", "impl"},
		{"an end the workflow lacks", h.ID, "", "nope"},
	} {
		if err := s.try("Route", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
			return workflow.Route(r, c.held, c.edge, c.end, s.now)
		}); err == nil {
			t.Errorf("a route to %s was taken", c.name)
		}
	}
	if err := s.try("Send", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Send(r, h.ID, "x", s.now) }); err == nil {
		t.Error("a response with nowhere to go was sent")
	}
	if err := s.try("Choose", func(r workflow.Run) (workflow.Run, []workflow.Act, error) { return workflow.Choose(r, h.ID, "", s.now) }); err == nil {
		t.Error("a response with nowhere to go was answered with a phrase")
	}

	s = newSim(t)
	s.begin(ending(0, kb.ThenAsk, ""), task)
	s.answer("impl", "v1")
	s.answer("rev", "CHANGES REQUIRED")
	limit := s.only(workflow.HeldLimit)
	if err := s.try("Route", func(r workflow.Run) (workflow.Run, []workflow.Act, error) {
		return workflow.Route(r, limit.ID, "", "ok", s.now)
	}); err == nil {
		t.Error("a handoff held at its limit was routed")
	}
}

func TestWhatIsDroppedIsLost(t *testing.T) {
	s, h := nowhere(t)
	s.drop(h.ID)
	s.ended(workflow.OutcomeIncomplete, "")
	equal(t, "lost", lost(s), []string{"dropped|rev|"})

	s = newSim(t)
	s.begin(ending(0, kb.ThenAsk, ""), task)
	s.answer("impl", "v1")
	s.answer("rev", "CHANGES REQUIRED")
	s.drop(s.only(workflow.HeldLimit).ID)
	s.ended(workflow.OutcomeIncomplete, "")
	equal(t, "lost", lost(s), []string{"dropped|rev|back"})
}

func TestAStoppedRunHasNoOutcome(t *testing.T) {
	s := newSim(t)
	s.begin(branches(kb.EndSuccess, kb.EndFailure), task)
	s.answer("split", "go")
	s.answer("b", "bad")
	s.log = nil
	s.stop()
	s.took("stop a s-a")
	s.is(workflow.Stopped)
	if s.r.Outcome != "" || s.r.End != "" || len(s.r.Reached) != 1 {
		t.Errorf("stopped %q at %q having reached %+v", s.r.Outcome, s.r.End, s.r.Reached)
	}
}

func TestBriefBlanksTheTextOfTheEndsReached(t *testing.T) {
	s := newSim(t)
	s.begin(ending(2, kb.ThenAsk, "close"), task)
	s.answer("impl", "Built it.")
	s.answer("rev", "WORK APPROVED")
	b := s.r.Brief()
	if len(b.Reached) != 1 || b.Reached[0].Text != "" || b.Reached[0].End != "ok" || b.Outcome != workflow.OutcomeSuccess {
		t.Errorf("brief %+v", b.Reached)
	}
	if s.r.Reached[0].Text == "" {
		t.Error("Brief blanked the run's own result")
	}
}

func TestAnEndThatIsTheEntryIsNeverStarted(t *testing.T) {
	w := ending(2, kb.ThenAsk, "")
	w.Entry = "ok"
	s := newSim(t)
	s.begin(w, task)
	s.took()
	s.ended(workflow.OutcomeIncomplete, "")
}
