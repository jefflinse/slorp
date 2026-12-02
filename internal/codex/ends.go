package codex

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

const (
	// sentKept is how many of the client ids Slorp has sent the adapter keeps.
	sentKept = 256
	// endPages bounds how many turns a read of an ended turn looks through.
	endPages = 4
)

// policies are the codexErrorInfo names of a turn that failed for policy.
var policies = []string{"cyberPolicy", "bioPolicy", "misalignmentPolicyViolation"}

// heardTurn is the turn whose turn/started arrived on a thread's current
// subscription, with the prompts it has taken since, in order.
type heardTurn struct {
	id      string
	prompts []item
}

// ending is a turn's end as its turn/completed told it, held until its
// prompts are known and it is filed.
type ending struct {
	end   hub.Ended
	known bool
}

// sending notes a client id Slorp gives a message it sends: a reply's id, or
// a Launch's Message.
func (a *Adapter) sending(id string) {
	if id == "" || a.sent[id] {
		return
	}
	a.sent[id] = true
	a.sentOrder = append(a.sentOrder, id)
	if len(a.sentOrder) > sentKept {
		delete(a.sent, a.sentOrder[0])
		a.sentOrder = a.sentOrder[1:]
	}
}

// prompting notes a prompt heard under the turn whose start was heard.
func (r *record) prompting(turnID string, it item) {
	h := r.heard
	if it.Type != itemUser || h == nil || h.id != turnID || slices.ContainsFunc(h.prompts, func(p item) bool { return p.ID == it.ID }) {
		return
	}
	h.prompts = append(h.prompts, it)
}

// ended notes how a turn of a session on show ended, once per turn. Its
// prompts are those heard when its start was heard on the current
// subscription, and are otherwise read back.
func (a *Adapter) ended(r *record, tu turn, now time.Time) {
	if !r.own.shown() || tu.ID == "" || slices.Contains(r.endsHeard, tu.ID) {
		return
	}
	r.endsHeard = append(r.endsHeard, tu.ID)
	if n := len(r.endsHeard); n > hub.EndsKept {
		r.endsHeard = slices.Clone(r.endsHeard[n-hub.EndsKept:])
	}
	e := &ending{end: hub.Ended{Turn: tu.ID, Answer: answer(tu), Outcome: outcomeOf(tu), At: now}}
	r.ends = append(r.ends, e)
	if h := r.heard; h != nil && h.id == tu.ID {
		r.heard = nil
		a.prompted(e, h.prompts, true)
		return
	}
	a.recall(r, e)
}

// prompted completes an ending from its turn's prompts: the client ids among
// them that Slorp sent are its replies. It reports false, and leaves the
// ending unknown, when a prompt read back carries a client id Slorp has not
// sent and began before the adapter did.
func (a *Adapter) prompted(e *ending, prompts []item, heard bool) bool {
	var replies []string
	for _, it := range prompts {
		switch id := str(it.ClientID); {
		case a.sent[id]:
			replies = append(replies, id)
		case id != "" && !heard && !unixMilli(it.StartedAtMs).After(a.began):
			return false
		}
	}
	e.end.Replies, e.end.Joined, e.known = replies, len(prompts) > 1, true
	if len(prompts) > 0 {
		e.end.Prompt = prompts[0].text()
	}
	return true
}

// recall reads back the prompts of a turn whose start was not heard, newest
// turn first until it is found. The ending is dropped when the read fails,
// the turn is not found, or its prompts cannot be told.
func (a *Adapter) recall(r *record, e *ending) {
	drop := func() {
		r.ends = slices.DeleteFunc(r.ends, func(o *ending) bool { return o == e })
		a.update(r)
	}
	var page func(cursor string, n int)
	page = func(cursor string, n int) {
		params := map[string]any{"threadId": r.id, "itemsView": "full", "sortDirection": "desc", "limit": 1}
		if cursor != "" {
			params["cursor"] = cursor
		}
		a.call("thread/turns/list", params, func(raw json.RawMessage, err error) {
			if a.threads[r.id] != r {
				return
			}
			var p turnsPage
			if err == nil {
				err = json.Unmarshal(raw, &p)
			}
			if err != nil {
				drop()
				return
			}
			for _, t := range p.Data {
				if t.ID < e.end.Turn {
					drop()
					return
				}
				if t.ID != e.end.Turn {
					continue
				}
				var prompts []item
				for _, it := range t.Items {
					if it.Type == itemUser {
						prompts = append(prompts, it)
					}
				}
				if !a.prompted(e, prompts, false) {
					drop()
					return
				}
				a.update(r)
				return
			}
			if p.NextCursor == nil || *p.NextCursor == "" || len(p.Data) == 0 || n >= endPages {
				drop()
				return
			}
			page(*p.NextCursor, n+1)
		})
	}
	page("", 1)
}

// file gives a session the ends whose prompts are known, in the order their
// turns ended.
func (r *record) file(s *hub.Session) {
	for len(r.ends) > 0 && r.ends[0].known {
		s.End(r.ends[0].end)
		r.ends = r.ends[1:]
	}
}

// answer is the agent message a turn/completed carries, empty when it
// carries none.
func answer(tu turn) string {
	for _, it := range slices.Backward(tu.Items) {
		if it.Type == itemAgent {
			return it.Text
		}
	}
	return ""
}

// outcomeOf is how a turn/completed says its turn ended. A failure for
// policy is a refusal, and a status Slorp does not know is a failure.
func outcomeOf(tu turn) string {
	switch tu.Status {
	case "completed":
		return hub.EndAnswered
	case "interrupted":
		return hub.EndInterrupted
	case "failed":
		var info string
		if tu.Error != nil && json.Unmarshal(tu.Error.CodexErrorInfo, &info) == nil && slices.Contains(policies, info) {
			return hub.EndRefused
		}
	}
	return hub.EndFailed
}
