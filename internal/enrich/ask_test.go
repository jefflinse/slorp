package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/testdb"
)

type askRequestSeen struct {
	Model           string
	MaxTokens       int    `json:"max_tokens"`
	ReasoningEffort string `json:"reasoning_effort"`
	Tools           []json.RawMessage
	ResponseFormat  struct {
		Type       string
		JSONSchema struct {
			Strict bool
			Schema struct {
				Properties struct {
					References *struct {
						MinItems int
						Items    struct{ Enum []string }
					}
				}
			}
		} `json:"json_schema"`
	} `json:"response_format"`
	Messages []askMessage
}

type askFake struct {
	calls   []toolCall
	answer  string
	onPlan  func()
	mu      sync.Mutex
	seen    []askRequestSeen
	byteLen []int
}

func (f *askFake) enricher(t *testing.T, h *hub.Hub) *Enricher {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v0/models":
			io.WriteString(w, `{"data":[{"id":"loaded","type":"llm","state":"loaded"}]}`)
		case "/v1/chat/completions":
			body, err := io.ReadAll(r.Body)
			var seen askRequestSeen
			if err != nil || json.Unmarshal(body, &seen) != nil {
				t.Errorf("unreadable completion request: %q", body)
			}
			f.mu.Lock()
			f.seen, f.byteLen = append(f.seen, seen), append(f.byteLen, len(body))
			f.mu.Unlock()
			reply := message{Content: f.answer}
			if len(seen.Tools) != 0 {
				if f.onPlan != nil {
					f.onPlan()
				}
				reply = message{ToolCalls: f.calls}
			}
			json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": reply}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &Enricher{Hub: h, BaseURL: srv.URL, client: srv.Client()}
}

func askCall(id, name, args string) toolCall {
	call := toolCall{ID: id, Type: "function"}
	call.Function.Name, call.Function.Arguments = name, args
	return call
}

func (f *askFake) reads(t *testing.T) []askRead {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) != 2 {
		t.Fatalf("got %d completions, want planning and final", len(f.seen))
	}
	plan, final := f.seen[0], f.seen[1]
	if len(plan.Tools) != 4 || len(final.Tools) != 0 || final.ResponseFormat.Type != "json_schema" ||
		!final.ResponseFormat.JSONSchema.Strict || plan.ReasoningEffort != "none" ||
		final.ReasoningEffort != "none" || final.MaxTokens <= 0 {
		t.Errorf("unexpected tools, response format or generation settings")
	}
	if len(plan.Messages) != 2 || len(final.Messages) != len(f.calls)+3 ||
		final.Messages[2].Role != "assistant" || !slices.Equal(final.Messages[2].ToolCalls, f.calls) {
		t.Fatalf("final messages did not replay planner tool calls: %+v", final.Messages)
	}
	out := make([]askRead, len(f.calls))
	for i, msg := range final.Messages[3:] {
		if msg.Role != "tool" || msg.ToolCallID != f.calls[i].ID || json.Unmarshal([]byte(msg.Content), &out[i]) != nil {
			t.Fatalf("bad tool result for call %q: %+v", f.calls[i].ID, msg)
		}
	}
	return out
}

func askHub(t *testing.T, journal ...hub.Wrapup) *hub.Hub {
	t.Helper()
	st := testdb.Open(t)
	for _, entry := range journal {
		if err := st.Put("wrapup", entry.Day, entry); err != nil {
			t.Fatal(err)
		}
	}
	return hub.New(testdb.KB(t, st), st)
}

