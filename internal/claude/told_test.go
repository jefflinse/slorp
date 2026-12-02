package claude

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
)

// awkward are prompts whose cutting is easy to get wrong: at the limit, one
// over, cut on a space, and with a pair of UTF-16 units across the limit.
var awkward = map[string]string{
	"at the limit":            strings.Repeat("a", hub.PromptLimit),
	"one over":                strings.Repeat("a", hub.PromptLimit+1),
	"cut on a space":          strings.Repeat("a", hub.PromptLimit-1) + " " + strings.Repeat("b", 5),
	"a pair across the limit": strings.Repeat("a", hub.PromptLimit-1) + "😀" + "c",
}

func TestAPromptReadFromATranscriptIsOneOfTheFormsHubGivesOfIt(t *testing.T) {
	for name, text := range awkward {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		appendTo(t, path, line(t, user(text)))
		tl := &tail{path: path}
		tl.read()
		if !slices.Contains(hub.PromptsAs(Agent, text), tl.lastPrompt) {
			t.Errorf("%s: read %d runes as %q…, not a form hub.PromptsAs gives", name, len([]rune(tl.lastPrompt)), tl.lastPrompt[max(0, len(tl.lastPrompt)-8):])
		}
	}
}
