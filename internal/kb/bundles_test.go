package kb_test

import (
	"encoding/json"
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
