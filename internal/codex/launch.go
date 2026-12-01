package codex

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

type opKind int

const (
	opReply opKind = iota + 1
	opStart
	opReopen
	opStop
)

// operation holds a thread's one slot: a Start, a Reopen, a reply delivery
// or a Stop, from its first request to the outcome of its last. While it
// holdsSubscription, the operation alone subscribes and unsubscribes.
type operation struct {
	kind              opKind
	holdsSubscription bool
}

// hold takes a free slot.
func (a *Adapter) hold(r *record, kind opKind) *operation {
	op := &operation{kind: kind}
	r.op = op
	return op
}

// when runs fn with the thread's slot once it is free.
func (a *Adapter) when(r *record, kind opKind, fn func(*operation)) {
	if r.op == nil {
		fn(a.hold(r, kind))
		return
	}
	r.waiting = append(r.waiting, func() { fn(a.hold(r, kind)) })
}

// letGo frees a thread's slot for the next operation waiting for it.
func (a *Adapter) letGo(r *record, op *operation) {
	if r.op != op {
		return
	}
	r.op = nil
	if len(r.waiting) > 0 {
		next := r.waiting[0]
		r.waiting = r.waiting[1:]
		a.soon(next)
	}
}

// launchGate lets one native Start be outstanding at a time. Until the
// one sent is accounted for, a thread Slorp has no record of is held as a
// candidate and not admitted.
type launchGate struct {
	busy   bool
	queued []func()
}

func (g *launchGate) holding() bool { return g.busy }

func (g *launchGate) disconnected() {}

// enter runs fn as the one Start outstanding, once the one before it is
// accounted for.
func (a *Adapter) enter(fn func()) {
	if a.launches.busy {
		a.launches.queued = append(a.launches.queued, fn)
		return
	}
	a.launches.busy = true
	fn()
}

// accounted opens the gate: every candidate held is someone else's, and the
// next Start may go.
func (a *Adapter) accounted() {
	a.launches.busy = false
	for _, r := range a.threads {
		if r.own == candidate {
			a.admit(r)
		}
	}
	if len(a.launches.queued) > 0 {
		next := a.launches.queued[0]
		a.launches.queued = a.launches.queued[1:]
		a.soon(func() { a.enter(next) })
	}
}

// admit makes a held or released thread someone else's session on show.
func (a *Adapter) admit(r *record) {
	r.own, r.epoch, r.refreshed = observed, r.epoch+1, a.gen
	r.releasedAt = time.Time{}
	a.catchup(r)
	a.update(r)
}

func opaque() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var threadID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type outcome struct {
	id  string
	err error
}

// sandboxes are the sandboxes a session can be started in, each with the type
// thread/start answers it with.
var sandboxes = map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite"}

// approvals are the approvals a session can be started with, each as the
// approval policy thread/start is sent and answers with, and the reviewer it
// is sent, empty for none.
var approvals = map[string]struct{ policy, reviewer string }{
	"ask":         {"on-request", "user"},
	"auto-review": {"on-request", "auto_review"},
	"never":       {"never", ""},
}

// Start begins a session in l.Dir on the app server and owns it, in l's
// sandbox and with its approvals where it names them; a sandbox without
// approvals is refused. A thread Codex answers with another sandbox type,
// approval policy or reviewer than the one asked for is let go of before its
// first prompt, and the start fails naming both, as unlike compares them.
func (a *Adapter) Start(ctx context.Context, l hub.Launch) (string, error) {
	_, sandboxed := sandboxes[l.CodexSandbox]
	_, approved := approvals[l.CodexApprovals]
	switch {
	case l.Local != nil || l.Effort != "" || l.AgentName != "" || l.PermissionMode != "":
		return "", fmt.Errorf("%w: local, effortLevel, agentName and permissionMode are not Codex choices", hub.ErrLaunchInvalid)
	case l.CodexSandbox != "" && !sandboxed:
		return "", fmt.Errorf("%w: no such Codex sandbox %q", hub.ErrLaunchInvalid, l.CodexSandbox)
	case l.CodexApprovals != "" && !approved:
		return "", fmt.Errorf("%w: no such Codex approvals %q", hub.ErrLaunchInvalid, l.CodexApprovals)
	case l.CodexSandbox != "" && l.CodexApprovals == "":
		return "", fmt.Errorf("%w: a Codex sandbox needs approvals", hub.ErrLaunchInvalid)
	case l.Prompt == "":
		return "", fmt.Errorf("%w: a Codex session needs a prompt to start", hub.ErrLaunchInvalid)
	}
	if err := a.ready(ctx); err != nil {
		return "", err
	}
	result := make(chan outcome, 1)
	if !a.post(func() { a.enter(func() { a.start(ctx, l, result) }) }) {
		return "", errors.New("codex: Slorp is shutting down")
	}
	o := <-result
	return o.id, o.err
}

