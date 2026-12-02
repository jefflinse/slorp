package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
)

// recordedStream reads the streamed turn recorded from Codex 0.172.0: every
// notification its subscriber received for the thread, in order.
func recordedStream(t *testing.T) []message {
	t.Helper()
	file, err := os.Open("testdata/stream-0.172.0.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var frames []message
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var rec struct {
			Message message `json:"message"`
		}
		if err := json.Unmarshal(lines.Bytes(), &rec); err != nil {
			t.Fatalf("frame: %v", err)
		}
		frames = append(frames, rec.Message)
	}
	return frames
}

// The recorded turn opens its agent message empty, and the pieces that
// follow, joined, are the text the message completes with.
func TestRecordedStreamJoinsToItsMessage(t *testing.T) {
	var opened, completed *item
	var joined string
	pieces := 0
	for _, m := range recordedStream(t) {
		switch m.Method {
		case "item/started", "item/completed":
			var ev itemEvent
			if err := json.Unmarshal(m.Params, &ev); err != nil {
				t.Fatalf("%s: %v", m.Method, err)
			}
			if ev.Item.Type != itemAgent {
				continue
			}
			if m.Method == "item/started" {
				opened = &ev.Item
			} else {
				completed = &ev.Item
			}
		case "item/agentMessage/delta":
			var ev deltaEvent
			if err := json.Unmarshal(m.Params, &ev); err != nil {
				t.Fatalf("%s: %v", m.Method, err)
			}
			if opened == nil || completed != nil || ev.ItemID != opened.ID || ev.ThreadID == "" || ev.TurnID == "" {
				t.Fatalf("piece %d is %+v, outside its message %+v", pieces, ev, opened)
			}
			joined += ev.Delta
			pieces++
		}
	}
	if opened == nil || completed == nil {
		t.Fatalf("message opened %v, completed %v", opened != nil, completed != nil)
	}
	if opened.Text != "" || pieces < 2 || completed.ID != opened.ID || completed.Text != joined {
		t.Errorf("opened with %q, %d pieces joined to %q, completed with %q", opened.Text, pieces, joined, completed.Text)
	}
}

// opening is an agent message as its item/started tells of it.
func opening(id, text string) map[string]any {
	return map[string]any{"type": "agentMessage", "id": id, "text": text, "phase": "commentary", "startedAtMs": 1795844400200, "completedAtMs": nil}
}

// midTurn is a peer whose thread id is on the page, subscribed to, and at
// work on turn2, which a prompt has begun.
func midTurn(t *testing.T, f *fake, h *hub.Hub, id string) *peer {
	t.Helper()
	p := f.accept()
	p.working(id)
	p.notify("turn/started", map[string]any{"threadId": id, "turn": map[string]any{"id": turn2, "status": "inProgress", "startedAt": 1795844400, "items": []any{}}})
	p.notify("item/completed", map[string]any{"threadId": id, "turnId": turn2, "item": userItem("u2", "now the tests", 1795844400100)})
	session(t, h, id, "prompted", func(s hub.Session) bool { return s.LastPrompt == "now the tests" })
	return p
}

func (p *peer) opens(thread, id, text string) {
	p.notify("item/started", map[string]any{"threadId": thread, "turnId": turn2, "item": opening(id, text)})
}

func (p *peer) piece(thread, id, text string) {
	p.notify("item/agentMessage/delta", map[string]any{"threadId": thread, "turnId": turn2, "itemId": id, "delta": text})
}

func (p *peer) completes(thread, id, text string) {
	p.notify("item/completed", map[string]any{"threadId": thread, "turnId": turn2, "item": agentItem(id, text, "commentary", 1795844400200)})
}

// saying is what a session is saying, each block as its key and text.
func saying(s hub.Session) []string {
	out := []string{}
	for _, b := range s.Saying {
		out = append(out, b.Key+"="+b.Text)
	}
	return out
}

// settled waits until the adapter has taken everything p has sent so far,
// and returns the session as it then is.
func settled(t *testing.T, p *peer, h *hub.Hub, id string) hub.Session {
	t.Helper()
	p.ids++
	tokens := 1000 + p.ids
	p.notify("thread/tokenUsage/updated", map[string]any{"threadId": id, "tokenUsage": map[string]any{
		"total": map[string]any{"inputTokens": 1, "cachedInputTokens": 0, "cacheWriteInputTokens": 0, "outputTokens": 1, "totalTokens": 2},
		"last":  map[string]any{"inputTokens": 1, "cachedInputTokens": 0, "cacheWriteInputTokens": 0, "outputTokens": 1, "totalTokens": tokens}, "modelContextWindow": 258400}})
	return session(t, h, id, "settled", func(s hub.Session) bool { return s.ContextTokens == tokens })
}

