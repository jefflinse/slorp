package hub

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestASessionKeepsItsLastTurnEnds(t *testing.T) {
	var s Session
	for i := range EndsKept + 3 {
		s.End(Ended{Turn: fmt.Sprint("t", i), Outcome: EndAnswered})
	}
	if len(s.Ends) != EndsKept || s.Ends[0].Turn != "t3" || s.Ends[EndsKept-1].Turn != fmt.Sprint("t", EndsKept+2) {
		t.Fatalf("ends = %+v, want the last %d, the latest last", s.Ends, EndsKept)
	}

	s.End(Ended{Turn: "t5", Outcome: EndFailed})
	last := s.Ends[len(s.Ends)-1]
	if len(s.Ends) != EndsKept || last.Turn != "t5" || last.Outcome != EndFailed || s.Ends[0].Turn != "t3" {
		t.Errorf("after a turn was told of again: %+v, want it once, the latest", s.Ends)
	}
	for _, e := range s.Ends[:len(s.Ends)-1] {
		if e.Turn == "t5" {
			t.Error("a turn told of twice is kept twice")
		}
	}
}

func TestATurnEndsTextIsCutAsASessionsIs(t *testing.T) {
	var s Session
	replies := []string{"r1"}
	s.End(Ended{Turn: "t", Replies: replies, Prompt: "  " + strings.Repeat("é", PromptLimit+5) + "  ", Answer: strings.Repeat("a", ReplyLimit+5) + "END\n"})
	replies[0] = "changed"
	e := s.Ends[0]
	if utf8.RuneCountInString(e.Prompt) != PromptLimit || !strings.HasPrefix(e.Prompt, "é") {
		t.Errorf("prompt is %d runes beginning %q, want its first %d", utf8.RuneCountInString(e.Prompt), e.Prompt[:4], PromptLimit)
	}
	if e.Answer != Tail(strings.Repeat("a", ReplyLimit+5)+"END\n", ReplyLimit) || !strings.HasSuffix(e.Answer, "END") {
		t.Errorf("answer is not the tail a reply is cut to: %d runes", utf8.RuneCountInString(e.Answer))
	}
	if e.Replies[0] != "r1" {
		t.Error("a turn end shares its replies with whoever filed it")
	}
}

func TestASnapshotCarriesTurnEndsWithoutTheirText(t *testing.T) {
	h, _, _ := newHub(t)
	h.SetRoster(agent, []Session{idle("a", "/w", "")})
	if got := h.Ends("a"); len(got) != 0 {
		t.Fatalf("ends of a session that has ended no turn = %+v", got)
	}
	before := len(session(t, h, "a").Ends)
	h.Apply(agent, "a", func(s *Session) {
		s.End(Ended{Turn: "t1", Replies: []string{"r1"}, Joined: true, Prompt: "asked", Answer: "said", Outcome: EndAnswered})
	})

	shown := session(t, h, "a").Ends
	if before != 0 || len(shown) != 1 || shown[0].Turn != "t1" || shown[0].Outcome != EndAnswered || !shown[0].Joined || len(shown[0].Replies) != 1 {
		t.Fatalf("a snapshot's ends = %+v, want the turn, its replies and its outcome", shown)
	}
	if shown[0].Prompt != "" || shown[0].Answer != "" {
		t.Errorf("a snapshot carries a turn end's text: %+v", shown[0])
	}
	if got := h.Ends("a"); len(got) != 1 || got[0].Prompt != "asked" || got[0].Answer != "said" {
		t.Errorf("Ends = %+v, want the text too", got)
	}

	h.SetRoster(agent, []Session{{ID: "a", Agent: agent, Status: Working}})
	if got := h.Ends("a"); len(got) != 1 || got[0].Answer != "said" {
		t.Errorf("a roster that tells of no turn ends erased them: %+v", got)
	}
	h.SetRoster(agent, []Session{{ID: "a", Agent: agent, Status: Idle, Ends: []Ended{{Turn: "t2", Outcome: EndFailed}}}})
	if got := h.Ends("a"); len(got) != 1 || got[0].Turn != "t2" {
		t.Errorf("a roster that tells of turn ends did not replace them: %+v", got)
	}
	if got := h.Ends("nobody"); got != nil {
		t.Errorf("ends of a session that is not open = %+v", got)
	}
}
