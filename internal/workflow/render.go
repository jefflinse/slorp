// Package workflow fills in a handoff's text, reads how a response ends, and
// decides what a run of a workflow does next.
package workflow

import (
	"slices"
	"strings"

	"github.com/jefflinse/slorp/internal/kb"
)

// Fill returns text with each variable it names filled in for a session of
// agent. A plain name is a variable when vars has it, {{phrases.name}} is a
// phrase when phrases has one by that name, and {{skills.name}} is the skill's
// Mention for agent when skills has the name. Anything else is left as
// written, and what a value or a phrase's text holds in braces is not filled
// in again.
func Fill(text string, vars map[string]string, phrases []kb.Phrase, agent string, skills []string) string {
	return kb.ExpandVariables(text, func(name string) (string, bool) {
		if n, ok := strings.CutPrefix(name, "phrases."); ok {
			if i := slices.IndexFunc(phrases, func(p kb.Phrase) bool { return p.Name == n }); i >= 0 {
				return phrases[i].Text, true
			}
			return "", false
		}
		if n, ok := strings.CutPrefix(name, "skills."); ok && slices.Contains(skills, n) {
			return Mention(agent, n), true
		}
		if strings.Contains(name, ".") {
			return "", false
		}
		v, ok := vars[name]
		return v, ok
	})
}

// Mention returns how a message to a session of agent, as kb.AgentOf names
// one, names the skill by that name: $slorp-name for Codex, @slorp-name for
// OpenCode, and /slorp:name for Claude Code and any other.
func Mention(agent, name string) string {
	switch agent {
	case kb.EngineCodex:
		return "$slorp-" + name
	case kb.EngineOpenCode:
		return "@slorp-" + name
	}
	return "/slorp:" + name
}

// Asked returns the phrases text names, each once, in the order first named.
// A name that is no phrase is left out.
func Asked(text string, phrases []kb.Phrase) []kb.Phrase {
	var asked []kb.Phrase
	for _, name := range kb.PhraseNames(text) {
		if i := slices.IndexFunc(phrases, func(p kb.Phrase) bool { return p.Name == name }); i >= 0 {
			asked = append(asked, phrases[i])
		}
	}
	return asked
}

// Ending returns which of phrases a response ends with: its last line that is
// not blank, with spaces, tabs and any of * _ and ` trimmed from both ends,
// equals the phrase's text whatever the case. The first of phrases that does
// is returned.
func Ending(response string, phrases []kb.Phrase) (kb.Phrase, bool) {
	lines := strings.Split(response, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSuffix(lines[i], "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		line = strings.Trim(line, " \t*_`")
		for _, p := range phrases {
			if p.Text != "" && strings.EqualFold(p.Text, line) {
				return p, true
			}
		}
		break
	}
	return kb.Phrase{}, false
}
