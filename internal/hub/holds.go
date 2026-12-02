package hub

import (
	"cmp"
	"slices"
)

// Taking is what the hub knows against a run taking a session: whether a
// reply another run sent is still queued for it or claimed and not known to
// have reached it.
type Taking struct {
	Replied bool
}

// Take reserves the open session by that id for run, where check, given the
// session as Observe gives it and what the hub knows against run taking it,
// finds nothing against it; all of it under the hub's lock, so that no reply
// is moved or handed out between the check and the reservation. Until
// Release or Hold lets go of it, no reply another run sent is moved to the
// session or handed to its bridge. Take returns the session, whether it is
// open, and what check found; check must not call the hub.
func (h *Hub) Take(id, run string, check func(Session, Taking) []string) (Session, bool, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	open := h.observe()
	i := slices.IndexFunc(open, func(s Session) bool { return s.ID == id })
	if id == "" || i < 0 {
		return Session{}, false, nil
	}
	var t Taking
	for _, r := range h.replies {
		if r.SessionID == id && r.FromRun != "" && r.FromRun != run && (r.State == Queued || r.State == Claimed) {
			t.Replied = true
		}
	}
	problems := check(open[i], t)
	if len(problems) == 0 {
		if h.reserved == nil {
			h.reserved = map[string]string{}
		}
		h.reserved[id] = run
	}
	return open[i], true, problems
}

// Release lets go of the session by that id where Take reserved it for run.
func (h *Hub) Release(id, run string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reserved[id] == run {
		delete(h.reserved, id)
	}
}

// holder is the run that holds the session by that id or has taken it,
// empty for none.
func (h *Hub) holder(id string) string {
	return cmp.Or(h.holders[id], h.reserved[id])
}

// Adopt gives each reply by an id of replies that names no run that sent it
// the run replies names, and keeps it so. A reply that cannot be kept so is
// left as it was, and the error says so.
func (h *Hub) Adopt(replies map[string]string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var failed error
	for _, r := range h.replies {
		run, ok := replies[r.ID]
		if !ok || r.FromRun != "" {
			continue
		}
		adopted := *r
		adopted.FromRun = run
		if err := h.saveReply(adopted); err != nil {
			failed = cmp.Or(failed, err)
			continue
		}
		*r = adopted
	}
	return failed
}
