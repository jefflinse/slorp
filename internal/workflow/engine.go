package workflow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/store"
)

const (
	// kind is what runs are kept under.
	kind = "run"
	// endedKept is how many runs that ended are kept.
	endedKept = 50
	// actLimit is how long a start, a read or a stop may take.
	actLimit = 2 * time.Minute
)

// Errors the engine's requests return beside the refusals of the run's own
// rules.
var (
	ErrNoSuchRun  = errors.New("no such run")
	ErrNoSuchHeld = errors.New("the run holds nothing by that id")
	ErrNoSuchNode = errors.New("the run has no such node")
	// ErrNotSaved is a change to a run that could not be saved, and was not
	// made.
	ErrNotSaved = errors.New("the run could not be saved")
	// ErrNotRead is what a session last said that could not be read whole.
	ErrNotRead = errors.New("what the session last said could not be read whole")
	// ErrNodeChanged is a run begun from a session as a node that is no
	// longer in the workflow, can no longer have a session, or has another
	// label than it had when it was chosen.
	ErrNodeChanged = errors.New("That node has changed since it was chosen.")
	// ErrClosed is a request made of an engine that is not running.
	ErrClosed = errors.New("runs are not being followed")
)

// Hub is what the engine reads of sessions and does in them.
type Hub interface {
	// Subscribe returns a channel that ticks whenever the sessions change,
	// and a function that ends the subscription.
	Subscribe() (<-chan struct{}, func())
	Sessions() []hub.Session
	// Observe returns the open sessions, each with the text of how its last
	// turns ended, all as they stood at one moment.
	Observe() []hub.Session
	Reply(replyID string) (hub.Reply, bool)
	// EnqueueAs queues text for a session as the reply by that id, sent by the
	// run by that id.
	EnqueueAs(run, sessionID, id, text string) (hub.Reply, error)
	// Hold says which run holds each session a run holds, so that no reply
	// another run sent is handed to it.
	Hold(holders map[string]string)
	// Take reserves an open session for a run where check finds nothing
	// against it, under the hub's own lock, and Release lets go of it.
	Take(id, run string, check func(hub.Session, hub.Taking) []string) (hub.Session, bool, []string)
	Release(id, run string)
	// Adopt gives each reply by an id of replies that names no run that sent
	// it the run named.
	Adopt(replies map[string]string) error
	Cancel(replyID string) (bool, error)
	// SetRuns says which sessions belong to runs under way, and the items
	// the runs raise, and has the change heard.
	SetRuns(sessions []string, items []hub.Item)
	// Withhold has no reply by those ids handed to a session's bridge.
	Withhold(replies []string)
}

// Knowledge gives the knowledge base as it now stands.
type Knowledge interface {
	Knowledge() kb.Knowledge
}

// Store keeps documents by kind and id.
type Store interface {
	// PutAll stores or deletes each of docs, all of them or none.
	PutAll(docs ...store.Doc) error
	Delete(kind, id string) error
	Each(kind string, fn func(id string, body []byte)) error
}

// Starter starts the sessions of runs' nodes.
type Starter interface {
	// Start begins the session a start act asks for, in dir and filed under
	// effort, with startRuntime consenting to starting its agent's server. It
	// returns the session's id, or the job it runs as while its agent has not
	// listed it; an error says in words for the user why it could not.
	Start(ctx context.Context, a Act, dir, effort string, startRuntime bool) (id, job string, err error)
	// Reopen brings the same conversation back without sending a prompt and
	// returns its current job once the session is listed again.
	Reopen(ctx context.Context, agent, session string, startRuntime bool) (job string, err error)
}

// Reader reads the whole of what a session said.
type Reader interface {
	// Response returns the whole of a session's latest response that ends as
	// tail does, or with tail empty the whole of what it last said; an error
	// says why it cannot.
	Response(ctx context.Context, sessionID, tail string) (string, error)
}

// Stopper stops a session, keeping its conversation.
type Stopper interface {
	// Stop stops the session of agent by that id running as job, or with job
	// empty, as whatever job the session is listed as running as now.
	Stop(ctx context.Context, agent, sessionID, job string) error
}

// Checker says what keeps a run from starting that only the moment can say.
type Checker interface {
	// Ready returns what keeps sessions of profiles from being started in dir
	// and filed under effort now, each a sentence for the user, with
	// startRuntime consenting to starting Codex's app server.
	Ready(dir, effort string, profiles []kb.Profile, startRuntime bool) []string
	// UntoldEnds returns why Slorp cannot tell that an open session's agent
	// tells it how each of its turns ends, a sentence for the user, empty when
	// it can.
	UntoldEnds(s hub.Session) string
}

// From names an open session a run is begun from, and the node of the
// workflow it is for the run.
type From struct {
	Node    string `json:"node"`
	Session string `json:"session"`
	// Label is the node's label as it was when it was chosen.
	Label string `json:"label"`
}

// Parts are what an Engine works through.
type Parts struct {
	Hub       Hub
	Knowledge Knowledge
	Store     Store
	Starter   Starter
	Reader    Reader
	Stopper   Stopper
	Checker   Checker
}

