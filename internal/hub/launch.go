package hub

import (
	"context"
	"errors"
	"strings"
)

var ErrLifecycleConflict = errors.New("session lifecycle operation conflicts with an active operation")
var ErrLaunchInvalid = errors.New("invalid launch choice")
var ErrLifecycleUnknown = errors.New("native lifecycle outcome is unknown; do not repeat with a new requestId")

// ErrRuntimeAbsent refuses a Start or Reopen that needs an agent's server
// started first, when the request did not consent to starting it.
var ErrRuntimeAbsent = errors.New("the agent's server is not running")

// ErrStopUnconfirmed is a Stop that released the session without
// confirming that its agent stopped the turn.
var ErrStopUnconfirmed = errors.New("released, but the interrupt was not confirmed")

type runtimeStartKey struct{}

// WithRuntimeStart consents, for the operation under ctx, to starting the
// agent's server when it is not running.
func WithRuntimeStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, runtimeStartKey{}, true)
}

// RuntimeStart reports whether the operation under ctx consents to starting
// the agent's server.
func RuntimeStart(ctx context.Context) bool {
	on, _ := ctx.Value(runtimeStartKey{}).(bool)
	return on
}

type codexPermissionsKey struct{ sandbox, approvals string }

// WithCodexPermissions has the Reopen under ctx ask Codex for the sandbox and
// approvals its session was started with, in a profile's words.
func WithCodexPermissions(ctx context.Context, sandbox, approvals string) context.Context {
	return context.WithValue(ctx, codexPermissionsKey{}, codexPermissionsKey{sandbox, approvals})
}

// CodexPermissions returns the sandbox and approvals WithCodexPermissions set
// under ctx, each empty when it set none.
func CodexPermissions(ctx context.Context) (sandbox, approvals string) {
	p, _ := ctx.Value(codexPermissionsKey{}).(codexPermissionsKey)
	return p.sandbox, p.approvals
}

type checkpointKey struct{}
type launchJobKey struct{}

// WithLaunchJob receives the created session and immutable owned job synchronously before Start returns,
// after which any report ctx already asked for is made.
func WithLaunchJob(ctx context.Context, report func(id, job string)) context.Context {
	outer, _ := ctx.Value(launchJobKey{}).(func(string, string))
	return context.WithValue(ctx, launchJobKey{}, func(id, job string) {
		if report != nil {
			report(id, job)
		}
		if outer != nil {
			outer(id, job)
		}
	})
}

// ReportLaunchJob reports the created generation to the launching request, if supplied.
func ReportLaunchJob(ctx context.Context, id, job string) {
	if report, ok := ctx.Value(launchJobKey{}).(func(string, string)); ok && report != nil {
		report(id, job)
	}
}

// ErrNotDispatched is wrapped by the error of a launch that failed before its
// first prompt was dispatched, whose session, if any, was let go.
var ErrNotDispatched = errors.New("the launch failed before its first prompt was sent")

type acceptKey struct{}

// WithLaunchAccept has accept say, once a launch has returned the session it
// started and before anything of that session is filed, whether the session
// is the launching operation's own; an error refuses it.
func WithLaunchAccept(ctx context.Context, accept func(id, job string) error) context.Context {
	return context.WithValue(ctx, acceptKey{}, accept)
}

// AcceptLaunch asks the operation under ctx whether the session by id, run as
// job, is its own, and is nil where nothing is asked.
func AcceptLaunch(ctx context.Context, id, job string) error {
	if accept, ok := ctx.Value(acceptKey{}).(func(string, string) error); ok && accept != nil {
		return accept(id, job)
	}
	return nil
}

// WithLaunchCheckpoint records a native ID before any prompt can be dispatched.
func WithLaunchCheckpoint(ctx context.Context, checkpoint func(string) error) context.Context {
	return context.WithValue(ctx, checkpointKey{}, checkpoint)
}

// CheckpointLaunch saves the native identity through the operation's checkpoint, if any.
func CheckpointLaunch(ctx context.Context, id string) error {
	if checkpoint, ok := ctx.Value(checkpointKey{}).(func(string) error); ok {
		return checkpoint(id)
	}
	return nil
}

type LaunchAgent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type LaunchModel struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Provider string   `json:"provider"`
	Variants []string `json:"variants"`
}

type LaunchDefaults struct {
	AgentName string `json:"agentName"`
	Model     string `json:"model"`
	Variant   string `json:"variant"`
}

type LaunchOptions struct {
	Agents   []LaunchAgent  `json:"agents"`
	Models   []LaunchModel  `json:"models"`
	Defaults LaunchDefaults `json:"defaults"`
}

// ShellQuote quotes one argument for a POSIX shell.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// Launch is what a session is started with.
type Launch struct {
	// Dir is the directory it works in, Name what it is called unless
	// that is empty, and Prompt the first thing said in it.
	Dir, Name, Prompt string
	// Message is Slorp's id for Prompt, which the end of the turn it begins
	// names among its Replies. It is empty when nothing waits on that turn.
	Message string
	// Model is the model it runs on and Effort how hard that model works,
	// both in its agent's own words and empty for the agent's usual ones.
	Model, Effort      string
	AgentName, Variant string
	// Local runs it on a local model server in place of its agent's own
	// models, with Model naming one of that server's.
	Local *LocalModel
	// PermissionMode is Claude Code's permission mode, and CodexSandbox and
	// CodexApprovals are Codex's sandbox and approvals, each in a profile's
	// words and empty for the agent's own configuration.
	PermissionMode, CodexSandbox, CodexApprovals string
}

// LocalModel is a local model server a session runs on.
type LocalModel struct {
	// URL is the server's address, which speaks Anthropic's API.
	URL string
	// Thinking says whether the model thinks before it answers.
	Thinking bool
}
