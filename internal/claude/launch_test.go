package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/testdb"
)

// fakeClaude writes a stand-in for the claude command that appends each
// call's working directory and arguments to a log, answers `agents --json`
// with the file "roster" beside it, which starts as roster, or with the file
// "stopped" when asked for the stopped sessions too, and otherwise runs body.
func fakeClaude(t *testing.T, roster, body string) (bin string, calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "claude"), filepath.Join(dir, "calls")
	script := "#!/bin/sh\nif [ \"$1 $2 $3\" = \"agents --json --all\" ]; then cat " + filepath.Join(dir, "stopped") + " 2>/dev/null || echo '[]'; exit 0; fi\n" +
		"if [ \"$1 $2\" = \"agents --json\" ]; then cat " + filepath.Join(dir, "roster") + "; exit 0; fi\n" +
		"{ printf '%s' \"$PWD\"; for a in \"$@\"; do printf '|%s' \"$a\"; done; echo; } >> " + log + "\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roster"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	return bin, func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// workDir returns a directory as a command run in it names it.
func workDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStartRunsClaudeInTheBackground(t *testing.T) {
	work := workDir(t)
	roster := `[{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]`
	said := "echo 'note: something first'; echo 'backgrounded · 3e14f875 · probe (idle — send a prompt to start)'; echo '  claude agents   list sessions'"
	bin, calls := fakeClaude(t, roster, said)
	a := &Adapter{Bin: bin}

	id, err := a.Start(context.Background(), hub.Launch{Dir: work, Name: "probe", Prompt: "--version is a flag"})
	if err != nil || id != "3e14f875-full" {
		t.Fatalf("Start = %q, %v; want the roster's session id for the job it printed", id, err)
	}
	if got, want := calls(), work+"|--bg|--name|probe|--|--version is a flag"; len(got) != 1 || got[0] != want {
		t.Errorf("ran %q, want %q", got, want)
	}
	select {
	case <-a.woken():
	default:
		t.Error("starting a session did not ask for the roster to be read again")
	}

	a.Plugin = "/plugins/slorp"
	if _, err := a.Start(context.Background(), hub.Launch{Dir: work, Prompt: "go"}); err != nil {
		t.Fatal(err)
	}
	if got, want := calls()[1], work+"|--bg|--plugin-dir|/plugins/slorp|--|go"; got != want {
		t.Errorf("ran %q, want %q: no name given, and the plugin loaded", got, want)
	}
}

func TestStartOnAChosenModel(t *testing.T) {
	work := workDir(t)
	bin, calls := fakeClaude(t, `[]`, "echo 'backgrounded · 3e14f875'")
	old := listedWait
	listedWait = 0
	t.Cleanup(func() { listedWait = old })
	a := &Adapter{Bin: bin, Plugin: "/plugins/slorp"}

	if _, err := a.Start(context.Background(), hub.Launch{Dir: work, Model: "opus", Effort: "high", Prompt: "go"}); err != nil {
		t.Fatal(err)
	}
	if got, want := calls()[0], work+"|--bg|--model|opus|--effort|high|--plugin-dir|/plugins/slorp|--|go"; got != want {
		t.Errorf("ran %q, want %q", got, want)
	}

	local := hub.Launch{Dir: work, Model: "qwen/qwen3", Prompt: "go", Local: &hub.LocalModel{URL: "http://127.0.0.1:4747/api/local/think/0.2", Thinking: true}}
	if _, err := a.Start(context.Background(), local); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(calls()[1], "|")
	if len(args) != 10 || strings.Join(args[1:5], "|") != "--bg|--model|qwen/qwen3|--settings" {
		t.Fatalf("ran %q, want the local model named and settings passed", args)
	}
	var settings struct {
		Thinking bool              `json:"alwaysThinkingEnabled"`
		Env      map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(args[5]), &settings); err != nil {
		t.Fatalf("settings %q: %v", args[5], err)
	}
	if !settings.Thinking || settings.Env["ANTHROPIC_BASE_URL"] != local.Local.URL || settings.Env["ANTHROPIC_AUTH_TOKEN"] == "" {
		t.Errorf("settings = %+v, want thinking on and the session sent to the local server", settings)
	}
	for _, alias := range []string{"HAIKU", "SONNET", "OPUS"} {
		if got := settings.Env["ANTHROPIC_DEFAULT_"+alias+"_MODEL"]; got != "qwen/qwen3" {
			t.Errorf("%s model = %q, want every model Claude Code asks for to be the local one", alias, got)
		}
	}
}