// Engine follows the runs of workflows: one goroutine owns every run, steps
// each that is running when the sessions change, keeps it before each thing
// it does, and takes each request from the page in turn. A start, a read or a
// stop is done beside it, within actLimit, and what came of it is taken in
// when it is done.
type Engine struct {
	p Parts
	// runs are the runs kept, and saved each as it was last kept.
	runs  map[string]Run
	saved map[string][]byte
	// consent holds the runs whose Codex sessions may start its app server.
	consent map[string]bool
	// passed is when the latest pass began.
	passed time.Time
	// heldAt is when each thing a running run holds was first held, and
	// opened when the engine opened, since when the hub has heard every end
	// of a turn of the sessions it lists.
	heldAt map[string]time.Time
	opened time.Time
	// results are the acts under way or done whose runs are not yet kept with
	// what came of them, by when each was begun; seq numbers the next, and
	// landing is whether they are being taken in.
	results map[int]*result
	seq     int
	landing bool
	// stops are the sessions a stopped run has asked to be stopped, until
	// they are seen to have stopped or the stop fails.
	stops map[*stop]bool
	reqs  chan func()
	quit  chan struct{}
	ctx   context.Context
	// busy counts the acts being done beside the engine, and idle are closed
	// when none is.
	busy    int
	idle    []chan struct{}
	workers sync.WaitGroup
	// view is every run kept, the latest first, as last published.
	mu   sync.Mutex
	view []Run
}

// Open returns an engine over the runs p.Store keeps, each that was running
// paused, with every reply it had queued taken back and the run kept again,
// and every reply a paused or stopped run sent still queued taken back,
// before anything else can claim them. It fails when a run could not be
// paused and kept.
func Open(p Parts) (*Engine, error) {
	e := &Engine{p: p, runs: map[string]Run{}, saved: map[string][]byte{}, consent: map[string]bool{},
		heldAt: map[string]time.Time{}, opened: time.Now(), results: map[int]*result{}, stops: map[*stop]bool{}, reqs: make(chan func()), quit: make(chan struct{}), ctx: context.Background()}
	err := p.Store.Each(kind, func(id string, body []byte) {
		var r Run
		if err := json.Unmarshal(body, &r); err != nil || r.ID != id {
			slog.Error("reading a run", "run", id, "error", cmp.Or(err, errors.New("its id is not its own")))
			return
		}
		e.runs[id], e.saved[id] = r, body
	})
	if err != nil {
		return nil, fmt.Errorf("loading runs: %w", err)
	}
	sent := map[string]string{}
	for _, r := range e.runs {
		for _, n := range r.Nodes {
			if n.Message.ID != "" {
				sent[n.Message.ID] = r.ID
			}
		}
	}
	if err := p.Hub.Adopt(sent); err != nil {
		return nil, fmt.Errorf("keeping which run sent each reply: %w", err)
	}
	for _, r := range e.sorted() {
		if r.State != Running {
			continue
		}
		if _, err := e.apply(r.ID, func(r Run) (Run, []Act) { return Pause(r) }); err != nil {
			return nil, err
		}
	}
	for _, r := range e.sorted() {
		if r.State == Paused || r.State == Stopped {
			e.perform(r, e.queued(r))
		}
	}
	e.trim()
	e.publish()
	return e, nil
}

// Run follows the runs until ctx is done, and returns once nothing it began
// is still being done.
func (e *Engine) Run(ctx context.Context) {
	ticks, unsubscribe := e.p.Hub.Subscribe()
	defer unsubscribe()
	e.ctx = ctx
	e.pass()
	for {
		var due <-chan time.Time
		var wake *time.Timer
		if at := e.next(); !at.IsZero() {
			wake = time.NewTimer(max(0, time.Until(at)))
			due = wake.C
		}
		select {
		case <-ctx.Done():
			close(e.quit)
			e.workers.Wait()
			return
		case <-ticks:
			e.pass()
		case <-due:
			e.pass()
		case f := <-e.reqs:
			f()
		}
		if wake != nil {
			wake.Stop()
		}
	}
}

// next returns when the engine is next to pass for time alone: the earliest
// time, as a run's Due says, that no pass has yet begun at or after. It is
// worked out afresh after everything the engine does, so that every due time
// is followed by a pass begun no earlier than it: one already past is due at
// once, never skipped. It is zero when no run is due.
func (e *Engine) next() time.Time {
	var at time.Time
	for _, r := range e.runs {
		if d := r.Due(); d.After(e.passed) && (at.IsZero() || d.Before(at)) {
			at = d
		}
	}
	return at
}

// Settle returns once the engine is idle: nothing it began is still being
// done, and a pass over its runs changes none of them.
func (e *Engine) Settle() {
	for {
		var idle chan struct{}
		err := e.call(func() error {
			if e.pass() || e.busy > 0 {
				idle = make(chan struct{})
				if e.busy == 0 {
					close(idle)
				} else {
					e.idle = append(e.idle, idle)
				}
			}
			return nil
		})
		if err != nil || idle == nil {
			return
		}
		select {
		case <-idle:
		case <-e.quit:
			return
		}
	}
}

