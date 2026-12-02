package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/testdb"
)

// told posts what Claude Code's plugin tells of a session's turn.
func (f *fixture) told(body string) {
	f.t.Helper()
	if code := f.post("/api/bridge/event", body); code != http.StatusNoContent {
		f.t.Fatalf("event %s = %d", body, code)
	}
}

// lastEnd returns the latest record of how one of a session's turns ended.
func (f *fixture) lastEnd(id string) hub.Ended {
	f.t.Helper()
	ends := f.hub.Ends(id)
	if len(ends) == 0 {
		f.t.Fatalf("session %s has no turn ends", id)
	}
	return ends[len(ends)-1]
}

func TestATurnsEndIsFiledAsTheAgentTold(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	for i, c := range []struct{ reason, outcome string }{
		{"answer", hub.EndAnswered}, {"aborted", hub.EndInterrupted}, {"refusal", hub.EndRefused}, {"error", hub.EndFailed}, {"unheard of", hub.EndFailed},
	} {
		turn := fmt.Sprint("t", i)
		f.told(`{"sessionId":"s1","type":"turn.start","text":"ask ` + turn + `","turnId":"` + turn + `"}`)
		f.told(`{"sessionId":"s1","type":"turn.complete","text":"said ` + turn + `","turnId":"` + turn + `","reason":"` + c.reason + `"}`)
		got := f.lastEnd("s1")
		if got.Turn != turn || got.Outcome != c.outcome || got.Prompt != "ask "+turn || got.Answer != "said "+turn || len(got.Replies) != 0 || got.Joined || time.Since(got.At) > time.Minute {
			t.Errorf("a turn ended %q is filed as %+v, want %s with its prompt and answer", c.reason, got, c.outcome)
		}
	}
	shown := f.state().Sessions[0].Ends
	if len(shown) != 5 || shown[0].Turn != "t0" || shown[4].Outcome != hub.EndFailed || shown[2].Outcome != hub.EndRefused {
		t.Fatalf("the snapshot's ends = %+v, want all five, the latest last", shown)
	}
	for _, e := range shown {
		if e.Prompt != "" || e.Answer != "" {
			t.Errorf("the snapshot carries a turn end's text: %+v", e)
		}
	}
}

