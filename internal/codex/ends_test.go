package codex

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// turnN is the id of a turn of threadA's after turn2, the later the greater,
// as Codex's turn ids sort.
func turnN(n int) string { return fmt.Sprintf("01a220a9-6de5-7551-95f4-760cff442%03x", n) }

func inProgress(id string) map[string]any {
	return map[string]any{"id": id, "status": "inProgress", "items": []any{}}
}

// begins tells of threadA's turn starting, as Codex does.
func (p *peer) begins(turn string) {
	p.t.Helper()
	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": active()})
	p.notify("turn/started", map[string]any{"threadId": threadA, "turn": inProgress(turn)})
}

// prompts tells of a prompt entering threadA's turn with a client id.
func (p *peer) prompts(turn, id, clientID, text string) {
	p.t.Helper()
	it := set(userItem(id, text, time.Now().UnixMilli()), "clientId", clientID)
	p.notify("item/started", map[string]any{"threadId": threadA, "turnId": turn, "item": it})
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn, "item": it})
}

// finishes tells of threadA's turn ending as Codex does, the thread's new
// status first: turn/completed carries the status and the fields given.
func (p *peer) finishes(turn, status string, fields ...any) {
	p.t.Helper()
	after := map[string]any{"type": "idle"}
	if status == "failed" {
		after = map[string]any{"type": "systemError"}
	}
	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": after})
	p.notify("turn/completed", map[string]any{"threadId": threadA, "turn": set(map[string]any{"id": turn, "status": status, "error": nil, "items": []any{}}, fields...)})
}

// failure is a failed turn's error as Codex 0.173.0 gives it.
func failure(info any) map[string]any {
	return map[string]any{"message": "it went wrong", "codexErrorInfo": info, "additionalDetails": nil, "misalignment": nil}
}

func answered(text string) []any {
	return []any{agentItem("a-"+text, text, "final_answer", time.Now().UnixMilli())}
}

// owned starts a session on threadA as l asks, answers its first prompt with
// turn1 and returns that prompt as it was sent.
func owned(t *testing.T, a *Adapter, p *peer, l hub.Launch) message {
	t.Helper()
	started := make(chan outcome, 1)
	go func() {
		id, err := a.Start(context.Background(), l)
		started <- outcome{id, err}
	}()
	p.reply(p.expect("thread/start"), map[string]any{"thread": th(threadA)})
	m := p.expect("turn/start")
	p.reply(m, map[string]any{"turn": inProgress(turn1)})
	if o := <-started; o.err != nil || o.id != threadA {
		t.Fatalf("Start = %q, %v", o.id, o.err)
	}
	return m
}

// replied queues text for threadA and answers the turn/start it goes in with
// turn.
func replied(t *testing.T, h *hub.Hub, p *peer, text, turn string) hub.Reply {
	t.Helper()
	r, err := h.Enqueue(threadA, text)
	if err != nil {
		t.Fatal(err)
	}
	m := p.expect("turn/start")
	if param(m, "clientUserMessageId") != r.ID {
		t.Fatalf("turn/start %s for the reply %s", m.Params, r.ID)
	}
	p.reply(m, map[string]any{"turn": inProgress(turn)})
	return r
}

