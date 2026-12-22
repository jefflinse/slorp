package workflow

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
)

const (
	// startLimit is how long a session's first message may be, in bytes.
	startLimit = 200_000
	// unlisted is how long after its message is sent a stopped run waits for
	// its node's session to be listed before taking it to be gone.
	unlisted = time.Minute
	// nameLimit is how long a session's name may be, in runes.
	nameLimit = 80
)

// What an Act does.
const (
	DoStart  = "start"
	DoQueue  = "queue"
	DoRead   = "read"
	DoCancel = "cancel"
	DoStop   = "stop"
)

// Seen is what is read of one node's session at a moment.
type Seen struct {
	// Listed is whether the session is listed, and Session the ID it is
	// listed under.
	Listed  bool
	Session string
	// Name, Dir and Branch are what the session is called, the directory it
	// works in and the branch it is on.
	Name, Dir, Branch string
	// Prompt is what it was last told, at Prompted, zero when not known, and
	// Turned when it last began a turn, told or not, zero when not known;
	// Untold is whether that turn's start told nothing of what began it, and
	// Agent the agent it is a session of.
	Prompt           string
	Prompted, Turned time.Time
	Untold           bool
	Agent            string
	// Waiting, Failed and Closed are whether it waits on the user, has
	// failed, or has closed, and Idle whether it is known to be in no turn.
	Waiting, Failed, Closed, Idle bool
	// Reply is the state of the reply queued for the node, and Reason why it
	// was dropped.
	Reply  hub.ReplyState
	Reason string
	// Ends are how its last turns ended, with their text, and Heard when Slorp
	// has heard every end of its turns since, zero when it cannot say.
	Ends  []hub.Ended
	Heard time.Time
	// Launching is whether a start of the node's session is under way, or
	// what came of it is not yet kept; nothing else is then seen of it. Taken
	// is whether the session a node knows only by its job is listed as one
	// another node has.
	Launching, Taken bool
}

// Act is something a run needs done outside it. A start's result comes back
// through Started or StartFailed, a queue's through Queued or QueueFailed, a
// read's through Read or ReadFailed, and a cancel's through Cancelled.
type Act struct {
	// Do is DoStart, DoQueue, DoRead, DoCancel or DoStop.
	Do      string
	Node    string
	Session string
	// Profile, Name and Message are a start's: the profile its session
	// starts from, what the session is called, and the ID of its first
	// message, Text. Text is a queued reply's too.
	Profile kb.Profile
	Name    string
	Text    string
	Message string
	// Reply is the reply a cancel takes back.
	Reply string
	// Job and Agent are a stop's: what the session runs as, as the run keeps
	// it, and the agent it is of.
	Job, Agent string
}

// Step returns the run as it stands at now once what is seen of its nodes'
// sessions, by node, is taken in, and what is to be done. A run that is not
// running does nothing, except that a stopped run settles each node still in
// a turn or on its way into one, as halt says. The run returned holds the
// change each act goes with, so Step given it and the same seen returns no
// acts.
func Step(r Run, seen map[string]Seen, now time.Time) (Run, []Act) {
	if r.State != Running && r.State != Stopped {
		return r, nil
	}
	r = r.clone()
	var acts []Act
	for _, node := range r.Graph.Nodes {
		acts = append(acts, r.see(node.ID, seen[node.ID], now)...)
	}
	return r, append(acts, r.advance(now)...)
}

// Started returns the run once a node's session has begun at now, under id
// or, while its agent has not listed it, as job. In a run stopped meanwhile
// the node is then settled through Step.
func Started(r Run, node, id, job string, now time.Time) (Run, []Act) {
	if n := r.Nodes[node]; n == nil || n.State != Starting {
		return r, nil
	}
	if id == "" && job == "" {
		return StartFailed(r, node, "The session started and cannot be found.", now), nil
	}
	r = r.clone()
	n := r.Nodes[node]
	n.Session, n.Job, n.Returned = id, cmp.Or(job, n.Job), now
	if id == "" {
		return r, nil
	}
	return r, r.begun(node, now)
}

// StartedUnknown returns the run once a node's session has begun at now as
// Started has it, but with whether its first message reached it not known,
// which the node keeps whether its session is listed yet or not.
func StartedUnknown(r Run, node, id, job string, now time.Time) (Run, []Act) {
	if n := r.Nodes[node]; n == nil || n.State != Starting {
		return r, nil
	}
	r, acts := Started(r, node, id, job, now)
	if n := r.Nodes[node]; n.State != Fresh {
		r = r.clone()
		r.Nodes[node].MayHaveBegun = true
	}
	return r, acts
}

// Launched returns the run once the launcher of a node's session, still
// starting, has named it by id or job, each kept beside what was named
// before.
func Launched(r Run, node, id, job string) Run {
	if n := r.Nodes[node]; n == nil || n.State != Starting {
		return r
	}
	r = r.clone()
	n := r.Nodes[node]
	n.Session, n.Job = cmp.Or(id, n.Session), cmp.Or(job, n.Job)
	return r
}

