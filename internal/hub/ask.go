package hub

import "errors"

// Ask requests carry recent turns from the page. The hub keeps only the Action.
const (
	MaxAskQuestionRunes = 2000
	MaxAskAnswerRunes   = 3000
	MaxAskLabelRunes    = 180
	MaxAskHistory       = 3
	MaxAskSources       = 6
)

var ErrAskModelOff = errors.New("Slorp is running without a local model")

type AskSource struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label"`
}

type AskTurn struct {
	Question string      `json:"question"`
	Answer   string      `json:"answer"`
	Sources  []AskSource `json:"sources"`
}

type AskRequest struct {
	Question string    `json:"question"`
	History  []AskTurn `json:"history"`
}

type AskResult struct {
	Answer  string      `json:"answer"`
	Model   string      `json:"model"`
	Sources []AskSource `json:"sources"`
}
