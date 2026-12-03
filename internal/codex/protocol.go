package codex

import (
	"encoding/json"
	"strconv"
	"strings"
)

// message is one JSON-RPC message as the app server frames it, without the
// "jsonrpc" member: a response when ID is set and Method is not, a request
// from the server when both are, and a notification when only Method is.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

func (m message) isResponse() bool     { return len(m.ID) > 0 && m.Method == "" }
func (m message) isRequest() bool      { return len(m.ID) > 0 && m.Method != "" }
func (m message) isNotification() bool { return len(m.ID) == 0 && m.Method != "" }

// callID reads the id of a response to one of Slorp's own calls, which are
// numbered; ok is false for an id Slorp did not give.
func (m message) callID() (int64, bool) {
	n, err := strconv.ParseInt(string(m.ID), 10, 64)
	return n, err == nil
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return "codex: " + e.Message }

// notYet reports whether an error means the thread has not run its first
// turn, which another client must wait for and is not a failure.
func notYet(err error) bool {
	e, ok := err.(*rpcError)
	return ok && (strings.Contains(e.Message, "no rollout found") || strings.Contains(e.Message, "not materialized yet"))
}

// notLoaded reports whether an error means the thread is not loaded.
func notLoaded(err error) bool {
	e, ok := err.(*rpcError)
	return ok && strings.Contains(e.Message, "not loaded")
}

type initializeResult struct {
	UserAgent string `json:"userAgent"`
	CodexHome string `json:"codexHome"`
}

// agentOf splits a user agent such as "codex-tui/0.173.0 (Mac OS) ..." into
// the name the daemon carries and the Codex version.
func agentOf(userAgent string) (name, version string) {
	first, _, _ := strings.Cut(userAgent, " ")
	name, version, _ = strings.Cut(first, "/")
	return name, version
}

type thread struct {
	ID              string       `json:"id"`
	Name            *string      `json:"name"`
	Preview         string       `json:"preview"`
	Cwd             string       `json:"cwd"`
	Model           string       `json:"model"`
	ReasoningEffort *string      `json:"reasoningEffort"`
	GitInfo         *gitInfo     `json:"gitInfo"`
	CreatedAt       int64        `json:"createdAt"`
	UpdatedAt       int64        `json:"updatedAt"`
	Status          threadStatus `json:"status"`
	Ephemeral       bool         `json:"ephemeral"`
	ParentThreadID  *string      `json:"parentThreadId"`
	AgentNickname   *string      `json:"agentNickname"`
	AgentRole       *string      `json:"agentRole"`
	Path            *string      `json:"path"`
}

type gitInfo struct {
	Branch *string `json:"branch"`
}

type threadStatus struct {
	Type        string   `json:"type"`
	ActiveFlags []string `json:"activeFlags"`
}

const (
	statusNotLoaded   = "notLoaded"
	statusIdle        = "idle"
	statusActive      = "active"
	statusSystemError = "systemError"

	flagApproval = "waitingOnApproval"
	flagInput    = "waitingOnUserInput"
)

func (s threadStatus) has(flag string) bool {
	for _, f := range s.ActiveFlags {
		if f == flag {
			return true
		}
	}
	return false
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

type turn struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	StartedAt   *int64     `json:"startedAt"`
	CompletedAt *int64     `json:"completedAt"`
	Error       *turnError `json:"error"`
	Items       []item     `json:"items"`
}

type turnError struct {
	Message string `json:"message"`
	// CodexErrorInfo is a name such as "cyberPolicy", or an object for
	// some errors.
	CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

// item is any thread item; only the members of its type are set.
type item struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	StartedAtMs   *int64 `json:"startedAtMs"`
	CompletedAtMs *int64 `json:"completedAtMs"`

	// userMessage
	ClientID *string       `json:"clientId"`
	Content  []userContent `json:"content"`
	// agentMessage
	Text  string  `json:"text"`
	Phase *string `json:"phase"`
	// commandExecution, fileChange, collabAgentToolCall
	Status  string `json:"status"`
	Command string `json:"command"`
	Cwd     string `json:"cwd"`
	// fileChange
	Changes []fileChange `json:"changes"`
	// collabAgentToolCall
	Tool              string   `json:"tool"`
	Prompt            *string  `json:"prompt"`
	ReceiverThreadIDs []string `json:"receiverThreadIds"`
	Model             *string  `json:"model"`
	ReasoningEffort   *string  `json:"reasoningEffort"`
}

