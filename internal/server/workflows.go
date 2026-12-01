package server

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jefflinse/slorp/internal/claude"
	"github.com/jefflinse/slorp/internal/codex"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/opencode"
	"github.com/jefflinse/slorp/internal/workflow"
)

// wholeReply returns the whole of the latest message s's agent wrote that
// ends as kept does, whether it is whole, and when it is not what stood in
// the way: kept itself when it is not cut, and otherwise what history reads
// of it from the session's own record.
func wholeReply(ctx context.Context, history map[string]History, s hub.Session, kept string) (text string, whole bool, why string) {
	read := history[s.Agent].Reply
	switch {
	case !hub.MayBeCut(kept):
		return kept, true, ""
	case read == nil:
		return kept, false, "this agent keeps no record Slorp can read"
	}
	said, err := read(ctx, s.ID, strings.TrimSpace(strings.TrimLeft(kept, "…�")))
	switch {
	case err != nil:
		return kept, false, err.Error()
	case said == "":
		return kept, false, "the session's record does not hold it"
	}
	return said, true, ""
}

// RunSessions starts, reads and stops the sessions of runs' nodes as the page
// does its own: through a Starter, the records history reads by agent, and
// the Starter's launchers.
type RunSessions struct {
	starter *Starter
	history map[string]History
}

// NewRunSessions returns RunSessions that start sessions through starter and
// read them through history, by agent.
func NewRunSessions(starter *Starter, history map[string]History) *RunSessions {
	return &RunSessions{starter: starter, history: history}
}

// Start begins the session a start act asks for, as the New Session dialog
// does from the act's profile, named and first told as the act says, with
// the act's message as the id of what it is first told. startRuntime reaches
// a Codex session alone. A Claude Code session launched and not filed, which
// goes on all the same, is started.
func (n *RunSessions) Start(ctx context.Context, a workflow.Act, dir, effort string, startRuntime bool) (string, string, error) {
	in := ProfileRequest(a.Profile, dir, effort, a.Name, a.Text)
	in.Message, in.StartRuntime = a.Message, startRuntime && in.Agent == codex.Agent
	id, job, err := n.starter.Start(ctx, in)
	if errors.Is(err, ErrNotFiled) && cmp.Or(in.Agent, claude.Agent) == claude.Agent && (id != "" || job != "") {
		slog.WarnContext(ctx, "a run's session was started and not filed", "session_id", id, "job", job, "error", err)
		return id, job, nil
	}
	return id, job, err
}

// Response returns the whole of a session's latest response that ends as
// tail does, or with tail empty the whole of what it last said, as GET
// /api/sessions/{id}/response reads it.
func (n *RunSessions) Response(ctx context.Context, sessionID, tail string) (string, error) {
	s, ok := n.open(sessionID)
	if !ok {
		return "", errors.New("the session is not open")
	}
	if tail == "" {
		tail = s.LastReply
	}
	text, whole, why := wholeReply(ctx, n.history, s, tail)
	if !whole {
		return "", errors.New(why)
	}
	return text, nil
}

// Stop stops a session in the background through its agent's launcher, as
// the page's Stop does.
func (n *RunSessions) Stop(ctx context.Context, sessionID string) error {
	s, ok := n.open(sessionID)
	launcher := n.starter.launchers[s.Agent]
	switch {
	case !ok:
		return errors.New("the session is not open")
	case launcher == nil || s.Job == "":
		return errors.New("only a session running in the background can be stopped")
	}
	if err := launcher.Stop(ctx, s.Job); err != nil && !errors.Is(err, hub.ErrStopUnconfirmed) {
		return err
	}
	return nil
}

// Ready returns what keeps sessions of profiles from being started in dir and
// filed under effort now, as the Starter's Ready says, and an effort that is
// not there.
func (n *RunSessions) Ready(dir, effort string, profiles []kb.Profile, startRuntime bool) []string {
	problems := n.starter.Ready(dir, profiles, startRuntime)
	if effort != "" && !n.starter.kb.Has(effort) {
		problems = append(problems, "There is no such effort.")
	}
	return problems
}

