package codex

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/testdb"
)

// A session Slorp started, followed across a Slorp restart mid-turn, is
// listed as anyone's: the turn as it now stands, with the prompt that joined
// it as the latest, the request still open offered again and answered, the
// reply that waited behind it never sent, and the session gone when Codex
// closes the thread.
func TestASessionSlorpStartedIsFollowedAcrossARestartMidTurn(t *testing.T) {
	f := newFake(t)
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	before := hub.New(k, st)
	a, exit := slorp(t, f, before)
	p := f.accept()
	p.connect()
	ready(t, a)
	start, started := starts(t, a, context.Background())
	start()
	p.reply(p.expect("thread/start"), map[string]any{"thread": th(threadA)})
	p.reply(p.expect("turn/start"), map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	if o := <-started; o.err != nil {
		t.Fatal(o.err)
	}
	const at = 1795844300000
	first := userItem("u1", "go", at)
	looking := agentItem("m1", "Looking.", "commentary", at+100)
	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": active()})
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn1, "item": first})
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn1, "item": looking})
	joined, err := before.Enqueue(threadA, "and the tests")
	if err != nil {
		t.Fatal(err)
	}
	m := p.expect("turn/start")
	if param(m, "clientUserMessageId") != joined.ID {
		t.Fatalf("turn/start %s", m.Params)
	}
	p.reply(m, map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	steer := set(userItem("u2", "and the tests", at+200), "clientId", joined.ID)
	running := agentItem("m2", "Running them.", "commentary", at+300)
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn1, "item": steer})
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn1, "item": running})
	asked := p.ask(commandApproval, approval("call_1"))
	session(t, before, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil && s.Job != "" })
	waiting, err := before.Enqueue(threadA, "then commit")
	if err != nil {
		t.Fatal(err)
	}
	p.quiet("turn/start", 100*time.Millisecond)
	session(t, before, threadA, "one reply delivered, one waiting", func(s hub.Session) bool {
		return replyState(s, joined.ID) == hub.Delivered && replyState(s, waiting.ID) == hub.Queued
	})
	exit()

	after := hub.New(k, st)
	slorp(t, f, after)
	q := f.accept()
	q.handshake()
	q.reply(q.expect("thread/loaded/list"), map[string]any{"data": []string{threadA}, "nextCursor": nil})
	q.reply(q.expect("thread/read"), map[string]any{"thread": th(threadA, "status", active(flagApproval))})
	in := func(it map[string]any) map[string]any { return map[string]any{"turnId": turn1, "item": it} }
	away := agentItem("m3", "Two fail.", "commentary", at+400)
	q.reply(q.expect("thread/items/list"), map[string]any{"data": []any{in(away), in(running), in(steer), in(looking), in(first)}, "nextCursor": nil})
	s := session(t, after, threadA, "the turn read back", func(s hub.Session) bool { return len(s.Said) > 0 })
	if s.Job != "" || s.CanStop || s.Kind != "interactive" {
		t.Errorf("listed as Slorp's after the restart: %+v", s)
	}
	if s.Status != hub.Waiting || s.LastPrompt != "and the tests" || !s.PromptAt.Equal(time.UnixMilli(at+200)) || !slices.Equal(s.Said, []string{"Running them.", "Two fail."}) {
		t.Errorf("the turn after the restart: %s %q at %v, said %q", s.Status, s.LastPrompt, s.PromptAt, s.Said)
	}

	q.reply(q.expectFor("thread/resume", threadA), map[string]any{"thread": th(threadA, "status", active(flagApproval))})
	q.reply(q.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	q.ids = asked - 1
	q.ask(commandApproval, approval("call_1"))
	s = session(t, after, threadA, "the request offered again", func(s hub.Session) bool { return s.Pending != nil })
	if !s.Pending.Answerable || !strings.Contains(s.Pending.Input, "ls") {
		t.Fatalf("offered again as %+v", s.Pending)
	}
	if !after.Decide(s.Pending.ID, hub.Decision{Behavior: hub.Allow}) {
		t.Fatal("allow refused")
	}
	if got := q.response(asked); !strings.Contains(string(got.Result), "accept") {
		t.Errorf("answered %s", got.Result)
	}
	q.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": asked})
	q.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": active()})
	session(t, after, threadA, "answered", func(s hub.Session) bool { return s.Pending == nil && s.Status == hub.Working })
	q.quiet("turn/start", 200*time.Millisecond)
	q.quiet("thread/unsubscribe", 50*time.Millisecond)
	s = session(t, after, threadA, "answered", func(s hub.Session) bool { return true })
	if replyState(s, joined.ID) != hub.Delivered || replyState(s, waiting.ID) != hub.Dropped {
		t.Errorf("replies after the restart: %+v", s.Replies)
	}

	q.notify("turn/completed", map[string]any{"threadId": threadA, "turn": map[string]any{"id": turn1, "status": "completed", "items": []any{agentItem("m4", "Fixed; they pass.", "final_answer", at+600)}}})
	q.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": map[string]any{"type": "idle"}})
	session(t, after, threadA, "the turn finished", func(s hub.Session) bool { return s.Status == hub.Idle && s.LastReply == "Fixed; they pass." })
	q.notify("thread/closed", map[string]any{"threadId": threadA})
	absent(t, after, threadA, "closed after the restart")
}

// replyState is the state of the session's reply id, empty when it has none.
func replyState(s hub.Session, id string) hub.ReplyState {
	for _, r := range s.Replies {
		if r.ID == id {
			return r.State
		}
	}
	return ""
}