func (a *Adapter) start(ctx context.Context, l hub.Launch, result chan<- outcome) {
	if a.c == nil {
		a.accounted()
		result <- outcome{err: errors.New("codex: not connected to the app server")}
		return
	}
	params := map[string]any{"cwd": l.Dir}
	if l.Model != "" {
		params["model"] = l.Model
	}
	asking(params, l.CodexSandbox, l.CodexApprovals)
	gen, gaveUp := a.gen, false
	a.call("thread/start", params, func(raw json.RawMessage, err error) {
		if gaveUp {
			return
		}
		var refused *rpcError
		switch {
		case errors.As(err, &refused):
			a.accounted()
			result <- outcome{err: fmt.Errorf("Codex refused to start the session: %s", refused.Message)}
			return
		case errors.Is(err, errTimeout):
			gaveUp = true
			a.lostStart(gen, result)
			return
		case err != nil:
			// The connection went, and with it any subscription the call
			// made: nothing was saved and no prompt was sent.
			a.accounted()
			result <- outcome{err: fmt.Errorf("codex: the app server went away while starting the session: %w", err)}
			return
		}
		var res startResult
		if json.Unmarshal(raw, &res) != nil || !threadID.MatchString(res.Thread.ID) {
			a.accounted()
			a.lose(errors.New("codex: thread/start gave no thread"))
			result <- outcome{err: errors.New("codex: Codex did not say which session it started")}
			return
		}
		r := a.reserve(res.Thread)
		r.sub = subscribed
		a.accounted()
		op := a.hold(r, opStart)
		op.holdsSubscription = true
		if differs := unlike(raw, l.CodexSandbox, l.CodexApprovals); differs != "" {
			a.abandon(r, op)
			result <- outcome{err: errors.New("Codex did not start the session as asked: " + differs)}
			return
		}
		a.own(ctx, r, op, true, l.Name, l.Prompt, l.Message, l.Variant, result)
	})
}

// asking adds to the params of thread/start or thread/resume what asks for
// sandbox and approved, each in a profile's words and empty for none.
func asking(params map[string]any, sandbox, approved string) {
	if sandbox != "" {
		params["sandbox"] = sandbox
	}
	if approved != "" {
		want := approvals[approved]
		params["approvalPolicy"] = want.policy
		if want.reviewer != "" {
			params["approvalsReviewer"] = want.reviewer
		}
	}
}

// unlike says how the thread/start or thread/resume answer raw differs from
// the sandbox and approvals asked for, naming both, or returns "" when it has
// each one asked for. Of the sandbox only its type is compared: its network
// access and writable roots are the user's configuration's, which the request
// cannot name. The approval policy is compared, and the reviewer when the
// approvals asked for have one. What was not asked for is not compared.
func unlike(raw json.RawMessage, sandbox, approved string) string {
	if sandbox == "" && approved == "" {
		return ""
	}
	var got struct {
		ApprovalPolicy    json.RawMessage `json:"approvalPolicy"`
		ApprovalsReviewer string          `json:"approvalsReviewer"`
		Sandbox           struct {
			Type string `json:"type"`
		} `json:"sandbox"`
	}
	_ = json.Unmarshal(raw, &got)
	var policy string
	if json.Unmarshal(got.ApprovalPolicy, &policy) != nil {
		policy = string(got.ApprovalPolicy)
	}
	want := approvals[approved]
	if (sandbox == "" || got.Sandbox.Type == sandboxes[sandbox]) &&
		(approved == "" || policy == want.policy && (want.reviewer == "" || got.ApprovalsReviewer == want.reviewer)) {
		return ""
	}
	var asked []string
	if sandbox != "" {
		asked = append(asked, "sandbox "+sandbox)
	}
	if approved != "" {
		asked = append(asked, "approvals "+approved)
	}
	return fmt.Sprintf("asked for %s, it answered sandbox %s, approval policy %s, reviewer %s",
		strings.Join(asked, " and "), cmp.Or(got.Sandbox.Type, "none"), cmp.Or(policy, "none"), cmp.Or(got.ApprovalsReviewer, "none"))
}

