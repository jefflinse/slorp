package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/codex"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/integrations"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/store"
	"github.com/jefflinse/slorp/internal/testdb"
)

// codexLauncher stands in for the Codex adapter: it refuses to start or
// reopen while its server is not running unless the request consents, and
// starting it brings the server up.
type codexLauncher struct {
	h                 *hub.Hub
	running           bool
	started, reopened int
	serverStarts      int
	unconfirmed       bool
	launches, stops   []string
	lastStart         hub.Launch
	dir               string
	// reopenedWith is the sandbox and approvals each Reopen was told of.
	reopenedWith [][2]string
}

func (l *codexLauncher) up(ctx context.Context) error {
	if l.running {
		return nil
	}
	if !hub.RuntimeStart(ctx) {
		return hub.ErrRuntimeAbsent
	}
	l.running = true
	l.serverStarts++
	return nil
}

func (l *codexLauncher) Start(ctx context.Context, s hub.Launch) (string, error) {
	if err := l.up(ctx); err != nil {
		return "", err
	}
	l.started++
	l.lastStart = s
	id := "01a220a9-5a85-7c20-a7f4-5a3d59dfb9e" + string(rune('0'+l.started))
	if err := hub.CheckpointLaunch(ctx, id); err != nil {
		return id, err
	}
	if err := l.h.OpenManaged(codex.Agent, id, "job-"+id, "token-"+id, func(s *hub.Session) { s.Cwd = l.dir }); err != nil {
		return id, err
	}
	hub.ReportLaunchJob(ctx, id, "job-"+id)
	return id, nil
}

func (l *codexLauncher) Resume(ctx context.Context, id, dir, prompt string) error {
	if err := l.up(ctx); err != nil {
		return err
	}
	l.reopened++
	sandbox, approvals := hub.CodexPermissions(ctx)
	l.reopenedWith = append(l.reopenedWith, [2]string{sandbox, approvals})
	return nil
}

func (l *codexLauncher) Stop(_ context.Context, job string) error {
	l.stops = append(l.stops, job)
	l.h.CloseManaged("token-" + strings.TrimPrefix(job, "job-"))
	if l.unconfirmed {
		return hub.ErrStopUnconfirmed
	}
	return nil
}