// filed waits until the hub holds n ends of session id, and returns them
// with their text.
func filed(t *testing.T, h *hub.Hub, id string, n int) []hub.Ended {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var got []hub.Ended
	for time.Now().Before(deadline) {
		if got = h.Ends(id); len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s has ends %+v, want %d", id, got, n)
	return nil
}

// still asserts the hub holds n ends of session id throughout d.
func still(t *testing.T, h *hub.Hub, id string, n int, d time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if got := h.Ends(id); len(got) != n {
			t.Fatalf("%s: ends %+v, want %d", what, got, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// is checks an end against want, all but when it was filed.
func is(t *testing.T, got, want hub.Ended) {
	t.Helper()
	at := got.At
	got.At = time.Time{}
	if at.IsZero() || !reflect.DeepEqual(got, want) {
		t.Errorf("end %+v at %v, want %+v", got, at, want)
	}
}

// A session Slorp starts sends its first prompt under the Launch's Message,
// and each turn's end is filed with the status it leaves: the reply that
// began it, its prompt, the answer turn/completed carries and how it ended.
// A failure for policy is a refusal and any other a failure.
func TestEachTurnsEndIsFiledAsTurnCompletedTellsIt(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	first := owned(t, a, p, hub.Launch{Dir: t.TempDir(), Prompt: "build it", Message: "m-first"})
	if param(first, "clientUserMessageId") != "m-first" {
		t.Fatalf("the first prompt went as %s", first.Params)
	}
	p.begins(turn1)
	p.prompts(turn1, "u1", "m-first", "build it")
	p.finishes(turn1, "completed", "items", answered("Built."))
	s := session(t, h, threadA, "the first turn's end", func(s hub.Session) bool { return len(s.Ends) == 1 })
	if s.Status != hub.Idle || s.Ends[0].Turn != turn1 || s.Ends[0].Prompt != "" || s.Ends[0].Answer != "" {
		t.Errorf("the first turn's end shown as %+v with status %s", s.Ends, s.Status)
	}
	is(t, filed(t, h, threadA, 1)[0], hub.Ended{Turn: turn1, Replies: []string{"m-first"}, Prompt: "build it", Answer: "Built.", Outcome: hub.EndAnswered})

	cases := []struct {
		status  string
		fields  []any
		outcome string
		shows   hub.Status
	}{
		{"completed", nil, hub.EndAnswered, hub.Idle},
		{"interrupted", nil, hub.EndInterrupted, hub.Idle},
		{"failed", []any{"error", failure("other")}, hub.EndFailed, hub.Failed},
		{"failed", []any{"error", failure("usageLimitExceeded")}, hub.EndFailed, hub.Failed},
		{"failed", []any{"error", failure(map[string]any{"responseStreamDisconnected": map[string]any{"httpStatusCode": nil}})}, hub.EndFailed, hub.Failed},
		{"failed", []any{"error", failure("cyberPolicy")}, hub.EndRefused, hub.Failed},
		{"failed", []any{"error", failure("bioPolicy")}, hub.EndRefused, hub.Failed},
		{"failed", []any{"error", failure("misalignmentPolicyViolation")}, hub.EndRefused, hub.Failed},
	}
	for i, c := range cases {
		turn := turnN(i)
		r := replied(t, h, p, fmt.Sprintf("try %d", i), turn)
		p.begins(turn)
		p.prompts(turn, fmt.Sprintf("u-%d", i), r.ID, r.Text)
		p.finishes(turn, c.status, c.fields...)
		s := session(t, h, threadA, c.outcome, func(s hub.Session) bool { return len(s.Ends) > 0 && s.Ends[len(s.Ends)-1].Turn == turn })
		if s.Status != c.shows {
			t.Errorf("case %d: status %s with its end, want %s", i, s.Status, c.shows)
		}
		if c.status == "failed" && s.WaitingFor != "it went wrong" {
			t.Errorf("case %d: failure reason %q, want the turn's message", i, s.WaitingFor)
		}
		ends := h.Ends(threadA)
		is(t, ends[len(ends)-1], hub.Ended{Turn: turn, Replies: []string{r.ID}, Prompt: r.Text, Outcome: c.outcome})
	}
	if ends := h.Ends(threadA); len(ends) != hub.EndsKept {
		t.Errorf("%d ends kept, want %d", len(ends), hub.EndsKept)
	}
}

func TestTurnFailureBeforeThreadStatusAndThenRecovery(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	owned(t, a, p, hub.Launch{Dir: t.TempDir(), Prompt: "try it"})
	p.begins(turn1)
	p.prompts(turn1, "u1", "", "try it")
	completion := map[string]any{"threadId": threadA, "turn": map[string]any{
		"id": turn1, "status": "failed", "error": failure("other"),
	}}
	p.notify("turn/completed", completion)
	filed(t, h, threadA, 1)
	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": map[string]any{"type": "systemError"}})
	session(t, h, threadA, "the failed turn's reason", func(s hub.Session) bool {
		return s.Status == hub.Failed && s.WaitingFor == "it went wrong"
	})

	p.begins(turn2)
	p.prompts(turn2, "u2", "", "try again")
	p.finishes(turn2, "failed")
	session(t, h, threadA, "the generic reason for the turn with no error", func(s hub.Session) bool {
		return s.Status == hub.Failed && s.WaitingFor == "Codex reported a system error" && len(s.Ends) == 2
	})

	third := turnN(0)
	p.begins(third)
	p.prompts(third, "u3", "", "try once more")
	p.finishes(third, "completed", "items", answered("Recovered."))
	p.notify("turn/completed", completion)
	p.notify("thread/name/updated", map[string]any{"threadId": threadA, "threadName": "Updated"})
	session(t, h, threadA, "the successful turn after a stale failure", func(s hub.Session) bool {
		return s.Title == "Updated" && s.Status == hub.Idle && s.WaitingFor == "" && s.LastReply == "Recovered."
	})
}

func TestAnUnobservedFailureReadsTheLatestTurn(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA, "status", map[string]any{"type": "systemError"}))
	read := p.expect("thread/turns/list")
	if param(read, "itemsView") != "summary" {
		t.Fatalf("unexpected failure read: %s", read.Params)
	}
	p.reply(read, map[string]any{"data": []any{
		map[string]any{"id": turn1, "status": "failed", "error": failure("other")},
	}})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{
		map[string]any{"turnId": turn1, "item": userItem("u1", "try it", time.Now().UnixMilli())},
	}})
	ready(t, a)
	session(t, h, threadA, "the reason and prompt recovered from history", func(s hub.Session) bool {
		return s.Status == hub.Failed && s.WaitingFor == "it went wrong" && s.LastPrompt == "try it"
	})
	if ends := h.Ends(threadA); len(ends) != 0 {
		t.Fatalf("catch-up reported workflow ends: %+v", ends)
	}
}