// StartFailed returns the run once a node's session could not be started for
// why: the node is fresh again, naming no session, and in a running run its
// message is held as failed.
func StartFailed(r Run, node, why string, now time.Time) Run {
	if n := r.Nodes[node]; n == nil || n.State != Starting {
		return r
	}
	r = r.clone()
	r.unstart(node, why, now)
	return r
}

// unstart has a node whose session could not be started for why fresh
// again, naming no session and keeping nothing of that start, and in a
// running run its message held as failed.
func (r *Run) unstart(node, why string, now time.Time) {
	n := r.Nodes[node]
	n.State, n.Session, n.Job, n.MayHaveBegun, n.Returned = Fresh, "", "", false, time.Time{}
	if r.State == Running {
		r.fail(node, n.Message, why, now)
	}
}

// Queued returns the run once a node's reply is queued under id, the id the
// run gave it. A run that is no longer running takes it back.
func Queued(r Run, node, id string) (Run, []Act) {
	if n := r.Nodes[node]; n == nil || n.State != Sending || n.Message.ID != id || r.State == Running {
		return r, nil
	}
	return r, []Act{{Do: DoCancel, Node: node, Reply: id}}
}

// QueueFailed returns the run once a node's reply could not be queued for
// why: the node rests again, and in a running run its message is held as
// failed.
func QueueFailed(r Run, node, why string, now time.Time) Run {
	if n := r.Nodes[node]; n == nil || n.State != Sending {
		return r
	}
	r = r.clone()
	n := r.Nodes[node]
	n.State = Resting
	if r.State == Running {
		r.fail(node, n.Message, why, now)
	}
	return r
}

// Read returns the run once the whole of a node's cut response has been read,
// and handed on.
func Read(r Run, node, whole string, now time.Time) (Run, []Act) {
	return r.read(node, now, func(t *Turn) { t.Response = whole })
}

// ReadFailed returns the run once the whole of a node's cut response could not
// be read for why: each handoff that would go out of the node is held as cut,
// filled in from what there is.
func ReadFailed(r Run, node, why string, now time.Time) (Run, []Act) {
	return r.read(node, now, func(t *Turn) { t.Cut = cmp.Or(why, "The whole response could not be read.") })
}

func (r Run) read(node string, now time.Time, got func(*Turn)) (Run, []Act) {
	if n := r.Nodes[node]; r.State != Running || n == nil || !n.Reading {
		return r, nil
	}
	r = r.clone()
	t := *r.Nodes[node].Turn
	got(&t)
	r.carry(node, t, now)
	return r, r.advance(now)
}

// Cancelled returns a paused or stopped run once the reply queued for a node
// was taken back, and the node rests, or could not be: in a paused run the
// node is taken to be working, its turn perhaps begun, and in a stopped run it
// is left sending for what is seen of the reply to settle, through Step.
func Cancelled(r Run, node string, cancelled bool) (Run, []Act) {
	if n := r.Nodes[node]; (r.State != Paused && r.State != Stopped) || n == nil || n.State != Sending {
		return r, nil
	}
	r = r.clone()
	n := r.Nodes[node]
	switch {
	case cancelled:
		n.State, n.Stuck = Resting, ""
	case r.State == Paused:
		n.State, n.MayHaveBegun = Working, true
	}
	return r, nil
}

// Send sends what is held by that ID with text as its message: a handoff along
// its edge, which counts toward the run's ceiling, or a message that failed,
// to its node again, naming the skills and asking for the phrases the held
// message did whatever text says. Sending what the ceiling held raises the
// ceiling by the workflow's own again, and sending a cut response held on an
// edge into an end reaches the end with text.
func Send(r Run, id, text string, now time.Time) (Run, []Act, error) {
	h, err := r.held(id)
	text = strings.TrimSpace(text)
	switch {
	case err != nil:
		return r, nil, err
	case h.Kind == HeldPhrase:
		return r, nil, errors.New("a held phrase is answered by choosing one")
	case h.Kind == HeldNowhere:
		return r, nil, errors.New("a response with nowhere to go is answered by routing it")
	case text == "":
		return r, nil, errors.New("there is nothing to send")
	}
	r = r.unheld(id)
	r.heldEvent(h, "continued", h.Edge, "", "", now)
	switch h.Kind {
	case HeldFailed:
		return r, append(r.deliver(h.Node, Message{Text: text, Asked: h.Asked, Skills: h.Skills, Via: h.Via, Parents: h.Parents}, now), r.advance(now)...), nil
	case HeldCeiling:
		r.Ceiling += cmp.Or(r.Graph.Ceiling, kb.DefaultCeiling)
	}
	if e := r.edge(h.Edge); r.end(e.To) {
		r.reach(e.To, h.Node, e.ID, text, h.Visit, now)
		return r, r.advance(now), nil
	}
	if h.Own {
		r.Sent[h.Edge]++
	}
	r.send(r.edge(h.Edge).To, Arrival{Edge: h.Edge, Source: h.Visit, Text: text, Asked: h.Asked, Skills: h.Skills}, now)
	return r, r.advance(now), nil
}

