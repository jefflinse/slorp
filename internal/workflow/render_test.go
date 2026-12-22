package workflow_test

import (
	"cmp"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

func TestFillComesToEveryCaseTheHandoffCasesFileGives(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/handoff-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Fill []struct {
			Name    string            `json:"name"`
			Text    string            `json:"text"`
			Vars    map[string]string `json:"vars"`
			Phrases []kb.Phrase       `json:"phrases"`
			Skills  []string          `json:"skills"`
			Agent   string            `json:"agent"`
			Want    string            `json:"want"`
		} `json:"fill"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Fill) == 0 {
		t.Fatal("the file has no cases")
	}
	for _, c := range file.Fill {
		t.Run(c.Name, func(t *testing.T) {
			agent := cmp.Or(c.Agent, kb.EngineClaude)
			if got := workflow.Fill(c.Text, c.Vars, c.Phrases, agent, c.Skills); got != c.Want {
				t.Errorf("Fill(%q) for %s = %q, want %q", c.Text, agent, got, c.Want)
			}
		})
	}
}

func TestFillReadsSpacesInsideTheBracesAsJavaScriptDoes(t *testing.T) {
	vars := map[string]string{"a": "A"}
	for _, space := range []string{"\u00a0", "\u1680", "\u2003", "\u2028", "\u202f", "\u205f", "\u3000", "\ufeff", "\v", "\f", "\r"} {
		if got := workflow.Fill("{{"+space+"a"+space+"}}", vars, nil, kb.EngineClaude, nil); got != "A" {
			t.Errorf("a variable with %q inside the braces = %q, want A", space, got)
		}
	}
	for _, space := range []string{"\u0085", "\u180e", "\u200b"} {
		text := "{{" + space + "a}}"
		if got := workflow.Fill(text, vars, nil, kb.EngineClaude, nil); got != text {
			t.Errorf("a variable with %q inside the braces = %q, want it left as written", space, got)
		}
	}
	if got := workflow.Fill("{{{{a}} {{a}}}}", vars, nil, kb.EngineClaude, nil); got != "{{A A}}" {
		t.Errorf("braces around variables = %q", got)
	}
}

var (
	changes  = kb.Phrase{ID: "ph1", Name: "changes_required", Text: "CHANGES REQUIRED"}
	approved = kb.Phrase{ID: "ph2", Name: "work_approved", Text: "WORK APPROVED"}
	known    = []kb.Phrase{changes, approved}
)

func TestAskedGivesThePhrasesATextNamesOnceInTheOrderNamed(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       []kb.Phrase
	}{
		{"none", "no phrases here {{response}}", nil},
		{"one", "end with {{phrases.work_approved}}", []kb.Phrase{approved}},
		{"two, in the order named", "{{phrases.work_approved}} or {{ phrases.changes_required }}", []kb.Phrase{approved, changes}},
		{"one named twice", "{{phrases.changes_required}} {{phrases.changes_required}}", []kb.Phrase{changes}},
		{"one that is no phrase", "{{phrases.missing}} {{phrases.changes_required}}", []kb.Phrase{changes}},
		{"one named in the wrong case", "{{phrases.Changes_Required}}", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := workflow.Asked(c.text, known); !reflect.DeepEqual(got, c.want) {
				t.Errorf("Asked(%q) = %v, want %v", c.text, got, c.want)
			}
		})
	}
}

func TestEndingFindsThePhraseTheLastLineOfAResponseIs(t *testing.T) {
	for _, c := range []struct {
		name, response string
		want           *kb.Phrase
	}{
		{"a last line", "I looked.\nWORK APPROVED", &approved},
		{"only the phrase", "CHANGES REQUIRED", &changes},
		{"trailing blank lines", "Fine.\nWORK APPROVED\n\n  \n\t\n", &approved},
		{"carriage returns", "Fine.\r\nWORK APPROVED\r\n", &approved},
		{"a line of only a carriage return after it", "WORK APPROVED\r\n\r\n", &approved},
		{"emphasis marks", "Needs work.\n**CHANGES REQUIRED**", &changes},
		{"underscores and backticks", "x\n_`WORK APPROVED`_", &approved},
		{"spaces and tabs around", "x\n \t**WORK APPROVED**\t ", &approved},
		{"another case", "x\nchanges required", &changes},
		{"a phrase in the middle of a line", "I say CHANGES REQUIRED to you", nil},
		{"a phrase at the end of a longer line", "Verdict: WORK APPROVED", nil},
		{"a phrase on an earlier line only", "WORK APPROVED\nbut then I thought again", nil},
		{"two phrases, the last line wins", "CHANGES REQUIRED\nWORK APPROVED", &approved},
		{"two phrases, the earlier one last", "WORK APPROVED\nCHANGES REQUIRED", &changes},
		{"a line of only marks", "WORK APPROVED\n***", nil},
		{"no response", "", nil},
		{"only blank lines", "\n \r\n\t\n", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := workflow.Ending(c.response, known)
			if c.want == nil {
				if ok || got != (kb.Phrase{}) {
					t.Errorf("Ending(%q) = %v, %v, want none", c.response, got, ok)
				}
				return
			}
			if !ok || got != *c.want {
				t.Errorf("Ending(%q) = %v, %v, want %v", c.response, got, ok, *c.want)
			}
		})
	}
	if got, ok := workflow.Ending("WORK APPROVED", nil); ok {
		t.Errorf("Ending with no phrases known = %v", got)
	}
}
