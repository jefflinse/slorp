package workflow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

// skilled is what the sim knows, with the skills test-evidence and lint and
// handoffs that name them.
func skilled() kb.Knowledge {
	k := know
	k.Profiles = append(slices.Clone(know.Profiles), kb.Profile{ID: "lm", Name: "Local", Engine: kb.EngineLocal})
	k.Skills = []kb.Skill{
		{Name: "test-evidence", Description: "Show the tests that prove a change.", Body: "Run the tests and quote what they say."},
		{Name: "lint", Description: "Lint a change.", Body: "Run the linter."},
		{Name: "unused", Description: "Named by nothing.", Body: "Nothing."},
	}
	k.Handoffs = append(slices.Clone(know.Handoffs),
		kb.Handoff{ID: "evidence", Name: "Evidence", Text: "Review {{response}} with {{skills.test-evidence}}."},
		kb.Handoff{ID: "lead", Name: "Lead", Text: "{{skills.test-evidence}} on {{response}}"},
		kb.Handoff{ID: "linted", Name: "Linted", Text: "Lint {{response}} with {{skills.lint}} and {{skills.test-evidence}}."},
		kb.Handoff{ID: "opening", Name: "Opening", Text: "Do {{input}}, then {{skills.test-evidence}} and {{skills.missing}}."},
	)
	return k
}

// beginWith begins a run of w as begin does, knowing k.
func (s *sim) beginWith(w kb.Workflow, k kb.Knowledge, input string) {
	s.t.Helper()
	s.r = workflow.Begin("run1", w, k, "/work", "e1", input, s.now)
	s.settle()
}

// beginFromWith begins a run of w as beginFrom does, knowing k.
func (s *sim) beginFromWith(w kb.Workflow, k kb.Knowledge, b workflow.Binding) {
	s.t.Helper()
	s.seen[b.Node] = workflow.Seen{Listed: true, Session: b.Session, Name: b.Name, Dir: b.Dir, Branch: b.Branch, Heard: heard}
	s.call("BeginFrom", func(workflow.Run) (workflow.Run, []workflow.Act) {
		return workflow.BeginFrom("run1", w, k, "/work", "e1", "", b, s.now)
	})
	s.settle()
}

func (s *sim) skills(node string, want ...string) {
	s.t.Helper()
	if got := s.node(node).Message.Skills; !slices.Equal(got, want) {
		s.t.Errorf("%s's message names the skills %q, want %q", node, got, want)
	}
}

func TestMentionNamesASkillAsEachAgentDoes(t *testing.T) {
	for _, c := range []struct{ agent, want string }{
		{kb.EngineClaude, "/slorp:test-evidence"},
		{kb.EngineCodex, "$slorp-test-evidence"},
		{kb.EngineOpenCode, "@slorp-test-evidence"},
		{kb.AgentOf(kb.EngineLocal), "/slorp:test-evidence"},
	} {
		if got := workflow.Mention(c.agent, "test-evidence"); got != c.want {
			t.Errorf("Mention(%q) = %q, want %q", c.agent, got, c.want)
		}
	}
}

func TestTheSameStepNamesASkillInTheFormOfEachHarnessItRunsOn(t *testing.T) {
	for _, c := range []struct{ engine, want string }{
		{kb.EngineClaude, "/slorp:test-evidence"},
		{kb.EngineCodex, "$slorp-test-evidence"},
		{kb.EngineOpenCode, "@slorp-test-evidence"},
	} {
		t.Run(c.engine, func(t *testing.T) {
			k := skilled()
			k.Profiles = append(k.Profiles, kb.Profile{ID: "rv", Name: "Reviewer", Engine: c.engine})
			w := loop(2, kb.ThenAsk)
			w.Nodes[1].Profile, w.Nodes[1].Instructions = "rv", "You review {{response}} and end with {{phrases.work_approved}}."
			w.Edges[0].Handoff = "evidence"
			s := newSim(t)
			s.trip = true
			s.beginWith(w, k, task)
			s.answer("impl", "Built it.")
			s.took("start impl: Do the task in /work.", "start rev: You review {{response}} and end with {{phrases.work_approved}}.\n\nReview Built it. with "+c.want+".")
			s.skills("rev", "test-evidence")
			if !slices.Equal(s.r.Skills, []string{"test-evidence"}) {
				t.Errorf("the run keeps the skills %q", s.r.Skills)
			}
		})
	}
}

