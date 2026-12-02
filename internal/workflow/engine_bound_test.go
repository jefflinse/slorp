package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

// mine opens the session "mine" by hand, as OpenCode's launcher and bridge
// would one the user started, done with its first turn having answered reply
// to "What I asked", and has change make it otherwise.
func (r *rig) mine(reply string, change func(*hub.Session)) string {
	r.t.Helper()
	if err := r.h.OpenManaged("opencode", "mine", "job_mine", "token_mine", nil); err != nil {
		r.t.Fatal(err)
	}
	r.h.Apply("opencode", "mine", func(s *hub.Session) {
		s.Name, s.Cwd, s.Branch, s.Status, s.PluginVersion = "My session", r.dir, "topic", hub.Idle, "0.9.0"
		s.LastPrompt, s.PromptAt, s.LastReply = "What I asked", time.Now().Add(-time.Minute), reply
		s.End(hub.Ended{Turn: "t0", Prompt: "What I asked", Answer: reply, Outcome: hub.EndAnswered, At: time.Now()})
		if change != nil {
			change(s)
		}
	})
	return "mine"
}

// claudeMine lists the Claude Code session "cc_mine" by hand, in the
// background, reading working between its turns as Claude Code's roster says
// of one, its last end at ended and its last prompt at prompted.
func (r *rig) claudeMine(prompted, ended time.Time) string {
	r.t.Helper()
	r.cc.mu.Lock()
	r.cc.roster = append(r.cc.roster, hub.Session{ID: "cc_mine", Agent: "claude", Kind: "background", Job: "cc-job-mine", Cwd: r.dir, Status: hub.Working})
	roster := slices.Clone(r.cc.roster)
	r.cc.mu.Unlock()
	r.h.SetRoster("claude", roster)
	r.h.Apply("claude", "cc_mine", func(s *hub.Session) {
		s.LastPrompt, s.PromptAt, s.LastReply = "What I asked", prompted, "Built it."
		s.End(hub.Ended{Turn: "t0", Answer: "Built it.", Outcome: hub.EndAnswered, At: ended})
	})
	return "cc_mine"
}

// from returns the open session as the node of flow it names, by the node's
// label as it now stands.
func (r *rig) from(flow, node, session string) *workflow.From {
	r.t.Helper()
	f := &workflow.From{Node: node, Session: session}
	for _, w := range r.k.Knowledge().Workflows {
		if i := slices.IndexFunc(w.Nodes, func(n kb.Node) bool { return n.ID == node }); w.ID == flow && i >= 0 {
			f.Label = w.Nodes[i].Label
		}
	}
	return f
}

func (r *rig) beginFrom(flow, node, session, input string) (string, []string) {
	r.t.Helper()
	id, problems, err := r.e.Begin(flow, r.dir, "", input, r.from(flow, node, session), false)
	if err != nil {
		r.t.Fatal(err)
	}
	r.e.Settle()
	return id, problems
}

func (r *rig) runs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.running)
}

func TestTheLoopBegunFromASessionComesBackToIt(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	id, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	equal(t, "started", r.oc.texts(), []string{review("Built it.")})
	n := r.node(id, "impl")
	if !n.Bound || n.Session != mine || n.State != workflow.Resting || n.Name != "My session" || n.Dir != r.dir || n.Branch != "topic" || n.Agent != "opencode" {
		t.Errorf("the implementer is %+v, want it resting, bound to the session", n)
	}
	if run := r.run(id); run.Input != "" || run.Nodes["rev"].Bound {
		t.Errorf("the run has input %q and its reviewer bound %v", run.Input, run.Nodes["rev"].Bound)
	}
	rev := r.node(id, "rev").Session
	if got := r.runs(); !slices.Contains(got, mine) || !slices.Contains(got, rev) {
		t.Errorf("the hub was told the run's sessions are %v, want the bound session among them", got)
	}
	r.answer(id, "rev", "No.\nCHANGES REQUIRED")
	equal(t, "queued", r.sent(), []string{mine + ": Fix: No.\nCHANGES REQUIRED"})
	r.answer(id, "impl", "v2")
	equal(t, "queued", r.sent(), []string{mine + ": Fix: No.\nCHANGES REQUIRED", rev + ": " + review("v2")})
	r.answer(id, "rev", "WORK APPROVED")
	r.is(id, workflow.Finished)
	equal(t, "started", r.oc.texts(), []string{review("Built it.")})
	if got := r.runs(); slices.Contains(got, mine) {
		t.Errorf("the hub was told the run's sessions are %v once it finished", got)
	}
}

func TestARunIsNotBegunFromASessionThatCannotBeANode(t *testing.T) {
	for _, tt := range []struct {
		name   string
		node   string
		change func(*hub.Session)
		claude string // the version of Claude Code's plugin
		want   []string
	}{
		{name: "not open", node: "impl", change: nil, want: []string{"The session is not open."}},
		{name: "at work", node: "impl", change: func(s *hub.Session) { s.Status, s.PromptAt = hub.Working, time.Now().Add(time.Second) },
			want: []string{"The session is at work."}},
		{name: "working with no end since its prompt", node: "impl", change: func(s *hub.Session) { s.Status, s.Ends = hub.Working, nil },
			want: []string{"The session is at work."}},
		{name: "waiting", node: "impl", change: func(s *hub.Session) { s.Status = hub.Waiting },
			want: []string{"The session is waiting on you."}},
		{name: "asking for a permission", node: "impl", change: func(s *hub.Session) { s.Pending = &hub.Pending{ID: "p1", Tool: "Bash"} },
			want: []string{"The session is waiting on you."}},
		{name: "a plugin too old", node: "impl", change: func(s *hub.Session) { s.PluginVersion = "0.8.9" },
			want: []string{"The session's plugin is too old to say how a turn ended."}},
		{name: "no response", node: "impl", change: func(s *hub.Session) { s.LastReply = "  " },
			want: []string{"The session has no response."}},
		{name: "everything at once", node: "impl", change: func(s *hub.Session) { s.Status, s.PluginVersion, s.LastReply = hub.Waiting, "", "" },
			want: []string{"The session is waiting on you.", "The session's plugin is too old to say how a turn ended.", "The session has no response."}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			session := "nope"
			if tt.name != "not open" {
				session = r.mine("Built it.", tt.change)
			}
			id, problems := r.beginFrom(r.ends(), tt.node, session, "")
			equal(t, "problems", problems, tt.want)
			if id != "" || r.led.any(func(workflow.Run) bool { return true }) {
				t.Errorf("a run was begun: %q", id)
			}
		})
	}
}

func TestARunIsNotBegunFromASessionAsANodeThatHasChangedSinceItWasChosen(t *testing.T) {
	for _, tt := range []struct{ name, node, label string }{
		{"an end", "ok", "Approved"},
		{"no such node", "nope", "Implementer"},
		{"a node by another label", "impl", "Builder"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			mine := r.mine("Built it.", nil)
			id, problems, err := r.e.Begin(r.ends(), r.dir, "", "", &workflow.From{Node: tt.node, Session: mine, Label: tt.label}, false)
			if !errors.Is(err, workflow.ErrNodeChanged) || id != "" || len(problems) > 0 {
				t.Errorf("= %q, %v, %v; want it refused as the node having changed", id, problems, err)
			}
		})
	}
}

func TestAClaudeCodeSessionIsJudgedByItsEndsAndItsOwnBridge(t *testing.T) {
	now := time.Now()
	installed := hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"}
	silent := func(version string) func(*hub.Session) {
		return func(s *hub.Session) { s.Status, s.Ends, s.PluginVersion = hub.Idle, nil, version }
	}
	tooOld := []string{"The session's plugin is too old to say how a turn ended."}
	unseen := []string{"Slorp has not seen this session end a turn, so it cannot tell that it says how one ended. Let it finish a turn first."}
	for _, tt := range []struct {
		name            string
		prompted, ended time.Time
		plugin          hub.Plugin
		change          func(*hub.Session)
		apply           bool
		want            []string
	}{
		{"between turns, reading working", now.Add(-time.Minute), now, installed, nil, true, nil},
		{"between turns, the plugin turned off since", now.Add(-time.Minute), now, hub.Plugin{Installed: true, Version: "0.1.8"}, nil, true, nil},
		{"in a turn", now, now.Add(-time.Minute), installed, nil, true, []string{"The session is at work."}},
		{"no end told and no version said, as after a restart", now.Add(-time.Minute), now, installed, silent(""), true, unseen},
		{"no end told and a version too old, the plugin updated since", now.Add(-time.Minute), now, installed, silent("0.1.7"), true, tooOld},
		{"no end told and a version that tells", now.Add(-time.Minute), now, hub.Plugin{}, silent("0.1.8"), true, nil},
		{"no bridge", now.Add(-time.Minute), now, installed, nil, false, append([]string{"The session cannot be replied to from Slorp."}, unseen...)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			session := r.claudeMine(tt.prompted, tt.ended)
			if tt.change != nil {
				r.h.Apply("claude", session, tt.change)
			}
			if !tt.apply {
				r.h.SetRoster("claude", nil)
				r.cc.roster = []hub.Session{{ID: "cc_mine2", Agent: "claude", Kind: "background", Job: "cc-job-mine2", Cwd: r.dir, Status: hub.Idle, LastReply: "Built it."}}
				r.h.SetRoster("claude", r.cc.roster)
				session = "cc_mine2"
			}
			r.h.SetPlugin("claude", tt.plugin)
			id, problems := r.beginFrom(r.loop(1, "cc"), "impl", session, "")
			equal(t, "problems", problems, tt.want)
			if len(tt.want) > 0 {
				return
			}
			if n := r.node(id, "impl"); !n.Bound || n.Agent != "claude" || n.Session != session {
				t.Errorf("the implementer is %+v", n)
			}
			equal(t, "started", r.oc.texts(), []string{review("Built it.")})
		})
	}
}