func TestAskPairsBothToolResultsAndValidatesSources(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	h := askHub(t)
	h.SetRoster("codex", []hub.Session{{
		ID: "closed", Agent: "codex", Status: hub.Idle, Title: "Storage design",
		ActiveAt: now, PromptAt: now, LastPrompt: "SQLite checkpoints during shutdown",
	}})
	h.SetRoster("codex", []hub.Session{
		{ID: "permission", Agent: "codex", Status: hub.Waiting, Title: "Dev server", WaitingFor: "permission prompt", Pending: &hub.Pending{Summary: "Allow the dev server"}},
		{ID: "idle", Agent: "codex", Status: hub.Idle, Title: "New database", LastPrompt: "waiting on SQLite", PromptAt: now.Add(time.Hour)},
		{ID: "another", Agent: "codex", Status: hub.Working, Title: "Schema", LastPrompt: "SQLite update", PromptAt: now.Add(2 * time.Hour)},
	})
	f := &askFake{
		calls:  []toolCall{askCall("lookup-a", "list_waiting", "{}"), askCall("lookup-b", "search_records", `{"terms":"SQLite checkpoints"}`)},
		answer: `{"answer":"Dev server is waiting for permission. Storage design discussed SQLite checkpoints during shutdown.","references":["r1","r2"]}`,
	}
	got, err := f.enricher(t, h).AnswerQuestion(ctx, hub.AskRequest{Question: "What is waiting on me and where did we discuss SQLite checkpoints?"})
	if err != nil {
		t.Fatal(err)
	}
	want := []hub.AskSource{{Kind: "session", ID: "permission", Label: "Dev server"}, {Kind: "session", ID: "closed", Label: "Storage design"}}
	if got.Model != "loaded" || !slices.Equal(got.Sources, want) || !strings.Contains(got.Answer, "permission") {
		t.Errorf("answer = %+v, want these sources: %+v", got, want)
	}
	reads := f.reads(t)
	if refs := f.seen[1].ResponseFormat.JSONSchema.Schema.Properties.References; refs == nil ||
		refs.MinItems != 1 || !slices.Equal(refs.Items.Enum, []string{"r1", "r2"}) {
		t.Errorf("final schema does not constrain citations to the offered references: %+v", refs)
	}
	waiting, search := reads[0], reads[1]
	if waiting.Total == nil || *waiting.Total != 1 || len(waiting.Records) != 1 || waiting.More ||
		waiting.Records[0].Reason != "permission prompt" || waiting.Records[0].Text != "Allow the dev server" {
		t.Errorf("waiting = %+v, want just the unfiled permission request", waiting)
	}
	if len(search.Records) != 1 || search.More || search.Records[0].State != "closed" ||
		search.Records[0].Text != "SQLite checkpoints during shutdown" || search.Records[0].Date != "2026-12-04" {
		t.Errorf("search = %+v, want the closed-session passage with both terms", search)
	}
}

func TestAskJournalUsesSubmissionLocalDateAndEntryState(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 15, 0, 0, time.UTC).In(time.FixedZone("PST", -8*60*60))
	const day = "2026-12-04"
	states := map[string]string{
		hub.WrapupReady:   "Checkpoint work landed",
		hub.WrapupPending: "The journal entry for 2026-12-04 is pending.",
		hub.WrapupFailed:  "The journal entry for 2026-12-04 could not be written.",
		hub.WrapupEmpty:   "The journal entry for 2026-12-04 is empty. Slorp recorded no session exchanges that day.",
		"unwritten":       "No journal entry has been written for 2026-12-04.",
	}
	for state, answer := range states {
		t.Run(state, func(t *testing.T) {
			var entries []hub.Wrapup
			if state != "unwritten" {
				entries = []hub.Wrapup{{Day: day, State: state, Headline: "Checkpoint work landed", Efforts: []hub.WrapupEffort{{Name: "Storage", Summary: "Tests passed."}}}}
			}
			h := askHub(t, entries...)
			f := &askFake{
				calls:  []toolCall{askCall("journal-call", "get_journal_day", `{"day":"2026-12-04"}`)},
				answer: `{"answer":"Checkpoint work landed","references":["r1"]}`,
			}
			e := f.enricher(t, h)
			got, err := e.answerQuestion(ctx, hub.AskRequest{Question: "What moved yesterday?"}, now)
			if err != nil || got.Answer != answer {
				t.Fatalf("answer = %+v, %v, want %q", got, err, answer)
			}
			var q askQuestion
			if err := json.Unmarshal([]byte(f.seen[0].Messages[1].Content), &q); err != nil || q.Today != "2026-12-05" || q.Yesterday != day {
				t.Errorf("the planner saw question data %+v, want yesterday in local time", q)
			}
			read := e.askJournal(day)
			if read.Day != day || read.State != state {
				t.Errorf("journal read = %+v", read)
			}
			switch state {
			case "unwritten":
				if len(read.Records) != 0 || len(got.Sources) != 0 {
					t.Errorf("unwritten day had records %+v and sources %+v", read.Records, got.Sources)
				}
			case hub.WrapupReady:
				read = f.reads(t)[0]
				if len(read.Records) != 2 || read.Records[0].Text != "Checkpoint work landed" ||
					read.Records[1].Text != "Tests passed." || len(got.Sources) != 1 || got.Sources[0].ID != day {
					t.Errorf("ready day had records %+v and sources %+v", read.Records, got.Sources)
				}
			default:
				if len(read.Records) != 1 || read.Records[0].Text != "" || len(got.Sources) != 1 || got.Sources[0].ID != day {
					t.Errorf("non-ready result showed old text: %+v", read.Records)
				}
			}
			if state != hub.WrapupReady && len(f.seen) != 1 {
				t.Errorf("journal state %q used %d completions, want just the planner", state, len(f.seen))
			}
		})
	}
}