// With no Message a first prompt goes under a client id made up for it, and
// the end of its turn names no reply.
func TestAFirstPromptWithNoMessageNamesNoReply(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	first := owned(t, a, p, hub.Launch{Dir: t.TempDir(), Prompt: "build it"})
	id := param(first, "clientUserMessageId")
	if id == "" {
		t.Fatalf("the first prompt went with no client id: %s", first.Params)
	}
	p.begins(turn1)
	p.prompts(turn1, "u1", id, "build it")
	p.finishes(turn1, "completed", "items", answered("Built."))
	is(t, filed(t, h, threadA, 1)[0], hub.Ended{Turn: turn1, Prompt: "build it", Answer: "Built.", Outcome: hub.EndAnswered})
}

// A turn names only the messages Slorp sent into it, not a terminal's: a
// terminal's own prompt names none, and a turn two replies and a terminal's
// prompt entered names both replies, in order, and is joined.
func TestATurnNamesOnlySlorpsMessagesAndIsJoinedWhenAnotherEnters(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	owned(t, a, p, hub.Launch{Dir: t.TempDir(), Prompt: "build it", Message: "m-first"})
	p.begins(turn1)
	p.prompts(turn1, "u1", "m-first", "build it")
	p.finishes(turn1, "completed", "items", answered("Built."))
	filed(t, h, threadA, 1)

	typed := turnN(1)
	p.begins(typed)
	p.prompts(typed, "u2", "tui-2", "look around")
	p.finishes(typed, "completed", "items", answered("Looked."))
	is(t, filed(t, h, threadA, 2)[1], hub.Ended{Turn: typed, Prompt: "look around", Answer: "Looked.", Outcome: hub.EndAnswered})

	joined := turnN(2)
	first := replied(t, h, p, "fix it", joined)
	p.begins(joined)
	p.prompts(joined, "u3", first.ID, "fix it")
	second := replied(t, h, p, "and test it", joined)
	p.prompts(joined, "u4", second.ID, "and test it")
	p.prompts(joined, "u5", "tui-5", "and commit")
	p.finishes(joined, "completed", "items", answered("All three."))
	is(t, filed(t, h, threadA, 3)[2], hub.Ended{Turn: joined, Replies: []string{first.ID, second.ID}, Joined: true, Prompt: "fix it", Answer: "All three.", Outcome: hub.EndAnswered})
}

