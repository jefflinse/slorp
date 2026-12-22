package kb

import (
	"cmp"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// What a profile's session runs on.
const (
	EngineClaude   = "claude"
	EngineOpenCode = "opencode"
	EngineCodex    = "codex"
	EngineLocal    = "local"
)

// AgentOf returns the agent a profile on engine starts its sessions on:
// OpenCode's or Codex's for theirs, and Claude Code's for its own, the local
// model's and none.
func AgentOf(engine string) string {
	switch engine {
	case EngineOpenCode, EngineCodex:
		return engine
	}
	return EngineClaude
}

// What a profile may set of how its session asks before acting: Claude Code's
// permission modes, of which a local profile takes PermissionAcceptEdits
// alone, and Codex's sandboxes and approvals. Empty, for each, leaves it to
// the agent's own configuration.
const (
	PermissionAcceptEdits = "acceptEdits"
	PermissionAuto        = "auto"
	CodexReadOnly         = "read-only"
	CodexWorkspaceWrite   = "workspace-write"
	CodexAsk              = "ask"
	CodexAutoReview       = "auto-review"
	CodexNever            = "never"
)

// PermissionModes, CodexSandboxes and CodexApprovals are every value of each
// that a profile or a start may name.
var (
	PermissionModes = []string{PermissionAcceptEdits, PermissionAuto}
	CodexSandboxes  = []string{CodexReadOnly, CodexWorkspaceWrite}
	CodexApprovals  = []string{CodexAsk, CodexAutoReview, CodexNever}
)

// CodexPermissions are the sandbox and approvals a Codex session was started
// with, in a profile's words: approvals, and a sandbox only beside them.
type CodexPermissions struct {
	Sandbox   string `json:"sandbox,omitempty"`
	Approvals string `json:"approvals,omitempty"`
}

// Profile is a named set of what a new session starts with.
type Profile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Default marks the one profile a new session starts from when no other
	// is chosen.
	Default bool `json:"default"`
	// Engine is EngineClaude, EngineOpenCode, EngineCodex or EngineLocal.
	Engine          string `json:"engine"`
	AgentDefinition string `json:"agentDefinition,omitempty"`
	// Dir, Effort and Role are each empty when the profile leaves them open.
	Dir    string `json:"dir"`
	Effort string `json:"effort"`
	Role   string `json:"role"`
	// Terminal is whether the session is also opened in a terminal.
	Terminal bool `json:"terminal"`
	// Model and EffortLevel are a Claude Code session's; empty leaves each to
	// Claude Code.
	Model       string `json:"model"`
	EffortLevel string `json:"effortLevel"`
	// Thinking and Temperature are the local model's; a nil temperature is
	// the model's own.
	Thinking    bool     `json:"thinking"`
	Temperature *float64 `json:"temperature"`
	// OpenCodeAgent, OpenCodeModel and OpenCodeVariant are an OpenCode
	// session's; empty leaves each to OpenCode.
	OpenCodeAgent   string `json:"opencodeAgent"`
	OpenCodeModel   string `json:"opencodeModel"`
	OpenCodeVariant string `json:"opencodeVariant"`
	// CodexModel and CodexEffort are a Codex session's model and reasoning
	// effort; empty leaves each to Codex.
	CodexModel  string `json:"codexModel"`
	CodexEffort string `json:"codexEffort"`
	// PermissionMode is a Claude Code or local session's, one of
	// PermissionModes; CodexSandbox and CodexApprovals are a Codex session's,
	// one of CodexSandboxes and CodexApprovals. Empty leaves each to the
	// agent's own configuration.
	PermissionMode string `json:"permissionMode,omitempty"`
	CodexSandbox   string `json:"codexSandbox,omitempty"`
	CodexApprovals string `json:"codexApprovals,omitempty"`
}

// ForWorkflow resolves permission defaults for a new session started by a run.
func (p Profile) ForWorkflow() Profile {
	switch p.Engine {
	case EngineClaude:
		p.PermissionMode = cmp.Or(p.PermissionMode, PermissionAuto)
	case EngineCodex:
		p.CodexApprovals = cmp.Or(p.CodexApprovals, CodexAutoReview)
	}
	return p
}

// AddProfile keeps a new profile and returns its ID. It needs a name no other
// profile has, whatever the case; a directory that is absolute, an effort and
// a role that exist, where it has them; a temperature from 0 to 2; and a
// permission mode, sandbox and approvals each empty or one of those offered,
// a local profile's mode PermissionAcceptEdits alone and a sandbox never
// without approvals. Of those three it keeps
// only its engine's. Made the default, it takes that from the profile that
// was.
func (s *Store) AddProfile(p Profile) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.ID = ""
	err := s.update(func(f *file) error {
		var err error
		if p, err = f.checked(p); err != nil {
			return err
		}
		f.Seq++
		p.ID = "p" + strconv.Itoa(f.Seq)
		f.Knowledge.Profiles = append(f.Knowledge.Profiles, p)
		f.soleDefault(p)
		return nil
	})
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

