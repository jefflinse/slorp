package hub

import (
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// ReplyLimit is how much of a session's last message is kept, in runes.
	ReplyLimit = 30000
	// SaidLimit is how many of the things an agent said in answer to one
	// prompt are kept.
	SaidLimit = 40
)

// Kept returns the latest of what an agent said in answer to one prompt,
// oldest first and each cut as Tail cuts a reply: at most SaidLimit of them
// and, the last aside, at most ReplyLimit runes of them. dropped is how many
// earlier ones are left out; one that says nothing is neither.
func Kept(said []string) (kept []string, dropped int) {
	var all []string
	for _, text := range said {
		if text = Tail(text, ReplyLimit); text != "" {
			all = append(all, text)
		}
	}
	from, room := len(all)-1, ReplyLimit
	for ; from > 0 && len(all)-from < SaidLimit; from-- {
		if room -= utf8.RuneCountInString(all[from-1]); room < 0 {
			break
		}
	}
	return slices.Clone(all[max(from, 0):]), max(from, 0)
}

// Tail returns the last n runes of s, marked when it was cut.
func Tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n && utf8.ValidString(s) {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return string(r)
	}
	return "…" + string(r[len(r)-n:])
}

// MayBeCut reports whether a session's last message, as Slorp keeps it, may
// be only the end of what was said: a bridge sends at most ReplyLimit UTF-16
// units of it, and a transcript gives that many runes.
func MayBeCut(kept string) bool {
	return len(utf16.Encode([]rune(kept))) >= ReplyLimit
}

const (
	// SayingLimit is how much of one thing an agent is saying is held, in bytes.
	SayingLimit = 256 << 10
	// SayingBlocks is how many things a session's agent can be saying at once.
	SayingBlocks = 16
)

// Saying is something a session's agent is saying, or has said, in answer to
// LastPrompt that Said does not hold yet. Key is its feeder's name for it, and
// Rev rises with every write to any session's Saying.
type Saying struct {
	Key  string `json:"key"`
	Rev  uint64 `json:"rev"`
	Text string `json:"text"`
	// writes is how many writes the block has taken, and after how many
	// things had been said when it began: SaidEarlier + len(Said) then.
	writes, after int
}

// unsaid returns those of saying that said, the latest things said after
// earlier others, does not hold yet. A block is said once an entry is its
// text as Tail cuts it, at or after the place said had reached when the block
// began and after the entry an earlier block was said by; it leaves, with
// every block before it, and those left begin no sooner than its entry. A
// block that began at a place said no longer reaches leaves too.
func unsaid(saying []Saying, said []string, earlier int) []Saying {
	var out []Saying
	from := 0
	for _, b := range saying {
		if b.after > earlier+len(said) {
			continue
		}
		b.after = max(b.after, from)
		at := -1
		if text := Tail(b.Text, ReplyLimit); text != "" {
			for i := max(b.after-earlier, 0); i < len(said); i++ {
				if said[i] == text {
					at = earlier + i
					break
				}
			}
		}
		if at < 0 {
			out = append(out, b)
			continue
		}
		out, from = nil, at+1
	}
	return out
}