// reserve records a thread as one an operation owns and has not finished
// with.
func (a *Adapter) reserve(th thread) *record {
	r := a.threads[th.ID]
	if r == nil {
		r = &record{id: th.ID, created: a.seq, requests: &queue{}}
		a.threads[th.ID] = r
	}
	r.own, r.meta, r.refreshed = reserved, th, a.gen
	r.epoch++
	a.touch(th.ID)
	return r
}

// own takes ownership of a reserved thread, names it and sends its first
// prompt, with message as its client id unless that is empty, holding its
// slot until that prompt has an outcome.
func (a *Adapter) own(ctx context.Context, r *record, op *operation, checkpoint bool, name, prompt, message, effort string, result chan<- outcome) {
	if checkpoint {
		if err := hub.CheckpointLaunch(ctx, r.id); err != nil {
			a.abandon(r, op)
			result <- outcome{id: r.id, err: fmt.Errorf("%w: %w", hub.ErrLifecycleUnknown, err)}
			return
		}
	}
	job, token := opaque(), opaque()
	if err := a.Hub.OpenManaged(Agent, r.id, job, token, func(s *hub.Session) { a.fill(r, s) }); err != nil {
		a.abandon(r, op)
		result <- outcome{id: r.id, err: err}
		return
	}
	r.own, r.job, r.token = managed, job, token
	r.epoch++
	a.touch(r.id)
	hub.ReportLaunchJob(ctx, r.id, job)
	if name != "" {
		a.call("thread/name/set", map[string]any{"threadId": r.id, "name": name}, func(json.RawMessage, error) {})
	}
	if prompt == "" {
		op.holdsSubscription = false
		a.letGo(r, op)
		a.catchup(r)
		a.update(r)
		result <- outcome{id: r.id}
		return
	}
	id := message
	if id == "" {
		id = opaque()
	}
	a.sending(message)
	params := map[string]any{"threadId": r.id, "input": []map[string]any{{"type": "text", "text": prompt}}, "clientUserMessageId": id}
	if effort != "" {
		params["effort"] = effort
	}
	epoch := r.epoch
	a.call("turn/start", params, func(raw json.RawMessage, err error) {
		op.holdsSubscription = false
		var refused *rpcError
		switch {
		case err == nil:
			a.turnStarted(r, raw)
			a.letGo(r, op)
			a.update(r)
			result <- outcome{id: r.id}
		case errors.As(err, &refused) && r.epoch == epoch:
			a.letGo(r, op)
			a.stop(r, func(error) {})
			result <- outcome{id: r.id, err: fmt.Errorf("Codex refused the first prompt: %s", refused.Message)}
		default:
			a.letGo(r, op)
			a.update(r)
			result <- outcome{id: r.id, err: fmt.Errorf("%w: the first prompt's outcome is not known: %w", hub.ErrLifecycleUnknown, err)}
		}
	})
}

// abandon lets go of a reserved thread Slorp did not take ownership of.
func (a *Adapter) abandon(r *record, op *operation) {
	r.own, r.epoch = released, r.epoch+1
	op.holdsSubscription = false
	a.letGo(r, op)
	if a.c == nil {
		r.releasedAt = time.Now()
		return
	}
	a.unsubscribe(r, func(status string, err error) {
		if err != nil {
			a.lose(err)
		}
		r.releasedAt = time.Now()
	})
}

