package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/store"
	"github.com/jefflinse/slorp/internal/testdb"
)

func TestASessionIsAtWorkWhenItsEndsSaySo(t *testing.T) {
	now := time.Now()
	ended := []hub.Ended{{Turn: "t1", At: now}}
	// bg is a Claude Code session in the background, which reads working
	// between turns too.
	bg := func(s hub.Session) hub.Session { s.Agent, s.Kind = "claude", "background"; return s }
	closed := []hub.Ended{{Turn: "t1", Prompt: "review one", At: now.Add(time.Minute)}}
	for _, tt := range []struct {
		name string
		s    hub.Session
		ends []hub.Ended
		want bool
	}{
		{"idle", bg(hub.Session{Status: hub.Idle, PromptAt: now.Add(time.Second)}), nil, false},
		{"done", bg(hub.Session{Status: hub.Done}), nil, false},
		{"working, its last end after its last prompt", bg(hub.Session{Status: hub.Working, PromptAt: now.Add(-time.Second)}), ended, false},
		{"working, its last end at its last prompt", bg(hub.Session{Status: hub.Working, PromptAt: now}), ended, false},
		{"working, prompted since its last end", bg(hub.Session{Status: hub.Working, PromptAt: now.Add(time.Second)}), ended, true},
		{"working, with no end", bg(hub.Session{Status: hub.Working, PromptAt: now}), nil, true},
		{"working, when it was prompted unknown", bg(hub.Session{Status: hub.Working}), ended, true},
		{"working, an earlier end after its prompt", bg(hub.Session{Status: hub.Working, PromptAt: now.Add(time.Second)}),
			[]hub.Ended{{Turn: "t0", At: now.Add(2 * time.Second)}, {Turn: "t1", At: now}}, true},
		{"OpenCode, working, its last end after its last prompt", hub.Session{Agent: "opencode", Status: hub.Working, PromptAt: now.Add(-time.Second)}, ended, true},
		{"Codex, working, its last end after its last prompt", hub.Session{Agent: "codex", Status: hub.Working, PromptAt: now.Add(-time.Second)}, ended, true},
		{"Claude Code in a terminal, working, its last end after its last prompt", hub.Session{Agent: "claude", Kind: "interactive", Status: hub.Working, PromptAt: now.Add(-time.Second)}, ended, true},
		{"working, the turn it last began closed", bg(hub.Session{Status: hub.Working, LastPrompt: "review one", PromptAt: now, TurnAt: now, Turn: "t1", ClosedTurn: "t1", ClosedTurnAt: now}), closed, false},
		{"working, the turn it last began closed, its prompt read again later", bg(hub.Session{Status: hub.Working, LastPrompt: "review one", PromptAt: now.Add(time.Second), TurnAt: now, Turn: "t1", ClosedTurn: "t1", ClosedTurnAt: now}), closed, false},
		{"working, a newer prompt shown before the end of the turn before it was heard", bg(hub.Session{Status: hub.Working, LastPrompt: "review two", PromptAt: now.Add(time.Second), TurnAt: now, Turn: "t1", ClosedTurn: "t1", ClosedTurnAt: now}), closed, true},
		{"working, a later turn begun before the end of the one before it was heard", bg(hub.Session{Status: hub.Working, LastPrompt: "review one", PromptAt: now, TurnAt: now.Add(time.Second), Turn: "t2", ClosedTurn: "t1"}), closed, true},
	} {
		if got := atWork(tt.s, tt.ends); got != tt.want {
			t.Errorf("%s: = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestASessionIsInARunByItsIDOrWhileItIsStartingByItsJob(t *testing.T) {
	run := func(state string, n NodeRun) Run {
		return Run{State: state, Nodes: map[string]*NodeRun{"a": {State: Resting, Session: "other"}, "b": &n}}
	}
	s := hub.Session{ID: "s1", Job: "j1"}
	for _, tt := range []struct {
		name string
		r    Run
		want bool
	}{
		{"by its id", run(Running, NodeRun{State: Resting, Session: "s1"}), true},
		{"by its job, its id not yet known", run(Running, NodeRun{State: Starting, Job: "j1"}), true},
		{"by its job, another id known", run(Running, NodeRun{State: Working, Session: "s2", Job: "j1"}), false},
		{"in a run that is paused", run(Paused, NodeRun{State: Resting, Session: "s1"}), false},
		{"in a run that stopped", run(Stopped, NodeRun{State: Resting, Session: "s1"}), false},
		{"in no node", run(Running, NodeRun{State: Fresh}), false},
	} {
		e := &Engine{runs: map[string]Run{"r1": tt.r}}
		if got := e.inRun(s); got != tt.want {
			t.Errorf("%s: = %v, want %v", tt.name, got, tt.want)
		}
	}
	if (&Engine{runs: map[string]Run{"r1": run(Running, NodeRun{State: Fresh})}}).inRun(hub.Session{ID: "s1"}) {
		t.Error("a session with no job is in a run by a node with none")
	}
	for _, l := range []hub.Session{{ID: "s1"}, {Job: "j1"}} {
		e := &Engine{runs: map[string]Run{"r1": run(Stopped, NodeRun{State: Starting})}, results: map[int]*result{1: {run: "r1", kind: DoStart, session: l}}}
		if !e.inRun(s) {
			t.Errorf("a session its launcher named as %+v is not in a run", l)
		}
	}
	if (&Engine{results: map[int]*result{1: {run: "r1", kind: DoStart}}}).inRun(hub.Session{ID: "s9"}) {
		t.Error("a session with no job is in a run by a launch that named nothing")
	}
}

func TestEveryPausedOrStoppedRunLetsGoOfASessionGivenToAnother(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	e, err := Open(Parts{Hub: hub.New(k, st), Knowledge: k, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	had := map[string]NodeRun{
		Paused: {State: Working, Session: "s1"}, Stopped: {State: Starting, Job: "j1"},
		Finished: {State: Resting, Session: "s1"}, Running: {State: Resting, Session: "s1"},
	}
	for state, n := range had {
		if _, err := e.keep(Run{ID: state, State: state, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}}, Nodes: map[string]*NodeRun{"a": &n}}); err != nil {
			t.Fatal(err)
		}
	}
	gone := map[string]NodeRun{}
	for _, r := range e.letGo(Binding{Session: "s1", Job: "j1"}) {
		gone[r.ID] = *r.Nodes["a"]
	}
	if want := (map[string]NodeRun{Paused: {State: Resting}, Stopped: {State: Fresh}}); !reflect.DeepEqual(gone, want) {
		t.Errorf("the runs that let go are %+v, want %+v", gone, want)
	}
	for state, n := range had {
		if got := *e.runs[state].Nodes["a"]; !reflect.DeepEqual(got, n) {
			t.Errorf("before it is kept, the run that is %s has its node %+v, want %+v", state, got, n)
		}
	}
}

func TestAStartUnderWayKeepsItsRunFromBeingTrimmedAndIsRefusedWithoutIt(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	e, err := Open(Parts{Hub: hub.New(k, st), Knowledge: k, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	keep := func(id, state string, ended time.Time) {
		t.Helper()
		r := Run{ID: id, State: state, StartedAt: ended, EndedAt: ended, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}}, Nodes: map[string]*NodeRun{"a": {State: Starting}}}
		if _, err := e.keep(r); err != nil {
			t.Fatal(err)
		}
	}
	keep("held", Stopped, at)
	res := e.await("held", DoStart, hub.Session{})
	res.node = "a"
	for i := range endedKept {
		keep(fmt.Sprintf("r%d", i), Finished, at.Add(time.Duration(i+1)*time.Second))
	}
	e.trim()
	if _, ok := e.runs["held"]; !ok {
		t.Fatal("the run whose start is under way was trimmed")
	}
	delete(e.runs, "held")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	if err := e.name(res, hub.Session{ID: "s1"}, beforeDispatch); err == nil {
		t.Error("a launch whose run is gone was let go on")
	}
}

// quiet is a hub that tells the engine of no change.
type quiet struct{ *hub.Hub }

func (quiet) Subscribe() (<-chan struct{}, func()) { return make(chan struct{}), func() {} }

// quietDeadline runs an engine over a stopped run whose start returned with
// its session never listed, due to be given up on soon after it begins, does
// during as the engine's first request, and reports whether the run's node
// was given up on with nothing else happening.
func quietDeadline(t *testing.T, during func(due time.Time)) bool {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	e, err := Open(Parts{Hub: quiet{h}, Knowledge: k, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	returned := time.Now().Add(-unlisted + time.Second)
	r := Run{ID: "r1", State: Stopped, StartedAt: returned, EndedAt: returned, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}},
		Nodes: map[string]*NodeRun{"a": {State: Starting, Job: "j1", Returned: returned, Message: Message{ID: "m1", SentAt: returned}}}}
	if _, err := e.keep(r); err != nil {
		t.Fatal(err)
	}
	e.publish()
	ticks, unsubscribe := h.Subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	if during != nil {
		if err := e.call(func() error {
			if e.runs["r1"].Nodes["a"].State != Starting {
				t.Error("the deadline passed before the request began")
			}
			during(returned.Add(unlisted))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	stop := time.After(10 * time.Second)
	for {
		if got, _ := e.Get("r1"); got.Nodes["a"].State == Resting {
			return true
		}
		select {
		case <-ticks:
		case <-stop:
			return false
		}
	}
}

func TestAQuietEngineWakesForAStoppedRunsDeadline(t *testing.T) {
	if !quietDeadline(t, nil) {
		t.Error("the stopped run's start was not given up on with nothing else happening")
	}
}

func TestAQuietEngineMissesNoDeadlineThatPassesWhileItDoesARequest(t *testing.T) {
	if !quietDeadline(t, func(due time.Time) { time.Sleep(time.Until(due) + 50*time.Millisecond) }) {
		t.Error("the stopped run's start was not given up on once a request outlasted its deadline")
	}
}

// slowStore keeps runs in a store, taking until after a time to keep the run
// by an id the first time it is kept.
type slowStore struct {
	*store.Store
	id    string
	until time.Time
	once  sync.Once
}

func (s *slowStore) PutAll(docs ...store.Doc) error {
	if slices.ContainsFunc(docs, func(d store.Doc) bool { return d.ID == s.id }) {
		s.once.Do(func() { time.Sleep(time.Until(s.until)) })
	}
	return s.Store.PutAll(docs...)
}

func TestAQuietEngineMissesNoDeadlineThatPassesWhileItDoesAPass(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	h := hub.New(k, st)
	now := time.Now()
	soon, past := now.Add(-unlisted+time.Second), now.Add(-unlisted-time.Minute)
	slow := &slowStore{Store: st, until: soon.Add(unlisted + 50*time.Millisecond)}
	e, err := Open(Parts{Hub: quiet{h}, Knowledge: k, Store: slow})
	if err != nil {
		t.Fatal(err)
	}
	starting := func(id string, returned time.Time, begun time.Time) {
		t.Helper()
		r := Run{ID: id, State: Stopped, StartedAt: begun, EndedAt: begun, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}},
			Nodes: map[string]*NodeRun{"a": {State: Starting, Job: "j-" + id, Returned: returned, Message: Message{ID: "m-" + id, SentAt: returned}}}}
		if _, err := e.keep(r); err != nil {
			t.Fatal(err)
		}
	}
	starting("rA", soon, now)
	starting("rB", past, now.Add(-time.Hour))
	e.publish()
	slow.id = "rB"
	ticks, unsubscribe := h.Subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	stop := time.After(10 * time.Second)
	for {
		if got, _ := e.Get("rA"); got.Nodes["a"].State == Resting {
			return
		}
		select {
		case <-ticks:
		case <-stop:
			got, _ := e.Get("rB")
			t.Fatalf("run A's start was not given up on, its deadline passing while the engine kept run B, which is %s", got.Nodes["a"].State)
		}
	}
}

func TestADueTimeAPassHasSeenIsNotDueAgain(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	e, err := Open(Parts{Hub: quiet{hub.New(k, st)}, Knowledge: k, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-unlisted - time.Minute)
	r := Run{ID: "r1", State: Stopped, StartedAt: past, EndedAt: past, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a"}}},
		Nodes: map[string]*NodeRun{"a": {State: Starting, Job: "j1", Returned: past, Message: Message{ID: "m1", SentAt: past}}}}
	if _, err := e.keep(r); err != nil {
		t.Fatal(err)
	}
	e.await("r1", DoStart, hub.Session{}).node = "a"
	if at := e.next(); at.IsZero() || at.After(time.Now()) {
		t.Fatalf("before any pass, the engine is next due at %v, want at once", at)
	}
	e.pass()
	if got := e.runs["r1"].Nodes["a"].State; got != Starting {
		t.Fatalf("the node whose start is under way is %s, want it still starting", got)
	}
	if at := e.next(); !at.IsZero() {
		t.Errorf("once a pass has seen its due time, the engine is next due at %v, want never, so that it does not pass again and again", at)
	}
}