// Drop lets go of what is held by that ID, which is lost. Dropping the last
// thing a run waits on finishes it.
func Drop(r Run, id string, now time.Time) (Run, []Act, error) {
	h, err := r.held(id)
	if err != nil {
		return r, nil, err
	}
	r = r.unheld(id)
	r.heldEvent(h, "dropped", h.Edge, "", "", now)
	r.Lost = append(r.Lost, Lost{Kind: LostDropped, Node: h.Node, Edge: h.Edge})
	return r, r.advance(now), nil
}

// Route answers a response held with nowhere to go with exactly one of an edge
// out of its node or an end of the workflow. Along an edge the response is
// filled in through the edge's handoff and goes to the edge's node, counting
// toward the handoffs the run has sent but not toward the edge's limit, or
// reaches the edge's end; an end is reached with the response as written.
func Route(r Run, id, edge, end string, now time.Time) (Run, []Act, error) {
	h, err := r.held(id)
	e := r.edge(edge)
	switch {
	case err != nil:
		return r, nil, err
	case h.Kind != HeldNowhere:
		return r, nil, errors.New("only a response with nowhere to go is routed")
	case (edge == "") == (end == ""):
		return r, nil, errors.New("a response is routed along an edge or to an end, one or the other")
	case edge != "" && e.From != h.Node:
		return r, nil, errors.New("that edge is not out of the node")
	case end != "" && !r.end(end):
		return r, nil, errors.New("that node is not an end")
	}
	r = r.unheld(id)
	r.heldEvent(h, "routed", edge, end, "", now)
	switch {
	case end != "":
		r.reach(end, h.Node, "", strings.TrimSpace(h.Turn.Response), h.Visit, now)
	case r.end(e.To):
		r.reach(e.To, h.Node, e.ID, r.over(e, *h.Turn).Text, h.Visit, now)
	default:
		r.send(e.To, r.over(e, *h.Turn), now)
	}
	return r, r.advance(now), nil
}

// Choose answers a held phrase: the response is taken to end with the phrase
// by that ID, which must be one it was asked for, or with none when phrase is
// empty, and is handed on as that says.
func Choose(r Run, id, phrase string, now time.Time) (Run, []Act, error) {
	h, err := r.held(id)
	switch {
	case err != nil:
		return r, nil, err
	case h.Kind != HeldPhrase:
		return r, nil, errors.New("only a held phrase is answered by choosing one")
	case phrase != "" && !slices.Contains(h.Turn.Asked, phrase):
		return r, nil, errors.New("that phrase was not asked for")
	}
	r = r.unheld(id)
	r.heldEvent(h, "chosen", "", "", phrase, now)
	r.hand(h.Node, *h.Turn, phrase, now)
	return r, r.advance(now), nil
}

// UseLatest takes text as the response of the turn a node's message began, and
// hands it on. It is refused where the node's Latest does not offer it.
func UseLatest(r Run, node, text string, now time.Time) (Run, []Act, error) {
	n := r.Nodes[node]
	switch {
	case r.State != Running:
		return r, nil, errors.New("the run is not running")
	case n == nil || n.State != Working || !n.Latest:
		return r, nil, errors.New("Use Latest Response is not offered on that node")
	case strings.TrimSpace(text) == "":
		return r, nil, errors.New("there is no response to use")
	}
	r = r.clone()
	n = r.Nodes[node]
	t := Turn{Prompt: n.Message.Text, Session: n.Name, Dir: n.Dir, Branch: n.Branch, Asked: n.Message.Asked}
	if n.Turn != nil {
		t = *n.Turn
	}
	r.record(RunEvent{Kind: "latest", At: now, Node: node, Visit: n.Visit})
	t.Response, t.Cut = text, ""
	r.carry(node, t, now)
	return r, r.advance(now), nil
}

// Stop returns a running or paused run stopped at now, with what it held
// dropped. Each reply a running run has queued is cancelled (a paused run's
// were when it paused), and each node in a turn or whose turn may have begun
// is settled as halt says of what is seen of it, by node. Nodes still on their
// way into a turn are settled through Step.
func Stop(r Run, seen map[string]Seen, now time.Time) (Run, []Act) {
	was := r.State
	if was != Running && was != Paused {
		return r, nil
	}
	r = r.clone()
	r.State, r.EndedAt, r.Held = Stopped, now, []Held{}
	var acts []Act
	for _, node := range r.Graph.Nodes {
		switch n := r.Nodes[node.ID]; {
		case n.State == Working || n.State == Sending && n.Message.ID == "" && n.MayHaveBegun:
			acts = append(acts, r.halt(node.ID, seen[node.ID], now)...)
		case n.State == Sending && n.Message.ID != "" && was == Running:
			acts = append(acts, Act{Do: DoCancel, Node: node.ID, Reply: n.Message.ID})
		}
	}
	return r, acts
}

