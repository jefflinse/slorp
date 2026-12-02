package hub

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// saying is the keys and texts of what a session is saying, as a snapshot has them.
func saying(t *testing.T, h *Hub, id string) []string {
	t.Helper()
	var out []string
	for _, b := range session(t, h, id).Saying {
		out = append(out, b.Key+"="+b.Text)
	}
	return out
}

func TestSayBeginsAddsToAndBeginsABlockAgain(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})

	must(t, h.Say(agent, "s1", "a", 0, "Reading "))
	must(t, h.Say(agent, "s1", "a", 1, "the cache"))
	must(t, h.Say(agent, "s1", "a", 2, " code."))
	must(t, h.Say(agent, "s1", "b", 0, "Next."))
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"a=Reading the cache code.", "b=Next."}) {
		t.Fatalf("saying = %q", got)
	}
	blocks := session(t, h, "s1").Saying
	if !(blocks[0].Rev > 0 && blocks[1].Rev > blocks[0].Rev) {
		t.Errorf("revisions = %d then %d, want each write later than the last", blocks[0].Rev, blocks[1].Rev)
	}

	must(t, h.Say(agent, "s1", "a", 0, "Reading it all again."))
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"a=Reading it all again.", "b=Next."}) {
		t.Errorf("after a block began again, saying = %q, want it whole and in its place", got)
	}
	if again := session(t, h, "s1").Saying[0].Rev; again <= blocks[1].Rev {
		t.Errorf("a block that began again has revision %d, no later than %d before it", again, blocks[1].Rev)
	}
	must(t, h.Say(agent, "s1", "a", 1, " And on."))
	if got := saying(t, h, "s1")[0]; got != "a=Reading it all again. And on." {
		t.Errorf("a block that began again took its next write as %q", got)
	}
}

func TestSayRefusesWhatItHasNoPlaceFor(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})
	must(t, h.Say(agent, "s1", "a", 0, "One"))
	must(t, h.Say(agent, "s1", "a", 1, " two"))

	for name, err := range map[string]error{
		"a session it does not hold":       h.Say(agent, "s2", "a", 0, "x"),
		"another agent's session":          h.Say("opencode", "s1", "a", 0, "x"),
		"more of a block it does not hold": h.Say(agent, "s1", "b", 1, "x"),
		"a write the block is not up to":   h.Say(agent, "s1", "a", 3, "x"),
		"a write the block has taken":      h.Say(agent, "s1", "a", 1, " two"),
	} {
		if !errors.Is(err, ErrNotHeld) {
			t.Errorf("%s: error = %v, want ErrNotHeld", name, err)
		}
	}
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"a=One two"}) {
		t.Errorf("after refused writes, saying = %q", got)
	}
}

func TestSayDropsABlockGrownTooLong(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})

	must(t, h.Say(agent, "s1", "a", 0, strings.Repeat("x", SayingLimit)))
	if err := h.Say(agent, "s1", "a", 1, "y"); !errors.Is(err, ErrTooLong) {
		t.Fatalf("a write past the limit: error = %v, want ErrTooLong", err)
	}
	if got := saying(t, h, "s1"); len(got) != 0 {
		t.Errorf("a block grown too long is still held: %d blocks", len(got))
	}
	if err := h.Say(agent, "s1", "a", 0, strings.Repeat("x", SayingLimit+1)); !errors.Is(err, ErrTooLong) {
		t.Errorf("a whole text past the limit: error = %v, want ErrTooLong", err)
	}
	if got := saying(t, h, "s1"); len(got) != 0 {
		t.Errorf("a whole text past the limit was held: %d blocks", len(got))
	}
}

func TestASessionSaysOnlySoManyThingsAtOnce(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})
	for i := range SayingBlocks + 2 {
		must(t, h.Say(agent, "s1", string(rune('a'+i)), 0, "text"))
	}
	got := saying(t, h, "s1")
	if len(got) != SayingBlocks || got[0] != "c=text" {
		t.Errorf("%d blocks held, the first %q; want the latest %d", len(got), got[0], SayingBlocks)
	}
}