// Begin starts a run, by a new ID, of the workflow by that ID in dir, with
// its sessions filed under effort, from input or, with from, from an open
// session as one of its nodes, as BeginFrom does, with input then optional.
// startRuntime consents to starting Codex's app server for its Codex
// sessions. A run that cannot start returns no ID and why not, each a
// sentence for the user: a workflow that is not there, an error the check
// finds, no input where there is no opening handoff and no session, what
// Checker says of every node but the session's, or what keeps the session
// from being the node. One from a session as a node no longer of the
// workflow, an end, or of another label than from has fails with
// ErrNodeChanged. A run begun from a session takes it from every paused or
// stopped run, as LetGo does.
func (e *Engine) Begin(workflow, dir, effort, input string, from *From, startRuntime bool) (id string, problems []string, err error) {
	err = e.call(func() error {
		k := e.p.Knowledge.Knowledge()
		i := slices.IndexFunc(k.Workflows, func(w kb.Workflow) bool { return w.ID == workflow })
		if i < 0 {
			problems = []string{"There is no such workflow."}
			return nil
		}
		w := k.Workflows[i]
		var boundLane string
		if from != nil {
			i := slices.IndexFunc(w.Nodes, func(n kb.Node) bool { return n.ID == from.Node && n.End == "" && n.Label == from.Label })
			if i < 0 {
				return ErrNodeChanged
			}
			boundLane = w.Nodes[i].Lane
		}
		for _, p := range kb.Check(w, k) {
			if p.Level == kb.ProblemError {
				problems = append(problems, p.Text)
			}
		}
		if from == nil && strings.TrimSpace(input) == "" && w.Opening == "" {
			problems = append(problems, "The run needs an input.")
		}
		id = newID()
		var b Binding
		var taken bool
		if from != nil {
			var why []string
			b, taken, why = e.binding(id, *from)
			problems = append(problems, why...)
		}
		var profiles []kb.Profile
		for _, p := range k.Profiles {
			if slices.ContainsFunc(w.Nodes, func(n kb.Node) bool {
				return w.ProfileFor(n) == p.ID && (from == nil || (n.ID != from.Node && (boundLane == "" || n.Lane != boundLane)))
			}) {
				profiles = append(profiles, p.ForWorkflow())
			}
		}
		if problems = append(problems, e.p.Checker.Ready(dir, effort, profiles, startRuntime)...); len(problems) > 0 {
			if taken {
				e.p.Hub.Release(b.Session, id)
			}
			return nil
		}
		var r Run
		var acts []Act
		var gone []Run
		if from == nil {
			r = Begin(id, w, k, dir, effort, input, time.Now())
		} else {
			r, acts = BeginFrom(id, w, k, dir, effort, input, b, time.Now())
			gone = e.letGo(b)
		}
		e.consent[id] = startRuntime
		_, err := e.commit(Run{}, r, acts, gone...)
		if taken {
			e.p.Hub.Release(b.Session, id)
		}
		if err != nil {
			delete(e.consent, id)
			return err
		}
		if from == nil {
			e.apply(id, func(r Run) (Run, []Act) { return Step(r, nil, time.Now()) })
		}
		return nil
	})
	if err != nil || len(problems) > 0 {
		return "", problems, err
	}
	return id, nil, nil
}

// binding returns the open session from names as the node it names for the
// run by that id, taken for the run where nothing keeps it from being that
// node, and otherwise what does, each a sentence for the user. Whether the
// session is free is judged, and the session taken, in one act of the hub's.
func (e *Engine) binding(run string, from From) (Binding, bool, []string) {
	s, open, problems := e.p.Hub.Take(from.Session, run, func(s hub.Session, t hub.Taking) []string {
		var problems []string
		switch {
		case s.Status == hub.Waiting || s.Pending != nil:
			problems = append(problems, "The session is waiting on you.")
		case atWork(s, s.Ends):
			problems = append(problems, "The session is at work.")
		}
		if !s.CanReply {
			problems = append(problems, "The session cannot be replied to from Slorp.")
		}
		if why := e.p.Checker.UntoldEnds(s); why != "" {
			problems = append(problems, why)
		}
		if strings.TrimSpace(s.LastReply) == "" {
			problems = append(problems, "The session has no response.")
		}
		if e.inRun(s) {
			problems = append(problems, "The session is a node of a run that is running.")
		}
		if e.noded(s, func(r Run, n *NodeRun) bool { return r.State == Paused && n.State == Starting }) {
			problems = append(problems, "A paused run was starting the session. Stop that run first.")
		}
		if e.unsettled(s) {
			problems = append(problems, "A run has not yet kept what came of what it last did with the session.")
		}
		if t.Replied {
			problems = append(problems, "A message a run sent the session is not yet known to have reached it or been taken back.")
		}
		if slices.ContainsFunc(slices.Collect(maps.Keys(e.stops)), func(st *stop) bool { return st.names(s) }) {
			problems = append(problems, "A run that was stopped is still stopping the session.")
		}
		return problems
	})
	if !open {
		return Binding{}, false, []string{"The session is not open."}
	}
	return Binding{Node: from.Node, Session: s.ID, Job: s.Job, Agent: s.Agent, Name: s.Label, Dir: s.Cwd, Branch: s.Branch,
		Prompt: s.LastPrompt, Response: s.LastReply}, len(problems) == 0, problems
}

// atWork reports whether an open session is in a turn. One that reads
// working is, but for a Claude Code session in the background, which reads
// working between turns too: that one is at work unless its latest end closed
// the turn it last began. Where its bridge told which turn that end closed,
// it did unless a later turn began or a prompt other than that turn's shows
// since; where not, it did unless the session was told something, or its
// bridge told a turn began, after the end.
func atWork(s hub.Session, ends []hub.Ended) bool {
	if s.Status != hub.Working {
		return false
	}
	if s.Agent != "claude" || s.Kind != "background" {
		return true
	}
	began := s.PromptAt
	if s.TurnAt.After(began) {
		began = s.TurnAt
	}
	if len(ends) == 0 || began.IsZero() {
		return true
	}
	if last := ends[len(ends)-1]; last.Turn != "" && last.Turn == s.ClosedTurn {
		return s.Turn != last.Turn || hub.NewerPrompt(s, last)
	}
	return ends[len(ends)-1].At.Before(began)
}

// letGo returns every run that is paused or stopped as it is once it has let
// go of the session b binds.
func (e *Engine) letGo(b Binding) []Run {
	var out []Run
	for _, r := range e.runs {
		if r.State == Paused || r.State == Stopped {
			out = append(out, LetGo(r, b.Session, b.Job))
		}
	}
	return out
}

