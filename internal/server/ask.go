package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jefflinse/slorp/internal/hub"
)

// QuestionAnswerer answers questions from Slorp's records, including any
// cited sources, using the local model.
type QuestionAnswerer interface {
	AnswerQuestion(context.Context, hub.AskRequest) (hub.AskResult, error)
}

const (
	askBodyLimit     = 256 << 10
	askSourceIDLimit = 256
)

func askHandler(h *hub.Hub, answerer QuestionAnswerer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var in hub.AskRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, askBodyLimit))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			askBodyError(w, err)
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			askBodyError(w, err)
			return
		}
		if err := validateAsk(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		began := time.Now()
		var result hub.AskResult
		err := hub.ErrAskModelOff
		if answerer != nil {
			result, err = answerer.AnswerQuestion(r.Context(), in)
		}
		action := hub.Action{Kind: hub.ActAsk, At: began, Millis: time.Since(began).Milliseconds(), Model: result.Model}
		if err != nil {
			// A provider error can echo the request or the generated output.
			status, message := askFailure(err)
			action.Error = message
			h.Acted(action)
			http.Error(w, message, status)
			return
		}
		action.Outcome = "Answered"
		for _, source := range result.Sources {
			switch source.Kind {
			case "session":
				action.Sessions = append(action.Sessions, hub.Named{ID: source.ID, Name: source.Label})
			case "journal":
				if !slices.Contains(action.Days, source.ID) {
					action.Days = append(action.Days, source.ID)
				}
			}
		}
		h.Acted(action)
		if result.Sources == nil {
			result.Sources = []hub.AskSource{}
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func askBodyError(w http.ResponseWriter, err error) {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		http.Error(w, "Ask request is too large.", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "Bad Ask request body.", http.StatusBadRequest)
}

func validateAsk(in *hub.AskRequest) error {
	in.Question = strings.TrimSpace(in.Question)
	if in.Question == "" {
		return errors.New("enter a question")
	}
	if utf8.RuneCountInString(in.Question) > hub.MaxAskQuestionRunes {
		return fmt.Errorf("a question can be at most %d characters long", hub.MaxAskQuestionRunes)
	}
	if len(in.History) > hub.MaxAskHistory {
		return fmt.Errorf("Ask accepts up to %d previous turns", hub.MaxAskHistory)
	}
	for i := range in.History {
		turn := &in.History[i]
		turn.Question = strings.TrimSpace(turn.Question)
		turn.Answer = strings.TrimSpace(turn.Answer)
		if turn.Question == "" || utf8.RuneCountInString(turn.Question) > hub.MaxAskQuestionRunes ||
			turn.Answer == "" || utf8.RuneCountInString(turn.Answer) > hub.MaxAskAnswerRunes ||
			len(turn.Sources) > hub.MaxAskSources {
			return errors.New("invalid previous Ask turn")
		}
		for _, source := range turn.Sources {
			if !validAskSource(source) {
				return errors.New("invalid previous Ask source")
			}
		}
	}
	return nil
}

func validAskSource(source hub.AskSource) bool {
	if strings.TrimSpace(source.Label) == "" || utf8.RuneCountInString(source.Label) > hub.MaxAskLabelRunes {
		return false
	}
	switch source.Kind {
	case "session":
		return len(source.ID) <= askSourceIDLimit && strings.TrimSpace(source.ID) != "" &&
			!strings.ContainsFunc(source.ID, unicode.IsControl)
	case "journal":
		_, err := time.Parse(time.DateOnly, source.ID)
		return err == nil
	default:
		return false
	}
}

func askFailure(err error) (int, string) {
	switch {
	case errors.Is(err, hub.ErrAskModelOff):
		return http.StatusServiceUnavailable, "Turn on the local model in Settings → Local Model to ask a question."
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "The local model took too long to answer."
	case errors.Is(err, context.Canceled):
		return http.StatusRequestTimeout, "The question was cancelled."
	default:
		return http.StatusBadGateway, "The local model could not complete the lookup."
	}
}