func TestASessionInARunningRunIsNotBegunFromUntilTheRunEnds(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	first, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	in := []string{"The session is a node of a run that is running."}
	_, problems = r.beginFrom(r.ends(), "impl", mine, "")
	equal(t, "problems", problems, in)
	rev := r.node(first, "rev").Session
	r.h.Apply("opencode", rev, func(s *hub.Session) { s.PluginVersion, s.LastReply, s.Status = "0.9.0", "Reviewed.", hub.Idle })
	_, problems = r.beginFrom(r.ends(), "impl", rev, "")
	equal(t, "problems", problems, in)
	if err := r.e.Stop(first); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	second, problems := r.beginFrom(r.ends(), "impl", mine, "")
	if len(problems) > 0 || !r.node(second, "impl").Bound {
		t.Errorf("once the run stopped, = %v, %+v", problems, r.node(second, "impl"))
	}
}

func TestOnlyTheNodesStartedAreCheckedForBeingReadyToStart(t *testing.T) {
	r := newRig(t)
	r.h.SetPlugin("claude", hub.Plugin{})
	flow := r.loop(1, "cc")
	mine := r.mine("Built it.", nil)
	if _, problems := r.beginFrom(flow, "impl", mine, ""); len(problems) > 0 {
		t.Errorf("begun from the session as the node on Claude Code = %v, want it begun", problems)
	}
	other := r.workflow(kb.Workflow{Name: "Other", Entry: "impl",
		Nodes: []kb.Node{{ID: "impl", Label: "Implementer", Profile: r.id["oc"]}, {ID: "rev", Label: "Reviewer", Profile: r.id["cc"]}},
		Edges: []kb.Edge{{ID: "go", From: "impl", To: "rev", Handoff: r.id["review"], Limit: 1, Then: kb.ThenAsk}}})
	r.h.Apply("opencode", "mine2", func(s *hub.Session) {
		s.Status, s.PluginVersion, s.LastReply, s.Cwd = hub.Idle, "0.9.0", "Built it.", r.dir
	})
	_, problems := r.beginFrom(other, "impl", "mine2", "")
	equal(t, "problems", problems, []string{"Claude Code does not have the Slorp plugin, which tells Slorp how each turn ends."})
}

func TestARunBegunFromASessionNeedsNoInput(t *testing.T) {
	r := newRig(t)
	flow := r.graph(kb.ThenAsk, []string{"a", "b"}, "a>b")
	if _, problems, _ := r.e.Begin(flow, r.dir, "", "", nil, false); !slices.Equal(problems, []string{"The run needs an input."}) {
		t.Errorf("an ordinary run with no input = %v", problems)
	}
	id, problems := r.beginFrom(flow, "a", r.mine("Built it.", nil), "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	equal(t, "started", r.oc.texts(), []string{"Built it."})
	if n := r.node(id, "a"); n.Entered != 0 || n.Message.Text != "" {
		t.Errorf("the entry, bound, was sent %+v", n.Message)
	}
}

func TestStoppingARunStopsItsBoundSessionAtWork(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	id := r.fixing(mine)
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	r.is(id, workflow.Stopped)
	equal(t, "stopped", r.oc.halted(), []string{"job_mine"})
}

func TestACutResponseIsReadWholeBeforeTheRunBegunFromItGoesOn(t *testing.T) {
	r := newRig(t)
	whole := "The whole of it."
	r.reads = func(_ context.Context, id, ends string) (string, error) {
		if id != "mine" || ends != cutTail {
			t.Errorf("read %s ending %d runes, want mine ending as kept", id, len([]rune(ends)))
		}
		return whole, nil
	}
	id, problems := r.beginFrom(r.loop(1, "oc"), "impl", r.mine(cutTail, nil), "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	equal(t, "started", r.oc.texts(), []string{review(whole)})
	if n := r.node(id, "impl"); n.Reading || n.State != workflow.Resting {
		t.Errorf("the implementer is %+v", n)
	}
}

func TestRunsFinishedTheMomentTheyBeginAreKeptAsAnyThatEnded(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Looks good.\nWORK APPROVED", nil)
	var ids []string
	for range 51 {
		id, problems := r.beginFrom(r.ends(), "rev", mine, "")
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		r.is(id, workflow.Finished)
		ids = append(ids, id)
	}
	if got := len(r.e.Runs()); got != 50 {
		t.Errorf("%d runs kept, want 50", got)
	}
	if _, ok := r.e.Get(ids[0]); ok {
		t.Error("the oldest run to end is still kept")
	}
	if found, _ := r.st.Get("run", ids[0], &workflow.Run{}); found {
		t.Error("the oldest run to end is still in the database")
	}
	last := r.run(ids[50])
	if last.EndedAt.IsZero() || last.Outcome != workflow.OutcomeSuccess {
		t.Errorf("the latest run ended at %v as %q", last.EndedAt, last.Outcome)
	}
	if _, ok := r.item("run-" + ids[50]); !ok {
		t.Error("the latest run's finish is not under Attention")
	}
	if got := r.runs(); slices.Contains(got, mine) {
		t.Errorf("the hub was told the run's sessions are %v", got)
	}
}

func TestASessionIsJudgedAtWorkAndItsResponseTakenFromOneSightOfIt(t *testing.T) {
	r := newRig(t)
	prompted := time.Now().Add(time.Second)
	mine := r.mine("The previous reply.", func(s *hub.Session) { s.Status, s.PromptAt = hub.Working, prompted })
	r.mu.Lock()
	r.onEnds = func(session string) {
		r.h.Apply("opencode", session, func(s *hub.Session) {
			s.End(hub.Ended{Turn: "t1", Answer: "The new reply.", Outcome: hub.EndAnswered, At: prompted.Add(time.Second)})
			s.Status, s.LastReply = hub.Idle, "The new reply."
		})
	}
	r.mu.Unlock()
	id, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	equal(t, "problems", problems, []string{"The session is at work."})
	if id != "" {
		t.Errorf("a run was begun, which sent %q", r.oc.texts())
	}
}

func TestAnAnswerAgentAndHubCutIsReadWholeWhateverItsTailEndsWith(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "oc"), "the task")
	r.answer(id, "impl", "…"+strings.Repeat("y", hub.ReplyLimit-2)+"\n\n")
	r.only(id, workflow.HeldCut)
	equal(t, "started", r.oc.texts(), []string{"Do the task."})
}

func TestARunNeverStopsASessionGivenSinceToAnotherRun(t *testing.T) {
	for _, tt := range []struct {
		name  string
		reply string
		flow  func(*rig) string
		node  string
		then  workflow.Run
	}{
		{name: "while the other runs", reply: "Built it.", flow: func(r *rig) string { return r.loop(1, "oc") }, node: "impl"},
		{name: "once the other has finished", reply: "WORK APPROVED", flow: (*rig).ends, node: "rev"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			mine := r.mine("Built it.", nil)
			older, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
			if len(problems) > 0 {
				t.Fatal(problems)
			}
			r.answer(older, "rev", "CHANGES REQUIRED")
			r.take(mine)
			if n := r.node(older, "impl"); n.State != workflow.Working {
				t.Fatalf("the implementer is %s, want it working on the fix", n.State)
			}
			r.restart()
			r.is(older, workflow.Paused)
			r.mine(tt.reply, nil)
			newer, problems := r.beginFrom(tt.flow(r), tt.node, mine, "")
			if len(problems) > 0 {
				t.Fatal(problems)
			}
			if err := r.e.Stop(older); err != nil {
				t.Fatal(err)
			}
			r.e.Settle()
			equal(t, "stopped", r.oc.halted(), nil)
			if n := r.node(older, "impl"); n.Session != "" || n.Job != "" {
				t.Errorf("the older run's implementer still has %q as %q", n.Session, n.Job)
			}
			if n := r.node(newer, tt.node); n.Session != mine {
				t.Errorf("the newer run's node is %q, want the session", n.Session)
			}
		})
	}
}

