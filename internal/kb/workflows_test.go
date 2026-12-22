package kb_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
)

func node(id string) kb.Node { return kb.Node{ID: id, Label: id, Profile: "p1"} }

func gather(id string) kb.Node {
	n := node(id)
	n.Gather = true
	return n
}

func end(id, kind string) kb.Node { return kb.Node{ID: id, Label: id, End: kind} }

func edge(id, from, to, handoff, when string) kb.Edge {
	return kb.Edge{ID: id, From: from, To: to, Handoff: handoff, When: when, Limit: 1, Then: kb.ThenAsk}
}

func TestWorkflowsAreAddedReplacedAndRemoved(t *testing.T) {
	k := open(t)
	if got := k.Knowledge().Workflows; got == nil || len(got) != 0 {
		t.Errorf("Workflows = %v before any is added, want an empty list", got)
	}
	first, err := k.AddWorkflow(kb.Workflow{ID: "mine", Name: "  Loop ", About: " a "})
	must(t, err)
	second, err := k.AddWorkflow(kb.Workflow{Name: "Fan"})
	must(t, err)
	if !strings.HasPrefix(first, "w") || first == second {
		t.Fatalf("ids = %q, %q", first, second)
	}
	got := k.Knowledge().Workflows
	want := []kb.Workflow{
		{ID: first, Name: "Loop", About: "a", Nodes: []kb.Node{}, Edges: []kb.Edge{}},
		{ID: second, Name: "Fan", Nodes: []kb.Node{}, Edges: []kb.Edge{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Workflows = %+v, want %+v", got, want)
	}
	if b, _ := json.Marshal(got[0]); !strings.Contains(string(b), `"nodes":[]`) || !strings.Contains(string(b), `"edges":[]`) {
		t.Errorf("a workflow marshals as %s, want empty lists", b)
	}

	whole := kb.Workflow{ID: "other", Name: "Loop", Nodes: []kb.Node{{ID: "a", Label: " A "}}, Edges: []kb.Edge{{ID: "e", From: "a", To: "a"}}, Entry: "a"}
	must(t, k.ReplaceWorkflow(first, whole))
	whole.Nodes[0].Label = "changed after"
	got = k.Knowledge().Workflows
	if got[0].ID != first || got[0].Nodes[0].Label != "A" || got[0].Edges[0].Then != kb.ThenAsk || got[0].Entry != "a" || got[1].Name != "Fan" {
		t.Errorf("after replacing: %+v", got)
	}
	got[0].Nodes[0].Label = "changed through the copy"
	if k.Knowledge().Workflows[0].Nodes[0].Label != "A" {
		t.Error("Knowledge shares a workflow's nodes with the store")
	}
	if err := k.ReplaceWorkflow("nope", kb.Workflow{Name: "x"}); err == nil || err.Error() != "no such workflow" {
		t.Errorf("replacing one that is not there = %v", err)
	}
	if err := k.ReplaceWorkflow(first, kb.Workflow{Name: "fan"}); err == nil || err.Error() != "a workflow already has that name" {
		t.Errorf("renaming onto another's name = %v", err)
	}
	must(t, k.ReplaceWorkflow(first, kb.Workflow{Name: "LOOP"}))

	must(t, k.RemoveWorkflow(first))
	if err := k.RemoveWorkflow(first); err == nil || err.Error() != "no such workflow" {
		t.Errorf("removing one that is gone = %v", err)
	}
	if got := k.Knowledge().Workflows; len(got) != 1 || got[0].ID != second {
		t.Errorf("after removing one: %+v", got)
	}
}

func TestAWorkflowIsRefusedByItsShapeAndOnlyThat(t *testing.T) {
	k := open(t)
	_, err := k.AddWorkflow(kb.Workflow{Name: "Taken"})
	must(t, err)
	two := []kb.Node{node("a"), node("b")}
	many := func(n int) []kb.Node {
		nodes := make([]kb.Node, n)
		for i := range nodes {
			nodes[i] = node(strings.Repeat("n", i+1))
		}
		return nodes
	}
	edges := make([]kb.Edge, 65)
	for i := range edges {
		edges[i] = kb.Edge{ID: strings.Repeat("e", i+1), From: "a", To: "b", Then: kb.ThenStop}
	}
	rows := []struct {
		name string
		w    kb.Workflow
		want string
	}{
		{"no name", kb.Workflow{}, "a workflow needs a name"},
		{"a blank name", kb.Workflow{Name: " "}, "a workflow needs a name"},
		{"a name another has", kb.Workflow{Name: "tAKEN"}, "a workflow already has that name"},
		{"25 nodes", kb.Workflow{Name: "x", Nodes: many(25)}, "a workflow has at most 24 nodes"},
		{"65 edges", kb.Workflow{Name: "x", Nodes: two, Edges: edges}, "a workflow has at most 64 edges"},
		{"a node with no id", kb.Workflow{Name: "x", Nodes: []kb.Node{{}}}, "a workflow's node needs an id"},
		{"two nodes with one id", kb.Workflow{Name: "x", Nodes: []kb.Node{node("a"), node("a")}}, "a workflow has two nodes with the same id"},
		{"an edge with no id", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{From: "a", To: "b"}}}, "a workflow's edge needs an id"},
		{"two edges with one id", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", From: "a", To: "b"}, {ID: "e", From: "b", To: "a"}}}, "a workflow has two edges with the same id"},
		{"an edge from nowhere", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", From: "z", To: "b"}}}, "a workflow's edge starts at a node the workflow does not have"},
		{"an edge from no node", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", To: "b"}}}, "a workflow's edge starts at a node the workflow does not have"},
		{"an edge to nowhere", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", From: "a", To: "z"}}}, "a workflow's edge ends at a node the workflow does not have"},
		{"a limit of 21", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", From: "a", To: "b", Limit: 21}}}, "a workflow's edge goes on its own from 0 to 20 times"},
		{"a negative limit", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", From: "a", To: "b", Limit: -1}}}, "a workflow's edge goes on its own from 0 to 20 times"},
		{"an unknown then", kb.Workflow{Name: "x", Nodes: two, Edges: []kb.Edge{{ID: "e", From: "a", To: "b", Then: "loop"}}}, "a workflow's edge asks or stops after its limit"},
		{"a ceiling of 501", kb.Workflow{Name: "x", Ceiling: 501}, "a workflow's ceiling is from 0 to 500"},
		{"a negative ceiling", kb.Workflow{Name: "x", Ceiling: -1}, "a workflow's ceiling is from 0 to 500"},
		{"an end of another kind", kb.Workflow{Name: "x", Nodes: []kb.Node{end("a", "maybe")}}, "a workflow's end is a success or a failure"},
		{"24 nodes and an end", kb.Workflow{Name: "x", Nodes: append(many(24), end("z", kb.EndSuccess))}, "a workflow has at most 24 nodes"},
		{"an edge from an end", kb.Workflow{Name: "x", Nodes: []kb.Node{node("a"), end("b", kb.EndFailure)}, Edges: []kb.Edge{{ID: "e", From: "b", To: "a"}}},
			"a workflow's edge starts at an end"},
	}
	for _, r := range rows {
		if _, err := k.AddWorkflow(r.w); err == nil || err.Error() != r.want {
			t.Errorf("adding a workflow with %s = %v, want %q", r.name, err, r.want)
		}
	}
	if got := k.Knowledge().Workflows; len(got) != 1 {
		t.Errorf("after the refused ones: %+v", got)
	}

	id, err := k.AddWorkflow(kb.Workflow{
		Name: "Incomplete", Entry: "gone", Opening: "gone", Ceiling: 500,
		Nodes: []kb.Node{{ID: "a", Profile: "gone"}},
		Edges: []kb.Edge{{ID: "e", From: "a", To: "a", Handoff: "gone", When: "gone", Limit: 20, Then: kb.ThenStop}, {ID: "f", From: "a", To: "a"}},
	})
	must(t, err)
	must(t, k.ReplaceWorkflow(id, kb.Workflow{Name: "Incomplete", Nodes: many(24)}))
	if _, err := k.AddWorkflow(kb.Workflow{Name: "Empty"}); err != nil {
		t.Errorf("a workflow with no nodes = %v", err)
	}
}

func TestAnEndIsKeptWithNoProfileAndNoGather(t *testing.T) {
	k := open(t)
	id, err := k.AddWorkflow(kb.Workflow{
		Name: "Ends", Entry: "a",
		Nodes: []kb.Node{node("a"), {ID: "ok", Profile: "p1", Gather: true, End: kb.EndSuccess}, {ID: "no", End: kb.EndFailure}},
		Edges: []kb.Edge{{ID: "e", From: "a", To: "ok", Limit: 7}, {ID: "f", From: "a", To: "no", Limit: 2, Then: kb.ThenStop}},
	})
	must(t, err)
	w := k.Knowledge().Workflows[0]
	want := []kb.Node{node("a"), {ID: "ok", End: kb.EndSuccess}, {ID: "no", End: kb.EndFailure}}
	if w.ID != id || !reflect.DeepEqual(w.Nodes, want) {
		t.Errorf("nodes kept %+v, want %+v", w.Nodes, want)
	}
	if e := w.Edges; e[0].Handoff != "" || e[0].Limit != 7 || e[0].Then != kb.ThenAsk || e[1].Limit != 2 || e[1].Then != kb.ThenStop {
		t.Errorf("edges into ends kept %+v, want them as given", e)
	}
	b, _ := json.Marshal(w.Nodes)
	if !strings.Contains(string(b), `"end":"success"`) || strings.Count(string(b), `"end"`) != 2 {
		t.Errorf("nodes marshal as %s, want an end only on an end", b)
	}
}

func TestWhatAWorkflowUsesCannotBeRemoved(t *testing.T) {
	k := open(t)
	prof, err := k.AddProfile(kb.Profile{Name: "Coder", Engine: kb.EngineClaude})
	must(t, err)
	byEdge, err := k.AddHandoff(kb.Handoff{Name: "Edge", Text: "x"})
	must(t, err)
	byOpening, err := k.AddHandoff(kb.Handoff{Name: "Opening", Text: "x"})
	must(t, err)
	phrase, err := k.AddPhrase(kb.Phrase{Name: "done", Text: "DONE"})
	must(t, err)
	_, err = k.AddWorkflow(kb.Workflow{Name: "Unrelated"})
	must(t, err)
	w := kb.Workflow{
		Name: "Loop", Entry: "a", Opening: byOpening,
		Nodes: []kb.Node{{ID: "a", Profile: prof}},
		Edges: []kb.Edge{{ID: "e", From: "a", To: "a", Handoff: byEdge, When: phrase, Limit: 1, Then: kb.ThenAsk}},
	}
	id, err := k.AddWorkflow(w)
	must(t, err)
	before := k.Knowledge()

	refused := func(what string, err error, noun string) {
		t.Helper()
		if want := `the workflow "Loop" uses that ` + noun; err == nil || err.Error() != want {
			t.Errorf("%s = %v, want %q", what, err, want)
		}
	}
	refused("removing a profile a node uses", k.RemoveProfile(prof), "profile")
	refused("removing a handoff an edge uses", k.RemoveHandoff(byEdge), "handoff")
	refused("removing the opening handoff", k.RemoveHandoff(byOpening), "handoff")
	refused("removing a phrase an edge waits on", k.RemovePhrase(phrase), "phrase")
	refused("renaming a phrase an edge waits on", k.EditPhrase(phrase, func(p *kb.Phrase) error { p.Name = "finished"; return nil }), "phrase")
	if after := k.Knowledge(); !reflect.DeepEqual(after, before) {
		t.Errorf("after the refused ones: %+v, want %+v", after, before)
	}

	must(t, k.EditPhrase(phrase, func(p *kb.Phrase) error { p.Text = "ALL DONE"; return nil }))
	must(t, k.EditProfile(prof, func(p *kb.Profile) error { p.Name = "Builder"; return nil }))
	must(t, k.EditHandoff(byEdge, func(h *kb.Handoff) error { h.Text = "y"; return nil }))

	w.Opening = ""
	must(t, k.ReplaceWorkflow(id, w))
	must(t, k.RemoveHandoff(byOpening))
	w.Edges = []kb.Edge{{ID: "e", From: "a", To: "a", Handoff: byEdge, Limit: 1, Then: kb.ThenAsk}}
	must(t, k.ReplaceWorkflow(id, w))
	must(t, k.EditPhrase(phrase, func(p *kb.Phrase) error { p.Name = "finished"; return nil }))
	must(t, k.RemovePhrase(phrase))
	w.Edges = nil
	must(t, k.ReplaceWorkflow(id, w))
	must(t, k.RemoveHandoff(byEdge))
	refused("removing a profile after the edges are gone", k.RemoveProfile(prof), "profile")
	must(t, k.RemoveWorkflow(id))
	must(t, k.RemoveProfile(prof))
}

func TestTheFirstWorkflowThatUsesSomethingIsNamed(t *testing.T) {
	k := open(t)
	prof, err := k.AddProfile(kb.Profile{Name: "Coder", Engine: kb.EngineClaude})
	must(t, err)
	for _, name := range []string{"First", "Second"} {
		_, err := k.AddWorkflow(kb.Workflow{Name: name, Nodes: []kb.Node{{ID: "a", Profile: prof}}})
		must(t, err)
	}
	if err := k.RemoveProfile(prof); err == nil || err.Error() != `the workflow "First" uses that profile` {
		t.Errorf("RemoveProfile = %v", err)
	}
}

// noEnd is the warning given of a workflow whose entry leads to no end.
const noEnd = "warning|||No end can be reached from the entry, so a run cannot say how it ended."

// problems is what Check says, as level, node, edge and text.
func problems(ps []kb.Problem) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.Level+"|"+p.Node+"|"+p.Edge+"|"+p.Text)
	}
	return out
}

func TestCheck(t *testing.T) {
	know := kb.Knowledge{
		Profiles: []kb.Profile{{ID: "p1"}},
		Handoffs: []kb.Handoff{
			{ID: "plain", Name: "Plain", Text: "{{response}}"},
			{ID: "asks", Name: "Asks", Text: "{{response}} End with {{phrases.yes}} or {{phrases.no}}."},
			{ID: "asksgone", Name: "Asks gone", Text: "{{phrases.missing}}"},
			{ID: "review", Name: "Request review", Text: "{{response}}\n{{phrases.changes_required}}\n{{phrases.work_approved}}"},
			{ID: "findings", Name: "Return findings", Text: "{{response}}"},
			{ID: "skilled", Name: "Skilled", Text: "{{response}} Use {{skills.test-evidence}}."},
			{ID: "unskilled", Name: "Unskilled", Text: "{{skills.missing}} {{skills.test-evidence}} {{ skills.missing }} {{skills.Test-Evidence}}"},
		},
		Phrases: []kb.Phrase{
			{ID: "yes", Name: "yes", Text: "YES"}, {ID: "no", Name: "no", Text: "NO"},
			{ID: "changes", Name: "changes_required", Text: "CHANGES"}, {ID: "approved", Name: "work_approved", Text: "OK"},
		},
		Skills: []kb.Skill{{Name: "test-evidence", Description: "Gather test evidence.", Body: "Run the tests."}},
	}
	instructed := func(id, instructions string) kb.Node {
		n := node(id)
		n.Instructions = instructions
		return n
	}
	fan := func(from string, to ...string) []kb.Edge {
		var es []kb.Edge
		for _, t := range to {
			es = append(es, edge(from+"-"+t, from, t, "plain", ""))
		}
		return es
	}
	join := func(parts ...[]kb.Edge) []kb.Edge {
		var es []kb.Edge
		for _, p := range parts {
			es = append(es, p...)
		}
		return es
	}
	stopping := func(es []kb.Edge) []kb.Edge {
		for i := range es {
			es[i].Then = kb.ThenStop
		}
		return es
	}
	loop := kb.Workflow{
		Entry: "implementer", Nodes: []kb.Node{node("implementer"), node("reviewer")},
		Edges: []kb.Edge{
			{ID: "go", From: "implementer", To: "reviewer", Handoff: "review", Limit: 3, Then: kb.ThenAsk},
			{ID: "back", From: "reviewer", To: "implementer", Handoff: "findings", When: "changes", Limit: 2, Then: kb.ThenAsk},
		},
	}
	separate := kb.Workflow{
		Entry: "splitter",
		Nodes: []kb.Node{node("splitter"), node("r1"), node("r2"), node("r3"), gather("aggregator")},
		Edges: join(fan("splitter", "r1", "r2", "r3"), fan("r1", "aggregator"), fan("r2", "aggregator"), fan("r3", "aggregator")),
	}
	reentrant := kb.Workflow{
		Entry: "coordinator",
		Nodes: []kb.Node{gather("coordinator"), node("r1"), node("r2"), node("r3")},
		Edges: join(stopping(fan("coordinator", "r1", "r2", "r3")), fan("r1", "coordinator"), fan("r2", "coordinator"), fan("r3", "coordinator")),
	}

	rows := []struct {
		name string
		w    kb.Workflow
		want []string
	}{
		{"the loop", loop, []string{noEnd}},
		{"the deep review with a separate aggregator", separate, []string{noEnd}},
		{"the deep review with a re-entrant coordinator", reentrant, []string{noEnd}},
		{"an empty workflow", kb.Workflow{}, []string{"error|||The workflow has no entry node."}},
		{"an entry the workflow lacks", kb.Workflow{Entry: "z", Nodes: []kb.Node{node("a")}}, []string{"error|||The entry is not a node of the workflow."}},
		{"a missing entry hides unreachable nodes", kb.Workflow{Nodes: []kb.Node{node("a"), node("b")}}, []string{"error|||The workflow has no entry node."}},
		{"a node nothing leads to", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), node("b"), {ID: "c", Profile: "p1"}}, Edges: fan("b", "c")},
			[]string{`error|b||The node "b" cannot be reached from the entry.`, `error|c||The node "c" cannot be reached from the entry.`, noEnd}},
		{"a node with no profile", kb.Workflow{Entry: "a", Nodes: []kb.Node{{ID: "a", Label: "Alpha"}}},
			[]string{`error|a||The node "Alpha" has no profile.`, noEnd}},
		{"a node whose profile is gone", kb.Workflow{Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: "gone"}}},
			[]string{`error|a||The profile of the node "a" is gone.`, noEnd}},
		{"an edge with no handoff", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a")}, Edges: []kb.Edge{edge("e", "a", "a", "", "")}},
			[]string{`error||e|The edge from "a" to "a" has no handoff.`, noEnd}},
		{"an edge whose handoff is gone", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a")}, Edges: []kb.Edge{edge("e", "a", "a", "gone", "")}},
			[]string{`error||e|The handoff of the edge from "a" to "a" is gone.`, noEnd}},
		{"an edge whose phrase is gone", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a")}, Edges: []kb.Edge{edge("e", "a", "a", "plain", "gone")}},
			[]string{`error||e|The phrase the edge from "a" to "a" waits on is gone.`, noEnd}},
		{"an opening that is gone", kb.Workflow{Entry: "a", Opening: "gone", Nodes: []kb.Node{node("a")}},
			[]string{`error|||The opening handoff is gone.`, noEnd}},
		{"skills that exist", kb.Workflow{Entry: "a", Opening: "skilled", Nodes: []kb.Node{instructed("a", "Use {{skills.test-evidence}}.")},
			Edges: []kb.Edge{edge("e", "a", "a", "skilled", "")}}, []string{noEnd}},
		{"skills that do not exist", kb.Workflow{Entry: "a", Opening: "unskilled",
			Nodes: []kb.Node{instructed("a", "Use {{skills.gone}} and {{skills.test-evidence}}."), instructed("b", "{{skills.test-evidence}}")},
			Edges: []kb.Edge{edge("e1", "a", "b", "skilled", ""), edge("e2", "b", "a", "unskilled", "")}},
			[]string{
				`error|a||The instructions of the node "a" name the skill "gone", which does not exist.`,
				`error||e2|The handoff of the edge from "b" to "a" names the skill "missing", which does not exist.`,
				`error||e2|The handoff of the edge from "b" to "a" names the skill "Test-Evidence", which does not exist.`,
				`error|||The opening handoff names the skill "missing", which does not exist.`,
				`error|||The opening handoff names the skill "Test-Evidence", which does not exist.`,
				noEnd,
			}},
		{"two gathering nodes on a cycle", kb.Workflow{Entry: "s", Nodes: []kb.Node{node("s"), gather("b"), gather("a")},
			Edges: join(fan("s", "a", "b"), fan("a", "b"), fan("b", "a"))},
			[]string{`error|b||The gathering nodes "b" and "a" would each wait on the other for ever.`, noEnd}},
		{"two gathering nodes in a line", kb.Workflow{Entry: "s", Nodes: []kb.Node{node("s"), gather("a"), gather("b")},
			Edges: join(fan("s", "a", "b"), fan("a", "b"))},
			[]string{`warning|a||The gathering node "a" has fewer than two edges into it.`, noEnd}},
		{"two gathering nodes that each lead to the other by way of a third", kb.Workflow{Entry: "s", Nodes: []kb.Node{node("s"), gather("a"), node("m"), gather("b")},
			Edges: join(fan("s", "a", "b"), fan("a", "m"), fan("m", "b"), fan("b", "a"))},
			[]string{`error|a||The gathering nodes "a" and "b" would each wait on the other for ever.`, noEnd}},
		{"a phrase nothing into the source asks for", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), node("b")},
			Edges: []kb.Edge{edge("go", "a", "b", "plain", ""), edge("back", "b", "a", "plain", "yes")}},
			[]string{`warning||back|The edge from "b" to "a" waits on the phrase "yes", which no handoff into "b" asks for, so it can never go.`, noEnd}},
		{"a phrase the opening asks for", kb.Workflow{Entry: "a", Opening: "asks", Nodes: []kb.Node{node("a")},
			Edges: []kb.Edge{edge("e", "a", "a", "plain", "yes")}}, []string{noEnd}},
		{"a phrase asked for by another handoff into the source", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), node("b")},
			Edges: []kb.Edge{edge("go", "a", "b", "asks", ""), edge("back", "b", "a", "plain", "no")}}, []string{noEnd}},
		{"a phrase asked for only by a handoff out of the source", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), node("b")},
			Edges: []kb.Edge{edge("e", "a", "b", "asks", "yes")}},
			[]string{`warning||e|The edge from "a" to "b" waits on the phrase "yes", which no handoff into "a" asks for, so it can never go.`, noEnd}},
		{"a gathering node with one edge into it", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), gather("b")}, Edges: fan("a", "b")},
			[]string{`warning|b||The gathering node "b" has fewer than two edges into it.`, noEnd}},
		{"an always edge out of a node that was asked for a phrase", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), node("b")},
			Edges: []kb.Edge{edge("go", "a", "b", "asks", ""), edge("on", "b", "a", "plain", "")}},
			[]string{`warning||on|The edge from "b" to "a" goes whatever the answer, though a handoff into "b" asks for a phrase.`, noEnd}},
		{"an always edge out of the entry whose opening asks for a phrase", kb.Workflow{Entry: "a", Opening: "asks", Nodes: []kb.Node{node("a")},
			Edges: []kb.Edge{edge("e", "a", "a", "plain", "")}},
			[]string{`warning||e|The edge from "a" to "a" goes whatever the answer, though a handoff into "a" asks for a phrase.`, noEnd}},
		{"an always edge when the phrase asked for is gone", kb.Workflow{Entry: "a", Opening: "asksgone", Nodes: []kb.Node{node("a")},
			Edges: []kb.Edge{edge("e", "a", "a", "plain", "")}}, []string{noEnd}},
		{"an empty label falls back to the id", kb.Workflow{Entry: "a", Nodes: []kb.Node{{ID: "a", Profile: "p1"}, {ID: "b", Profile: "p1", Gather: true}}, Edges: fan("a", "b")},
			[]string{`warning|b||The gathering node "b" has fewer than two edges into it.`, noEnd}},
		{"errors come before warnings, each in its own order", kb.Workflow{Entry: "a", Opening: "gone",
			Nodes: []kb.Node{node("a"), {ID: "b", Label: "B", Gather: true}, {ID: "c", Label: "C", Profile: "p1"}},
			Edges: []kb.Edge{edge("e1", "a", "b", "plain", "yes"), edge("e2", "a", "a", "gone", ""), edge("e3", "a", "a", "plain", "gone")}},
			[]string{
				`error|c||The node "C" cannot be reached from the entry.`,
				`error|b||The node "B" has no profile.`,
				`error||e2|The handoff of the edge from "a" to "a" is gone.`,
				`error||e3|The phrase the edge from "a" to "a" waits on is gone.`,
				`error|||The opening handoff is gone.`,
				`warning||e1|The edge from "a" to "B" waits on the phrase "yes", which no handoff into "a" asks for, so it can never go.`,
				`warning|b||The gathering node "B" has fewer than two edges into it.`,
				noEnd,
			}},
		{"the loop with ends", kb.Workflow{Entry: "implementer",
			Nodes: []kb.Node{node("implementer"), node("reviewer"), end("approved", kb.EndSuccess), end("abandoned", kb.EndFailure)},
			Edges: append(slices.Clone(loop.Edges), edge("done", "reviewer", "approved", "", "approved"), edge("off", "implementer", "abandoned", "gone", ""))},
			[]string{`error||off|The handoff of the edge from "implementer" to "abandoned" is gone.`}},
		{"an end is the entry", kb.Workflow{Entry: "z", Nodes: []kb.Node{end("z", kb.EndSuccess), node("a")}},
			[]string{`error|||The entry is an end.`, `warning|a||The node "a" has no edge out of it, so its response will be held.`}},
		{"an end nothing leads to", kb.Workflow{Entry: "a", Nodes: []kb.Node{node("a"), end("ok", kb.EndSuccess), end("lost", kb.EndFailure)}, Edges: []kb.Edge{edge("e", "a", "ok", "", "")}},
			[]string{`error|lost||The node "lost" cannot be reached from the entry.`}},
		{"phrases a node is asked for and no edge out of it waits on", kb.Workflow{Entry: "a",
			Nodes: []kb.Node{node("a"), node("r"), node("s"), end("ok", kb.EndSuccess)},
			Edges: []kb.Edge{edge("e1", "a", "r", "review", ""), edge("e2", "a", "r", "review", ""), edge("e3", "a", "s", "asks", ""), edge("e4", "r", "ok", "", "approved"), edge("e5", "s", "s", "plain", "no")}},
			[]string{
				`warning|r||The node "r" is asked for the phrase "changes_required", which no edge out of it waits on, so a response that ends with it will be held.`,
				`warning|s||The node "s" is asked for the phrase "yes", which no edge out of it waits on, so a response that ends with it will be held.`,
			}},
		{"a phrase a node is asked for, out of which an edge goes always", kb.Workflow{Entry: "a",
			Nodes: []kb.Node{node("a"), node("r"), end("ok", kb.EndSuccess)},
			Edges: []kb.Edge{edge("e1", "a", "r", "review", ""), edge("e2", "r", "ok", "", ""), edge("e3", "r", "r", "plain", "changes")}},
			[]string{`warning||e2|The edge from "r" to "ok" goes whatever the answer, though a handoff into "r" asks for a phrase.`}},
		{"a phrase that is gone is not asked for", kb.Workflow{Entry: "a", Opening: "asksgone",
			Nodes: []kb.Node{node("a"), end("ok", kb.EndSuccess)}, Edges: []kb.Edge{edge("e", "a", "ok", "", "yes")}},
			[]string{`warning||e|The edge from "a" to "ok" waits on the phrase "yes", which no handoff into "a" asks for, so it can never go.`}},
		{"the warnings of ends come after the others, each in its own order", kb.Workflow{Entry: "a",
			Nodes: []kb.Node{node("a"), gather("s"), node("t"), end("z", kb.EndFailure)},
			Edges: []kb.Edge{edge("e1", "a", "s", "asks", ""), edge("e2", "a", "t", "plain", "")}},
			[]string{
				`error|z||The node "z" cannot be reached from the entry.`,
				`warning|s||The gathering node "s" has fewer than two edges into it.`,
				noEnd,
				`warning|s||The node "s" is asked for the phrase "yes", which no edge out of it waits on, so a response that ends with it will be held.`,
				`warning|s||The node "s" is asked for the phrase "no", which no edge out of it waits on, so a response that ends with it will be held.`,
				`warning|s||The node "s" has no edge out of it, so its response will be held.`,
				`warning|t||The node "t" has no edge out of it, so its response will be held.`,
			}},
	}
	for _, r := range rows {
		got := kb.Check(r.w, know)
		if got == nil {
			t.Errorf("%s: Check returned nil", r.name)
		}
		want := r.want
		if want == nil {
			want = []string{}
		}
		if g := problems(got); !reflect.DeepEqual(g, want) {
			t.Errorf("%s:\n got %q\nwant %q", r.name, g, want)
		}
	}
}