func TestStartInAPermissionMode(t *testing.T) {
	work := workDir(t)
	bin, calls := fakeClaude(t, `[]`, "echo 'backgrounded · 3e14f875'")
	old := listedWait
	listedWait = 0
	t.Cleanup(func() { listedWait = old })
	a := &Adapter{Bin: bin, Plugin: "/plugins/slorp"}

	for _, bad := range []hub.Launch{
		{PermissionMode: "bypassPermissions"}, {PermissionMode: "dontAsk"}, {PermissionMode: "default"}, {PermissionMode: "plan"},
		{PermissionMode: "acceptEdits --dangerously-skip-permissions"},
		{PermissionMode: "auto", Local: &hub.LocalModel{URL: "http://127.0.0.1:4747/api/local/plain/auto"}},
		{CodexSandbox: "workspace-write"}, {CodexApprovals: "never"},
	} {
		bad.Dir, bad.Prompt = work, "go"
		if _, err := a.Start(context.Background(), bad); !errors.Is(err, hub.ErrLaunchInvalid) {
			t.Errorf("Start(%+v) = %v, want it refused as an invalid choice", bad, err)
		}
	}
	if got := calls(); len(got) != 1 || got[0] != "" {
		t.Fatalf("refused starts ran Claude Code: %q", got)
	}

	for _, mode := range []string{"acceptEdits", "auto"} {
		if _, err := a.Start(context.Background(), hub.Launch{Dir: work, Model: "opus", PermissionMode: mode, Prompt: "go"}); err != nil {
			t.Fatal(err)
		}
	}
	local := hub.Launch{Dir: work, Model: "qwen/qwen3", PermissionMode: "acceptEdits", Prompt: "go", Local: &hub.LocalModel{URL: "http://127.0.0.1:4747/api/local/plain/auto"}}
	if _, err := a.Start(context.Background(), local); err != nil {
		t.Fatal(err)
	}
	got := calls()
	for i, want := range []string{
		work + "|--bg|--permission-mode|acceptEdits|--model|opus|--plugin-dir|/plugins/slorp|--|go",
		work + "|--bg|--permission-mode|auto|--model|opus|--plugin-dir|/plugins/slorp|--|go",
	} {
		if got[i] != want {
			t.Errorf("ran %q, want %q", got[i], want)
		}
	}
	if !strings.HasPrefix(got[2], work+"|--bg|--permission-mode|acceptEdits|--model|qwen/qwen3|--settings|") {
		t.Errorf("ran %q, want the local model accepting edits", got[2])
	}
}

func TestStartWaitsForTheRosterToNameTheSession(t *testing.T) {
	// The roster lists the job with no session id at first, and gives it one
	// a moment after the command has returned.
	body := `r="$(dirname "$0")/roster"; echo '[{"id":"3e14f875"}]' > "$r"
( sleep 0.4; echo '[{"id":"3e14f875","sessionId":"3e14f875-full"}]' > "$r.next"; mv "$r.next" "$r" ) >/dev/null 2>&1 &
echo 'backgrounded · 3e14f875'`
	bin, _ := fakeClaude(t, `[]`, body)
	if id, err := (&Adapter{Bin: bin}).Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "3e14f875-full" {
		t.Errorf("Start = %q, %v; want it to wait for the roster to give the job a session id", id, err)
	}
}

