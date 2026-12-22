package kb_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
)

func TestBundleRoundTripBetweenLibraries(t *testing.T) {
	src, dst := open(t), open(t)
	must(t, src.Add(kb.SectionRoles, kb.Entry{Name: "Builder", Text: "Writes the change"}))
	role := src.Knowledge().Roles[0].ID
	effort, err := src.Create("Personal work", "")
	must(t, err)
	profile, err := src.AddProfile(kb.Profile{Name: "Builder", Engine: kb.EngineOpenCode, OpenCodeAgent: "builder", Role: role, Default: true, Effort: effort.ID, Dir: "/private/laptop"})
	must(t, err)
	phrase, err := src.AddPhrase(kb.Phrase{Name: "approved", Text: "SHIP IT"})
	must(t, err)
	handoff, err := src.AddHandoff(kb.Handoff{Name: "Review", Text: "Review {{response}} and answer {{ phrases.approved }}."})
	must(t, err)
	_, err = src.AddHandoff(kb.Handoff{Name: "Unrelated", Text: "Other work"})
	must(t, err)
	w := kb.Workflow{Name: "Team review", Opening: handoff, Entry: "start",
		Lanes: []kb.Lane{{ID: "lane", Name: "Builder", Profile: profile}},
		Nodes: []kb.Node{{ID: "start", Lane: "lane", Instructions: "Implement.", X: 73, Y: 80}, {ID: "review", Profile: profile}, {ID: "done", End: kb.EndSuccess}},
		Edges: []kb.Edge{{ID: "submit", From: "start", To: "review", Handoff: handoff, When: phrase, Limit: 2}, {ID: "finish", From: "review", To: "done", When: phrase}}}
	id, err := src.AddWorkflow(w)
	must(t, err)
	b, err := src.Export("workflow", id)
	must(t, err)
	if len(b.Profiles) != 1 || len(b.Roles) != 1 || len(b.Phrases) != 1 || len(b.Handoffs) != 1 || len(b.Workflows) != 1 || b.Profiles[0].Default || b.Profiles[0].Effort != "" {
		t.Fatalf("unexpected export %+v", b)
	}
	raw, err := json.Marshal(b)
	must(t, err)
	if strings.Contains(string(raw), "/private/laptop") {
		t.Fatal("exported a personal path")
	}
	var file kb.Bundle
	must(t, json.Unmarshal(raw, &file))
	// Force both ID and name collisions, including a phrase used by name and ID.
	other, err := dst.AddProfile(kb.Profile{Name: "Builder", Engine: kb.EngineClaude, Default: true})
	must(t, err)
	_, err = dst.AddPhrase(kb.Phrase{Name: "approved", Text: "OTHER"})
	must(t, err)
	r, err := dst.Import(file)
	must(t, err)
	kept := dst.Knowledge()
	imported, p, h := kept.Workflows[0], kept.Profiles[1], kept.Handoffs[0]
	if r.Added != 5 || r.Workflow != imported.ID || p.Name != "Builder (2)" || p.ID == other || !kept.Profiles[0].Default || p.Dir != "" || p.Effort != "" || p.OpenCodeAgent != "builder" || p.Role != kept.Roles[0].ID {
		t.Fatalf("imported %+v into %+v", r, kept)
	}
	if imported.Lanes[0].Profile != p.ID || imported.Nodes[1].Profile != p.ID || imported.Nodes[0] != w.Nodes[0] || imported.Opening != h.ID || imported.Edges[0].Handoff != h.ID || imported.Edges[1].When != kept.Phrases[1].ID || h.Text != "Review {{response}} and answer {{phrases.approved_2}}." {
		t.Fatalf("disconnected workflow %+v, handoff %+v", imported, h)
	}
	if problems := kb.Check(imported, kept); len(problems) != 0 {
		t.Fatalf("imported workflow has problems: %v", problems)
	}
	again, err := dst.Import(file)
	must(t, err)
	if again.Added != 0 || again.Reused != 5 || !reflect.DeepEqual(kept, dst.Knowledge()) {
		t.Fatalf("repeat import %+v", again)
	}
	for _, which := range []struct {
		kind, id                 string
		roles, handoffs, phrases int
	}{{"profile", profile, 1, 0, 0}, {"handoff", handoff, 0, 1, 1}, {"all", "", 1, 2, 1}} {
		part, err := src.Export(which.kind, which.id)
		must(t, err)
		if len(part.Roles) != which.roles || len(part.Handoffs) != which.handoffs || len(part.Phrases) != which.phrases {
			t.Fatalf("%s export %+v", which.kind, part)
		}
	}
}