// EditProfile changes the profile with that ID as edit says, and keeps what
// comes of it as AddProfile would. Nothing is kept when edit fails.
func (s *Store) EditProfile(id string, edit func(*Profile) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *file) error {
		i := slices.IndexFunc(f.Knowledge.Profiles, func(o Profile) bool { return o.ID == id })
		if i < 0 {
			return errors.New("no such profile")
		}
		p := f.Knowledge.Profiles[i]
		if err := edit(&p); err != nil {
			return err
		}
		p.ID = id
		p, err := f.checked(p)
		if err != nil {
			return err
		}
		f.Knowledge.Profiles[i] = p
		f.soleDefault(p)
		return nil
	})
}

// RemoveProfile deletes a profile that no workflow's node uses.
func (s *Store) RemoveProfile(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *file) error {
		if !slices.ContainsFunc(f.Knowledge.Profiles, func(p Profile) bool { return p.ID == id }) {
			return errors.New("no such profile")
		}
		if err := f.usedBy("profile", func(w Workflow) bool {
			return slices.ContainsFunc(w.Nodes, func(n Node) bool { return w.ProfileFor(n) == id })
		}); err != nil {
			return err
		}
		kept, _ := without(f.Knowledge.Profiles, func(p Profile) bool { return p.ID == id })
		f.Knowledge.Profiles = kept
		return nil
	})
}

// checked returns p as it is kept, or why it cannot be.
func (f *file) checked(p Profile) (Profile, error) {
	p.Name = strings.TrimSpace(p.Name)
	p.AgentDefinition = strings.TrimSpace(p.AgentDefinition)
	p.Engine = cmp.Or(p.Engine, EngineClaude)
	p.Model, p.EffortLevel = strings.TrimSpace(p.Model), strings.TrimSpace(p.EffortLevel)
	p.OpenCodeAgent, p.OpenCodeModel, p.OpenCodeVariant = strings.TrimSpace(p.OpenCodeAgent), strings.TrimSpace(p.OpenCodeModel), strings.TrimSpace(p.OpenCodeVariant)
	p.CodexModel, p.CodexEffort = strings.TrimSpace(p.CodexModel), strings.TrimSpace(p.CodexEffort)
	switch {
	case p.Engine == EngineOpenCode && p.AgentDefinition != "" && p.OpenCodeAgent != "":
		return p, errors.New("choose a library agent or a native OpenCode agent")
	case p.Name == "":
		return p, errors.New("a profile needs a name")
	case slices.ContainsFunc(f.Knowledge.Profiles, func(o Profile) bool { return o.ID != p.ID && strings.EqualFold(o.Name, p.Name) }):
		return p, errors.New("a profile already has that name")
	case p.Engine != EngineClaude && p.Engine != EngineOpenCode && p.Engine != EngineCodex && p.Engine != EngineLocal:
		return p, errors.New("a profile runs on claude, opencode, codex or local")
	case p.Dir != "" && !filepath.IsAbs(p.Dir):
		return p, errors.New("a profile's directory must be an absolute path")
	case p.Effort != "" && f.index(p.Effort) < 0:
		return p, errors.New("no such effort")
	case p.Role != "" && f.role(p.Role) == nil:
		return p, errors.New("no such role")
	case p.Temperature != nil && (*p.Temperature < 0 || *p.Temperature > 2):
		return p, errors.New("a profile's temperature is from 0 to 2")
	case p.PermissionMode != "" && !slices.Contains(PermissionModes, p.PermissionMode):
		return p, errors.New("a profile's permission mode is acceptEdits or auto")
	case p.CodexSandbox != "" && !slices.Contains(CodexSandboxes, p.CodexSandbox):
		return p, errors.New("a profile's Codex sandbox is read-only or workspace-write")
	case p.CodexApprovals != "" && !slices.Contains(CodexApprovals, p.CodexApprovals):
		return p, errors.New("a profile's Codex approvals are ask, auto-review or never")
	case p.CodexSandbox != "" && p.CodexApprovals == "":
		return p, errors.New("a profile that sets a Codex sandbox sets its Codex approvals too")
	case p.Engine == EngineLocal && p.PermissionMode == PermissionAuto:
		return p, errors.New("a local profile's permission mode is acceptEdits")
	}
	if p.Engine != EngineClaude && p.Engine != EngineLocal {
		p.PermissionMode = ""
	}
	if p.Engine != EngineCodex {
		p.CodexSandbox, p.CodexApprovals = "", ""
	}
	if p.Dir != "" {
		p.Dir = filepath.Clean(p.Dir)
	}
	if p.Temperature != nil {
		t := *p.Temperature
		p.Temperature = &t
	}
	return p, nil
}

// soleDefault leaves p the only default profile when it is one.
func (f *file) soleDefault(p Profile) {
	if !p.Default {
		return
	}
	for i := range f.Knowledge.Profiles {
		f.Knowledge.Profiles[i].Default = f.Knowledge.Profiles[i].ID == p.ID
	}
}