func TestCodexStartAndReopenNeedConsentWhenItsServerIsDown(t *testing.T) {
	cache := testdb.Open(t)
	k := testdb.KB(t, cache)
	h := hub.New(k, cache)
	l := &codexLauncher{h: h, dir: t.TempDir()}
	oc := &launcher{id: "ses_native"}
	handler := New(h, k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil,
		map[string]Launcher{codex.Agent: l, "opencode": oc}, nil, nil, nil, nil, nil, Page(nil, ""))
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	dir := quotedJSON(t.TempDir())
	start := func(id string, consent bool) *httptest.ResponseRecorder {
		extra := ""
		if consent {
			extra = `,"startRuntime":true`
		}
		return do("POST", "/api/sessions", `{"agent":"codex","dir":`+dir+`,"prompt":"go","variant":"high","requestId":"`+id+`"`+extra+`}`)
	}
	code := func(w *httptest.ResponseRecorder) string {
		var out struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Code
	}

	for _, bad := range []string{`"agentName":"build"`, `"effortLevel":"high"`, `"local":{}`} {
		if w := do("POST", "/api/sessions", `{"agent":"codex","dir":`+dir+`,"prompt":"go",`+bad+`}`); w.Code != 400 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	if w := do("POST", "/api/sessions", `{"agent":"codex","dir":`+dir+`}`); w.Code != 400 {
		t.Errorf("a Codex start with no prompt: %d", w.Code)
	}
	if w := do("POST", "/api/sessions", `{"agent":"opencode","dir":`+dir+`,"startRuntime":true}`); w.Code != 400 {
		t.Errorf("startRuntime for OpenCode: %d", w.Code)
	}

	w := start("first", false)
	if w.Code != 409 || code(w) != "runtime_absent" {
		t.Fatalf("no consent: %d %s", w.Code, w.Body.String())
	}
	l.running = true // the server came up some other way
	if w := start("first", false); w.Code != 409 || code(w) != "runtime_absent" || l.started != 0 {
		t.Fatalf("a delayed duplicate of the refused request: %d %s, %d started", w.Code, w.Body.String(), l.started)
	}
	l.running = false
	w = start("second", true)
	if w.Code != 202 || l.started != 1 || l.serverStarts != 1 {
		t.Fatalf("with consent: %d %s, %d started, %d server starts", w.Code, w.Body.String(), l.started, l.serverStarts)
	}
	if l.lastStart.Variant != "high" {
		t.Errorf("variant %q", l.lastStart.Variant)
	}
	if again := start("second", true); again.Code != 202 || again.Body.String() != w.Body.String() || l.started != 1 {
		t.Fatalf("replaying the consenting request: %d %s, %d started", again.Code, again.Body.String(), l.started)
	}

	var sid, job string
	for _, s := range h.Sessions() {
		if s.Agent == codex.Agent {
			sid, job = s.ID, s.Job
		}
	}
	if job == "" {
		t.Fatal("no managed Codex session")
	}
	l.unconfirmed = true
	w = do("POST", "/api/sessions/"+sid+"/stop", `{}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"outcome":"released"`) || !strings.Contains(w.Body.String(), `"interrupted":false`) {
		t.Fatalf("an unconfirmed stop: %d %s", w.Code, w.Body.String())
	}

	l.running = false
	reopen := func(id string, consent bool) *httptest.ResponseRecorder {
		extra := ""
		if consent {
			extra = `,"startRuntime":true`
		}
		return do("POST", "/api/archive/"+sid+"/resume", `{"requestId":"`+id+`"`+extra+`}`)
	}
	if w := reopen("r1", false); w.Code != 409 || code(w) != "runtime_absent" {
		t.Fatalf("reopen with no consent: %d %s", w.Code, w.Body.String())
	}
	if w := reopen("r1", false); w.Code != 409 || code(w) != "runtime_absent" || l.reopened != 0 {
		t.Fatalf("replayed reopen refusal: %d %s", w.Code, w.Body.String())
	}
	if w := reopen("r2", true); w.Code != 202 || l.reopened != 1 {
		t.Fatalf("reopen with consent: %d %s", w.Code, w.Body.String())
	}
	if w := reopen("r2", true); w.Code != 202 || l.reopened != 1 {
		t.Fatalf("replayed consenting reopen: %d %s, %d reopened", w.Code, w.Body.String(), l.reopened)
	}
}

// A Codex session started with a sandbox and approvals is reopened with them,
// though Slorp's knowledge base was opened again between; one started with
// none is reopened with none.
func TestACodexSessionIsReopenedWithThePermissionsItStartedWith(t *testing.T) {
	cache := testdb.Open(t)
	h := hub.New(testdb.KB(t, cache), cache)
	l := &codexLauncher{h: h, dir: t.TempDir(), running: true}
	serve := func() http.Handler {
		return New(h, testdb.KB(t, cache), integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil,
			map[string]Launcher{codex.Agent: l}, nil, nil, nil, nil, nil, Page(nil, ""))
	}
	handler := serve()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	dir := quotedJSON(t.TempDir())
	if w := do("POST", "/api/sessions", `{"agent":"codex","dir":`+dir+`,"prompt":"go","codexSandbox":"workspace-write"}`); w.Code != 400 || strings.TrimSpace(w.Body.String()) != "codexSandbox needs codexApprovals" || l.started != 0 {
		t.Fatalf("a sandbox without approvals = %d %q, %d started; want 400 with why", w.Code, w.Body.String(), l.started)
	}
	started := func(fields string) string {
		t.Helper()
		w := do("POST", "/api/sessions", `{"agent":"codex","dir":`+dir+`,"prompt":"go"`+fields+`}`)
		var out struct{ SessionID string }
		if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.SessionID == "" {
			t.Fatalf("start = %d %s", w.Code, w.Body.String())
		}
		if w := do("POST", "/api/sessions/"+out.SessionID+"/stop", `{}`); w.Code != 204 {
			t.Fatalf("stop = %d %s", w.Code, w.Body.String())
		}
		return out.SessionID
	}
	writing := started(`,"codexSandbox":"workspace-write","codexApprovals":"never"`)
	plain := started("")

	handler = serve()
	for _, id := range []string{writing, plain} {
		if w := do("POST", "/api/archive/"+id+"/resume", `{}`); w.Code != 202 {
			t.Fatalf("reopen %s = %d %s", id, w.Code, w.Body.String())
		}
	}
	if want := [][2]string{{"workspace-write", "never"}, {"", ""}}; !reflect.DeepEqual(l.reopenedWith, want) {
		t.Errorf("reopened with %q, want %q", l.reopenedWith, want)
	}
}

// unsavedKB keeps the knowledge base in a store, counting its writes and
// failing each one after the first failAfter once failAfter is set.
type unsavedKB struct {
	*store.Store
	puts, failAfter int
}

func (p *unsavedKB) Put(kind, id string, v any) error {
	if kind == "kb" {
		p.puts++
		if p.failAfter > 0 && p.puts > p.failAfter {
			return errors.New("disk full")
		}
	}
	return p.Store.Put(kind, id, v)
}

// elsewhere starts a Codex session whose launch checkpoint names checkpointed
// and which it reports, and returns, as started.
type elsewhere struct{ checkpointed, started string }

func (l *elsewhere) Start(ctx context.Context, _ hub.Launch) (string, error) {
	if err := hub.CheckpointLaunch(ctx, l.checkpointed); err != nil {
		return "", err
	}
	hub.ReportLaunchJob(ctx, l.started, "job-"+l.started)
	return l.started, nil
}
func (l *elsewhere) Resume(context.Context, string, string, string) error { return nil }
func (l *elsewhere) Stop(context.Context, string) error                   { return nil }

// A Codex start's sandbox and approvals, kept at its launch checkpoint, are
// not written again when it is filed: with nothing else to file it makes no
// second write, so a failing one cannot stop it; an effort is filed on its
// own, and failing to file it stops the session as before; and a session
// started under another id than its checkpoint's has them kept for its own.
func TestACodexStartDoesNotWriteAgainWhatItsCheckpointKept(t *testing.T) {
	st := testdb.Open(t)
	p := &unsavedKB{Store: st}
	k, err := kb.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(k, st)
	effort, err := k.Create("Widgets", "")
	if err != nil {
		t.Fatal(err)
	}
	l := &codexLauncher{h: h, dir: t.TempDir(), running: true}
	starter := NewStarter(h, k, map[string]Launcher{codex.Agent: l}, "127.0.0.1:4")
	want := kb.CodexPermissions{Sandbox: "workspace-write", Approvals: "never"}
	request := func(effort string) StartRequest {
		return StartRequest{Agent: codex.Agent, Dir: t.TempDir(), Prompt: "go", Effort: effort, CodexSandbox: want.Sandbox, CodexApprovals: want.Approvals}
	}

	p.puts, p.failAfter = 0, 1
	id, _, err := starter.Start(context.Background(), request(""))
	if err != nil || len(l.stops) != 0 || p.puts != 1 || k.CodexPermissionsOf(id) != want {
		t.Fatalf("nothing else to file: Start = %q, %v, stopped %q, %d writes, kept %+v; want it started with one write", id, err, l.stops, p.puts, k.CodexPermissionsOf(id))
	}

	p.puts, p.failAfter = 0, 0
	id, _, err = starter.Start(context.Background(), request(effort.ID))
	if filed, _, _ := k.Resolve(id, ""); err != nil || p.puts != 2 || filed != effort.ID || k.CodexPermissionsOf(id) != want {
		t.Fatalf("with an effort: Start = %q, %v, %d writes, filed under %q, kept %+v; want it filed with two writes", id, err, p.puts, filed, k.CodexPermissionsOf(id))
	}

	p.puts, p.failAfter = 0, 1
	id, _, err = starter.Start(context.Background(), request(effort.ID))
	if !errors.Is(err, ErrNotFiled) || !slices.Contains(l.stops, "job-"+id) {
		t.Fatalf("an effort that could not be filed: Start = %q, %v, stopped %q; want it not filed and stopped", id, err, l.stops)
	}

	p.failAfter = 0
	moved := &elsewhere{checkpointed: "01a220a9-5a85-7c20-a7f4-5a3d59dfb9a1", started: "01a220a9-5a85-7c20-a7f4-5a3d59dfb9a2"}
	starter = NewStarter(h, k, map[string]Launcher{codex.Agent: moved}, "127.0.0.1:4")
	if id, _, err := starter.Start(context.Background(), request("")); err != nil || id != moved.started || k.CodexPermissionsOf(id) != want {
		t.Fatalf("started under another id: Start = %q, %v, kept %+v; want them kept for it", id, err, k.CodexPermissionsOf(id))
	}
}
