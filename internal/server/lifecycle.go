package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/jefflinse/slorp/internal/claude"
	"github.com/jefflinse/slorp/internal/codex"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/terminal"
)

type launchCatalog interface {
	LaunchOptions(context.Context, string) (hub.LaunchOptions, error)
}

type resumeCommander interface {
	ResumeCommand(id, dir string) string
}

// attachCommander is a launcher whose running sessions can be opened in a
// terminal: AttachCommand gives the shell command that opens the one running
// as job, and ok is false when it runs none.
type attachCommander interface {
	AttachCommand(job string) (command string, ok bool, err error)
}

// keptResumeCommander is a launcher whose resume command can name the Codex
// sandbox and approvals kept for a session.
type keptResumeCommander interface {
	ResumeCommandAs(id, dir, sandbox, approvals string) (string, error)
}

// notCarried is a resume command refused because it cannot name what was
// kept for its session, in the words of why.
type notCarried struct{ error }

// resumeCommand is the shell command that resumes one of an agent's closed
// sessions in a terminal, in the directory it worked in, naming the Codex
// sandbox and approvals k kept for it. It is errNoCommand for an agent that
// has none, and a notCarried when the command cannot name what was kept.
func resumeCommand(launchers map[string]Launcher, k *kb.Store, agent, id, dir string) (string, error) {
	if kept := k.CodexPermissionsOf(id); agent == codex.Agent && kept != (kb.CodexPermissions{}) {
		launcher, ok := launchers[agent].(keptResumeCommander)
		if !ok {
			return "", notCarried{errors.New("Slorp cannot name this session's sandbox and approvals in a command to reopen it")}
		}
		command, err := launcher.ResumeCommandAs(id, dir, kept.Sandbox, kept.Approvals)
		if err != nil {
			return "", notCarried{err}
		}
		return command, nil
	}
	if launcher, ok := launchers[agent].(resumeCommander); ok {
		return launcher.ResumeCommand(id, dir), nil
	}
	if agent == claude.Agent && launchers[agent] != nil {
		return "cd -- " + hub.ShellQuote(dir) + " && " + hub.ShellQuote(claudeBin(launchers)) + " --resume " + hub.ShellQuote(id), nil
	}
	return "", errNoCommand
}

func claudeBin(launchers map[string]Launcher) string {
	if a, ok := launchers[claude.Agent].(*claude.Adapter); ok {
		return a.Bin
	}
	return "claude"
}

var (
	errNoSession     = errors.New("no such session")
	errOpenElsewhere = errors.New("this session is open in a terminal of its own; only a background or a closed session can be opened in another")
	errNoCommand     = errors.New("this agent has no resume command")
)

// terminalCommand is the shell command that opens a session in a terminal:
// one that attaches to a session running in the background, or the one that
// resumes a closed session. A session open in a terminal of its own, or
// reported open in one though not yet known, has none.
func terminalCommand(h *hub.Hub, k *kb.Store, launchers map[string]Launcher, id string) (string, error) {
	for _, s := range h.Sessions() {
		if s.ID != id {
			continue
		}
		if s.Job == "" {
			return "", errOpenElsewhere
		}
		if l, ok := launchers[s.Agent].(attachCommander); ok {
			if command, ok, err := l.AttachCommand(s.Job); ok || err != nil {
				return command, err
			}
		}
		if s.Agent != claude.Agent {
			return "", errOpenElsewhere
		}
		attach := hub.ShellQuote(claudeBin(launchers)) + " attach " + hub.ShellQuote(s.Job)
		if s.Cwd == "" {
			return attach, nil
		}
		return "cd -- " + hub.ShellQuote(s.Cwd) + " && " + attach, nil
	}
	if h.HeldOpen(id) {
		return "", errOpenElsewhere
	}
	s, ok := h.Archive(id)
	if !ok {
		return "", errNoSession
	}
	return resumeCommand(launchers, k, s.Agent, id, s.Cwd)
}