func TestASkillTheOpeningHandoffNamesIsFilledInForTheEntry(t *testing.T) {
	for _, c := range []struct{ profile, want string }{
		{"cc", "Do the task, then /slorp:test-evidence and {{skills.missing}}."},
		{"spare", "Do the task, then $slorp-test-evidence and {{skills.missing}}."},
		{"oc", "Do the task, then @slorp-test-evidence and {{skills.missing}}."},
	} {
		t.Run(c.profile, func(t *testing.T) {
			w := graph("Open", []string{"a"})
			w.Opening, w.Nodes[0].Profile = "opening", c.profile
			s := newSim(t)
			s.beginWith(w, skilled(), task)
			s.took("start a: " + c.want)
			s.skills("a", "test-evidence")
		})
	}

	s := newSim(t)
	s.beginWith(graph("Plain", []string{"a", "b"}, "a>b"), skilled(), task)
	if s.r.Skills != nil {
		t.Errorf("a run whose graph names no skill keeps %q", s.r.Skills)
	}
}

func TestAReviewStepsInstructionsNameASkillOnTheFirstPassAlone(t *testing.T) {
	w := ending(3, kb.ThenAsk, "")
	w.Nodes[1].Profile = "spare"
	w.Nodes[1].Instructions = "Check {{response}} with {{skills.test-evidence}}, then {{phrases.work_approved}}."
	w.Nodes[1].ReviewPasses, w.Nodes[1].ReviewEscalation = 2, "escalate"
	w.Edges = append(w.Edges, kb.Edge{ID: "escalate", From: "rev", To: "no", When: changes.ID})
	s := newSim(t)
	s.trip = true
	s.beginWith(w, skilled(), task)
	s.answer("impl", "revision A")
	text := s.node("rev").Message.Text
	if !strings.Contains(text, "\nCheck {{response}} with $slorp-test-evidence, then {{phrases.work_approved}}.\n") || !strings.Contains(text, "revision A") {
		t.Errorf("the first pass is %q", text)
	}
	s.skills("rev", "test-evidence")
	s.answer("rev", "F1: no tests\nCHANGES REQUIRED")
	s.answer("impl", "revision B")
	if text := s.node("rev").Message.Text; strings.Contains(text, "test-evidence") || !strings.Contains(text, "Verification") {
		t.Errorf("the second pass is %q", text)
	}
	s.skills("rev")
}

func TestAStepInAFreshLaneInstructionsNameASkillAsItsProfileDoes(t *testing.T) {
	w := graph("Plain", []string{"a", "b"}, "a>b")
	w.Lanes = []kb.Lane{{ID: "l", Name: "Lane", Profile: "spare"}}
	w.Nodes[1].Lane, w.Nodes[1].Profile, w.Nodes[1].Instructions = "l", "", "Use {{skills.lint}} on {{response}}."
	s := newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "Built it.")
	s.took("start a: the task", "start b: Use $slorp-lint on {{response}}.\n\nBuilt it.")
	s.skills("b", "lint")
}

func TestAStepThatInheritsABoundSessionNamesASkillAsThatSessionsHarnessDoes(t *testing.T) {
	lane := func(profile string) kb.Workflow {
		return kb.Workflow{
			ID: "w3", Name: "Lane", Entry: "a",
			Lanes: []kb.Lane{{ID: "l", Name: "Lane", Profile: profile}},
			Nodes: []kb.Node{{ID: "a", Lane: "l"}, {ID: "b", Profile: "oc"}, {ID: "c", Lane: "l", Instructions: "{{skills.lint}} first."}},
			Edges: []kb.Edge{
				{ID: "a>b", From: "a", To: "b", Handoff: "plain", Limit: 1, Then: kb.ThenAsk},
				{ID: "b>c", From: "b", To: "c", Handoff: "lead", Limit: 1, Then: kb.ThenAsk},
			},
		}
	}
	for _, c := range []struct{ name, profile, agent, want string }{
		{"a session of Claude Code's in a lane on OpenCode", "oc", kb.EngineClaude, "Use /slorp:lint first.\n\n/slorp:test-evidence on Fixed."},
		{"a session of Claude Code's in a lane on Codex", "spare", kb.EngineClaude, "Use /slorp:lint first.\n\n/slorp:test-evidence on Fixed."},
		{"a session of Codex's in a lane on Claude Code", "cc", kb.EngineCodex, "$slorp-lint first.\n\n$slorp-test-evidence on Fixed."},
		{"a session of OpenCode's in a lane on the local model", "lm", kb.EngineOpenCode, "@slorp-lint first.\n\n@slorp-test-evidence on Fixed."},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim(t)
			s.trip = true
			s.beginFromWith(lane(c.profile), skilled(), mine("a", c.agent, "go"))
			s.took("start b: go")
			// c takes the lane's session from a, as the sim sees it.
			s.seen["c"] = s.seen["a"]
			delete(s.seen, "a")
			s.answer("b", "Fixed.")
			s.took("queue c to mine: " + c.want)
			s.skills("c", "test-evidence", "lint")
			if len(s.r.Held) != 0 {
				t.Errorf("held %+v", s.r.Held)
			}
		})
	}
}

