package server

import (
	"crypto/sha256"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

const (
	// turnLogsKept is how many sessions the turn book holds anything of.
	turnLogsKept = 256
	// startsKept is how many of a session's turns begun and not ended it holds.
	startsKept = 4
	// launchesKept is how many sessions started with a first message it holds
	// while their first turn is still to be heard.
	launchesKept = 32
)

// outcomes are the hub's words for how a turn ended, by Claude Code's reason.
var outcomes = map[string]string{
	"answer":  hub.EndAnswered,
	"aborted": hub.EndInterrupted,
	"refusal": hub.EndRefused,
	"error":   hub.EndFailed,
}

// turnBook remembers what Claude Code's plugin has told the bridge of each
// session's turns, for the record the hub files of how each one ended: the
// turns begun and not yet ended, the first one heard, the ends the hub had
// not listed the session to be given, and the first message of each session
// Slorp started, by its job, until the session's first turn is heard. Each
// is bounded. It is safe for concurrent use.
type turnBook struct {
	mu       sync.Mutex
	logs     map[string]*turnLog
	used     uint64
	launches []launched
}

// turnLog is what the book holds of one session.
type turnLog struct {
	used    uint64
	started []startedTurn
	// first is the first turn heard of the session, firstSum the sum of the
	// text it began with, and firstReplied whether a reply began it.
	first        string
	firstSum     [sha256.Size]byte
	firstReplied bool
	// unfiled are the ends the hub could not yet be given, the latest last,
	// and begun the latest start it could not, nil when there is none.
	unfiled []hub.Ended
	begun   *begunTurn
}

// begunTurn is a turn's start the hub could not yet be given: the turn, when
// it began, and whether its start told nothing of what began it.
type begunTurn struct {
	turn   string
	at     time.Time
	untold bool
}

// begun keeps the start of a turn of a session the hub has not listed, to be
// given to it when it has.
func (b *turnBook) begun(sessionID, turn string, at time.Time, untold bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.log(sessionID)
	if l.begun == nil || at.After(l.begun.at) {
		l.begun = &begunTurn{turn: turn, at: at, untold: untold}
	}
}

// startedTurn is a turn begun and not yet ended: the head of what began it,
// the messages of Slorp's it took, and whether another message joined it.
type startedTurn struct {
	turn    string
	prompt  string
	replies []string
	joined  bool
}

// launched is a session Slorp started with a first message.
type launched struct {
	job, message string
	sum          [sha256.Size]byte
}

func newTurnBook() *turnBook {
	return &turnBook{logs: map[string]*turnLog{}}
}

// log returns what the book holds of a session, making room for it.
func (b *turnBook) log(sessionID string) *turnLog {
	b.used++
	l := b.logs[sessionID]
	if l == nil {
		if len(b.logs) >= turnLogsKept {
			var oldest string
			for id, o := range b.logs {
				if oldest == "" || o.used < b.logs[oldest].used {
					oldest = id
				}
			}
			delete(b.logs, oldest)
		}
		l = &turnLog{}
		b.logs[sessionID] = l
	}
	l.used = b.used
	return l
}

// startedAt returns the index of a turn begun and not ended, or -1.
func (l *turnLog) startedAt(turn string) int {
	return slices.IndexFunc(l.started, func(t startedTurn) bool { return t.turn == turn })
}

// start notes that a turn began with text, and by the reply of Slorp's whose
// id is reply, when one did.
func (b *turnBook) start(sessionID, turn, text, reply string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.log(sessionID)
	if l.first == "" {
		l.first, l.firstSum, l.firstReplied = turn, sha256.Sum256([]byte(text)), reply != ""
	}
	t := startedTurn{turn: turn, prompt: first(strings.TrimSpace(text), hub.PromptLimit)}
	if reply != "" {
		t.replies = []string{reply}
	}
	if i := l.startedAt(turn); i >= 0 {
		t.replies, t.joined = append(l.started[i].replies, t.replies...), l.started[i].joined
		l.started = slices.Delete(l.started, i, i+1)
	}
	l.started = append(l.started, t)
	l.started = l.started[max(0, len(l.started)-startsKept):]
}

// join notes that another message entered a turn after it began.
func (b *turnBook) join(sessionID, turn string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.log(sessionID)
	if i := l.startedAt(turn); i >= 0 {
		l.started[i].joined = true
		return
	}
	l.started = append(l.started, startedTurn{turn: turn, joined: true})
	l.started = l.started[max(0, len(l.started)-startsKept):]
}

// end lets go of a turn that ended for reason with answer, and returns the
// record of it: with the prompt and the replies of its start when that was
// heard, and with none when it was not.
func (b *turnBook) end(sessionID, turn, reason, answer string, at time.Time) hub.Ended {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := hub.Ended{Turn: turn, Answer: answer, Outcome: hub.EndFailed, At: at}
	if o, ok := outcomes[reason]; ok {
		e.Outcome = o
	}
	l := b.log(sessionID)
	if i := l.startedAt(turn); i >= 0 {
		t := l.started[i]
		e.Prompt, e.Replies, e.Joined = t.prompt, t.replies, t.joined
		l.started = slices.Delete(l.started, i, i+1)
	}
	return e
}

// hold keeps the end of a turn of a session the hub has not listed, to be
// given to it when it has.
func (b *turnBook) hold(sessionID string, e hub.Ended) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.log(sessionID)
	l.unfiled = append(l.unfiled, e)
	l.unfiled = l.unfiled[max(0, len(l.unfiled)-hub.EndsKept):]
}

// launched notes that Slorp started the session that runs as job with the
// first message whose id is message and whose text, as given to its agent,
// is text.
func (b *turnBook) launched(job, message, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.launches = slices.DeleteFunc(b.launches, func(l launched) bool { return l.job == job })
	b.launches = append(b.launches, launched{job: job, message: message, sum: sha256.Sum256([]byte(text))})
	b.launches = b.launches[max(0, len(b.launches)-launchesKept):]
}

// settle brings the hub's session s up to what the book holds of it. When
// Slorp started it with a first message, that message is tied to the
// session's first turn once that turn is heard, and only when the turn began
// with the message's text and no reply began it; the launch is then let go
// of either way. The ends the hub was not yet given are filed. It is called
// inside the hub's Apply for s.
func (b *turnBook) settle(s *hub.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.logs[s.ID]
	if l == nil {
		return
	}
	if t := l.begun; t != nil {
		if t.at.After(s.TurnAt) {
			s.TurnAt, s.TurnUntold, s.Turn = t.at, t.untold, t.turn
		}
		l.begun = nil
	}
	if at := slices.IndexFunc(b.launches, func(x launched) bool { return s.Job != "" && x.job == s.Job }); at >= 0 && l.first != "" {
		x := b.launches[at]
		b.launches = slices.Delete(b.launches, at, at+1)
		if !l.firstReplied && l.firstSum == x.sum {
			tie := func(replies []string) []string { return append([]string{x.message}, replies...) }
			if i := l.startedAt(l.first); i >= 0 {
				l.started[i].replies = tie(l.started[i].replies)
			}
			for i := range l.unfiled {
				if l.unfiled[i].Turn == l.first {
					l.unfiled[i].Replies = tie(l.unfiled[i].Replies)
				}
			}
			for _, e := range s.Ends {
				if e.Turn == l.first {
					e.Replies = tie(e.Replies)
					s.End(e)
				}
			}
		}
	}
	for _, e := range l.unfiled {
		s.End(e)
	}
	l.unfiled = nil
}
