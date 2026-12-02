package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// event tells the fixture's server what a bridge does of a session.
func (f *runFixture) event(agent, id, typ, text, turn string, extra ...map[string]any) {
	f.t.Helper()
	in := map[string]any{"agent": agent, "sessionId": id, "type": typ, "text": text, "turnId": turn}
	for _, e := range extra {
		for k, v := range e {
			in[k] = v
		}
	}
	body, _ := json.Marshal(in)
	if code, out := f.do("POST", "/api/bridge/event", string(body)); code != http.StatusNoContent {
		f.t.Fatalf("%s = %d %s", typ, code, out)
	}
}

// atWork reports whether beginning a run from the session id is refused
// because the session is at work.
func (f *runFixture) atWork(id string) bool {
	f.t.Helper()
	code, out := f.do("POST", "/api/runs/from", `{"workflow":"`+f.id["loop"]+`","dir":"`+f.dir+`","from":{"node":"impl","session":"`+id+`","label":"Implementer"}}`)
	return code != http.StatusAccepted && strings.Contains(out, "The session is at work.")
}

// listed has the hub list the background Claude Code session cc as its
// roster reads it: working, last told prompt at promptAt.
func (f *runFixture) listed(prompt string, promptAt time.Time) {
	f.listedFrom(time.Time{}, prompt, promptAt)
}

// listedFrom is listed for a roster read begun at read, zero for one begun
// after everything the bridge has told.
func (f *runFixture) listedFrom(read time.Time, prompt string, promptAt time.Time) {
	f.h.SetRosterRead("claude", []hub.Session{{ID: "cc", Agent: "claude", Kind: "background", Job: "j1", Status: hub.Working, Cwd: f.dir,
		LastPrompt: prompt, PromptAt: promptAt, LastReply: "Done the first part.", StartedAt: promptAt}}, read)
}

func TestATurnBegunBeforeASessionIsFirstListedCountsOnceItIs(t *testing.T) {
	f := newRunFixture(t)
	f.h.Rostered("claude")
	prompted := time.Now().Add(-time.Minute)
	f.event("claude", "cc", "turn.complete", "Done the first part.", "t1")
	f.event("claude", "cc", "turn.start", "", "t2")
	f.listed("go", prompted)
	if !f.atWork("cc") {
		t.Error("a session that began a turn after its last end, heard before it was listed, was not taken as at work")
	}
}

func TestTheEndOfATurnHeardAfterTheNextBeganDoesNotEndTheNext(t *testing.T) {
	f := newRunFixture(t)
	f.h.Rostered("claude")
	f.listed("go", time.Now().Add(-time.Minute))
	f.event("claude", "cc", "turn.start", "review one", "t1")
	// The transcript shows the next prompt before the first turn's end is heard.
	next := time.Now()
	f.listed("review two", next)
	f.event("claude", "cc", "turn.complete", "WORK APPROVED", "t1")
	if !f.atWork("cc") {
		t.Error("the end of the first turn was taken as the end of the turn the next prompt began")
	}
	f.listed("review two", next)
	if !f.atWork("cc") {
		t.Error("once the roster was read again, the end of the first turn was taken as the end of the next")
	}
}

func TestAnOpenCodeSessionThatReadsWorkingIsAtWorkWhateverItsEnds(t *testing.T) {
	f := newRunFixture(t)
	at := time.Now().Add(-time.Minute)
	body, _ := json.Marshal(map[string]any{"agent": "opencode", "sessionId": "oc", "cwd": f.dir, "pluginVersion": "0.9.0",
		"snapshot": map[string]any{"status": "idle", "promptAt": at.UnixMilli(), "lastPrompt": "What I asked", "lastReply": "Done.",
			"ends": []map[string]any{{"turn": "u1", "answer": "Done.", "outcome": hub.EndAnswered, "at": at.Add(time.Second)}}}})
	if code, out := f.do("POST", "/api/bridge/poll", string(body)); code != http.StatusOK {
		t.Fatalf("poll = %d %s", code, out)
	}
	if f.atWork("oc") {
		t.Fatal("an idle session was taken as at work")
	}
	// It compacts its context by hand after the turn ended.
	f.event("opencode", "oc", "snapshot", "", "", map[string]any{"snapshot": map[string]any{"status": "working", "lastReply": "Done."}})
	if !f.atWork("oc") {
		t.Error("an OpenCode session reading working, compacting after its last turn ended, was not taken as at work")
	}
}

func TestASessionThatEndedATurnBegunWithoutAPromptIsFreeThoughItsPromptIsOlder(t *testing.T) {
	f := newRunFixture(t)
	f.h.Rostered("claude")
	prompted := time.Now().Add(-time.Minute)
	f.listed("go", prompted)
	f.event("claude", "cc", "turn.start", "", "t1")
	f.event("claude", "cc", "turn.complete", "Done the first part.", "t1")
	f.listed("go", prompted)
	if f.atWork("cc") {
		t.Error("a session whose last turn, begun telling no prompt, has ended was taken as at work for a prompt older than that turn")
	}
}

func TestTheEndOfATurnHeardWhileARosterReadOfTheNextPromptIsUnderWayDoesNotEndTheNext(t *testing.T) {
	f := newRunFixture(t)
	f.h.Rostered("claude")
	f.listed("go", time.Now().Add(-time.Minute))
	f.event("claude", "cc", "turn.start", "review one", "t1")
	// A roster read begins and sees the next prompt; the first turn's end is
	// heard before the read is handed over.
	read, next := time.Now(), time.Now().Add(time.Millisecond)
	f.event("claude", "cc", "turn.complete", "WORK APPROVED", "t1")
	f.listedFrom(read, "review two", next)
	if !f.atWork("cc") {
		t.Error("a read of the next prompt, begun before the first turn's end was heard, left the session idle")
	}
}

func TestTheEndOfATurnHeardWhileARosterReadOfItsOwnPromptIsUnderWayLeavesItFree(t *testing.T) {
	f := newRunFixture(t)
	f.h.Rostered("claude")
	f.listed("go", time.Now().Add(-time.Minute))
	f.event("claude", "cc", "turn.start", "review one", "t1")
	// The read sees the turn's own prompt, timed a little after its start was heard.
	read, own := time.Now(), time.Now().Add(time.Millisecond)
	f.event("claude", "cc", "turn.complete", "WORK APPROVED", "t1")
	f.listedFrom(read, "review one", own)
	if f.atWork("cc") {
		t.Error("a session whose turn ended was taken as at work for a read of that turn's own prompt")
	}
}