// inRun reports whether an open session is a node's of a run that is
// running, known by its id or, while that is not known, by its job, or one a
// run's launcher has named while starting it, until the run is kept with what
// came of that start.
func (e *Engine) inRun(s hub.Session) bool {
	for _, res := range e.results {
		if res.kind == DoStart && res.names(s) {
			return true
		}
	}
	return e.noded(s, func(r Run, _ *NodeRun) bool { return r.State == Running })
}

// noded reports whether an open session is a node's, known by its id or,
// while that is not known, by its job, of which of says it is.
func (e *Engine) noded(s hub.Session, of func(Run, *NodeRun) bool) bool {
	for _, r := range e.runs {
		for _, n := range r.Nodes {
			if of(r, n) && (n.Session == s.ID || n.Session == "" && n.Job != "" && n.Job == s.Job) {
				return true
			}
		}
	}
	return false
}

// unsettled reports whether what came of an act on an open session, other
// than a start, is not yet kept with its run.
func (e *Engine) unsettled(s hub.Session) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(e.results)), func(res *result) bool { return res.kind != DoStart && res.names(s) })
}

// unsettledReply reports whether a reply is still queued, or claimed and not
// yet known to have reached its session.
func unsettledReply(reply hub.Reply) bool {
	return reply.State == hub.Queued || reply.State == hub.Claimed
}

// Get returns the run by that ID, whole, and whether it is kept.
func (e *Engine) Get(id string) (Run, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.view, func(r Run) bool { return r.ID == id })
	if i < 0 {
		return Run{}, false
	}
	r := e.view[i].clone()
	r.Timeline = slices.Clone(r.Timeline)
	return r, true
}

// EventsAfter reads only the new events of the run the user is watching.
func (e *Engine) EventsAfter(id string, after int) ([]RunEvent, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.view {
		if r.ID == id {
			return append([]RunEvent{}, r.Timeline[min(max(0, after), len(r.Timeline)):]...), true
		}
	}
	return nil, false
}

// Runs returns every run kept, the latest begun first, each as Brief gives it.
func (e *Engine) Runs() []Run {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Run, len(e.view))
	for i, r := range e.view {
		out[i] = r.Brief()
	}
	return out
}

// Brief returns r without its input or the text of what it holds, of its
// nodes' messages, of what waits for them, of their turns, and of the ends it
// reached.
func (r Run) Brief() Run {
	r.TimelineCount = len(r.Timeline)
	r.Timeline = nil
	r = r.clone()
	r.Input = ""
	for _, n := range r.Nodes {
		n.Message.Text = ""
		n.ReviewFeedback = ""
		for i := range n.Waiting {
			n.Waiting[i].Text = ""
		}
		if n.Turn != nil {
			n.Turn.Response, n.Turn.Prompt = "", ""
		}
	}
	for i := range r.Reached {
		r.Reached[i].Text = ""
	}
	for i, h := range r.Held {
		r.Held[i].Text = ""
		if h.Turn != nil {
			t := *h.Turn
			t.Response, t.Prompt = "", ""
			r.Held[i].Turn = &t
		}
	}
	return r
}

// Send sends what a run holds by that ID with text as its message, as the
// package's Send does.
func (e *Engine) Send(run, held, text string) error {
	return e.answer(run, held, func(r Run) (Run, []Act, error) { return Send(r, held, text, time.Now()) })
}

// Drop lets go of what a run holds by that ID, as the package's Drop does.
func (e *Engine) Drop(run, held string) error {
	return e.answer(run, held, func(r Run) (Run, []Act, error) { return Drop(r, held, time.Now()) })
}

// Choose answers a held phrase, as the package's Choose does.
func (e *Engine) Choose(run, held, phrase string) error {
	return e.answer(run, held, func(r Run) (Run, []Act, error) { return Choose(r, held, phrase, time.Now()) })
}

// Route answers what a run holds with nowhere to go with an edge or an end, as
// the package's Route does.
func (e *Engine) Route(run, held, edge, end string) error {
	return e.answer(run, held, func(r Run) (Run, []Act, error) { return Route(r, held, edge, end, time.Now()) })
}

// UseLatest takes what a node's session last said, read whole, as the
// response of the node's turn, as the package's UseLatest does. A response
// that cannot be read whole wraps ErrNotRead.
func (e *Engine) UseLatest(ctx context.Context, run, node string) error {
	var session string
	err := e.call(func() error {
		r, ok := e.runs[run]
		if !ok {
			return ErrNoSuchRun
		}
		n, ok := r.Nodes[node]
		if !ok {
			return ErrNoSuchNode
		}
		if _, _, err := UseLatest(r, node, "-", time.Now()); err != nil {
			return err
		}
		session = n.Session
		return nil
	})
	if err != nil {
		return err
	}
	text, err := e.p.Reader.Response(ctx, session, "")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotRead, err)
	}
	return e.call(func() error {
		r, ok := e.runs[run]
		if !ok {
			return ErrNoSuchRun
		}
		out, acts, err := UseLatest(r, node, text, time.Now())
		if err != nil {
			return err
		}
		_, err = e.apply(run, func(Run) (Run, []Act) { return out, acts })
		return err
	})
}

// Stop ends a run that is running or paused, as the package's Stop does.
func (e *Engine) Stop(run string) error {
	return e.call(func() error {
		r, ok := e.runs[run]
		switch {
		case !ok:
			return ErrNoSuchRun
		case r.State != Running && r.State != Paused:
			return errors.New("the run has ended")
		}
		_, err := e.apply(run, func(r Run) (Run, []Act) { return Stop(r, e.seen(r, e.p.Hub.Observe()), time.Now()) })
		return err
	})
}