func TestAskRechecksSimilarlyNamedCitationsByID(t *testing.T) {
	h := askHub(t)
	a := hub.Session{ID: "a", Agent: "codex", Status: hub.Idle, Title: "Storage", LastPrompt: "SQLite checkpoints"}
	b := hub.Session{ID: "b", Agent: "codex", Status: hub.Working, Title: "Storage", LastPrompt: "SQLite checkpoints"}
	h.SetRoster("codex", []hub.Session{a, b})
	first := &askFake{
		calls:  []toolCall{askCall("search", "search_records", `{"terms":"SQLite checkpoints"}`)},
		answer: `{"answer":"Two Storage sessions matched.","references":["r1","r2"]}`,
	}
	question := "Where did we discuss SQLite checkpoints?"
	previous, err := first.enricher(t, h).AnswerQuestion(ctx, hub.AskRequest{Question: question})
	if err != nil || len(previous.Sources) != 2 {
		t.Fatalf("initial answer = %+v, %v", previous, err)
	}

	f := &askFake{
		calls:  []toolCall{askCall("recheck", "session_status", `{"ids":["a","b","gone"]}`)},
		answer: `{"answer":"One Storage session is still open and working.","references":["r1","r2"]}`,
		onPlan: func() { h.SetRoster("codex", []hub.Session{b}) },
	}
	previous.Sources = append(previous.Sources, hub.AskSource{Kind: "session", ID: "gone", Label: "Disappeared"})
	got, err := f.enricher(t, h).AnswerQuestion(ctx, hub.AskRequest{
		Question: "Which of those is still open?",
		History:  []hub.AskTurn{{Question: question, Answer: previous.Answer, Sources: previous.Sources}},
	})
	if err != nil || len(got.Sources) != 2 {
		t.Fatalf("follow-up answer = %+v, %v", got, err)
	}
	rows := f.reads(t)[0].Records
	if len(rows) != 3 || rows[0].ID != "a" || rows[0].State != "closed" || rows[1].ID != "b" ||
		rows[1].State != "open" || rows[1].Status != "working" || rows[2].State != "unavailable" ||
		rows[2].Label != "Disappeared" || rows[2].Reference != "" {
		t.Errorf("rechecked sessions = %+v", rows)
	}
}

