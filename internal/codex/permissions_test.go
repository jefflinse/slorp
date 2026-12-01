package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// answers are Codex 0.172.0's answers to thread/start, by the sandbox and
// approvals of the profile that asked, "-" for none, each with its thread
// replaced by threadA.
func answers(t *testing.T) map[[2]string]map[string]any {
	t.Helper()
	found := recorded(t, "thread/start")
	if len(found) != 12 {
		t.Fatalf("read %d answers, want one for each of 12 sandbox and approvals", len(found))
	}
	return found
}

// recorded are Codex 0.172.0's answers to method as the protocol gate kept
// them, by the sandbox and approvals asked for, "-" for none, each with its
// thread replaced by threadA.
func recorded(t *testing.T, method string) map[[2]string]map[string]any {
	t.Helper()
	file, err := os.Open("testdata/permissions-0.172.0.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	found := map[[2]string]map[string]any{}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	prefix := "recv response:" + method + " "
	for lines.Scan() {
		var entry struct {
			Shape   string
			Message struct{ Result map[string]any }
		}
		if err := json.Unmarshal(lines.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(strings.TrimPrefix(entry.Shape, prefix))
		if strings.HasPrefix(entry.Shape, prefix) && len(f) == 2 {
			entry.Message.Result["thread"] = th(threadA)
			found[[2]string{f[0], f[1]}] = entry.Message.Result
		}
	}
	return found
}

// opt is a profile's word for a choice, "" for the "-" of none.
func opt(s string) string {
	if s == "-" {
		return ""
	}
	return s
}

// A Start sends the sandbox and approvals asked for on thread/start, and
// goes on to the first prompt when Codex answers with them.
func TestAStartAsksForItsSandboxAndApprovals(t *testing.T) {
	sent := map[string]map[string]any{
		"-":           {},
		"ask":         {"approvalPolicy": "on-request", "approvalsReviewer": "user"},
		"auto-review": {"approvalPolicy": "on-request", "approvalsReviewer": "auto_review"},
		"never":       {"approvalPolicy": "never"},
	}
	for asked, answer := range answers(t) {
		sandbox, approved := opt(asked[0]), opt(asked[1])
		f := newFake(t)
		a, h := adapter(t, f)
		p := f.accept()
		p.connect()
		ready(t, a)
		dir := t.TempDir()
		if sandbox != "" && approved == "" {
			if _, err := a.Start(context.Background(), hub.Launch{Dir: dir, Prompt: "go", CodexSandbox: sandbox}); !errors.Is(err, hub.ErrLaunchInvalid) {
				t.Errorf("%v: Start = %v, want a sandbox without approvals refused", asked, err)
			}
			p.quiet("thread/start", 50*time.Millisecond)
			continue
		}
		started := make(chan outcome, 1)
		go func() {
			id, err := a.Start(context.Background(), hub.Launch{Dir: dir, Prompt: "go", CodexSandbox: sandbox, CodexApprovals: approved})
			started <- outcome{id, err}
		}()
		m := p.expect("thread/start")
		var params map[string]any
		if err := json.Unmarshal(m.Params, &params); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"cwd": dir}
		for k, v := range sent[asked[1]] {
			want[k] = v
		}
		if sandbox != "" {
			want["sandbox"] = sandbox
		}
		if !jsonEqual(params, want) {
			t.Errorf("%v: thread/start %s, want %v", asked, m.Params, want)
		}
		p.reply(m, answer)
		p.reply(p.expect("turn/start"), map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
		if o := <-started; o.err != nil || o.id != threadA {
			t.Fatalf("%v: Start = %q, %v", asked, o.id, o.err)
		}
		session(t, h, threadA, "started", func(s hub.Session) bool { return s.Job != "" })
	}
}

// A Start whose answer has another sandbox, approval policy or reviewer than
// the one asked for lets its thread go before any prompt, is never a session,
// and fails naming what was asked and what was answered.
func TestAStartAnsweredWithOtherPermissionsLetsItsThreadGo(t *testing.T) {
	answered := answers(t)
	granular := map[string]any{"granular": map[string]any{"sandbox_approval": true, "rules": true}}
	for _, c := range []struct {
		name               string
		sandbox, approvals string
		answer             map[string]any
		want               string
	}{
		{"another sandbox", "workspace-write", "never", answered[[2]string{"read-only", "never"}],
			"Codex did not start the session as asked: asked for sandbox workspace-write and approvals never, it answered sandbox readOnly, approval policy never, reviewer user"},
		{"the configuration's sandbox", "workspace-write", "ask", answered[[2]string{"-", "ask"}],
			"Codex did not start the session as asked: asked for sandbox workspace-write and approvals ask, it answered sandbox readOnly, approval policy on-request, reviewer user"},
		{"another policy", "read-only", "never", answered[[2]string{"read-only", "ask"}],
			"Codex did not start the session as asked: asked for sandbox read-only and approvals never, it answered sandbox readOnly, approval policy on-request, reviewer user"},
		{"another reviewer", "", "auto-review", answered[[2]string{"-", "ask"}],
			"Codex did not start the session as asked: asked for approvals auto-review, it answered sandbox readOnly, approval policy on-request, reviewer user"},
		{"the user for the reviewer", "", "ask", answered[[2]string{"-", "auto-review"}],
			"Codex did not start the session as asked: asked for approvals ask, it answered sandbox readOnly, approval policy on-request, reviewer auto_review"},
		{"a granular policy", "", "never", with(answered[[2]string{"-", "never"}], "approvalPolicy", granular),
			`Codex did not start the session as asked: asked for approvals never, it answered sandbox readOnly, approval policy {"granular":{"rules":true,"sandbox_approval":true}}, reviewer user`},
		{"no policy or sandbox", "read-only", "ask", map[string]any{"thread": th(threadA)},
			"Codex did not start the session as asked: asked for sandbox read-only and approvals ask, it answered sandbox none, approval policy none, reviewer none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			a, h := adapter(t, f)
			p := f.accept()
			p.connect()
			ready(t, a)
			started := make(chan outcome, 1)
			go func() {
				id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go", CodexSandbox: c.sandbox, CodexApprovals: c.approvals})
				started <- outcome{id, err}
			}()
			p.reply(p.expect("thread/start"), c.answer)
			p.reply(p.expectFor("thread/unsubscribe", threadA), map[string]any{"status": "unsubscribed"})
			o := <-started
			if o.err == nil || o.err.Error() != c.want || o.id != "" || errors.Is(o.err, hub.ErrLifecycleUnknown) {
				t.Fatalf("Start = %q, %v; want it failed with %q", o.id, o.err, c.want)
			}
			never(t, h, threadA, 200*time.Millisecond, "a thread answered with other permissions")
			p.quiet("turn/start", 10*time.Millisecond)

			// The next Start goes.
			go func() {
				id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
				started <- outcome{id, err}
			}()
			p.expect("thread/start")
		})
	}
}

// A Start asking for workspace-write is answered with the sandbox's type
// alone compared: network access and writable roots beyond the workspace are
// the user's configuration's to decide, and a start answered with them goes on.
func TestAStartComparesTheSandboxsTypeAlone(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	answer := with(answers(t)[[2]string{"workspace-write", "never"}], "sandbox", map[string]any{
		"type": "workspaceWrite", "networkAccess": true, "writableRoots": []any{"/elsewhere"}, "excludeSlashTmp": false, "excludeTmpdirEnvVar": false})
	started := make(chan outcome, 1)
	go func() {
		id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go", CodexSandbox: "workspace-write", CodexApprovals: "never"})
		started <- outcome{id, err}
	}()
	p.reply(p.expect("thread/start"), answer)
	p.reply(p.expect("turn/start"), map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	if o := <-started; o.err != nil || o.id != threadA {
		t.Fatalf("Start = %q, %v; want it to go on", o.id, o.err)
	}
	session(t, h, threadA, "started", func(s hub.Session) bool { return s.Job != "" })
}

// A Start that names a permission mode, a sandbox or approvals a profile
// cannot have, or a sandbox without approvals, is refused before anything is
// sent.
func TestAStartRefusesPermissionsNotOffered(t *testing.T) {
	f := newFake(t)
	a, _ := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	for _, l := range []hub.Launch{
		{PermissionMode: "acceptEdits"}, {PermissionMode: "bypassPermissions"},
		{CodexSandbox: "danger-full-access"}, {CodexSandbox: "workspaceWrite"},
		{CodexSandbox: "workspace-write"}, {CodexSandbox: "read-only"},
		{CodexApprovals: "on-request"}, {CodexApprovals: "untrusted"}, {CodexApprovals: "auto_review"},
	} {
		l.Dir, l.Prompt = t.TempDir(), "go"
		if _, err := a.Start(context.Background(), l); !errors.Is(err, hub.ErrLaunchInvalid) {
			t.Errorf("Start(%+v) = %v, want it refused as an invalid choice", l, err)
		}
	}
	p.quiet("thread/start", 50*time.Millisecond)
}

// with is m with key set to v.
func with(m map[string]any, key string, v any) map[string]any {
	out := map[string]any{}
	for k, x := range m {
		out[k] = x
	}
	out[key] = v
	return out
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// reopening runs a Resume of threadA under ctx, saying prompt, its outcome on
// the channel once the app server has said the thread is not loaded.
func reopening(t *testing.T, p *peer, a *Adapter, ctx context.Context, prompt string) (message, chan error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- a.Resume(ctx, threadA, "/work", prompt) }()
	p.reply(p.expectFor("thread/read", threadA), map[string]any{"thread": th(threadA, "status", map[string]any{"type": "notLoaded"})})
	return p.expectFor("thread/resume", threadA), done
}

// A Reopen asks thread/resume for the sandbox and approvals its session was
// started with, and goes on to its prompt when Codex answers with them; with
// none, it asks for none.
func TestAReopenAsksForWhatItsSessionStartedWith(t *testing.T) {
	resumed := recorded(t, "thread/resume")
	for asked, want := range map[[2]string]map[string]any{
		{"workspace-write", "never"}:       {"sandbox": "workspace-write", "approvalPolicy": "never"},
		{"workspace-write", "auto-review"}: {"sandbox": "workspace-write", "approvalPolicy": "on-request", "approvalsReviewer": "auto_review"},
		{"read-only", "ask"}:               {"sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user"},
		{"-", "-"}:                         {},
	} {
		f := newFake(t)
		a, h := adapter(t, f)
		p := f.accept()
		p.connect()
		ready(t, a)
		ctx := context.Background()
		if asked != [2]string{"-", "-"} {
			ctx = hub.WithCodexPermissions(ctx, asked[0], asked[1])
		}
		m, done := reopening(t, p, a, ctx, "carry on")
		var params map[string]any
		if err := json.Unmarshal(m.Params, &params); err != nil {
			t.Fatal(err)
		}
		want = with(want, "threadId", threadA)
		want["excludeTurns"] = true
		if !jsonEqual(params, want) {
			t.Errorf("%v: thread/resume %s, want %v", asked, m.Params, want)
		}
		answer, ok := resumed[asked]
		if !ok {
			t.Fatalf("no recorded answer to a resume asking %v", asked)
		}
		p.reply(m, answer)
		p.reply(p.expect("turn/start"), map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
		if err := <-done; err != nil {
			t.Fatalf("%v: Reopen = %v", asked, err)
		}
		session(t, h, threadA, "reopened", func(s hub.Session) bool { return s.Job != "" })
	}
}

// A Reopen whose answer has another sandbox, approval policy or reviewer
// than its session was started with lets the thread go before any prompt, is
// never a session, and fails naming what was asked and what was answered.
func TestAReopenAnsweredWithOtherPermissionsLetsItsThreadGo(t *testing.T) {
	resumed := recorded(t, "thread/resume")
	for _, c := range []struct {
		name               string
		sandbox, approvals string
		answer             map[string]any
		want               string
	}{
		{"the configuration's sandbox", "workspace-write", "never", resumed[[2]string{"-", "-"}],
			"Codex did not reopen the session as asked: asked for sandbox workspace-write and approvals never, it answered sandbox readOnly, approval policy never, reviewer user"},
		{"another reviewer", "workspace-write", "auto-review", with(resumed[[2]string{"workspace-write", "auto-review"}], "approvalsReviewer", "user"),
			"Codex did not reopen the session as asked: asked for sandbox workspace-write and approvals auto-review, it answered sandbox workspaceWrite, approval policy on-request, reviewer user"},
		{"another policy", "read-only", "ask", with(resumed[[2]string{"read-only", "ask"}], "approvalPolicy", "never"),
			"Codex did not reopen the session as asked: asked for sandbox read-only and approvals ask, it answered sandbox readOnly, approval policy never, reviewer user"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			a, h := adapter(t, f)
			p := f.accept()
			p.connect()
			ready(t, a)
			m, done := reopening(t, p, a, hub.WithCodexPermissions(context.Background(), c.sandbox, c.approvals), "carry on")
			p.reply(m, c.answer)
			p.reply(p.expectFor("thread/unsubscribe", threadA), map[string]any{"status": "unsubscribed"})
			if err := <-done; err == nil || err.Error() != c.want {
				t.Fatalf("Reopen = %v, want it failed with %q", err, c.want)
			}
			never(t, h, threadA, 200*time.Millisecond, "a thread reopened with other permissions")
			p.quiet("turn/start", 10*time.Millisecond)
			if err := a.Resume(context.Background(), threadA, "/work", ""); err == nil || !strings.Contains(err.Error(), "still closing") {
				t.Errorf("Reopen again before Codex has closed it = %v, want it refused as still closing", err)
			}
		})
	}
}

// A Reopen told of a sandbox or approvals no profile could have, or of a
// sandbox without approvals, is refused before anything is sent.
func TestAReopenRefusesPermissionsNotOffered(t *testing.T) {
	f := newFake(t)
	a, _ := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	for _, bad := range [][2]string{{"workspace-write", ""}, {"danger-full-access", "never"}, {"read-only", "on-request"}, {"", "untrusted"}} {
		ctx := hub.WithCodexPermissions(context.Background(), bad[0], bad[1])
		if err := a.Resume(ctx, threadA, "/work", "go"); !errors.Is(err, hub.ErrLaunchInvalid) {
			t.Errorf("Reopen with %q = %v, want it refused as an invalid choice", bad, err)
		}
	}
	p.quiet("thread/read", 50*time.Millisecond)
}

// A resume command is refused for a sandbox or approvals no profile could
// have, a sandbox without approvals, and approvals with a reviewer, and never
// names a mode that turns Codex's checks off.
func TestAResumeCommandNamesOnlyWhatAProfileCouldHave(t *testing.T) {
	a := &Adapter{Bin: "codex"}
	for _, bad := range [][2]string{
		{"danger-full-access", "never"}, {"workspace-write", ""}, {"read-only", "on-request"}, {"", "untrusted"}, {"workspaceWrite", "never"},
	} {
		if command, err := a.ResumeCommandAs(threadA, "/work", bad[0], bad[1]); !errors.Is(err, hub.ErrLaunchInvalid) || command != "" {
			t.Errorf("ResumeCommandAs(%q) = %q, %v; want it refused as an invalid choice", bad, command, err)
		}
	}
	for _, reviewed := range [][2]string{{"", "ask"}, {"workspace-write", "auto-review"}} {
		if command, err := a.ResumeCommandAs(threadA, "/work", reviewed[0], reviewed[1]); !errors.Is(err, ErrReviewerUnnamed) || command != "" {
			t.Errorf("ResumeCommandAs(%q) = %q, %v; want it refused for its reviewer", reviewed, command, err)
		}
	}
	for _, sandbox := range []string{"", "read-only", "workspace-write"} {
		command, err := a.ResumeCommandAs(threadA, "/work", sandbox, "never")
		if err != nil || strings.Contains(command, "danger") || strings.Contains(command, "bypass") {
			t.Errorf("ResumeCommandAs(%q, never) = %q, %v", sandbox, command, err)
		}
	}
}