// lostStart finds out what became of a Start whose answer did not come on a
// live connection, with the gate still shut. Each held candidate is asked
// whose it is by unsubscribing: notSubscribed is someone else's, unsubscribed
// was the launch's and has just been let go. When that finds nothing, the
// connection is replaced, which releases whatever the lost call made.
func (a *Adapter) lostStart(gen int, result chan<- outcome) {
	found, pending := false, 0
	fail := errors.New("Codex did not answer the start in time; no session was started")
	finish := func() {
		if pending > 0 {
			return
		}
		if !found && a.gen == gen {
			a.lose(errors.New("codex: a start went unanswered"))
		}
		a.accounted()
		result <- outcome{err: fail}
	}
	ask := func(r *record) {
		pending++
		a.call("thread/unsubscribe", map[string]any{"threadId": r.id}, func(raw json.RawMessage, err error) {
			pending--
			var res unsubscribeResult
			if err == nil && json.Unmarshal(raw, &res) == nil && a.threads[r.id] == r && r.own == candidate {
				switch res.Status {
				case "unsubscribed":
					found = true
					r.own, r.releasedAt = released, time.Now()
				case "notSubscribed":
					a.admit(r)
				default:
					a.gone(r)
				}
			}
			finish()
		})
	}
	for _, r := range a.threads {
		if r.own == candidate {
			ask(r)
		}
	}
	pending++
	a.call("thread/loaded/list", map[string]any{}, func(raw json.RawMessage, err error) {
		pending--
		var l loadedList
		if err == nil && json.Unmarshal(raw, &l) == nil {
			for _, id := range l.Data {
				if a.threads[id] == nil {
					r := &record{id: id, own: candidate, created: a.seq, requests: &queue{}}
					a.threads[id] = r
					ask(r)
				}
			}
		}
		finish()
	})
}

// Stop interrupts a session's turn and releases it. A terminal still
// attached keeps the session, which returns as that terminal's.
func (a *Adapter) Stop(ctx context.Context, job string) error {
	result := make(chan error, 1)
	if !a.post(func() {
		for _, r := range a.threads {
			if r.job == job && r.own == managed {
				a.stop(r, func(err error) { result <- err })
				return
			}
		}
		result <- hub.ErrLifecycleConflict
	}) {
		return errors.New("codex: Slorp is shutting down")
	}
	return <-result
}

// stop releases a managed thread once its slot is free: fence, interrupt
// the turn if one is running, unsubscribe, close. done gets nil when the
// interrupt is confirmed and hub.ErrStopUnconfirmed when it is not.
func (a *Adapter) stop(r *record, done func(error)) {
	a.when(r, opStop, func(op *operation) {
		if a.threads[r.id] != r || r.own != managed {
			a.letGo(r, op)
			done(hub.ErrLifecycleConflict)
			return
		}
		op.holdsSubscription = true
		r.own, r.epoch = releasing, r.epoch+1
		a.touch(r.id)
		a.Hub.FenceManaged(r.token)
		a.requestsGone(r)
		release := func(confirmed bool, lost error) {
			a.Hub.CloseManaged(r.token)
			r.own, r.job, r.token = released, "", ""
			op.holdsSubscription = false
			a.letGo(r, op)
			if lost != nil {
				a.lose(lost)
			}
			r.releasedAt = time.Now()
			if confirmed {
				done(nil)
			} else {
				done(hub.ErrStopUnconfirmed)
			}
		}
		if a.c == nil {
			release(false, nil)
			return
		}
		unsubscribe := func(confirmed bool) {
			a.unsubscribe(r, func(_ string, err error) {
				if errors.Is(err, errClosed) {
					release(confirmed, nil)
					return
				}
				if err != nil {
					// Slorp may be what holds the thread loaded; replacing the
					// connection releases it for certain.
					release(confirmed, fmt.Errorf("codex: unsubscribe went unanswered: %w", err))
					return
				}
				release(confirmed, nil)
			})
		}
		a.running(r, func(turnID string, err error) {
			if err != nil {
				unsubscribe(false)
				return
			}
			if turnID == "" {
				unsubscribe(true)
				return
			}
			a.call("turn/interrupt", map[string]any{"threadId": r.id, "turnId": turnID}, func(_ json.RawMessage, err error) {
				unsubscribe(err == nil)
			})
		})
	})
}

