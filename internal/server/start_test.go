package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/claude"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/integrations"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/testdb"
)

// reporter starts a session as an agent's launcher does: it reports id and
// job when it has a job, does what during says, and returns listed, or err.
// It records what it was asked to start and the jobs it was asked to stop.
type reporter struct {
	id, job, listed string
	err             error
	during          func()
	started         []hub.Launch
	stopped         []string
}

func (l *reporter) Start(ctx context.Context, s hub.Launch) (string, error) {
	l.started = append(l.started, s)
	if l.job != "" {
		hub.ReportLaunchJob(ctx, l.id, l.job)
	}
	if l.during != nil {
		l.during()
	}
	return l.listed, l.err
}

func (l *reporter) Resume(context.Context, string, string, string) error { return nil }

func (l *reporter) Stop(_ context.Context, job string) error {
	l.stopped = append(l.stopped, job)
	return nil
}

func newStarter(t *testing.T, launchers map[string]Launcher, host string) (*Starter, *hub.Hub, *kb.Store) {
	t.Helper()
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	return NewStarter(h, k, launchers, host), h, k
}

func TestAStarterStartsAndFilesASession(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	claudeCode, openCode := &reporter{}, &reporter{}
	s, h, k := newStarter(t, map[string]Launcher{"claude": claudeCode, "opencode": openCode}, "127.0.0.1:4747")
	e, err := k.Create("Snapshot store", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Add(kb.SectionRoles, kb.Entry{Name: "Reviewer", Text: "Reviews pull requests"}); err != nil {
		t.Fatal(err)
	}
	role := k.Knowledge().Roles[0].ID

	claudeCode.listed = "s1"
	id, job, err := s.Start(ctx, StartRequest{Dir: dir, Prompt: " review it ", Message: "m1", Effort: e.ID, Role: role})
	if err != nil || id != "s1" || job != "" {
		t.Fatalf("a start listed at once = %q, %q, %v; want its id alone", id, job, err)
	}
	if got := claudeCode.started[0]; got.Message != "m1" || got.Prompt != "review it" || got.Dir != dir {
		t.Errorf("the launcher was asked for %+v, want the first message's id with its prompt", got)
	}
	if effort, via, _ := k.Resolve("s1", dir); effort != e.ID || via != kb.ViaUser {
		t.Errorf("the session is filed under %q via %q, want the effort it was started for", effort, via)
	}
	if r, ok := k.RoleOf("s1"); !ok || r.ID != role {
		t.Errorf("the session has role %+v, want the one it was started with", r)
	}

	claudeCode.listed, claudeCode.job = "", "j1"
	if id, job, err := s.Start(ctx, StartRequest{Dir: dir, Prompt: "go"}); err != nil || id != "" || job != "j1" {
		t.Errorf("a start its agent has not listed = %q, %q, %v; want the job alone", id, job, err)
	}

	openCode.id, openCode.job, openCode.listed = "ses_2", "J2", "ses_2"
	if id, job, err := s.Start(ctx, StartRequest{Agent: "opencode", Dir: dir}); err != nil || id != "ses_2" || job != "J2" {
		t.Errorf("a start that names both = %q, %q, %v; want both", id, job, err)
	}

	h.SetSummarizer(hub.Summarizer{Model: "qwen/qwen3", URL: "http://localhost:1234"})
	if _, _, err := s.Start(ctx, StartRequest{Dir: dir, Prompt: "go", Local: &LocalStart{Thinking: true}}); err != nil {
		t.Fatal(err)
	}
	if got := claudeCode.started[len(claudeCode.started)-1]; got.Model != "qwen/qwen3" || got.Local == nil || got.Local.URL != "http://127.0.0.1:4747/api/local/think/auto" {
		t.Errorf("a start on the local model asked for %+v, want it reaching the model through Slorp at the starter's host", got)
	}
}

func TestAStarterTellsARefusalFromALaunchThatFailed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	claudeCode, openCode := &reporter{}, &reporter{}
	s, _, k := newStarter(t, map[string]Launcher{"claude": claudeCode, "opencode": openCode}, "")
	refused := func(err error) (Refused, bool) {
		var r Refused
		return r, errors.As(err, &r)
	}
	for _, c := range []struct {
		name string
		in   StartRequest
		want string
	}{
		{"no prompt", StartRequest{Dir: dir}, "prompt is required"},
		{"an agent it cannot start", StartRequest{Agent: "codex", Dir: dir, Prompt: "go"}, "Slorp cannot start sessions of this agent"},
		{"a missing directory", StartRequest{Dir: filepath.Join(dir, "gone"), Prompt: "go"}, filepath.Join(dir, "gone") + " is not a directory"},
		{"no local model", StartRequest{Dir: dir, Prompt: "go", Local: &LocalStart{}}, "no local model is in use"},
	} {
		id, job, err := s.Start(ctx, c.in)
		if why, ok := refused(err); !ok || string(why) != c.want || errors.Is(err, ErrNotFiled) || id != "" || job != "" {
			t.Errorf("starting with %s = %q, %q, %v; want refused as %q", c.name, id, job, err, c.want)
		}
	}
	if len(claudeCode.started)+len(openCode.started) != 0 {
		t.Fatalf("refused starts reached a launcher: %+v %+v", claudeCode.started, openCode.started)
	}

	openCode.listed, openCode.err = "ses_native", hub.ErrRuntimeAbsent
	id, _, err := s.Start(ctx, StartRequest{Agent: "opencode", Dir: dir})
	if _, ok := refused(err); ok || errors.Is(err, ErrNotFiled) || !errors.Is(err, hub.ErrRuntimeAbsent) || id != "ses_native" {
		t.Errorf("a launch that failed = %q, %v; want the launcher's error with the id it gave", id, err)
	}

	e, err := k.Create("Gone by the time it is filed", "")
	if err != nil {
		t.Fatal(err)
	}
	openCode.id, openCode.job, openCode.listed, openCode.err = "ses_3", "J3", "ses_3", nil
	openCode.during = func() {
		if err := k.Delete(e.ID); err != nil {
			t.Fatal(err)
		}
	}
	id, job, err := s.Start(ctx, StartRequest{Agent: "opencode", Dir: dir, Effort: e.ID})
	if _, ok := refused(err); ok || !errors.Is(err, ErrNotFiled) || id != "ses_3" || job != "J3" {
		t.Errorf("a launch that could not be filed = %q, %q, %v; want ErrNotFiled with its id and job", id, job, err)
	}
	if !slices.Equal(openCode.stopped, []string{"J3"}) {
		t.Errorf("stopped %q, want the runtime the launch created", openCode.stopped)
	}
}