func TestASessionARunIsStartingIsItsFromTheMomentItsLauncherNamesIt(t *testing.T) {
	r := newRig(t)
	var problems []string
	r.cc.during = func() {
		r.cc.list("cc-job-1")
		r.h.Apply("claude", "cc_1", func(s *hub.Session) {
			s.PromptAt, s.LastReply = time.Now().Add(-time.Minute), "Started."
			s.End(hub.Ended{Turn: "t0", Answer: "Started.", Outcome: hub.EndAnswered, At: time.Now()})
		})
		var err error
		_, problems, err = r.e.Begin(r.ends(), r.dir, "", "", r.from(r.ends(), "impl", "cc_1"), false)
		if err != nil {
			t.Error(err)
		}
	}
	r.begin(r.loop(1, "cc"), "the task")
	equal(t, "problems", problems, []string{"The session is a node of a run that is running."})
}

func TestASessionARunIsStartingIsItsBeforeItIsPublished(t *testing.T) {
	r := newRig(t)
	var problems []string
	var once sync.Once
	r.oc.published = func(id string) { once.Do(func() { r.bindAtOnce("opencode", id, &problems) }) }
	r.begin(r.graph(kb.ThenAsk, []string{"one"}), "the task")
	equal(t, "problems", problems, []string{"The session is a node of a run that is running."})
}

func TestASessionARunIsStartingWithPermissionsIsItsBeforeItIsPublished(t *testing.T) {
	r := newRig(t)
	profile, err := r.k.AddProfile(kb.Profile{Name: "cxp", Engine: kb.EngineCodex, CodexSandbox: kb.CodexWorkspaceWrite, CodexApprovals: kb.CodexNever})
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	var session string
	var once sync.Once
	r.cx.published = func(id string) { once.Do(func() { session = id; r.bindAtOnce("codex", id, &problems) }) }
	flow := r.workflow(kb.Workflow{Name: "Codex", Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: profile}}})
	if _, problems, err := r.e.Begin(flow, r.dir, "", "the task", nil, true); err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	equal(t, "problems", problems, []string{"The session is a node of a run that is running."})
	if got := r.k.CodexPermissionsOf(session); got != (kb.CodexPermissions{Sandbox: kb.CodexWorkspaceWrite, Approvals: kb.CodexNever}) {
		t.Errorf("the session was filed with %+v", got)
	}
}

// bindAtOnce has a session of agent answer its first turn and a run be begun
// from it, saying what kept the run from beginning in problems.
func (r *rig) bindAtOnce(agent, id string, problems *[]string) {
	r.h.Apply(agent, id, func(s *hub.Session) {
		s.Status, s.PluginVersion, s.LastReply, s.PromptAt = hub.Idle, "0.9.0", "Answered at once.", time.Now().Add(-time.Minute)
		s.End(hub.Ended{Turn: "t0", Answer: "Answered at once.", Outcome: hub.EndAnswered, At: time.Now()})
	})
	_, got, err := r.e.Begin(r.ends(), r.dir, "", "", r.from(r.ends(), "impl", id), false)
	if err != nil {
		r.t.Error(err)
	}
	*problems = got
}

func TestASessionStaysTheRunsWhileItsStartCannotBeSaved(t *testing.T) {
	r := newRig(t)
	r.led.failing(func(run workflow.Run) bool { n := run.Nodes["one"]; return n != nil && n.State == workflow.Working })
	id := r.begin(r.graph(kb.ThenAsk, []string{"one"}), "the task")
	if n := r.node(id, "one"); n.State != workflow.Starting {
		t.Fatalf("the node is %s, want it still starting", n.State)
	}
	var problems []string
	r.bindAtOnce("opencode", "opencode_1", &problems)
	equal(t, "problems", problems, []string{"The session is a node of a run that is running."})
	r.led.failing(nil)
	r.e.Settle()
	if n := r.node(id, "one"); n.Session != "opencode_1" || n.State != workflow.Working {
		t.Errorf("once the run could be saved its node is %s on %q, want it working on the session", n.State, n.Session)
	}
}

func TestASessionIsGivenToANewRunAndTakenFromTheOldTogetherOrNotAtAll(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	older, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.answer(older, "rev", "CHANGES REQUIRED")
	r.take(mine)
	r.restart()
	r.mine("Built it again.", nil)
	r.led.failing(func(run workflow.Run) bool { return run.ID != older })
	if id, _, err := r.e.Begin(r.loop(1, "oc"), r.dir, "", "", r.from(r.loop(1, "oc"), "impl", mine), false); err == nil || errors.Is(err, workflow.ErrNodeChanged) || id != "" {
		t.Fatalf("Begin = %q, %v; want it to fail", id, err)
	}
	r.led.failing(nil)
	if n := r.node(older, "impl"); n.Session != mine || n.State != workflow.Working {
		t.Errorf("the older run's implementer is %s on %q, want it as it was", n.State, n.Session)
	}
	if saved, _ := r.led.saved(older); saved.Nodes["impl"].Session != mine {
		t.Errorf("the older run was saved with its implementer on %q", saved.Nodes["impl"].Session)
	}
	var kept workflow.Run
	if _, err := r.st.Get("run", older, &kept); err != nil || kept.Nodes["impl"].Session != mine {
		t.Errorf("the store keeps the older run's implementer on %q, %v", kept.Nodes["impl"].Session, err)
	}
	if err := r.e.Stop(older); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if saved, _ := r.led.saved(older); saved.Nodes["impl"].Session != mine {
		t.Errorf("once stopped, the older run was saved with its implementer on %q", saved.Nodes["impl"].Session)
	}
}

// fixing has the session mine, bound to a loop as its implementer, take the
// reviewer's findings and be at work on them, and returns the run.
func (r *rig) fixing(mine string) string {
	r.t.Helper()
	id, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	if len(problems) > 0 {
		r.t.Fatal(problems)
	}
	r.answer(id, "rev", "CHANGES REQUIRED")
	r.take(mine)
	fix := r.node(id, "impl").Message.Text
	r.h.Apply("opencode", mine, func(s *hub.Session) { s.Status, s.PromptAt, s.LastPrompt = hub.Working, time.Now(), fix })
	r.e.Settle()
	if n := r.node(id, "impl"); n.State != workflow.Working {
		r.t.Fatalf("the implementer is %s, want it working on the fix", n.State)
	}
	return id
}

func TestASessionARunIsStoppingIsNotGivenToAnotherUntilItIsStopped(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	older := r.fixing(mine)
	r.oc.mu.Lock()
	r.oc.stopping, r.oc.stopEntered = make(chan struct{}), make(chan struct{}, 1)
	r.oc.mu.Unlock()
	if err := r.e.Stop(older); err != nil {
		t.Fatal(err)
	}
	<-r.oc.stopEntered
	r.h.Apply("opencode", mine, func(s *hub.Session) {
		s.End(hub.Ended{Turn: "t9", Answer: "Fixed.", Outcome: hub.EndAnswered, At: time.Now().Add(time.Second)})
		s.Status, s.LastReply = hub.Idle, "Fixed."
	})
	id, problems, err := r.e.Begin(r.ends(), r.dir, "", "", r.from(r.ends(), "impl", mine), false)
	close(r.oc.stopping)
	r.e.Settle()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "problems", problems, []string{"A run that was stopped is still stopping the session."})
	if id != "" {
		t.Errorf("the session was given to %s while the older run stopped it, which then stopped %v", id, r.oc.halted())
	}
	r.mine("Fixed.", nil)
	if _, problems := r.beginFrom(r.ends(), "impl", mine, ""); len(problems) > 0 {
		t.Errorf("once stopped and opened again, the session = %v", problems)
	}
}

func TestStoppingARunLeavesItsSessionAloneOnceItsTurnHasEnded(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	older := r.fixing(mine)
	r.restart()
	r.mine("Fixed.", nil)
	if err := r.e.Stop(older); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	equal(t, "stopped", r.oc.halted(), nil)
	if n := r.node(older, "impl"); n.State != workflow.Resting || n.Session != mine {
		t.Errorf("the implementer is %s on %q, want it resting on the session", n.State, n.Session)
	}
}

func TestStoppingARunStopsItsSessionWaitingOnTheUserInTheRunsTurn(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	id := r.fixing(mine)
	r.h.Apply("opencode", mine, func(s *hub.Session) { s.Status, s.Pending = hub.Waiting, &hub.Pending{ID: "p1", Tool: "bash"} })
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	equal(t, "stopped", r.oc.halted(), []string{"job_mine"})
}

func TestAReplyQueuedForAStoppedRunNeverReachesTheSessionsNextRun(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	older, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.led.failing(func(run workflow.Run) bool {
		n := run.Nodes["impl"]
		return n != nil && n.State == workflow.Sending && n.Message.ID != ""
	})
	r.answer(older, "rev", "CHANGES REQUIRED")
	r.led.failing(nil)
	if err := r.e.Stop(older); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if _, problems := r.beginFrom(r.ends(), "impl", mine, ""); len(problems) > 0 {
		t.Logf("the session is refused for now: %v", problems)
		r.e.Settle()
	}
	replies, err := r.h.Claim(mine)
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range replies {
		if reply.Text == "Fix: CHANGES REQUIRED" {
			t.Errorf("the session was handed the stopped run's reply %q", reply.Text)
		}
	}
}

