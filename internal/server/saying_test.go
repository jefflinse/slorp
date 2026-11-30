package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// saying is the keys and texts of what a session is saying, as the page reads them.
func (f *fixture) saying(id string) []string {
	f.t.Helper()
	out := []string{}
	for _, s := range f.state().Sessions {
		if s.ID != id {
			continue
		}
		for _, b := range s.Saying {
			out = append(out, b.Key+"="+b.Text)
		}
	}
	return out
}

func say(session, key string, n int, text string) string {
	body, _ := json.Marshal(map[string]any{"sessionId": session, "key": key, "n": n, "text": text})
	return string(body)
}

func TestABridgeSaysWhatItsAgentIsSaying(t *testing.T) {
	f := newFixture(t)
	post := func(body string) int { return f.post("/api/bridge/say", body) }

	if code := post(say("s1", "a", 0, "One")); code != http.StatusConflict {
		t.Errorf("a write for a session not open = %d, want 409", code)
	}
	f.connect("s1")
	if code := post(say("s1", "a", 1, " two")); code != http.StatusConflict {
		t.Errorf("more of a block not held = %d, want 409", code)
	}
	if code := post(say("s1", "a", 0, "One two")); code != http.StatusNoContent {
		t.Fatalf("the whole text after a refusal = %d, want 204", code)
	}
	if code := post(say("s1", "a", 1, " three")); code != http.StatusNoContent {
		t.Errorf("more of a block held = %d, want 204", code)
	}
	if code := post(say("s1", "a", 1, " three")); code != http.StatusConflict {
		t.Errorf("a write sent twice = %d, want 409", code)
	}
	if got := f.saying("s1"); !slices.Equal(got, []string{"a=One two three"}) {
		t.Errorf("saying = %q", got)
	}
	if code := post(`{"agent":"opencode","sessionId":"s1","key":"a","n":0,"text":"x"}`); code != http.StatusConflict {
		t.Errorf("a write by another agent's bridge = %d, want 409", code)
	}

	for name, body := range map[string]string{
		"no session":       say("", "a", 0, "x"),
		"no key":           say("s1", "", 0, "x"),
		"a key too long":   say("s1", strings.Repeat("k", sayKeyLimit+1), 0, "x"),
		"a negative count": say("s1", "a", -1, "x"),
		"an unknown agent": `{"agent":"nobody","sessionId":"s1","key":"a","n":0,"text":"x"}`,
		"a broken body":    `{"sessionId":`,
	} {
		if code := post(body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}

	if code := post(say("s1", "b", 0, strings.Repeat("x", hub.SayingLimit))); code != http.StatusNoContent {
		t.Fatalf("a block at the limit = %d, want 204", code)
	}
	if code := post(say("s1", "b", 1, "y")); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a write past the limit = %d, want 413", code)
	}
	if got := f.saying("s1"); !slices.Equal(got, []string{"a=One two three"}) {
		t.Errorf("after a block grew too long, saying = %q", got)
	}
}

func TestATurnBeginningOrEndingLeavesNothingBeingSaid(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	for _, event := range []string{
		`{"sessionId":"s1","type":"turn.start","text":"fix it"}`,
		`{"sessionId":"s1","type":"turn.start","text":""}`,
		`{"sessionId":"s1","type":"turn.complete","text":"Fixed."}`,
		`{"sessionId":"s1","type":"turn.complete","text":""}`,
	} {
		f.post("/api/bridge/say", say("s1", "a", 0, "Fix"))
		f.post("/api/bridge/event", `{"sessionId":"s1","type":"tool.done"}`)
		if got := f.saying("s1"); len(got) != 1 {
			t.Fatalf("before %s, saying = %q, want the block", event, got)
		}
		f.post("/api/bridge/event", event)
		if got := f.saying("s1"); len(got) != 0 {
			t.Errorf("after %s, saying = %q", event, got)
		}
	}
}

