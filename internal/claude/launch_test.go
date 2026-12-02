package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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

// loaded bounds a wait for what a fixture lets happen at once, with room for
// a machine under load; it is less than launchTimeout, by which a command
// that was never let go would end anyway.
const loaded = 10 * time.Second

// waitFor waits for the file path to exist.
func waitFor(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(loaded); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
	}
}

// closed reports whether done closes within loaded.
func closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-time.After(loaded):
		return false
	}
}

// untilGo is a fixture's shell line that waits, for at most 30 s, for the
// file "go" beside the fixture, or for the fixture to be gone.
const untilGo = `d="$(dirname "$0")"; i=0; while [ -d "$d" ] && [ ! -e "$d/go" ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done`

// letGo returns what lets go a fixture in dir waiting untilGo, and lets it go
// when the test ends.
func letGo(t *testing.T, dir string) func() {
	release := func() { os.WriteFile(filepath.Join(dir, "go"), nil, 0o600) }
	t.Cleanup(release)
	return release
}

// listing returns a fixture's shell line that has the roster beside it list
// rows, whole, as a reading of it never sees it half written.
func listing(rows string) string {
	return `d="$(dirname "$0")"; echo '` + rows + `' > "$d/roster.next" && mv "$d/roster.next" "$d/roster"`
}

func TestASessionStartedIsListedOnceItsJobIsKnown(t *testing.T) {
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	// Claude Code lists the session and names its job, and does not exit
	// until let go.
	body := listing(`[{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]`) +
		"\necho 'backgrounded · 3e14f875'\n" + untilGo
	bin, _ := fakeClaude(t, `[]`, body)
	release := letGo(t, filepath.Dir(bin))
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	ctx, stop := context.WithCancel(context.Background())
	listed := make(chan struct{})
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		for ctx.Err() == nil {
			a.poll(ctx)
			if slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == "3e14f875-full" }) {
				close(listed)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	var id string
	var err error
	launched := make(chan struct{})
	go func() {
		defer close(launched)
		id, err = a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	if !closed(listed) {
		t.Errorf("the session was not listed within %v of a launch naming its job while still running", loaded)
	}
	release()
	stop()
	<-polled
	<-launched
	if err != nil || id != "3e14f875-full" {
		t.Errorf("Start = %q, %v", id, err)
	}
}

func TestCommandsDoNotWaitForWhatTheyLeaveRunning(t *testing.T) {
	// Each command leaves behind a process holding its output open until
	// the test ends.
	leaving := func(roster, then string) *Adapter {
		bin, _ := fakeClaude(t, roster, "( "+untilGo+" ) &\n"+then)
		letGo(t, filepath.Dir(bin))
		return &Adapter{Bin: bin}
	}
	within := func(what string, do func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			do()
		}()
		if !closed(done) {
			t.Errorf("%s did not return within %v while what it left running went on", what, loaded)
		}
	}

	a := leaving(`[]`, "exit 0")
	within("Stop", func() {
		if err := a.Stop(context.Background(), "3e14f875"); err != nil {
			t.Errorf("Stop = %v, want success", err)
		}
	})
	a = leaving(`[{"id":"3e14f875","sessionId":"3e14f875-full"}]`, "echo 'backgrounded · 3e14f875'")
	within("Start", func() {
		if id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "3e14f875-full" {
			t.Errorf("Start = %q, %v; want the session it started", id, err)
		}
	})
	a = leaving(`[]`, "echo 'not logged in' >&2; exit 1")
	within("a failed Start", func() {
		if _, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err == nil || err.Error() != "not logged in" {
			t.Errorf("Start error = %v, want what claude wrote", err)
		}
	})
}

func TestAPollDoesNotWaitForWhatTheRosterLeavesRunning(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	letGo(t, dir)
	script := "#!/bin/sh\n[ \"$1 $2\" = \"agents --json\" ] || exit 2\n( " + untilGo + " ) &\n" +
		`echo '[{"id":"aaa00000","kind":"interactive","status":"idle","sessionId":"aaa"}]'` + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = a.poll(context.Background())
	}()
	if !closed(done) {
		t.Fatalf("a poll did not return within %v while what the roster left running went on", loaded)
	}
	if err != nil || len(h.Sessions()) != 1 {
		t.Errorf("poll = %v with %d sessions, want the one the roster listed", err, len(h.Sessions()))
	}
}

