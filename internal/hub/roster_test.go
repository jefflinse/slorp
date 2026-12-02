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

func TestAnEndKeptOverAReadThatShowsANewerPromptGivesWayToTheRead(t *testing.T) {
	for _, tt := range []struct {
		name, prompt string
		status       Status
	}{
		{"a newer prompt", "review two", Working},
		{"the turn's own prompt", "review one", Idle},
	} {
		h, _, _ := newHub(t)
		h.Rostered("claude")
		row := func(prompt string, at time.Time) []Session {
			return []Session{{ID: "s1", Agent: "claude", Kind: "background", Status: Working, LastPrompt: prompt, PromptAt: at}}
		}
		began := time.Now()
		h.SetRoster("claude", row("go", began.Add(-time.Minute)))
		h.Apply("claude", "s1", func(s *Session) {
			s.Status, s.TurnAt, s.Turn, s.LastPrompt, s.PromptAt = Working, began, "t1", "review one", began
			s.Tell(TellsStatus | TellsPrompt)
		})
		read := time.Now()
		h.Apply("claude", "s1", func(s *Session) {
			s.Status = Idle
			s.End(Ended{Turn: "t1", Prompt: "review one", Outcome: EndAnswered, At: time.Now()})
			s.ClosedTurn, s.ClosedTurnAt = "t1", s.TurnAt
			s.Tell(TellsStatus)
		})
		h.SetRosterRead("claude", row(tt.prompt, began.Add(time.Millisecond)), read)
		if s := h.Sessions()[0]; s.Status != tt.status {
			t.Errorf("%s: %s, want %s", tt.name, s.Status, tt.status)
		}
	}
}

func TestARequestKeptOverAReadThatShowsANewerPromptStands(t *testing.T) {
	h, _, _ := newHub(t)
	h.Rostered("claude")
	began := time.Now()
	h.SetRoster("claude", []Session{{ID: "s1", Agent: "claude", Kind: "background", Status: Working, LastPrompt: "review one", PromptAt: began}})
	h.Apply("claude", "s1", func(s *Session) {
		s.Status, s.TurnAt, s.Turn = Idle, began, "t1"
		s.End(Ended{Turn: "t1", Prompt: "review one", Outcome: EndAnswered, At: time.Now()})
		s.ClosedTurn, s.ClosedTurnAt = "t1", began
		s.Tell(TellsStatus)
	})
	// A read begins and sees the next prompt; the next turn asks permission
	// before the read is handed over.
	read := time.Now()
	p := h.Ask("claude", "s1", Pending{Tool: "Bash", Summary: "ls"}, false)
	h.SetRosterRead("claude", []Session{{ID: "s1", Agent: "claude", Kind: "background", Status: Working, LastPrompt: "review two", PromptAt: began.Add(time.Millisecond)}}, read)
	if s := h.Sessions()[0]; s.Status != Waiting || s.Pending == nil || s.Pending.ID != p.ID {
		t.Errorf("%s with %+v, want waiting on the request", s.Status, s.Pending)
	}
}
