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

func TestAPollThatWaitedBehindALaunchHandsOverWhatIsNewest(t *testing.T) {
	old := listedWait
	listedWait = 50 * time.Millisecond
	t.Cleanup(func() { listedWait = old })
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	// A launch lists its session, marks that it has begun, and finishes once
	// let go.
	roster := `[{"id":"aaa00000","cwd":"/w/a","kind":"interactive","startedAt":1700000000000,"status":"busy","sessionId":"aaa"}]`
	both := `[{"id":"aaa00000","cwd":"/w/a","kind":"interactive","startedAt":1700000000000,"status":"busy","sessionId":"aaa"},{"id":"3e14f875","kind":"background","sessionId":"3e14f875-full","state":"working"}]`
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"agents --json\" ]; then cat \"" + dir + "/roster\"; exit 0; fi\n" +
		listing(both) + "\ntouch \"" + dir + "/started\"\n" + untilGo + "\necho 'backgrounded · 3e14f875'\n"
	release := letGo(t, dir)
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
	polled := make(chan error, 1)
	go func() { polled <- a.poll(context.Background()) }()
	// A poll waiting for the launch to let the roster go keeps any new
	// reader out, and it waits only once it has read the roster.
	for deadline := time.Now().Add(loaded); a.launching.TryRLock(); time.Sleep(time.Millisecond) {
		a.launching.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("the poll never waited for the launch")
		}
	}

	// The turn ends while the poll waits: Claude Code writes the answer to
	// the transcript, and then the plugin tells the hub of it.
	appendTo(t, transcript, line(t, user("again"))+line(t, assistant(text("new answer"))))
	h.Apply(Agent, "aaa", func(s *hub.Session) {
		s.LastReply = "new answer"
		s.End(hub.Ended{Turn: "t2", Answer: "new answer", Outcome: hub.EndAnswered, At: time.Now()})
	})
	release()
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
	old := gateLimit
	gateLimit = time.Minute
	t.Cleanup(func() { gateLimit = old })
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
	// Another session opens, and Claude Code names no job until let go.
	body := listing(`[{"id":"other","kind":"background","sessionId":"other-full","state":"working"}]`) +
		"\ntouch \"$d/started\"\n" + untilGo + "\necho 'backgrounded · 3e14f875'"
	bin, _ := fakeClaude(t, `[]`, body)
	dir := filepath.Dir(bin)
	release := letGo(t, dir)
	a := &Adapter{Hub: h, Bin: bin, tails: map[string]*tail{}}
	launched := make(chan struct{})
	go func() {
		defer close(launched)
		a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	}()
	waitFor(t, filepath.Join(dir, "started"))
	var err error
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		err = a.poll(context.Background())
	}()
	if !closed(polled) {
		t.Errorf("a poll was held back %v by a launch that named no job, want no longer than the limit", loaded)
	}
	release()
	<-polled
	<-launched
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(h.Sessions(), func(s hub.Session) bool { return s.ID == "other-full" }) {
		t.Error("the poll did not hand over the roster")
	}
}