func TestWorkflowLanesOwnTheirProfiles(t *testing.T) {
	k := open(t)
	p, err := k.AddProfile(kb.Profile{Name: "Builder", Engine: kb.EngineClaude})
	must(t, err)
	w := kb.Workflow{Name: "Build", Entry: "a", Lanes: []kb.Lane{{ID: "builder", Name: " Builder ", Profile: p}},
		Nodes: []kb.Node{{ID: "a", Lane: "builder", Profile: "old", Instructions: "  Implement.  "}}}
	id, err := k.AddWorkflow(w)
	must(t, err)
	kept := k.Knowledge().Workflows[0]
	if kept.Lanes[0].Name != "Builder" || kept.Nodes[0].Profile != "" || kept.Nodes[0].Instructions != "Implement." || kept.ProfileFor(kept.Nodes[0]) != p {
		t.Fatalf("saved workflow %+v", kept)
	}
	if err := k.RemoveProfile(p); err == nil {
		t.Fatal("removed an in-use lane profile")
	}
	for _, change := range []func(*kb.Workflow){
		func(x *kb.Workflow) { x.Lanes = append(x.Lanes, x.Lanes[0]) },
		func(x *kb.Workflow) { x.Lanes[0].Name = " " },
		func(x *kb.Workflow) { x.Nodes = nil },
		func(x *kb.Workflow) { x.Nodes = append(x.Nodes, kb.Node{ID: "b", Lane: "missing"}) },
		func(x *kb.Workflow) {
			x.Nodes = append(x.Nodes, kb.Node{ID: "end", Lane: "builder", End: kb.EndSuccess})
		},
	} {
		x := k.Knowledge().Workflows[0]
		change(&x)
		if err := k.ReplaceWorkflow(id, x); err == nil {
			t.Errorf("accepted invalid lanes %+v with nodes %+v", x.Lanes, x.Nodes)
		}
	}
	if got := k.Knowledge().Workflows[0].Lanes[0].Name; got != "Builder" {
		t.Errorf("stored lane name %q", got)
	}
}