// halt settles at now a stopped run's node in a turn, or whose turn may have
// begun, as s sees its session, and returns the stop for the session, by the
// job the node keeps, where it is to be stopped. It is stopped only when the
// node's message is known to have reached it, was sent once Slorp was hearing
// every end of its turns, no end naming the message has been heard, nothing
// else has been told the session since, and the session is listed and not
// seen idle; the node then rests. A node whose
// turn has ended, as the turn it keeps or an end heard says, or whose session
// is idle, rests and is not stopped; one
// whose session is not listed waits for it until unlisted after its message
// was sent, and then rests stuck as StuckClosed; and one Slorp cannot tell is
// in the run's turn rests, stuck as StuckUntold, its session left as it is.
func (r *Run) halt(id string, s Seen, now time.Time) []Act {
	n := r.Nodes[id]
	_, ended := ownEnd(s.Ends, n.Message.ID)
	var acts []Act
	switch {
	case ended || n.Turn != nil || s.Listed && s.Idle:
		n.Stuck = ""
	case !s.Listed && now.Sub(n.Message.SentAt) < unlisted:
		return nil
	case !s.Listed:
		n.Stuck = StuckClosed
	case n.MayHaveBegun || n.State != Working || s.Heard.IsZero() || n.Message.SentAt.Before(s.Heard) || toldOther(s, n.Message):
		n.Stuck = StuckUntold
	default:
		n.Stuck = ""
		acts = []Act{{Do: DoStop, Node: id, Session: n.Session, Job: n.Job, Agent: r.agent(id)}}
	}
	n.State, n.Latest, n.MayHaveBegun, n.Reading = Resting, false, false, false
	return acts
}

// Due returns when a stopped run's node waiting for its session to be listed
// stops waiting, the earliest of them, as settle and halt say; zero when no
// node waits so.
func (r Run) Due() time.Time {
	var at time.Time
	if r.State != Stopped {
		return at
	}
	for _, n := range r.Nodes {
		var d time.Time
		switch n.State {
		case Starting:
			d = cmp.Or(n.Returned, n.Message.SentAt).Add(unlisted)
		case Working:
			d = n.Message.SentAt.Add(unlisted)
		default:
			continue
		}
		if at.IsZero() || d.Before(at) {
			at = d
		}
	}
	return at
}

// toldOther reports whether a session was told something since m was sent
// that is not m, or began a turn since m was sent telling nothing of what
// began it, so that the turn it is in is not the one m began. What it was
// told is m only when it is one of the forms hub.PromptsAs gives of m for
// the session's agent, the space round each aside.
func toldOther(s Seen, m Message) bool {
	if s.Untold && s.Turned.After(m.SentAt) {
		return true
	}
	told := strings.TrimSpace(s.Prompt)
	same := told != "" && slices.ContainsFunc(hub.PromptsAs(s.Agent, m.Text), func(p string) bool { return strings.TrimSpace(p) == told })
	return s.Prompted.After(m.SentAt) && !same
}

// LetGo returns the run once the session by that id, or by that job where a
// node knows no id, has been given to another run: each node that has it
// knows it no more, rests, or is fresh if it was starting it, and nothing the
// run does from then on reaches the session.
func LetGo(r Run, session, job string) Run {
	r = r.clone()
	for _, n := range r.Nodes {
		if session == "" || !(n.Session == session || n.Session == "" && job != "" && n.Job == job) {
			continue
		}
		n.Session, n.Job, n.MayHaveBegun = "", "", false
		switch n.State {
		case Starting:
			n.State = Fresh
		case Sending, Working:
			n.State = Resting
		}
	}
	return r
}

// Pause returns a running run paused, as at a restart, and a cancel for each
// reply it has queued. A node whose reply has no ID yet may have begun a turn.
func Pause(r Run) (Run, []Act) {
	if r.State != Running {
		return r, nil
	}
	r = r.clone()
	r.State = Paused
	var acts []Act
	for _, node := range r.Graph.Nodes {
		switch n := r.Nodes[node.ID]; {
		case n.State != Sending:
		case n.Message.ID == "":
			n.MayHaveBegun = true
		default:
			acts = append(acts, Act{Do: DoCancel, Node: node.ID, Reply: n.Message.ID})
		}
	}
	return r, acts
}

// see takes in what is seen of a node's session at now.
func (r *Run) see(id string, s Seen, now time.Time) []Act {
	n := r.Nodes[id]
	if n == nil || n.State == Fresh || s.Launching {
		return nil
	}
	if s.Taken {
		if n.State == Starting {
			r.unstart(id, "The session its launcher named is another run's.", now)
		}
		return nil
	}
	if s.Listed && s.Session != "" {
		n.Session, n.Name, n.Dir, n.Branch = s.Session, s.Name, s.Dir, s.Branch
	}
	var acts []Act
	if n.State == Starting && s.Listed && n.Session != "" {
		acts = r.begun(id, now)
	}
	if r.State == Stopped {
		return r.settle(id, s, now)
	}
	if r.State != Running {
		return acts
	}
	if n.State == Sending && n.Message.ID != "" {
		if _, ok := ownEnd(s.Ends, n.Message.ID); ok || s.Reply == hub.Delivered {
			r.begun(id, now)
		} else if s.Reply == hub.Dropped {
			n.State, n.Stuck = Resting, ""
			r.fail(id, n.Message, cmp.Or(s.Reason, "The reply was dropped."), now)
		}
	}
	switch n.State {
	case Sending:
		n.Stuck = ""
		if s.Closed || s.Failed {
			n.Stuck = condition(s)
		}
	case Working:
		acts = append(acts, r.watch(id, s, now)...)
	}
	return acts
}