// A start names only the permission modes, sandboxes and approvals a profile
// can, each for its own agent, and reaches the launcher with them.
func TestAStarterStartsOnlyInThePermissionsOffered(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	claudeCode, openCode, codex := &reporter{}, &reporter{}, &reporter{}
	s, h, _ := newStarter(t, map[string]Launcher{"claude": claudeCode, "opencode": openCode, "codex": codex}, "127.0.0.1:4747")
	h.SetSummarizer(hub.Summarizer{Model: "qwen/qwen3"})
	mode, sandbox, approvals := "permissionMode must be acceptEdits or auto", "codexSandbox must be read-only or workspace-write", "codexApprovals must be ask, auto-review or never"
	notClaude, notCodex := "permissionMode is only supported for Claude Code", "codexSandbox and codexApprovals are only supported for Codex"
	for _, c := range []struct {
		name string
		in   StartRequest
		want string
	}{
		{"bypassPermissions", StartRequest{PermissionMode: "bypassPermissions"}, mode},
		{"dontAsk", StartRequest{PermissionMode: "dontAsk"}, mode},
		{"bypassPermissions on the local model", StartRequest{PermissionMode: "bypassPermissions", Local: &LocalStart{}}, mode},
		{"auto on the local model", StartRequest{PermissionMode: "auto", Local: &LocalStart{}}, "a session on the local model can only take permissionMode acceptEdits"},
		{"bypassPermissions on Codex", StartRequest{Agent: "codex", PermissionMode: "bypassPermissions"}, mode},
		{"bypassPermissions on OpenCode", StartRequest{Agent: "opencode", PermissionMode: "bypassPermissions"}, mode},
		{"danger-full-access", StartRequest{Agent: "codex", CodexSandbox: "danger-full-access"}, sandbox},
		{"the answer's spelling of workspace-write", StartRequest{Agent: "codex", CodexSandbox: "workspaceWrite"}, sandbox},
		{"on-request", StartRequest{Agent: "codex", CodexApprovals: "on-request"}, approvals},
		{"auto_review", StartRequest{Agent: "codex", CodexApprovals: "auto_review"}, approvals},
		{"danger-full-access on OpenCode", StartRequest{Agent: "opencode", CodexSandbox: "danger-full-access"}, sandbox},
		{"a mode on Codex", StartRequest{Agent: "codex", PermissionMode: "acceptEdits"}, notClaude},
		{"a mode on OpenCode", StartRequest{Agent: "opencode", PermissionMode: "auto"}, notClaude},
		{"a sandbox on Claude Code", StartRequest{CodexSandbox: "read-only"}, notCodex},
		{"approvals on the local model", StartRequest{CodexApprovals: "never", Local: &LocalStart{}}, notCodex},
		{"a sandbox on OpenCode", StartRequest{Agent: "opencode", CodexSandbox: "workspace-write"}, notCodex},
		{"approvals on OpenCode", StartRequest{Agent: "opencode", CodexApprovals: "ask"}, notCodex},
		{"a sandbox without approvals", StartRequest{Agent: "codex", CodexSandbox: "workspace-write"}, "codexSandbox needs codexApprovals"},
		{"read-only without approvals", StartRequest{Agent: "codex", CodexSandbox: "read-only"}, "codexSandbox needs codexApprovals"},
	} {
		c.in.Dir, c.in.Prompt = dir, "go"
		var why Refused
		if _, _, err := s.Start(ctx, c.in); !errors.As(err, &why) || string(why) != c.want {
			t.Errorf("starting with %s = %v, want refused as %q", c.name, err, c.want)
		}
	}
	if n := len(claudeCode.started) + len(openCode.started) + len(codex.started); n != 0 {
		t.Fatalf("%d refused starts reached a launcher", n)
	}

	for _, in := range []StartRequest{
		{PermissionMode: "acceptEdits"}, {PermissionMode: "auto"}, {PermissionMode: "acceptEdits", Local: &LocalStart{}},
		{Agent: "codex", CodexSandbox: "read-only", CodexApprovals: "ask"},
		{Agent: "codex", CodexSandbox: "workspace-write", CodexApprovals: "never"},
		{Agent: "codex", CodexApprovals: "auto-review"},
		{Agent: "opencode"},
	} {
		in.Dir, in.Prompt = dir, "go"
		if _, _, err := s.Start(ctx, in); err != nil {
			t.Fatalf("starting with %+v: %v", in, err)
		}
	}
	modes := func(started []hub.Launch) (got [][3]string) {
		for _, l := range started {
			got = append(got, [3]string{l.PermissionMode, l.CodexSandbox, l.CodexApprovals})
		}
		return got
	}
	if got, want := modes(claudeCode.started), [][3]string{{"acceptEdits"}, {"auto"}, {"acceptEdits"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Claude Code was asked for %q, want %q", got, want)
	}
	if got, want := modes(codex.started), [][3]string{{"", "read-only", "ask"}, {"", "workspace-write", "never"}, {"", "", "auto-review"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Codex was asked for %q, want %q", got, want)
	}
	if got, want := modes(openCode.started), [][3]string{{}}; !reflect.DeepEqual(got, want) {
		t.Errorf("OpenCode was asked for %q, want nothing of permissions", got)
	}
}

// A profile's permission mode, sandbox and approvals reach the request its
// engine starts with, and none of them another engine's.
func TestAProfileStartsWithItsEnginesPermissions(t *testing.T) {
	p := kb.Profile{PermissionMode: "acceptEdits", CodexSandbox: "workspace-write", CodexApprovals: "never"}
	for engine, want := range map[string][3]string{
		kb.EngineClaude:   {"acceptEdits", "", ""},
		"":                {"acceptEdits", "", ""},
		kb.EngineLocal:    {"acceptEdits", "", ""},
		kb.EngineCodex:    {"", "workspace-write", "never"},
		kb.EngineOpenCode: {"", "", ""},
	} {
		p.Engine = engine
		in := ProfileRequest(p, "/run/dir", "", "", "go")
		if got := [3]string{in.PermissionMode, in.CodexSandbox, in.CodexApprovals}; got != want {
			t.Errorf("a %q profile asks for %q, want %q", engine, got, want)
		}
	}
}

func TestTheFirstMessageOfASessionStartedHereIsHeardThroughTheServerItsStarterServes(t *testing.T) {
	dir := t.TempDir()
	l := &reporter{job: "j1"}
	s, h, _ := newStarter(t, map[string]Launcher{"claude": l}, "")
	h.Rostered("claude")
	srv := httptest.NewServer(Handler(s, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil, nil, nil, nil, nil, nil, Page(nil, "")))
	t.Cleanup(srv.Close)
	told := func(body string) {
		t.Helper()
		res, err := srv.Client().Post(srv.URL+"/api/bridge/event", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			t.Fatalf("event %s = %d", body, res.StatusCode)
		}
	}

	if id, job, err := s.Start(context.Background(), StartRequest{Dir: dir, Prompt: "do it", Message: "m1"}); err != nil || id != "" || job != "j1" {
		t.Fatalf("Start = %q, %q, %v", id, job, err)
	}
	h.SetRoster("claude", []hub.Session{{ID: "s1", Agent: "claude", Cwd: dir, Job: "j1", Kind: "background"}})
	told(`{"sessionId":"s1","type":"turn.start","text":"do it","turnId":"t1"}`)
	told(`{"sessionId":"s1","type":"turn.complete","text":"done","turnId":"t1","reason":"answer"}`)
	ends := h.Ends("s1")
	if len(ends) != 1 || !slices.Equal(ends[0].Replies, []string{"m1"}) {
		t.Errorf("the session's first turn ended as %+v, want it naming the first message", ends)
	}
}

func TestAStarterReturnsTheJobClaudeCodeNamesBeforeItListsTheSession(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"agents --json\" ]; then echo '[]'; exit 0; fi\necho 'backgrounded · 3e14f875'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s, _, _ := newStarter(t, map[string]Launcher{"claude": &claude.Adapter{Bin: bin}}, "")
	if id, job, err := s.Start(context.Background(), StartRequest{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "" || job != "3e14f875" {
		t.Errorf("Start = %q, %q, %v; want no id and the job Claude Code named", id, job, err)
	}
}

func TestAProfileIsStartedAsTheNewSessionDialogStartsIt(t *testing.T) {
	temperature := 0.4
	everything := kb.Profile{ID: "p1", Name: "Everything", Default: true, Dir: "/profile/dir", Effort: "profile-effort", Role: "r1", Terminal: true,
		Model: "opus", EffortLevel: "high", Thinking: false, Temperature: &temperature,
		OpenCodeAgent: "review", OpenCodeModel: "provider/model", OpenCodeVariant: "max",
		CodexModel: "gpt-5", CodexEffort: "xhigh"}
	on := func(engine string, edit func(*kb.Profile)) kb.Profile {
		p := everything
		p.Engine = engine
		if edit != nil {
			edit(&p)
		}
		return p
	}
	asked := func(edit func(*StartRequest)) StartRequest {
		in := StartRequest{Dir: "/run/dir", Name: "Loop · Reviewer", Prompt: "review it", Effort: "run-effort", Role: "r1"}
		edit(&in)
		return in
	}
	for _, c := range []struct {
		name    string
		profile kb.Profile
		want    StartRequest
	}{
		{"Claude Code", on(kb.EngineClaude, nil), asked(func(in *StartRequest) { in.Model, in.EffortLevel = "opus", "high" })},
		{"no engine", on("", nil), asked(func(in *StartRequest) { in.Model, in.EffortLevel = "opus", "high" })},
		{"Claude Code with no model", on(kb.EngineClaude, func(p *kb.Profile) { p.Model = "" }), asked(func(in *StartRequest) { in.EffortLevel = "high" })},
		{"Claude Code with no effort level", on(kb.EngineClaude, func(p *kb.Profile) { p.EffortLevel = "" }), asked(func(in *StartRequest) { in.Model = "opus" })},
		{"no role", on(kb.EngineClaude, func(p *kb.Profile) { p.Role = "" }), asked(func(in *StartRequest) { in.Model, in.EffortLevel, in.Role = "opus", "high", "" })},
		{"OpenCode", on(kb.EngineOpenCode, nil), asked(func(in *StartRequest) {
			in.Agent, in.AgentName, in.Model, in.Variant = "opencode", "review", "provider/model", "max"
		})},
		{"OpenCode with no agent", on(kb.EngineOpenCode, func(p *kb.Profile) { p.OpenCodeAgent = "" }), asked(func(in *StartRequest) {
			in.Agent, in.Model, in.Variant = "opencode", "provider/model", "max"
		})},
		{"OpenCode with no model", on(kb.EngineOpenCode, func(p *kb.Profile) { p.OpenCodeModel = "" }), asked(func(in *StartRequest) {
			in.Agent, in.AgentName, in.Variant = "opencode", "review", "max"
		})},
		{"OpenCode with no variant", on(kb.EngineOpenCode, func(p *kb.Profile) { p.OpenCodeVariant = "" }), asked(func(in *StartRequest) {
			in.Agent, in.AgentName, in.Model = "opencode", "review", "provider/model"
		})},
		{"Codex", on(kb.EngineCodex, nil), asked(func(in *StartRequest) { in.Agent, in.Model, in.Variant = "codex", "gpt-5", "xhigh" })},
		{"Codex with no model", on(kb.EngineCodex, func(p *kb.Profile) { p.CodexModel = "" }), asked(func(in *StartRequest) { in.Agent, in.Variant = "codex", "xhigh" })},
		{"Codex with no effort", on(kb.EngineCodex, func(p *kb.Profile) { p.CodexEffort = "" }), asked(func(in *StartRequest) { in.Agent, in.Model = "codex", "gpt-5" })},
		{"the local model", on(kb.EngineLocal, nil), asked(func(in *StartRequest) { in.Local = &LocalStart{Thinking: false, Temperature: &temperature} })},
		{"the local model thinking at its own temperature", on(kb.EngineLocal, func(p *kb.Profile) { p.Thinking, p.Temperature = true, nil }), asked(func(in *StartRequest) {
			in.Local = &LocalStart{Thinking: true}
		})},
	} {
		if got := ProfileRequest(c.profile, "/run/dir", "run-effort", "Loop · Reviewer", "review it"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v (local %+v), want %+v (local %+v)", c.name, got, got.Local, c.want, c.want.Local)
		}
	}
}

func TestWhatKeepsARunsSessionsFromStarting(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	profile := func(engine string) kb.Profile { return kb.Profile{ID: engine, Name: engine, Engine: engine} }
	claudeCode, openCode, codex, local := profile(kb.EngineClaude), profile(kb.EngineOpenCode), profile(kb.EngineCodex), profile(kb.EngineLocal)
	all := []kb.Profile{claudeCode, openCode, codex, local}
	telling := hub.Plugin{Installed: true, Enabled: true, Version: "0.1.8"}
	running := hub.Plugin{Installed: true, Enabled: true, Running: true}
	type setup struct {
		dir          string
		profiles     []kb.Profile
		startRuntime bool
		launchers    []string
		claude       hub.Plugin
		codex        hub.Plugin
		model        string
	}
	ready := setup{dir: dir, profiles: all, launchers: []string{"claude", "opencode", "codex"}, claude: telling, codex: running, model: "qwen/qwen3"}
	with := func(edit func(*setup)) setup {
		s := ready
		edit(&s)
		return s
	}
	for _, c := range []struct {
		name  string
		setup setup
		want  []string
	}{
		{"nothing", ready, nil},
		{"a relative directory", with(func(s *setup) { s.dir = "dev/project" }), []string{"The directory must be an absolute path, or start with ~."}},
		{"a missing directory", with(func(s *setup) { s.dir = filepath.Join(dir, "gone") }), []string{filepath.Join(dir, "gone") + " is not a directory."}},
		{"a file", with(func(s *setup) { s.dir = file }), []string{file + " is not a directory."}},
		{"no launcher", with(func(s *setup) { s.launchers = []string{"claude", "opencode"} }), []string{"Slorp cannot start Codex sessions."}},
		{"no local model", with(func(s *setup) { s.model = "" }), []string{"No local model is in use."}},
		{"no Claude Code plugin", with(func(s *setup) { s.claude = hub.Plugin{} }), []string{"Claude Code does not have the Slorp plugin, which tells Slorp how each turn ends."}},
		{"the plugin turned off", with(func(s *setup) { s.claude.Enabled = false }), []string{"Claude Code's Slorp plugin is turned off."}},
		{"an old plugin", with(func(s *setup) { s.claude.Version = "0.1.7" }), []string{"Claude Code's Slorp plugin is too old to tell Slorp how each turn ends. Update it."}},
		{"a plugin that gives no version", with(func(s *setup) { s.claude.Version = "" }), []string{"Claude Code's Slorp plugin is too old to tell Slorp how each turn ends. Update it."}},
		{"an old plugin, on the local model alone", with(func(s *setup) { s.claude.Version, s.profiles = "0.1.7", []kb.Profile{local} }), []string{"Claude Code's Slorp plugin is too old to tell Slorp how each turn ends. Update it."}},
		{"Codex turned off", with(func(s *setup) { s.codex = hub.Plugin{Installed: true} }), []string{"Codex is turned off."}},
		{"Codex not running", with(func(s *setup) { s.codex.Running = false }), []string{"Codex is not running. Choose to start its app server, or open Codex in a terminal first."}},
		{"Codex not running, and consent to start it", with(func(s *setup) { s.codex.Running, s.startRuntime = false, true }), nil},
		{"OpenCode alone, with no plugin of its own", with(func(s *setup) {
			s.profiles, s.claude, s.codex, s.model = []kb.Profile{openCode}, hub.Plugin{}, hub.Plugin{}, ""
		}), nil},
		{"everything", setup{dir: file, profiles: all, launchers: []string{"claude", "opencode", "codex"}, codex: hub.Plugin{Installed: true, Enabled: true}}, []string{
			file + " is not a directory.",
			"Claude Code does not have the Slorp plugin, which tells Slorp how each turn ends.",
			"Codex is not running. Choose to start its app server, or open Codex in a terminal first.",
			"No local model is in use.",
		}},
	} {
		launchers := map[string]Launcher{}
		for _, agent := range c.setup.launchers {
			launchers[agent] = &reporter{}
		}
		s, h, _ := newStarter(t, launchers, "")
		h.SetPlugin("claude", c.setup.claude)
		h.SetPlugin("codex", c.setup.codex)
		h.SetSummarizer(hub.Summarizer{Model: c.setup.model})
		if got := s.Ready(c.setup.dir, c.setup.profiles, c.setup.startRuntime); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// GET /api/sessions says which agents' sessions this service starts with a
// permission mode or a sandbox and approvals, and whether a run can begin
// from a session, so a page newer than the service asks for neither when the
// service would ignore it.
func TestTheStateSaysWhatPermissionsAndRunsThisServiceTakes(t *testing.T) {
	state := func(t *testing.T, handler http.Handler) (map[string]map[string]bool, json.RawMessage) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/api/sessions", nil))
		var out struct {
			Capabilities map[string]map[string]bool `json:"capabilities"`
			RunsFrom     json.RawMessage            `json:"runsFrom"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("state = %d %s", w.Code, w.Body.String())
		}
		return out.Capabilities, out.RunsFrom
	}
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	handler := New(h, k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil,
		map[string]Launcher{"claude": &launcher{}, "codex": &codexLauncher{h: h}, "opencode": &launcher{}}, nil, nil, nil, nil, nil, Page(nil, ""))
	capabilities, runsFrom := state(t, handler)
	for agent, want := range map[string]bool{"claude": true, "codex": true, "opencode": false} {
		if got, said := capabilities[agent]["permissions"]; !said || got != want {
			t.Errorf("%s permissions = %v (said %v), want %v", agent, got, said, want)
		}
	}
	if string(runsFrom) != "false" {
		t.Errorf("runsFrom = %s with no runs, want false", runsFrom)
	}

	f := newRunFixture(t)
	capabilities, runsFrom = state(t, f.handler)
	if string(runsFrom) != "true" {
		t.Errorf("runsFrom = %s with runs, want true", runsFrom)
	}
	if got, said := capabilities["opencode"]["permissions"]; !said || got {
		t.Errorf("opencode permissions with runs = %v (said %v), want false", got, said)
	}
}