func listedIn(h *hub.Hub, id string) bool {
	return slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == id })
}

// pollNow polls once, failing the test when the poll errs or does not
// return within loaded.
func pollNow(t *testing.T, a *Adapter) {
	t.Helper()
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		err = a.poll(context.Background())
	}()
	if !closed(done) {
		t.Fatalf("a poll did not return within %v", loaded)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestASessionStartedIsHeldOutUntilItsLaunchIsIdentified(t *testing.T) {
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	before := `{"id":"aaa00000","kind":"interactive","status":"idle","sessionId":"aaa"}`
	mine := `{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}`
	// Claude Code lists the session it starts at once, and names its job
	// only when let go.
	body := listing("["+before+","+mine+"]") + "\ntouch \"$d/started\"\n" + untilGo + "\necho 'backgrounded · 3e14f875'"
	bin, _ := fakeClaude(t, "["+before+"]", body)
	dir := filepath.Dir(bin)
	release := letGo(t, dir)
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	pollNow(t, a)

	var early bool
	launch := hub.WithLaunchJob(context.Background(), func(_, job string) { early = listedIn(h, "3e14f875-full") })
	var id string
	var err error
	launched := make(chan struct{})
	go func() {
		defer close(launched)
		id, err = a.Start(launch, hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	waitFor(t, filepath.Join(dir, "started"))
	pollNow(t, a)
	if listedIn(h, "3e14f875-full") {
		t.Error("the session was listed before its launch named its job")
	}
	if !listedIn(h, "aaa") {
		t.Error("a session listed before the launch began was held out")
	}
	release()
	<-launched
	if err != nil || id != "3e14f875-full" {
		t.Fatalf("Start = %q, %v", id, err)
	}
	if early {
		t.Error("the session was listed before its job was reported")
	}
	pollNow(t, a)
	if !listedIn(h, "3e14f875-full") {
		t.Error("the session is not listed once its launch is identified")
	}
}

func TestALaunchThatNamesNoJobHoldsSessionsOnlyUntilItExits(t *testing.T) {
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	other := `{"id":"x0000000","kind":"interactive","status":"idle","sessionId":"x-full"}`
	body := listing("["+other+"]") + "\ntouch \"$d/started\"\n" + untilGo + "\necho 'started somehow'"
	bin, _ := fakeClaude(t, `[]`, body)
	dir := filepath.Dir(bin)
	release := letGo(t, dir)
	old := listedWait
	listedWait = 0
	t.Cleanup(func() { listedWait = old })
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	pollNow(t, a)
	launched := make(chan struct{})
	go func() {
		defer close(launched)
		a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	waitFor(t, filepath.Join(dir, "started"))
	pollNow(t, a)
	if listedIn(h, "x-full") {
		t.Error("a session that opened during a launch was listed while the launch could still name it")
	}
	release()
	<-launched
	pollNow(t, a)
	if !listedIn(h, "x-full") {
		t.Error("the session is still held out after the launch ended naming no job")
	}
}

func TestASessionIsHeldOnlyByLaunchesThatBeganBeforeItWasListed(t *testing.T) {
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	before := `{"id":"aaa00000","kind":"interactive","status":"idle","sessionId":"aaa"}`
	one := `{"id":"11111111","kind":"background","sessionId":"one-full","state":"working"}`
	hand := `{"id":"hhh00000","kind":"interactive","status":"idle","sessionId":"hand"}`
	two := `{"id":"22222222","kind":"background","sessionId":"two-full","state":"working"}`
	// Each launch, told its name as its prompt, lists its session, marks
	// that it has begun, and names its job once let go.
	wait := `i=0; while [ -d "$d" ] && [ ! -e "$d/go-$3" ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done`
	body := `case "$3" in
one) ` + listing("["+before+","+one+"]") + ` ;;
two) ` + listing("["+before+","+one+","+hand+","+two+"]") + ` ;;
esac
touch "$d/started-$3"
` + wait + `
[ "$3" = one ] && echo 'backgrounded · 11111111' || echo 'backgrounded · 22222222'`
	bin, _ := fakeClaude(t, "["+before+"]", body)
	dir := filepath.Dir(bin)
	let := func(name string) func() {
		f := func() { os.WriteFile(filepath.Join(dir, "go-"+name), nil, 0o600) }
		t.Cleanup(f)
		return f
	}
	releaseOne, releaseTwo := let("one"), let("two")
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	start := func(name string) chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: name})
		}()
		waitFor(t, filepath.Join(dir, "started-"+name))
		return done
	}
	pollNow(t, a)

	launchedOne := start("one")
	// Someone opens a session by hand while the first launch is unnamed.
	if err := os.WriteFile(filepath.Join(dir, "roster.next"), []byte("["+before+","+one+","+hand+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "roster.next"), filepath.Join(dir, "roster")); err != nil {
		t.Fatal(err)
	}
	pollNow(t, a)
	if listedIn(h, "hand") || listedIn(h, "one-full") {
		t.Error("a session that opened during the first launch was listed while that launch could still name it")
	}

	launchedTwo := start("two")
	pollNow(t, a)
	releaseOne()
	<-launchedOne
	pollNow(t, a)
	if !listedIn(h, "one-full") || !listedIn(h, "hand") {
		t.Error("sessions listed before the second launch began are held out by it")
	}
	if listedIn(h, "two-full") {
		t.Error("the second launch's session was listed before that launch named its job")
	}
	releaseTwo()
	<-launchedTwo
	pollNow(t, a)
	if !listedIn(h, "two-full") {
		t.Error("the second launch's session is not listed once it is named")
	}
}

