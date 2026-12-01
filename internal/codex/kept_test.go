package codex_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jefflinse/slorp/internal/codex"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/server"
	"github.com/jefflinse/slorp/internal/testdb"
)

// A Codex session's sandbox and approvals are kept once its thread is known
// and before its first prompt is sent, so a start whose first prompt is never
// acknowledged leaves them kept for its reopen, and its id still reaches the
// journal's checkpoint.
func TestACodexSessionsPermissionsAreKeptBeforeItsFirstPrompt(t *testing.T) {
	cache := testdb.Open(t)
	k := testdb.KB(t, cache)
	h := hub.New(k, cache)
	a, s := codex.Serve(t, h)
	starter := server.NewStarter(h, k, map[string]server.Launcher{codex.Agent: a}, "127.0.0.1:4")
	var journaled []string
	ctx := hub.WithLaunchCheckpoint(context.Background(), func(id string) error {
		journaled = append(journaled, id)
		return nil
	})
	type started struct {
		id  string
		err error
	}
	done := make(chan started, 1)
	go func() {
		id, _, err := starter.Start(ctx, server.StartRequest{Agent: codex.Agent, Dir: t.TempDir(), Prompt: "go", CodexSandbox: "workspace-write", CodexApprovals: "never"})
		done <- started{id, err}
	}()
	s.Answer("thread/start", map[string]any{"thread": codex.Thread(codex.ThreadA), "approvalPolicy": "never", "approvalsReviewer": "user",
		"sandbox": map[string]any{"type": "workspaceWrite", "networkAccess": false, "writableRoots": []any{}}})
	s.Expect("turn/start")
	want := kb.CodexPermissions{Sandbox: "workspace-write", Approvals: "never"}
	if got := k.CodexPermissionsOf(codex.ThreadA); got != want {
		t.Errorf("kept %+v as the first prompt went, want %+v", got, want)
	}
	s.Drop()
	o := <-done
	if o.id != codex.ThreadA || !errors.Is(o.err, hub.ErrLifecycleUnknown) {
		t.Fatalf("Start = %q, %v; want the thread's id with its first prompt's outcome unknown", o.id, o.err)
	}
	if got := k.CodexPermissionsOf(codex.ThreadA); got != want {
		t.Errorf("kept %+v after the start failed, want %+v", got, want)
	}
	if len(journaled) != 1 || journaled[0] != codex.ThreadA {
		t.Errorf("the journal's checkpoint got %q, want the thread's id once", journaled)
	}
}