// answer makes a change to a run about something it holds.
func (e *Engine) answer(run, held string, change func(Run) (Run, []Act, error)) error {
	return e.call(func() error {
		r, ok := e.runs[run]
		switch {
		case !ok:
			return ErrNoSuchRun
		case !slices.ContainsFunc(r.Held, func(h Held) bool { return h.ID == held }):
			return ErrNoSuchHeld
		}
		out, acts, err := change(r)
		if err != nil {
			return err
		}
		_, err = e.apply(run, func(Run) (Run, []Act) { return out, acts })
		return err
	})
}

// queued returns a cancel for each reply a run's nodes sent that is still
// queued.
func (e *Engine) queued(r Run) []Act {
	var acts []Act
	for _, node := range r.Graph.Nodes {
		n := r.Nodes[node.ID]
		if reply, ok := e.p.Hub.Reply(n.Message.ID); ok && n.Message.ID != "" && reply.State == hub.Queued {
			acts = append(acts, Act{Do: DoCancel, Node: node.ID, Reply: n.Message.ID})
		}
	}
	return acts
}

// call has f done by the engine's goroutine and returns what it returned.
func (e *Engine) call(f func() error) error {
	errc := make(chan error, 1)
	select {
	case e.reqs <- func() { errc <- f() }:
	case <-e.quit:
		return ErrClosed
	}
	return <-errc
}

// pass steps each run that may have something to do, and reports whether
// any changed.
func (e *Engine) pass() bool {
	e.passed = time.Now()
	for _, res := range e.results {
		if res.again != nil {
			res.again()
		}
	}
	landed := e.land()
	if len(e.stops) > 0 {
		e.stopped(e.p.Hub.Sessions())
	}
	var due []Run
	for _, r := range e.sorted() {
		if r.State == Running || r.State == Stopped && slices.ContainsFunc(r.Graph.Nodes, func(n kb.Node) bool { return r.Nodes[n.ID].busy() }) {
			due = append(due, r)
		}
	}
	if len(due) == 0 {
		return landed
	}
	open := e.p.Hub.Observe()
	changed := landed
	for _, r := range due {
		c, _ := e.apply(r.ID, func(r Run) (Run, []Act) { return Step(r, e.seen(r, open), time.Now()) })
		changed = changed || c
	}
	return changed
}

// seen returns what is seen of the sessions of a run's nodes among the open
// sessions. A node's session is found by its id or, while that is not known,
// by its job, and is closed when its id is known and it is not open. One
// that reads done is not: Claude Code says so of a session in the background
// between its turns, which still takes a reply.
func (e *Engine) seen(r Run, open []hub.Session) map[string]Seen {
	out := map[string]Seen{}
	for id, n := range r.Nodes {
		if e.starting(r.ID, id) {
			out[id] = Seen{Launching: true}
			continue
		}
		if n.State == Fresh {
			continue
		}
		i := -1
		switch {
		case n.Session != "":
			i = slices.IndexFunc(open, func(s hub.Session) bool { return s.ID == n.Session })
		case n.Job != "":
			i = slices.IndexFunc(open, func(s hub.Session) bool { return s.Job == n.Job })
		}
		s := Seen{Closed: n.Session != ""}
		if i >= 0 && n.Session == "" && e.taken(&result{run: r.ID, node: id}, hub.Session{ID: open[i].ID}) {
			out[id] = Seen{Taken: true}
			continue
		}
		if i >= 0 {
			o, ends := open[i], open[i].Ends
			waiting := o.Status == hub.Waiting || o.Pending != nil
			s = Seen{Listed: true, Session: o.ID, Name: o.Label, Dir: o.Cwd, Branch: o.Branch, Prompt: o.LastPrompt, Prompted: o.PromptAt, Turned: o.TurnAt, Untold: o.TurnUntold, Agent: o.Agent,
				Waiting: waiting, Failed: o.Status == hub.Failed, Idle: !waiting && !atWork(o, o.Ends), Ends: ends, Heard: e.opened}
			if o.Heard.After(s.Heard) {
				s.Heard = o.Heard
			}
			if len(ends) >= hub.EndsKept && ends[0].At.After(s.Heard) {
				s.Heard = ends[0].At
			}
		}
		if n.State == Sending && n.Message.ID != "" {
			if reply, ok := e.p.Hub.Reply(n.Message.ID); ok {
				s.Reply, s.Reason = reply.State, reply.Reason
			}
		}
		out[id] = s
	}
	return out
}

// apply changes the run by that ID as change says, keeps it when it changed,
// and only then does what change asks. It reports whether the run changed.
func (e *Engine) apply(id string, change func(Run) (Run, []Act)) (bool, error) {
	was, ok := e.runs[id]
	if !ok {
		return false, ErrNoSuchRun
	}
	r, acts := change(was)
	return e.commit(was, r, acts)
}

// commit keeps r, which was was, when it changed, with each of with that
// changed, all of them or none, trimming the runs that ended when r has just
// ended, and only then does acts. It reports whether any run changed.
func (e *Engine) commit(was, r Run, acts []Act, with ...Run) (bool, error) {
	changed, err := e.keep(append(with, r)...)
	if err != nil {
		slog.Error("keeping a run", "run", r.ID, "error", err)
		return false, err
	}
	if changed {
		if ended(r) && !ended(was) {
			e.trim()
		}
		e.publish()
	}
	e.perform(r, acts)
	e.land()
	return changed, nil
}