func TestAPausedRunTakesBackAReplyByTheIDItSavedBeforeQueueingIt(t *testing.T) {
	r := newRig(t)
	r.h.Apply("opencode", "term", func(s *hub.Session) {
		s.Cwd, s.Status, s.PluginVersion, s.LastPrompt, s.LastReply = r.dir, hub.Idle, "0.9.0", "What I asked", "Built it."
		s.PromptAt = time.Now().Add(-time.Minute)
		s.End(hub.Ended{Turn: "t0", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
	})
	id, problems := r.beginFrom(r.loop(1, "oc"), "impl", "term", "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.answer(id, "rev", "CHANGES REQUIRED")
	reply := r.node(id, "impl").Message.ID
	if got, ok := r.h.Reply(reply); !ok || got.State != hub.Queued {
		t.Fatalf("the reply the run saved, %s, is %+v in the hub", reply, got)
	}
	r.restart()
	if got, _ := r.h.Reply(reply); got.State != hub.Dropped || got.Reason != hub.ReasonCancelled {
		t.Errorf("after the restart the reply is %s, %q; want it taken back", got.State, got.Reason)
	}
}

func TestAReplyQueuedJustBeforeARestartIsTakenBack(t *testing.T) {
	r := newRig(t)
	term := func() {
		r.h.Apply("opencode", "term", func(s *hub.Session) {
			s.Cwd, s.Status, s.PluginVersion, s.LastPrompt, s.LastReply = r.dir, hub.Idle, "0.9.0", "What I asked", "Built it."
			s.PromptAt = time.Now().Add(-time.Minute)
			s.End(hub.Ended{Turn: "t0", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
		})
	}
	term()
	older, problems := r.beginFrom(r.loop(1, "oc"), "impl", "term", "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.led.failing(func(run workflow.Run) bool {
		n := run.Nodes["impl"]
		return n != nil && n.State == workflow.Sending && n.Message.ID != ""
	})
	r.answer(older, "rev", "CHANGES REQUIRED")
	r.restart()
	r.led.failing(nil)
	term()
	if err := r.e.Stop(older); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	replies, err := r.h.Claim("term")
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range replies {
		if reply.Text == "Fix: CHANGES REQUIRED" {
			t.Errorf("after the restart the stopped run's reply %q was still handed out", reply.Text)
		}
	}
}

func TestWhatCameOfEachActIsKeptUntilItsRunCanBeSaved(t *testing.T) {
	t.Run("a reply that could not be queued", func(t *testing.T) {
		r := newRig(t)
		mine := r.mine("Built it.", nil)
		id, _ := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
		r.h.CloseManaged("token_" + mine)
		r.led.failing(func(run workflow.Run) bool { return len(run.Held) > 0 })
		r.answer(id, "rev", "CHANGES REQUIRED")
		r.led.failing(nil)
		r.e.Settle()
		if h := r.only(id, workflow.HeldFailed); h.Node != "impl" {
			t.Errorf("held %+v", h)
		}
	})
	t.Run("a reply taken back", func(t *testing.T) {
		r := newRig(t)
		mine := r.mine("Built it.", nil)
		id, _ := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
		r.answer(id, "rev", "CHANGES REQUIRED")
		r.led.failing(func(run workflow.Run) bool {
			n := run.Nodes["impl"]
			return n.State == workflow.Resting && run.State == workflow.Stopped
		})
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		_, problems := r.beginFrom(r.ends(), "impl", mine, "")
		equal(t, "problems", problems, []string{"A run has not yet kept what came of what it last did with the session."})
		r.led.failing(nil)
		r.e.Settle()
		if n := r.node(id, "impl"); n.State != workflow.Resting {
			t.Errorf("the implementer is %s, want it resting once its reply was taken back", n.State)
		}
		if _, problems := r.beginFrom(r.ends(), "impl", mine, ""); len(problems) > 0 {
			t.Errorf("once kept, the session = %v", problems)
		}
	})
	t.Run("a response read whole", func(t *testing.T) {
		r := newRig(t)
		r.reads = func(context.Context, string, string) (string, error) { return "The whole of it.", nil }
		r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.Bound && !n.Reading })
		id, problems := r.beginFrom(r.loop(1, "oc"), "impl", r.mine(cutTail, nil), "")
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		if n := r.node(id, "impl"); !n.Reading {
			t.Fatalf("the implementer is %+v, want it still reading", n)
		}
		r.led.failing(nil)
		r.e.Settle()
		equal(t, "started", r.oc.texts(), []string{review("The whole of it.")})
	})
}

func TestASessionARunStartsIsNamedInTheRunBeforeItsLauncherReturns(t *testing.T) {
	for _, profile := range []string{"oc", "cc"} {
		t.Run(profile, func(t *testing.T) {
			r := newRig(t)
			r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.State == workflow.Working })
			id := r.begin(r.loop(1, profile), "the task")
			r.restart()
			r.led.failing(nil)
			r.is(id, workflow.Paused)
			n := r.node(id, "impl")
			if n.Session == "" && n.Job == "" {
				t.Fatalf("after the restart the implementer is %s and names no session", n.State)
			}
			if profile != "cc" {
				return
			}
			r.h.Apply("claude", "cc_1", func(s *hub.Session) {
				s.Status, s.LastReply, s.PromptAt = hub.Idle, "Done.", time.Now().Add(-time.Minute)
				s.End(hub.Ended{Turn: "t1", Answer: "Done.", Outcome: hub.EndAnswered, At: time.Now()})
			})
			_, problems := r.beginFrom(r.ends(), "impl", "cc_1", "")
			equal(t, "problems", problems, []string{"A paused run was starting the session. Stop that run first."})
		})
	}
}

func TestALaunchWhoseRunCannotBeSavedNamingItsSessionGoesNoFurther(t *testing.T) {
	r := newRig(t)
	r.led.failing(func(run workflow.Run) bool {
		n := run.Nodes["one"]
		return n != nil && n.State == workflow.Starting && n.Session != ""
	})
	id := r.begin(r.graph(kb.ThenAsk, []string{"one"}), "the task")
	r.led.failing(nil)
	if slices.ContainsFunc(r.h.Sessions(), func(s hub.Session) bool { return s.ID == "opencode_1" }) {
		t.Error("the session was opened though no saved run names it")
	}
	if h := r.only(id, workflow.HeldFailed); h.Node != "one" {
		t.Errorf("held %+v", h)
	}
}

func TestAStartWhoseFirstMessageMayNotHaveGoneKeepsItsSession(t *testing.T) {
	r := newRig(t)
	r.oc.unknown = true
	id := r.begin(r.graph(kb.ThenAsk, []string{"one"}), "the task")
	if n := r.node(id, "one"); n.Session != "opencode_1" || n.State != workflow.Working {
		t.Errorf("the node is %s on %q, want it working on the session it started", n.State, n.Session)
	}
	if held := r.run(id).Held; len(held) != 0 {
		t.Errorf("the run holds %+v, offering to start another session", held)
	}
}

func TestNoStopReachesASessionNotKnownToBeInTheRunsTurn(t *testing.T) {
	t.Run("a reply dropped as it was taken back", func(t *testing.T) {
		r := newRig(t)
		mine := r.mine("Built it.", nil)
		id, _ := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
		r.answer(id, "rev", "CHANGES REQUIRED")
		r.mu.Lock()
		r.onCancel = func(reply string) {
			r.h.Claim(mine)
			r.h.AckDropped(reply, "The session is gone.")
		}
		r.mu.Unlock()
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		equal(t, "stopped", r.oc.halted(), nil)
		if n := r.node(id, "impl"); n.State != workflow.Resting {
			t.Errorf("the implementer is %s, want it resting", n.State)
		}
	})
	t.Run("a first turn over before its start returned", func(t *testing.T) {
		r := newRig(t)
		var id string
		var once sync.Once
		r.oc.published = func(session string) {
			once.Do(func() {
				if err := r.e.Stop(id); err != nil {
					t.Error(err)
				}
				r.mu.Lock()
				first := r.first[session]
				r.mu.Unlock()
				r.h.Apply("opencode", session, func(s *hub.Session) {
					s.End(hub.Ended{Turn: "t1", Replies: []string{first}, Answer: "Done.", Outcome: hub.EndAnswered, At: time.Now()})
					s.Status, s.LastReply = hub.Idle, "Done."
				})
			})
		}
		flow := r.graph(kb.ThenAsk, []string{"one"})
		var problems []string
		var err error
		id, problems, err = r.e.Begin(flow, r.dir, "", "the task", nil, false)
		if err != nil || len(problems) > 0 {
			t.Fatal(problems, err)
		}
		r.e.Settle()
		equal(t, "stopped", r.oc.halted(), nil)
		if n := r.node(id, "one"); n.State != workflow.Resting {
			t.Errorf("the node is %s, want it resting", n.State)
		}
	})
	t.Run("a Claude Code session in the background after a restart", func(t *testing.T) {
		r := newRig(t)
		id := r.begin(r.loop(1, "cc"), "the task")
		r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.State != workflow.Working })
		r.answer(id, "impl", "Built it.")
		r.restart()
		r.led.failing(nil)
		if n := r.node(id, "impl"); n.State != workflow.Working {
			t.Fatalf("after the restart the implementer is %s, want it as last saved, working", n.State)
		}
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		if !slices.ContainsFunc(r.h.Sessions(), func(s hub.Session) bool { return s.ID == "cc_1" }) {
			t.Error("the session was stopped though Slorp could not tell whether it was at work")
		}
		if n := r.node(id, "impl"); n.State != workflow.Resting || n.Stuck != workflow.StuckUntold {
			t.Errorf("the implementer is %s, stuck %q; want it resting and saying Slorp could not tell", n.State, n.Stuck)
		}
	})
}