// settle settles a stopped run's node on its way into a turn or in one: a
// start whose session is not listed unlisted after it returned leaves it
// resting, stuck as StuckUntold; a reply seen to have reached its session, or
// to have begun a turn that has ended, has its node in that turn; one
// dropped, or whose session closed, leaves it resting; and a node in a turn
// is settled as halt says.
func (r *Run) settle(id string, s Seen, now time.Time) []Act {
	n := r.Nodes[id]
	if n.State == Starting && !s.Listed && now.Sub(cmp.Or(n.Returned, n.Message.SentAt)) >= unlisted {
		n.State, n.Stuck = Resting, StuckUntold
	}
	if n.State == Sending && n.Message.ID != "" {
		_, ended := ownEnd(s.Ends, n.Message.ID)
		switch {
		case ended || s.Reply == hub.Delivered:
			r.begun(id, n.Message.SentAt)
		case s.Reply == hub.Dropped || s.Closed:
			n.State = Resting
		}
	}
	if n.State == Working {
		return r.halt(id, s, now)
	}
	return nil
}

// begun has a node's message reach its session at now.
func (r *Run) begun(id string, now time.Time) []Act {
	n := r.Nodes[id]
	n.State, n.Message.ReachedAt = Working, now
	n.Entered++
	return nil
}

// watch looks for the end of the turn a working node's message began, and
// for what keeps the node from going on.
func (r *Run) watch(id string, s Seen, now time.Time) []Act {
	n := r.Nodes[id]
	var acts []Act
	if e, ok := ownEnd(s.Ends, n.Message.ID); ok && n.Turn == nil {
		t := Turn{Response: e.Answer, Prompt: e.Prompt, Session: n.Name, Dir: n.Dir, Branch: n.Branch, Asked: n.Message.Asked}
		switch why := stuck(e); {
		case why != "":
			r.record(RunEvent{At: now, Kind: "interrupted", Node: id, Visit: n.Visit, Session: n.Session, Text: t.Response, Reason: why})
			n.Turn, n.Stuck = &t, why
		case cut(e.Answer):
			n.Turn, n.Reading = &t, true
			acts = []Act{{Do: DoRead, Node: id, Session: n.Session}}
		default:
			r.carry(id, t, now)
			return nil
		}
	}
	if n.Turn == nil {
		n.Stuck = condition(s)
	}
	n.Latest = n.Stuck != "" || slices.ContainsFunc(s.Ends, func(e hub.Ended) bool {
		return !slices.Contains(e.Replies, n.Message.ID) && e.At.After(n.Message.ReachedAt)
	})
	return acts
}

// ownEnd returns the latest of ends whose turn took the message with that ID.
func ownEnd(ends []hub.Ended, id string) (hub.Ended, bool) {
	for i := len(ends) - 1; i >= 0 && id != ""; i-- {
		if slices.Contains(ends[i].Replies, id) {
			return ends[i], true
		}
	}
	return hub.Ended{}, false
}

// stuck returns why a turn of the run's own cannot be handed on, empty when it
// can.
func stuck(e hub.Ended) string {
	switch {
	case e.Outcome != hub.EndAnswered:
		return cmp.Or(e.Outcome, hub.EndFailed)
	case e.Joined:
		return StuckJoined
	case strings.TrimSpace(e.Answer) == "":
		return StuckNoAnswer
	}
	return ""
}

// condition returns why a session keeps its node from going on, empty when
// nothing does.
func condition(s Seen) string {
	switch {
	case s.Closed:
		return StuckClosed
	case s.Failed:
		return StuckSessionFailed
	case s.Waiting:
		return StuckWaiting
	}
	return ""
}

// cut reports whether an answer is the tail of a longer one, as hub.Tail cuts it.
func cut(answer string) bool {
	return strings.HasPrefix(answer, "…") && utf8.RuneCountInString(answer) == hub.ReplyLimit+1
}

// carry takes t as the response of a node's turn and hands it on, as the phrase
// it ends with says, or holds it for the user to say which phrase it was.
func (r *Run) carry(id string, t Turn, now time.Time) {
	n := r.Nodes[id]
	n.State, n.Turn, n.Reading, n.Stuck, n.Latest, n.MayHaveBegun = Resting, nil, false, "", false, false
	t.Visit = n.Visit
	asked := r.phrases(t.Asked)
	p, ok := Ending(t.Response, asked)
	r.record(RunEvent{Kind: "response", At: now, Visit: n.Visit, Node: id, Session: n.Session, Text: t.Response, Phrase: p.ID, Reason: t.Cut})
	if len(asked) > 0 && !ok {
		r.hold(Held{Kind: HeldPhrase, Node: id, Visit: t.Visit, Turn: &t}, now)
		return
	}
	r.hand(id, t, p.ID, now)
}

