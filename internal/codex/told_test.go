package codex

import (
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
)

func TestAPromptCodexTellsOfIsOneOfTheFormsHubGivesOfIt(t *testing.T) {
	for name, text := range map[string]string{
		"at the limit":            strings.Repeat("a", hub.PromptLimit),
		"one over":                strings.Repeat("a", hub.PromptLimit+1),
		"cut on a space":          strings.Repeat("a", hub.PromptLimit-1) + " " + strings.Repeat("b", 5),
		"a pair across the limit": strings.Repeat("a", hub.PromptLimit-1) + "😀" + "c",
	} {
		f := newFake(t)
		_, h := adapter(t, f)
		p := f.accept()
		p.connect(th(threadA, "name", "Fix the build"))
		p.reply(p.expect("account/rateLimits/read"), map[string]any{"rateLimits": map[string]any{}})
		p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{
			map[string]any{"turnId": turn1, "item": userItem("u1", text, 1795844299500)},
		}, "nextCursor": nil})
		s := session(t, h, threadA, "prompted", func(s hub.Session) bool { return s.LastPrompt != "" })
		if !slices.Contains(hub.PromptsAs(Agent, text), s.LastPrompt) {
			t.Errorf("%s: kept %d runes, not a form hub.PromptsAs gives", name, len([]rune(s.LastPrompt)))
		}
	}
}