// keep saves each of runs that differs from what was saved of it, all of them
// or none, and reports whether it saved any.
func (e *Engine) keep(runs ...Run) (bool, error) {
	var docs []store.Doc
	bodies := map[string][]byte{}
	for _, r := range runs {
		// A hub tick often changes nothing. Avoid encoding the entire transcript
		// to find that out. Existing events are immutable within a run.
		if prior, ok := e.runs[r.ID]; ok && len(r.Timeline) > 0 && len(prior.Timeline) == len(r.Timeline) {
			candidate := r
			candidate.Timeline, prior.Timeline = nil, nil
			if reflect.DeepEqual(candidate, prior) {
				continue
			}
		}
		b, err := json.Marshal(r)
		if err != nil {
			return false, fmt.Errorf("%w: %w", ErrNotSaved, err)
		}
		if !bytes.Equal(b, e.saved[r.ID]) {
			docs, bodies[r.ID] = append(docs, store.Doc{Kind: kind, ID: r.ID, Value: json.RawMessage(b)}), b
		}
	}
	if len(docs) == 0 {
		return false, nil
	}
	if err := e.p.Store.PutAll(docs...); err != nil {
		return false, fmt.Errorf("%w: %w", ErrNotSaved, err)
	}
	for _, r := range runs {
		if b, ok := bodies[r.ID]; ok {
			e.runs[r.ID], e.saved[r.ID] = r, b
		}
	}
	return true, nil
}

// perform does what a run asks, and takes in what came of each.
func (e *Engine) perform(r Run, acts []Act) {
	for _, a := range acts {
		switch a.Do {
		case DoStart:
			dir, effort, consent, res := r.Dir, r.Effort, e.consent[r.ID], e.await(r.ID, DoStart, hub.Session{})
			res.node = a.Node
			e.beside(func(ctx context.Context) func() {
				outer := ctx
				ctx = hub.WithLaunchCheckpoint(ctx, func(id string) error {
					if err := e.name(res, hub.Session{ID: id}, beforeDispatch); err != nil {
						return err
					}
					return hub.CheckpointLaunch(outer, id)
				})
				ctx = hub.WithLaunchJob(ctx, func(id, job string) { e.name(res, hub.Session{ID: id, Job: job}, reported) })
				ctx = hub.WithLaunchAccept(ctx, func(id, job string) error { return e.name(res, hub.Session{ID: id, Job: job}, started) })
				id, job, err := e.p.Starter.Start(ctx, a, dir, effort, consent)
				return func() {
					res.taken = res.taken || e.taken(res, hub.Session{ID: id, Job: job})
					named := res.session.ID != "" || res.session.Job != ""
					if named && !res.taken && !res.refused {
						res.session.ID = cmp.Or(res.session.ID, id)
					}
					e.came(res, func(r Run) (Run, []Act) {
						switch {
						case res.taken:
							slog.Error("starting a run's session", "run", r.ID, "session", id, "job", job, "error", errTaken)
							return StartFailed(r, a.Node, "The session its launcher named is another run's.", time.Now()), nil
						case err == nil:
							return Started(r, a.Node, id, job, time.Now())
						case !res.refused && named && errors.Is(err, hub.ErrLifecycleUnknown) && !errors.Is(err, hub.ErrNotDispatched):
							id, job := cmp.Or(id, res.session.ID), cmp.Or(job, res.session.Job)
							slog.Error("starting a run's session", "run", r.ID, "session", id, "job", job, "error", err)
							return StartedUnknown(r, a.Node, id, job, time.Now())
						}
						return StartFailed(r, a.Node, err.Error(), time.Now()), nil
					})
				}
			})
		case DoQueue:
			reply, err := e.p.Hub.EnqueueAs(r.ID, a.Session, a.Reply, a.Text)
			if errors.Is(err, hub.ErrNoSuchSession) {
				if !r.Nodes[a.Node].Bound {
					e.reopenForReply(r, a)
					continue
				}
				err = errors.New("The node's session is not open.")
			}
			e.came(e.await(r.ID, DoQueue, hub.Session{ID: a.Session}), func(r Run) (Run, []Act) {
				if err != nil {
					return QueueFailed(r, a.Node, err.Error(), time.Now()), nil
				}
				return Queued(r, a.Node, reply.ID)
			})
		case DoRead:
			var tail string
			if t := r.Nodes[a.Node].Turn; t != nil {
				tail = t.Response
			}
			res := e.await(r.ID, DoRead, hub.Session{ID: a.Session})
			e.beside(func(ctx context.Context) func() {
				whole, err := e.p.Reader.Response(ctx, a.Session, tail)
				return func() {
					e.came(res, func(r Run) (Run, []Act) {
						if err != nil {
							return ReadFailed(r, a.Node, err.Error(), time.Now())
						}
						return Read(r, a.Node, whole, time.Now())
					})
				}
			})
		case DoCancel:
			for _, pending := range e.results {
				if pending.run == r.ID && pending.node == a.Node && pending.cancelReopen != nil {
					pending.cancelReopen()
				}
			}
			n := r.Nodes[a.Node]
			res := e.await(r.ID, DoCancel, hub.Session{ID: n.Session, Job: n.Job})
			res.again = func() { e.cancel(res, a) }
			res.again()
		case DoStop:
			if a.Session == "" && a.Job == "" {
				continue
			}
			st := &stop{session: hub.Session{ID: a.Session, Job: a.Job}}
			e.stops[st] = true
			e.beside(func(ctx context.Context) func() {
				err := e.p.Stopper.Stop(ctx, a.Agent, a.Session, a.Job)
				if err != nil {
					slog.Error("stopping a run's session", "run", r.ID, "session", a.Session, "job", a.Job, "error", err)
				}
				return func() {
					if err != nil {
						delete(e.stops, st)
					} else {
						st.sent = true
					}
				}
			})
		}
	}
}