func lifecycleError(w http.ResponseWriter, err error, id string) {
	code := http.StatusBadGateway
	switch {
	case errors.Is(err, hub.ErrLaunchInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, hub.ErrLifecycleConflict):
		code = http.StatusConflict
	case errors.Is(err, hub.ErrRuntimeAbsent):
		writeJSON(w, http.StatusConflict, map[string]string{"sessionId": id, "error": "Codex is not running", "code": "runtime_absent"})
		return
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = http.StatusGatewayTimeout
	}
	if errors.Is(err, hub.ErrLifecycleUnknown) {
		writeJSON(w, code, map[string]string{"sessionId": id, "error": err.Error(), "outcome": "unknown"})
		return
	}
	if id != "" {
		writeJSON(w, code, map[string]string{"sessionId": id, "error": err.Error()})
		return
	}
	http.Error(w, err.Error(), code)
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func operationFingerprint(kind, id string, input any) string {
	b, _ := json.Marshal(struct {
		Kind, ID string
		Input    any
	}{kind, id, input})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// startLocalShape is LocalStart as every earlier shape of a start had it.
type startLocalShape struct {
	Thinking    bool     `json:"thinking"`
	Temperature *float64 `json:"temperature"`
}

// startShapeF46b2b7 is a start as POST /api/sessions journaled it from
// f46b2b7, before it took startRuntime.
type startShapeF46b2b7 struct {
	RequestID   string           `json:"requestId"`
	Agent       string           `json:"agent"`
	Dir         string           `json:"dir"`
	Name        string           `json:"name"`
	Prompt      string           `json:"prompt"`
	Effort      string           `json:"effort"`
	Role        string           `json:"role"`
	Model       string           `json:"model"`
	AgentName   string           `json:"agentName"`
	Variant     string           `json:"variant"`
	EffortLevel string           `json:"effortLevel"`
	Local       *startLocalShape `json:"local"`
}

// startShape9623dc6 is a start as POST /api/sessions journaled it from
// 9623dc6, before StartRequest named permissions.
type startShape9623dc6 struct {
	RequestID    string           `json:"requestId"`
	Agent        string           `json:"agent"`
	Dir          string           `json:"dir"`
	Name         string           `json:"name"`
	Prompt       string           `json:"prompt"`
	Effort       string           `json:"effort"`
	Role         string           `json:"role"`
	Model        string           `json:"model"`
	AgentName    string           `json:"agentName"`
	Variant      string           `json:"variant"`
	EffortLevel  string           `json:"effortLevel"`
	Local        *startLocalShape `json:"local"`
	StartRuntime bool             `json:"startRuntime"`
}

// startShape980e0a3 is a start as POST /api/sessions journaled it from
// 980e0a3, while StartRequest serialized its permission fields when they were
// empty.
type startShape980e0a3 struct {
	RequestID      string           `json:"requestId"`
	Agent          string           `json:"agent"`
	Dir            string           `json:"dir"`
	Name           string           `json:"name"`
	Prompt         string           `json:"prompt"`
	Effort         string           `json:"effort"`
	Role           string           `json:"role"`
	Model          string           `json:"model"`
	AgentName      string           `json:"agentName"`
	Variant        string           `json:"variant"`
	EffortLevel    string           `json:"effortLevel"`
	Local          *startLocalShape `json:"local"`
	PermissionMode string           `json:"permissionMode"`
	CodexSandbox   string           `json:"codexSandbox"`
	CodexApprovals string           `json:"codexApprovals"`
	StartRuntime   bool             `json:"startRuntime"`
}

// resumeShapeF46b2b7 is a reopen as POST /api/archive/{id}/resume journaled
// it from f46b2b7, before it took startRuntime.
type resumeShapeF46b2b7 struct {
	RequestID string `json:"requestId"`
	Prompt    string `json:"prompt"`
}

// startShapes and resumeShapes make the earlier shapes a start and a reopen
// were journaled in.
var (
	startShapes = []func() any{
		func() any { return new(startShapeF46b2b7) },
		func() any { return new(startShape9623dc6) },
		func() any { return new(startShape980e0a3) },
	}
	resumeShapes = []func() any{func() any { return new(resumeShapeF46b2b7) }}
)

// fingerprints returns the fingerprint of the operation kind on id with
// input, then the fingerprints it had in each earlier shape that holds it,
// each once. A shape holds input when, of today's encoding of input and that
// shape's of the same request, a field both have is the same and a field only
// one has is empty: a request that sets what a shape lacks has no fingerprint
// in it.
func fingerprints(kind, id string, input any, earlier ...func() any) []string {
	out := []string{operationFingerprint(kind, id, input)}
	today, err := json.Marshal(input)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(today, &fields) != nil {
		return out
	}
	for _, shape := range earlier {
		v := shape()
		if json.Unmarshal(today, v) != nil || !holds(fields, v) {
			continue
		}
		if f := operationFingerprint(kind, id, v); !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// holds reports whether shape's encoding carries fields as they are.
func holds(fields map[string]json.RawMessage, shape any) bool {
	b, err := json.Marshal(shape)
	var held map[string]json.RawMessage
	if err != nil || json.Unmarshal(b, &held) != nil {
		return false
	}
	for k, v := range fields {
		if h, ok := held[k]; ok && !bytes.Equal(h, v) || !ok && !empty(v) {
			return false
		}
	}
	for k, h := range held {
		if _, ok := fields[k]; !ok && !empty(h) {
			return false
		}
	}
	return true
}

func empty(v json.RawMessage) bool {
	switch string(v) {
	case `""`, "false", "null", "0":
		return true
	}
	return false
}

// startFingerprints returns the fingerprints of a start, as POST
// /api/sessions journals it, that fingerprints returns.
func startFingerprints(in StartRequest) []string {
	return fingerprints("start", "", struct {
		RequestID string `json:"requestId"`
		StartRequest
	}{"", in}, startShapes...)
}

func replayLifecycle(h *hub.Hub, w http.ResponseWriter, key, fingerprint string, earlier ...string) bool {
	if key == "" {
		return false
	}
	if !requestIDPattern.MatchString(key) {
		http.Error(w, "requestId must be 1–128 ASCII letters, digits, '.', '_', ':' or '-' and start with a letter or digit", http.StatusBadRequest)
		return true
	}
	result, exists, err := h.ReplayLifecycle(key, fingerprint, earlier...)
	if err != nil {
		lifecycleError(w, err, "")
		return true
	}
	if exists {
		writeJSON(w, result.Status, result)
		return true
	}
	return false
}

// journalLifecycle reserves before work and persists the final response before
// network delivery. The fingerprint covers parsed parameters, not prompt text alone;
// what was journaled under one of earlier is the same request's.
func journalLifecycle(h *hub.Hub, w http.ResponseWriter, r *http.Request, key, fingerprint, id string, earlier ...string) (http.ResponseWriter, *http.Request, func(), bool) {
	if key == "" {
		return w, r, func() {}, true
	}
	if replayLifecycle(h, w, key, fingerprint, earlier...) {
		return nil, nil, nil, false
	}
	result, admitted, err := h.BeginLifecycle(key, fingerprint, id, earlier...)
	if err != nil {
		lifecycleError(w, err, id)
		return nil, nil, nil, false
	}
	if !admitted {
		writeJSON(w, result.Status, result)
		return nil, nil, nil, false
	}
	response := &bridgeResponse{header: make(http.Header)}
	ctx := hub.WithLaunchCheckpoint(r.Context(), func(id string) error { return h.CheckpointLifecycle(key, id) })
	finish := func() {
		var result hub.LifecycleResult
		if json.Unmarshal(response.body.Bytes(), &result) != nil {
			result.Error = strings.TrimSpace(response.body.String())
		}
		result.Status = response.status
		if result.Status == 0 {
			result.Status, result.Outcome, result.Error = 500, "unknown", "operation ended without a recorded response"
		}
		if result.Outcome == "" {
			result.Outcome = "error"
			if result.Status >= 200 && result.Status < 300 {
				result.Outcome = "accepted"
			}
		}
		result, err := h.CompleteLifecycle(key, result)
		if err != nil {
			slog.ErrorContext(r.Context(), "recording lifecycle result", "error", err)
			result.Status = http.StatusServiceUnavailable
		}
		writeJSON(w, result.Status, result)
	}
	return response, r.WithContext(ctx), finish, true
}

func lifecycleRoutes(mux *http.ServeMux, h *hub.Hub, k *kb.Store, launchers map[string]Launcher, terminals Terminals) {
	mux.HandleFunc("GET /api/agents/{agent}/launch-options", func(w http.ResponseWriter, r *http.Request) {
		catalog, ok := launchers[r.PathValue("agent")].(launchCatalog)
		if !ok {
			http.Error(w, "this agent has no launch options", http.StatusNotFound)
			return
		}
		dir, err := directory(r.URL.Query().Get("dir"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		options, err := catalog.LaunchOptions(r.Context(), dir)
		if err != nil {
			lifecycleError(w, err, "")
			return
		}
		writeJSON(w, http.StatusOK, options)
	})
	mux.HandleFunc("GET /api/sessions/{id}/resume-command", func(w http.ResponseWriter, r *http.Request) {
		id, agent, dir := r.PathValue("id"), "", ""
		for _, s := range h.Sessions() {
			if s.ID == id {
				agent, dir = s.Agent, s.Cwd
				break
			}
		}
		if agent == "" {
			if s, ok := h.Archive(id); ok {
				agent, dir = s.Agent, s.Cwd
			}
		}
		if agent == "" {
			http.Error(w, "no such session", http.StatusNotFound)
			return
		}
		command, err := resumeCommand(launchers, k, agent, id, dir)
		var refused notCarried
		switch {
		case errors.As(err, &refused):
			http.Error(w, err.Error(), http.StatusConflict)
			return
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"cwd": dir, "command": command})
	})

	// Opens a session in a window of the user's terminal emulator. The
	// command run there is Slorp's own; the request names only the session.
	mux.HandleFunc("POST /api/sessions/{id}/terminal", func(w http.ResponseWriter, r *http.Request) {
		var in struct{}
		if !readJSON(w, r, &in) {
			return
		}
		app := ""
		if terminals != nil {
			app = h.Settings().Terminal
			if !slices.ContainsFunc(terminals.Apps(), func(a terminal.App) bool { return a.ID == app }) {
				app = terminals.Default()
			}
		}
		if app == "" {
			http.Error(w, "Slorp knows no terminal emulator on this machine", http.StatusBadRequest)
			return
		}
		command, err := terminalCommand(h, k, launchers, r.PathValue("id"))
		var refused notCarried
		switch {
		case errors.As(err, &refused):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, errNoSession):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, errOpenElsewhere):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, errNoCommand):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			if err := terminals.Open(r.Context(), app, command); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
}