func TestAStopActsOnTheJobTheRunKeptAndHoldsTheSessionUntilItIsSeenToGo(t *testing.T) {
	t.Run("a session not yet listed", func(t *testing.T) {
		r := newRig(t)
		r.cc.unlisted = true
		id := r.begin(r.loop(1, "cc"), "the task")
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		r.cc.list("cc-job-1")
		r.e.Settle()
		equal(t, "stopped", r.cc.halted(), []string{"cc-job-1"})
	})
	t.Run("a stopped session still listed", func(t *testing.T) {
		r := newRig(t)
		r.cc.stale = true
		id := r.begin(r.loop(1, "cc"), "the task")
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		equal(t, "stopped", r.cc.halted(), []string{"cc-job-1"})
		r.h.Apply("claude", "cc_1", func(s *hub.Session) {
			s.LastReply, s.PromptAt = "Done.", time.Now().Add(-time.Minute)
			s.End(hub.Ended{Turn: "t9", Answer: "Done.", Outcome: hub.EndAnswered, At: time.Now()})
		})
		_, problems := r.beginFrom(r.ends(), "impl", "cc_1", "")
		equal(t, "problems", problems, []string{"A run that was stopped is still stopping the session."})
		r.cc.gone("cc-job-1")
		r.e.Settle()
		r.cc.list("cc-job-1")
		_, problems = r.beginFrom(r.ends(), "impl", "cc_1", "")
		if slices.Contains(problems, "A run that was stopped is still stopping the session.") {
			t.Errorf("once seen to go and listed again, the session = %v", problems)
		}
	})
}

func TestStoppingARunStopsANodeOnTheLocalModelThroughClaudeCode(t *testing.T) {
	r := newRig(t)
	r.h.SetSummarizer(hub.Summarizer{Model: "lab/local"})
	profile, err := r.k.AddProfile(kb.Profile{Name: "lm", Engine: kb.EngineLocal, PermissionMode: kb.PermissionAcceptEdits})
	if err != nil {
		t.Fatal(err)
	}
	r.id["lm"] = profile
	id := r.begin(r.loop(1, "lm"), "the task")
	if n := r.node(id, "impl"); n.State != workflow.Working || n.Job != "cc-job-1" {
		t.Fatalf("the implementer is %s as %q, want it working on Claude Code", n.State, n.Job)
	}
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	equal(t, "stopped", r.cc.halted(), []string{"cc-job-1"})
}

func TestStopLeavesAManualTurnAfterTheRunsTurnEndedAndTheHubForgotIt(t *testing.T) {
	for _, tt := range []struct {
		name  string
		saved bool // whether the run took in the end of its turn before the hub forgot it
	}{{"its end kept by the run", true}, {"its end never seen by the run", false}} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			id := r.begin(r.loop(1, "cc"), "the task")
			if !tt.saved {
				r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.Turn != nil })
			}
			r.end(id, "impl", hub.EndInterrupted, "")
			r.cc.gone("cc-job-1")
			r.cc.list("cc-job-1")
			r.led.failing(nil)
			r.h.Apply("claude", "cc_1", func(s *hub.Session) { s.Status, s.PromptAt, s.LastPrompt = hub.Working, time.Now(), "Typed by hand." })
			r.e.Settle()
			if err := r.e.Stop(id); err != nil {
				t.Fatal(err)
			}
			r.e.Settle()
			equal(t, "stopped", r.cc.halted(), nil)
			want := workflow.StuckUntold
			if tt.saved {
				want = ""
			}
			if n := r.node(id, "impl"); n.State != workflow.Resting || n.Stuck != want {
				t.Errorf("the implementer is %s, stuck %q; want it resting, stuck %q", n.State, n.Stuck, want)
			}
		})
	}
}

func TestALaunchThatFailedAfterNamingItsSessionKeepsItUnsure(t *testing.T) {
	t.Run("Claude Code exiting after it named the job", func(t *testing.T) {
		r := newRig(t)
		r.cc.exited = errors.New("claude exited 1")
		id := r.begin(r.loop(1, "cc"), "the task")
		n := r.node(id, "impl")
		if n.Job != "cc-job-1" || n.State == workflow.Fresh || !n.MayHaveBegun || len(r.run(id).Held) > 0 {
			t.Fatalf("the implementer is %s by job %q, may have begun %v, the run holding %+v; want it keeping the job, unsure", n.State, n.Job, n.MayHaveBegun, r.run(id).Held)
		}
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		equal(t, "stopped", r.cc.halted(), nil)
		if n := r.node(id, "impl"); n.Stuck != workflow.StuckUntold {
			t.Errorf("the implementer, its start unsure, is stuck %q once stopped", n.Stuck)
		}
	})
	t.Run("Claude Code exiting before its roster lists the job", func(t *testing.T) {
		r := newRig(t)
		r.cc.exited, r.cc.unlisted = errors.New("claude exited 1"), true
		id := r.begin(r.loop(1, "cc"), "the task")
		if n := r.node(id, "impl"); n.Job != "cc-job-1" || !n.MayHaveBegun || len(r.run(id).Held) > 0 {
			t.Errorf("the implementer is %s by job %q, may have begun %v; want it keeping the job, unsure", n.State, n.Job, n.MayHaveBegun)
		}
	})
	t.Run("its unsureness not yet kept when its session is listed", func(t *testing.T) {
		r := newRig(t)
		r.cc.exited = errors.New("claude exited 1")
		r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.MayHaveBegun })
		id := r.begin(r.loop(1, "cc"), "the task")
		r.led.failing(nil)
		r.e.Settle()
		if n := r.node(id, "impl"); !n.MayHaveBegun {
			t.Errorf("the implementer is %s and taken to have begun", n.State)
		}
	})
	t.Run("Codex failing before the engine's checkpoint", func(t *testing.T) {
		r := newRig(t)
		r.cx.unnamed = true
		codex := r.workflow(kb.Workflow{Name: "Codex", Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: r.id["cx"]}}})
		id, problems, err := r.e.Begin(codex, r.dir, "", "the task", nil, true)
		if err != nil || len(problems) > 0 {
			t.Fatal(problems, err)
		}
		r.e.Settle()
		if n := r.node(id, "a"); n.State != workflow.Fresh || n.Session != "" {
			t.Errorf("the node is %s on %q, want it fresh", n.State, n.Session)
		}
		if h := r.only(id, workflow.HeldFailed); h.Node != "a" {
			t.Errorf("held %+v", h)
		}
	})
}

// fixQueued has the session term, as OpenCode's bridge would show one the user
// started, the implementer of a loop whose reviewer asked for changes, the fix
// queued to it and not yet claimed; it returns the run and the reply.
func (r *rig) fixQueued() (string, string) {
	r.t.Helper()
	r.term()
	id, problems := r.beginFrom(r.loop(1, "oc"), "impl", "term", "")
	if len(problems) > 0 {
		r.t.Fatal(problems)
	}
	r.answer(id, "rev", "CHANGES REQUIRED")
	reply := r.node(id, "impl").Message.ID
	if got, ok := r.h.Reply(reply); !ok || got.State != hub.Queued || got.Text != "Fix: CHANGES REQUIRED" {
		r.t.Fatalf("the fix %s is %+v in the hub, want it queued", reply, got)
	}
	return id, reply
}