func TestAMessageToClaudeCodeThatBeginsWithASkillItNamesIsBegunWithUse(t *testing.T) {
	w := graph("Lead", []string{"a", "b"}, "a>b")
	w.Edges[0].Handoff = "lead"
	w.Nodes[1].Profile = "cc"
	s := newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "Built it.")
	s.took("start a: the task", "start b: Use /slorp:test-evidence on Built it.")
	s.skills("b", "test-evidence")

	w.Nodes[1].Profile = "lm"
	s = newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "Built it.")
	s.took("start a: the task", "start b: Use /slorp:test-evidence on Built it.")

	w.Nodes[1].Profile = "spare"
	s = newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "Built it.")
	s.took("start a: the task", "start b: $slorp-test-evidence on Built it.")

	w.Edges = append(w.Edges, kb.Edge{ID: "b>a", From: "b", To: "a", Handoff: "evidence", Limit: 1, Then: kb.ThenAsk})
	w.Edges[0].Handoff, w.Nodes[1].Profile = "plain", "cc"
	s = newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "/slorp:test-evidence now")
	s.took("start a: the task")
	h := s.only(workflow.HeldFailed)
	if h.Node != "b" || h.Text != "/slorp:test-evidence now" || !strings.Contains(h.Why, `"/"`) || h.Skills != nil {
		t.Errorf("held %+v, want a response that names no skill refused", h)
	}
}

func TestAResponseThatQuotesASkillArrivesAsWrittenAndNamesNone(t *testing.T) {
	w := graph("Quote", []string{"a", "b"}, "a>b")
	w.Edges = append(w.Edges, kb.Edge{ID: "b>a", From: "b", To: "a", Handoff: "evidence", Limit: 1, Then: kb.ThenAsk})
	w.Nodes[1].Profile = "cc"
	s := newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "I was told to use {{skills.test-evidence}}.")
	s.took("start a: the task", "start b: I was told to use {{skills.test-evidence}}.")
	s.skills("b")
	if !slices.Equal(s.r.Skills, []string{"test-evidence"}) {
		t.Errorf("the run keeps the skills %q", s.r.Skills)
	}
}

func TestAHeldMessageSentAgainNamesTheSkillsItsTemplateNamed(t *testing.T) {
	w := graph("Held", []string{"a", "b"}, "a>b")
	w.Edges[0].Handoff = "evidence"
	w.Nodes[1].Profile = "cc"
	s := newSim(t)
	s.trip = true
	s.beginWith(w, skilled(), task)
	s.fail["b"] = "The session could not start."
	s.answer("a", "Built it.")
	h := s.only(workflow.HeldFailed)
	if !slices.Equal(h.Skills, []string{"test-evidence"}) {
		t.Errorf("held %+v", h)
	}
	s.send(h.ID, "/slorp:test-evidence, please, on what was built")
	s.took("start a: the task", "start b: Review Built it. with /slorp:test-evidence.", "start b: Use /slorp:test-evidence, please, on what was built")
	s.skills("b", "test-evidence")

	w.Edges[0].Limit = 0
	s = newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "Built it.")
	h = s.only(workflow.HeldLimit)
	if !slices.Equal(h.Skills, []string{"test-evidence"}) || h.Text != "Review Built it. with /slorp:test-evidence." {
		t.Errorf("held %+v", h)
	}
	s.send(h.ID, "Look again.")
	s.took("start a: the task", "start b: Look again.")
	s.skills("b", "test-evidence")
}

func TestAGatheredMessageNamesTheSkillsOfEachMessageGathered(t *testing.T) {
	w := graph("Gather", []string{"s", "a", "b", "+g"}, "s>a", "s>b", "a>g", "b>g")
	w.Edges[2].Handoff, w.Edges[3].Handoff = "linted", "evidence"
	s := newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("s", "Split.")
	s.answer("a", "A")
	s.answer("b", "B")
	s.skills("g", "lint", "test-evidence")
	if text := s.node("g").Message.Text; text != "Lint A with @slorp-lint and @slorp-test-evidence.\n\nReview B with @slorp-test-evidence." {
		t.Errorf("g was sent %q", text)
	}
}

func TestASkillAHandoffIntoAnEndNamesIsLeftAsWritten(t *testing.T) {
	w := graph("End", []string{"a"})
	w.Nodes = append(w.Nodes, kb.Node{ID: "z", Label: "Z", End: kb.EndSuccess})
	w.Edges = []kb.Edge{{ID: "a>z", From: "a", To: "z", Handoff: "evidence"}}
	s := newSim(t)
	s.beginWith(w, skilled(), task)
	s.answer("a", "Done.")
	if len(s.r.Reached) != 1 || s.r.Reached[0].Text != "Review Done. with {{skills.test-evidence}}." {
		t.Errorf("reached %+v", s.r.Reached)
	}
}
