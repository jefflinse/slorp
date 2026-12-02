package hub

import (
	"strings"
	"unicode/utf16"
)

// PromptHead is a prompt as Claude Code's and Codex's adapters keep it as
// LastPrompt: without the space round it and, when longer than PromptLimit
// runes, cut to that many and marked with an ellipsis.
func PromptHead(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= PromptLimit {
		return string(r)
	}
	return string(r[:PromptLimit]) + "…"
}

// PromptsAs returns each form in which a session of agent told text can show
// it as LastPrompt: as its bridge's turn start gives it whole, and as the
// path that cuts it gives it. OpenCode's plugin cuts a prompt to PromptLimit
// UTF-16 units, which can leave half a surrogate pair that decodes as U+FFFD,
// and its bridge then keeps at most PromptLimit runes of that.
func PromptsAs(agent, text string) []string {
	switch agent {
	case "claude":
		return []string{text, PromptHead(text)}
	case "codex":
		return []string{PromptHead(text)}
	case "opencode":
		units := utf16.Encode([]rune(text))
		cut := []rune(string(utf16.Decode(units[:min(len(units), PromptLimit)])))
		return []string{text, string(cut[:min(len(cut), PromptLimit)])}
	}
	return []string{text}
}

// SameTurnPrompt reports whether a and b are forms of one prompt: the same
// as PromptHead keeps each, any mark of a cut aside.
func SameTurnPrompt(a, b string) bool {
	kept := func(s string) string { return strings.TrimSuffix(PromptHead(s), "…") }
	return kept(a) == kept(b)
}

// NewerPrompt reports whether s shows a prompt told since the turn its
// latest end closed began, other than the one that began that turn.
func NewerPrompt(s Session, closed Ended) bool {
	return s.PromptAt.After(s.ClosedTurnAt) && !SameTurnPrompt(s.LastPrompt, closed.Prompt)
}