// A compaction is a turn of its own with no prompt: its end names no reply
// and has no answer, and not the turn before's.
func TestACompactionsTurnIsFiledWithNoReplyAndNoAnswer(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	owned(t, a, p, hub.Launch{Dir: t.TempDir(), Prompt: "build it", Message: "m-first"})
	p.begins(turn1)
	p.prompts(turn1, "u1", "m-first", "build it")
	p.finishes(turn1, "completed", "items", answered("Built."))
	filed(t, h, threadA, 1)

	compacted := turnN(1)
	p.begins(compacted)
	now := time.Now().UnixMilli()
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": compacted, "item": map[string]any{"type": "contextCompaction", "id": "c1", "startedAtMs": now, "completedAtMs": now}})
	p.finishes(compacted, "completed")
	is(t, filed(t, h, threadA, 2)[1], hub.Ended{Turn: compacted, Outcome: hub.EndAnswered})
}

// A turn's end heard again after a reconnect is not filed again, and the
// next turn's is.
func TestATurnsEndHeardAgainAfterAReconnectIsFiledOnce(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f, func(a *Adapter) { a.Silence, a.Linger = 5*time.Second, time.Minute })
	p := f.accept()
	p.working(threadA)
	p.begins(turn2)
	p.prompts(turn2, "u2", "tui-2", "look around")
	p.finishes(turn2, "completed", "items", answered("Looked."))
	is(t, filed(t, h, threadA, 1)[0], hub.Ended{Turn: turn2, Prompt: "look around", Answer: "Looked.", Outcome: hub.EndAnswered})

	p.ws.CloseNow()
	q := f.accept()
	q.connect(th(threadA))
	q.reply(q.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	q.notify("turn/completed", map[string]any{"threadId": threadA, "turn": map[string]any{"id": turn2, "status": "completed", "error": nil, "items": answered("Looked.")}})
	q.quiet("thread/turns/list", 200*time.Millisecond)
	still(t, h, threadA, 1, 100*time.Millisecond, "the end heard again")

	next := turnN(0)
	q.begins(next)
	q.prompts(next, "u3", "tui-3", "and again")
	q.finishes(next, "completed", "items", answered("Again."))
	ends := filed(t, h, threadA, 2)
	if len(ends) != 2 || ends[0].Turn != turn2 || ends[1].Turn != next {
		t.Errorf("ends %+v", ends)
	}
}

// A turn whose start Slorp did not hear, having subscribed part-way through
// it, has its prompts read back whole when it ends, newest turn first until
// it is found; the end of a later turn waits for it, so ends are filed in
// the order their turns ended.
func TestATurnWhoseStartWasNotHeardIsReadBack(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f, func(a *Adapter) { a.Linger = time.Minute })
	p := f.accept()
	p.working(threadA)
	r := replied(t, h, p, "and the tests", turn1)
	p.prompts(turn1, "u2", r.ID, "and the tests")
	p.finishes(turn1, "completed", "items", answered("Both done."))
	read := p.expect("thread/turns/list")
	if param(read, "itemsView") != "full" || param(read, "sortDirection") != "desc" || param(read, "threadId") != threadA {
		t.Fatalf("the turn read back with %s", read.Params)
	}

	p.begins(turn2)
	p.prompts(turn2, "u3", "tui-3", "now commit")
	p.finishes(turn2, "completed", "items", answered("Committed."))
	still(t, h, threadA, 0, 150*time.Millisecond, "a later turn's end while an earlier one's is read")

	now := time.Now().UnixMilli()
	p.reply(read, map[string]any{"data": []any{map[string]any{"id": turn2, "status": "completed", "items": []any{
		set(userItem("u3", "now commit", now), "clientId", "tui-3"), agentItem("a-c", "Committed.", "final_answer", now)}}}, "nextCursor": "older"})
	again := p.expect("thread/turns/list")
	if param(again, "cursor") != "older" {
		t.Fatalf("the next page read with %s", again.Params)
	}
	p.reply(again, map[string]any{"data": []any{map[string]any{"id": turn1, "status": "completed", "items": []any{
		set(userItem("u1", "fix the build", now), "clientId", "tui-1"),
		map[string]any{"type": "commandExecution", "id": "c1", "status": "completed", "command": "make", "cwd": "/work"},
		set(userItem("u2", "and the tests", now), "clientId", r.ID),
		agentItem("a-b", "Both done.", "final_answer", now)}}}, "nextCursor": nil})
	ends := filed(t, h, threadA, 2)
	is(t, ends[0], hub.Ended{Turn: turn1, Replies: []string{r.ID}, Joined: true, Prompt: "fix the build", Answer: "Both done.", Outcome: hub.EndAnswered})
	is(t, ends[1], hub.Ended{Turn: turn2, Prompt: "now commit", Answer: "Committed.", Outcome: hub.EndAnswered})
}

