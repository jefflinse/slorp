package kb

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Limits on what a workflow may hold, and what it is given when it says none.
const (
	WorkflowNodes  = 24
	WorkflowEdges  = 64
	EdgeLimit      = 20
	CeilingLimit   = 500
	DefaultCeiling = 50
)

// What becomes of an edge after its limit.
const (
	ThenAsk  = "ask"
	ThenStop = "stop"
)

// Kinds of end.
const (
	EndSuccess = "success"
	EndFailure = "failure"
)

// Workflow is a graph of sessions to start and the handoffs between them.
type Workflow struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	Lanes []Lane `json:"lanes,omitempty"`
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	// Entry is the node a run's input goes to, and Opening the handoff it is
	// wrapped in, empty for the input as written.
	Entry   string `json:"entry"`
	Opening string `json:"opening"`
	// Ceiling is how many handoffs a run may send before it asks, zero for
	// DefaultCeiling.
	Ceiling int `json:"ceiling"`
}

// Lane owns one session for all its steps in a run.
type Lane struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Profile string `json:"profile"`
}

// Node is a step in a session lane, a standalone session, or an end.
type Node struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Profile      string `json:"profile"` // standalone sessions
	Lane         string `json:"lane,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	// ReviewPasses is zero for an ordinary step, two for review and verification,
	// or three to allow a final pass on a named blocker. ReviewEscalation is
	// the outgoing edge that replaces the changes route when review is exhausted.
	ReviewPasses     int    `json:"reviewPasses,omitempty"`
	ReviewEscalation string `json:"reviewEscalation,omitempty"`
	// Gather has the node wait for all that is on its way to it and take it
	// as one message.
	Gather bool `json:"gather"`
	// X and Y are where its card sits on the canvas.
	X int `json:"x"`
	Y int `json:"y"`
	// End is EndSuccess or EndFailure for an end, which has no session, and
	// empty for a node that has one.
	End string `json:"end,omitempty"`
}

// Edge is a handoff from one node to another, and when it goes.
type Edge struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Handoff string `json:"handoff"`
	// When is the phrase the response must end with, empty for always.
	When string `json:"when"`
	// Limit is how many times it goes on its own, and Then what becomes of
	// it after: ThenAsk or ThenStop.
	Limit int    `json:"limit"`
	Then  string `json:"then"`
}

// AddWorkflow keeps a new workflow and returns its ID. Only its shape is
// checked, so a workflow that cannot yet run is kept; see Check.
func (s *Store) AddWorkflow(w Workflow) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.ID = ""
	err := s.update(func(f *file) error {
		var err error
		if w, err = f.checkedWorkflow(w); err != nil {
			return err
		}
		f.Seq++
		w.ID = "w" + strconv.Itoa(f.Seq)
		f.Knowledge.Workflows = append(f.Knowledge.Workflows, w)
		return nil
	})
	if err != nil {
		return "", err
	}
	return w.ID, nil
}

// ReplaceWorkflow keeps w in place of the workflow with that ID, as
// AddWorkflow would keep it.
func (s *Store) ReplaceWorkflow(id string, w Workflow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *file) error {
		i := slices.IndexFunc(f.Knowledge.Workflows, func(o Workflow) bool { return o.ID == id })
		if i < 0 {
			return errors.New("no such workflow")
		}
		w.ID = id
		w, err := f.checkedWorkflow(w)
		if err != nil {
			return err
		}
		f.Knowledge.Workflows[i] = w
		return nil
	})
}

// RemoveWorkflow deletes a workflow.
func (s *Store) RemoveWorkflow(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *file) error {
		kept, found := without(f.Knowledge.Workflows, func(w Workflow) bool { return w.ID == id })
		if !found {
			return errors.New("no such workflow")
		}
		f.Knowledge.Workflows = kept
		return nil
	})
}

// clone returns w with lists of its own, empty rather than nil.
func (w Workflow) clone() Workflow {
	w.Lanes = slices.Clone(w.Lanes)
	w.Nodes = append([]Node{}, w.Nodes...)
	w.Edges = append([]Edge{}, w.Edges...)
	return w
}

// Lane returns the session lane by ID, or its zero value for a standalone node.
func (w Workflow) Lane(id string) Lane {
	for _, lane := range w.Lanes {
		if lane.ID == id {
			return lane
		}
	}
	return Lane{}
}

// ProfileFor is the profile that starts the session for this step.
func (w Workflow) ProfileFor(n Node) string {
	if n.Lane != "" {
		return w.Lane(n.Lane).Profile
	}
	return n.Profile
}

// usedBy returns an error naming the first workflow for which uses is true.
func (f *file) usedBy(what string, uses func(Workflow) bool) error {
	if i := slices.IndexFunc(f.Knowledge.Workflows, uses); i >= 0 {
		return errors.New("the workflow " + strconv.Quote(f.Knowledge.Workflows[i].Name) + " uses that " + what)
	}
	return nil
}

// checkedWorkflow returns w as it is kept, or why it cannot be.
func (f *file) checkedWorkflow(w Workflow) (Workflow, error) {
	w = w.clone()
	w.Name, w.About = strings.TrimSpace(w.Name), strings.TrimSpace(w.About)
	for i, lane := range w.Lanes {
		if lane.ID == "" || slices.ContainsFunc(w.Lanes[:i], func(other Lane) bool { return other.ID == lane.ID }) {
			return w, errors.New("session lanes need distinct IDs")
		}
		w.Lanes[i].Name = strings.TrimSpace(lane.Name)
		if w.Lanes[i].Name == "" {
			return w, errors.New("a session lane needs a name")
		}
		if !slices.ContainsFunc(w.Nodes, func(n Node) bool { return n.Lane == lane.ID && n.End == "" }) {
			return w, errors.New("a session lane needs a step")
		}
	}
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if n.Lane != "" {
			if n.End != "" || w.Lane(n.Lane).ID == "" {
				return w, errors.New("a step must belong to an existing session lane")
			}
			n.Profile = ""
		}
		n.Instructions = strings.TrimSpace(n.Instructions)
		w.Nodes[i].Label = strings.TrimSpace(w.Nodes[i].Label)
		if w.Nodes[i].End != "" {
			w.Nodes[i].Profile, w.Nodes[i].Gather = "", false
		}
	}
	for i := range w.Edges {
		if w.Edges[i].Then == "" {
			w.Edges[i].Then = ThenAsk
		}
	}
	hasNode := func(id string) bool { return slices.ContainsFunc(w.Nodes, func(n Node) bool { return n.ID == id }) }
	isEnd := func(id string) bool {
		return slices.ContainsFunc(w.Nodes, func(n Node) bool { return n.ID == id && n.End != "" })
	}
	switch {
	case w.Name == "":
		return w, errors.New("a workflow needs a name")
	case slices.ContainsFunc(f.Knowledge.Workflows, func(o Workflow) bool { return o.ID != w.ID && strings.EqualFold(o.Name, w.Name) }):
		return w, errors.New("a workflow already has that name")
	case len(w.Nodes) > WorkflowNodes:
		return w, fmt.Errorf("a workflow has at most %d nodes", WorkflowNodes)
	case len(w.Edges) > WorkflowEdges:
		return w, fmt.Errorf("a workflow has at most %d edges", WorkflowEdges)
	case w.Ceiling < 0 || w.Ceiling > CeilingLimit:
		return w, fmt.Errorf("a workflow's ceiling is from 0 to %d", CeilingLimit)
	}
	for i, n := range w.Nodes {
		switch {
		case n.ReviewPasses != 0 && n.ReviewPasses != 2 && n.ReviewPasses != 3:
			return w, errors.New("a review step allows two passes or two plus a blocker pass")
		case n.End != "" && n.ReviewPasses != 0 || n.ReviewPasses == 0 && n.ReviewEscalation != "":
			return w, errors.New("only a review step can have a review budget or escalation")
		case n.ID == "":
			return w, errors.New("a workflow's node needs an id")
		case slices.ContainsFunc(w.Nodes[:i], func(o Node) bool { return o.ID == n.ID }):
			return w, errors.New("a workflow has two nodes with the same id")
		case n.End != "" && n.End != EndSuccess && n.End != EndFailure:
			return w, errors.New("a workflow's end is a success or a failure")
		}
	}
	for i, e := range w.Edges {
		switch {
		case e.ID == "":
			return w, errors.New("a workflow's edge needs an id")
		case slices.ContainsFunc(w.Edges[:i], func(o Edge) bool { return o.ID == e.ID }):
			return w, errors.New("a workflow has two edges with the same id")
		case !hasNode(e.From):
			return w, errors.New("a workflow's edge starts at a node the workflow does not have")
		case isEnd(e.From):
			return w, errors.New("a workflow's edge starts at an end")
		case !hasNode(e.To):
			return w, errors.New("a workflow's edge ends at a node the workflow does not have")
		case e.Limit < 0 || e.Limit > EdgeLimit:
			return w, fmt.Errorf("a workflow's edge goes on its own from 0 to %d times", EdgeLimit)
		case e.Then != ThenAsk && e.Then != ThenStop:
			return w, errors.New("a workflow's edge asks or stops after its limit")
		}
	}
	return w, nil
}