func TestABundleLeavesAPhraseNameWithAHyphenAsWritten(t *testing.T) {
	src, dst := open(t), open(t)
	_, err := src.AddPhrase(kb.Phrase{Name: "approved", Text: "SHIP IT"})
	must(t, err)
	handoff, err := src.AddHandoff(kb.Handoff{Name: "Review", Text: "Answer {{phrases.approved}} or {{phrases.not-one}}."})
	must(t, err)
	b, err := src.Export("handoff", handoff)
	must(t, err)
	_, err = dst.AddPhrase(kb.Phrase{Name: "approved", Text: "OTHER"})
	must(t, err)
	_, err = dst.Import(b)
	must(t, err)
	if h := dst.Knowledge().Handoffs[0]; h.Text != "Answer {{phrases.approved_2}} or {{phrases.not-one}}." {
		t.Errorf("imported %q", h.Text)
	}
}

func TestBundleImportIsAtomicAndRejectsLocalIDs(t *testing.T) {
	dst := open(t)
	local, err := dst.AddProfile(kb.Profile{Name: "Mine"})
	must(t, err)
	before := dst.Knowledge()
	b := kb.Bundle{Format: "slorp.definitions", Version: 1, Handoffs: []kb.Handoff{{ID: "h", Name: "First", Text: "Review."}}, Workflows: []kb.Workflow{{ID: "w", Name: "Broken", Nodes: []kb.Node{{ID: "n", Profile: local}}}}}
	if _, err := dst.Import(b); err == nil || !strings.Contains(err.Error(), local) {
		t.Fatalf("missing dependency: %v", err)
	}
	if !reflect.DeepEqual(before, dst.Knowledge()) {
		t.Fatal("partial import")
	}
	b.Version = 2
	if _, err := dst.Import(b); err == nil {
		t.Fatal("accepted unsupported format")
	}
}

// The starter workflow must survive ID remapping on another installation
// with executable review, rework, and escalation routes.
func TestReviewedDeliveryBundle(t *testing.T) {
	data, err := os.ReadFile("../../examples/workflows/reviewed-feature-delivery.slorp.json")
	must(t, err)
	var b kb.Bundle
	must(t, json.Unmarshal(data, &b))
	for range 2 {
		s := open(t)
		r, err := s.Import(b)
		must(t, err)
		k := s.Knowledge()
		w := k.Workflows[0]
		if ps := kb.Check(w, k); len(ps) != 0 {
			t.Fatalf("workflow problems: %+v", ps)
		}
		reviews := 0
		for _, n := range w.Nodes {
			if n.ReviewPasses == 0 {
				continue
			}
			reviews++
			if n.ReviewPasses != 3 || n.ReviewEscalation == "" {
				t.Fatalf("incomplete review budget: %+v", n)
			}
		}
		if reviews != 5 {
			t.Fatalf("%d review steps, want 5", reviews)
		}
		phraseNames := map[string]string{}
		for _, p := range k.Phrases {
			phraseNames[p.ID] = p.Name
		}
		for _, route := range []struct{ from, verdict, to string }{
			{"testreview", "approved", "housekeep"},
			{"housekeep", "approved", "pr"},
			{"finalize", "rework", "decision"},
		} {
			var targets []string
			for _, e := range w.Edges {
				if e.From == route.from && (e.When == "" || phraseNames[e.When] == route.verdict) {
					targets = append(targets, e.To)
				}
			}
			if !reflect.DeepEqual(targets, []string{route.to}) {
				t.Fatalf("%s on %s goes to %v, want only %s", route.from, route.verdict, targets, route.to)
			}
		}
		b, err = s.Export("workflow", r.Workflow)
		must(t, err)
	}
}

