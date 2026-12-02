package hub

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// How a turn ended.
const (
	EndAnswered    = "answered"
	EndInterrupted = "interrupted"
	EndRefused     = "refused"
	EndFailed      = "failed"
)

const (
	// EndsKept is how many of a session's turn ends are kept.
	EndsKept = 8
	// PromptLimit is how much of what began a turn is kept, in runes.
	PromptLimit = 8000
)

// Ended is how one of a session's turns ended, as its agent told it.
type Ended struct {
	// Turn is its agent's id for the turn.
	Turn string `json:"turn"`
	// Replies are the messages of Slorp's the turn took, by id: a reply's
	// own, or a Launch's Message. It is empty for a turn Slorp sent nothing
	// into.
	Replies []string `json:"replies,omitempty"`
	// Joined is whether a second message entered the turn after it began,
	// from Slorp or from anyone.
	Joined bool `json:"joined,omitempty"`
	// Prompt is the head of what began it and Answer the tail of the
	// message it ended with, each empty in a snapshot.
	Prompt string `json:"prompt,omitempty"`
	Answer string `json:"answer,omitempty"`
	// Outcome is EndAnswered, EndInterrupted, EndRefused or EndFailed.
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
}

// End files how one of the session's turns ended, the latest last, in place
// of what was filed for the same turn, and keeps the last EndsKept. Prompt
// is cut to PromptLimit runes and Answer as Tail cuts a reply, unless its
// agent already cut it so, marked, which is kept as given.
func (s *Session) End(e Ended) {
	e.Prompt = head(e.Prompt, PromptLimit)
	if !strings.HasPrefix(e.Answer, "…") || utf8.RuneCountInString(e.Answer) != ReplyLimit+1 {
		e.Answer = Tail(e.Answer, ReplyLimit)
	}
	e.Replies = slices.Clone(e.Replies)
	ends := slices.DeleteFunc(slices.Clone(s.Ends), func(o Ended) bool { return o.Turn == e.Turn })
	ends = append(ends, e)
	s.Ends = ends[max(0, len(ends)-EndsKept):]
}

// Observe returns the open sessions as Sessions does, but each with the text
// of how its last turns ended and with every reply queued for it, all as
// they stood at one moment.
func (h *Hub) Observe() []Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.observe()
}

// observe is Observe with the hub's lock held.
func (h *Hub) observe() []Session {
	out := h.voiced(h.snapshot())
	for i := range out {
		if s := h.sessions[out[i].ID]; s != nil {
			out[i].Ends = slices.Clone(s.Ends)
		}
		out[i].Replies = nil
		for _, r := range h.replies {
			if r.SessionID == out[i].ID {
				out[i].Replies = append(out[i].Replies, *r)
			}
		}
	}
	return out
}

// Ends returns how a session's last turns ended, the latest last, with the
// text a snapshot leaves out. It is nil for a session that is not open.
func (h *Hub) Ends(sessionID string) []Ended {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.sessions[sessionID]
	if s == nil {
		return nil
	}
	return slices.Clone(s.Ends)
}

// head returns the first n runes of s, less the space round it.
func head(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
