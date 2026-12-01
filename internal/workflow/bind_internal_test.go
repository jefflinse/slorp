package workflow

import (
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

func TestASessionIsAtWorkWhenItsEndsSaySo(t *testing.T) {
	now := time.Now()
	ended := []hub.Ended{{Turn: "t1", At: now}}
	for _, tt := range []struct {
		name string
		s    hub.Session
		ends []hub.Ended
		want bool
	}{
		{"idle", hub.Session{Status: hub.Idle, PromptAt: now.Add(time.Second)}, nil, false},
		{"done", hub.Session{Status: hub.Done}, nil, false},
		{"working, its last end after its last prompt", hub.Session{Status: hub.Working, PromptAt: now.Add(-time.Second)}, ended, false},
		{"working, its last end at its last prompt", hub.Session{Status: hub.Working, PromptAt: now}, ended, false},
		{"working, prompted since its last end", hub.Session{Status: hub.Working, PromptAt: now.Add(time.Second)}, ended, true},
		{"working, with no end", hub.Session{Status: hub.Working, PromptAt: now}, nil, true},
		{"working, when it was prompted unknown", hub.Session{Status: hub.Working}, ended, true},
		{"working, an earlier end after its prompt", hub.Session{Status: hub.Working, PromptAt: now.Add(time.Second)},
			[]hub.Ended{{Turn: "t0", At: now.Add(2 * time.Second)}, {Turn: "t1", At: now}}, true},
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
}
