package codex

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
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
			var ev struct {
				ThreadID string `json:"threadId"`
				TurnID   string `json:"turnId"`
				ItemID   string `json:"itemId"`
				Delta    string `json:"delta"`
			}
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
