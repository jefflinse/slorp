package workflow

import (
	"cmp"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// heldItem is what a running run holds, as an item under Attention held at
// at: of kind handoff, awaiting the user, titled with the workflow's name.
func heldItem(r Run, h Held, at time.Time) hub.Item {
	from, to := r.label(h.Node), r.label(r.edge(h.Edge).To)
	var ask string
	switch h.Kind {
	case HeldLimit:
		ask = "The handoff from " + from + " to " + to + " has gone as many times as it may on its own. Send it or drop it."
	case HeldCeiling:
		ask = "The run has sent as many handoffs as it may. Send this one from " + from + " to " + to + " or drop it."
	case HeldPhrase:
		ask = from + "'s response ends with none of the phrases it was asked for. Say which it was."
	case HeldCut:
		ask = "The whole of " + from + "'s response could not be read. Send what there is to " + to + " or drop it."
	default:
		ask = "The message to " + from + " could not be sent. Try again or drop it."
	}
	return hub.Item{ID: "run-" + r.ID + "-" + h.ID, Kind: hub.KindHandoff, Urgency: "awaiting", Title: r.Graph.Name,
		Ask: ask, Summary: h.Why, Replies: []string{}, At: at, Run: r.ID, Held: h.ID, Effort: r.Effort}
}

// finishedItem is a run that finished, as an item under Attention: of kind
// review, whenever the user likes, titled with the workflow's name.
func finishedItem(r Run) hub.Item {
	return hub.Item{ID: "run-" + r.ID, Kind: hub.KindReview, Urgency: "whenever", Title: r.Graph.Name,
		Ask: "The run has finished.", Replies: []string{}, At: r.EndedAt, Run: r.ID, Effort: r.Effort}
}

// label is what a node is called.
func (r *Run) label(node string) string {
	n := r.node(node)
	return cmp.Or(n.Label, n.ID)
}