// Reopen only after the hub declined the original enqueue. The handoff stays
// in the run until the same session is open, and goes through the normal
// queue with its original ID so the bridge can attribute the turn.
func (e *Engine) reopenForReply(r Run, a Act) {
	res := e.await(r.ID, DoQueue, hub.Session{ID: a.Session})
	res.node = a.Node
	agent, consent := r.agent(a.Node), e.consent[r.ID]
	res.cancelReopen = e.beside(func(ctx context.Context) func() {
		job, err := e.p.Starter.Reopen(ctx, agent, a.Session, consent)
		return func() {
			current := e.runs[r.ID]
			n := current.Nodes[a.Node]
			if current.State != Running || n == nil || n.State != Sending || n.Session != a.Session || n.Message.ID != a.Reply || e.ctx.Err() != nil {
				e.came(res, func(r Run) (Run, []Act) { return r, nil })
				return
			}
			if err == nil {
				_, err = e.p.Hub.EnqueueAs(r.ID, a.Session, a.Reply, a.Text)
			}
			e.came(res, func(r Run) (Run, []Act) {
				if err != nil {
					return QueueFailed(r, a.Node, err.Error(), time.Now()), nil
				}
				r = r.clone()
				r.Nodes[a.Node].Job = job
				return Queued(r, a.Node, a.Reply)
			})
		}
	})
}

// stop is a stop of a session a stopped run asked for: the session, by id
// and the job it runs as, and whether the stop was sent.
type stop struct {
	session hub.Session
	sent    bool
}

// names reports whether an open session is the one st stops.
func (st *stop) names(s hub.Session) bool {
	return st.session.ID != "" && st.session.ID == s.ID || st.session.Job != "" && st.session.Job == s.Job
}

// stopped forgets each stop sent whose session is no longer listed among
// open, or is listed as neither working nor waiting on the user.
func (e *Engine) stopped(open []hub.Session) {
	for st := range e.stops {
		i := slices.IndexFunc(open, st.names)
		if st.sent && (i < 0 || open[i].Status != hub.Working && open[i].Status != hub.Waiting && open[i].Pending == nil) {
			delete(e.stops, st)
		}
	}
}

// cancel takes back the reply a cancel act names, for res. One that could not
// be taken back for want of a save is tried again on the next pass, res
// still under way.
func (e *Engine) cancel(res *result, a Act) {
	cancelled, err := e.p.Hub.Cancel(a.Reply)
	if reply, ok := e.p.Hub.Reply(a.Reply); !cancelled && ok && reply.State == hub.Dropped && reply.Reason == hub.ReasonCancelled {
		cancelled = true
	}
	switch {
	case errors.Is(err, hub.ErrNoSuchReply):
		cancelled = true
	case err != nil:
		slog.Error("taking back a run's reply", "run", res.run, "reply", a.Reply, "error", err)
		return
	}
	res.again = nil
	e.came(res, func(r Run) (Run, []Act) { return Cancelled(r, a.Node, cancelled) })
}

// result is an act of a run's on a session, begun and, once what came of it
// is known, to be taken into the run.
type result struct {
	run, node    string
	cancelReopen context.CancelFunc
	// refused is whether the run would not have a start go on, since it could
	// not be saved naming the session or the session was another's, and taken
	// whether the launch named a session another node or launch names.
	refused, taken bool
	// kind is the act's Do, and session the session it is on, as far as it is
	// named.
	kind    string
	session hub.Session
	// then takes what came of the act into the run, nil while it is under way,
	// and again tries the act again, nil unless it is to be.
	then  func(Run) (Run, []Act)
	again func()
}

// names reports whether an open session is the one res is on.
func (res *result) names(s hub.Session) bool {
	return res.session.ID != "" && res.session.ID == s.ID || res.session.Job != "" && res.session.Job == s.Job
}

// starting reports whether a start or reopen is under way, or what came
// of it is not yet kept.
func (e *Engine) starting(run, node string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(e.results)), func(res *result) bool {
		return (res.kind == DoStart || res.cancelReopen != nil) && res.run == run && res.node == node
	})
}

// await records an act of a run's on session as begun, and returns it.
func (e *Engine) await(run, kind string, session hub.Session) *result {
	e.seq++
	res := &result{run: run, kind: kind, session: session}
	e.results[e.seq] = res
	return res
}

// came records what came of an act, and takes it in with every other.
func (e *Engine) came(res *result, then func(Run) (Run, []Act)) {
	res.then = then
	e.land()
}

// land takes into its run what came of each act done, in the order the acts
// were begun, and forgets each once its run is kept with it or is not kept at
// all. Once one cannot be kept, none after it of the same run is taken in
// until the next time. It reports whether any run changed.
func (e *Engine) land() bool {
	if e.landing {
		return false
	}
	e.landing = true
	defer func() { e.landing = false }()
	changed := false
	for progress := true; progress; {
		progress = false
		stuck := map[string]bool{}
		for _, seq := range slices.Sorted(maps.Keys(e.results)) {
			res := e.results[seq]
			if res.then == nil || stuck[res.run] {
				continue
			}
			c, err := e.apply(res.run, res.then)
			if err != nil && !errors.Is(err, ErrNoSuchRun) {
				stuck[res.run] = true
				continue
			}
			delete(e.results, seq)
			changed, progress = changed || c, true
		}
	}
	return changed
}

// How a launch names its session to the run starting it.
const (
	// beforeDispatch is at its checkpoint, before its first prompt goes,
	// where it can be refused for anything.
	beforeDispatch = iota
	// started is once it has started the session, where it is refused a
	// session another run has, or a run that is gone.
	started
	// reported is by the job it reports, where it cannot be refused.
	reported
)