func TestAnAgentMessageIsShownAsItIsWritten(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := midTurn(t, f, h, threadA)

	// Every state of the session the hub announces, from here on.
	ticks, cancel := h.Subscribe()
	defer cancel()
	seen, stop := make(chan []hub.Session, 1), make(chan struct{})
	go func() {
		var all []hub.Session
		for {
			select {
			case <-ticks:
				all = append(all, h.Sessions()...)
			case <-stop:
				seen <- all
				return
			}
		}
	}()

	p.opens(threadA, "m1", "")
	p.piece(threadA, "m1", "Running ")
	p.piece(threadA, "m1", "the ")
	session(t, h, threadA, "half said", func(s hub.Session) bool { return slices.Equal(saying(s), []string{"m1=Running the"}) })
	p.piece(threadA, "m1", "tests.")
	if s := session(t, h, threadA, "all but said", func(s hub.Session) bool { return slices.Equal(saying(s), []string{"m1=Running the tests."}) }); len(s.Said) != 0 {
		t.Errorf("a message still being written is among what was said: %q", s.Said)
	}
	p.completes(threadA, "m1", "Running the tests.")
	if s := session(t, h, threadA, "said", func(s hub.Session) bool { return slices.Equal(s.Said, []string{"Running the tests."}) }); len(s.Saying) != 0 {
		t.Errorf("a message that was said is still being said: %q", saying(s))
	}

	// A message that arrives whole is said at once, as it was before.
	p.opens(threadA, "m2", "They pass.")
	if s := session(t, h, threadA, "said whole", func(s hub.Session) bool { return len(s.Said) == 2 }); len(s.Saying) != 0 {
		t.Errorf("a message that arrived whole is being said: %q", saying(s))
	}

	close(stop)
	begun := false
	for _, s := range <-seen {
		block, entry := len(s.Saying) > 0, slices.Contains(s.Said, "Running the tests.")
		if begun = begun || block; begun && block == entry {
			t.Errorf("the hub announced the message as both being said and said, or as neither: saying %q, said %q", saying(s), s.Said)
		}
	}
	if !begun {
		t.Error("the hub never announced the message as being said")
	}
}

func TestOnlyAMessageHeardFromItsStartIsShownAsItIsWritten(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	// The thread's catch-up read tells of a message already being written.
	p.connect(th(threadA, "status", active()), th(threadC, "parentThreadId", threadA, "status", active()))
	p.reply(p.expectFor("thread/items/list", threadA), map[string]any{"data": []any{
		map[string]any{"turnId": turn2, "item": opening("m0", "")},
		map[string]any{"turnId": turn2, "item": userItem("u2", "now the tests", 1795844400100)},
	}, "nextCursor": nil})
	p.reply(p.expectFor("thread/resume", threadA), map[string]any{"thread": th(threadA, "status", active())})
	p.reply(p.expectFor("thread/items/list", threadA), map[string]any{"data": []any{}, "nextCursor": nil})
	session(t, h, threadA, "prompted", func(s hub.Session) bool { return s.LastPrompt == "now the tests" })

	p.piece(threadA, "m0", "joined half-way")
	p.piece(threadA, "m9", "never opened")
	p.opens(threadC, "c1", "")
	p.piece(threadC, "c1", "a subagent's")
	if s := settled(t, p, h, threadA); len(s.Saying) != 0 {
		t.Fatalf("a message not heard from its start, one never opened or a subagent's is being said: %q", saying(s))
	}
	a.do(context.Background(), func() {
		child := a.threads[threadC]
		if child == nil || len(child.tx.telling(a.gen)) != 1 {
			t.Fatal("the subagent's message is not known as one being written")
		}
		if kept := child.tx.telling(a.gen)[0].told; kept != "" {
			t.Errorf("%q is kept of a subagent's message, which is never sent on", kept)
		}
	})
	p.completes(threadA, "m0", "All of it, joined half-way")
	session(t, h, threadA, "said", func(s hub.Session) bool { return slices.Equal(s.Said, []string{"All of it, joined half-way"}) })

	p.opens(threadA, "m1", "")
	p.piece(threadA, "m1", "One.")
	p.completes(threadA, "m1", "One.")
	p.piece(threadA, "m1", " And more, too late.")
	if s := settled(t, p, h, threadA); len(s.Saying) != 0 || !slices.Equal(s.Said, []string{"All of it, joined half-way", "One."}) {
		t.Errorf("after a piece of a finished message: saying %q, said %q", saying(s), s.Said)
	}
}