const (
	itemUser       = "userMessage"
	itemAgent      = "agentMessage"
	itemCommand    = "commandExecution"
	itemFileChange = "fileChange"
	itemCompaction = "contextCompaction"
	itemCollab     = "collabAgentToolCall"

	phaseFinal = "final_answer"
)

type userContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// text is what a user message said, its text parts joined.
func (it item) text() string {
	if it.Type != itemUser {
		return it.Text
	}
	var parts []string
	for _, c := range it.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// finished reports whether an item is done changing.
func (it item) finished() bool {
	return it.CompletedAtMs != nil || (it.Status != "" && it.Status != "inProgress")
}

type fileChange struct {
	Path string          `json:"path"`
	Diff string          `json:"diff"`
	Kind json.RawMessage `json:"kind"`
}

type itemEvent struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	Item     item   `json:"item"`
}

// deltaEvent is a piece of an agent message, as it is written.
type deltaEvent struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Delta    string `json:"delta"`
}

type turnEvent struct {
	ThreadID string `json:"threadId"`
	Turn     turn   `json:"turn"`
}

type threadEvent struct {
	Thread thread `json:"thread"`
}

type statusEvent struct {
	ThreadID string       `json:"threadId"`
	Status   threadStatus `json:"status"`
}

type nameEvent struct {
	ThreadID   string  `json:"threadId"`
	ThreadName *string `json:"threadName"`
}

type threadIDEvent struct {
	ThreadID string `json:"threadId"`
}

type settingsEvent struct {
	ThreadID       string `json:"threadId"`
	ThreadSettings struct {
		Model           *string `json:"model"`
		ReasoningEffort *string `json:"reasoningEffort"`
	} `json:"threadSettings"`
}

type tokenBreakdown struct {
	InputTokens           int `json:"inputTokens"`
	CachedInputTokens     int `json:"cachedInputTokens"`
	CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
	OutputTokens          int `json:"outputTokens"`
	TotalTokens           int `json:"totalTokens"`
}

type tokenUsage struct {
	Total              tokenBreakdown `json:"total"`
	Last               tokenBreakdown `json:"last"`
	ModelContextWindow *int           `json:"modelContextWindow"`
}

type usageEvent struct {
	ThreadID   string     `json:"threadId"`
	TokenUsage tokenUsage `json:"tokenUsage"`
}

type rateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins *int    `json:"windowDurationMins"`
	ResetsAt           *int64  `json:"resetsAt"`
}

type rateLimits struct {
	Primary   *rateLimitWindow `json:"primary"`
	Secondary *rateLimitWindow `json:"secondary"`
}

type rateLimitsEvent struct {
	RateLimits rateLimits `json:"rateLimits"`
}

type resolvedEvent struct {
	ThreadID  string          `json:"threadId"`
	RequestID json.RawMessage `json:"requestId"`
}

type loadedList struct {
	Data       []string `json:"data"`
	NextCursor *string  `json:"nextCursor"`
}

type readResult struct {
	Thread thread `json:"thread"`
}

type itemsPage struct {
	Data []struct {
		TurnID      string `json:"turnId"`
		Item        item   `json:"item"`
		StartedAtMs *int64 `json:"startedAtMs"`
	} `json:"data"`
	NextCursor json.RawMessage `json:"nextCursor"`
}

type turnsPage struct {
	Data       []turn  `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

type unsubscribeResult struct {
	Status string `json:"status"`
}

type startResult struct {
	Thread thread `json:"thread"`
}

type turnStartResult struct {
	Turn turn `json:"turn"`
}

type model struct {
	ID                        string `json:"id"`
	Model                     string `json:"model"`
	DisplayName               string `json:"displayName"`
	Hidden                    bool   `json:"hidden"`
	IsDefault                 bool   `json:"isDefault"`
	DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

type modelList struct {
	Data       []model `json:"data"`
	NextCursor *string `json:"nextCursor"`
}
