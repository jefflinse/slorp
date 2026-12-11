package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jefflinse/slorp/internal/claude"
	"github.com/jefflinse/slorp/internal/codex"
	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/opencode"
)

// agentNames are the agents Slorp starts sessions of, as the user knows them.
var agentNames = map[string]string{claude.Agent: "Claude Code", opencode.Agent: "OpenCode", codex.Agent: "Codex"}

// StartRequest is what a session is started with, as POST /api/sessions
// takes it: by Agent, Claude Code's when that is empty, in Dir, filed under
// Effort and given Role, each empty for none, and first told Prompt.
type StartRequest struct {
	Agent       string      `json:"agent"`
	Dir         string      `json:"dir"`
	Name        string      `json:"name"`
	Prompt      string      `json:"prompt"`
	Effort      string      `json:"effort"`
	Role        string      `json:"role"`
	Model       string      `json:"model"`
	AgentName   string      `json:"agentName"`
	Variant     string      `json:"variant"`
	EffortLevel string      `json:"effortLevel"`
	Local       *LocalStart `json:"local"`
	// PermissionMode is a Claude Code session's, on the local model or not,
	// and CodexSandbox and CodexApprovals a Codex session's, each as a
	// profile names it and empty for the agent's own configuration. Empty,
	// they are left out of a journaled start's fingerprint.
	PermissionMode string `json:"permissionMode,omitempty"`
	CodexSandbox   string `json:"codexSandbox,omitempty"`
	CodexApprovals string `json:"codexApprovals,omitempty"`
	// StartRuntime consents to starting the agent's server when it
	// is not running. Only Codex has one.
	StartRuntime bool `json:"startRuntime"`
	// Message is Slorp's id for Prompt, as hub.Launch has it. It is never
	// read from a request's body.
	Message string `json:"-"`
}

// LocalStart runs a Claude Code session on the local model in use, thinking
// or not, and at Temperature, nil for the model's own.
type LocalStart struct {
	Thinking    bool     `json:"thinking"`
	Temperature *float64 `json:"temperature"`
}

// Refused is a start refused before anything was launched, in the words
// POST /api/sessions answers it with.
type Refused string

func (r Refused) Error() string { return string(r) }

// ErrNotFiled is a start whose session was launched and could not be filed
// under its effort and role. Its conversation is kept, and a runtime its
// launcher reported is stopped.
var ErrNotFiled = errors.New("the session was started but could not be filed")

// Starter begins sessions in the background through each agent's launcher
// and files them. It keeps what the bridge hears of Claude Code's turns, by
// which the first turn of a session it started is tied to its Message, so a
// server and whatever else starts sessions must share one.
type Starter struct {
	hub       *hub.Hub
	kb        *kb.Store
	launchers map[string]Launcher
	host      string
	turns     *turnBook
	reopening sync.Map // archived session IDs being reopened by the page or a workflow
}

// NewStarter returns a Starter that starts sessions through launchers, by
// agent. A session Start begins on the local model reaches it through Slorp
// at host.
func NewStarter(h *hub.Hub, k *kb.Store, launchers map[string]Launcher, host string) *Starter {
	return &Starter{hub: h, kb: k, launchers: launchers, host: host, turns: newTurnBook()}
}

// resumeArchived reopens the recorded conversation using its saved permissions.
func (s *Starter) resumeArchived(ctx context.Context, a hub.Archived, dir, prompt string, startRuntime bool) error {
	if _, busy := s.reopening.LoadOrStore(a.ID, true); busy {
		return fmt.Errorf("%w: the session is already reopening", hub.ErrLifecycleConflict)
	}
	defer s.reopening.Delete(a.ID)
	if s.hub.HeldOpen(a.ID) || slices.ContainsFunc(s.hub.Sessions(), func(o hub.Session) bool { return o.ID == a.ID }) {
		return hub.ErrLifecycleConflict
	}
	if a.Agent == codex.Agent {
		if startRuntime {
			ctx = hub.WithRuntimeStart(ctx)
		}
		if p := s.kb.CodexPermissionsOf(a.ID); p != (kb.CodexPermissions{}) {
			ctx = hub.WithCodexPermissions(ctx, p.Sandbox, p.Approvals)
		}
	}
	return s.launchers[a.Agent].Resume(ctx, a.ID, dir, prompt)
}

// Start begins a session as asked and files it. It returns the session's
// id, or the job it runs as when its agent has not listed it yet. A Codex
// session's sandbox and approvals are kept at the launch's checkpoint, before
// its first prompt, so a start that fails with an id has them kept. A start
// refused before anything was launched is a Refused; one launched and not
// filed wraps ErrNotFiled; any other error is the launcher's, with the id it
// gave.
func (s *Starter) Start(ctx context.Context, in StartRequest) (id, job string, err error) {
	return s.start(ctx, in, s.host)
}