// term has the session term open and done with a turn, as OpenCode's bridge
// tells of a session the user started.
func (r *rig) term() {
	r.h.Apply("opencode", "term", func(s *hub.Session) {
		s.Cwd, s.Status, s.PluginVersion, s.LastPrompt, s.LastReply = r.dir, hub.Idle, "0.9.0", "What I asked", "Built it."
		s.PromptAt = time.Now().Add(-time.Minute)
		s.End(hub.Ended{Turn: "t0", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
	})
}

// heldOut reports whether the session term would hand its bridge the reply.
func (r *rig) heldOut(reply string) bool {
	got, _ := r.h.Reply(reply)
	return got.State == hub.Queued || got.State == hub.Claimed
}

func TestAStoppedRunsReplyIsTakenBackOrHoldsItsSessionUntilItIsSettled(t *testing.T) {
	t.Run("a reply whose taking back could not be saved", func(t *testing.T) {
		r := newRig(t)
		id, reply := r.fixQueued()
		r.mu.Lock()
		r.cancelFails = true
		r.mu.Unlock()
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		_, problems := r.beginFrom(r.ends(), "impl", "term", "")
		equal(t, "problems", problems, []string{"A run has not yet kept what came of what it last did with the session.",
			"A message a run sent the session is not yet known to have reached it or been taken back."})
		r.mu.Lock()
		r.cancelFails = false
		r.mu.Unlock()
		r.h.Touch()
		r.e.Settle()
		if r.heldOut(reply) {
			t.Error("the stopped run's reply can still be handed out")
		}
	})
	t.Run("a reply claimed before the run stopped", func(t *testing.T) {
		r := newRig(t)
		id, reply := r.fixQueued()
		if _, err := r.h.Claim("term"); err != nil {
			t.Fatal(err)
		}
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		_, problems := r.beginFrom(r.ends(), "impl", "term", "")
		equal(t, "problems", problems, []string{"A message a run sent the session is not yet known to have reached it or been taken back."})
		if err := r.h.AckDropped(reply, "The bridge could not submit it."); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		if _, problems := r.beginFrom(r.ends(), "impl", "term", ""); len(problems) > 0 {
			t.Errorf("once the reply was dropped, the session = %v", problems)
		}
	})
	t.Run("a reply not taken back before a restart", func(t *testing.T) {
		r := newRig(t)
		_, reply := r.fixQueued()
		r.mu.Lock()
		r.cancelFails = true
		r.mu.Unlock()
		r.restart()
		r.halt()
		r.mu.Lock()
		r.cancelFails = false
		r.mu.Unlock()
		if !r.heldOut(reply) {
			t.Fatal("the reply was taken back though taking it back failed")
		}
		r.open()
		if r.heldOut(reply) {
			t.Error("after a second restart the paused run's reply can still be handed out")
		}
	})
}

func TestALaunchNamingASessionAnotherRunHoldsDoesNotTakeIt(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	older, problems := r.beginFrom(r.loop(1, "cc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.cc.later, r.cc.jobAs = true, "cc-job-mine"
	newer := r.begin(r.loop(1, "cc"), "the task")
	if n := r.node(newer, "impl"); n.Job == "cc-job-mine" || n.Session == mine {
		t.Errorf("the newer run's implementer names %q by job %q, the older run's session", n.Session, n.Job)
	}
	if n := r.node(older, "impl"); n.Session != mine {
		t.Errorf("the older run's implementer names %q, want its own session", n.Session)
	}
}

func TestALaunchReturningASessionAnotherRunHoldsDoesNotTakeIt(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	older, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.oc.returns = mine
	newer := r.begin(r.graph(kb.ThenAsk, []string{"one"}), "the task")
	if n := r.node(newer, "one"); n.Session == mine || n.Job != "" {
		t.Errorf("the newer run's node names %q by job %q, the older run's session", n.Session, n.Job)
	}
	if h := r.only(newer, workflow.HeldFailed); h.Why != "The session its launcher named is another run's." {
		t.Errorf("the newer run's start failed for %q", h.Why)
	}
	if n := r.node(older, "impl"); n.Session != mine {
		t.Errorf("the older run's implementer names %q, want its own session", n.Session)
	}
}

func TestStopLeavesAManualTurnTheRunCannotTellFromItsOwn(t *testing.T) {
	t.Run("the session listed again while it is looked at", func(t *testing.T) {
		r := newRig(t)
		id := r.begin(r.loop(1, "cc"), "the task")
		r.led.failing(func(run workflow.Run) bool {
			n := run.Nodes["impl"]
			return run.State == workflow.Running && n != nil && n.State != workflow.Working
		})
		r.answer(id, "impl", "Built it.")
		r.h.Apply("claude", "cc_1", func(s *hub.Session) { s.Status = hub.Working })
		r.e.Settle()
		r.mu.Lock()
		r.onEnds = func(string) {
			r.cc.gone("cc-job-1")
			r.cc.list("cc-job-1")
		}
		r.mu.Unlock()
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.led.failing(nil)
		r.e.Settle()
		equal(t, "stopped", r.cc.halted(), nil)
	})
	t.Run("a turn typed by hand after the run's turn ended unheard", func(t *testing.T) {
		r := newRig(t)
		id := r.begin(r.loop(1, "cc"), "the task")
		r.h.Apply("claude", "cc_1", func(s *hub.Session) {
			s.Status, s.PromptAt, s.LastPrompt = hub.Working, time.Now().Add(time.Second), "Typed by hand."
		})
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		equal(t, "stopped", r.cc.halted(), nil)
		if n := r.node(id, "impl"); n.State != workflow.Resting || n.Stuck != workflow.StuckUntold {
			t.Errorf("the implementer is %s, stuck %q; want it resting, not known to be at work", n.State, n.Stuck)
		}
	})
}

func TestASessionALaunchReturnsIsTheRunsBeforeItsStartIsSaved(t *testing.T) {
	r := newRig(t)
	r.h.Apply("opencode", "loose", func(s *hub.Session) {
		s.Cwd, s.Status, s.PluginVersion, s.LastPrompt, s.LastReply = r.dir, hub.Idle, "0.9.0", "Do the task.", "Done."
		s.PromptAt = time.Now().Add(-time.Minute)
		s.End(hub.Ended{Turn: "t0", Answer: "Done.", Outcome: hub.EndAnswered, At: time.Now()})
	})
	r.oc.returns = "loose"
	r.led.failing(func(run workflow.Run) bool { n := run.Nodes["one"]; return n != nil && n.State == workflow.Working })
	first := r.begin(r.graph(kb.ThenAsk, []string{"one"}), "the task")
	_, problems := r.beginFrom(r.ends(), "impl", "loose", "")
	r.led.failing(nil)
	r.e.Settle()
	if len(problems) == 0 {
		t.Errorf("a second run was begun from the session the first run's launch returned, which the first now names as %q", r.node(first, "one").Session)
	}
}

func TestALaunchKnownByItsJobDoesNotTakeASessionAnotherRunHoldsWhenItIsListed(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	older, problems := r.beginFrom(r.loop(1, "cc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.cc.later = true
	newer := r.begin(r.loop(1, "cc"), "the task")
	if n := r.node(newer, "impl"); n.Job != "cc-job-1" || n.Session != "" {
		t.Fatalf("the newer run's implementer is %q by job %q, want it known by its job alone", n.Session, n.Job)
	}
	r.cc.mu.Lock()
	for i := range r.cc.roster {
		if r.cc.roster[i].ID == mine {
			r.cc.roster[i].Job = "cc-job-1"
		}
	}
	roster := slices.Clone(r.cc.roster)
	r.cc.mu.Unlock()
	r.h.SetRoster("claude", roster)
	r.e.Settle()
	if n := r.node(newer, "impl"); n.Session == mine {
		t.Errorf("the newer run's implementer took the older run's session %q once its job was listed as it", mine)
	}
	if n := r.node(older, "impl"); n.Session != mine {
		t.Errorf("the older run's implementer names %q, want its own session", n.Session)
	}
}

func TestALaunchRefusedTheSessionItReturnedFilesNothingOfIt(t *testing.T) {
	r := newRig(t)
	mine := r.mine("Built it.", nil)
	kept, err := r.k.Create("Kept", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.k.Create("Other", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.k.File(mine, kept.ID, "", kb.CodexPermissions{}); err != nil {
		t.Fatal(err)
	}
	if _, problems := r.beginFrom(r.loop(1, "oc"), "impl", mine, ""); len(problems) > 0 {
		t.Fatal(problems)
	}
	r.oc.returns = mine
	newer, problems, err := r.e.Begin(r.graph(kb.ThenAsk, []string{"one"}), r.dir, other.ID, "the task", nil, false)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	if h := r.only(newer, workflow.HeldFailed); h.Why != "The session its launcher named is another run's." {
		t.Errorf("the newer run's start failed for %q", h.Why)
	}
	i := slices.IndexFunc(r.h.Sessions(), func(s hub.Session) bool { return s.ID == mine })
	if i < 0 || r.h.Sessions()[i].Effort != kept.ID {
		t.Errorf("the older run's session is filed under %q, want %q as it was", r.h.Sessions()[i].Effort, kept.ID)
	}
}

func TestALaunchRefusedAtItsCheckpointKeepsNoPermissionsForTheSession(t *testing.T) {
	r := newRig(t)
	r.h.Apply("codex", "codex_1", func(s *hub.Session) {
		s.Cwd, s.Status, s.LastPrompt, s.LastReply = r.dir, hub.Idle, "What I asked", "Built it."
		s.PromptAt = time.Now().Add(-time.Minute)
		s.End(hub.Ended{Turn: "t0", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
	})
	if _, problems := r.beginFrom(r.loop(1, "oc"), "impl", "codex_1", ""); len(problems) > 0 {
		t.Fatal(problems)
	}
	profile, err := r.k.AddProfile(kb.Profile{Name: "cxp", Engine: kb.EngineCodex, CodexSandbox: kb.CodexWorkspaceWrite, CodexApprovals: kb.CodexNever})
	if err != nil {
		t.Fatal(err)
	}
	flow := r.workflow(kb.Workflow{Name: "Codex", Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: profile}}})
	if _, problems, err := r.e.Begin(flow, r.dir, "", "the task", nil, true); err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	if got := r.k.CodexPermissionsOf("codex_1"); got != (kb.CodexPermissions{}) {
		t.Errorf("the other run's session was given %+v by a launch that was refused it", got)
	}
}

func TestAReplyARunSentIsHandedToNoOneElseUntilItIsSettled(t *testing.T) {
	t.Run("claimed after a restart whose taking back failed", func(t *testing.T) {
		r := newRig(t)
		_, reply := r.fixQueued()
		r.mu.Lock()
		r.cancelFails = true
		r.mu.Unlock()
		r.restart()
		r.term()
		claimed, err := r.h.Claim("term")
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(claimed, func(c hub.Reply) bool { return c.ID == reply }) {
			t.Error("the paused run's reply was handed to the session's bridge before it was taken back")
		}
	})
	t.Run("claimed by a run trimmed since", func(t *testing.T) {
		r := newRig(t)
		id, reply := r.fixQueued()
		if _, err := r.h.Claim("term"); err != nil {
			t.Fatal(err)
		}
		if got, _ := r.h.Reply(reply); got.State != hub.Claimed {
			t.Fatalf("the reply is %s, want it claimed", got.State)
		}
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		w := r.graph(kb.ThenAsk, []string{"one"})
		for i := range 50 {
			run := r.begin(w, fmt.Sprintf("task %d", i))
			r.answer(run, "one", "Done.")
		}
		_, problems := r.beginFrom(r.ends(), "impl", "term", "")
		equal(t, "problems", problems, []string{"A message a run sent the session is not yet known to have reached it or been taken back."})
	})
	t.Run("moved to the session that continues its own", func(t *testing.T) {
		r := newRig(t)
		mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
		id, problems := r.beginFrom(r.loop(1, "cc"), "impl", mine, "")
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		r.answer(id, "rev", "CHANGES REQUIRED")
		reply := r.node(id, "impl").Message.ID
		if got, _ := r.h.Reply(reply); got.State != hub.Queued || got.SessionID != mine {
			t.Fatalf("the fix is %+v, want it queued for the session", got)
		}
		r.h.Link("cc_next", mine)
		r.cc.mu.Lock()
		r.cc.roster = []hub.Session{{ID: "cc_next", Agent: "claude", Kind: "background", Job: "cc-job-next", Cwd: r.dir, Status: hub.Working}}
		roster := slices.Clone(r.cc.roster)
		r.cc.mu.Unlock()
		r.h.SetRoster("claude", roster)
		if got, _ := r.h.Reply(reply); got.SessionID != "cc_next" {
			t.Fatalf("the fix is for %q, want it moved to the session that continues the conversation", got.SessionID)
		}
		r.h.Apply("claude", "cc_next", func(s *hub.Session) {
			s.LastPrompt, s.PromptAt, s.LastReply = "What I asked", time.Now().Add(-time.Minute), "Built it."
			s.End(hub.Ended{Turn: "t9", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
		})
		r.e.Settle()
		_, problems = r.beginFrom(r.ends(), "impl", "cc_next", "")
		if !slices.Contains(problems, "A message a run sent the session is not yet known to have reached it or been taken back.") {
			t.Errorf("a run begun from the session the fix now waits for = %v", problems)
		}
	})
}

func TestASessionAnUnsureLaunchReturnedIsTheRunsWhileItsStartIsNotSaved(t *testing.T) {
	r := newRig(t)
	r.cc.exited, r.cc.exitedNamed = fmt.Errorf("%w: claude exited 1", hub.ErrLifecycleUnknown), true
	r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.MayHaveBegun })
	first := r.begin(r.loop(1, "cc"), "the task")
	r.cc.mu.Lock()
	for i := range r.cc.roster {
		if r.cc.roster[i].ID == "cc_1" {
			r.cc.roster[i].Job = "cc-job-resumed"
		}
	}
	roster := slices.Clone(r.cc.roster)
	r.cc.mu.Unlock()
	r.h.SetRoster("claude", roster)
	r.h.Apply("claude", "cc_1", func(s *hub.Session) {
		s.LastPrompt, s.PromptAt, s.LastReply = "Do the task.", time.Now().Add(-time.Minute), "Done."
		s.End(hub.Ended{Turn: "t1", Answer: "Done.", Outcome: hub.EndAnswered, At: time.Now()})
	})
	second, problems := r.beginFrom(r.ends(), "impl", "cc_1", "")
	r.led.failing(nil)
	r.e.Settle()
	if len(problems) == 0 {
		t.Errorf("a second run, %s, was begun from the session the first run's unsure launch returned, which the first names as %q", second, r.node(first, "impl").Session)
	}
}

func TestALaunchWhosePermissionsCouldNotBeKeptBeforeItsPromptWentCanBeTriedAgain(t *testing.T) {
	r := newRig(t)
	profile, err := r.k.AddProfile(kb.Profile{Name: "cxp", Engine: kb.EngineCodex, CodexSandbox: kb.CodexWorkspaceWrite, CodexApprovals: kb.CodexNever})
	if err != nil {
		t.Fatal(err)
	}
	flow := r.workflow(kb.Workflow{Name: "Codex", Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: profile}}})
	r.kbs.failing.Store(true)
	id, problems, err := r.e.Begin(flow, r.dir, "", "the task", nil, true)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	r.e.Settle()
	r.kbs.failing.Store(false)
	if n := r.node(id, "a"); n.State != workflow.Fresh || n.Session != "" || n.MayHaveBegun {
		t.Errorf("the node is %s on %q, may have begun %v; want it fresh, its start to be tried again", n.State, n.Session, n.MayHaveBegun)
	}
	h := r.only(id, workflow.HeldFailed)
	if err := r.e.Send(id, h.ID, h.Text); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	if n := r.node(id, "a"); n.State != workflow.Working || n.Session != "codex_2" {
		t.Errorf("tried again, the node is %s on %q, want it working on a session of its own", n.State, n.Session)
	}
}

func TestAReplyMovedToAContinuationAnotherRunHoldsIsNotHandedToIt(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	first, problems := r.beginFrom(r.loop(1, "cc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.h.Link("cc_next", mine)
	r.cc.mu.Lock()
	r.cc.roster = append(r.cc.roster, hub.Session{ID: "cc_next", Agent: "claude", Kind: "background", Job: "cc-job-next", Cwd: r.dir, Status: hub.Working})
	roster := slices.Clone(r.cc.roster)
	r.cc.mu.Unlock()
	r.h.SetRoster("claude", roster)
	r.h.Apply("claude", "cc_next", func(s *hub.Session) {
		s.LastPrompt, s.PromptAt, s.LastReply = "What I asked", time.Now().Add(-time.Minute), "Built it."
		s.End(hub.Ended{Turn: "t9", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
	})
	if _, problems := r.beginFrom(r.ends(), "impl", "cc_next", ""); len(problems) > 0 {
		t.Fatal(problems)
	}
	r.answer(first, "rev", "CHANGES REQUIRED")
	reply := r.node(first, "impl").Message.ID
	if got, _ := r.h.Reply(reply); got.State != hub.Queued || got.SessionID != mine {
		t.Fatalf("the fix is %+v, want it queued for the first run's session", got)
	}
	r.cc.gone("cc-job-mine")
	r.e.Settle()
	claimed, err := r.h.Claim("cc_next")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(claimed, func(c hub.Reply) bool { return c.ID == reply }) {
		t.Error("the second run's session was handed the first run's fix")
	}
	if got, _ := r.h.Reply(reply); got.SessionID == "cc_next" {
		t.Error("the first run's fix was moved to the session the second run holds")
	}
}

func TestBindingAndStopReadWhatTheHubHoldsAtOneMoment(t *testing.T) {
	t.Run("a reply claimed when the session is seen idle", func(t *testing.T) {
		r := newRig(t)
		id, reply := r.fixQueued()
		if _, err := r.h.Claim("term"); err != nil {
			t.Fatal(err)
		}
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		r.mu.Lock()
		r.onReply = func(string) {
			r.h.Ack(reply, hub.Delivered)
			r.h.Apply("opencode", "term", func(s *hub.Session) { s.Status, s.PromptAt = hub.Working, time.Now() })
		}
		r.mu.Unlock()
		second, problems := r.beginFrom(r.ends(), "impl", "term", "")
		if len(problems) == 0 {
			t.Errorf("a run, %s, was begun from a session that was never both idle and free of the stopped run's reply", second)
		}
	})
	t.Run("a stopped run's reply withheld before the run reads stopped", func(t *testing.T) {
		r := newRig(t)
		id, reply := r.fixQueued()
		var seen string
		r.mu.Lock()
		r.onWithhold = func(replies []string) {
			if seen == "" && slices.Contains(replies, reply) {
				got, _ := r.e.Get(id)
				seen = got.State
			}
		}
		r.mu.Unlock()
		if err := r.e.Stop(id); err != nil {
			t.Fatal(err)
		}
		r.e.Settle()
		if seen == workflow.Stopped {
			t.Error("the run read stopped before its reply was withheld")
		}
	})
}

func TestStopLeavesASessionThatBeganATurnOfItsOwnSinceTheRunsMessage(t *testing.T) {
	r := newRig(t)
	id := r.begin(r.loop(1, "cc"), "the task")
	r.h.Apply("claude", "cc_1", func(s *hub.Session) {
		s.Status, s.TurnAt, s.TurnUntold = hub.Working, time.Now().Add(time.Second), true
	})
	r.e.Settle()
	if err := r.e.Stop(id); err != nil {
		t.Fatal(err)
	}
	r.e.Settle()
	equal(t, "stopped", r.cc.halted(), nil)
	if n := r.node(id, "impl"); n.State != workflow.Resting || n.Stuck != workflow.StuckUntold {
		t.Errorf("the implementer is %s, stuck %q; want it resting, not known to be at work", n.State, n.Stuck)
	}
}

// continued has the session cc_next, which continues the Claude Code session
// mine, open and done with a turn beside it.
func (r *rig) continued(mine string) {
	r.t.Helper()
	r.h.Link("cc_next", mine)
	r.cc.mu.Lock()
	r.cc.roster = append(r.cc.roster, hub.Session{ID: "cc_next", Agent: "claude", Kind: "background", Job: "cc-job-next", Cwd: r.dir, Status: hub.Working})
	roster := slices.Clone(r.cc.roster)
	r.cc.mu.Unlock()
	r.h.SetRoster("claude", roster)
	r.h.Apply("claude", "cc_next", func(s *hub.Session) {
		s.LastPrompt, s.PromptAt, s.LastReply = "What I asked", time.Now().Add(-time.Minute), "Built it."
		s.End(hub.Ended{Turn: "t9", Answer: "Built it.", Outcome: hub.EndAnswered, At: time.Now()})
	})
}

func TestASessionIsJudgedFreeAndTakenForARunAtOneMoment(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	first, problems := r.beginFrom(r.loop(1, "cc"), "impl", mine, "")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	r.continued(mine)
	r.answer(first, "rev", "CHANGES REQUIRED")
	reply := r.node(first, "impl").Message.ID
	if got, _ := r.h.Reply(reply); got.State != hub.Queued || got.SessionID != mine {
		t.Fatalf("the fix is %+v, want it queued for the first run's session", got)
	}
	var claimed []hub.Reply
	closeAndClaim := func() {
		r.cc.gone("cc-job-mine")
		got, err := r.h.Claim("cc_next")
		if err != nil {
			t.Error(err)
		}
		claimed = append(claimed, got...)
	}
	r.mu.Lock()
	r.onObserve = closeAndClaim
	r.mu.Unlock()
	second, problems := r.beginFrom(r.ends(), "impl", "cc_next", "")
	r.mu.Lock()
	missed := r.onObserve != nil
	r.onObserve = nil
	r.mu.Unlock()
	if missed {
		closeAndClaim()
	}
	r.e.Settle()
	if slices.ContainsFunc(claimed, func(c hub.Reply) bool { return c.ID == reply }) {
		t.Errorf("the first run's fix was handed to the session the second run (%q, refused for %v) was begun from", second, problems)
	}
}

// fixFor has the run begun from the Claude Code session mine queue its fix,
// with the session cc_next continuing mine open beside it, and returns the
// fix.
func (r *rig) fixFor(mine string) string {
	r.t.Helper()
	first, problems := r.beginFrom(r.loop(1, "cc"), "impl", mine, "")
	if len(problems) > 0 {
		r.t.Fatal(problems)
	}
	r.continued(mine)
	r.answer(first, "rev", "CHANGES REQUIRED")
	reply := r.node(first, "impl").Message.ID
	if got, _ := r.h.Reply(reply); got.State != hub.Queued || got.SessionID != mine {
		r.t.Fatalf("the fix is %+v, want it queued for the first run's session", got)
	}
	return reply
}

func TestASessionAnotherRunsReplyWasMovedToIsNotTaken(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	reply := r.fixFor(mine)
	r.cc.gone("cc-job-mine")
	r.e.Settle()
	if got, _ := r.h.Reply(reply); got.SessionID != "cc_next" {
		t.Fatalf("the fix is for %q, want it moved to the continuation", got.SessionID)
	}
	_, problems := r.beginFrom(r.ends(), "impl", "cc_next", "")
	equal(t, "problems", problems, []string{"A message a run sent the session is not yet known to have reached it or been taken back."})
}

func TestASessionTakenForARunIsHandedNoOtherRunsReplyBeforeTheRunIsKept(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	reply := r.fixFor(mine)
	var claimed []hub.Reply
	var once sync.Once
	r.led.failing(func(run workflow.Run) bool {
		if n := run.Nodes["impl"]; n != nil && n.Session == "cc_next" {
			once.Do(func() {
				r.cc.gone("cc-job-mine")
				claimed, _ = r.h.Claim("cc_next")
			})
		}
		return false
	})
	if _, problems := r.beginFrom(r.ends(), "impl", "cc_next", ""); len(problems) > 0 {
		t.Fatal(problems)
	}
	r.led.failing(nil)
	if slices.ContainsFunc(claimed, func(c hub.Reply) bool { return c.ID == reply }) {
		t.Error("the session was handed the first run's fix while the second run that took it was being kept")
	}
	if got, _ := r.h.Reply(reply); got.SessionID == "cc_next" {
		t.Error("the first run's fix was moved to the session the second run had taken")
	}
}

func TestASessionTakenForARunThatCannotBeSavedIsLetGo(t *testing.T) {
	r := newRig(t)
	mine := r.claudeMine(time.Now().Add(-time.Minute), time.Now())
	reply := r.fixFor(mine)
	r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.Session == "cc_next" })
	if id, _, err := r.e.Begin(r.ends(), r.dir, "", "", r.from(r.ends(), "impl", "cc_next"), false); err == nil || id != "" {
		t.Fatalf("Begin = %q, %v; want it to fail", id, err)
	}
	r.led.failing(nil)
	r.cc.gone("cc-job-mine")
	r.e.Settle()
	if got, _ := r.h.Reply(reply); got.SessionID != "cc_next" {
		t.Errorf("the first run's fix is for %q, want it moved to the continuation no run holds, which the run that could not be saved let go", got.SessionID)
	}
}

func TestARunsReplyKeptBeforeItsSenderWasKeptIsItsOnceSlorpOpens(t *testing.T) {
	r := newRig(t)
	id, reply := r.fixQueued()
	got, _ := r.h.Reply(reply)
	if got.FromRun != id {
		t.Fatalf("the fix is from %q, want the run", got.FromRun)
	}
	got.FromRun = ""
	if err := r.st.Put("reply", reply, got); err != nil {
		t.Fatal(err)
	}
	r.restart()
	if got, _ := r.h.Reply(reply); got.FromRun != id {
		t.Errorf("after opening, the fix kept without its sender is from %q, want the run whose node names it", got.FromRun)
	}
}

func TestASessionStartedWhoseRunCannotBeSavedAcceptingItIsKeptAndNotStartedAgain(t *testing.T) {
	r := newRig(t)
	r.led.failing(func(run workflow.Run) bool { n := run.Nodes["impl"]; return n != nil && n.Session == "cc_1" })
	id := r.begin(r.loop(1, "cc"), "the task")
	if held := r.run(id).Held; len(held) > 0 {
		t.Errorf("while its run could not be saved accepting the session, the run holds %+v, offering to start another", held)
	}
	r.led.failing(nil)
	r.e.Settle()
	if n := r.node(id, "impl"); n.Session != "cc_1" || n.State != workflow.Working || len(r.run(id).Held) > 0 {
		t.Errorf("once its run could be saved, the implementer is %s on %q, the run holding %+v; want it working on the session started", n.State, n.Session, r.run(id).Held)
	}
	r.cc.mu.Lock()
	started := r.cc.n
	r.cc.mu.Unlock()
	if started != 1 {
		t.Errorf("%d Claude Code sessions were started, want one", started)
	}
}