func TestALaunchThatNamesItsJobAndThenFailsSaysItsOutcomeIsUnknown(t *testing.T) {
	var reports []string
	ctx := hub.WithLaunchJob(context.Background(), func(id, job string) { reports = append(reports, id+"|"+job) })
	bin, _ := fakeClaude(t, `[{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]`,
		"echo 'backgrounded · 3e14f875'\necho 'could not attach' >&2; exit 1")
	a := &Adapter{Bin: bin}
	id, err := a.Start(ctx, hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	if !errors.Is(err, hub.ErrLifecycleUnknown) || !strings.Contains(err.Error(), "could not attach") || id != "3e14f875-full" {
		t.Errorf("Start = %q, %v; want the session it named, its outcome unknown, and what Claude Code said", id, err)
	}
	if len(reports) != 1 || reports[0] != "|3e14f875" {
		t.Errorf("reported %q, want the job once", reports)
	}
	if err := a.Resume(context.Background(), "3e14f875-full", t.TempDir(), "carry on"); !errors.Is(err, hub.ErrLifecycleUnknown) || !strings.Contains(err.Error(), "could not attach") {
		t.Errorf("Resume = %v, want its outcome unknown and what Claude Code said", err)
	}
}

// transcribed returns an adapter whose roster lists the session aaa, whose
// transcript is at the path returned, and a hub it has polled once.
func transcribed(t *testing.T, entries ...map[string]any) (a *Adapter, h *hub.Hub, transcript string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	script := "#!/bin/sh\n[ \"$1 $2\" = \"agents --json\" ] || exit 2\ncat \"$(dirname \"$0\")/roster\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rosterSays(t, bin, "busy")
	project := filepath.Join(dir, ".claude", "projects", "-w-a")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript = filepath.Join(project, "aaa.jsonl")
	for _, e := range entries {
		appendTo(t, transcript, line(t, e))
	}
	st := testdb.Open(t)
	h = hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	a = &Adapter{Hub: h, Bin: bin, Home: dir, tails: map[string]*tail{}}
	pollNow(t, a)
	return a, h, transcript
}

// rosterSays has the roster beside bin list the session aaa with status,
// and waiting for what, when given.
func rosterSays(t *testing.T, bin, status string, waitingFor ...string) {
	t.Helper()
	row := `[{"id":"aaa00000","cwd":"/w/a","kind":"interactive","startedAt":1700000000000,"status":"` + status + `","waitingFor":"` + strings.Join(waitingFor, "") + `","sessionId":"aaa"}]`
	dir := filepath.Dir(bin)
	if err := os.WriteFile(filepath.Join(dir, "roster.next"), []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "roster.next"), filepath.Join(dir, "roster")); err != nil {
		t.Fatal(err)
	}
}