func TestAskRejectsUnusableModelOutput(t *testing.T) {
	h := askHub(t)
	valid := askCall("call-a", "list_waiting", "{}")
	cases := []struct {
		name        string
		calls       []toolCall
		answer      string
		completions int
	}{
		{name: "tools omitted", completions: 1},
		{name: "unsupported tool", calls: []toolCall{askCall("x", "write_record", "{}")}, completions: 1},
		{name: "duplicate call id", calls: []toolCall{valid, valid}, completions: 1},
		{name: "too many calls", calls: []toolCall{valid, valid, valid, valid, valid}, completions: 1},
		{name: "invalid date", calls: []toolCall{askCall("x", "get_journal_day", `{"day":"2026-02-30"}`)}, completions: 1},
		{name: "session outside history", calls: []toolCall{askCall("x", "session_status", `{"ids":["bad"]}`)}, completions: 1},
		{name: "invented reference", calls: []toolCall{valid}, answer: `{"answer":"one","references":["r1"]}`, completions: 2},
		{name: "unstructured answer", calls: []toolCall{valid}, answer: `There is nothing waiting.`, completions: 2},
		{name: "empty answer", calls: []toolCall{valid}, answer: `{"answer":"   ","references":[]}`, completions: 2},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			f := &askFake{calls: tt.calls, answer: tt.answer}
			got, err := f.enricher(t, h).AnswerQuestion(ctx, hub.AskRequest{Question: "What is waiting?"})
			if err == nil || got.Model != "loaded" || got.Answer != "" || len(got.Sources) != 0 || len(f.seen) != tt.completions {
				t.Errorf("got %+v, %v, with %d completions", got, err, len(f.seen))
			}
		})
	}
}

func TestAskEmptyResultsAreUsable(t *testing.T) {
	f := &askFake{
		calls:  []toolCall{askCall("wait", "list_waiting", "{}"), askCall("search", "search_records", `{"terms":"SQLite checkpoints"}`)},
		answer: `{"answer":"Zero sessions are waiting. The search found no passages."}`,
	}
	got, err := f.enricher(t, askHub(t)).AnswerQuestion(ctx, hub.AskRequest{Question: "Anything waiting or discussing SQLite checkpoints?"})
	if err != nil || got.Answer == "" || got.Sources == nil || len(got.Sources) != 0 {
		t.Fatalf("answer = %+v, %v", got, err)
	}
	reads := f.reads(t)
	if refs := f.seen[1].ResponseFormat.JSONSchema.Schema.Properties.References; refs != nil {
		t.Errorf("final schema requested references without any offered: %+v", refs)
	}
	if reads[0].Total == nil || *reads[0].Total != 0 || len(reads[0].Records) != 0 || reads[0].More ||
		len(reads[1].Records) != 0 || reads[1].More {
		t.Errorf("empty results = %+v", reads)
	}
}

func TestAskSearchIncludesJournalPassagesAndReportsClipping(t *testing.T) {
	h := askHub(t, hub.Wrapup{Day: "2026-12-02", State: hub.WrapupReady, Headline: "Talked about SQLite checkpoints."})
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	var sessions []hub.Session
	for i := range askSearchRows {
		sessions = append(sessions, hub.Session{
			ID: fmt.Sprintf("session-%d", i), Agent: "codex", Status: hub.Idle,
			ActiveAt: at, PromptAt: at, LastPrompt: "Investigate SQLite checkpoints",
		})
	}
	h.SetRoster("codex", sessions)
	e := &Enricher{Hub: h}
	read := e.askSearch([]string{"SQLite", "checkpoints"}, time.Local)
	if len(read.Records) != askSearchRows || !read.More {
		t.Fatalf("search read %d records, more %v; want it clipped to %d", len(read.Records), read.More, askSearchRows)
	}
	if top := read.Records[0]; top.Kind != "journal" || top.ID != "2026-12-02" || top.Date != top.ID ||
		top.Text != "Talked about SQLite checkpoints." {
		t.Errorf("first result = %+v, want the strongest latest journal passage", top)
	}
}

