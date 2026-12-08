package codex

import (
	"slices"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// keptTurns is how many of a thread's latest turns its transcript holds.
const keptTurns = 2

// transcript is what a thread's latest turns hold, as live events and
// catch-up reads have told of them. Both write into it, and a session's
// fields are computed from it alone.
type transcript struct {
	turns []*turnState
	// priorFailure is the last failure superseded by a new active turn.
	priorFailure string
}

type turnState struct {
	id        string
	startedAt time.Time
	status    string
	err       string
	items     []*entry
}

type entry struct {
	item item
	// seen is when the item first arrived live, zero for one only read.
	seen time.Time
	// heard is the connection an agent message's start arrived on, zero for
	// one not heard from its start. told is its text as its start and the
	// pieces since have told of it, writes how many writes of it the hub has
	// taken, and mute is set once no more of it is sent.
	heard  int
	told   string
	writes int
	mute   bool
}

// begun notes that an agent message's start arrived on connection gen.
func (t *transcript) begun(turnID string, it item, gen int) {
	if ts := t.turnAt(turnID); ts != nil {
		for _, e := range ts.items {
			if e.item.ID == it.ID && it.Type == itemAgent && !e.item.finished() {
				e.heard, e.told, e.writes, e.mute = gen, it.Text, 0, false
			}
		}
	}
}

// telling returns the agent messages still being written that were heard
// from their start on connection gen: the unfinished ones of the latest
// turn, while it is in progress.
func (t *transcript) telling(gen int) []*entry {
	if len(t.turns) == 0 {
		return nil
	}
	ts := t.turns[len(t.turns)-1]
	if ts.status != "" && ts.status != "inProgress" {
		return nil
	}
	var out []*entry
	for _, e := range ts.items {
		if e.item.Type == itemAgent && !e.item.finished() && e.heard == gen {
			out = append(out, e)
		}
	}
	return out
}

// turnAt returns the turn with id, adding it in order when new, and nil for
// one older than every turn kept. Turn ids are UUIDv7, so they sort as the
// turns started.
func (t *transcript) turnAt(id string) *turnState {
	for _, ts := range t.turns {
		if ts.id == id {
			return ts
		}
	}
	if len(t.turns) >= keptTurns && id < t.turns[0].id {
		return nil
	}
	ts := &turnState{id: id}
	at, _ := slices.BinarySearchFunc(t.turns, id, func(ts *turnState, id string) int { return compare(ts.id, id) })
	t.turns = slices.Insert(t.turns, at, ts)
	if len(t.turns) > keptTurns {
		t.turns = slices.Clone(t.turns[len(t.turns)-keptTurns:])
	}
	return ts
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func unixSeconds(p *int64) time.Time {
	if p == nil || *p <= 0 {
		return time.Time{}
	}
	return time.Unix(*p, 0)
}

func unixMilli(p *int64) time.Time {
	if p == nil || *p <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(*p)
}

// started records a turn beginning.
func (t *transcript) started(tu turn) {
	ts := t.turnAt(tu.ID)
	if ts == nil {
		return
	}
	if at := unixSeconds(tu.StartedAt); !at.IsZero() {
		ts.startedAt = at
	}
	if ts.status == "" || ts.status == "inProgress" {
		ts.status = tu.Status
	}
}

// completed records a turn ending, with the items it reported.
func (t *transcript) completed(tu turn, now time.Time) {
	t.started(tu)
	ts := t.turnAt(tu.ID)
	if ts == nil {
		return
	}
	ts.finish(tu)
	for _, it := range tu.Items {
		t.live(tu.ID, it, now)
	}
}

func (ts *turnState) finish(tu turn) {
	ts.status, ts.err = tu.Status, ""
	if tu.Error != nil {
		ts.err = tu.Error.Message
	}
}

// readFailure fills a missing completion from history. Live completions
// and newer turns take precedence.
func (t *transcript) readFailure(tu turn) bool {
	if tu.ID <= t.priorFailure || tu.Status != "failed" {
		return false
	}
	if n := len(t.turns); n > 0 && tu.ID < t.turns[n-1].id {
		return false
	}
	ts := t.turnAt(tu.ID)
	if ts.status != "" && ts.status != "inProgress" {
		return false
	}
	ts.finish(tu)
	return true
}

func (t *transcript) resumedAfterFailure() {
	if n := len(t.turns); n > 0 && t.turns[n-1].status == "failed" {
		t.priorFailure = t.turns[n-1].id
	}
}

// live records an item as an event told of it: one the transcript lacks is
// added, an unfinished one is replaced, and a finished one is kept.
func (t *transcript) live(turnID string, it item, now time.Time) {
	if turnID == "" || it.ID == "" {
		return
	}
	ts := t.turnAt(turnID)
	if ts == nil {
		return
	}
	for _, e := range ts.items {
		if e.item.ID == it.ID {
			if !e.item.finished() {
				e.item = it
			}
			if e.item.finished() {
				e.told = ""
			}
			return
		}
	}
	ts.items = append(ts.items, &entry{item: it, seen: now})
}

// readEntry is one item of a catch-up read.
type readEntry struct {
	turnID string
	item   item
}

// merge lays a catch-up read, oldest first, over what live events have told,
// requested being when the read was asked for. An item the transcript lacks
// is added; an unfinished one is replaced by a finished copy and a finished
// one is never replaced. An item the read lacks is kept when it arrived
// after the read was asked for, or belongs to a turn at least as new as the
// newest the read has. Within a turn the read's order stands for the items it
// has, and items only seen live follow in the order they arrived.
func (t *transcript) merge(read []readEntry, requested time.Time) {
	if len(read) == 0 {
		return
	}
	newest := ""
	byTurn := map[string][]item{}
	var order []string
	for _, r := range read {
		if r.turnID == "" || r.item.ID == "" {
			continue
		}
		if _, ok := byTurn[r.turnID]; !ok {
			order = append(order, r.turnID)
		}
		byTurn[r.turnID] = append(byTurn[r.turnID], r.item)
		newest = max(newest, r.turnID)
	}
	held := map[string]*entry{}
	for _, ts := range t.turns {
		for _, e := range ts.items {
			held[e.item.ID] = e
		}
	}
	keep := func(ts *turnState, e *entry) bool {
		return ts.id >= newest || (!e.seen.IsZero() && e.seen.After(requested))
	}
	var turns []*turnState
	for _, ts := range t.turns {
		if _, inRead := byTurn[ts.id]; inRead {
			continue
		}
		kept := &turnState{id: ts.id, startedAt: ts.startedAt, status: ts.status, err: ts.err}
		for _, e := range ts.items {
			if keep(ts, e) {
				kept.items = append(kept.items, e)
			}
		}
		if len(kept.items) > 0 || ts.id >= newest {
			turns = append(turns, kept)
		}
	}
	for _, id := range order {
		var was *turnState
		for _, ts := range t.turns {
			if ts.id == id {
				was = ts
			}
		}
		ts := &turnState{id: id}
		if was != nil {
			ts.startedAt, ts.status, ts.err = was.startedAt, was.status, was.err
		}
		inRead := map[string]bool{}
		for _, it := range byTurn[id] {
			inRead[it.ID] = true
			if e := held[it.ID]; e != nil {
				if !e.item.finished() {
					e.item = it
				}
				ts.items = append(ts.items, e)
				continue
			}
			ts.items = append(ts.items, &entry{item: it})
		}
		if was != nil {
			for _, e := range was.items {
				if !inRead[e.item.ID] && keep(ts, e) {
					ts.items = append(ts.items, e)
				}
			}
		}
		turns = append(turns, ts)
	}
	slices.SortStableFunc(turns, func(a, b *turnState) int { return compare(a.id, b.id) })
	if len(turns) > keptTurns {
		turns = turns[len(turns)-keptTurns:]
	}
	t.turns = turns
}

// at is when an item happened: its own start where it has one; for a turn's
// first prompt with none, the turn's start; otherwise when it arrived live,
// or failing that the nearest earlier time the turn records. Zero when none
// of those is known.
func (ts *turnState) at(i int) time.Time {
	e := ts.items[i]
	if at := unixMilli(e.item.StartedAtMs); !at.IsZero() {
		return at
	}
	if e.item.Type == itemUser && ts.firstPrompt(i) && !ts.startedAt.IsZero() {
		return ts.startedAt
	}
	if !e.seen.IsZero() {
		return e.seen
	}
	for j := i - 1; j >= 0; j-- {
		if at := unixMilli(ts.items[j].item.StartedAtMs); !at.IsZero() {
			return at
		}
		if !ts.items[j].seen.IsZero() {
			return ts.items[j].seen
		}
	}
	return ts.startedAt
}

func (ts *turnState) firstPrompt(i int) bool {
	for j := range i {
		if ts.items[j].item.Type == itemUser {
			return false
		}
	}
	return true
}

// said is what a transcript shows of a session's latest exchange.
type said struct {
	prompt    string
	promptAt  time.Time
	said      []string
	reply     string
	active    time.Time
	compacted *hub.Compaction
	failed    bool
	failure   string
}

// view computes what the transcript says of the latest exchange: the latest
// prompt, everything the agent said after it, its final answer, and the
// latest compaction.
func (t *transcript) view() said {
	var v said
	latestTurn, latestItem := -1, -1
	for ti := len(t.turns) - 1; ti >= 0 && latestTurn < 0; ti-- {
		ts := t.turns[ti]
		for ii := len(ts.items) - 1; ii >= 0; ii-- {
			if ts.items[ii].item.Type == itemUser {
				latestTurn, latestItem = ti, ii
				break
			}
		}
	}
	for ti, ts := range t.turns {
		for ii, e := range ts.items {
			if at := ts.at(ii); at.After(v.active) {
				v.active = at
			}
			if e.item.Type == itemCompaction && e.item.finished() {
				v.compacted = &hub.Compaction{ID: e.item.ID, At: ts.at(ii)}
			}
			if latestTurn < 0 || ti < latestTurn || (ti == latestTurn && ii < latestItem) {
				continue
			}
			if ti == latestTurn && ii == latestItem {
				v.prompt, v.promptAt = e.item.text(), ts.at(ii)
				continue
			}
			if e.item.Type == itemAgent && e.item.Text != "" {
				v.said = append(v.said, e.item.Text)
				if str(e.item.Phase) == phaseFinal {
					v.reply = e.item.Text
				}
			}
		}
	}
	if n := len(t.turns); n > 0 && t.turns[n-1].status == "failed" && t.turns[n-1].id > t.priorFailure {
		v.failed, v.failure = true, t.turns[n-1].err
	}
	return v
}

// latestPromptSeen reports whether the newest-first entries of a catch-up
// read so far reach back to a prompt, which is as far as a read need go.
func latestPromptSeen(read []readEntry) bool {
	for _, r := range read {
		if r.item.Type == itemUser {
			return true
		}
	}
	return false
}

// hasClient reports whether the transcript holds a prompt sent under the
// client id given.
func (t *transcript) hasClient(id string) bool {
	for _, ts := range t.turns {
		for _, e := range ts.items {
			if e.item.Type == itemUser && str(e.item.ClientID) == id {
				return true
			}
		}
	}
	return false
}

// find returns the item with id, if the transcript holds it.
func (t *transcript) find(id string) (item, bool) {
	for _, ts := range t.turns {
		for _, e := range ts.items {
			if e.item.ID == id {
				return e.item, true
			}
		}
	}
	return item{}, false
}