// TellsEnds reports whether an open session's agent tells Slorp how each of
// its turns ends, as the session's own bridge shows: a Claude Code session's
// when its bridge has told how one of its turns ended or says it is of a
// version that does, an OpenCode session's when its own plugin's version
// does, and a Codex session's always.
func (n *RunSessions) TellsEnds(s hub.Session) bool {
	switch s.Agent {
	case claude.Agent:
		return len(s.Ends) > 0 || claude.TellsEnds(s.PluginVersion)
	case opencode.Agent:
		return opencode.TellsEnds(s.PluginVersion)
	case codex.Agent:
		return true
	}
	return false
}

func (n *RunSessions) open(id string) (hub.Session, bool) {
	sessions := n.starter.hub.Sessions()
	i := slices.IndexFunc(sessions, func(s hub.Session) bool { return s.ID == id })
	if i < 0 {
		return hub.Session{}, false
	}
	return sessions[i], true
}

// runRoutes serves the runs runs follows.
func runRoutes(mux *http.ServeMux, runs *workflow.Engine) {
	failed := func(w http.ResponseWriter, err error) {
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, workflow.ErrNoSuchRun), errors.Is(err, workflow.ErrNoSuchHeld), errors.Is(err, workflow.ErrNoSuchNode):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, workflow.ErrNotSaved):
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case errors.Is(err, workflow.ErrNotRead):
			http.Error(w, err.Error(), http.StatusBadGateway)
		case errors.Is(err, workflow.ErrClosed):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		default:
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	}

	// A run is checked and begun, and answered with its id or, when it
	// cannot begin, with what keeps it from beginning.
	mux.HandleFunc("POST /api/runs", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Workflow     string         `json:"workflow"`
			Dir          string         `json:"dir"`
			Effort       string         `json:"effort"`
			Input        string         `json:"input"`
			From         *workflow.From `json:"from"`
			StartRuntime bool           `json:"startRuntime"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		if dir, err := directory(in.Dir); err == nil {
			in.Dir = dir
		}
		id, problems, err := runs.Begin(in.Workflow, in.Dir, in.Effort, in.Input, in.From, in.StartRuntime)
		switch {
		case len(problems) > 0:
			writeJSON(w, http.StatusBadRequest, problems)
		case err != nil:
			failed(w, err)
		default:
			writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
		}
	})

	mux.HandleFunc("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		run, ok := runs.Get(r.PathValue("id"))
		if !ok {
			failed(w, workflow.ErrNoSuchRun)
			return
		}
		writeJSON(w, http.StatusOK, run)
	})

	mux.HandleFunc("POST /api/runs/{id}/held/{held}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Do     string `json:"do"`
			Text   string `json:"text"`
			Phrase string `json:"phrase"`
			Edge   string `json:"edge"`
			End    string `json:"end"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		id, held := r.PathValue("id"), r.PathValue("held")
		switch in.Do {
		case "send":
			failed(w, runs.Send(id, held, in.Text))
		case "drop":
			failed(w, runs.Drop(id, held))
		case "phrase":
			failed(w, runs.Choose(id, held, in.Phrase))
		case "route":
			failed(w, runs.Route(id, held, in.Edge, in.End))
		default:
			http.Error(w, `do is "send", "drop", "phrase" or "route"`, http.StatusBadRequest)
		}
	})

	mux.HandleFunc("POST /api/runs/{id}/nodes/{node}/latest", func(w http.ResponseWriter, r *http.Request) {
		failed(w, runs.UseLatest(r.Context(), r.PathValue("id"), r.PathValue("node")))
	})

	mux.HandleFunc("POST /api/runs/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		failed(w, runs.Stop(r.PathValue("id")))
	})
}