func TestUnsaid(t *testing.T) {
	block := func(key, text string, after int) Saying { return Saying{Key: key, Text: text, after: after} }
	for _, tc := range []struct {
		name    string
		saying  []Saying
		said    []string
		earlier int
		want    string
	}{
		{name: "nothing said yet", saying: []Saying{block("a", "One.", 0)}, want: "a@0"},
		{name: "said", saying: []Saying{block("a", " One.\n", 0)}, said: []string{"One."}, want: ""},
		{name: "said in order", saying: []Saying{block("a", "One.", 0), block("b", "Two.", 0), block("c", "Thr", 0)}, said: []string{"One.", "Two."}, want: "c@2"},
		{name: "the later said takes the earlier with it", saying: []Saying{block("a", "One, cut sh", 0), block("b", "Two.", 0), block("c", "Three", 0)}, said: []string{"One, cut short.", "Two."}, want: "c@2"},
		{name: "a repeated text is not said by the first telling of it", saying: []Saying{block("a", "Let me check.", 0), block("b", "Let me check.", 0)}, said: []string{"Let me check."}, want: "b@1"},
		{name: "nor by one from before it began", saying: []Saying{block("b", "Let me check.", 1)}, said: []string{"Let me check."}, want: "b@1"},
		{name: "but by the second", saying: []Saying{block("b", "Let me check.", 1)}, said: []string{"Let me check.", "Let me check."}, want: ""},
		{name: "a blank block is never said", saying: []Saying{block("a", " \n", 0)}, said: []string{""}, want: "a@0"},
		{name: "said began again", saying: []Saying{block("a", "One.", 2), block("b", "Two.", 0)}, said: []string{"Other."}, want: "b@0"},
		{name: "earlier entries no longer kept still count", saying: []Saying{block("a", "Five.", 4), block("b", "Six", 4)}, said: []string{"Four.", "Five."}, earlier: 3, want: "b@5"},
		{name: "a block from before what is kept waits for a later one", saying: []Saying{block("a", "One.", 0), block("b", "Fou", 3)}, said: []string{"Three."}, earlier: 2, want: "a@0 b@3"},
		{name: "a long text is said by its tail", saying: []Saying{block("a", strings.Repeat("x", ReplyLimit+5), 0)}, said: []string{Tail(strings.Repeat("x", ReplyLimit+5), ReplyLimit)}, want: ""},
	} {
		var got []string
		for _, b := range unsaid(tc.saying, tc.said, tc.earlier) {
			got = append(got, b.Key+"@"+string(rune('0'+b.after)))
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: unsaid = %q, want %q", tc.name, strings.Join(got, " "), tc.want)
		}
	}
}

func TestABlockLeavesInTheChangeThatSaysIt(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it"}})
	must(t, h.Say(agent, "s1", "a", 0, "Let me check."))
	must(t, h.Say(agent, "s1", "b", 0, "Let me check."))

	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it", Said: []string{"Let me check."}}})
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"b=Let me check."}) {
		t.Fatalf("once the first was said, saying = %q, want the second alone", got)
	}
	h.Apply(agent, "s1", nil)
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"b=Let me check."}) {
		t.Errorf("the entry that said the first block said the second too: saying = %q", got)
	}
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it", Said: []string{"Let me check.", "Let me check."}}})
	if got := saying(t, h, "s1"); len(got) != 0 {
		t.Errorf("once both were said, saying = %q", got)
	}
}

func TestAWriteThatFollowsItsEntryLeavesNoBlock(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it"}})
	must(t, h.Say(agent, "s1", "a", 0, "It is "))
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it", Said: []string{"It is fixed."}}})
	ticks, cancel := h.Subscribe()
	defer cancel()

	must(t, h.Say(agent, "s1", "a", 1, "fixed."))
	if got := saying(t, h, "s1"); len(got) != 0 {
		t.Errorf("a block whose last write followed its entry is still held: %q", got)
	}
	select {
	case <-ticks:
	case <-time.After(time.Second):
		t.Error("a block leaving on its last write was not announced as a change")
	}
}

func TestWhatWasSaidDoesNotBeginABlock(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it", Said: []string{"Looking.", "It is fixed."}}})

	for key, text := range map[string]string{"a": " It is fixed.\n", "b": "Looking."} {
		must(t, h.Say(agent, "s1", key, 0, text))
		if got := saying(t, h, "s1"); len(got) != 0 {
			t.Fatalf("the whole of something said began a block: %q", got)
		}
	}
	if err := h.Say(agent, "s1", "a", 1, " And tested."); !errors.Is(err, ErrNotHeld) {
		t.Errorf("more of it: error = %v, want ErrNotHeld", err)
	}
	must(t, h.Say(agent, "s1", "a", 0, "It is fixed. And tested."))
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"a=It is fixed. And tested."}) {
		t.Errorf("saying = %q, want what goes on from something said", got)
	}
}

func TestWhatTheModelIsHandedOfASessionLeavesOutWhatItIsSaying(t *testing.T) {
	h, k, _ := newHub(t)
	effort(t, k, "A")
	role(t, k, "A", "")
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Idle, Cwd: "/w", LastPrompt: "Fix it", LastReply: "Fixed."}})
	must(t, h.Say(agent, "s1", "a", 0, "Something half said."))
	quieten(h, "s1")
	undescribed := h.Undescribed()
	if len(undescribed) != 1 || undescribed[0].Session.Saying != nil {
		t.Fatalf("to describe: %d sessions, saying %v", len(undescribed), undescribed)
	}
	describe(h, "s1", KindReview)
	unrouted, unroled := h.Unrouted(), h.Unroled()
	if len(unrouted) != 1 || unrouted[0].Session.Saying != nil {
		t.Errorf("to file: %d sessions, the first saying %+v", len(unrouted), unrouted)
	}
	if len(unroled) != 1 || unroled[0].Session.Saying != nil {
		t.Errorf("to give a role: %d sessions, the first saying %+v", len(unroled), unroled)
	}
}

