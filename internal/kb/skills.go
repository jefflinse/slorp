package kb

import (
	"slices"
	"strings"
)

// Skill is a procedure a session can be told to use. A handoff's text or a
// node's instructions names one as {{skills.name}}.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body"`
}

// SkillNames returns the names a text writes as {{skills.name}}, each once,
// in the order first written.
func SkillNames(text string) []string {
	names := []string{}
	ExpandVariables(text, func(name string) (string, bool) {
		if n, ok := strings.CutPrefix(name, "skills."); ok && !slices.Contains(names, n) {
			names = append(names, n)
		}
		return "", false
	})
	return names
}

// AgentDefinition gives a session its standing instructions. A profile
// stores only the name, so workflows can travel without the library.
type AgentDefinition struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Instructions string `json:"instructions"`
}
