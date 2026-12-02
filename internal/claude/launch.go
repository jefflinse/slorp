package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

const (
	// launchTimeout bounds one of Claude Code's own commands.
	launchTimeout = 20 * time.Second
	// listedEvery is how often the roster is read for a session just started.
	listedEvery = 200 * time.Millisecond
	// leftWait is how long a command's output is still read once it has
	// exited, for a process it left running that holds its output open.
	leftWait = 200 * time.Millisecond
)

// listedWait is how long a session just started is waited for in the roster.
var listedWait = 3 * time.Second

// Efforts are how hard Claude Code can be told a session's model should work.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// PermissionModes are the permission modes a session can be started in.
var PermissionModes = []string{"acceptEdits", "auto"}

// Start begins the session l describes in the background, in l's permission
// mode when it names one of PermissionModes. It reports the job the session
// runs as through hub.ReportLaunchJob, with no id, as soon as Claude Code
// names it, and returns the id the session goes by in the roster, empty when
// Claude Code started it without the roster listing it in time. When Claude
// Code names the job and then fails, the error wraps hub.ErrLifecycleUnknown
// and the id is returned all the same. A launch naming any other mode, auto
// on a local model, or a Codex sandbox or approvals, is refused.
func (a *Adapter) Start(ctx context.Context, l hub.Launch) (sessionID string, err error) {
	switch {
	case l.PermissionMode != "" && !slices.Contains(PermissionModes, l.PermissionMode):
		return "", fmt.Errorf("%w: no such permission mode %q", hub.ErrLaunchInvalid, l.PermissionMode)
	case l.Local != nil && l.PermissionMode == "auto":
		return "", fmt.Errorf("%w: a session on a local model cannot run in auto mode", hub.ErrLaunchInvalid)
	case l.CodexSandbox != "" || l.CodexApprovals != "":
		return "", fmt.Errorf("%w: a sandbox and approvals are Codex's", hub.ErrLaunchInvalid)
	}
	args := []string{"--bg"}
	if l.PermissionMode != "" {
		args = append(args, "--permission-mode", l.PermissionMode)
	}
	if l.Name != "" {
		args = append(args, "--name", l.Name)
	}
	if l.Model != "" {
		args = append(args, "--model", l.Model)
	}
	if l.Effort != "" {
		args = append(args, "--effort", l.Effort)
	}
	if l.Local != nil {
		args = append(args, "--settings", localSettings(l.Model, *l.Local))
	}
	return a.launch(ctx, l.Dir, a.withPlugin(args), l.Prompt)
}

// localSettings returns the settings that have a session reach model on the
// local server m and nothing of Anthropic's. A session keeps them for as long
// as it lives, which the environment of the process starting it would not.
func localSettings(model string, m hub.LocalModel) string {
	b, _ := json.Marshal(map[string]any{
		"alwaysThinkingEnabled": m.Thinking,
		"env": map[string]string{
			"ANTHROPIC_BASE_URL":                       m.URL,
			"ANTHROPIC_AUTH_TOKEN":                     "slorp",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":            model,
			"ANTHROPIC_DEFAULT_SONNET_MODEL":           model,
			"ANTHROPIC_DEFAULT_OPUS_MODEL":             model,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		},
	})
	return string(b)
}

// Resume reopens a closed session in the background, in the directory it
// worked in, and says prompt in it when that is not empty. Claude Code starts
// an empty session under sessionID when dir holds no session by that id. An
// error after Claude Code has named the job wraps hub.ErrLifecycleUnknown.
func (a *Adapter) Resume(ctx context.Context, sessionID, dir, prompt string) error {
	args := []string{"--bg", "--resume", sessionID}
	// A session that has run in the background keeps the options it was
	// started with, and Claude Code answers any passed now by starting a
	// copy of it under a new id.
	rows, _ := a.roster(ctx, true)
	if !slices.ContainsFunc(rows, func(r agentRow) bool { return r.SessionID == sessionID }) {
		args = a.withPlugin(args)
	}
	_, err := a.launch(ctx, dir, args, prompt)
	return err
}

// withPlugin adds the option that loads the Slorp plugin, when there is one.
func (a *Adapter) withPlugin(args []string) []string {
	if a.Plugin == "" {
		return args
	}
	return append(args, "--plugin-dir", a.Plugin)
}

