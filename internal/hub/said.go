package hub

import (
	"slices"
	"strings"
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
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return "…" + string(r[len(r)-n:])
}
