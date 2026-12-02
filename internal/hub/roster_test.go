package hub

import (
	"testing"
	"time"
)

// pendingOf returns the request the session id waits on, or nil.
func pendingOf(h *Hub, id string) *Pending {
	for _, s := range h.Sessions() {
		if s.ID == id {
			return s.Pending
		}
	}
	return nil
}

func TestARequestPostedSinceAReadBeganOutlastsTheRead(t *testing.T) {
	h, _, _ := newHub(t)
	h.Rostered("claude")
	idle := []Session{{ID: "s1", Agent: "claude", Kind: "interactive", Status: Idle}}
	h.SetRoster("claude", idle)
	// A read begins, the bridge posts a request, and the read is handed over
	// once the request is older than the grace a request has without one.
	p := h.Ask("claude", "s1", Pending{Tool: "Bash", Summary: "ls"}, false)
	h.mu.Lock()
	h.sessions["s1"].Pending.At = p.At.Add(-pendingGrace - time.Second)
	h.mu.Unlock()
	h.SetRosterRead("claude", idle, p.At.Add(-pendingGrace-2*time.Second))
	if got := pendingOf(h, "s1"); got == nil || got.ID != p.ID {
		t.Fatalf("pending = %+v, want the request posted since the read began", got)
	}
	if s := h.Sessions()[0]; s.Status != Waiting || s.WaitingFor != "permission prompt" {
		t.Errorf("%s waiting for %q, want waiting on the request", s.Status, s.WaitingFor)
	}

	// One older than the read, and past the grace, is taken as answered.
	h.SetRosterRead("claude", idle, time.Now())
	if got := pendingOf(h, "s1"); got != nil {
		t.Errorf("pending = %+v, want a request older than the read and past grace let go", got)
	}
}
