package hub

import (
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/jefflinse/slorp/internal/testdb"
)

func TestAReplyIsCancelledOrClaimedNeverBoth(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{idle("s1", "/w", "")})
	var cancels, claims int
	for i := range 300 {
		r, err := h.Enqueue("s1", "go on")
		must(t, err)
		var cancelled bool
		var claimed []Reply
		var cancelErr, claimErr error
		cancel := func() { cancelled, cancelErr = h.Cancel(r.ID) }
		claim := func() { claimed, claimErr = h.Claim("s1") }
		first, second := cancel, claim
		if i%2 == 1 {
			first, second = claim, cancel
		}
		var wg sync.WaitGroup
		gate := make(chan struct{})
		wg.Go(func() { <-gate; first() })
		wg.Go(func() { <-gate; runtime.Gosched(); second() })
		close(gate)
		wg.Wait()
		must(t, cancelErr)
		must(t, claimErr)
		took := slices.ContainsFunc(claimed, func(c Reply) bool { return c.ID == r.ID })
		if cancelled == took {
			t.Fatalf("round %d: cancelled %v and claimed %v; want exactly one", i, cancelled, took)
		}
		got, ok := h.Reply(r.ID)
		switch {
		case !ok:
			t.Fatalf("round %d: the reply is not found", i)
		case cancelled && (got.State != Dropped || got.Reason != ReasonCancelled):
			t.Fatalf("round %d: a cancelled reply stands as %+v", i, got)
		case took && got.State != Claimed:
			t.Fatalf("round %d: a claimed reply stands as %+v", i, got)
		}
		if cancelled {
			cancels++
		} else {
			claims++
		}
	}
	if cancels == 0 || claims == 0 {
		t.Errorf("cancel won %d times and claim %d; want each to win some", cancels, claims)
	}
	if got, err := h.Claim("s1"); err != nil || len(got) != 0 {
		t.Errorf("a later claim handed out %+v, %v; want nothing, every reply cancelled or claimed", got, err)
	}
}

func TestCancelTakesBackOnlyWhatIsQueued(t *testing.T) {
	st := testdb.Open(t)
	k := testdb.KB(t, st)
	c := &faultyReplies{Store: st}
	h := New(k, c)
	h.SetRoster(agent, []Session{idle("s1", "/w", "")})
	enqueue := func(text string) Reply {
		t.Helper()
		r, err := h.Enqueue("s1", text)
		must(t, err)
		return r
	}
	stands := func(r Reply, state ReplyState, reason string) {
		t.Helper()
		if got, ok := h.Reply(r.ID); !ok || got.State != state || got.Reason != reason || got.Text != r.Text {
			t.Errorf("%q stands as %+v, %v; want %s with reason %q", r.Text, got, ok, state, reason)
		}
	}

	claimed, delivered, refused := enqueue("claimed"), enqueue("delivered"), enqueue("refused")
	stands(claimed, Queued, "")
	_, err := h.Claim("s1")
	must(t, err)
	stands(claimed, Claimed, "")
	must(t, h.Ack(delivered.ID, Delivered))
	must(t, h.AckDropped(refused.ID, "Unknown command: /x"))
	stands(delivered, Delivered, "")
	stands(refused, Dropped, "Unknown command: /x")
	for _, r := range []Reply{claimed, delivered, refused} {
		if did, err := h.Cancel(r.ID); did || err != nil {
			t.Errorf("cancelling the %s reply = %v, %v; want it left as it is", r.Text, did, err)
		}
	}
	stands(claimed, Claimed, "")
	stands(delivered, Delivered, "")
	stands(refused, Dropped, "Unknown command: /x")
	if did, err := h.Cancel("nope"); did || !errors.Is(err, ErrNoSuchReply) {
		t.Errorf("cancelling a reply the hub does not know = %v, %v; want ErrNoSuchReply", did, err)
	}
	if _, ok := h.Reply("nope"); ok {
		t.Error("a reply the hub does not know was found")
	}

	kept, taken, after := enqueue("kept"), enqueue("taken"), enqueue("after")
	c.failing(always)
	if did, err := h.Cancel(kept.ID); did || !errors.Is(err, ErrNotSaved) {
		t.Errorf("cancelling when it cannot be saved = %v, %v; want ErrNotSaved", did, err)
	}
	c.failing(nil)
	stands(kept, Queued, "")
	ticks, unsubscribe := h.Subscribe()
	defer unsubscribe()
	if did, err := h.Cancel(taken.ID); !did || err != nil {
		t.Fatalf("cancelling a queued reply = %v, %v", did, err)
	}
	select {
	case <-ticks:
	default:
		t.Error("cancelling a reply did not tick")
	}
	if did, err := h.Cancel(taken.ID); did || err != nil {
		t.Errorf("cancelling it again = %v, %v; want it left dropped", did, err)
	}
	stands(taken, Dropped, ReasonCancelled)
	got, err := h.Claim("s1")
	must(t, err)
	if said := replyTexts(got); !slices.Equal(said, []string{"kept", "after"}) {
		t.Errorf("claimed %q after a cancel; want the replies not cancelled, in order", said)
	}
	must(t, h.Ack(after.ID, Delivered))

	reopened := New(k, st)
	for _, want := range []struct {
		r      Reply
		state  ReplyState
		reason string
	}{{taken, Dropped, ReasonCancelled}, {after, Delivered, ""}, {refused, Dropped, "Unknown command: /x"}} {
		if r, ok := reopened.Reply(want.r.ID); !ok || r.State != want.state || r.Reason != want.reason {
			t.Errorf("after a restart, %q stands as %+v, %v; want %s with reason %q", want.r.Text, r, ok, want.state, want.reason)
		}
	}
}

func replyTexts(replies []Reply) []string {
	var out []string
	for _, r := range replies {
		out = append(out, r.Text)
	}
	return out
}
