package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/testdb"
)

type answeringProber struct {
	prober
	answer func(context.Context, hub.AskRequest) (hub.AskResult, error)
}

func (p *answeringProber) AnswerQuestion(ctx context.Context, in hub.AskRequest) (hub.AskResult, error) {
	return p.answer(ctx, in)
}

func newAskServer(t *testing.T, p Prober) (*hub.Hub, http.Handler) {
	t.Helper()
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	return h, New(h, k, nil, nil, nil, nil, nil, nil, p, nil, nil, nil)
}

func postAsk(handler http.Handler, ctx context.Context, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/api/ask", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestAskReturnsSourcesAndRecordsOnlyTheOutcome(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	question := strings.Repeat("界", hub.MaxAskQuestionRunes)
	history := []hub.AskTurn{{
		Question: "private previous question",
		Answer:   "private previous answer",
		Sources:  []hub.AskSource{{Kind: "session", ID: "_workspace/checkout#42", Label: "Session one"}},
	}}
	result := hub.AskResult{
		Model:  "local-test",
		Answer: "private answer",
		Sources: []hub.AskSource{
			{Kind: "session", ID: "_workspace/checkout#42", Label: "Session one"},
			{Kind: "session", ID: "s2", Label: "Session two"},
			{Kind: "journal", ID: "2026-12-06", Label: "December 6"},
			{Kind: "journal", ID: "2026-12-04", Label: "December 4"},
			{Kind: "journal", ID: "2026-12-06", Label: "December 6"},
		},
	}
	calls := 0
	h, handler := newAskServer(t, &answeringProber{answer: func(got context.Context, in hub.AskRequest) (hub.AskResult, error) {
		calls++
		if got != ctx {
			t.Error("the model did not receive the request context")
		}
		if in.Question != question || !reflect.DeepEqual(in.History, history) {
			t.Errorf("wrong question or history passed to the model: %+v", in)
		}
		return result, nil
	}})
	body, _ := json.Marshal(hub.AskRequest{Question: "  " + question + "  ", History: history})
	w := postAsk(handler, ctx, string(body))
	var out hub.AskResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || !reflect.DeepEqual(out, result) {
		t.Fatalf("POST /api/ask = %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" || calls != 1 {
		t.Errorf("cache control = %q, model calls = %d", w.Header().Get("Cache-Control"), calls)
	}
	actions := h.Actions()
	if len(actions) != 1 {
		t.Fatalf("recorded %d actions, want 1", len(actions))
	}
	action := actions[0]
	wantSessions := []hub.Named{{ID: "_workspace/checkout#42", Name: "Session one"}, {ID: "s2", Name: "Session two"}}
	wantDays := []string{"2026-12-06", "2026-12-04"}
	if action.Kind != hub.ActAsk || action.Model != result.Model || action.Outcome != "Answered" ||
		action.Error != "" || !slices.Equal(action.Sessions, wantSessions) || !slices.Equal(action.Days, wantDays) ||
		action.Day != "" ||
		action.At.IsZero() || action.Millis < 0 {
		t.Errorf("wrong Ask action: %+v", action)
	}
	logged, _ := json.Marshal(action)
	if strings.Contains(string(logged), "private") || strings.Contains(string(logged), question) {
		t.Errorf("Ask conversation persisted in the action: %s", logged)
	}
}

func TestAskRejectsInvalidInputBeforeCallingTheModel(t *testing.T) {
	calls := 0
	h, handler := newAskServer(t, &answeringProber{answer: func(context.Context, hub.AskRequest) (hub.AskResult, error) {
		calls++
		return hub.AskResult{}, nil
	}})
	turnBody := func(history ...hub.AskTurn) string {
		t.Helper()
		body, err := json.Marshal(hub.AskRequest{Question: "Follow-up", History: history})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	pair := hub.AskTurn{Question: "Where was it?", Answer: "Over there."}
	withSource := func(kind, id, label string) string {
		turn := pair
		turn.Sources = []hub.AskSource{{Kind: kind, ID: id, Label: label}}
		return turnBody(turn)
	}
	tooManySources := pair
	tooManySources.Sources = slices.Repeat([]hub.AskSource{{Kind: "session", ID: "sid", Label: "Label"}}, hub.MaxAskSources+1)
	for _, tt := range []struct{ name, body string }{
		{"broken JSON", `{`},
		{"trailing JSON", `{"question":"Where?"} {}`},
		{"empty question", `{"question":"  "}`},
		{"unknown field", `{"question":"Where?","conversation":[]}`},
		{"question too long", fmt.Sprintf(`{"question":%q}`, strings.Repeat("界", hub.MaxAskQuestionRunes+1))},
		{"too many prior turns", turnBody(slices.Repeat([]hub.AskTurn{pair}, hub.MaxAskHistory+1)...)},
		{"failure in history", turnBody(hub.AskTurn{Question: "Where was it?"})},
		{"prior answer too long", turnBody(hub.AskTurn{Question: "Where?", Answer: strings.Repeat("界", hub.MaxAskAnswerRunes+1)})},
		{"too many sources", turnBody(tooManySources)},
		{"unknown source kind", withSource("effort", "s1", "Label")},
		{"blank session ID", withSource("session", "  ", "Label")},
		{"session ID with control character", withSource("session", "s1\n", "Label")},
		{"oversized session ID", withSource("session", strings.Repeat("s", askSourceIDLimit+1), "Label")},
		{"invalid journal day", withSource("journal", "2026-02-29", "Label")},
		{"missing citation label", withSource("session", "s1", "")},
		{"oversized citation label", withSource("session", "s1", strings.Repeat("界", hub.MaxAskLabelRunes+1))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if w := postAsk(handler, t.Context(), tt.body); w.Code != http.StatusBadRequest {
				t.Errorf("POST /api/ask = %d %s, want 400", w.Code, w.Body)
			}
		})
	}
	if w := postAsk(handler, t.Context(), `{"question":"Where?"}`+strings.Repeat(" ", askBodyLimit)); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized POST /api/ask = %d %s, want 413", w.Code, w.Body)
	}
	if calls != 0 {
		t.Errorf("invalid requests reached the model %d times", calls)
	}
	if actions := h.Actions(); len(actions) != 0 {
		t.Errorf("recorded actions for invalid requests: %+v", actions)
	}
}

func TestAskFailuresAreSafeAndRecordedSeparately(t *testing.T) {
	var failed error
	h, handler := newAskServer(t, &answeringProber{answer: func(context.Context, hub.AskRequest) (hub.AskResult, error) {
		return hub.AskResult{Model: "local-test"}, failed
	}})
	for _, tt := range []struct {
		err     error
		status  int
		message string
	}{
		{errors.New("provider echoed my private question and its private answer"), http.StatusBadGateway, "could not complete the lookup"},
		{errors.New("provider echoed another private question"), http.StatusBadGateway, "could not complete the lookup"},
		{fmt.Errorf("chat request: %w", context.DeadlineExceeded), http.StatusGatewayTimeout, "too long"},
		{context.Canceled, http.StatusRequestTimeout, "cancelled"},
		{hub.ErrAskModelOff, http.StatusServiceUnavailable, "Settings → Local Model"},
	} {
		failed = tt.err
		w := postAsk(handler, t.Context(), `{"question":"my private question"}`)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.message) || strings.Contains(w.Body.String(), "private") {
			t.Errorf("POST /api/ask for %v = %d %s", tt.err, w.Code, w.Body)
		}
	}
	actions := h.Actions()
	if len(actions) != 5 {
		t.Fatalf("recorded %d Ask actions for five failures", len(actions))
	}
	for _, action := range actions {
		if action.Kind != hub.ActAsk || action.Model != "local-test" || action.Outcome != "" ||
			action.Error == "" || strings.Contains(action.Error, "private") || action.Tries > 1 {
			t.Errorf("wrong action for Ask failure: %+v", action)
		}
	}
}

func TestAskWithoutAnAnswererPointsToModelSettings(t *testing.T) {
	_, handler := newAskServer(t, &prober{})
	w := postAsk(handler, t.Context(), `{"question":"What moved yesterday?"}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "Settings → Local Model") {
		t.Errorf("POST /api/ask without an answerer = %d %s", w.Code, w.Body)
	}
}
