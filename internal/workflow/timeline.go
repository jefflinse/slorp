package workflow

import "time"

// RunEvent is a persisted observation in execution order. A turn's one-based
// position identifies that visit even when its step is entered again.
type RunEvent struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Node    string    `json:"node,omitempty"`
	Visit   int       `json:"visit,omitempty"`
	Session string    `json:"session,omitempty"`
	Via     []string  `json:"via,omitempty"`
	Parents []int     `json:"parents,omitempty"`
	Pass    int       `json:"pass,omitempty"`
	Edge    string    `json:"edge,omitempty"`
	End     string    `json:"end,omitempty"`
	Phrase  string    `json:"phrase,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	Text    string    `json:"text,omitempty"`
}

func (r *Run) record(e RunEvent) int {
	if r.Timeline == nil { // Runs saved before recording was introduced.
		return 0
	}
	r.Timeline = append(r.Timeline, e)
	return len(r.Timeline)
}

func (r *Run) startVisit(node string, m Message, kind string, now time.Time) {
	n := r.Nodes[node]
	n.Visit = r.record(RunEvent{Kind: kind, Node: node, At: now, Text: m.Text, Via: m.Via, Parents: m.Parents, Session: n.Session, Pass: n.ReviewPass})
}

func (r *Run) heldEvent(h Held, kind, edge, end, phrase string, now time.Time) {
	r.record(RunEvent{At: now, Kind: kind, Node: h.Node, Visit: h.Visit, Edge: edge, End: end, Phrase: phrase, Reason: h.Kind})
}