func TestStartReportsTheJobBeforeTheRosterNamesIt(t *testing.T) {
	old := listedWait
	listedWait = 50 * time.Millisecond
	t.Cleanup(func() { listedWait = old })

	var reports []string
	ctx := hub.WithLaunchJob(context.Background(), func(id, job string) { reports = append(reports, id+"|"+job) })
	bin, _ := fakeClaude(t, `[]`, "echo 'backgrounded · 3e14f875'")
	if id, err := (&Adapter{Bin: bin}).Start(ctx, hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "" {
		t.Fatalf("Start = %q, %v", id, err)
	}
	if len(reports) != 1 || reports[0] != "|3e14f875" {
		t.Errorf("reported %q, want the job once with no id, though the roster never named it", reports)
	}

	reports = nil
	bin, _ = fakeClaude(t, `[]`, "echo 'started somehow'")
	if _, err := (&Adapter{Bin: bin}).Start(ctx, hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 0 {
		t.Errorf("reported %q when Claude Code named no job", reports)
	}
}

func TestStartWithoutAnIDStillSucceeds(t *testing.T) {
	old := listedWait
	listedWait = 50 * time.Millisecond
	t.Cleanup(func() { listedWait = old })

	bin, _ := fakeClaude(t, `[]`, "echo 'started somehow'")
	if id, err := (&Adapter{Bin: bin}).Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "" {
		t.Errorf("Start = %q, %v; want no id and no error when claude names no job", id, err)
	}

	bin, _ = fakeClaude(t, `[{"id":"other","sessionId":"other-full"},{"id":"3e14f875"}]`, "echo 'backgrounded · 3e14f875'")
	if id, err := (&Adapter{Bin: bin}).Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "" {
		t.Errorf("Start = %q, %v; want no id and no error when the roster never gives the job a session id", id, err)
	}
}

func TestStartReportsWhatClaudeSaidWentWrong(t *testing.T) {
	bin, _ := fakeClaude(t, `[]`, "echo 'not logged in' >&2; exit 1")
	a := &Adapter{Bin: bin}
	if _, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err == nil || err.Error() != "not logged in" {
		t.Errorf("Start error = %v, want what claude wrote", err)
	}
	if _, err := a.Start(context.Background(), hub.Launch{Dir: filepath.Join(t.TempDir(), "gone"), Prompt: "go"}); err == nil {
		t.Error("starting in a directory that does not exist reported success")
	}
	a.Bin = filepath.Join(t.TempDir(), "missing")
	if _, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err == nil {
		t.Error("a claude command that cannot run reported success")
	}
}

func TestResumeAndStop(t *testing.T) {
	work := workDir(t)
	bin, calls := fakeClaude(t, `[{"id":"3e14f875","sessionId":"sid"}]`, "echo 'backgrounded · 3e14f875'")
	a := &Adapter{Bin: bin, Plugin: "/plugins/slorp"}

	if err := a.Resume(context.Background(), "sid", work, ""); err != nil {
		t.Fatal(err)
	}
	// Once it has run in the background it keeps its own options.
	stopped := `[{"id":"3e14f875","kind":"background","sessionId":"sid","state":"done"}]`
	if err := os.WriteFile(filepath.Join(filepath.Dir(bin), "stopped"), []byte(stopped), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Resume(context.Background(), "sid", work, "carry on"); err != nil {
		t.Fatal(err)
	}
	<-a.woken()
	if err := a.Stop(context.Background(), "3e14f875"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.woken():
	default:
		t.Error("stopping a session did not ask for the roster to be read again")
	}
	got := calls()
	want := []string{
		work + "|--bg|--resume|sid|--plugin-dir|/plugins/slorp",
		work + "|--bg|--resume|sid|--|carry on",
		"|stop|3e14f875",
	}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || !strings.HasSuffix(got[2], want[2]) {
		t.Errorf("ran %q, want %q", got, want)
	}

	bin, _ = fakeClaude(t, `[]`, "echo \"No session matching '$2'.\"; exit 1")
	if err := (&Adapter{Bin: bin}).Stop(context.Background(), "nope"); err == nil || err.Error() != "No session matching 'nope'." {
		t.Errorf("Stop error = %v, want what claude printed", err)
	}
}

func TestBackgrounded(t *testing.T) {
	for out, want := range map[string]string{
		"backgrounded · 32a47c47 · slorp-probe-1\n  claude agents\n":             "32a47c47",
		"backgrounded · e9aeb669\n":                                              "e9aeb669",
		"note: woke session 3e14f875.\nbackgrounded · 3e14f875 · p (idle — x)\n": "3e14f875",
		"note: session 32a47c47 is already running\n":                            "",
		"": "",
	} {
		if got := backgrounded(out); got != want {
			t.Errorf("backgrounded(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestASessionStartedIsListedOnlyOnceItsJobIsReported(t *testing.T) {
	old := listedWait
	listedWait = 50 * time.Millisecond
	t.Cleanup(func() { listedWait = old })
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	body := `echo '[{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]' > "$(dirname "$0")/roster"
sleep 0.5
echo 'backgrounded · 3e14f875'`
	bin, _ := fakeClaude(t, `[]`, body)
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	listed := func() bool {
		return slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == "3e14f875-full" })
	}
	ctx, stop := context.WithCancel(context.Background())
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		for ctx.Err() == nil {
			a.poll(ctx)
			time.Sleep(20 * time.Millisecond)
		}
	}()
	var early bool
	launch := hub.WithLaunchJob(context.Background(), func(_, job string) {
		time.Sleep(100 * time.Millisecond)
		early = listed()
	})
	if _, err := a.Start(launch, hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil {
		t.Fatal(err)
	}
	stop()
	<-polled
	if early {
		t.Error("the session was listed before its job was reported")
	}
}

// waitFor waits for the file path to exist.
func waitFor(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
	}
}

func TestAPollThatWaitedBehindALaunchHandsOverWhatIsNewest(t *testing.T) {
	old := listedWait
	listedWait = 50 * time.Millisecond
	t.Cleanup(func() { listedWait = old })
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	// The roster marks each reading of it; a launch lists its session, marks
	// that it has begun, and finishes once told to go.
	roster := `[{"id":"aaa00000","cwd":"/w/a","kind":"interactive","startedAt":1700000000000,"status":"busy","sessionId":"aaa"}]`
	both := `[{"id":"aaa00000","cwd":"/w/a","kind":"interactive","startedAt":1700000000000,"status":"busy","sessionId":"aaa"},{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]`
	script := "#!/bin/sh\nd=\"$(dirname \"$0\")\"\n" +
		"if [ \"$1 $2\" = \"agents --json\" ]; then cat \"$d/roster\"; touch \"$d/listed\"; exit 0; fi\n" +
		"echo '" + both + "' > \"$d/roster\"; touch \"$d/started\"; while [ ! -e \"$d/go\" ]; do sleep 0.01; done; echo 'backgrounded · 3e14f875'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roster"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(dir, ".claude", "projects", "-w-a")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(project, "aaa.jsonl")
	appendTo(t, transcript, line(t, user("go"))+line(t, assistant(text("old answer"))))
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	a := &Adapter{Hub: h, Bin: bin, Home: dir, tails: map[string]*tail{}}
	if err := a.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	reply := func() string {
		for _, s := range h.Sessions() {
			if s.ID == "aaa" {
				return s.LastReply
			}
		}
		return ""
	}
	if got := reply(); got != "old answer" {
		t.Fatalf("reply = %q before the launch", got)
	}

	launched := make(chan struct{})
	go func() {
		defer close(launched)
		a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	waitFor(t, filepath.Join(dir, "started"))
	os.Remove(filepath.Join(dir, "listed"))
	polled := make(chan error, 1)
	go func() { polled <- a.poll(context.Background()) }()
	waitFor(t, filepath.Join(dir, "listed"))
	time.Sleep(100 * time.Millisecond)

	// The turn ends while the poll waits: Claude Code writes the answer to
	// the transcript, and then the plugin tells the hub of it.
	appendTo(t, transcript, line(t, user("again"))+line(t, assistant(text("new answer"))))
	h.Apply(Agent, "aaa", func(s *hub.Session) {
		s.LastReply = "new answer"
		s.End(hub.Ended{Turn: "t2", Answer: "new answer", Outcome: hub.EndAnswered, At: time.Now()})
	})
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := <-polled; err != nil {
		t.Fatal(err)
	}
	if got := reply(); got != "new answer" {
		t.Errorf("reply = %q after the poll, want the newer one the hub already had", got)
	}
	if !slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == "3e14f875-full" }) {
		t.Error("the poll that waited handed over no roster: the session launched meanwhile is not listed")
	}
}

func TestALaunchHoldsTheRosterBackOnlyUntilItsJobIsKnown(t *testing.T) {
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	// Claude Code names the job, starts a process that holds its output
	// open, and is a while yet exiting itself.
	body := `echo '[{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]' > "$(dirname "$0")/roster"
sleep 0.3
echo 'backgrounded · 3e14f875'
sleep 3 &
sleep 1.5`
	bin, _ := fakeClaude(t, `[]`, body)
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	ctx, stop := context.WithCancel(context.Background())
	began := time.Now()
	listed := make(chan time.Duration, 1)
	go func() {
		for ctx.Err() == nil {
			a.poll(ctx)
			if slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == "3e14f875-full" }) {
				listed <- time.Since(began)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "3e14f875-full" {
		t.Fatalf("Start = %q, %v", id, err)
	}
	var after time.Duration
	select {
	case after = <-listed:
	case <-time.After(5 * time.Second):
	}
	stop()
	if after == 0 || after > 1200*time.Millisecond {
		t.Errorf("the session was listed %v after a launch began that named its job at 0.3 s, want the roster held back only until then", after)
	}
}

func TestCommandsDoNotWaitForWhatTheyLeaveRunning(t *testing.T) {
	bin, _ := fakeClaude(t, `[]`, "sleep 2 &\nexit 0")
	began := time.Now()
	if err := (&Adapter{Bin: bin}).Stop(context.Background(), "3e14f875"); err != nil {
		t.Errorf("Stop = %v, want success", err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("Stop took %v, want it not to wait for what the command left running", took)
	}

	bin, _ = fakeClaude(t, `[{"id":"3e14f875","sessionId":"3e14f875-full"}]`, "echo 'backgrounded · 3e14f875'\nsleep 2 &")
	began = time.Now()
	if id, err := (&Adapter{Bin: bin}).Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "3e14f875-full" {
		t.Errorf("Start = %q, %v; want the session it started", id, err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("Start took %v, want it not to wait for what the command left running", took)
	}

	bin, _ = fakeClaude(t, `[]`, "sleep 2 &\necho 'not logged in' >&2; exit 1")
	began = time.Now()
	if _, err := (&Adapter{Bin: bin}).Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err == nil || err.Error() != "not logged in" {
		t.Errorf("Start error = %v, want what claude wrote", err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("a failed Start took %v, want it not to wait for what the command left running", took)
	}
}

func TestALaunchHoldsTheRosterBackForAtMostALimit(t *testing.T) {
	old := gateLimit
	gateLimit = 200 * time.Millisecond
	t.Cleanup(func() { gateLimit = old })
	oldWait := listedWait
	listedWait = 0
	t.Cleanup(func() { listedWait = oldWait })
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	// Claude Code is slow to name its job, and another session opens.
	body := `echo '[{"id":"other","kind":"background","sessionId":"other-full","state":"working"}]' > "$(dirname "$0")/roster"
sleep 1.5
echo 'backgrounded · 3e14f875'`
	bin, _ := fakeClaude(t, `[]`, body)
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	launched := make(chan struct{})
	go func() {
		defer close(launched)
		a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	time.Sleep(100 * time.Millisecond)
	began := time.Now()
	if err := a.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("a poll waited %v behind a launch, want no longer than the limit", took)
	}
	if !slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == "other-full" }) {
		t.Error("the poll did not hand over the roster")
	}
	<-launched
}