func TestTheRouteCutsWhatBeganATurn(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	long := "  " + strings.Repeat("é", hub.PromptLimit+10) + "  "
	body, _ := json.Marshal(map[string]string{"sessionId": "s1", "type": "turn.start", "text": long, "turnId": "t1"})
	f.told(string(body))
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"done","turnId":"t1","reason":"answer"}`)
	if got := f.lastEnd("s1").Prompt; got != strings.Repeat("é", hub.PromptLimit) {
		t.Errorf("the record's prompt is %d runes, want the first %d of it less the space round it", utf8.RuneCountInString(got), hub.PromptLimit)
	}
	if got := f.state().Sessions[0].LastPrompt; got != long {
		t.Errorf("LastPrompt is %d runes, want it whole as before", utf8.RuneCountInString(got))
	}

	b := newTurnBook()
	b.start("s1", "t1", long, "")
	if got := b.logs["s1"].started[0].prompt; utf8.RuneCountInString(got) != hub.PromptLimit {
		t.Errorf("the book holds %d runes of what began a turn, want %d", utf8.RuneCountInString(got), hub.PromptLimit)
	}
}

func TestATurnNamesTheReplyThatBeganIt(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	f.told(`{"sessionId":"s1","type":"turn.start","text":"carry on","turnId":"t1","reply":"r1"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"carried","turnId":"t1","reason":"answer"}`)
	if got := f.lastEnd("s1"); !slices.Equal(got.Replies, []string{"r1"}) || got.Prompt != "carry on" || got.Outcome != hub.EndAnswered {
		t.Errorf("a turn a reply began is filed as %+v, want it to name the reply", got)
	}
	f.told(`{"sessionId":"s1","type":"turn.start","text":"carry on","turnId":"t2"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"again","turnId":"t2","reason":"answer"}`)
	if got := f.lastEnd("s1"); len(got.Replies) != 0 {
		t.Errorf("a turn no reply began names %q", got.Replies)
	}
	if shown := f.state().Sessions[0].Ends; !slices.Equal(shown[0].Replies, []string{"r1"}) {
		t.Errorf("the snapshot's first end names %q, want the reply", shown[0].Replies)
	}
}

func TestATurnAnotherMessageJoinedSaysSo(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	f.told(`{"sessionId":"s1","type":"turn.start","text":"look","turnId":"t1","reply":"r1"}`)
	f.told(`{"sessionId":"s1","type":"turn.join","turnId":"t1"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"looked","turnId":"t1","reason":"answer"}`)
	if got := f.lastEnd("s1"); !got.Joined || !slices.Equal(got.Replies, []string{"r1"}) || got.Prompt != "look" {
		t.Errorf("a turn joined is filed as %+v, want it joined, with its reply and prompt", got)
	}
	f.told(`{"sessionId":"s1","type":"turn.start","text":"again","turnId":"t2"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"done","turnId":"t2","reason":"answer"}`)
	if got := f.lastEnd("s1"); got.Joined {
		t.Errorf("the next turn is filed joined: %+v", got)
	}
	f.told(`{"sessionId":"s1","type":"turn.join","turnId":"t3"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"","turnId":"t3","reason":"answer"}`)
	if got := f.lastEnd("s1"); got.Turn != "t3" || !got.Joined || got.Prompt != "" {
		t.Errorf("a turn joined whose start was not heard is filed as %+v", got)
	}
	if shown := f.state().Sessions[0].Ends; !shown[0].Joined || shown[1].Joined {
		t.Errorf("the snapshot's ends = %+v, want the first joined and the second not", shown)
	}
}

func TestATurnWhoseStartWasNotHeardIsStillFiled(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"half","turnId":"t9","reason":"aborted"}`)
	if got := f.lastEnd("s1"); got.Turn != "t9" || got.Outcome != hub.EndInterrupted || got.Answer != "half" || got.Prompt != "" || len(got.Replies) != 0 {
		t.Errorf("a completion with no start heard is filed as %+v, want it with no prompt and no replies", got)
	}
}

func TestTwoTurnsEndingBackToBackEachLeaveARecord(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	f.told(`{"sessionId":"s1","type":"turn.start","text":"one","turnId":"t1","reply":"r1"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"first","turnId":"t1","reason":"answer"}`)
	f.told(`{"sessionId":"s1","type":"turn.start","text":"","turnId":"t2"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"","turnId":"t2","reason":"answer"}`)
	ends := f.hub.Ends("s1")
	if len(ends) != 2 || ends[0].Turn != "t1" || ends[1].Turn != "t2" || ends[0].Answer != "first" || !slices.Equal(ends[0].Replies, []string{"r1"}) || len(ends[1].Replies) != 0 {
		t.Errorf("ends = %+v, want both turns, each with its own", ends)
	}
}

func TestAnEmptyFinalMessageLeavesAnEmptyAnswer(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	f.told(`{"sessionId":"s1","type":"turn.start","text":"one","turnId":"t1"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"first","turnId":"t1","reason":"answer"}`)
	f.told(`{"sessionId":"s1","type":"turn.start","text":"two","turnId":"t2"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"","turnId":"t2","reason":"answer"}`)
	if got := f.lastEnd("s1"); got.Turn != "t2" || got.Answer != "" || got.Outcome != hub.EndAnswered {
		t.Errorf("a turn whose final message is empty is filed as %+v, want an empty answer", got)
	}
	if got := f.state().Sessions[0].LastReply; got != "first" {
		t.Errorf("LastReply = %q, want it left as the turn before left it", got)
	}
}