// pausedPoll starts a poll of a that stops once it has read the transcript
// of the session at transcript, until the returned func is called, which
// waits for the poll to hand the roster over.
func pausedPoll(t *testing.T, a *Adapter, transcript string) (finish func()) {
	t.Helper()
	// A subagent's note that is a pipe stops the poll there until written.
	subs := filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents")
	if err := os.MkdirAll(subs, 0o700); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(subs, "agent-x.meta.json")
	if err := syscall.Mkfifo(note, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if f, err := os.OpenFile(note, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	var err error
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		err = a.poll(context.Background())
	}()
	var w *os.File
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		w, _ = os.OpenFile(note, os.O_WRONLY, 0)
	}()
	if !closed(opened) || w == nil {
		t.Fatal("the poll never read the subagent's note")
	}
	return func() {
		t.Helper()
		w.WriteString("{}")
		w.Close()
		if !closed(polled) {
			t.Fatal("the poll did not return once the note was written")
		}
		if err != nil {
			t.Fatal(err)
		}
		os.Remove(note)
	}
}

// exchange returns the session aaa's last prompt and reply as the hub has them.
func exchange(h *hub.Hub) string {
	for _, s := range h.Sessions() {
		if s.ID == "aaa" {
			return s.LastPrompt + " → " + s.LastReply
		}
	}
	return ""
}

func TestAPollDoesNotHandOverAReplyOlderThanTheBridgeGaveSinceItBegan(t *testing.T) {
	a, h, transcript := transcribed(t, user("go"), assistant(text("old answer")))
	if got := exchange(h); got != "go → old answer" {
		t.Fatalf("exchange = %q before the turn ends", got)
	}
	finish := pausedPoll(t, a, transcript)
	// The turn ends while the poll is stopped: Claude Code writes the answer
	// to the transcript, and then the plugin tells the hub of it.
	appendTo(t, transcript, line(t, user("again"))+line(t, assistant(text("new answer"))))
	h.Apply(Agent, "aaa", func(s *hub.Session) {
		s.LastPrompt, s.PromptAt, s.LastReply = "again", time.Now(), "new answer"
		s.End(hub.Ended{Turn: "t2", Answer: "new answer", Outcome: hub.EndAnswered, At: time.Now()})
	})
	finish()
	if got := exchange(h); got != "again → new answer" {
		t.Errorf("exchange = %q after the poll, want the newer one the hub already had", got)
	}
	appendTo(t, transcript, line(t, user("more"))+line(t, assistant(text("third answer"))))
	pollNow(t, a)
	if got := exchange(h); got != "more → third answer" {
		t.Errorf("exchange = %q after a poll begun since the bridge last spoke, want the transcript's", got)
	}
}

