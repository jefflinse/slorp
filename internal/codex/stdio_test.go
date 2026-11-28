package codex

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"
)

// With SLORP_CODEX_STDIO set, the stdio fallback is tried against the Codex
// on PATH, in a Codex home of the test's own.
func TestStdioAgainstCodex(t *testing.T) {
	if os.Getenv("SLORP_CODEX_STDIO") == "" {
		t.Skip("set SLORP_CODEX_STDIO to run against the Codex on PATH")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not on PATH")
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var listed loadedList
	err = stdio(ctx, bin, home, "thread/loaded/list", map[string]any{}, func(raw json.RawMessage) error {
		return json.Unmarshal(raw, &listed)
	})
	if err != nil {
		t.Fatal(err)
	}
	if listed.Data == nil {
		t.Errorf("thread/loaded/list gave %+v", listed)
	}
	params := map[string]any{"threadId": "01a220a9-5a85-7c20-a7f4-5a3d59dfb9e1", "itemsView": "summary", "limit": 5}
	err = stdio(ctx, bin, home, "thread/turns/list", params, func(json.RawMessage) error { return nil })
	if err == nil {
		t.Error("read the turns of a thread that does not exist")
	}
	t.Logf("a missing thread: %v", err)
}
