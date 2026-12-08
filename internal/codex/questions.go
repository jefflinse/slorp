package codex

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	userInputRequest = "item/tool/requestUserInput"
	otherChoice      = "None of the above"
)

var userInputFields = map[string]bool{
	"threadId": true, "turnId": true, "itemId": true, "questions": true, "isBlocking": true, "autoResolutionMs": true,
}

var questionFields = map[string]bool{
	"id": true, "header": true, "question": true, "options": true, "isOther": true, "isSecret": true,
}

var optionFields = map[string]bool{"label": true, "description": true}

type questionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type questionForm struct {
	Header   string           `json:"header,omitempty"`
	Question string           `json:"question"`
	Options  []questionOption `json:"options"`
	Notes    bool             `json:"notes,omitempty"`
}

// classifyQuestions presents the whole form or leaves it to the terminal.
// Codex keys answers by id even when prompts display the same text.
func (r *request) classifyQuestions() {
	p := &r.pending
	p.Tool, p.Question, p.Ordered = "Question", true, true
	p.Summary, p.Input = "a question", "Codex asks for input."
	var in struct {
		TurnID    string            `json:"turnId"`
		ItemID    string            `json:"itemId"`
		Blocking  bool              `json:"isBlocking"`
		Deadline  json.RawMessage   `json:"autoResolutionMs"`
		Questions []json.RawMessage `json:"questions"`
	}
	if json.Unmarshal(r.params, &in) != nil || len(in.Questions) == 0 {
		return
	}
	answerable := in.TurnID != "" && in.ItemID != "" && in.Blocking && null(in.Deadline) && !unknown(r.params, userInputFields)
	forms := make([]questionForm, 0, len(in.Questions))
	ids := make([]string, 0, len(in.Questions))
	for _, raw := range in.Questions {
		var q struct {
			ID       string            `json:"id"`
			Header   string            `json:"header"`
			Question string            `json:"question"`
			Options  []json.RawMessage `json:"options"`
			Other    bool              `json:"isOther"`
			Secret   bool              `json:"isSecret"`
		}
		if json.Unmarshal(raw, &q) != nil || strings.TrimSpace(q.Question) == "" {
			return
		}
		answerable = answerable && !q.Secret && strings.TrimSpace(q.ID) != "" && !slices.Contains(ids, q.ID) &&
			len(q.Options) > 0 && !unknown(raw, questionFields)
		form := questionForm{Header: q.Header, Question: q.Question, Notes: q.Other}
		for _, rawOption := range q.Options {
			var option questionOption
			if json.Unmarshal(rawOption, &option) != nil || strings.TrimSpace(option.Label) == "" {
				return
			}
			answerable = answerable && !unknown(rawOption, optionFields) &&
				!(q.Other && option.Label == otherChoice) &&
				!slices.ContainsFunc(form.Options, func(o questionOption) bool { return o.Label == option.Label })
			form.Options = append(form.Options, option)
		}
		if q.Other && len(form.Options) > 0 {
			form.Options = append(form.Options, questionOption{Label: otherChoice})
		}
		forms = append(forms, form)
		ids = append(ids, q.ID)
	}
	input, _ := json.Marshal(map[string]any{"questions": forms})
	p.Input, p.Summary = string(input), head(forms[0].Question, 300)
	r.answerable, r.questionIDs = answerable, ids
}

// questionAnswer restores the ids of the ordered answers validated by the
// hub. The terminal sends a note as a separate string after its choice.
func (r *request) questionAnswer(selections [][]string) any {
	type answer struct {
		Answers []string `json:"answers"`
	}
	answers := make(map[string]answer, len(r.questionIDs))
	for i, id := range r.questionIDs {
		picked := selections[i]
		if len(picked) == 2 {
			picked = []string{picked[0], "user_note: " + picked[1]}
		}
		answers[id] = answer{Answers: picked}
	}
	return struct {
		Answers map[string]answer `json:"answers"`
	}{answers}
}
