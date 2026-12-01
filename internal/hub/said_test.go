package hub

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTail(t *testing.T) {
	if got := Tail("  short  ", 10); got != "short" {
		t.Errorf("Tail = %q", got)
	}
	if got := Tail("abcdefghij", 4); got != "…ghij" {
		t.Errorf("Tail = %q, want the end kept and the cut marked", got)
	}
	if got := Tail("héllo wörld", 5); got != "…wörld" {
		t.Errorf("Tail cut inside a character: %q", got)
	}
}

func TestKept(t *testing.T) {
	long := strings.Repeat("y", ReplyLimit+5)
	half := strings.Repeat("h", ReplyLimit/2)
	var many []string
	for i := range SaidLimit + 3 {
		many = append(many, fmt.Sprint("note ", i))
	}
	for name, c := range map[string]struct {
		said    []string
		want    []string
		dropped int
	}{
		"nothing":                {nil, nil, 0},
		"all of a few":           {[]string{" One. ", "", "Two."}, []string{"One.", "Two."}, 0},
		"the last, however long": {[]string{"One.", long}, []string{"One.", Tail(long, ReplyLimit)}, 0},
		"as many as are kept":    {many, many[3:], 3},
		"as much as is kept":     {[]string{"First.", half, half, "x", "Last."}, []string{half, "x", "Last."}, 2},
	} {
		got, dropped := Kept(c.said)
		if !slices.Equal(got, c.want) || dropped != c.dropped {
			t.Errorf("%s: kept %d with %d dropped, want %d with %d", name, len(got), dropped, len(c.want), c.dropped)
		}
	}
}

func TestLeftDropsOnlyAnUnmanagedSessionOfItsAgent(t *testing.T) {
	h, _, _ := newHub(t)
	h.Apply("codex", "watched", func(s *Session) { s.Cwd, s.LastPrompt, s.LastReply = "/w", "hello", "hi" })
	if err := h.OpenManaged("codex", "owned", "job", "token", nil); err != nil {
		t.Fatal(err)
	}
	h.Left("claude", "watched")
	h.Left("codex", "owned")
	h.Left("codex", "watched")
	var open []string
	for _, s := range h.Sessions() {
		open = append(open, s.ID)
	}
	if !slices.Equal(open, []string{"owned"}) {
		t.Errorf("open after Left: %v, want only the managed one", open)
	}
	if _, ok := h.Archive("watched"); !ok {
		t.Error("the session that left was not kept as closed")
	}
}

func TestDecideKeepsToWhatAPromptAllows(t *testing.T) {
	h, _, _ := newHub(t)
	ctx := context.Background()
	q := h.Ask("codex", "s1", Pending{Tool: "Question", Question: true, Ordered: true, NoDismiss: true, Input: `{"questions":[{"question":"Which?","options":[{"label":"A"}]}]}`}, true)
	if h.Decide(q.ID, Decision{Behavior: Deny}) {
		t.Error("dismissed a question that cannot be dismissed")
	}
	if s := session(t, h, "s1"); s.Pending == nil || s.Pending.ID != q.ID {
		t.Fatalf("the question was cleared: %+v", s.Pending)
	}
	h.Done(q.ID)
	p := h.Ask("codex", "s1", Pending{Tool: "Bash", NoDeny: true}, true)
	if h.Decide(p.ID, Decision{Behavior: Deny}) {
		t.Error("denied a prompt that cannot be denied")
	}
	if !h.Decide(p.ID, Decision{Behavior: Allow}) {
		t.Fatal("allow refused")
	}
	p = h.Ask("codex", "s1", Pending{Tool: "Bash", NoDenyNote: true}, true)
	if !h.Decide(p.ID, Decision{Behavior: Deny, Message: "because"}) {
		t.Fatal("deny refused")
	}
	if dec, ok := h.Await(ctx, p.ID, time.Second); !ok || dec.Behavior != Deny || dec.Message != "" {
		t.Errorf("Await = %+v, %v; want a deny with no message", dec, ok)
	}
}

func TestMayBeCut(t *testing.T) {
	for _, tt := range []struct {
		name string
		kept string
		want bool
	}{
		{"short", "Done.", false},
		{"one short of the limit", strings.Repeat("y", ReplyLimit-1), false},
		{"at the limit, unmarked as a bridge cuts", strings.Repeat("y", ReplyLimit), true},
		{"marked as Tail cuts", Tail(strings.Repeat("y", ReplyLimit+5), ReplyLimit), true},
		{"at the limit in UTF-16 units and not in runes", strings.Repeat("😀", ReplyLimit/2), true},
	} {
		if got := MayBeCut(tt.kept); got != tt.want {
			t.Errorf("%s: = %v, want %v", tt.name, got, tt.want)
		}
	}
}
