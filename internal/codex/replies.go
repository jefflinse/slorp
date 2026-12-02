package codex

import (
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jefflinse/slorp/internal/hub"
)

// changed answers a change in the hub: replies queued for a session go out.
func (a *Adapter) changed() {
	for _, r := range a.threads {
		a.sendReplies(r)
	}
}

func (a *Adapter) replyWaiting(r *record) bool { return r.op != nil && r.op.kind == opReply }

// sendReplies delivers the replies queued for a session, in order, each as
// the user's prompt. None is claimed while the session has a prompt of
// Codex's unresolved: a terminal cannot type past its own dialog, so the
// reply waits in Slorp until the prompt is answered.
func (a *Adapter) sendReplies(r *record) {
	if a.c == nil || !a.scanned || !r.own.shown() || r.refreshed != a.gen || r.requests.len() > 0 || r.op != nil || !r.loaded() {
		return
	}
	replies, err := a.Hub.Claim(r.id)
	if err != nil {
		slog.Error("claiming replies", "session_id", r.id, "error", err)
	}
	if len(replies) == 0 {
		return
	}
	op := a.hold(r, opReply)
	a.deliverReplies(r, op, replies)
}

func (a *Adapter) deliverReplies(r *record, op *operation, replies []hub.Reply) {
	if len(replies) == 0 {
		a.letGo(r, op)
		a.update(r)
		return
	}
	rep, epoch := replies[0], r.epoch
	a.sending(rep.ID)
	params := map[string]any{"threadId": r.id, "input": []map[string]any{{"type": "text", "text": rep.Text}}, "clientUserMessageId": rep.ID}
	a.call("turn/start", params, func(raw json.RawMessage, err error) {
		var refused *rpcError
		switch {
		case err == nil:
			a.ack(rep.ID, hub.Delivered)
			if a.threads[r.id] == r {
				a.turnStarted(r, raw)
			}
		case errors.As(err, &refused):
			a.ack(rep.ID, hub.Dropped)
		default:
			// The answer was lost: whether it arrived shows on the next
			// read of the thread, and it is never sent again.
			a.unsure[rep.ID] = r.id
		}
		rest := replies[1:]
		if a.threads[r.id] != r || r.epoch != epoch || a.c == nil {
			for _, left := range rest {
				a.ack(left.ID, hub.Dropped)
			}
			rest = nil
		}
		a.deliverReplies(r, op, rest)
	})
}

func (a *Adapter) ack(id string, state hub.ReplyState) {
	if err := a.Hub.Ack(id, state); err != nil {
		slog.Error("acknowledging a reply", "reply_id", id, "error", err)
	}
}

// settleUnsure acknowledges a reply whose delivery was unknown once a read
// of its thread shows it arrived.
func (a *Adapter) settleUnsure(r *record) {
	for id, thread := range a.unsure {
		if thread == r.id && r.tx.hasClient(id) {
			a.ack(id, hub.Delivered)
			delete(a.unsure, id)
		}
	}
}
