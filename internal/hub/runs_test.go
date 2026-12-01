package hub

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
)

func TestASessionOfARunUnderWayAsksOnlyWhenStopped(t *testing.T) {
	h, k, _ := newHub(t)
	h.SetRoster(agent, []Session{
		idle("finished", "/w", "done"), idle("question", "/w", "which?"), idle("prompt", "/w", "running"),
		{ID: "waiting", Agent: agent, Status: Waiting}, {ID: "failed", Agent: agent, Status: Failed},
		{ID: "full", Agent: agent, Status: Idle, ContextTokens: 950, ContextWindow: 1000},
	})
	describe(h, "finished", KindReview)
	describe(h, "question", KindQuestion)
	h.Ask(agent, "prompt", Pending{Tool: "Bash", Summary: "rm x"}, true)
	asking := func() string {
		var ids []string
		for _, it := range h.State().Items {
			ids = append(ids, it.SessionID)
		}
		sort.Strings(ids)
		return strings.Join(ids, " ")
	}
	const everything, stopped = "failed finished full prompt question waiting", "failed prompt waiting"
	all := []string{"finished", "question", "prompt", "waiting", "failed", "full"}

	if got := asking(); got != everything {
		t.Fatalf("with no run: %q, want %q", got, everything)
	}
	h.SetRuns(all, nil)
	if got := asking(); got != stopped {
		t.Errorf("in a run under way: %q, want only the stopped %q", got, stopped)
	}
	r := role(t, k, "Loud", kb.AttentionAll)
	must(t, k.SetRole("finished", r))
	must(t, k.SetRole("waiting", r))
	if got := asking(); got != stopped {
		t.Errorf("with a role that lets everything through: %q, want only the stopped %q", got, stopped)
	}
	must(t, k.SetRoleAttention(r, kb.AttentionNone))
	if got := asking(); got != "failed prompt" {
		t.Errorf("with a role that lets nothing through: %q, want the waiting session quiet too", got)
	}
	must(t, k.SetRoleAttention(r, kb.AttentionAll))
	h.SetRuns(nil, nil)
	if got := asking(); got != everything {
		t.Errorf("once the run ended: %q, want %q", got, everything)
	}
}

func TestARunsItemsFollowTheOthersAndAreHeard(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "failed", Agent: agent, Status: Failed}})
	h.SetFeed("github", []Item{{ID: "fed", Kind: KindReview, Urgency: "whenever", Replies: []string{}}}, nil, nil)
	ticks, cancel := h.Subscribe()
	defer cancel()
	select {
	case <-ticks:
	default:
	}
	held := Item{ID: "run-r1-h1", Kind: KindHandoff, Urgency: "awaiting", Title: "Loop", Replies: []string{}, Run: "r1", Held: "h1"}
	h.SetRuns([]string{"failed"}, []Item{held})
	select {
	case <-ticks:
	default:
		t.Error("a run's change was not heard")
	}
	var ids []string
	for _, it := range h.State().Items {
		ids = append(ids, it.ID)
	}
	if n := len(ids); n != 3 || ids[1] != "fed" || ids[2] != "run-r1-h1" {
		t.Fatalf("items %q, want the session's, the feed's and then the run's", ids)
	}
	h.SetRuns([]string{"failed"}, []Item{held})
	select {
	case <-ticks:
	default:
		t.Error("a run's change that left its items as they were was not heard")
	}
	if got := h.State().Items; !slices.ContainsFunc(got, func(it Item) bool { return it.Run == "r1" && it.Held == "h1" }) {
		t.Errorf("items %+v, want the run's with its run and what it holds", got)
	}
}
