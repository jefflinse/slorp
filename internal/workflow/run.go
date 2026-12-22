package workflow

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
)

// States of a run.
const (
	Running  = "running"
	Paused   = "paused"
	Finished = "finished"
	Stopped  = "stopped"
)

// States of a node in a run.
const (
	Fresh    = "fresh"
	Starting = "starting"
	Sending  = "sending"
	Working  = "working"
	Resting  = "resting"
)

// Kinds of Held.
const (
	HeldLimit   = "limit"
	HeldCeiling = "ceiling"
	HeldPhrase  = "phrase"
	HeldCut     = "cut"
	HeldFailed  = "failed"
	HeldNowhere = "nowhere"
)

// Outcomes of a finished run of a workflow that has an end.
const (
	OutcomeSuccess    = "success"
	OutcomeFailure    = "failure"
	OutcomeIncomplete = "incomplete"
)

// Kinds of Lost.
const (
	LostLimit   = "limit"   // its edge had gone as often as it may, and stops after
	LostDropped = "dropped" // the user dropped what was held
)

// Why a node is stuck, beside how its turn ended: hub's EndInterrupted,
// EndRefused and EndFailed.
const (
	StuckJoined        = "joined"
	StuckNoAnswer      = "no answer"
	StuckWaiting       = "waiting on the user"
	StuckSessionFailed = "session failed"
	StuckClosed        = "session closed"
	// StuckUntold is a stopped run's node whose session Slorp could not tell
	// was still in the run's turn, and so left as it was.
	StuckUntold = "not known to be at work"
)

// Run is one execution of a workflow.
type Run struct {
	Timeline      []RunEvent `json:"timeline,omitempty"`
	TimelineCount int        `json:"timelineCount,omitempty"` // Brief snapshots carry only the event count.
	ID            string     `json:"id"`
	// Graph is the workflow as it stood when the run began, and Handoffs,
	// Phrases and Profiles what it uses of each, as they stood then. Skills
	// are the names of the skills its handoffs and its nodes' instructions
	// name that there were then.
	Graph    kb.Workflow  `json:"graph"`
	Handoffs []kb.Handoff `json:"handoffs"`
	Phrases  []kb.Phrase  `json:"phrases"`
	Profiles []kb.Profile `json:"profiles"`
	Skills   []string     `json:"skills,omitempty"`
	Dir      string       `json:"dir"`
	Effort   string       `json:"effort"`
	Input    string       `json:"input"`
	// State is Running, Paused, Finished or Stopped.
	State string              `json:"state"`
	Nodes map[string]*NodeRun `json:"nodes"`
	// Sent counts, by edge, the times it has gone on its own.
	Sent map[string]int `json:"sent"`
	// Traversed lists the distinct edges that delivered a handoff to a session
	// node, including user-directed deliveries. Edges into ends are in Reached.
	Traversed []string `json:"traversed,omitempty"`
	Held      []Held   `json:"held"`
	// Delivered counts the handoffs the run has sent along its edges, and
	// Ceiling is how many it may send before it asks.
	Delivered int       `json:"delivered"`
	Ceiling   int       `json:"ceiling"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitzero"`
	// Holds counts what the run has held, and names each Held; Queues counts
	// the replies it has queued, and names each.
	Holds  int `json:"holds"`
	Queues int `json:"queues,omitempty"`
	// Reached are the ends the run has come to, in order, and Lost the
	// responses and messages that went nowhere.
	Reached []Reached `json:"reached,omitempty"`
	Lost    []Lost    `json:"lost,omitempty"`
	// Outcome is how a finished run of a workflow that has an end ended, and
	// End the end that says so, empty when it is incomplete.
	Outcome string `json:"outcome,omitempty"`
	End     string `json:"end,omitempty"`
}

// Reached is an end a run came to.
type Reached struct {
	End  string    `json:"end"`            // the end's node
	Node string    `json:"node"`           // the node whose response it is
	Edge string    `json:"edge,omitempty"` // empty when the user sent it there
	Text string    `json:"text"`           // the result
	At   time.Time `json:"at"`
}

// Lost is a response or message of a run that went nowhere.
type Lost struct {
	Kind string `json:"kind"`
	Node string `json:"node"`
	Edge string `json:"edge,omitempty"`
}

