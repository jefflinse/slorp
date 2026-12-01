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
	file, err := os.Open("testdata/permissions-0.172.0.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	found := map[[2]string]map[string]any{}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var entry struct {
			Shape   string
			Message struct{ Result map[string]any }
		}
		if err := json.Unmarshal(lines.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(strings.TrimPrefix(entry.Shape, "recv response:thread/start "))
		if strings.HasPrefix(entry.Shape, "recv response:thread/start ") && len(f) == 2 {
			entry.Message.Result["thread"] = th(threadA)
			found[[2]string{f[0], f[1]}] = entry.Message.Result
		}
	}
	if len(found) != 12 {
		t.Fatalf("read %d answers, want one for each of 12 sandbox and approvals", len(found))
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
	recorded := answers(t)
	granular := map[string]any{"granular": map[string]any{"sandbox_approval": true, "rules": true}}
	for _, c := range []struct {
		name               string
		sandbox, approvals string
		answer             map[string]any
		want               string
	}{
		{"another sandbox", "workspace-write", "never", recorded[[2]string{"read-only", "never"}],
			"Codex did not start the session as asked: asked for sandbox workspace-write and approvals never, it answered sandbox readOnly, approval policy never, reviewer user"},
		{"a sandbox asked for alone", "workspace-write", "", recorded[[2]string{"-", "-"}],
			"Codex did not start the session as asked: asked for sandbox workspace-write, it answered sandbox readOnly, approval policy on-request, reviewer user"},
		{"another policy", "read-only", "never", recorded[[2]string{"read-only", "ask"}],
			"Codex did not start the session as asked: asked for sandbox read-only and approvals never, it answered sandbox readOnly, approval policy on-request, reviewer user"},
		{"another reviewer", "", "auto-review", recorded[[2]string{"-", "ask"}],
			"Codex did not start the session as asked: asked for approvals auto-review, it answered sandbox readOnly, approval policy on-request, reviewer user"},
		{"the user for the reviewer", "", "ask", recorded[[2]string{"-", "auto-review"}],
			"Codex did not start the session as asked: asked for approvals ask, it answered sandbox readOnly, approval policy on-request, reviewer auto_review"},
		{"a granular policy", "", "never", with(recorded[[2]string{"-", "never"}], "approvalPolicy", granular),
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

// A Start that names a permission mode, or a sandbox or approvals Codex is
// not offered by a profile, is refused before anything is sent.
func TestAStartRefusesPermissionsNotOffered(t *testing.T) {
	f := newFake(t)
	a, _ := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	for _, l := range []hub.Launch{
		{PermissionMode: "acceptEdits"}, {PermissionMode: "bypassPermissions"},
		{CodexSandbox: "danger-full-access"}, {CodexSandbox: "workspaceWrite"},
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
