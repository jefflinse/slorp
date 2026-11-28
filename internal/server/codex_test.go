package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/codex"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/integrations"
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
