package claude_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/claude"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/server"
	"github.com/jefflinse/slorp/internal/testdb"
)

// bridge returns what tells the server h is behind of the session aaa as the
// Slorp plugin does, by an event of a type with text and a turn's id.
func bridge(t *testing.T, h *hub.Hub) func(typ, text, turn string) {
	t.Helper()
	srv := httptest.NewServer(server.New(h, testdb.KB(t, testdb.Open(t)), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))
	t.Cleanup(srv.Close)
	return func(typ, text, turn string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"agent": claude.Agent, "sessionId": "aaa", "type": typ, "text": text, "turnId": turn})
		resp, err := http.Post(srv.URL+"/api/bridge/event", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("%s: %s", typ, resp.Status)
		}
	}
}

// session returns the session aaa as h has it.
func session(h *hub.Hub) hub.Session {
	for _, s := range h.Sessions() {
		if s.ID == "aaa" {
			return s
		}
	}
	return hub.Session{}
}

// exchange returns the session aaa's last prompt and reply as h has them.
func exchange(h *hub.Hub) string {
	s := session(h)
	return s.LastPrompt + " → " + s.LastReply
}

func TestAPollDoesNotHandOverAReplyOlderThanTheBridgeGaveSinceItBegan(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("go"), claude.Assistant(claude.Text("old answer")))
	tell := bridge(t, h)
	if got := exchange(h); got != "go → old answer" {
		t.Fatalf("exchange = %q before the turn ends", got)
	}
	finish := claude.PausedPoll(t, a, transcript)
	// The turn runs while the poll is stopped: Claude Code writes to the
	// transcript, and then the plugin tells the hub of it.
	claude.AppendTo(t, transcript, claude.Line(t, claude.User("again"))+claude.Line(t, claude.Assistant(claude.Text("new answer"))))
	tell("turn.start", "again", "t2")
	tell("turn.complete", "new answer", "t2")
	finish()
	if got := exchange(h); got != "again → new answer" {
		t.Errorf("exchange = %q after the poll, want the newer one the hub already had", got)
	}
	claude.AppendTo(t, transcript, claude.Line(t, claude.User("more"))+claude.Line(t, claude.Assistant(claude.Text("third answer"))))
	claude.PollNow(t, a)
	if got := exchange(h); got != "more → third answer" {
		t.Errorf("exchange = %q after a poll begun since the bridge last spoke, want the transcript's", got)
	}
}

func TestABridgeContactThatTellsNothingLeavesTheRostersNewerPrompt(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.At("10:00:00", claude.User("go")), claude.At("10:00:05", claude.Assistant(claude.Text("old answer"))))
	tell := bridge(t, h)
	tell("turn.complete", "old answer", "t1")
	ends := h.Ends("aaa")
	// Someone types a new prompt at the terminal, which a poll reads; then the
	// bridge is heard from with nothing to tell before the poll is done.
	claude.AppendTo(t, transcript, claude.Line(t, claude.At("10:01:00", claude.User("again"))))
	finish := claude.PausedPoll(t, a, transcript)
	h.Apply(claude.Agent, "aaa", nil)
	finish()
	if s := session(h); s.LastPrompt != "again" || len(ends) == 0 || !s.PromptAt.After(time.Date(2026, 11, 17, 10, 0, 5, 0, time.UTC)) {
		t.Errorf("prompt %q at %v, want the one typed after the last turn", s.LastPrompt, s.PromptAt)
	}

	// A turn's end the bridge tells of keeps its reply, and not the prompt.
	claude.AppendTo(t, transcript, claude.Line(t, claude.At("10:02:00", claude.User("third"))))
	finish = claude.PausedPoll(t, a, transcript)
	tell("turn.complete", "said by the bridge", "")
	finish()
	if got := exchange(h); got != "third → said by the bridge" {
		t.Errorf("exchange = %q, want the roster's newer prompt and the bridge's newer reply", got)
	}

	// A turn's start the bridge tells of keeps its prompt, and not the reply.
	claude.AppendTo(t, transcript, claude.Line(t, claude.At("10:03:00", claude.Assistant(claude.Text("answered at the terminal")))))
	finish = claude.PausedPoll(t, a, transcript)
	tell("turn.start", "fourth", "")
	finish()
	if got := exchange(h); got != "fourth → answered at the terminal" {
		t.Errorf("exchange = %q, want the bridge's newer prompt and the roster's newer reply", got)
	}
}

func TestATurnEndingWithTheReplyTheLastEndedWithIsNotOverwrittenByARead(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("review one"), claude.Assistant(claude.Text("WORK APPROVED")))
	tell := bridge(t, h)
	tell("turn.start", "review one", "t1")
	tell("turn.complete", "WORK APPROVED", "t1")
	tell("turn.start", "review two", "t2")
	// A poll reads the transcript partway through the second turn.
	claude.AppendTo(t, transcript, claude.Line(t, claude.User("review two"))+claude.Line(t, claude.Assistant(claude.Text("CHANGES REQUIRED"))))
	finish := claude.PausedPoll(t, a, transcript)
	tell("turn.complete", "WORK APPROVED", "t2")
	finish()
	if s := session(h); s.LastReply != "WORK APPROVED" || s.Status != hub.Idle {
		t.Errorf("reply %q, %s; want the second turn's end, idle", s.LastReply, s.Status)
	}

	// Nor is an end the bridge tells again for the same turn.
	claude.AppendTo(t, transcript, claude.Line(t, claude.Assistant(claude.Text("an aside"))))
	finish = claude.PausedPoll(t, a, transcript)
	tell("turn.complete", "WORK APPROVED", "t2")
	finish()
	if s := session(h); s.LastReply != "WORK APPROVED" {
		t.Errorf("reply %q, want the end told again", s.LastReply)
	}
}