// start is Start with a session on the local model reaching Slorp at host.
func (s *Starter) start(ctx context.Context, in StartRequest, host string) (string, string, error) {
	h, k := s.hub, s.kb
	agent := cmp.Or(in.Agent, claude.Agent)
	launcher := s.launchers[agent]
	prompt, name := strings.TrimSpace(in.Prompt), []rune(strings.TrimSpace(in.Name))
	start := hub.Launch{Name: string(name[:min(len(name), nameLimit)]), Prompt: prompt, Message: in.Message, Model: strings.TrimSpace(in.Model), Effort: in.EffortLevel, AgentName: strings.TrimSpace(in.AgentName), Variant: strings.TrimSpace(in.Variant),
		PermissionMode: in.PermissionMode, CodexSandbox: in.CodexSandbox, CodexApprovals: in.CodexApprovals}
	var problem string
	switch {
	case launcher == nil:
		problem = "Slorp cannot start sessions of this agent"
	case in.Local != nil && agent != claude.Agent:
		problem = "only Claude Code sessions can run on the local model"
	case in.EffortLevel != "" && agent != claude.Agent:
		problem = "effortLevel is only supported for Claude Code"
	case agent == claude.Agent && (start.AgentName != "" || start.Variant != ""):
		problem = "agentName and variant are only supported for OpenCode and Codex"
	case agent == codex.Agent && start.AgentName != "":
		problem = "agentName is only supported for OpenCode"
	case in.StartRuntime && agent != codex.Agent:
		problem = "startRuntime is only supported for Codex"
	case in.PermissionMode != "" && !slices.Contains(kb.PermissionModes, in.PermissionMode):
		problem = "permissionMode must be acceptEdits or auto"
	case in.CodexSandbox != "" && !slices.Contains(kb.CodexSandboxes, in.CodexSandbox):
		problem = "codexSandbox must be read-only or workspace-write"
	case in.CodexApprovals != "" && !slices.Contains(kb.CodexApprovals, in.CodexApprovals):
		problem = "codexApprovals must be ask, auto-review or never"
	case in.PermissionMode != "" && agent != claude.Agent:
		problem = "permissionMode is only supported for Claude Code"
	case (in.CodexSandbox != "" || in.CodexApprovals != "") && agent != codex.Agent:
		problem = "codexSandbox and codexApprovals are only supported for Codex"
	case in.CodexSandbox != "" && in.CodexApprovals == "":
		problem = "codexSandbox needs codexApprovals"
	case in.Local != nil && in.PermissionMode == kb.PermissionAuto:
		problem = "a session on the local model can only take permissionMode acceptEdits"
	case in.Local != nil && in.Local.Temperature != nil && (*in.Local.Temperature < 0 || *in.Local.Temperature > maxTemperature):
		problem = "temperature must be between 0 and 2"
	case agent == claude.Agent && in.Local == nil && start.Model != "" && !modelName.MatchString(start.Model):
		problem = "that is not the name of a model"
	case in.Local == nil && start.Effort != "" && !slices.Contains(claude.Efforts, start.Effort):
		problem = "no such effort level"
	case prompt == "" && (agent == claude.Agent || agent == codex.Agent):
		problem = "prompt is required"
	case len(prompt) > startLimit:
		problem = "prompt is too long"
	case in.Effort != "" && !k.Has(in.Effort):
		problem = "no such effort"
	case in.Role != "" && !k.HasRole(in.Role):
		problem = "no such role"
	}
	if problem != "" {
		return "", "", Refused(problem)
	}
	dir, err := directory(in.Dir)
	if err != nil {
		return "", "", Refused(err.Error())
	}
	start.Dir = dir
	if in.Local != nil {
		// The session runs on whichever model is in use as it starts,
		// and keeps to it. Claude Code's effort levels mean nothing to it.
		start.Model, start.Effort = h.Summarizer().Model, ""
		if start.Model == "" {
			return "", "", Refused("no local model is in use")
		}
		start.Local = &hub.LocalModel{URL: localBase(host, in.Local.Thinking, in.Local.Temperature), Thinking: in.Local.Thinking}
	}
	createdID, createdJob := "", ""
	launchCtx := hub.WithLaunchJob(ctx, func(id, job string) {
		if createdJob == "" {
			createdID, createdJob = id, job
		}
		if agent == claude.Agent && start.Message != "" && job != "" {
			s.turns.launched(job, start.Message, start.Prompt)
		}
	})
	if in.StartRuntime {
		launchCtx = hub.WithRuntimeStart(launchCtx)
	}
	permissions := kb.CodexPermissions{Sandbox: in.CodexSandbox, Approvals: in.CodexApprovals}
	if permissions != (kb.CodexPermissions{}) {
		journal := launchCtx
		launchCtx = hub.WithLaunchCheckpoint(launchCtx, func(id string) error {
			if err := hub.CheckpointLaunch(journal, id); err != nil {
				return err
			}
			if err := k.File(id, "", "", permissions); err != nil {
				return fmt.Errorf("%w: %w", hub.ErrNotDispatched, err)
			}
			return nil
		})
	}
	id, err := launcher.Start(launchCtx, start)
	if err != nil {
		return id, createdJob, err
	}
	if id != "" || createdJob != "" {
		if err := hub.AcceptLaunch(launchCtx, id, createdJob); err != nil {
			return id, createdJob, fmt.Errorf("the session started was not taken as this launch's: %w", err)
		}
	}
	// Without an id there is nothing to file yet; the session still
	// shows up, sorted the way any other would be.
	if id != "" {
		unkept := permissions
		if k.CodexPermissionsOf(id) == permissions {
			unkept = kb.CodexPermissions{}
		}
		err = k.File(id, in.Effort, in.Role, unkept)
	}
	if err != nil {
		if agent != claude.Agent {
			if createdID == id && createdJob != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				stopErr := launcher.Stop(ctx, createdJob)
				cancel()
				if stopErr != nil {
					err = fmt.Errorf("binding session: %w; stopping created runtime: %v", err, stopErr)
				}
			} else {
				err = fmt.Errorf("binding session: %w; created runtime ownership was not reported", err)
			}
		}
		slog.ErrorContext(ctx, "binding launched session", "session_id", id, "error", err)
		return id, createdJob, fmt.Errorf("%w: %w", ErrNotFiled, err)
	}
	h.Touch()
	return id, createdJob, nil
}