func TestABridgeContactThatChangesNothingLeavesTheRostersNewerPrompt(t *testing.T) {
	a, h, transcript := transcribed(t, at("10:00:00", user("go")), at("10:00:05", assistant(text("old answer"))))
	ended := time.Date(2026, 11, 17, 10, 0, 6, 0, time.UTC)
	h.Apply(Agent, "aaa", func(s *hub.Session) {
		s.End(hub.Ended{Turn: "t1", Answer: "old answer", Outcome: hub.EndAnswered, At: ended})
	})
	// Someone types a new prompt at the terminal, which a poll reads; then the
	// bridge is heard from with nothing new to say before the poll is done.
	appendTo(t, transcript, line(t, at("10:01:00", user("again"))))
	finish := pausedPoll(t, a, transcript)
	h.Apply(Agent, "aaa", nil)
	finish()
	var s hub.Session
	for _, x := range h.Sessions() {
		if x.ID == "aaa" {
			s = x
		}
	}
	if s.LastPrompt != "again" || !s.PromptAt.After(ended) {
		t.Errorf("prompt %q at %v, want the one typed after the last turn ended at %v", s.LastPrompt, s.PromptAt, ended)
	}

	// A bridge that tells only of a reply keeps that, and not the prompt.
	appendTo(t, transcript, line(t, at("10:02:00", user("third"))))
	finish = pausedPoll(t, a, transcript)
	h.Apply(Agent, "aaa", func(s *hub.Session) { s.LastReply = "said by the bridge" })
	finish()
	if got := exchange(h); got != "third → said by the bridge" {
		t.Errorf("exchange = %q, want the roster's newer prompt and the bridge's newer reply", got)
	}

	// A bridge that tells only of a new prompt keeps that, and not the reply.
	appendTo(t, transcript, line(t, at("10:03:00", assistant(text("answered at the terminal")))))
	finish = pausedPoll(t, a, transcript)
	h.Apply(Agent, "aaa", func(s *hub.Session) { s.LastPrompt, s.PromptAt, s.Said = "fourth", time.Now(), nil })
	finish()
	if got := exchange(h); got != "fourth → answered at the terminal" {
		t.Errorf("exchange = %q, want the bridge's newer prompt and the roster's newer reply", got)
	}

	// Nor is a prompt's text the bridge gives again, at the same time, lost.
	finish = pausedPoll(t, a, transcript)
	h.Apply(Agent, "aaa", func(s *hub.Session) { s.LastPrompt = "fourth, in full" })
	finish()
	if got := exchange(h); got != "fourth, in full → answered at the terminal" {
		t.Errorf("exchange = %q, want the prompt as the bridge last gave it", got)
	}
}

func TestASessionHandedOverIsNotHeldByALaunchAfterOneReadMissedIt(t *testing.T) {
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	h.Rostered(Agent)
	known := `{"id":"kkk00000","kind":"interactive","status":"idle","sessionId":"known"}`
	mine := `{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}`
	bin, _ := fakeClaude(t, "["+known+"]", "touch \"$(dirname \"$0\")/started\"\n"+untilGo+"\necho 'backgrounded · 3e14f875'")
	dir := filepath.Dir(bin)
	release := letGo(t, dir)
	list := func(rows string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "roster.next"), []byte(rows), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "roster.next"), filepath.Join(dir, "roster")); err != nil {
			t.Fatal(err)
		}
	}
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	pollNow(t, a)
	if !listedIn(h, "known") {
		t.Fatal("the session is not listed")
	}
	// One read misses it, which the hub takes as the session closing.
	list(`[]`)
	pollNow(t, a)

	launched := make(chan struct{})
	go func() {
		defer close(launched)
		a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	waitFor(t, filepath.Join(dir, "started"))
	list("[" + known + "," + mine + "]")
	pollNow(t, a)
	if !listedIn(h, "known") {
		t.Error("a session handed over before was held out by a launch once a read listed it again")
	}
	if listedIn(h, "3e14f875-full") {
		t.Error("the launch's session was listed before the launch named its job")
	}
	release()
	<-launched
	pollNow(t, a)
	if !listedIn(h, "3e14f875-full") {
		t.Error("the launch's session is not listed once it is named")
	}
}