func TestATurnCompleteWithNoTurnIDKeepsItsReplyOverARead(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("review one"), claude.Assistant(claude.Text("WORK APPROVED")))
	tell := bridge(t, h)
	tell("turn.complete", "WORK APPROVED", "")
	claude.AppendTo(t, transcript, claude.Line(t, claude.User("review two"))+claude.Line(t, claude.Assistant(claude.Text("CHANGES REQUIRED"))))
	finish := claude.PausedPoll(t, a, transcript)
	tell("turn.complete", "WORK APPROVED", "")
	finish()
	if s := session(h); s.LastReply != "WORK APPROVED" || s.Status != hub.Idle {
		t.Errorf("reply %q, %s; want the end the bridge told of, idle", s.LastReply, s.Status)
	}
}

func TestATurnStartedWhileAPollReadsAnIdleRowReadsAsWorking(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("go"), claude.Assistant(claude.Text("done it")))
	tell := bridge(t, h)
	tell("turn.complete", "done it", "t1")
	claude.RosterSays(t, a.Bin, "idle")
	claude.PollNow(t, a)
	finish := claude.PausedPoll(t, a, transcript)
	before := time.Now()
	tell("turn.start", "next", "t2")
	finish()
	s := session(h)
	ends := h.Ends("aaa")
	if s.Status != hub.Working || s.LastPrompt != "next" || len(ends) == 0 || !s.PromptAt.After(ends[len(ends)-1].At) {
		t.Errorf("%s with %q at %v, last end %v; want working on the new prompt, after the last end", s.Status, s.LastPrompt, s.PromptAt, ends)
	}
	if s.ActiveAt.Before(before) {
		t.Errorf("active at %v, want when the turn started, after %v", s.ActiveAt, before)
	}

	// Nor does a row read as waiting outlast a turn begun after it was read.
	tell("turn.complete", "done that", "t2")
	claude.RosterSays(t, a.Bin, "waiting", "permission prompt")
	finish = claude.PausedPoll(t, a, transcript)
	tell("turn.start", "and then", "t3")
	finish()
	if s := session(h); s.Status != hub.Working || s.WaitingFor != "" {
		t.Errorf("%s waiting for %q, want working on nothing asked", s.Status, s.WaitingFor)
	}
}

func TestATurnStartRepeatingTheStatusTheHubHasKeepsItWorking(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("go"))
	tell := bridge(t, h)
	if s := session(h); s.Status != hub.Working {
		t.Fatalf("%s before the turn starts, want the roster's working", s.Status)
	}
	claude.RosterSays(t, a.Bin, "idle")
	finish := claude.PausedPoll(t, a, transcript)
	tell("turn.start", "", "")
	finish()
	if s := session(h); s.Status != hub.Working {
		t.Errorf("%s, want working: a turn began after the idle row was read", s.Status)
	}
}

func TestAnAnsweredToolKeepsTheSessionWorkingOverAWaitingRead(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("go"))
	tell := bridge(t, h)
	h.Ask(claude.Agent, "aaa", hub.Pending{Tool: "Bash"}, false)
	claude.RosterSays(t, a.Bin, "waiting", "permission prompt")
	claude.PollNow(t, a)
	finish := claude.PausedPoll(t, a, transcript)
	tell("tool.done", "", "")
	finish()
	if s := session(h); s.Status != hub.Working || s.WaitingFor != "" {
		t.Errorf("%s waiting for %q, want working once the tool was answered", s.Status, s.WaitingFor)
	}
}

func TestATurnEndASnapshotFilesKeepsItsReplyOverARead(t *testing.T) {
	a, h, transcript := claude.Transcribed(t, claude.User("review"), claude.Assistant(claude.Text("WORK APPROVED")))
	srv := httptest.NewServer(server.New(h, testdb.KB(t, testdb.Open(t)), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))
	t.Cleanup(srv.Close)
	claude.AppendTo(t, transcript, claude.Line(t, claude.User("again"))+claude.Line(t, claude.Assistant(claude.Text("CHANGES REQUIRED"))))
	finish := claude.PausedPoll(t, a, transcript)
	// The plugin catches Slorp up on a turn's end it missed telling of.
	body, _ := json.Marshal(map[string]any{"agent": claude.Agent, "sessionId": "aaa", "type": "snapshot", "snapshot": map[string]any{
		"status": "idle", "lastReply": "WORK APPROVED",
		"ends": []map[string]any{{"turn": "t2", "answer": "WORK APPROVED", "outcome": hub.EndAnswered, "at": time.Now()}},
	}})
	resp, err := http.Post(srv.URL+"/api/bridge/event", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	finish()
	if s := session(h); s.LastReply != "WORK APPROVED" || s.Status != hub.Idle {
		t.Errorf("reply %q, %s; want the end the snapshot filed, idle", s.LastReply, s.Status)
	}
}

func TestATurnStartSaysWhetherItToldWhatBeganItAcrossRosterReads(t *testing.T) {
	a, h, _ := claude.Transcribed(t, claude.User("go"))
	tell := bridge(t, h)
	tell("turn.start", "", "t1")
	claude.PollNow(t, a)
	if s := session(h); !s.TurnUntold || s.TurnAt.IsZero() {
		t.Errorf("untold %v at %v, want a turn begun telling nothing of what began it", s.TurnUntold, s.TurnAt)
	}
	tell("turn.start", "next", "t2")
	claude.PollNow(t, a)
	if s := session(h); s.TurnUntold {
		t.Error("a turn begun with a prompt is taken as begun telling nothing")
	}
}