// hand sends t on along each edge out of a node that goes with phrase, holds
// it where the edge's limit, the run's ceiling or a cut response says, or
// loses it where the edge stops after its limit; along an edge into an end it
// reaches the end at now. A turn no edge goes with, in a workflow that has an
// end, is held as having nowhere to go.
func (r *Run) hand(id string, t Turn, phrase string, now time.Time) {
	step := r.node(id)
	escalate := r.reviewDecision(step, t, phrase)
	went := false
	for _, e := range r.Graph.Edges {
		if e.From != id || (e.When != "" && e.When != phrase) {
			continue
		}
		if step.ReviewPasses > 0 && (e.ID == step.ReviewEscalation) != escalate {
			continue
		}
		went = true
		a := r.over(e, t)
		if r.end(e.To) {
			if t.Cut != "" {
				r.hold(Held{Kind: HeldCut, Node: id, Visit: t.Visit, Edge: e.ID, Text: a.Text, Asked: a.Asked, Skills: a.Skills, Why: t.Cut}, now)
			} else {
				r.reach(e.To, id, e.ID, a.Text, t.Visit, now)
			}
			continue
		}
		own := r.Sent[e.ID] < e.Limit
		held := Held{Node: id, Visit: t.Visit, Edge: e.ID, Text: a.Text, Asked: a.Asked, Skills: a.Skills, Own: own}
		switch {
		case !own && e.Then == kb.ThenStop:
			r.heldEvent(held, "limit", e.ID, "", "", now)
			r.Lost = append(r.Lost, Lost{Kind: LostLimit, Node: id, Edge: e.ID})
		case t.Cut != "":
			held.Kind, held.Why = HeldCut, t.Cut
			r.hold(held, now)
		case !own:
			held.Kind = HeldLimit
			r.hold(held, now)
		case r.Delivered >= r.Ceiling:
			held.Kind = HeldCeiling
			r.hold(held, now)
		default:
			r.Sent[e.ID]++
			r.send(e.To, a, now)
		}
	}
	if !went && r.hasEnd() {
		r.hold(Held{Kind: HeldNowhere, Node: id, Visit: t.Visit, Turn: &t}, now)
	}
}

// over returns what goes along an edge after t: the response filled in
// through the edge's handoff for the agent of the edge's node, or as written
// where the edge has none. Into an end, a skill the handoff names is left as
// written.
func (r *Run) over(e kb.Edge, t Turn) Arrival {
	if e.Handoff == "" {
		return Arrival{Source: t.Visit, Edge: e.ID, Text: strings.TrimSpace(t.Response)}
	}
	h, _ := r.handoff(e.Handoff)
	vars := map[string]string{
		"response": t.Response, "prompt": t.Prompt, "session": t.Session,
		"directory": cmp.Or(t.Dir, r.Dir), "branch": t.Branch, "input": r.Input,
	}
	if r.end(e.To) {
		return Arrival{Source: t.Visit, Edge: e.ID, Text: strings.TrimSpace(Fill(h.Text, vars, r.Phrases, "", nil)), Asked: r.asked(h.Text)}
	}
	text := Fill(h.Text, vars, r.Phrases, r.agent(e.To), r.Skills)
	return Arrival{Source: t.Visit, Edge: e.ID, Text: strings.TrimSpace(text), Asked: r.asked(h.Text), Skills: r.named(nil, h.Text)}
}

// reach has the run come at now to an end with text, from a node's response
// along an edge or, sent there by the user, along none.
func (r *Run) reach(end, node, edge, text string, visit int, now time.Time) {
	r.record(RunEvent{At: now, Kind: "reached", Visit: visit, Node: node, Edge: edge, End: end})
	r.Reached = append(r.Reached, Reached{End: end, Node: node, Edge: edge, Text: text, At: now})
}

// send has a handoff arrive for a node.
func (r *Run) send(to string, a Arrival, now time.Time) {
	r.record(RunEvent{Kind: "handoff", At: now, Edge: a.Edge, Visit: a.Source, Node: to})
	r.Delivered++
	if !slices.Contains(r.Traversed, a.Edge) {
		r.Traversed = append(r.Traversed, a.Edge)
	}
	n := r.Nodes[to]
	n.Waiting = append(n.Waiting, a)
}

func (r *Run) hold(h Held, now time.Time) {
	r.record(RunEvent{At: now, Kind: "held", Node: h.Node, Visit: h.Visit, Edge: h.Edge, Reason: h.Kind, Text: h.Why})
	r.Holds++
	h.ID = "h" + strconv.Itoa(r.Holds)
	r.Held = append(r.Held, h)
}

func (r *Run) fail(node string, m Message, why string, now time.Time) {
	r.hold(Held{Kind: HeldFailed, Node: node, Text: m.Text, Asked: m.Asked, Skills: m.Skills, Via: m.Via, Parents: m.Parents, Visit: r.Nodes[node].Visit, Why: why}, now)
}

// held returns what a running run holds by that ID.
func (r Run) held(id string) (Held, error) {
	if r.State != Running {
		return Held{}, errors.New("the run is not running")
	}
	i := slices.IndexFunc(r.Held, func(h Held) bool { return h.ID == id })
	if i < 0 {
		return Held{}, errors.New("the run holds nothing by that id")
	}
	return r.Held[i], nil
}

// unheld returns r without what it holds by that ID.
func (r Run) unheld(id string) Run {
	r = r.clone()
	r.Held = slices.DeleteFunc(r.Held, func(h Held) bool { return h.ID == id })
	return r
}