// Stop ends a background session by the id Claude Code's commands take. Its
// conversation is kept.
func (a *Adapter) Stop(ctx context.Context, job string) error {
	_, err := a.run(ctx, launchTimeout, "", "stop", job)
	a.poke()
	return err
}

func (a *Adapter) launch(ctx context.Context, dir string, args []string, prompt string) (string, error) {
	if prompt != "" {
		args = append(args, "--", prompt)
	}
	release := a.hold()
	defer release()
	seen := make(chan string, 1)
	var err error
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		_, err = a.watch(ctx, launchTimeout, dir, func(line string) {
			if job := backgrounded(line); job != "" {
				select {
				case seen <- job:
				default:
				}
			}
		}, args...)
	}()
	var job string
	select {
	case job = <-seen:
	case <-ran:
		select {
		case job = <-seen:
		default:
		}
	}
	if job != "" {
		hub.ReportLaunchJob(ctx, "", job)
	}
	release()
	<-ran
	if err != nil && job == "" {
		return "", err
	}
	defer a.poke()
	if job == "" {
		return "", nil
	}
	id := a.listed(ctx, job)
	if err != nil {
		return id, fmt.Errorf("%w: %w", hub.ErrLifecycleUnknown, err)
	}
	return id, nil
}

// listed returns the id the roster gives the session running as job, waiting
// up to listedWait for it, or "" when it gives none.
func (a *Adapter) listed(ctx context.Context, job string) string {
	for deadline := time.Now().Add(listedWait); ; {
		rows, _ := a.roster(ctx, false)
		for _, r := range rows {
			if r.ID == job && r.SessionID != "" {
				return r.SessionID
			}
		}
		if time.Now().After(deadline) {
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(listedEvery):
		}
	}
}

// run runs Claude Code from dir and returns what it printed, or as an error
// what it said went wrong. It returns once Claude Code has exited, whatever
// it left running.
func (a *Adapter) run(ctx context.Context, within time.Duration, dir string, args ...string) (string, error) {
	return a.watch(ctx, within, dir, nil, args...)
}

// watch is run, handing each whole line Claude Code prints to each, when
// each is not nil, as it is printed, and any last line left without an end
// once Claude Code exits.
func (a *Adapter) watch(ctx context.Context, within time.Duration, dir string, each func(line string), args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.Bin, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	out := &lines{each: each}
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = out, &stderr, leftWait
	err := cmd.Run()
	out.flush()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		said := cmp.Or(strings.TrimSpace(stderr.String()), strings.TrimSpace(out.String()))
		if said == "" {
			return "", fmt.Errorf("claude %s: %w", args[0], err)
		}
		return "", errors.New(hub.Tail(said, 300))
	}
	return out.String(), nil
}

// lines keeps what is written to it and hands each whole line to each.
type lines struct {
	buf  bytes.Buffer
	each func(line string)
	// done is how much of buf has been handed over.
	done int
}

func (l *lines) Write(p []byte) (int, error) {
	n, _ := l.buf.Write(p)
	for l.each != nil {
		i := bytes.IndexByte(l.buf.Bytes()[l.done:], '\n')
		if i < 0 {
			break
		}
		l.each(string(l.buf.Bytes()[l.done : l.done+i+1]))
		l.done += i + 1
	}
	return n, nil
}

// flush hands each what was written after the last whole line.
func (l *lines) flush() {
	if l.each != nil && l.done < l.buf.Len() {
		l.each(string(l.buf.Bytes()[l.done:]))
		l.done = l.buf.Len()
	}
}

func (l *lines) String() string { return l.buf.String() }

// backgrounded reads the id out of what `claude --bg` prints, such as
// "backgrounded · 3e14f875 · name", or returns "" when it said nothing like it.
func backgrounded(out string) string {
	for line := range strings.Lines(out) {
		if rest, ok := strings.CutPrefix(line, "backgrounded · "); ok {
			id, _, _ := strings.Cut(strings.TrimSpace(rest), " ")
			return id
		}
	}
	return ""
}

// poke has the roster read again now.
func (a *Adapter) poke() {
	select {
	case a.woken() <- struct{}{}:
	default:
	}
}
