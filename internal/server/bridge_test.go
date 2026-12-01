package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

func TestBridgeSnapshotRestoresStateWithoutReplayingTurns(t *testing.T) {
	f := newFixture(t)
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	cost := 0.25
	b := bridgeSnapshot{
		Status: hub.Working, StartedAt: at.Add(-time.Minute).UnixMilli(), ActiveAt: at.UnixMilli(), PromptAt: at.UnixMilli(),
		LastPrompt: "Build it", LastReply: "", Model: "openai/test", Reasoning: "high", ContextTokens: 90, ContextWindow: 100,
		Used: &hub.Tokens{In: 10, Out: 20, CacheRead: 30, CacheWrite: 40}, CostUSD: &cost,
	}
	poll := func() {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"agent": "opencode", "sessionId": "ses_1", "snapshot": b})
		if code := f.post("/api/bridge/poll", string(body)); code != 200 {
			t.Fatalf("poll = %d", code)
		}
	}
	poll()
	poll()
	s := f.state().Sessions[0]
	if s.Model != b.Model || s.Reasoning != b.Reasoning || s.ContextTokens != 90 || s.ContextWindow != 100 || s.Used != *b.Used || s.CostUSD != cost {
		t.Fatalf("telemetry = %+v", s)
	}
	if s.Status != hub.Working || len(s.Timeline) != 1 || !s.Timeline[0].At.Equal(at) || !s.ActiveAt.Equal(at) {
		t.Fatalf("restored state = %+v", s)
	}

	p := f.hub.Ask("opencode", s.ID, hub.Pending{Tool: "bash", Input: "ls"}, true)
	poll()
	if s := f.state().Sessions[0]; s.Status != hub.Waiting || s.Pending == nil || s.Pending.ID != p.ID {
		t.Fatalf("a poll erased a pending prompt: %+v", s)
	}
	f.hub.Done(p.ID)
	b.Compacted = &hub.Compaction{At: at.Add(time.Minute), Auto: true, Before: 90}
	b.ContextTokens, b.Status, b.LastReply = 0, hub.Failed, ""
	b.WaitingFor = "provider unavailable"
	poll()
	poll()
	s = f.state().Sessions[0]
	if s.Status != hub.Failed || s.WaitingFor != b.WaitingFor || s.ContextTokens != 0 || len(s.Timeline) != 2 || s.Timeline[1].Compacted == nil {
		t.Fatalf("compaction and failure = %+v", s)
	}
	if code := f.post("/api/bridge/poll", `{"agent":"opencode","sessionId":"ses_1"}`); code != 200 {
		t.Fatal(code)
	}
	if s := f.state().Sessions[0]; s.Model != b.Model || s.Used != *b.Used {
		t.Fatalf("an older bridge erased telemetry: %+v", s)
	}
	zero := 0.0
	b.CostUSD, b.Used, b.LastReply, b.Status = &zero, &hub.Tokens{}, "", hub.Idle
	poll()
	if s := f.state().Sessions[0]; s.CostUSD != 0 || s.Used != (hub.Tokens{}) || s.LastReply != "" {
		t.Fatalf("zero readings were not applied: %+v", s)
	}
}

func TestABridgeSnapshotFilesTurnEndsInOrderWithItsStatus(t *testing.T) {
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	end := func(turn, outcome string, replies ...string) hub.Ended {
		return hub.Ended{Turn: turn, Replies: replies, Prompt: "asked " + turn, Answer: "said " + turn, Outcome: outcome, At: at}
	}
	s := hub.Session{Status: hub.Working}
	(&bridgeSnapshot{Status: hub.Idle, Ends: []hub.Ended{end("t1", hub.EndAnswered, "r1"), end("t2", hub.EndRefused)}}).apply(&s)
	if s.Status != hub.Idle || len(s.Ends) != 2 || s.Ends[0].Turn != "t1" || s.Ends[0].Replies[0] != "r1" || s.Ends[1].Turn != "t2" || s.Ends[1].Outcome != hub.EndRefused {
		t.Fatalf("one snapshot set %q and filed %+v, want idle and both ends in order", s.Status, s.Ends)
	}

	f := newFixture(t)
	poll := func(ends ...hub.Ended) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"agent": "opencode", "sessionId": "ses_1", "snapshot": bridgeSnapshot{Status: hub.Idle, Ends: ends}})
		if code := f.post("/api/bridge/poll", string(body)); code != 200 {
			t.Fatalf("poll = %d", code)
		}
	}
	turns := func() (got []string) {
		for _, e := range f.hub.Ends("ses_1") {
			got = append(got, e.Turn)
		}
		return got
	}
	poll(end("t1", hub.EndAnswered, "r1"), end("t2", hub.EndInterrupted))
	poll(end("t1", hub.EndAnswered, "r1"), end("t2", hub.EndInterrupted), end("t3", hub.EndFailed))
	poll(end("t2", hub.EndFailed), end("", hub.EndAnswered), end("t4", "unknown"))
	if got := turns(); !slices.Equal(got, []string{"t1", "t2", "t3"}) {
		t.Fatalf("turns = %v, want each told once, the latest last, and none without a turn or an outcome", got)
	}
	if e := f.hub.Ends("ses_1")[1]; e.Outcome != hub.EndInterrupted || e.Prompt != "asked t2" || e.Answer != "said t2" || !e.At.Equal(at) {
		t.Errorf("a turn already kept was filed again or lost its text: %+v", e)
	}
	if shown := f.state().Sessions[0]; shown.Status != hub.Idle || len(shown.Ends) != 3 || shown.Ends[0].Answer != "" {
		t.Errorf("session = %q with ends %+v, want idle and three ends without their text", shown.Status, shown.Ends)
	}

	event := `{"agent":"opencode","sessionId":"ses_1","type":"snapshot","snapshot":{"status":"idle","ends":[` +
		`{"turn":"t4","replies":["r4","r5"],"joined":true,"prompt":"p","answer":"a","outcome":"answered","at":"2026-11-30T10:00:00.5Z"}]}}`
	if code := f.post("/api/bridge/event", event); code != 204 {
		t.Fatalf("event = %d", code)
	}
	if e := f.hub.Ends("ses_1")[3]; e.Turn != "t4" || !e.Joined || !slices.Equal(e.Replies, []string{"r4", "r5"}) || !e.At.Equal(at.Add(500*time.Millisecond)) {
		t.Errorf("an event's snapshot filed %+v", e)
	}
}

