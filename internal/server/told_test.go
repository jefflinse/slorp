package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/jefflinse/slorp/internal/hub"
)

// jsSlice is text as OpenCode's plugin sends its first n UTF-16 units in
// JSON: a pair cut in half leaves its first unit escaped on its own.
func jsSlice(text string, n int) string {
	units := utf16.Encode([]rune(text))
	units = units[:min(len(units), n)]
	lone := ""
	if k := len(units); k > 0 && utf16.IsSurrogate(rune(units[k-1])) && (k < 2 || !utf16.IsSurrogate(rune(units[k-2]))) {
		lone, units = fmt.Sprintf(`\u%04x`, units[k-1]), units[:k-1]
	}
	b, _ := json.Marshal(string(utf16.Decode(units)))
	return strings.TrimSuffix(string(b), `"`) + lone + `"`
}

func TestAPromptOpenCodesBridgeTellsOfIsOneOfTheFormsHubGivesOfIt(t *testing.T) {
	f := newFixture(t)
	for name, text := range map[string]string{
		"at the limit":            strings.Repeat("a", hub.PromptLimit),
		"one over":                strings.Repeat("a", hub.PromptLimit+1),
		"cut on a space":          strings.Repeat("a", hub.PromptLimit-1) + " " + strings.Repeat("b", 5),
		"a pair across the limit": strings.Repeat("a", hub.PromptLimit-1) + "😀" + "c",
	} {
		id := "ses_" + strings.ReplaceAll(name, " ", "_")
		body := `{"agent":"opencode","sessionId":"` + id + `","type":"snapshot","snapshot":{"status":"idle","promptAt":1795844299500,"lastPrompt":` + jsSlice(text, hub.PromptLimit) + `}}`
		if code := f.post("/api/bridge/event", body); code != 204 {
			t.Fatalf("%s: snapshot = %d", name, code)
		}
		var kept string
		for _, s := range f.hub.Sessions() {
			if s.ID == id {
				kept = s.LastPrompt
			}
		}
		if !slices.Contains(hub.PromptsAs("opencode", text), kept) {
			t.Errorf("%s: kept %d runes ending %q, not a form hub.PromptsAs gives", name, len([]rune(kept)), kept[max(0, len(kept)-6):])
		}
		start, _ := json.Marshal(map[string]any{"agent": "opencode", "sessionId": id, "type": "turn.start", "text": text, "at": 1795844399500})
		if code := f.post("/api/bridge/event", string(start)); code != 204 {
			t.Fatalf("%s: turn.start = %d", name, code)
		}
		for _, s := range f.hub.Sessions() {
			if s.ID == id && !slices.Contains(hub.PromptsAs("opencode", text), s.LastPrompt) {
				t.Errorf("%s: a turn's start kept %d runes, not a form hub.PromptsAs gives", name, len([]rune(s.LastPrompt)))
			}
		}
	}
}