// running finds the turn a thread is running, empty when it runs none.
func (a *Adapter) running(r *record, done func(string, error)) {
	if n := len(r.tx.turns); n > 0 && r.tx.turns[n-1].status == "inProgress" {
		done(r.tx.turns[n-1].id, nil)
		return
	}
	if r.meta.Status.Type != statusActive {
		done("", nil)
		return
	}
	a.call("thread/turns/list", map[string]any{"threadId": r.id, "limit": 1, "sortDirection": "desc"}, func(raw json.RawMessage, err error) {
		var p turnsPage
		if err == nil {
			err = json.Unmarshal(raw, &p)
		}
		if err != nil {
			done("", err)
			return
		}
		if len(p.Data) > 0 && p.Data[0].Status == "inProgress" {
			done(p.Data[0].ID, nil)
			return
		}
		done("", nil)
	})
}

// turnStarted records the turn a turn/start answered with: one it began, or
// the running one it joined.
func (a *Adapter) turnStarted(r *record, raw json.RawMessage) {
	var res turnStartResult
	if json.Unmarshal(raw, &res) == nil && res.Turn.ID != "" {
		r.tx.started(res.Turn)
	}
}

// released admits a released thread that someone is using.
func (a *Adapter) released(r *record) {
	if r.own == released && r.meta.Status.Type == statusActive {
		a.admit(r)
	}
}

// clocks admits a released thread still loaded once Codex would have
// unloaded it had nobody else held it: another client has it.
func (a *Adapter) clocks(now time.Time) {
	for _, r := range a.threads {
		if r.own == released && !r.releasedAt.IsZero() && now.Sub(r.releasedAt) > a.Unload+10*time.Second && r.loaded() {
			a.admit(r)
		}
	}
}

// Resume reopens a closed session, and says prompt in it unless that is
// empty. Under hub.WithCodexPermissions it asks for that sandbox and those
// approvals, and a thread Codex answers with others is let go of before any
// prompt, and the reopen fails naming both.
func (a *Adapter) Resume(ctx context.Context, id, dir, prompt string) error {
	sandbox, approved := hub.CodexPermissions(ctx)
	_, sandboxed := sandboxes[sandbox]
	_, known := approvals[approved]
	switch {
	case !threadID.MatchString(id):
		return fmt.Errorf("%w: invalid Codex session ID", hub.ErrLaunchInvalid)
	case sandbox != "" && !sandboxed, approved != "" && !known, sandbox != "" && approved == "":
		return fmt.Errorf("%w: no such Codex sandbox and approvals", hub.ErrLaunchInvalid)
	}
	if err := a.ready(ctx); err != nil {
		return err
	}
	result := make(chan outcome, 1)
	if !a.post(func() { a.reopen(ctx, id, prompt, sandbox, approved, result) }) {
		return errors.New("codex: Slorp is shutting down")
	}
	return (<-result).err
}

var errStillClosing = fmt.Errorf("%w: Codex is still closing this session; if a terminal has it open it will appear here", hub.ErrLifecycleConflict)

