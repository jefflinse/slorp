package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/integrations"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/store"
	"github.com/jefflinse/slorp/internal/testdb"
)

func TestARejectedProfileEditLeavesTheProfileAsItWas(t *testing.T) {
	f := newFixture(t)
	code, body := f.do(http.MethodPost, "/api/profiles", `{"name":"Local","engine":"local","temperature":0.5}`, nil)
	if code != http.StatusOK {
		t.Fatalf("adding a profile = %d %s", code, body)
	}
	before := f.state().Knowledge.Profiles

	if code := f.post("/api/profiles/"+before[0].ID, `{"temperature":7}`); code != http.StatusBadRequest {
		t.Fatalf("a temperature of 7 = %d, want 400", code)
	}
	for name, profiles := range map[string][]kb.Profile{"kept": f.kb.Knowledge().Profiles, "reopened": testdb.KB(t, f.store).Knowledge().Profiles} {
		if got := profiles[0].Temperature; got == nil || *got != 0.5 {
			t.Errorf("%s temperature after a rejected edit = %v, want 0.5", name, deref(got))
		}
	}
}

func deref(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// unsaved keeps the knowledge base in a store, but fails every write while
// fail is set.
// puts counts the writes asked for.
type unsaved struct {
	*store.Store
	fail bool
	puts int
}

func (p *unsaved) Put(kind, id string, v any) error {
	p.puts++
	if p.fail {
		return errors.New("disk full")
	}
	return p.Store.Put(kind, id, v)
}

func TestAKnowledgeEditThatCannotBeSavedIsTheServersFault(t *testing.T) {
	st := testdb.Open(t)
	p := &unsaved{Store: st}
	k, err := kb.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(hub.New(k, st), k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil, nil, nil, nil, nil, nil, nil, Page(nil, "")))
	t.Cleanup(srv.Close)
	post := func(path, body string) int {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	p.fail = true
	for path, body := range map[string]string{
		"/api/efforts":  `{"name":"Widgets"}`,
		"/api/profiles": `{"name":"Local"}`,
		"/api/handoffs": `{"name":"Pass","text":"{{response}}"}`,
		"/api/phrases":  `{"name":"pass","text":"PASS"}`,
	} {
		if code := post(path, body); code != http.StatusInternalServerError {
			t.Errorf("POST %s that cannot be saved = %d, want 500", path, code)
		}
	}
	for path, body := range map[string]string{
		"/api/efforts":  `{"name":""}`,
		"/api/profiles": `{"name":""}`,
		"/api/handoffs": `{"name":"Pass"}`,
		"/api/phrases":  `{"name":"pass"}`,
	} {
		if code := post(path, body); code != http.StatusBadRequest {
			t.Errorf("POST %s that is invalid = %d, want 400", path, code)
		}
	}
	if len(k.Efforts()) != 0 || len(k.Knowledge().Profiles) != 0 || len(k.Knowledge().Handoffs) != 0 || len(k.Knowledge().Phrases) != 0 {
		t.Errorf("the knowledge base kept what could not be saved: %+v", k.Knowledge())
	}
}

func TestAStartedSessionIsFiledWholeOrNotAtAll(t *testing.T) {
	st := testdb.Open(t)
	p := &unsaved{Store: st}
	k, err := kb.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	e, err := k.Create("Widgets", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Add(kb.SectionRoles, kb.Entry{Name: "Reviewer"}); err != nil {
		t.Fatal(err)
	}
	role := k.Knowledge().Roles[0].ID
	launch := &launcher{}
	srv := httptest.NewServer(New(hub.New(k, st), k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil, map[string]Launcher{"claude": launch}, map[string]PluginManager{"claude": launch}, nil, nil, nil, nil, Page(nil, "")))
	t.Cleanup(srv.Close)
	start := func(id string) int {
		t.Helper()
		launch.id = id
		body := `{"dir":` + strconv.Quote(t.TempDir()) + `,"prompt":"review it","effort":"` + e.ID + `","role":"` + role + `"}`
		res, err := srv.Client().Post(srv.URL+"/api/sessions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	filed := func(k *kb.Store, id string) (effort, role bool) {
		_, via, ok := k.Resolve(id, "/")
		_, given := k.RoleOf(id)
		return ok && via == kb.ViaUser, given
	}

	p.fail, p.puts = true, 0
	if code := start("ses_unsaved"); code != http.StatusInternalServerError || p.puts != 1 {
		t.Errorf("a start whose filing cannot be saved = %d after %d writes, want 500 after one", code, p.puts)
	}
	for name, k := range map[string]*kb.Store{"kept": k, "reopened": testdb.KB(t, st)} {
		if effort, role := filed(k, "ses_unsaved"); effort || role {
			t.Errorf("%s: a session whose filing was not saved has effort %v and role %v, want neither", name, effort, role)
		}
	}

	p.fail, p.puts = false, 0
	if code := start("ses_saved"); code != http.StatusAccepted || p.puts != 1 {
		t.Errorf("a start = %d after %d writes, want 202 after one", code, p.puts)
	}
	for name, k := range map[string]*kb.Store{"kept": k, "reopened": testdb.KB(t, st)} {
		if effort, role := filed(k, "ses_saved"); !effort || !role {
			t.Errorf("%s: a started session has effort %v and role %v, want both", name, effort, role)
		}
	}
}

func TestAnEffortEditIsMadeWholeOrNotAtAll(t *testing.T) {
	st := testdb.Open(t)
	p := &unsaved{Store: st}
	k, err := kb.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	e, err := k.Create("Widgets", "")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(hub.New(k, st), k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil, nil, nil, nil, nil, nil, nil, Page(nil, "")))
	t.Cleanup(srv.Close)
	edit := func(body ...string) int {
		t.Helper()
		said := `{"name":"Gadgets","shelved":true}`
		if len(body) > 0 {
			said = body[0]
		}
		res, err := srv.Client().Post(srv.URL+"/api/efforts/"+e.ID, "application/json", strings.NewReader(said))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	stands := func(k *kb.Store) kb.Effort {
		t.Helper()
		for _, got := range k.Efforts() {
			if got.ID == e.ID {
				return got
			}
		}
		t.Fatalf("effort %s is gone", e.ID)
		return kb.Effort{}
	}
	revision := k.Revision()

	p.fail, p.puts = true, 0
	if code := edit(); code != http.StatusInternalServerError || p.puts != 1 {
		t.Errorf("renaming and shelving that cannot be saved = %d after %d writes, want 500 after one", code, p.puts)
	}
	for name, k := range map[string]*kb.Store{"kept": k, "reopened": testdb.KB(t, st)} {
		if got := stands(k); got.Name != "Widgets" || got.Shelved || k.Revision() != revision {
			t.Errorf("%s effort after a failed edit: %+v at revision %d; want it as it was at %d", name, got, k.Revision(), revision)
		}
	}

	p.fail, p.puts = false, 0
	if code := edit(); code != http.StatusNoContent || p.puts != 1 {
		t.Errorf("renaming and shelving = %d after %d writes, want 204 after one", code, p.puts)
	}
	for name, k := range map[string]*kb.Store{"kept": k, "reopened": testdb.KB(t, st)} {
		if got := stands(k); got.Name != "Gadgets" || !got.Shelved {
			t.Errorf("%s effort after renaming and shelving: %+v; want both", name, got)
		}
	}

	// Shelving alone what is already shelved writes nothing; anything else
	// with it still does.
	p.fail, p.puts = true, 0
	if code := edit(`{"shelved":true}`); code != http.StatusNoContent || p.puts != 0 {
		t.Errorf("shelving a shelved effort = %d after %d writes, want 204 after none", code, p.puts)
	}
	if code := edit(`{"name":"Sprockets","shelved":true}`); code != http.StatusInternalServerError || p.puts != 1 {
		t.Errorf("renaming a shelved effort and shelving it = %d after %d writes, want 500 after one", code, p.puts)
	}
}

func TestPhrasesAreMadeChangedAndRemovedOverTheRoutes(t *testing.T) {
	f := newFixture(t)
	code, body := f.do(http.MethodPost, "/api/phrases", `{"name":"changes_required","text":"CHANGES REQUIRED"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("adding a phrase = %d %s", code, body)
	}
	var made struct{ ID string }
	if err := json.Unmarshal([]byte(body), &made); err != nil || made.ID == "" {
		t.Fatalf("adding a phrase answered %q", body)
	}
	if got := f.state().Knowledge.Phrases; len(got) != 1 || got[0] != (kb.Phrase{ID: made.ID, Name: "changes_required", Text: "CHANGES REQUIRED"}) {
		t.Fatalf("knowledge.phrases = %+v", got)
	}

	code, body = f.do(http.MethodPost, "/api/phrases", `{"name":"changes_required","text":"x"}`, nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != "a phrase already has that name" {
		t.Errorf("a name taken = %d %q", code, body)
	}
	if code := f.post("/api/phrases", `{`); code != http.StatusBadRequest {
		t.Errorf("a bad body = %d, want 400", code)
	}

	if code := f.post("/api/phrases/"+made.ID, `{"text":"NEEDS WORK"}`); code != http.StatusNoContent {
		t.Fatalf("changing a text = %d", code)
	}
	if got := f.state().Knowledge.Phrases[0]; got.Name != "changes_required" || got.Text != "NEEDS WORK" {
		t.Errorf("after changing only the text: %+v", got)
	}
	code, body = f.do(http.MethodPost, "/api/phrases/"+made.ID, `{"text":"two\nlines"}`, nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != "a phrase's text is one line" {
		t.Errorf("a text of two lines = %d %q", code, body)
	}
	if code := f.post("/api/phrases/nope", `{"text":"x"}`); code != http.StatusBadRequest {
		t.Errorf("changing a phrase that is not there = %d, want 400", code)
	}

	if code, _ := f.do(http.MethodPost, "/api/handoffs", `{"name":"Review Request","text":"{{phrases.changes_required}}"}`, nil); code != http.StatusOK {
		t.Fatalf("adding a handoff = %d", code)
	}
	code, body = f.do(http.MethodPost, "/api/phrases/"+made.ID, `{"name":"renamed"}`, nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != `the handoff "Review Request" uses that phrase` {
		t.Errorf("renaming a phrase in use = %d %q", code, body)
	}
	code, body = f.do(http.MethodDelete, "/api/phrases/"+made.ID, "", nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != `the handoff "Review Request" uses that phrase` {
		t.Errorf("removing a phrase in use = %d %q", code, body)
	}
	if got := f.state().Knowledge.Phrases; len(got) != 1 || got[0].Name != "changes_required" {
		t.Errorf("after the refused ones: %+v", got)
	}

	other := func() string {
		code, body := f.do(http.MethodPost, "/api/phrases", `{"name":"work_approved","text":"WORK APPROVED"}`, nil)
		var made struct{ ID string }
		if code != http.StatusOK || json.Unmarshal([]byte(body), &made) != nil {
			t.Fatalf("adding a phrase = %d %s", code, body)
		}
		return made.ID
	}()
	if code, body := f.do(http.MethodDelete, "/api/phrases/"+other, "", nil); code != http.StatusNoContent {
		t.Errorf("removing a phrase = %d %s", code, body)
	}
	if code, _ := f.do(http.MethodDelete, "/api/phrases/"+other, "", nil); code != http.StatusBadRequest {
		t.Errorf("removing a phrase that is gone = %d, want 400", code)
	}
	if got := f.state().Knowledge.Phrases; len(got) != 1 {
		t.Errorf("after removing one: %+v", got)
	}
}

func TestPhrasesAreAnEmptyListInTheSnapshotUntilOneIsMade(t *testing.T) {
	f := newFixture(t)
	_, body := f.do(http.MethodGet, "/api/sessions", "", nil)
	if !strings.Contains(body, `"phrases":[]`) {
		t.Errorf("the snapshot has no empty phrases list: %s", body)
	}
}

func TestWorkflowsAreAnEmptyListInTheSnapshotUntilOneIsMade(t *testing.T) {
	f := newFixture(t)
	_, body := f.do(http.MethodGet, "/api/sessions", "", nil)
	if !strings.Contains(body, `"workflows":[]`) {
		t.Errorf("the snapshot has no empty workflows list: %s", body)
	}
}

func TestWorkflowsAreMadeReplacedAndRemovedOverTheRoutes(t *testing.T) {
	f := newFixture(t)
	add := func(path, body string) string {
		t.Helper()
		code, out := f.do(http.MethodPost, path, body, nil)
		if code != http.StatusOK {
			t.Fatalf("POST %s = %d %s", path, code, out)
		}
		return out
	}
	id := func(path, body string) string {
		var made struct{ ID string }
		if err := json.Unmarshal([]byte(add(path, body)), &made); err != nil || made.ID == "" {
			t.Fatalf("POST %s answered no id", path)
		}
		return made.ID
	}
	prof := id("/api/profiles", `{"name":"Coder","engine":"claude"}`)
	hand := id("/api/handoffs", `{"name":"Pass on","text":"{{response}}"}`)

	out := add("/api/workflows", `{"name":"Empty"}`)
	var made struct {
		ID       string
		Problems []kb.Problem
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil || made.ID == "" || len(made.Problems) != 1 || made.Problems[0].Level != kb.ProblemError {
		t.Fatalf("adding an incomplete workflow answered %s", out)
	}
	if got := f.state().Knowledge.Workflows; len(got) != 1 || got[0].ID != made.ID || got[0].Name != "Empty" {
		t.Fatalf("knowledge.workflows = %+v", got)
	}

	clean := `{"name":"Pair","entry":"a","nodes":[{"id":"a","profile":"` + prof + `"},{"id":"b","profile":"` + prof + `"},{"id":"z","end":"success"}],"edges":[{"id":"e","from":"a","to":"b","handoff":"` + hand + `","limit":1},{"id":"f","from":"b","to":"z"}]}`
	out = add("/api/workflows/"+made.ID, clean)
	if strings.TrimSpace(out) != `{"problems":[]}` {
		t.Errorf("replacing with a clean workflow answered %s", out)
	}
	got := f.state().Knowledge.Workflows
	if len(got) != 1 || got[0].ID != made.ID || got[0].Name != "Pair" || len(got[0].Nodes) != 3 || got[0].Edges[0].Then != kb.ThenAsk {
		t.Errorf("after replacing: %+v", got)
	}

	out = add("/api/workflows/"+made.ID, strings.Replace(clean, `"entry":"a"`, `"entry":""`, 1))
	var changed struct{ Problems []kb.Problem }
	if err := json.Unmarshal([]byte(out), &changed); err != nil || len(changed.Problems) != 1 || changed.Problems[0].Text != "The workflow has no entry node." {
		t.Errorf("replacing with no entry answered %s", out)
	}

	if got := f.state().Problems[made.ID]; len(got) != 1 || got[0].Text != "The workflow has no entry node." {
		t.Errorf("the snapshot's problems for it = %+v", got)
	}

	code, body := f.do(http.MethodPost, "/api/workflows", `{"name":"pair"}`, nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != "a workflow already has that name" {
		t.Errorf("a name taken = %d %q", code, body)
	}
	code, body = f.do(http.MethodPost, "/api/workflows/"+made.ID, `{"name":"x","edges":[{"id":"e","from":"a","to":"b"}]}`, nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != "a workflow's edge starts at a node the workflow does not have" {
		t.Errorf("an edge between nodes it lacks = %d %q", code, body)
	}
	if code := f.post("/api/workflows", `{`); code != http.StatusBadRequest {
		t.Errorf("a bad body = %d, want 400", code)
	}
	if code := f.post("/api/workflows/nope", `{"name":"x"}`); code != http.StatusBadRequest {
		t.Errorf("replacing a workflow that is not there = %d, want 400", code)
	}

	code, body = f.do(http.MethodDelete, "/api/handoffs/"+hand, "", nil)
	if code != http.StatusBadRequest || strings.TrimSpace(body) != `the workflow "pair" uses that handoff` && strings.TrimSpace(body) != `the workflow "Pair" uses that handoff` {
		t.Errorf("deleting a handoff in use = %d %q", code, body)
	}

	if code, body := f.do(http.MethodDelete, "/api/workflows/"+made.ID, "", nil); code != http.StatusNoContent {
		t.Errorf("removing a workflow = %d %s", code, body)
	}
	if code, _ := f.do(http.MethodDelete, "/api/workflows/"+made.ID, "", nil); code != http.StatusBadRequest {
		t.Errorf("removing a workflow that is gone = %d, want 400", code)
	}
	if got := f.state().Knowledge.Workflows; len(got) != 0 {
		t.Errorf("after removing it: %+v", got)
	}
	if code, body := f.do(http.MethodDelete, "/api/handoffs/"+hand, "", nil); code != http.StatusNoContent {
		t.Errorf("deleting the handoff once unused = %d %s", code, body)
	}
}

func TestTheSnapshotsProblemsFollowAHandoffsText(t *testing.T) {
	f := newFixture(t)
	id := func(path, body string) string {
		t.Helper()
		var made struct{ ID string }
		code, out := f.do(http.MethodPost, path, body, nil)
		if code != http.StatusOK || json.Unmarshal([]byte(out), &made) != nil || made.ID == "" {
			t.Fatalf("POST %s = %d %s", path, code, out)
		}
		return made.ID
	}
	if got := f.state().Problems; got == nil || len(got) != 0 {
		t.Fatalf("problems with no workflows = %#v, want an empty map", got)
	}
	prof := id("/api/profiles", `{"name":"Coder","engine":"claude"}`)
	id("/api/phrases", `{"name":"done","text":"DONE"}`)
	hand := id("/api/handoffs", `{"name":"Pass on","text":"{{response}}"}`)
	flow := id("/api/workflows", `{"name":"Pair","entry":"a","opening":"`+hand+`","nodes":[{"id":"a","profile":"`+prof+`"},{"id":"b","profile":"`+prof+`"},{"id":"z","end":"success"}],"edges":[{"id":"e","from":"a","to":"b","handoff":"`+hand+`","limit":1},{"id":"f","from":"b","to":"z"}]}`)
	if got := f.state().Problems[flow]; got == nil || len(got) != 0 {
		t.Fatalf("problems for a clean workflow = %#v, want an empty list", got)
	}
	if code := f.post("/api/handoffs/"+hand, `{"text":"{{response}} End with {{phrases.done}}"}`); code != http.StatusNoContent {
		t.Fatalf("changing the handoff = %d", code)
	}
	got := f.state().Problems[flow]
	if len(got) != 2 || got[0].Level != kb.ProblemWarning || got[0].Edge != "e" || got[1].Edge != "f" {
		t.Errorf("problems once the opening asks for a phrase = %+v, want a warning about each edge", got)
	}
}

func TestPortableDefinitionsOverHTTP(t *testing.T) {
	source, team := newFixture(t), newFixture(t)
	code, out := source.do(http.MethodPost, "/api/handoffs", `{"name":"Team review","text":"Review {{response}}."}`, nil)
	var h kb.Handoff
	if code != http.StatusOK || json.Unmarshal([]byte(out), &h) != nil || h.ID == "" {
		t.Fatal(code, out)
	}
	code, file := source.do(http.MethodGet, "/api/definitions/export?kind=handoff&id="+h.ID, "", nil)
	if code != http.StatusOK {
		t.Fatal(code, file)
	}
	code, out = team.do(http.MethodPost, "/api/definitions/import", file, nil)
	var result kb.ImportResult
	if code != http.StatusOK || json.Unmarshal([]byte(out), &result) != nil || result.Added != 1 {
		t.Fatal(code, out)
	}
	_, out = team.do(http.MethodGet, "/api/sessions", "", nil)
	if !strings.Contains(out, "Review {{response}}.") {
		t.Fatal("import missing from snapshot")
	}
	for _, bad := range []string{file + "{}", "{}", strings.Replace(file, `"version"`, `"verison"`, 1)} {
		code, out = team.do(http.MethodPost, "/api/definitions/import", bad, nil)
		if code != http.StatusBadRequest {
			t.Fatalf("malformed bundle: %d %s", code, out)
		}
	}
}