func TestAskKeepsModelAndPromptSettingsForBothRequests(t *testing.T) {
	h := askHub(t)
	f := &askFake{
		calls:  []toolCall{askCall("wait", "list_waiting", "{}")},
		answer: `{"answer":"Nothing is waiting.","references":[]}`,
	}
	f.onPlan = func() {
		settings := h.Settings()
		settings.Model.URL = "http://localhost:1"
		settings.Model.Name = "new-model"
		settings.Prompts.Tasks[hub.ActAsk] = "Changed while the model planned."
		if _, err := h.SetSettings(settings); err != nil {
			t.Error(err)
		}
	}
	e := f.enricher(t, h)
	settings := h.Settings()
	settings.Model.URL, settings.Model.Name = e.BaseURL, "selected-model"
	settings.Prompts.Global = "Write in British English."
	settings.Prompts.Tasks[hub.ActAsk] = "Use a friendly tone."
	if _, err := h.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	resolves := 0
	e.Resolve = func(m hub.ModelSettings) Config {
		resolves++
		return Config{URL: m.URL, Model: m.Name}
	}
	got, err := e.AnswerQuestion(ctx, hub.AskRequest{Question: "What is waiting?"})
	if err != nil || got.Model != "selected-model" || resolves != 1 {
		t.Fatalf("answer = %+v, %v; resolved %d times", got, err, resolves)
	}
	f.reads(t)
	for _, seen := range f.seen {
		if seen.Model != got.Model || !strings.HasPrefix(seen.Messages[0].Content, "Write in British English.\n\nUse a friendly tone.\n\n") {
			t.Errorf("request settings = %q, %q", seen.Model, seen.Messages[0].Content)
		}
	}
}

func TestAskBoundsSerializedRequestsAndKeepsWholeRows(t *testing.T) {
	h := askHub(t)
	var sessions []hub.Session
	for i := range askWaitingRows + 1 {
		sessions = append(sessions, hub.Session{
			ID: fmt.Sprintf("s%d", i), Agent: "codex", Status: hub.Waiting, Title: strings.Repeat("日", hub.MaxAskLabelRunes),
			Pending: &hub.Pending{Summary: strings.Repeat("待", askExcerptRunes)},
		})
	}
	h.SetRoster("codex", sessions)
	f := &askFake{answer: `{"answer":"The waiting list is shortened.","references":["r1"]}`}
	for i := range askMaxCalls {
		f.calls = append(f.calls, askCall(fmt.Sprintf("wait-%d", i), "list_waiting", "{}"))
	}
	history := []hub.AskTurn{
		{Question: "oldest", Answer: strings.Repeat("待", hub.MaxAskAnswerRunes)},
		{Question: "middle", Answer: strings.Repeat("待", hub.MaxAskAnswerRunes)},
		{Question: "latest", Answer: "A short reply."},
	}
	got, err := f.enricher(t, h).AnswerQuestion(ctx, hub.AskRequest{Question: "What is waiting?", History: history})
	if err != nil || len(got.Sources) != 1 {
		t.Fatalf("answer = %+v, %v", got, err)
	}
	reads := f.reads(t)
	planned := f.seen[0].Messages[1].Content
	if strings.Contains(planned, "oldest") || !strings.Contains(planned, "latest") {
		t.Errorf("planning did not drop the oldest turn first")
	}
	for i, size := range f.byteLen {
		if size > askInputBytes {
			t.Errorf("request %d is %d bytes; want at most %d", i, size, askInputBytes)
		}
	}
	for _, read := range reads {
		if read.Total == nil || *read.Total != len(sessions) || !read.More ||
			len(read.Records) == 0 || len(read.Records) >= askWaitingRows || read.Records[0].Text != strings.Repeat("待", askExcerptRunes) {
			t.Errorf("bounded read gave %d records, more %v, total %v", len(read.Records), read.More, read.Total)
		}
	}
}

func TestAskHandlesOffAndCanceledRequests(t *testing.T) {
	f := &askFake{}
	e := f.enricher(t, askHub(t))
	withCancel, cancel := context.WithCancel(ctx)
	cancel()
	req := hub.AskRequest{Question: "What is waiting?"}
	if _, err := e.AnswerQuestion(withCancel, req); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled request: %v", err)
	}
	e.BaseURL = ""
	if _, err := e.AnswerQuestion(ctx, req); !errors.Is(err, hub.ErrAskModelOff) {
		t.Errorf("model off: %v", err)
	}
}
