package enrich

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jefflinse/slorp/internal/hub"
)

const (
	askWaitingRows  = 12
	askJournalRows  = 10
	askSearchRows   = 8
	askSearchRunes  = 160
	askSearchWords  = 8
	askExcerptRunes = 360
)

var askTools = []map[string]any{
	askTool("list_waiting", "Read all open sessions currently waiting on the developer, including unfiled sessions.",
		`{"type":"object","properties":{},"additionalProperties":false}`),
	askTool("get_journal_day", "Read the state and, when ready, the summary of a journal day.",
		`{"type":"object","properties":{"day":{"type":"string","description":"Local calendar day as YYYY-MM-DD"}},"required":["day"],"additionalProperties":false}`),
	askTool("search_records", "Search open and closed sessions and journal days for passages about a topic. Every search term must match.",
		`{"type":"object","properties":{"terms":{"type":"string","description":"Up to eight topical search words separated by spaces"}},"required":["terms"],"additionalProperties":false}`),
	askTool("session_status", "Recheck whether sessions from the recent cited sources are open or closed. Pass their exact source IDs.",
		`{"type":"object","properties":{"ids":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":6}},"required":["ids"],"additionalProperties":false}`),
}

func askTool(name, description, schema string) map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": name, "description": description, "parameters": json.RawMessage(schema),
	}}
}

type askRead struct {
	Day     string      `json:"day,omitempty"`
	State   string      `json:"state,omitempty"`
	Total   *int        `json:"total,omitempty"`
	Records []askRecord `json:"records"`
	More    bool        `json:"more"`
}

