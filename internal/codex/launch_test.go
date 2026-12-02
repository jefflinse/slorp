package codex

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// starts runs Starts in the background, each outcome on the channel.
func starts(t *testing.T, a *Adapter, ctx context.Context) (func(), chan outcome) {
	done := make(chan outcome, 4)
	return func() {
		go func() {
			id, err := a.Start(ctx, hub.Launch{Dir: t.TempDir(), Prompt: "go"})
			done <- outcome{id, err}
		}()
	}, done
}

// A Start Codex refuses, and one whose connection goes, let the next go, and
// a thread heard while the refused one was out is someone else's session.
func TestAFailedStartLetsTheNextGo(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	start, started := starts(t, a, context.Background())

	start()
	m := p.expect("thread/start")
	p.notify("thread/started", map[string]any{"thread": th(threadB)})
	p.fail(m, "no such model")
	if o := <-started; o.err == nil || !strings.Contains(o.err.Error(), "no such model") {
		t.Fatalf("a refused Start = %q, %v", o.id, o.err)
	}
	if s := session(t, h, threadB, "a thread heard while the refused Start was out", func(hub.Session) bool { return true }); s.Job != "" {
		t.Errorf("taken as Slorp's: %+v", s)
	}

	start()
	p.expect("thread/start")
	p.ws.CloseNow()
	if o := <-started; o.err == nil {
		t.Fatalf("a Start whose connection went = %q", o.id)
	}
	q := f.accept()
	q.connect()
	ready(t, a)
	start()
	q.expect("thread/start")
}

// A Start whose answer never comes lets go of each thread held meanwhile to
// learn whose it is: its own is never a session, even when the answer comes
// late, and another client's is. With none held, the connection is replaced.
func TestAStartWithNoAnswerFindsOutWhatItStarted(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f, func(a *Adapter) { a.CallTimeout = 300 * time.Millisecond })
	p := f.accept()
	p.connect()
	ready(t, a)
	start, started := starts(t, a, context.Background())

	start()
	m := p.expect("thread/start")
	p.notify("thread/started", map[string]any{"thread": th(threadA)})
	p.notify("thread/started", map[string]any{"thread": th(threadB)})
	p.reply(p.expectFor("thread/unsubscribe", threadA), map[string]any{"status": "unsubscribed"})
	p.reply(p.expectFor("thread/unsubscribe", threadB), map[string]any{"status": "notSubscribed"})
	p.reply(p.expect("thread/loaded/list"), map[string]any{"data": []string{threadA, threadB}, "nextCursor": nil})
	if o := <-started; o.err == nil {
		t.Fatalf("Start = %q with no answer", o.id)
	}
	if s := session(t, h, threadB, "another client's thread", func(hub.Session) bool { return true }); s.Job != "" {
		t.Errorf("taken as Slorp's: %+v", s)
	}
	p.reply(m, map[string]any{"thread": th(threadA)})
	never(t, h, threadA, 200*time.Millisecond, "the thread the unanswered Start made")
	p.quiet("turn/start", 10*time.Millisecond)

	start()
	p.expect("thread/start")
	p.reply(p.expect("thread/loaded/list"), map[string]any{"data": []string{threadA, threadB}, "nextCursor": nil})
	if o := <-started; o.err == nil {
		t.Fatalf("Start = %q with no answer", o.id)
	}
	f.accept()
}

// A thread whose Start cannot be saved is let go of, and is never a session.
func TestAStartThatCannotBeSavedLetsItsThreadGo(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	start, started := starts(t, a, hub.WithLaunchCheckpoint(context.Background(), func(string) error { return errors.New("the journal is full") }))
	start()
	p.reply(p.expect("thread/start"), map[string]any{"thread": th(threadA)})
	p.reply(p.expectFor("thread/unsubscribe", threadA), map[string]any{"status": "unsubscribed"})
	if o := <-started; !errors.Is(o.err, hub.ErrLifecycleUnknown) {
		t.Fatalf("Start = %q, %v", o.id, o.err)
	}
	never(t, h, threadA, 200*time.Millisecond, "a thread whose Start could not be saved")
	p.quiet("turn/start", 10*time.Millisecond)
}

// Slorp's own session closes once the app server has been gone longer than
// Silence.
func TestSlorpsOwnSessionClosesWhenTheAppServerStaysAway(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	start, _ := starts(t, a, context.Background())
	start()
	p.reply(p.expect("thread/start"), map[string]any{"thread": th(threadA)})
	p.reply(p.expect("turn/start"), map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	session(t, h, threadA, "started", func(s hub.Session) bool { return s.Job != "" })
	f.stop()
	p.ws.CloseNow()
	absent(t, h, threadA, "Slorp's own, with the app server gone")
}