func TestASnapshotNamesWhatIsStillBeingSaid(t *testing.T) {
	f := newFixture(t)
	snapshot := func(rest string) {
		t.Helper()
		if code := f.post("/api/bridge/event", `{"agent":"opencode","sessionId":"ses_1","type":"snapshot","snapshot":{"status":"working","promptAt":1,"lastPrompt":"review it"`+rest+`}}`); code != http.StatusNoContent {
			t.Fatalf("snapshot = %d", code)
		}
	}
	block := func(key, text string) {
		t.Helper()
		if code := f.post("/api/bridge/say", `{"agent":"opencode","sessionId":"ses_1","key":"`+key+`","n":0,"text":"`+text+`"}`); code != http.StatusNoContent {
			t.Fatalf("say = %d", code)
		}
	}
	snapshot("")
	block("m1:0", "Looking.")
	block("m1:1", "Reading")
	block("m2:0", "And")

	snapshot(`,"said":["Looking."],"saying":["m1:1","m2:0","m3:0"]`)
	if got := f.saying("ses_1"); !slices.Equal(got, []string{"m1:1=Reading", "m2:0=And"}) {
		t.Errorf("after a snapshot naming two, saying = %q", got)
	}
	if got := f.state().Sessions[0].Said; !slices.Equal(got, []string{"Looking."}) {
		t.Errorf("said = %q", got)
	}
	snapshot(`,"said":["Looking."]`)
	if got := f.saying("ses_1"); len(got) != 0 {
		t.Errorf("after a snapshot naming none, saying = %q", got)
	}
}

// sse reads a stream of events, giving each as its name, empty for one
// unnamed, and its data. It leaves comments out.
func sse(t *testing.T, f *fixture) <-chan [2]string {
	t.Helper()
	res, err := f.srv.Client().Get(f.srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	out := make(chan [2]string, 64)
	go func() {
		defer close(out)
		var event [2]string
		lines := bufio.NewScanner(res.Body)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			switch name, value, _ := strings.Cut(lines.Text(), ": "); {
			case lines.Text() == "":
				if event != [2]string{} {
					out <- event
				}
				event = [2]string{}
			case name == "event":
				event[0] = value
			case name == "data":
				event[1] = value
			}
		}
	}()
	return out
}

func TestEventsStreamTellsWhatIsSaidAsItGrows(t *testing.T) {
	f := newFixture(t)
	f.connect("s1")
	f.connect("s2")
	if code := f.post("/api/bridge/say", say("s1", "old", 0, "Said before the page came.")); code != http.StatusNoContent {
		t.Fatalf("say = %d", code)
	}
	events := sse(t, f)
	next := func() (name string, b hub.Spoken, at time.Time) {
		t.Helper()
		select {
		case e, ok := <-events:
			if !ok {
				t.Fatal("the stream ended")
			}
			if e[0] == "say" {
				if err := json.Unmarshal([]byte(e[1]), &b); err != nil {
					t.Fatalf("a say event carries %q: %v", e[1], err)
				}
			}
			return e[0] + ":" + e[1], b, time.Now()
		case <-time.After(2 * time.Second):
			t.Fatal("no event came")
		}
		return
	}
	if name, _, _ := next(); name != ":hello" {
		t.Fatalf("first event = %q", name)
	}

	f.post("/api/bridge/say", say("s1", "a", 0, "One"))
	if name, _, _ := next(); name != ":change" {
		t.Fatalf("a block beginning sent %q, want a change", name)
	}
	f.post("/api/bridge/say", say("s1", "a", 1, " two"))
	name, first, began := next()
	if !strings.HasPrefix(name, "say:") || first.ID != "s1" || first.Key != "a" || first.Text != "One two" || first.Rev == 0 {
		t.Fatalf("a block growing sent %q", name)
	}

	// Writes that come faster than the stream reports are told of together,
	// each block once and whole, the latest written last.
	f.post("/api/bridge/say", say("s2", "b", 0, "Other"))
	if name, _, _ := next(); name != ":change" {
		t.Fatalf("a second block beginning sent %q, want a change", name)
	}
	f.post("/api/bridge/say", say("s2", "b", 1, " session"))
	f.post("/api/bridge/say", say("s1", "a", 2, " three"))
	f.post("/api/bridge/say", say("s1", "a", 3, " four"))
	_, second, at := next()
	_, third, _ := next()
	if second.ID != "s2" || second.Text != "Other session" || third.ID != "s1" || third.Text != "One two three four" {
		t.Errorf("after three writes, the stream told of %+v then %+v", second, third)
	}
	if !(second.Rev > first.Rev && third.Rev > second.Rev) {
		t.Errorf("revisions = %d, %d, %d, want each later than the last", first.Rev, second.Rev, third.Rev)
	}
	if gap := at.Sub(began); gap < sayPace*8/10 {
		t.Errorf("the stream told of what was said twice within %v, want no sooner than %v apart", gap, sayPace)
	}

	f.post("/api/bridge/event", `{"sessionId":"s1","type":"turn.complete","text":"One two three four"}`)
	if name, _, _ := next(); name != ":change" {
		t.Errorf("a block leaving sent %q, want a change", name)
	}
	select {
	case e := <-events:
		t.Errorf("with nothing more said, the stream sent %q", e)
	case <-time.After(3 * sayPace):
	}
}