type askRecord struct {
	hub.AskSource
	Reference string `json:"reference,omitempty"`
	Date      string `json:"date,omitempty"`
	Where     string `json:"where,omitempty"`
	Text      string `json:"text,omitempty"`
	State     string `json:"state,omitempty"`
	Status    string `json:"status,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (e *Enricher) readQuestion(tool, arguments string, previous map[string]hub.AskSource, loc *time.Location) (askRead, error) {
	badArgs := errors.New("model supplied invalid lookup arguments")
	if len(arguments) > 4096 {
		return askRead{}, badArgs
	}
	switch tool {
	case "list_waiting":
		var args struct{}
		if !decodeAskObject(arguments, &args) {
			return askRead{}, badArgs
		}
		return e.askWaiting(), nil
	case "get_journal_day":
		var args struct{ Day string }
		if !decodeAskObject(arguments, &args) {
			return askRead{}, badArgs
		}
		day, err := time.Parse(time.DateOnly, args.Day)
		if err != nil || day.Format(time.DateOnly) != args.Day {
			return askRead{}, badArgs
		}
		return e.askJournal(args.Day), nil
	case "search_records":
		var args struct{ Terms string }
		if !decodeAskObject(arguments, &args) {
			return askRead{}, badArgs
		}
		words := strings.Fields(args.Terms)
		if len(words) == 0 || len(words) > askSearchWords || utf8.RuneCountInString(args.Terms) > askSearchRunes {
			return askRead{}, badArgs
		}
		return e.askSearch(words, loc), nil
	case "session_status":
		var args struct{ IDs []string }
		if !decodeAskObject(arguments, &args) || len(args.IDs) == 0 || len(args.IDs) > hub.MaxAskSources {
			return askRead{}, badArgs
		}
		for _, id := range args.IDs {
			if _, ok := previous[id]; !ok {
				return askRead{}, badArgs
			}
		}
		return e.askStatuses(args.IDs, previous), nil
	default:
		return askRead{}, errors.New("model requested an unsupported lookup")
	}
}

func (e *Enricher) askWaiting() askRead {
	total := 0
	out := askRead{Total: &total, Records: []askRecord{}}
	for _, s := range e.Hub.Sessions() {
		if s.Status != hub.Waiting {
			continue
		}
		total++
		if len(out.Records) == askWaitingRows {
			continue
		}
		row := askRecord{AskSource: askSession(s.ID, s.Label), Reason: askClip(s.WaitingFor, 100)}
		if s.Pending != nil {
			row.Text = askClip(s.Pending.Summary, askExcerptRunes)
		}
		out.Records = append(out.Records, row)
	}
	out.More = total > len(out.Records)
	return out
}

func (e *Enricher) askJournal(day string) askRead {
	out := askRead{Day: day, State: "unwritten", Records: []askRecord{}}
	w, ok := e.Hub.Wrapup(day)
	if !ok {
		return out
	}
	out.State = w.State
	source := askJournalSource(day)
	out.Records = append(out.Records, askRecord{AskSource: source})
	if w.State != hub.WrapupReady {
		return out
	}
	out.Records[0].Text = askClip(w.Headline, askExcerptRunes)
	add := func(part, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		if len(out.Records) == askJournalRows {
			out.More = true
			return
		}
		out.Records = append(out.Records, askRecord{AskSource: source, Where: part, Text: askClip(text, askExcerptRunes)})
	}
	for _, effort := range w.Efforts {
		name := askClip(effort.Name, 100)
		add(name, effort.Summary)
		for _, point := range effort.Points {
			add(name, point.Text)
		}
		for _, open := range effort.Open {
			add(name+" (left open)", open)
		}
	}
	return out
}

// An entry without a fresh summary answers a single journal lookup directly.
// The state alone cannot say what moved.
func askJournalStateAnswer(read askRead) (string, []hub.AskSource) {
	switch read.State {
	case "unwritten":
		return "No journal entry has been written for " + read.Day + ".", []hub.AskSource{}
	case hub.WrapupPending:
		return "The journal entry for " + read.Day + " is pending.", []hub.AskSource{askJournalSource(read.Day)}
	case hub.WrapupFailed:
		return "The journal entry for " + read.Day + " could not be written.", []hub.AskSource{askJournalSource(read.Day)}
	case hub.WrapupEmpty:
		return "The journal entry for " + read.Day + " is empty. Slorp recorded no session exchanges that day.", []hub.AskSource{askJournalSource(read.Day)}
	default:
		return "", nil
	}
}

func (e *Enricher) askSearch(words []string, loc *time.Location) askRead {
	terms := strings.Join(words, " ")
	type match struct {
		row   askRecord
		score int
		at    time.Time
	}
	var matches []match
	appendMatch := func(row askRecord, at time.Time) {
		if !at.IsZero() {
			row.Date = at.In(loc).Format(time.DateOnly)
		}
		excerpt := strings.ToLower(row.Text)
		score := 0
		for _, word := range words {
			if strings.Contains(excerpt, strings.ToLower(word)) {
				score++
			}
		}
		matches = append(matches, match{row: row, score: score, at: at})
	}
	hits, more := e.Hub.SearchPassages(terms)
	for _, hit := range hits {
		state := "open"
		if hit.Closed {
			state = "closed"
		}
		appendMatch(askRecord{AskSource: askSession(hit.SessionID, hit.Label), Where: hit.Where, Text: hit.Text, State: state}, hit.At)
	}
	for _, hit := range e.Hub.SearchJournal(terms) {
		at, _ := time.ParseInLocation(time.DateOnly, hit.Day, loc)
		appendMatch(askRecord{AskSource: askJournalSource(hit.Day), Text: hit.Text}, at)
	}
	slices.SortStableFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.score, a.score), b.at.Compare(a.at))
	})
	out := askRead{Records: []askRecord{}, More: more || len(matches) > askSearchRows}
	for _, hit := range matches[:min(len(matches), askSearchRows)] {
		out.Records = append(out.Records, hit.row)
	}
	return out
}

func (e *Enricher) askStatuses(ids []string, previous map[string]hub.AskSource) askRead {
	live := map[string]hub.Session{}
	for _, s := range e.Hub.Sessions() {
		live[s.ID] = s
	}
	out := askRead{Records: []askRecord{}}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		record := askRecord{AskSource: askSession(id, previous[id].Label), State: "unavailable"}
		if s, ok := live[id]; ok {
			record.AskSource, record.State, record.Status = askSession(id, s.Label), "open", string(s.Status)
		} else if a, ok := e.Hub.Archive(id); ok {
			record.AskSource, record.State = askSession(id, a.Label), "closed"
		}
		out.Records = append(out.Records, record)
	}
	return out
}

func askSession(id, label string) hub.AskSource {
	return hub.AskSource{Kind: "session", ID: id, Label: askClip(cmp.Or(strings.TrimSpace(label), "Unnamed session"), hub.MaxAskLabelRunes)}
}

func askJournalSource(day string) hub.AskSource {
	return hub.AskSource{Kind: "journal", ID: day, Label: "Journal · " + day}
}

func askClip(s string, limit int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > limit {
		return start(s, limit-1)
	}
	return s
}