// advance delivers each message that can go now, and finishes a run that has
// nothing left to do.
func (r *Run) advance(now time.Time) []Act {
	if r.State != Running {
		return nil
	}
	var acts []Act
	for _, node := range r.Graph.Nodes {
		n := r.Nodes[node.ID]
		if (n.State != Fresh && n.State != Resting) || len(n.Waiting) == 0 || r.failed(node.ID) || r.laneOccupied(node) {
			continue
		}
		if node.ReviewPasses > 0 && slices.ContainsFunc(r.Held, func(h Held) bool {
			return h.Node == node.ID && (h.Kind == HeldPhrase || h.Kind == HeldNowhere)
		}) {
			continue
		}
		arrivals := n.Waiting[:1]
		a := arrivals[0]
		switch {
		case !node.Gather:
			n.Waiting = n.Waiting[1:]
		case r.settled(node.ID):
			arrivals = n.Waiting
			a, n.Waiting = r.gathered(arrivals), nil
		default:
			continue
		}
		if node.ReviewPasses > 0 {
			var told string
			a.Text, told = r.reviewPrompt(node, a.Text)
			a.Skills = r.named(a.Skills, told)
			// Make the configured verdicts available even on the entry step or
			// when the submission handoff does not name them.
			for _, phrase := range r.waitedOn(node.ID) {
				if !slices.Contains(a.Asked, phrase) {
					a.Asked = append(a.Asked, phrase)
				}
			}
		} else if node.Instructions != "" {
			a.Text = r.instructions(node) + "\n\n" + a.Text
			a.Skills = r.named(a.Skills, node.Instructions)
		}
		var parents []int
		for _, arrival := range arrivals {
			if arrival.Source != 0 && !slices.Contains(parents, arrival.Source) {
				parents = append(parents, arrival.Source)
			}
		}
		acts = append(acts, r.deliver(node.ID, Message{Text: a.Text, Asked: a.Asked, Skills: a.Skills, Via: via(arrivals), Parents: parents}, now)...)
	}
	if r.finished() {
		r.State, r.EndedAt = Finished, now
		r.Outcome, r.End = r.outcome()
	}
	return acts
}

// outcome returns how a finished run ended and the end that says so: a
// failure at the last failure end it reached, else a success at the last
// success end, else incomplete at none; and nothing for a workflow with no
// end.
func (r *Run) outcome() (string, string) {
	if !r.hasEnd() {
		return "", ""
	}
	for _, o := range []struct{ kind, outcome string }{{kb.EndFailure, OutcomeFailure}, {kb.EndSuccess, OutcomeSuccess}} {
		for i := len(r.Reached) - 1; i >= 0; i-- {
			if end := r.Reached[i].End; r.node(end).End == o.kind {
				return o.outcome, end
			}
		}
	}
	return OutcomeIncomplete, ""
}

// A lane handles one turn at a time. A failed delivery reserves the lane
// until the user retries or drops it, just as it does a standalone node.
func (r *Run) laneOccupied(step kb.Node) bool {
	if step.Lane == "" {
		return false
	}
	return slices.ContainsFunc(r.Graph.Nodes, func(other kb.Node) bool {
		return other.ID != step.ID && other.Lane == step.Lane && (r.Nodes[other.ID].busy() || r.failed(other.ID))
	})
}

// Move the session identity to the step receiving the next turn. Keeping a
// single owner lets stop, resume, session links and hub holds use the same
// ownership rules as standalone nodes. Each step keeps its own messages.
func (r *Run) enterLane(step kb.Node, n *NodeRun) {
	if step.Lane == "" || n.Session != "" {
		return
	}
	for _, other := range r.Graph.Nodes {
		prev := r.Nodes[other.ID]
		if other.Lane != step.Lane || prev.Session == "" {
			continue
		}
		n.Session, n.Job, n.Bound, n.Agent = prev.Session, prev.Job, prev.Bound, prev.Agent
		n.Name, n.Dir, n.Branch = prev.Name, prev.Dir, prev.Branch
		prev.Session, prev.Job, prev.Bound, prev.Agent = "", "", false, ""
		n.State = Resting
		return
	}
}

// deliver sends a message to a node that is fresh or resting: it starts the
// node's session with it, or queues it as a reply. A message the session
// cannot take, by the rules of the node's agent, is held as failed. A message
// to Claude Code's that begins with the Mention of a skill it names is begun
// with "Use " so that it is not taken as a command.
func (r *Run) deliver(id string, m Message, now time.Time) []Act {
	n := r.Nodes[id]
	r.enterLane(r.node(id), n)
	agent := r.agent(id)
	m.Text, m.SentAt = strings.TrimSpace(m.Text), now
	if agent == kb.EngineClaude && slices.ContainsFunc(m.Skills, func(s string) bool { return strings.HasPrefix(m.Text, Mention(agent, s)) }) {
		m.Text = "Use " + m.Text
	}
	r.startVisit(id, m, "turn", now)
	text := m.Text
	switch {
	case agent == kb.EngineClaude && strings.HasPrefix(text, "/"):
		r.fail(id, m, `Claude Code takes a message that begins with "/" as a command.`, now)
		return nil
	case n.State == Fresh && len(text) > startLimit:
		r.fail(id, m, "A session's first message is at most 200,000 bytes.", now)
		return nil
	}
	n.Message = m
	if n.State == Resting {
		r.Queues++
		n.State, n.Message.ID = Sending, r.reply(r.Queues)
		return []Act{{Do: DoQueue, Node: id, Session: n.Session, Text: text, Reply: n.Message.ID}}
	}
	n.State, n.Message.ID = Starting, r.first(id, n.Entered+1)
	return []Act{{Do: DoStart, Node: id, Profile: r.profile(id), Name: r.name(id), Text: text, Message: n.Message.ID}}
}