func (a *Adapter) reopen(ctx context.Context, id, prompt, sandbox, approved string, result chan<- outcome) {
	if r := a.threads[id]; r != nil {
		if r.own == released {
			result <- outcome{err: errStillClosing}
			return
		}
		result <- outcome{err: hub.ErrLifecycleConflict}
		return
	}
	if a.c == nil {
		result <- outcome{err: errors.New("codex: not connected to the app server")}
		return
	}
	r := &record{id: id, own: reserved, created: a.seq, requests: &queue{}, reopening: true}
	a.threads[id] = r
	a.touch(id)
	op := a.hold(r, opReopen)
	op.holdsSubscription = true
	refuse := func(err error) {
		op.holdsSubscription = false
		a.letGo(r, op)
		if a.threads[id] == r {
			delete(a.threads, id)
		}
		result <- outcome{err: err}
	}
	a.call("thread/read", map[string]any{"threadId": id, "includeTurns": false}, func(raw json.RawMessage, err error) {
		var res readResult
		if err == nil {
			err = json.Unmarshal(raw, &res)
		}
		if err != nil {
			refuse(fmt.Errorf("codex: reading the session: %w", err))
			return
		}
		if res.Thread.Status.Type != statusNotLoaded || r.contested {
			refuse(fmt.Errorf("%w: the session is open in Codex", hub.ErrLifecycleConflict))
			a.learn(res.Thread)
			if a.scan == nil {
				a.startScan(false)
			}
			return
		}
		r.meta = res.Thread
		params := map[string]any{"threadId": id, "excludeTurns": true}
		asking(params, sandbox, approved)
		a.call("thread/resume", params, func(raw json.RawMessage, err error) {
			if err != nil {
				refuse(fmt.Errorf("codex: reopening the session: %w", err))
				return
			}
			r.sub = subscribed
			var res startResult
			if json.Unmarshal(raw, &res) == nil && res.Thread.ID == id {
				r.meta = res.Thread
			}
			if r.contested {
				// Another client resumed it first; it is that client's.
				r.reopening = false
				op.holdsSubscription = false
				a.letGo(r, op)
				a.unsubscribe(r, func(string, error) {})
				a.admit(r)
				result <- outcome{err: fmt.Errorf("%w: the session was opened elsewhere at the same moment", hub.ErrLifecycleConflict)}
				return
			}
			r.reopening = false
			if differs := unlike(raw, sandbox, approved); differs != "" {
				a.abandon(r, op)
				result <- outcome{err: errors.New("Codex did not reopen the session as asked: " + differs)}
				return
			}
			a.own(ctx, r, op, false, "", prompt, "", "", result)
		})
	})
}

// contest notes that another client resumed or worked on a thread a Reopen
// is waiting on: its goal echo, or a turn Slorp did not start, came ahead of
// Slorp's own resume response.
func (a *Adapter) contest(id string) {
	if r := a.threads[id]; r != nil && r.reopening {
		r.contested = true
	}
}

// ready makes sure the app server is there for a Start or Reopen: starting
// it when the request consents to that, and refusing otherwise.
func (a *Adapter) ready(ctx context.Context) error {
	if a.isReady(ctx) {
		return nil
	}
	if a.off() {
		return fmt.Errorf("%w: Codex is turned off in Settings", hub.ErrLaunchInvalid)
	}
	if !hub.RuntimeStart(ctx) {
		return hub.ErrRuntimeAbsent
	}
	cmd := exec.CommandContext(ctx, a.Bin, "app-server", "daemon", "start")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+a.CodexHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("starting Codex's app server: %w: %s", err, head(string(out), 300))
	}
	a.post(func() { a.seenAt = time.Now().Add(-a.Settle) })
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		a.post(func() { a.connect(time.Now()) })
		if a.isReady(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("codex: started the app server, but could not connect to it")
}

func (a *Adapter) isReady(ctx context.Context) bool {
	var ok bool
	if a.do(ctx, func() { ok = a.c != nil && a.scanned }) != nil {
		return false
	}
	return ok
}

// RuntimeReady reports whether the app server is there to start sessions
// on, for the page to say so before a first attempt.
func (a *Adapter) RuntimeReady(ctx context.Context) bool { return a.isReady(ctx) }

// ResumeCommand is the shell command that reopens a session in a terminal.
func (a *Adapter) ResumeCommand(id, dir string) string {
	return "cd -- " + hub.ShellQuote(dir) + " && " + hub.ShellQuote(a.Bin) + " resume " + hub.ShellQuote(id)
}