// NodeRun is where one node of a run stands.
type NodeRun struct {
	Visit int `json:"visit,omitempty"`
	// State is Fresh, Starting, Sending, Working or Resting.
	State string `json:"state"`
	// Session is the id of the node's session once it is known, and Job what
	// the session runs as while its agent has not listed it.
	Session string `json:"session,omitempty"`
	Job     string `json:"job,omitempty"`
	// Name, Dir and Branch are its session's, as last seen.
	Name   string `json:"name,omitempty"`
	Dir    string `json:"dir,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Entered counts the messages that have reached its session.
	Entered int `json:"entered"`
	// ReviewPass identifies the current or most recent pass in this review cycle.
	// ReviewFeedback carries the findings or named blocker for its next pass.
	ReviewPass     int    `json:"reviewPass,omitempty"`
	ReviewFeedback string `json:"reviewFeedback,omitempty"`
	// Waiting are the messages that have come for it and not yet gone to it,
	// the first to come first.
	Waiting []Arrival `json:"waiting,omitempty"`
	// Message is the last that went to it.
	Message Message `json:"message,omitzero"`
	// Turn is the end of the turn Message began once it is seen, until the
	// node goes on; Reading is whether the whole of its response is awaited.
	Turn    *Turn `json:"turn,omitempty"`
	Reading bool  `json:"reading,omitempty"`
	// Stuck is why it cannot go on without the user, empty when it can, and
	// Latest whether Use Latest Response is offered on it.
	Stuck  string `json:"stuck,omitempty"`
	Latest bool   `json:"latest,omitempty"`
	// MayHaveBegun is whether a reply the run could not take back when it was
	// paused may have begun a turn.
	MayHaveBegun bool `json:"mayHaveBegun,omitempty"`
	// Returned is when the start of its session returned, zero until it has.
	Returned time.Time `json:"returned,omitzero"`
	// Bound is whether the node's session was open before the run and was
	// given to it, and not started by it, and Agent is that session's agent,
	// by which the node is judged in place of its profile's.
	Bound bool   `json:"bound,omitempty"`
	Agent string `json:"agent,omitempty"`
}

// Binding is an open session a run is begun from as one of its nodes, as the
// hub has it.
type Binding struct {
	Node, Session, Agent string
	// Job is what the session runs as, empty where it runs as nothing of
	// Slorp's.
	Job string
	// Name, Dir and Branch are what the session is called, the directory it
	// works in and the branch it is on.
	Name, Dir, Branch string
	// Prompt is what it was last told, and Response what it last said, the end
	// of it alone where only that is kept.
	Prompt, Response string
}

// Arrival is a message that has come for a node, along an edge or, as the
// run's first message, along none.
type Arrival struct {
	Source int    `json:"source,omitempty"`
	Edge   string `json:"edge,omitempty"`
	Text   string `json:"text"`
	// Asked are the phrases, by ID, that the handoff that made it asks for,
	// and Skills the names of the run's skills it names.
	Asked  []string `json:"asked,omitempty"`
	Skills []string `json:"skills,omitempty"`
}

// Message is what went to a node's session: the first message it was started
// with, or a reply.
type Message struct {
	Parents []int `json:"parents,omitempty"`
	// ID is the reply's own, or the one the run gave a first message.
	ID     string   `json:"id"`
	Text   string   `json:"text"`
	Asked  []string `json:"asked,omitempty"`
	Skills []string `json:"skills,omitempty"`
	// Via are the edges it came along, none for the run's first message.
	Via []string `json:"via,omitempty"`
	// SentAt is when it went, and ReachedAt when it was seen to have reached
	// the session, zero until it has.
	SentAt    time.Time `json:"sentAt"`
	ReachedAt time.Time `json:"reachedAt,omitzero"`
}

// Turn is what one of a node's turns came to, from which the handoffs out of
// the node are filled in.
type Turn struct {
	Visit    int      `json:"visit,omitempty"`
	Response string   `json:"response"`
	Prompt   string   `json:"prompt"`
	Session  string   `json:"session"`
	Dir      string   `json:"dir"`
	Branch   string   `json:"branch"`
	Asked    []string `json:"asked,omitempty"`
	// Cut is why the whole response could not be read, empty when it was.
	Cut string `json:"cut,omitempty"`
}

// Held is something a run will not do until the user says.
type Held struct {
	Visit   int    `json:"visit,omitempty"`
	Parents []int  `json:"parents,omitempty"`
	ID      string `json:"id"`
	// Kind is why: HeldLimit, HeldCeiling, HeldPhrase, HeldCut, HeldFailed or
	// HeldNowhere.
	Kind string `json:"kind"`
	// Node is the node whose turn it comes from, or for HeldFailed the node
	// the message was going to.
	Node string `json:"node"`
	Edge string `json:"edge,omitempty"`
	// Text is the message that would go, as rendered, Asked the phrases it
	// asks for, and Skills the skills it was rendered naming, which it goes
	// on naming whatever text is sent in its place.
	Text   string   `json:"text,omitempty"`
	Asked  []string `json:"asked,omitempty"`
	Skills []string `json:"skills,omitempty"`
	Why    string   `json:"why,omitempty"`
	// Via are the edges a HeldFailed message came along.
	Via []string `json:"via,omitempty"`
	// Own is whether its edge was within its limit, so that sending it counts
	// as the edge going on its own.
	Own bool `json:"own,omitempty"`
	// Turn is the turn a HeldPhrase asks which phrase it ended with, or a
	// HeldNowhere where to send.
	Turn *Turn `json:"turn,omitempty"`
}

// Begin returns a run, by that ID, of w in dir under effort with input,
// begun at now. It keeps its own copy of the graph and of exactly the
// handoffs, phrases, profiles and skills the graph uses, and has the run's
// first message wait for the entry node: the opening handoff filled in for
// the entry's agent, or input as written.
func Begin(id string, w kb.Workflow, k kb.Knowledge, dir, effort, input string, now time.Time) Run {
	r := begin(id, w, k, dir, effort, input, now)
	first := Arrival{Text: input}
	if h, ok := r.handoff(w.Opening); ok {
		vars := map[string]string{"input": input, "prompt": input, "directory": dir}
		first = Arrival{Text: Fill(h.Text, vars, r.Phrases, r.agent(w.Entry), r.Skills), Asked: r.asked(h.Text), Skills: r.named(nil, h.Text)}
	}
	if n := r.Nodes[w.Entry]; n != nil && !r.end(w.Entry) {
		n.Waiting = []Arrival{first}
	}
	return r
}

// BeginFrom returns a run as Begin does, begun from an open session as the
// node b names in place of a first message to the entry, which is sent
// nothing. The node rests, bound to the session, and the session's latest
// response is taken as the response of the node's turn and handed on as any
// turn's is, once read whole where it may be only the end of it. Of the
// phrases the node's edges wait on, the node is taken to have been asked for
// each. A node that is an end or not of w leaves the run begun with nothing to
// do.
func BeginFrom(id string, w kb.Workflow, k kb.Knowledge, dir, effort, input string, b Binding, now time.Time) (Run, []Act) {
	r := begin(id, w, k, dir, effort, input, now)
	n := r.Nodes[b.Node]
	if n == nil || r.end(b.Node) {
		return r, nil
	}
	n.State, n.Bound, n.Agent = Resting, true, b.Agent
	n.Session, n.Job, n.Name, n.Dir, n.Branch = b.Session, b.Job, b.Name, b.Dir, b.Branch
	if r.node(b.Node).ReviewPasses > 0 {
		n.ReviewPass = 1
	}
	r.startVisit(b.Node, Message{Text: b.Prompt}, "bound", now)
	t := Turn{Response: b.Response, Prompt: b.Prompt, Session: b.Name, Dir: b.Dir, Branch: b.Branch, Asked: r.waitedOn(b.Node)}
	if hub.MayBeCut(b.Response) {
		n.Turn, n.Reading = &t, true
		return r, []Act{{Do: DoRead, Node: b.Node, Session: b.Session}}
	}
	r.carry(b.Node, t, now)
	return r, r.advance(now)
}

// begin returns a run with every node fresh and nothing sent.
func begin(id string, w kb.Workflow, k kb.Knowledge, dir, effort, input string, now time.Time) Run {
	w.Lanes = slices.Clone(w.Lanes)
	w.Nodes, w.Edges = slices.Clone(w.Nodes), slices.Clone(w.Edges)
	r := Run{
		Timeline: []RunEvent{{At: now, Kind: "started"}},
		ID:       id, Graph: w, Dir: dir, Effort: effort, Input: input, State: Running,
		Handoffs: []kb.Handoff{}, Phrases: []kb.Phrase{}, Profiles: []kb.Profile{},
		Nodes: map[string]*NodeRun{}, Sent: map[string]int{}, Held: []Held{},
		Ceiling: cmp.Or(w.Ceiling, kb.DefaultCeiling), StartedAt: now,
	}
	for _, h := range k.Handoffs {
		if h.ID != "" && (h.ID == w.Opening || slices.ContainsFunc(w.Edges, func(e kb.Edge) bool { return e.Handoff == h.ID })) {
			r.Handoffs = append(r.Handoffs, h)
		}
	}
	for _, p := range k.Phrases {
		named := func(h kb.Handoff) bool { return slices.Contains(kb.PhraseNames(h.Text), p.Name) }
		if slices.ContainsFunc(w.Edges, func(e kb.Edge) bool { return e.When == p.ID }) || slices.ContainsFunc(r.Handoffs, named) {
			r.Phrases = append(r.Phrases, p)
		}
	}
	for _, s := range k.Skills {
		named := func(text string) bool { return slices.Contains(kb.SkillNames(text), s.Name) }
		if slices.ContainsFunc(r.Handoffs, func(h kb.Handoff) bool { return named(h.Text) }) || slices.ContainsFunc(w.Nodes, func(n kb.Node) bool { return named(n.Instructions) }) {
			r.Skills = append(r.Skills, s.Name)
		}
	}
	for _, p := range k.Profiles {
		if slices.ContainsFunc(w.Nodes, func(n kb.Node) bool { return w.ProfileFor(n) == p.ID }) {
			r.Profiles = append(r.Profiles, p.ForWorkflow())
		}
	}
	for _, n := range w.Nodes {
		r.Nodes[n.ID] = &NodeRun{State: Fresh}
	}
	return r
}

// clone returns r with nodes, counts and holds of its own.
func (r Run) clone() Run {
	nodes := make(map[string]*NodeRun, len(r.Nodes))
	for id, n := range r.Nodes {
		c := *n
		c.Waiting = slices.Clone(n.Waiting)
		if n.Turn != nil {
			t := *n.Turn
			c.Turn = &t
		}
		nodes[id] = &c
	}
	r.Nodes, r.Sent, r.Held = nodes, maps.Clone(r.Sent), slices.Clone(r.Held)
	// Timeline events are immutable. A transition can append without changing the previous run.
	r.Timeline = slices.Clip(r.Timeline)
	r.Traversed = slices.Clone(r.Traversed)
	r.Reached, r.Lost = slices.Clone(r.Reached), slices.Clone(r.Lost)
	if r.Sent == nil {
		r.Sent = map[string]int{}
	}
	return r
}

func (r *Run) node(id string) kb.Node {
	if i := slices.IndexFunc(r.Graph.Nodes, func(n kb.Node) bool { return n.ID == id }); i >= 0 {
		return r.Graph.Nodes[i]
	}
	return kb.Node{ID: id}
}

// end reports whether the node by that ID is an end.
func (r *Run) end(id string) bool {
	return r.node(id).End != ""
}

// hasEnd reports whether the run's workflow has an end.
func (r *Run) hasEnd() bool {
	return slices.ContainsFunc(r.Graph.Nodes, func(n kb.Node) bool { return n.End != "" })
}

func (r *Run) edge(id string) kb.Edge {
	if i := slices.IndexFunc(r.Graph.Edges, func(e kb.Edge) bool { return e.ID == id }); i >= 0 {
		return r.Graph.Edges[i]
	}
	return kb.Edge{ID: id}
}

func (r *Run) handoff(id string) (kb.Handoff, bool) {
	i := slices.IndexFunc(r.Handoffs, func(h kb.Handoff) bool { return h.ID == id })
	if i < 0 {
		return kb.Handoff{}, false
	}
	return r.Handoffs[i], true
}

func (r *Run) profile(node string) kb.Profile {
	id := r.Graph.ProfileFor(r.node(node))
	if i := slices.IndexFunc(r.Profiles, func(p kb.Profile) bool { return p.ID == id }); i >= 0 {
		return r.Profiles[i]
	}
	return kb.Profile{}
}

// name is what a node's session is called: the workflow's name and the node's
// label, cut to nameLimit runes.
func (r *Run) name(node string) string {
	n := r.node(node)
	name := []rune(r.Graph.Name + " · " + cmp.Or(r.Graph.Lane(n.Lane).Name, n.Label, n.ID))
	return strings.TrimSpace(string(name[:min(len(name), nameLimit)]))
}

// asked returns the IDs of the run's phrases that text asks for.
func (r *Run) asked(text string) []string {
	var ids []string
	for _, p := range Asked(text, r.Phrases) {
		ids = append(ids, p.ID)
	}
	return ids
}

// named returns names with each of the run's skills text names that names
// lacks added, in the order named, as a list of its own.
func (r *Run) named(names []string, text string) []string {
	out := slices.Clone(names)
	for _, name := range kb.SkillNames(text) {
		if slices.Contains(r.Skills, name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// waitedOn returns the IDs of the run's phrases that the edges out of a node
// wait on, each once, in the order of the edges.
func (r *Run) waitedOn(node string) []string {
	var ids []string
	for _, e := range r.Graph.Edges {
		if e.From == node && e.When != "" && !slices.Contains(ids, e.When) {
			ids = append(ids, e.When)
		}
	}
	return ids
}

// phrases returns the run's phrases with those IDs.
func (r *Run) phrases(ids []string) []kb.Phrase {
	var out []kb.Phrase
	for _, p := range r.Phrases {
		if slices.Contains(ids, p.ID) {
			out = append(out, p)
		}
	}
	return out
}