func TestAnOldPluginFilesNoRecordAndChangesNothingElse(t *testing.T) {
	f := newFixture(t)
	f.connect("old")
	f.connect("new")
	f.connect("ses_oc")
	type seen struct {
		status                hub.Status
		lastPrompt, lastReply string
	}
	of := func(id string) seen {
		for _, s := range f.state().Sessions {
			if s.ID == id {
				return seen{s.Status, s.LastPrompt, s.LastReply}
			}
		}
		t.Fatalf("no session %s", id)
		return seen{}
	}
	for i, e := range []struct{ old, extra string }{
		{`"type":"turn.start","text":"fix it"`, `,"turnId":"t1"`},
		{`"type":"turn.complete","text":"Fixed."`, `,"turnId":"t1","reason":"answer"`},
		{`"type":"turn.start","text":"again"`, `,"turnId":"t2","reply":"r1"`},
		{`"type":"turn.join"`, `,"turnId":"t2"`},
		{`"type":"turn.complete","text":""`, `,"turnId":"t2","reason":"error"`},
	} {
		f.told(`{"sessionId":"old",` + e.old + `}`)
		f.told(`{"sessionId":"new",` + e.old + e.extra + `}`)
		f.told(`{"agent":"opencode","sessionId":"ses_oc",` + e.old + e.extra + `}`)
		if o, n := of("old"), of("new"); o != n {
			t.Errorf("after event %d an old plugin's session reads %+v and a new one's %+v, want them alike", i, o, n)
		}
	}
	if got := f.hub.Ends("old"); len(got) != 0 {
		t.Errorf("an old plugin's events filed %+v", got)
	}
	if got := f.hub.Ends("ses_oc"); len(got) != 0 {
		t.Errorf("OpenCode's events filed %+v through Claude Code's route", got)
	}
	if got := f.hub.Ends("new"); len(got) != 2 {
		t.Errorf("a new plugin's events filed %+v, want both turns", got)
	}
	if got := of("old"); got.status != hub.Idle || got.lastReply != "Fixed." || got.lastPrompt != "again" {
		t.Errorf("an old plugin's session reads %+v", got)
	}
}

func TestAnEndIsFiledInTheApplyThatSetsTheStatus(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		done = make(chan struct{})
		bad  []string
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				for _, s := range f.hub.Sessions() {
					if s.ID != "s1" || s.Status != hub.Idle || s.LastPrompt == "" {
						continue
					}
					if len(s.Ends) == 0 || s.Ends[len(s.Ends)-1].Turn != s.LastPrompt {
						mu.Lock()
						bad = append(bad, fmt.Sprintf("idle after %s with ends %+v", s.LastPrompt, s.Ends))
						mu.Unlock()
					}
				}
			}
		}()
	}
	for i := range 1500 {
		turn := fmt.Sprint("t", i)
		f.told(`{"sessionId":"s1","type":"turn.start","text":"` + turn + `","turnId":"` + turn + `"}`)
		f.told(`{"sessionId":"s1","type":"turn.complete","text":"ok","turnId":"` + turn + `","reason":"answer"}`)
	}
	close(done)
	wg.Wait()
	if len(bad) > 0 {
		t.Errorf("the session was seen idle without the end of the turn that made it so, %d times; first: %s", len(bad), bad[0])
	}
}

func TestAnEndOfASessionNotYetListedIsFiledOnceItIs(t *testing.T) {
	f := newFixture(t)
	f.hub.Rostered("claude")
	f.hub.SetRoster("claude", []hub.Session{{ID: "other", Agent: "claude", Cwd: "/w"}})
	f.told(`{"sessionId":"s1","type":"turn.start","text":"go","turnId":"t1"}`)
	f.told(`{"sessionId":"s1","type":"turn.complete","text":"gone","turnId":"t1","reason":"answer"}`)
	if got := f.hub.Ends("s1"); got != nil {
		t.Fatalf("a session the roster has not listed has ends %+v", got)
	}
	f.hub.SetRoster("claude", []hub.Session{{ID: "other", Agent: "claude", Cwd: "/w"}, {ID: "s1", Agent: "claude", Cwd: "/w", Job: "j1", Kind: "background"}})
	f.connect("s1")
	if got := f.hub.Ends("s1"); len(got) != 1 || got[0].Turn != "t1" || got[0].Prompt != "go" || got[0].Answer != "gone" {
		t.Errorf("once listed, the session's ends are %+v, want the turn it ended before", got)
	}
	f.connect("s1")
	if got := f.hub.Ends("s1"); len(got) != 1 {
		t.Errorf("a second poll filed it again: %+v", got)
	}
}