// name has the engine's goroutine record what a launcher has named of the
// session res is starting, beside what it named before, and keep the run
// naming it, the launch naming it as how says. A launch that can be refused
// is refused, with the error, a session another node or launch names; one
// before its dispatch is refused too when the run is gone or cannot be kept
// naming the session, and one that has started it, when the run is gone. One
// that has started it is otherwise taken, the session the run's, kept with
// the run by what came of the start. One reported is kept naming the session
// once the run can be.
func (e *Engine) name(res *result, named hub.Session, how int) error {
	return e.call(func() error {
		if e.taken(res, named) {
			res.taken, res.refused = true, how != reported
			if how != reported {
				return errTaken
			}
			return nil
		}
		res.session.ID, res.session.Job = cmp.Or(named.ID, res.session.ID), cmp.Or(named.Job, res.session.Job)
		launched := func(r Run) (Run, []Act) { return Launched(r, res.node, named.ID, named.Job), nil }
		if how == reported {
			e.came(e.await(res.run, "", named), launched)
			return nil
		}
		if _, err := e.apply(res.run, launched); err != nil && (how == beforeDispatch || errors.Is(err, ErrNoSuchRun)) {
			res.refused = true
			return err
		}
		return nil
	})
}

// errTaken is a launch's naming a session another node names or another
// launch is starting.
var errTaken = errors.New("the session the launcher named is another run's")

// taken reports whether a session a launch for res names is named by another
// node of any run, or by another launch under way.
func (e *Engine) taken(res *result, s hub.Session) bool {
	names := func(id, job string) bool { return s.ID != "" && id == s.ID || s.Job != "" && job == s.Job }
	for _, r := range e.runs {
		for id, n := range r.Nodes {
			if (r.ID != res.run || id != res.node) && names(n.Session, n.Job) {
				return true
			}
		}
	}
	for _, o := range e.results {
		if o != res && o.kind == DoStart && names(o.session.ID, o.session.Job) {
			return true
		}
	}
	return false
}

// beside does work on a goroutine of its own, within actLimit, and has the
// engine's goroutine do what it returns.
func (e *Engine) beside(work func(context.Context) func()) context.CancelFunc {
	ctx, cancel := context.WithTimeout(e.ctx, actLimit)
	e.busy++
	e.workers.Add(1)
	go func() {
		defer e.workers.Done()
		then := work(ctx)
		cancel()
		done := func() {
			if then != nil {
				then()
			}
			if e.busy--; e.busy == 0 {
				for _, c := range e.idle {
					close(c)
				}
				e.idle = nil
			}
		}
		select {
		case e.reqs <- done:
		case <-e.quit:
		}
	}()
	return cancel
}

// trim removes the runs that ended beyond the endedKept that ended last,
// but for one an act of which is under way or not yet kept with it, or a reply
// of which is not yet settled.
func (e *Engine) trim() {
	var over []Run
	for _, r := range e.sorted() {
		if ended(r) {
			over = append(over, r)
		}
	}
	slices.SortStableFunc(over, func(a, b Run) int { return b.EndedAt.Compare(a.EndedAt) })
	for _, r := range over[min(len(over), endedKept):] {
		if slices.ContainsFunc(slices.Collect(maps.Values(e.results)), func(res *result) bool { return res.run == r.ID }) || e.sending(r) {
			continue
		}
		if err := e.p.Store.Delete(kind, r.ID); err != nil {
			slog.Error("removing a run", "run", r.ID, "error", err)
			continue
		}
		delete(e.runs, r.ID)
		delete(e.saved, r.ID)
		delete(e.consent, r.ID)
	}
}

// sending reports whether a reply a run sent is not yet settled.
func (e *Engine) sending(r Run) bool {
	for _, n := range r.Nodes {
		if reply, ok := e.p.Hub.Reply(n.Message.ID); ok && n.Message.ID != "" && unsettledReply(reply) {
			return true
		}
	}
	return false
}

// sorted returns the runs kept, the latest begun first.
func (e *Engine) sorted() []Run {
	out := make([]Run, 0, len(e.runs))
	for _, r := range e.runs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Run) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), strings.Compare(b.ID, a.ID))
	})
	return out
}

// publish has the runs as they now stand read, and heard: the sessions of
// those running and the items they raise.
func (e *Engine) publish() {
	runs := e.sorted()
	var sessions []string
	items := []hub.Item{}
	now, held := time.Now(), map[string]bool{}
	var withheld []string
	holders := map[string]string{}
	for _, r := range runs {
		if r.State == Paused || r.State == Stopped {
			for _, n := range r.Nodes {
				if n.Message.ID != "" {
					withheld = append(withheld, n.Message.ID)
				}
			}
		}
		switch r.State {
		case Running:
			for _, n := range r.Graph.Nodes {
				if s := r.Nodes[n.ID].Session; s != "" {
					sessions, holders[s] = append(sessions, s), r.ID
				}
			}
			for _, h := range r.Held {
				key := r.ID + "/" + h.ID
				held[key] = true
				if _, ok := e.heldAt[key]; !ok {
					e.heldAt[key] = now
				}
				items = append(items, heldItem(r, h, e.heldAt[key]))
			}
		case Finished:
			items = append(items, finishedItem(r))
		}
	}
	for key := range e.heldAt {
		if !held[key] {
			delete(e.heldAt, key)
		}
	}
	e.p.Hub.Withhold(withheld)
	e.p.Hub.Hold(holders)
	e.mu.Lock()
	e.view = runs
	e.mu.Unlock()
	e.p.Hub.SetRuns(sessions, items)
}

func ended(r Run) bool {
	return r.State == Finished || r.State == Stopped
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