func TestAJobNamedOnALastLineWithNoNewlineIsRead(t *testing.T) {
	roster := `[{"id":"1234abcd","kind":"background","sessionId":"1234abcd-full","state":"working"}]`
	var reports []string
	ctx := hub.WithLaunchJob(context.Background(), func(id, job string) { reports = append(reports, id+"|"+job) })

	bin, _ := fakeClaude(t, roster, "printf 'backgrounded · 1234abcd'")
	if id, err := (&Adapter{Bin: bin}).Start(ctx, hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != nil || id != "1234abcd-full" {
		t.Errorf("Start = %q, %v; want the session it named", id, err)
	}
	bin, _ = fakeClaude(t, roster, "printf 'backgrounded · 1234abcd'; exit 1")
	id, err := (&Adapter{Bin: bin}).Start(ctx, hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	if !errors.Is(err, hub.ErrLifecycleUnknown) || !strings.Contains(err.Error(), "backgrounded · 1234abcd") || id != "1234abcd-full" {
		t.Errorf("Start = %q, %v; want the session it named, its outcome unknown, and what Claude Code said", id, err)
	}
	if len(reports) != 2 || reports[0] != "|1234abcd" || reports[1] != "|1234abcd" {
		t.Errorf("reported %q, want the job once for each launch", reports)
	}
}

// turnStarts and turnEnds do to a session what the bridge's turn.start and
// told turn.complete events do to it.
func turnStarts(h *hub.Hub, text string) time.Time {
	now := time.Now()
	h.Apply(Agent, "aaa", func(s *hub.Session) {
		s.Status, s.WaitingFor, s.Pending, s.ActiveAt = hub.Working, "", nil, now
		s.Saying = nil
		s.LastPrompt, s.PromptAt = text, now
		s.Said, s.SaidEarlier = nil, 0
	})
	return now
}

func turnEnds(h *hub.Hub, turn, text string) {
	h.Apply(Agent, "aaa", func(s *hub.Session) {
		now := time.Now()
		s.Status, s.WaitingFor, s.Pending, s.ActiveAt = hub.Idle, "", nil, now
		s.Saying = nil
		s.LastReply = hub.Tail(text, hub.ReplyLimit)
		if len(s.Said) == 0 || s.Said[len(s.Said)-1] != s.LastReply {
			var dropped int
			s.Said, dropped = hub.Kept(append(slices.Clone(s.Said), s.LastReply))
			s.SaidEarlier += dropped
		}
		s.End(hub.Ended{Turn: turn, Answer: text, Outcome: hub.EndAnswered, At: now})
	})
}

// session returns the session aaa as the hub has it.
func session(h *hub.Hub) hub.Session {
	for _, s := range h.Sessions() {
		if s.ID == "aaa" {
			return s
		}
	}
	return hub.Session{}
}

func TestATurnEndingWithTheReplyTheLastEndedWithIsNotOverwrittenByARead(t *testing.T) {
	a, h, transcript := transcribed(t, user("review one"), assistant(text("WORK APPROVED")))
	turnStarts(h, "review one")
	turnEnds(h, "t1", "WORK APPROVED")
	turnStarts(h, "review two")
	// A poll reads the transcript partway through the second turn.
	appendTo(t, transcript, line(t, user("review two"))+line(t, assistant(text("CHANGES REQUIRED"))))
	finish := pausedPoll(t, a, transcript)
	turnEnds(h, "t2", "WORK APPROVED")
	finish()
	if s := session(h); s.LastReply != "WORK APPROVED" || s.Status != hub.Idle {
		t.Errorf("reply %q, %s; want the second turn's end, idle", s.LastReply, s.Status)
	}

	// Nor is an end the bridge tells again for the same turn.
	appendTo(t, transcript, line(t, assistant(text("an aside"))))
	finish = pausedPoll(t, a, transcript)
	turnEnds(h, "t2", "WORK APPROVED")
	finish()
	if s := session(h); s.LastReply != "WORK APPROVED" {
		t.Errorf("reply %q, want the end told again", s.LastReply)
	}
}

func TestATurnStartedWhileAPollReadsAnIdleRowReadsAsWorking(t *testing.T) {
	a, h, transcript := transcribed(t, user("go"), assistant(text("done it")))
	turnEnds(h, "t1", "done it")
	rosterSays(t, a.Bin, "idle")
	pollNow(t, a)
	finish := pausedPoll(t, a, transcript)
	started := turnStarts(h, "next")
	finish()
	s := session(h)
	ends := h.Ends("aaa")
	if s.Status != hub.Working || s.LastPrompt != "next" || len(ends) == 0 || !s.PromptAt.After(ends[len(ends)-1].At) {
		t.Errorf("%s with %q at %v, last end %v; want working on the new prompt, after the last end", s.Status, s.LastPrompt, s.PromptAt, ends)
	}
	if !s.ActiveAt.Equal(started) {
		t.Errorf("active at %v, want when the turn started, %v", s.ActiveAt, started)
	}

	// Nor does a row read as waiting outlast a turn begun after it was read.
	turnEnds(h, "t2", "done that")
	rosterSays(t, a.Bin, "waiting", "permission prompt")
	finish = pausedPoll(t, a, transcript)
	turnStarts(h, "and then")
	finish()
	if s := session(h); s.Status != hub.Working || s.WaitingFor != "" {
		t.Errorf("%s waiting for %q, want working on nothing asked", s.Status, s.WaitingFor)
	}
}
