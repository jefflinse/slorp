package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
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
// goes on all the same, is started. A launch that failed once it named its
// session's job, of Claude Code's, whose roster may yet list it, or of
// another agent's still open, is returned with an error wrapping
// hub.ErrLifecycleUnknown.
func (n *RunSessions) Start(ctx context.Context, a workflow.Act, dir, effort string, startRuntime bool) (string, string, error) {
	in := ProfileRequest(a.Profile, dir, effort, a.Name, a.Text)
	in.Message, in.StartRuntime = a.Message, startRuntime && in.Agent == codex.Agent
	id, job, err := n.starter.Start(ctx, in)
	isClaude := cmp.Or(in.Agent, claude.Agent) == claude.Agent
	switch {
	case err == nil || id == "" && job == "" || errors.Is(err, hub.ErrLifecycleUnknown):
	case isClaude && errors.Is(err, ErrNotFiled):
		slog.WarnContext(ctx, "a run's session was started and not filed", "session_id", id, "job", job, "error", err)
		return id, job, nil
	case isClaude && job != "", slices.ContainsFunc(n.starter.hub.Sessions(), func(s hub.Session) bool { return s.ID == id || job != "" && s.Job == job }):
		return id, job, fmt.Errorf("%w: %w", hub.ErrLifecycleUnknown, err)
	}
	return id, job, err
}

// Reopen waits for the archived session to appear in the live roster again.
// In particular, Claude's background command can return before its roster
// lists the resumed conversation. No workflow input goes through Resume.
func (n *RunSessions) Reopen(ctx context.Context, agent, id string, startRuntime bool) (string, error) {
	changed, unsubscribe := n.starter.hub.Subscribe()
	defer unsubscribe()
	a, archived := n.starter.hub.Archive(id)
	if s, ok := n.open(id); ok && s.Agent == agent {
		return s.Job, nil
	}
	if !archived || a.Agent != agent || n.starter.launchers[agent] == nil {
		return "", errors.New("Slorp could not find the node's session to reopen it.")
	}
	dir, err := directory(a.Cwd)
	if err != nil {
		return "", err
	}
	if err := n.starter.resumeArchived(ctx, a, dir, "", startRuntime); err != nil {
		return "", fmt.Errorf("Could not reopen the node's session: %w", err)
	}
	for {
		if s, ok := n.open(id); ok && s.Agent == agent {
			return s.Job, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return "", fmt.Errorf("The reopened session did not appear in Slorp: %w", ctx.Err())
		}
	}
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

// Stop stops a session of agent in the background through its launcher, as
// the page's Stop does, by job or, with job empty, by the job the session
// with that id is listed as running as now. A stop the launcher could not
// confirm is taken to have been made.
func (n *RunSessions) Stop(ctx context.Context, agent, sessionID, job string) error {
	if job == "" {
		s, ok := n.open(sessionID)
		if !ok {
			return errors.New("the session is not open")
		}
		agent, job = cmp.Or(agent, s.Agent), s.Job
	}
	launcher := n.starter.launchers[agent]
	if launcher == nil || job == "" {
		return errors.New("only a session running in the background can be stopped")
	}
	if err := launcher.Stop(ctx, job); err != nil && !errors.Is(err, hub.ErrStopUnconfirmed) {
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

// Why Slorp cannot tell that a session says how its turns end.
const (
	endsTooOld = "The session's plugin is too old to say how a turn ended."
	endsUnseen = "Slorp has not seen this session end a turn, so it cannot tell that it says how one ended. Let it finish a turn first."
)

// UntoldEnds returns why Slorp cannot tell, from an open session's own
// bridge, that its agent tells how each of its turns ends, empty when it can.
// A Claude Code session tells once its bridge has told how one of its turns
// ended or given a version that does, and has not been seen to while it has
// done neither. An OpenCode session tells when its bridge gave a version that
// does; one connected that gave none, or any session that gave a version that
// does not, is too old, and one with no bridge is refused for that alone. A Codex
// session always tells.
func (n *RunSessions) UntoldEnds(s hub.Session) string {
	switch {
	case s.Agent == codex.Agent,
		s.Agent == claude.Agent && (len(s.Ends) > 0 || claude.TellsEnds(s.PluginVersion)),
		s.Agent == opencode.Agent && opencode.TellsEnds(s.PluginVersion):
		return ""
	case s.Agent == claude.Agent && s.PluginVersion == "":
		return endsUnseen
	case s.Agent == opencode.Agent && s.PluginVersion == "" && !s.CanReply:
		return ""
	}
	return endsTooOld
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
		case errors.Is(err, workflow.ErrNodeChanged):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, workflow.ErrClosed):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		default:
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	}

	type beginning struct {
		Workflow string `json:"workflow"`
		Dir      string `json:"dir"`
		Effort   string `json:"effort"`
		Input    string `json:"input"`
		From     *struct {
			Node    string  `json:"node"`
			Session string  `json:"session"`
			Label   *string `json:"label"`
		} `json:"from"`
		StartRuntime bool `json:"startRuntime"`
	}
	begin := func(w http.ResponseWriter, in beginning, from *workflow.From) {
		if dir, err := directory(in.Dir); err == nil {
			in.Dir = dir
		}
		id, problems, err := runs.Begin(in.Workflow, in.Dir, in.Effort, in.Input, from, in.StartRuntime)
		switch {
		case len(problems) > 0:
			writeJSON(w, http.StatusBadRequest, problems)
		case err != nil:
			failed(w, err)
		default:
			writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
		}
	}

	// A run is checked and begun from its input, and answered with its id or,
	// when it cannot begin, with what keeps it from beginning. One from a
	// session is begun through POST /api/runs/from alone.
	mux.HandleFunc("POST /api/runs", func(w http.ResponseWriter, r *http.Request) {
		var in beginning
		if !readJSON(w, r, &in) {
			return
		}
		if in.From != nil {
			http.Error(w, "a run from a session is begun through POST /api/runs/from", http.StatusBadRequest)
			return
		}
		begin(w, in, nil)
	})

	// A run is begun from an open session as the node of the workflow it
	// names by its id and the label it had when it was chosen.
	mux.HandleFunc("POST /api/runs/from", func(w http.ResponseWriter, r *http.Request) {
		var in beginning
		if !readJSON(w, r, &in) {
			return
		}
		switch {
		case in.From == nil:
			http.Error(w, "a run from a session names the session and its node", http.StatusBadRequest)
		case in.From.Label == nil:
			http.Error(w, "the node's label as it was chosen is required", http.StatusBadRequest)
		default:
			begin(w, in, &workflow.From{Node: in.From.Node, Session: in.From.Session, Label: *in.From.Label})
		}
	})

	mux.HandleFunc("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		run, ok := runs.Get(r.PathValue("id"))
		if !ok {
			failed(w, workflow.ErrNoSuchRun)
			return
		}
		// The transcript is read incrementally through the timeline route.
		run.TimelineCount, run.Timeline = len(run.Timeline), nil
		writeJSON(w, http.StatusOK, run)
	})

	mux.HandleFunc("GET /api/runs/{id}/timeline", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("after"), "0"))
		if err != nil || after < 0 {
			http.Error(w, "Invalid timeline offset", http.StatusBadRequest)
			return
		}
		events, ok := runs.EventsAfter(r.PathValue("id"), after)
		if !ok {
			failed(w, workflow.ErrNoSuchRun)
			return
		}
		writeJSON(w, http.StatusOK, events)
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