func TestADroppedReplyIsAcknowledgedWithItsReason(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	var queued [2]hub.Reply
	for i, text := range []string{"/x", "go on"} {
		code, body := f.do(http.MethodPost, "/api/sessions/s1/reply", `{"text":"`+text+`"}`, nil)
		if code != http.StatusAccepted || json.Unmarshal([]byte(body), &queued[i]) != nil {
			t.Fatalf("reply = %d %s", code, body)
		}
	}
	f.connect("s1")
	if code := f.post("/api/bridge/ack", `{"id":"`+queued[0].ID+`","state":"dropped","reason":"Unknown command: /x"}`); code != http.StatusNoContent {
		t.Fatalf("ack dropped = %d", code)
	}
	if code := f.post("/api/bridge/ack", `{"id":"`+queued[1].ID+`","state":"delivered","reason":"ignored"}`); code != http.StatusNoContent {
		t.Fatalf("ack delivered = %d", code)
	}
	got := map[string]hub.Reply{}
	for _, r := range f.state().Sessions[0].Replies {
		got[r.ID] = r
	}
	if r := got[queued[0].ID]; r.State != hub.Dropped || r.Reason != "Unknown command: /x" {
		t.Errorf("the reply dropped is %+v, want dropped with its reason", r)
	}
	if r := got[queued[1].ID]; r.State != hub.Delivered || r.Reason != "" {
		t.Errorf("the reply delivered is %+v, want delivered with no reason", r)
	}
}

// launchedSession is a hub whose roster lists one background session of
// Claude Code's, s1 running as job j1, and a turn book, with the route's
// handling of turn events in the book's terms.
type launchedSession struct {
	t    *testing.T
	hub  *hub.Hub
	book *turnBook
}

func newLaunchedSession(t *testing.T, listed bool) *launchedSession {
	st := testdb.Open(t)
	l := &launchedSession{t, hub.New(testdb.KB(t, st), st), newTurnBook()}
	l.hub.Rostered("claude")
	l.list(listed)
	return l
}

// list has the roster list s1, or only another session.
func (l *launchedSession) list(listed bool) {
	roster := []hub.Session{{ID: "other", Agent: "claude", Cwd: "/w"}}
	if listed {
		roster = append(roster, hub.Session{ID: "s1", Agent: "claude", Cwd: "/w", Job: "j1", Kind: "background"})
	}
	l.hub.SetRoster("claude", roster)
}

func (l *launchedSession) start(turn, text, reply string) {
	l.book.start("s1", turn, text, reply)
	l.hub.Apply("claude", "s1", l.book.settle)
}

func (l *launchedSession) complete(turn, answer string) {
	filed := false
	l.hub.Apply("claude", "s1", func(s *hub.Session) {
		l.book.settle(s)
		s.End(l.book.end(s.ID, turn, "answer", answer, time.Now()))
		filed = true
	})
	if !filed {
		l.book.hold("s1", l.book.end("s1", turn, "answer", answer, time.Now()))
	}
}

func (l *launchedSession) poll() { l.hub.Apply("claude", "s1", l.book.settle) }

func (l *launchedSession) replies(turn string) []string {
	l.t.Helper()
	for _, e := range l.hub.Ends("s1") {
		if e.Turn == turn {
			return e.Replies
		}
	}
	l.t.Fatalf("no end of %s in %+v", turn, l.hub.Ends("s1"))
	return nil
}