func TestAnOldPluginsSnapshotFilesNoTurnEnds(t *testing.T) {
	f := newFixture(t)
	old := `{"agent":"opencode","sessionId":"ses_1","pluginVersion":"0.8.0","snapshot":{"status":"idle","promptAt":1700000000000,"lastPrompt":"asked","lastReply":"said"}}`
	if code := f.post("/api/bridge/poll", old); code != 200 {
		t.Fatalf("poll = %d", code)
	}
	s := f.state().Sessions[0]
	if len(f.hub.Ends("ses_1")) != 0 || s.Ends != nil || s.Status != hub.Idle || s.LastPrompt != "asked" || s.LastReply != "said" || s.PluginVersion != "0.8.0" {
		t.Fatalf("an old plugin's snapshot: %+v", s)
	}
}

func TestOrderedQuestionsOverHTTP(t *testing.T) {
	f := newFixture(t)
	input := `{"questions":[{"question":"Choose","multiSelect":true,"options":[{"label":"A, B"},{"label":"C"}]},{"question":"Choose","custom":true,"options":[]}]}`
	request, _ := json.Marshal(map[string]any{"agent": "opencode", "sessionId": "ses_1", "tool": "question", "question": true, "ordered": true, "canAnswer": true, "input": input})
	_, body := f.do("POST", "/api/bridge/permission", string(request), nil)
	var asked struct {
		ID         string
		Answerable bool
	}
	if json.Unmarshal([]byte(body), &asked) != nil || !asked.Answerable {
		t.Fatalf("question refused: %s", body)
	}
	if code := f.post("/api/permissions/"+asked.ID, `{"selections":[["wrong"],["custom"]]}`); code != 409 {
		t.Fatalf("invalid selection = %d", code)
	}
	if code := f.post("/api/permissions/"+asked.ID, `{"selections":[["A, B","C"],["custom"]]}`); code != 204 {
		t.Fatalf("valid selections = %d", code)
	}
	_, body = f.do("POST", "/api/bridge/permission/wait", `{"id":"`+asked.ID+`"}`, nil)
	if strings.TrimSpace(body) != `{"state":"allow","selections":[["A, B","C"],["custom"]]}` {
		t.Fatalf("lossy question answer: %s", body)
	}
}

func TestPluginManagementDoesNotRequireSessionLaunching(t *testing.T) {
	plugin := &launcher{}
	f := newFixture(t, map[string]PluginManager{"opencode": plugin})
	if code := f.post("/api/plugins/opencode", `{}`); code != 204 {
		t.Fatal(code)
	}
	if code := f.post("/api/plugins/opencode/update", `{}`); code != 204 {
		t.Fatal(code)
	}
	if code, _ := f.do("DELETE", "/api/plugins/opencode", "", nil); code != 204 {
		t.Fatal(code)
	}
	if got := strings.Join(plugin.calls, ","); got != "install,update,uninstall" {
		t.Fatal(got)
	}
	if code := f.post("/api/sessions", `{"agent":"opencode","prompt":"hello","dir":"/tmp"}`); code != 400 {
		t.Fatal("unexpectedly enabled launching:", code)
	}
}

func TestALastReplyABridgeMayHaveCutIsKeptAsSent(t *testing.T) {
	for _, tt := range []struct{ name, sent, want string }{
		{"short", "  Done.\n", "Done."},
		{"at the limit", "\n\n" + strings.Repeat("y", hub.ReplyLimit-2), "\n\n" + strings.Repeat("y", hub.ReplyLimit-2)},
		{"beyond the limit", strings.Repeat("y", hub.ReplyLimit+5), "…" + strings.Repeat("y", hub.ReplyLimit)},
	} {
		var s hub.Session
		(&bridgeSnapshot{LastReply: tt.sent}).apply(&s)
		if s.LastReply != tt.want {
			t.Errorf("%s: kept %d runes beginning %q, want %d beginning %q", tt.name, len([]rune(s.LastReply)), first(s.LastReply, 3), len([]rune(tt.want)), first(tt.want, 3))
		}
	}
}