func TestGrowthAloneIsNotAChange(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})
	h.Apply(agent, "s1", nil)
	ticks, cancel := h.Subscribe()
	defer cancel()
	grown, rev, unlisten := h.Listen()
	defer unlisten()
	heard := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		case <-time.After(50 * time.Millisecond):
			return false
		}
	}

	must(t, h.Say(agent, "s1", "a", 0, "One"))
	if !heard(ticks) {
		t.Error("a block beginning was not announced as a change")
	}
	must(t, h.Say(agent, "s1", "a", 1, " two"))
	if heard(ticks) {
		t.Error("a block growing was announced as a change")
	}
	if !heard(grown) {
		t.Error("a block growing was not announced to those listening")
	}
	h.Apply(agent, "s1", nil)
	if heard(ticks) {
		t.Error("a report that changed nothing was announced as a change once a block had grown")
	}
	got := h.Spoken(rev)
	if len(got) != 1 || got[0].ID != "s1" || got[0].Key != "a" || got[0].Text != "One two" || got[0].Rev <= rev {
		t.Errorf("spoken since listening = %+v", got)
	}
	if later := h.Spoken(got[0].Rev); len(later) != 0 {
		t.Errorf("spoken since the latest write = %+v, want nothing", later)
	}

	h.Apply(agent, "s1", func(s *Session) { s.Saying = nil })
	if !heard(ticks) {
		t.Error("a block leaving was not announced as a change")
	}
	unlisten()
	must(t, h.Say(agent, "s1", "a", 0, "One"))
	must(t, h.Say(agent, "s1", "a", 1, " two"))
	if heard(grown) {
		t.Error("one who stopped listening still heard a block grow")
	}
}

func TestSpokenIsInTheOrderWritten(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}, {ID: "s2", Agent: agent, Status: Working}})
	must(t, h.Say(agent, "s1", "a", 0, "a"))
	must(t, h.Say(agent, "s2", "b", 0, "b"))
	must(t, h.Say(agent, "s1", "c", 0, "c"))
	must(t, h.Say(agent, "s1", "a", 1, "a"))
	var got []string
	for _, b := range h.Spoken(0) {
		got = append(got, b.ID+":"+b.Key)
	}
	if !slices.Equal(got, []string{"s2:b", "s1:c", "s1:a"}) {
		t.Errorf("spoken = %q, want each block once, the latest written last", got)
	}
}

func TestWhatLeavesTheHubOfABlockIsCut(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})
	long := "  " + strings.Repeat("é", ReplyLimit+10) + "\n"
	must(t, h.Say(agent, "s1", "a", 0, long))
	want := Tail(long, ReplyLimit)
	if got := session(t, h, "s1").Saying[0].Text; got != want {
		t.Errorf("a snapshot carries %d bytes of the block, want its tail of %d", len(got), len(want))
	}
	if got := h.State().Sessions[0].Saying[0].Text; got != want {
		t.Errorf("the state carries %d bytes of the block, want its tail of %d", len(got), len(want))
	}
	if got := h.Spoken(0)[0].Text; got != want {
		t.Errorf("spoken carries %d bytes of the block, want its tail of %d", len(got), len(want))
	}
	must(t, h.Say(agent, "s1", "a", 1, "more"))
	if got := session(t, h, "s1").Saying[0].Text; !strings.HasSuffix(got, "é\nmore") {
		t.Errorf("the hub did not hold the block whole: after another write it ends %q", got[len(got)-12:])
	}
}

func TestARosterKeepsWhatASessionIsSaying(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working}})
	must(t, h.Say(agent, "s1", "a", 0, "One"))
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it"}})
	must(t, h.Say(agent, "s1", "a", 1, " two"))
	if got := saying(t, h, "s1"); !slices.Equal(got, []string{"a=One two"}) {
		t.Errorf("after a roster, saying = %q", got)
	}
}

func TestWhatASessionIsSayingIsNotStored(t *testing.T) {
	h, k, st := newHub(t)
	h.SetRoster(agent, []Session{{ID: "s1", Agent: agent, Status: Working, LastPrompt: "Fix it"}})
	must(t, h.Say(agent, "s1", "a", 0, "A thing only being said."))
	h.SetInsight("s1", h.sessions["s1"].key, Insight{Title: "title", Summary: "summary"})
	stored := 0
	must(t, st.Each("session", func(id string, body []byte) {
		stored++
		if strings.Contains(string(body), "only being said") || strings.Contains(string(body), "saying") {
			t.Errorf("the stored session holds what it is saying: %s", body)
		}
	}))
	if stored == 0 {
		t.Fatal("the session was not stored")
	}
	if got := New(k, st); len(got.Sessions()) != 0 {
		t.Fatalf("a hub opened on the store lists %d sessions before any roster", len(got.Sessions()))
	}
	h.SetRoster(agent, nil)
	if _, ok := h.archive["s1"]; !ok {
		t.Fatal("the closed session was not archived")
	}
	must(t, st.Each("session", func(id string, body []byte) {
		if strings.Contains(string(body), "only being said") {
			t.Errorf("the archived session holds what it was saying: %s", body)
		}
	}))
}