func TestAReconnectLeavesNothingHalfSaid(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := midTurn(t, f, h, threadA)
	p.opens(threadA, "m1", "")
	p.piece(threadA, "m1", "Running ")
	session(t, h, threadA, "half said", func(s hub.Session) bool { return len(s.Saying) == 1 })

	p.ws.CloseNow()
	q := f.accept()
	q.working(threadA)
	session(t, h, threadA, "reconnected", func(s hub.Session) bool { return len(s.Saying) == 0 })
	q.piece(threadA, "m1", "the tests.")
	if s := settled(t, q, h, threadA); len(s.Saying) != 0 {
		t.Errorf("a message begun on another connection is being said: %q", saying(s))
	}
	q.completes(threadA, "m1", "Running the tests.")
	session(t, h, threadA, "said", func(s hub.Session) bool { return slices.Equal(s.Said, []string{"Running the tests."}) })
}

func TestATurnThatEndsLeavesNothingHalfSaid(t *testing.T) {
	for _, status := range []string{"interrupted", "failed"} {
		t.Run(status, func(t *testing.T) {
			f := newFake(t)
			_, h := adapter(t, f)
			p := midTurn(t, f, h, threadA)
			p.opens(threadA, "m1", "")
			p.piece(threadA, "m1", "Running ")
			session(t, h, threadA, "half said", func(s hub.Session) bool { return len(s.Saying) == 1 })
			p.notify("turn/completed", map[string]any{"threadId": threadA, "turn": map[string]any{"id": turn2, "status": status, "items": []any{}}})
			session(t, h, threadA, "a turn "+status, func(s hub.Session) bool { return len(s.Saying) == 0 })
			p.piece(threadA, "m1", "the tests.")
			if s := settled(t, p, h, threadA); len(s.Saying) != 0 {
				t.Errorf("after a turn %s, a piece of its message is being said: %q", status, saying(s))
			}
		})
	}
}

func TestWhatTheHubDoesNotHoldOfAMessageIsSentWhole(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := midTurn(t, f, h, threadA)
	p.opens(threadA, "m1", "")
	p.piece(threadA, "m1", "Running ")
	session(t, h, threadA, "half said", func(s hub.Session) bool { return len(s.Saying) == 1 })
	h.Apply(Agent, threadA, func(s *hub.Session) { s.Saying = nil })
	p.piece(threadA, "m1", "the tests.")
	session(t, h, threadA, "said whole again", func(s hub.Session) bool { return slices.Equal(saying(s), []string{"m1=Running the tests."}) })
	p.piece(threadA, "m1", " All of them.")
	session(t, h, threadA, "and added to", func(s hub.Session) bool {
		return slices.Equal(saying(s), []string{"m1=Running the tests. All of them."})
	})

	// A message longer than the hub holds is sent no more, and is said when it ends.
	long := strings.Repeat("x", hub.SayingLimit)
	p.piece(threadA, "m1", long)
	session(t, h, threadA, "too long", func(s hub.Session) bool { return len(s.Saying) == 0 })
	p.piece(threadA, "m1", " More.")
	if s := settled(t, p, h, threadA); len(s.Saying) != 0 {
		t.Errorf("a message grown too long is being said again: %d bytes", len(s.Saying[0].Text))
	}
	p.completes(threadA, "m1", "Running the tests. All of them."+long+" More.")
	session(t, h, threadA, "said", func(s hub.Session) bool { return len(s.Said) == 1 && strings.HasSuffix(s.Said[0], "x More.") })
}

func TestTheRecordedStreamIsShownAsItIsWritten(t *testing.T) {
	frames := recordedStream(t)
	var first struct {
		ThreadID string `json:"threadId"`
	}
	for _, m := range frames {
		if json.Unmarshal(m.Params, &first); first.ThreadID != "" {
			break
		}
	}
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.working(first.ThreadID)
	session(t, h, first.ThreadID, "listed", func(hub.Session) bool { return true })

	pieces, whole := 0, ""
	for _, m := range frames {
		p.notify(m.Method, m.Params)
		if m.Method != "item/agentMessage/delta" {
			continue
		}
		var ev deltaEvent
		if err := json.Unmarshal(m.Params, &ev); err != nil {
			t.Fatal(err)
		}
		pieces, whole = pieces+1, whole+ev.Delta
		want := []string{ev.ItemID + "=" + strings.TrimSpace(whole)}
		session(t, h, first.ThreadID, "piece "+string(rune('0'+pieces)), func(s hub.Session) bool { return slices.Equal(saying(s), want) })
	}
	s := session(t, h, first.ThreadID, "said", func(s hub.Session) bool { return len(s.Said) == 1 })
	if s.Said[0] != strings.TrimSpace(whole) || len(s.Saying) != 0 || pieces < 2 {
		t.Errorf("after %d pieces joining to %q: said %q, saying %q", pieces, whole, s.Said, saying(s))
	}
}