func TestReplaceDefinitionsIsAtomicAndKeepsSharedRoles(t *testing.T) {
	s := open(t)
	must(t, s.Add(kb.SectionRoles, kb.Entry{Name: "Operator"}))
	role := s.Knowledge().Roles[0].ID
	must(t, s.File("my-session", "", role, kb.CodexPermissions{}))
	profile, err := s.AddProfile(kb.Profile{Name: "Builder", Engine: kb.EngineClaude, Default: true, Role: role})
	must(t, err)
	_, err = s.AddWorkflow(kb.Workflow{Name: "Delivery", Nodes: []kb.Node{{ID: "entry", Profile: profile}}})
	must(t, err)
	_, err = s.AddHandoff(kb.Handoff{Name: "Old handoff", Text: "Review."})
	must(t, err)
	_, err = s.AddPhrase(kb.Phrase{Name: "old", Text: "OLD"})
	must(t, err)
	b := kb.Bundle{Format: "slorp.definitions", Version: 1, Profiles: []kb.Profile{{ID: "p", Name: "Builder", Engine: kb.EngineCodex}}, Workflows: []kb.Workflow{{ID: "w", Name: "Delivery", Nodes: []kb.Node{{ID: "entry", Profile: "missing"}}}}}
	before := s.Knowledge()
	if _, err := s.ReplaceDefinitions(b); err == nil || !reflect.DeepEqual(s.Knowledge(), before) {
		t.Fatal("invalid replacement changed the library or was accepted")
	}
	b.Workflows[0].Nodes[0].Profile = "p"
	r, err := s.ReplaceDefinitions(b)
	must(t, err)
	k := s.Knowledge()
	if len(k.Workflows) != 1 || len(k.Profiles) != 1 || len(k.Handoffs) != 0 || len(k.Phrases) != 0 || k.Workflows[0].ID != r.Workflow || k.Workflows[0].Name != "Delivery" || k.Profiles[0].ID == profile || k.Profiles[0].Name != "Builder" || k.Profiles[0].Default || k.Workflows[0].Nodes[0].Profile != k.Profiles[0].ID {
		t.Fatalf("unexpected replaced library: %+v", k)
	}
	if got, ok := s.RoleOf("my-session"); !ok || got.ID != role {
		t.Fatal("lost a session role assignment")
	}
}

func TestWorkflowBundleKeepsLibraryReferences(t *testing.T) {
	src, dst := open(t), open(t)
	_, err := src.AddProfile(kb.Profile{Name: "Both", Engine: kb.EngineOpenCode, OpenCodeAgent: "native", AgentDefinition: "reviewer"})
	if err == nil {
		t.Fatal("profile accepted two agents")
	}
	p, err := src.AddProfile(kb.Profile{Name: "Review", AgentDefinition: "reviewer"})
	must(t, err)
	h, err := src.AddHandoff(kb.Handoff{Name: "Evidence", Text: "Use {{skills.test-evidence}}."})
	must(t, err)
	id, err := src.AddWorkflow(kb.Workflow{Name: "Delivery", Opening: h, Entry: "a",
		Lanes: []kb.Lane{{ID: "lane", Name: "Review", Profile: p}},
		Nodes: []kb.Node{{ID: "a", Lane: "lane", Instructions: "Use {{skills.test-evidence}}."}, {ID: "done", End: kb.EndSuccess}},
		Edges: []kb.Edge{{ID: "e", From: "a", To: "done"}}})
	must(t, err)
	b, err := src.Export("workflow", id)
	must(t, err)
	data, err := json.Marshal(b)
	must(t, err)
	var imported kb.Bundle
	must(t, json.Unmarshal(data, &imported))
	_, err = dst.Import(imported)
	must(t, err)
	k := dst.Knowledge()
	w := k.Workflows[0]
	if k.Profiles[0].AgentDefinition != "reviewer" || k.Handoffs[0].Text != "Use {{skills.test-evidence}}." || w.Nodes[0].Instructions != k.Handoffs[0].Text {
		t.Fatalf("lost references: %+v", k)
	}
	if ps := kb.Check(w, k); len(ps) != 3 || ps[0].Level != kb.ProblemError || ps[0].Node != "a" || !strings.Contains(ps[0].Text, "reviewer") || !strings.Contains(ps[2].Text, "test-evidence") {
		t.Fatal(ps)
	}
	k.AgentDefinitions = []kb.AgentDefinition{{Name: "reviewer"}}
	k.Skills = []kb.Skill{{Name: "test-evidence"}}
	if ps := kb.Check(w, k); len(ps) != 0 {
		t.Fatal(ps)
	}
	k.LibraryError = "missing"
	if ps := kb.Check(w, k); len(ps) != 1 || ps[0].Level != kb.ProblemError || !strings.Contains(ps[0].Text, "Library") {
		t.Fatal(ps)
	}
	k.Profiles[0].AgentDefinition, w.Opening, w.Nodes[0].Instructions = "", "", ""
	if ps := kb.Check(w, k); len(ps) != 0 {
		t.Fatal(ps)
	}
}