// ProfileRequest returns the request the New Session dialog makes of p: in
// dir, filed under effort, called name and first told prompt, whatever
// directory and effort p has of its own. It carries what p sets for the
// engine it runs on and nothing p sets for another, and consents to
// starting no agent's server.
func ProfileRequest(p kb.Profile, dir, effort, name, prompt string) StartRequest {
	in := StartRequest{Dir: dir, Name: name, Prompt: prompt, Effort: effort, Role: p.Role}
	switch p.Engine {
	case kb.EngineOpenCode:
		in.Agent, in.AgentName, in.Model, in.Variant = opencode.Agent, p.OpenCodeAgent, p.OpenCodeModel, p.OpenCodeVariant
	case kb.EngineCodex:
		in.Agent, in.Model, in.Variant = codex.Agent, p.CodexModel, p.CodexEffort
		in.CodexSandbox, in.CodexApprovals = p.CodexSandbox, p.CodexApprovals
	case kb.EngineLocal:
		in.Local = &LocalStart{Thinking: p.Thinking}
		in.PermissionMode = p.PermissionMode
		if p.Temperature != nil {
			t := *p.Temperature
			in.Local.Temperature = &t
		}
	default:
		in.Model, in.EffortLevel, in.PermissionMode = p.Model, p.EffortLevel, p.PermissionMode
	}
	return in
}

// Ready returns what keeps sessions of profiles from being started in dir
// now, each in words for the user and once, and nothing when they all can
// be. startRuntime consents to starting Codex's app server. A session of
// Claude Code's, on the local model or not, needs Claude Code to have the
// Slorp plugin at a version that tells how each turn ends; one of
// OpenCode's always carries the plugin this Slorp was built with.
func (s *Starter) Ready(dir string, profiles []kb.Profile, startRuntime bool) []string {
	var problems []string
	say := func(problem string) {
		if !slices.Contains(problems, problem) {
			problems = append(problems, problem)
		}
	}
	if path, err := absolute(dir); err != nil {
		say("The directory must be an absolute path, or start with ~.")
	} else if info, err := os.Stat(path); err != nil || !info.IsDir() {
		say(path + " is not a directory.")
	}
	now := s.hub.State()
	for _, p := range profiles {
		in := ProfileRequest(p, dir, "", "", "")
		agent := cmp.Or(in.Agent, claude.Agent)
		if s.launchers[agent] == nil {
			say("Slorp cannot start " + agentNames[agent] + " sessions.")
			continue
		}
		if in.Local != nil && now.Summarizer.Model == "" {
			say("No local model is in use.")
		}
		switch plugin := now.Plugins[agent]; agent {
		case claude.Agent:
			switch {
			case !plugin.Installed:
				say("Claude Code does not have the Slorp plugin, which tells Slorp how each turn ends.")
			case !plugin.Enabled:
				say("Claude Code's Slorp plugin is turned off.")
			case !claude.TellsEnds(plugin.Version):
				say("Claude Code's Slorp plugin is too old to tell Slorp how each turn ends. Update it.")
			}
		case codex.Agent:
			switch {
			case !plugin.Enabled:
				say("Codex is turned off.")
			case !plugin.Running && !startRuntime:
				say("Codex is not running. Choose to start its app server, or open Codex in a terminal first.")
			}
		}
	}
	return problems
}