// A turn whose start was heard before a reconnect, ending after it, has its
// prompts read back: one may have entered it while Slorp was away.
func TestATurnRunningAcrossAReconnectIsReadBack(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f, func(a *Adapter) { a.Silence, a.Linger = 5*time.Second, time.Minute })
	p := f.accept()
	p.working(threadA)
	p.begins(turn2)
	p.prompts(turn2, "u1", "tui-1", "fix the build")
	p.ws.CloseNow()

	q := f.accept()
	q.working(threadA)
	q.finishes(turn2, "completed", "items", answered("Fixed."))
	now := time.Now().UnixMilli()
	q.reply(q.expect("thread/turns/list"), map[string]any{"data": []any{map[string]any{"id": turn2, "status": "completed", "items": []any{
		set(userItem("u1", "fix the build", now), "clientId", "tui-1"),
		set(userItem("u2", "and the tests", now), "clientId", "tui-2"),
		agentItem("a1", "Fixed.", "final_answer", now)}}}, "nextCursor": nil})
	is(t, filed(t, h, threadA, 1)[0], hub.Ended{Turn: turn2, Joined: true, Prompt: "fix the build", Answer: "Fixed.", Outcome: hub.EndAnswered})
}

// Nothing is filed for a turn read back that cannot be told: one whose read
// fails, one not found, and one with a prompt from before Slorp began under
// a client id Slorp has not sent, which may be its own from before. Each
// lets the ends after it be filed.
func TestATurnThatCannotBeToldIsNotFiled(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f, func(a *Adapter) { a.Linger = time.Minute })
	p := f.accept()
	p.working(threadA)
	before := time.Now().Add(-time.Hour).UnixMilli()

	p.finishes(turn1, "completed", "items", answered("Done before."))
	p.reply(p.expect("thread/turns/list"), map[string]any{"data": []any{map[string]any{"id": turn1, "status": "completed", "items": []any{
		set(userItem("u1", "from before", before), "clientId", "reply-from-before"), agentItem("a1", "Done before.", "final_answer", before)}}}, "nextCursor": nil})

	p.finishes(turn2, "completed")
	p.fail(p.expect("thread/turns/list"), "the thread is busy")

	gone := turnN(0)
	p.finishes(gone, "completed")
	p.reply(p.expect("thread/turns/list"), map[string]any{"data": []any{map[string]any{"id": turn2, "status": "completed", "items": []any{}}}, "nextCursor": "older"})
	p.quiet("thread/turns/list", 100*time.Millisecond)

	next := turnN(1)
	p.begins(next)
	p.prompts(next, "u4", "tui-4", "carry on")
	p.finishes(next, "completed", "items", answered("Carried on."))
	is(t, filed(t, h, threadA, 1)[0], hub.Ended{Turn: next, Prompt: "carry on", Answer: "Carried on.", Outcome: hub.EndAnswered})
	still(t, h, threadA, 1, 100*time.Millisecond, "turns that could not be told")
}