// agent is the agent a node's session is of, or will be of once a message
// is delivered to it: that of its bound session or, while it has no session,
// of the bound session it would take from its lane; else its profile's.
func (r *Run) agent(node string) string {
	n, step := r.Nodes[node], r.node(node)
	if n != nil && n.Session == "" && step.Lane != "" {
		for _, other := range r.Graph.Nodes {
			if prev := r.Nodes[other.ID]; other.Lane == step.Lane && prev.Session != "" {
				n = prev
				break
			}
		}
	}
	if n != nil && n.Bound {
		return n.Agent
	}
	return kb.AgentOf(r.profile(node).Engine)
}

// instructions returns a node's instructions with each of the run's skills
// they name filled in for the node's agent, and nothing else filled in.
func (r *Run) instructions(step kb.Node) string {
	return Fill(step.Instructions, nil, nil, r.agent(step.ID), r.Skills)
}

// first is the id of the nth message that starts a session for a node: the
// same each time it is asked, and of letters and digits alone, since an agent
// may keep it where a path or a name is kept.
func (r *Run) first(node string, n int) string {
	sum := sha256.Sum256([]byte(r.ID + "\x00" + node + "\x00" + strconv.Itoa(n)))
	return "m" + hex.EncodeToString(sum[:8])
}

// reply is the id of the nth reply the run queues, of letters and digits
// alone and the run's own.
func (r *Run) reply(n int) string {
	sum := sha256.Sum256([]byte("reply\x00" + r.ID + "\x00" + strconv.Itoa(n)))
	return "q" + hex.EncodeToString(sum[:8])
}

// failed reports whether a message for a node is held as failed.
func (r *Run) failed(node string) bool {
	return slices.ContainsFunc(r.Held, func(h Held) bool { return h.Kind == HeldFailed && h.Node == node })
}

// settled reports whether nothing that can reach a gathering node is still
// under way: no other node from which the graph leads to it is busy, has
// messages waiting, or has something held.
func (r *Run) settled(g string) bool {
	for id := range r.upstream(g) {
		n := r.Nodes[id]
		if id != g && (n.busy() || len(n.Waiting) > 0 || slices.ContainsFunc(r.Held, func(h Held) bool { return h.Node == id })) {
			return false
		}
	}
	return true
}

// upstream returns the nodes from which the graph leads to a node.
func (r *Run) upstream(id string) map[string]bool {
	up := map[string]bool{}
	for todo := []string{id}; len(todo) > 0; {
		to := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, e := range r.Graph.Edges {
			if e.To == to && !up[e.From] {
				up[e.From] = true
				todo = append(todo, e.From)
			}
		}
	}
	return up
}

// via returns the edges messages came along, each once, in the order they came.
func via(came []Arrival) []string {
	var edges []string
	for _, a := range came {
		if a.Edge != "" && !slices.Contains(edges, a.Edge) {
			edges = append(edges, a.Edge)
		}
	}
	return edges
}

// gathered returns what was kept for a gathering node as one message: each in
// the order of the edges it came along, the run's first message first, a blank
// line between.
func (r *Run) gathered(kept []Arrival) Arrival {
	order := func(a Arrival) int {
		return slices.IndexFunc(r.Graph.Edges, func(e kb.Edge) bool { return e.ID == a.Edge })
	}
	kept = slices.Clone(kept)
	slices.SortStableFunc(kept, func(a, b Arrival) int { return cmp.Compare(order(a), order(b)) })
	var out Arrival
	texts := make([]string, len(kept))
	for i, a := range kept {
		texts[i] = strings.TrimSpace(a.Text)
		for _, p := range a.Asked {
			if !slices.Contains(out.Asked, p) {
				out.Asked = append(out.Asked, p)
			}
		}
		for _, s := range a.Skills {
			if !slices.Contains(out.Skills, s) {
				out.Skills = append(out.Skills, s)
			}
		}
	}
	out.Text = strings.Join(texts, "\n\n")
	return out
}

// finished reports whether a run has nothing left to do: no node is busy or
// has messages waiting, and nothing is held.
func (r *Run) finished() bool {
	if len(r.Held) > 0 {
		return false
	}
	for _, n := range r.Nodes {
		if n.busy() || len(n.Waiting) > 0 {
			return false
		}
	}
	return true
}

// busy reports whether a node is in a turn or on its way into one, or its
// response is being read whole.
func (n *NodeRun) busy() bool {
	return n.State == Starting || n.State == Sending || n.State == Working || n.Reading
}