// ErrReviewerUnnamed refuses a resume command for a session whose approvals
// have a reviewer, which Codex's command line cannot name.
var ErrReviewerUnnamed = errors.New("Codex's command line cannot name who reviews this session's approvals, so it cannot reopen it with what it was started with; reopen it from Slorp")

// ResumeCommandAs is ResumeCommand for a session started in sandbox and with
// approved, each in a profile's words and empty for none, naming them with
// --sandbox and --ask-for-approval. With neither it is ResumeCommand.
// Approvals with a reviewer are refused with ErrReviewerUnnamed, and what a
// profile could not have, or a sandbox without approvals, with
// hub.ErrLaunchInvalid.
func (a *Adapter) ResumeCommandAs(id, dir, sandbox, approved string) (string, error) {
	_, sandboxed := sandboxes[sandbox]
	want, known := approvals[approved]
	switch {
	case sandbox == "" && approved == "":
		return a.ResumeCommand(id, dir), nil
	case sandbox != "" && !sandboxed, !known:
		return "", fmt.Errorf("%w: no such Codex sandbox and approvals", hub.ErrLaunchInvalid)
	case want.reviewer != "":
		return "", ErrReviewerUnnamed
	}
	flags := ""
	if sandbox != "" {
		flags = "--sandbox " + hub.ShellQuote(sandbox) + " "
	}
	flags += "--ask-for-approval " + hub.ShellQuote(want.policy) + " "
	return "cd -- " + hub.ShellQuote(dir) + " && " + hub.ShellQuote(a.Bin) + " resume " + flags + hub.ShellQuote(id), nil
}

// AttachCommand is the shell command that opens a terminal on a session
// Slorp runs: the same command, which attaches to the live thread.
func (a *Adapter) AttachCommand(job string) (string, bool, error) {
	var id, dir string
	err := a.do(context.Background(), func() {
		for _, r := range a.threads {
			if r.job == job && r.own == managed {
				id, dir = r.id, r.meta.Cwd
			}
		}
	})
	if err != nil || id == "" {
		return "", false, err
	}
	return a.ResumeCommand(id, dir), true, nil
}

// LaunchOptions lists the models a session can start on and how hard each
// can think. The list does not depend on the directory.
func (a *Adapter) LaunchOptions(ctx context.Context, _ string) (hub.LaunchOptions, error) {
	var models []model
	err := a.ask(ctx, "model/list", map[string]any{}, func(raw json.RawMessage) error {
		var l modelList
		if err := json.Unmarshal(raw, &l); err != nil {
			return err
		}
		models = l.Data
		return nil
	})
	if err != nil {
		return hub.LaunchOptions{}, err
	}
	var out hub.LaunchOptions
	out.Agents = []hub.LaunchAgent{}
	for _, m := range models {
		if m.Hidden {
			continue
		}
		lm := hub.LaunchModel{ID: m.ID, Name: m.DisplayName, Provider: "openai", Variants: []string{}}
		for _, e := range m.SupportedReasoningEfforts {
			lm.Variants = append(lm.Variants, e.ReasoningEffort)
		}
		out.Models = append(out.Models, lm)
		if m.IsDefault {
			out.Defaults.Model, out.Defaults.Variant = m.ID, m.DefaultReasoningEffort
		}
	}
	return out, nil
}

// ask makes one read-only call: on the app server when Slorp is connected,
// and otherwise through a short-lived Codex app server on stdio, which reads
// the same store and creates no threads.
func (a *Adapter) ask(ctx context.Context, method string, params any, read func(json.RawMessage) error) error {
	if a.isReady(ctx) {
		done := make(chan error, 1)
		if !a.post(func() {
			a.call(method, params, func(raw json.RawMessage, err error) {
				if err == nil {
					err = read(raw)
				}
				done <- err
			})
		}) {
			return errors.New("codex: Slorp is shutting down")
		}
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if a.Bin == "" {
		return errors.New("codex: Codex is turned off")
	}
	return stdio(ctx, a.Bin, a.CodexHome, method, params, read)
}

// codexHome resolves Codex's home from its environment variable or home.
func CodexHome(home string) string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	return filepath.Join(home, ".codex")
}