func TestTheFirstMessageIsTiedToTheTurnItBegan(t *testing.T) {
	t.Run("heard after the launch", func(t *testing.T) {
		l := newLaunchedSession(t, true)
		l.book.launched("j1", "m1", "do it")
		l.start("t1", "do it", "")
		l.complete("t1", "done")
		l.start("t2", "do it", "")
		l.complete("t2", "again")
		if got := l.replies("t1"); !slices.Equal(got, []string{"m1"}) {
			t.Errorf("the first turn names %q, want the first message", got)
		}
		if got := l.replies("t2"); len(got) != 0 {
			t.Errorf("a later turn with the same text names %q", got)
		}
	})
	t.Run("ended before the roster listed the session", func(t *testing.T) {
		l := newLaunchedSession(t, false)
		l.book.launched("j1", "m1", "do it")
		l.start("t1", "do it", "")
		l.complete("t1", "done")
		l.list(true)
		l.poll()
		if got := l.replies("t1"); !slices.Equal(got, []string{"m1"}) {
			t.Errorf("the first turn names %q, want the first message", got)
		}
	})
	t.Run("filed before the launch was told", func(t *testing.T) {
		l := newLaunchedSession(t, true)
		l.start("t1", "do it", "")
		l.complete("t1", "done")
		l.book.launched("j1", "m1", "do it")
		l.poll()
		l.poll()
		if got := l.replies("t1"); !slices.Equal(got, []string{"m1"}) {
			t.Errorf("the first turn names %q, want the first message once", got)
		}
	})
	t.Run("not begun by the message", func(t *testing.T) {
		l := newLaunchedSession(t, true)
		l.book.launched("j1", "m1", "/x")
		l.start("t1", "typed", "")
		l.complete("t1", "done")
		l.start("t2", "/x", "")
		l.complete("t2", "ran")
		if got, later := l.replies("t1"), l.replies("t2"); len(got) != 0 || len(later) != 0 {
			t.Errorf("turns the message did not begin name %q and %q", got, later)
		}
	})
	t.Run("begun by a reply of the same text", func(t *testing.T) {
		l := newLaunchedSession(t, true)
		l.book.launched("j1", "m1", "do it")
		l.start("t1", "do it", "r1")
		l.complete("t1", "done")
		if got := l.replies("t1"); !slices.Equal(got, []string{"r1"}) {
			t.Errorf("a first turn a reply began names %q, want the reply alone", got)
		}
	})
	t.Run("another session's", func(t *testing.T) {
		l := newLaunchedSession(t, true)
		l.book.launched("j2", "m1", "do it")
		l.start("t1", "do it", "")
		l.complete("t1", "done")
		if got := l.replies("t1"); len(got) != 0 {
			t.Errorf("a turn of a session started as another job names %q", got)
		}
		if len(l.book.launches) != 1 {
			t.Errorf("the other job's launch was let go of: %+v", l.book.launches)
		}
	})
}

func TestTheTurnBookIsBounded(t *testing.T) {
	b := newTurnBook()
	for i := range startsKept + 3 {
		b.start("s1", fmt.Sprint("t", i), "go", "")
	}
	b.join("s1", "joined only")
	if got := b.logs["s1"].started; len(got) != startsKept || got[len(got)-1].turn != "joined only" {
		t.Errorf("one session's turns begun and not ended = %+v, want the last %d", got, startsKept)
	}
	for i := range hub.EndsKept + 3 {
		b.hold("s1", hub.Ended{Turn: fmt.Sprint("e", i)})
	}
	if got := b.logs["s1"].unfiled; len(got) != hub.EndsKept || got[0].Turn != "e3" {
		t.Errorf("ends held = %d, want the last %d", len(got), hub.EndsKept)
	}
	for i := range turnLogsKept + 10 {
		b.start(fmt.Sprint("s", i+2), "t", "go", "")
	}
	if len(b.logs) != turnLogsKept {
		t.Errorf("the book holds %d sessions, want %d", len(b.logs), turnLogsKept)
	}
	if b.logs["s2"] != nil || b.logs[fmt.Sprint("s", turnLogsKept+11)] == nil {
		t.Error("the book let go of a session other than the one least lately heard of")
	}
	for i := range launchesKept + 5 {
		b.launched(fmt.Sprint("j", i), "m", "go")
	}
	b.launched("j10", "m again", "go")
	if len(b.launches) != launchesKept || b.launches[len(b.launches)-1].message != "m again" {
		t.Errorf("the book holds %d launches, the last %+v; want %d, one for each job", len(b.launches), b.launches[len(b.launches)-1], launchesKept)
	}
}
