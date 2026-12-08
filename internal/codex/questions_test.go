package codex

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

func planPrompt(id string, other bool, options ...string) map[string]any {
	choices := make([]map[string]any, 0, len(options))
	for _, label := range options {
		choices = append(choices, map[string]any{"label": label, "description": "A fixture option."})
	}
	return map[string]any{"id": id, "header": "Fixture", "question": "Which?", "isOther": other,
		"isSecret": false, "options": choices}
}

func planForm(prompts ...map[string]any) map[string]any {
	return map[string]any{"threadId": threadA, "turnId": turn1, "itemId": "call_q", "isBlocking": true,
		"autoResolutionMs": nil, "questions": prompts}
}

func TestClassifyPlanModeQuestions(t *testing.T) {
	q := planPrompt("first", true, "Slow", "Fast, with review")
	plain := planForm(q, planPrompt("second", false, "Maple", "Cedar"))
	for _, tc := range []struct {
		name string
		form map[string]any
		ok   bool
	}{
		{"plain with repeated question text", plain, true},
		{"malformed questions", set(plain, "questions", []string{"unexpected"}), false},
		{"empty", planForm(), false},
		{"missing id", planForm(set(q, "id", unset{})), false},
		{"duplicate id", planForm(q, q), false},
		{"blank option", planForm(planPrompt("first", true, " ", "Fast")), false},
		{"duplicate option", planForm(planPrompt("first", true, "Fast", "Fast")), false},
		{"duplicate other", planForm(planPrompt("first", true, "Fast", otherChoice)), false},
		{"no options", planForm(planPrompt("first", true)), false},
		{"secret", planForm(set(q, "isSecret", true)), false},
		{"non-blocking", set(plain, "isBlocking", false), false},
		{"timed", set(plain, "autoResolutionMs", 500), false},
		{"unknown request field", set(plain, "somethingNew", true), false},
		{"unknown question field", planForm(set(q, "somethingNew", true)), false},
		{"unknown option field", planForm(set(q, "options", []map[string]any{{"label": "One", "somethingNew": true}})), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.form)
			req := &request{method: userInputRequest, params: raw}
			(&Adapter{}).classify(req, &record{})
			p := req.pending
			if req.answerable != tc.ok || !p.Question || !p.Ordered || !p.NoDismiss || !p.NoDeny {
				t.Fatalf("answerable = %v, prompt = %+v", req.answerable, p)
			}
		})
	}
}

func TestPlanModeQuestionAnswerAndReconnect(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.working(threadA)
	form := planForm(planPrompt("pace", true, "Slow", "Fast, with review"), planPrompt("name", false, "Maple", "Cedar"))
	terminal := p.ask(userInputRequest, form)
	s := session(t, h, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil })
	if s.WaitingFor != "question" || !s.Pending.Answerable || !strings.Contains(s.Pending.Input, `"label":"None of the above"`) {
		t.Fatalf("prompt = %+v", s.Pending)
	}
	id := s.Pending.ID
	if h.Decide(id, hub.Decision{Behavior: hub.Allow}) || h.Decide(id, hub.Decision{Behavior: hub.Deny}) ||
		h.Answer(id, map[string][]string{"Which?": {"Slow"}}) {
		t.Fatal("accepted a permission decision or legacy answer for a Plan-mode question")
	}
	for _, picks := range [][][]string{{{"Slow"}}, {{"Slow"}, {}}, {{"Made up"}, {"Maple"}},
		{{otherChoice, " "}, {"Maple"}}, {{otherChoice}, {"Maple", "A note"}}, {{otherChoice, "A", "B"}, {"Maple"}}} {
		if h.AnswerSelections(id, picks) {
			t.Fatalf("accepted invalid selections %v", picks)
		}
	}
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": terminal})
	session(t, h, threadA, "answered in terminal", func(s hub.Session) bool { return s.Pending == nil })
	valid := [][]string{{otherChoice, "Switch to stages, then review."}, {"Maple"}}
	if h.AnswerSelections(id, valid) {
		t.Fatal("accepted an answer after the terminal replied")
	}
	p.unanswered(50*time.Millisecond, terminal)

	p.ask(userInputRequest, form)
	before := session(t, h, threadA, "another question", func(s hub.Session) bool { return s.Pending != nil }).Pending.ID
	p.ws.CloseNow()
	q := f.accept()
	q.working(threadA)
	q.ids = 40
	replayed := q.ask(userInputRequest, form)
	after := session(t, h, threadA, "question replayed", func(s hub.Session) bool {
		return s.Pending != nil && s.Pending.ID != before
	}).Pending.ID
	if h.AnswerSelections(before, valid) || !h.AnswerSelections(after, valid) || h.AnswerSelections(after, valid) {
		t.Fatal("the replayed request did not accept exactly one answer under its new Slorp id")
	}
	if got := string(q.response(replayed).Result); got != `{"answers":{"name":{"answers":["Maple"]},"pace":{"answers":["None of the above","user_note: Switch to stages, then review."]}}}` {
		t.Fatalf("answer = %s", got)
	}
	session(t, h, threadA, "answered in Slorp", func(s hub.Session) bool { return s.Pending == nil })
	q.unanswered(50*time.Millisecond, replayed)
}
