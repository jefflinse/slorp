package codex

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// ownership is whose a thread is, as the loop alone decides.
type ownership int

const (
	// observed is someone else's session, on show.
	observed ownership = iota
	// candidate is a thread first heard of while a Start is unaccounted
	// for, held until it is.
	candidate
	// reserved is one a Start or Reopen owns and has not finished with.
	reserved
	// managed is one Slorp started or reopened and owns.
	managed
	// releasing is one a Stop is letting go of.
	releasing
	// released is one Slorp has let go of, until Codex shows what became
	// of it.
	released
	// child is a subagent's thread, which feeds its root.
	child
	// helper is an ephemeral thread, such as the one that writes a title.
	helper
)

// shown reports whether a thread of this ownership is a session on the page.
func (o ownership) shown() bool { return o == observed || o == managed }

type subscription int

const (
	unsubscribed subscription = iota
	subscribing
	subscribed
	unsubscribing
)

// record is what the loop knows of one thread.
type record struct {
	id  string
	own ownership
	// epoch changes when the thread's ownership or lifetime does, and a
	// result computed under another is dropped.
	epoch int
	// created is the event sequence when the record was made.
	created uint64
	meta    thread
	// refreshed is the connection generation the record was last confirmed
	// on; it is told to the hub only once refreshed on the current one.
	refreshed int

	sub      subscription
	subRetry time.Time
	linger   time.Time

	tx transcript
	// heard is the turn whose start was heard on the current subscription,
	// nil when none was.
	heard *heardTurn
	// ends are the turns heard ending and not yet filed, the earliest first,
	// and endsHeard the ids of the last turns heard ending.
	ends       []*ending
	endsHeard  []string
	usage      *tokenUsage
	catchingUp bool
	// failureRead invalidates a turn lookup when the thread moves on.
	failureRead int
	// blocked is set when a catch-up read went unanswered, and cleared when
	// the thread next changes: the read is not repeated until then.
	blocked   bool
	rereading bool
	rereadAt  time.Time

	// parent is a child's parent thread; children are a root's.
	parent   string
	children []string

	// job and token are a managed thread's.
	job, token string
	// releasedAt is when a released thread's subscription was confirmed gone.
	releasedAt time.Time
	// op is the operation holding the thread's slot, nil when none is, and
	// waiting those waiting for it.
	op      *operation
	waiting []func()
	// reopening is set while a Reopen waits on its resume, and contested
	// once another client is seen resuming or working on the thread first.
	reopening, contested bool

	requests   *queue
	childState *childState
}

func (r *record) loaded() bool { return r.meta.Status.Type != statusNotLoaded }

// scan is one roster: the loaded threads listed, then each read.
type scan struct {
	seq     uint64
	listed  map[string]bool
	reads   int
	initial bool
}

// touch notes that something happened to a thread's lifecycle or metadata.
func (a *Adapter) touch(id string) {
	a.seq++
	a.touched[id] = a.seq
}

func (a *Adapter) startScan(initial bool) {
	s := &scan{seq: a.seq, listed: map[string]bool{}, initial: initial}
	a.scan, a.rosterAt = s, time.Now()
	a.listPage(s, nil)
}

func (a *Adapter) listPage(s *scan, cursor *string) {
	params := map[string]any{}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	a.call("thread/loaded/list", params, func(raw json.RawMessage, err error) {
		if a.scan != s {
			return
		}
		var l loadedList
		if err == nil {
			err = json.Unmarshal(raw, &l)
		}
		if err != nil {
			a.scan = nil
			if s.initial {
				a.lose(err)
			}
			return
		}
		for _, id := range l.Data {
			s.listed[id] = true
		}
		if l.NextCursor != nil && *l.NextCursor != "" {
			a.listPage(s, l.NextCursor)
			return
		}
		for id := range s.listed {
			s.reads++
			a.read(id, func(th thread, err error) {
				if a.scan != s {
					return
				}
				switch {
				case err == nil:
					a.learn(th)
				case errors.Is(err, errStale):
					a.reread(id)
				case notLoaded(err):
					s.listed[id] = false
				}
				if s.reads--; s.reads == 0 {
					a.reconcile(s)
				}
			})
		}
		if s.reads == 0 {
			a.reconcile(s)
		}
	})
}

// reconcile settles every record the scan can decide: one not listed that
// nothing happened to since the list was asked for, and that was there
// before it, is gone.
func (a *Adapter) reconcile(s *scan) {
	a.scan = nil
	for id, r := range a.threads {
		if r.created > s.seq || a.touched[id] > s.seq || s.listed[id] {
			continue
		}
		switch r.own {
		case candidate, reserved, releasing:
			continue
		}
		a.gone(r)
	}
	if s.initial {
		a.scanned = true
		for _, r := range a.threads {
			a.catchup(r)
			a.update(r)
		}
	}
}

// read reads a thread's metadata. The answer is errStale when something
// happened to the thread between asking and the answer.
func (a *Adapter) read(id string, done func(thread, error)) {
	asked := a.touched[id]
	a.call("thread/read", map[string]any{"threadId": id, "includeTurns": false}, func(raw json.RawMessage, err error) {
		if err != nil {
			done(thread{}, err)
			return
		}
		if a.touched[id] != asked {
			done(thread{}, errStale)
			return
		}
		var res readResult
		if err := json.Unmarshal(raw, &res); err != nil || res.Thread.ID != id {
			done(thread{}, errors.New("codex: thread/read gave another thread"))
			return
		}
		done(res.Thread, nil)
	})
}

// reread reads a thread again once something has overtaken a read of it:
// one read at a time, and no more often than once a second.
func (a *Adapter) reread(id string) {
	r := a.threads[id]
	if r == nil || r.rereading {
		return
	}
	r.rereading = true
	wait := time.Until(r.rereadAt)
	time.AfterFunc(max(0, wait), func() {
		a.post(func() {
			if a.threads[id] != r {
				return
			}
			r.rereadAt = time.Now().Add(time.Second)
			a.read(id, func(th thread, err error) {
				r.rereading = false
				if a.threads[id] != r {
					return
				}
				switch {
				case err == nil:
					a.learn(th)
				case errors.Is(err, errStale):
					a.reread(id)
				}
			})
		})
	})
}

// heldLimit bounds how many messages are held for one thread being read.
const heldLimit = 2000

// keep keeps a message about a thread Slorp has no record of until the
// thread is read, and reads it.
func (a *Adapter) keep(id string, m message) {
	if len(a.held[id]) < heldLimit {
		a.held[id] = append(a.held[id], m)
	}
	a.find(id)
}

// find reads a thread Slorp has heard of only by id and admits it, then
// handles what was held for it, in the order it came.
func (a *Adapter) find(id string) {
	if a.finding[id] || a.threads[id] != nil {
		return
	}
	a.finding[id] = true
	gen := a.gen
	a.read(id, func(th thread, err error) {
		delete(a.finding, id)
		if a.gen != gen {
			return
		}
		switch {
		case err == nil:
			a.learn(th)
			held := a.held[id]
			delete(a.held, id)
			for _, m := range held {
				if m.isRequest() {
					a.request(m)
				} else {
					a.notification(m)
				}
			}
		case errors.Is(err, errStale):
			a.find(id)
		default:
			delete(a.held, id)
		}
	})
}

// learn records what Codex says a thread is, admitting it when new.
func (a *Adapter) learn(th thread) *record {
	r := a.threads[th.ID]
	fresh := r == nil
	if fresh {
		r = &record{id: th.ID, created: a.seq, requests: &queue{}}
		r.own, r.parent = a.admission(th)
		a.threads[th.ID] = r
		if r.own == child {
			if p := a.threads[r.parent]; p != nil && !slices.Contains(p.children, r.id) {
				p.children = append(p.children, r.id)
			}
		}
	}
	catchFailure := th.Status.Type == statusSystemError && (r.refreshed != a.gen || r.meta.Status.Type != statusSystemError)
	r.statusChanged(th.Status)
	r.meta, r.refreshed = th, a.gen
	if catchFailure {
		a.catchFailure(r)
	}
	if fresh {
		a.catchup(r)
	}
	a.update(r)
	return r
}

// admission decides whose a thread Slorp has no record of is.
func (a *Adapter) admission(th thread) (ownership, string) {
	switch {
	case th.Ephemeral:
		return helper, ""
	case str(th.ParentThreadID) != "":
		return child, str(th.ParentThreadID)
	case a.launches.holding():
		return candidate, ""
	}
	return observed, ""
}

// root is the session a thread's events belong to: itself, or the root its
// parents lead to.
func (a *Adapter) root(r *record) *record {
	for seen := 0; r != nil && r.own == child && seen < 16; seen++ {
		r = a.threads[r.parent]
	}
	return r
}

// gone drops a record whose thread has closed or is no longer loaded.
func (a *Adapter) gone(r *record) {
	switch r.own {
	case observed:
		a.Hub.Left(Agent, r.id)
	case managed:
		a.Hub.CloseManaged(r.token)
	}
	a.requestsGone(r)
	r.epoch++
	delete(a.threads, r.id)
	for _, next := range r.waiting {
		a.soon(next)
	}
	r.waiting = nil
	if p := a.threads[r.parent]; p != nil {
		p.children = slices.DeleteFunc(p.children, func(id string) bool { return id == r.id })
	}
}

func (a *Adapter) disconnected(r *record) {
	r.sub, r.linger, r.catchingUp, r.rereading, r.heard = unsubscribed, time.Time{}, false, false, nil
	a.requestsGone(r)
	switch r.own {
	case reserved, releasing:
		if r.own == releasing && r.token != "" {
			a.Hub.CloseManaged(r.token)
		}
		r.own, r.releasedAt = released, time.Now()
		r.epoch++
	case candidate:
		delete(a.threads, r.id)
	}
}

// grace closes the managed sessions no connection has accounted for within
// Silence of losing the app server.
func (a *Adapter) grace(now time.Time) {
	if a.c != nil && a.scanned {
		return
	}
	if a.lostAt.IsZero() || now.Sub(a.lostAt) < a.Silence {
		return
	}
	for _, r := range a.threads {
		if r.own == managed {
			a.gone(r)
		}
	}
}

// notification handles one event from the app server.
func (a *Adapter) notification(m message) {
	now := time.Now()
	switch m.Method {
	case "thread/started":
		var ev threadEvent
		if json.Unmarshal(m.Params, &ev) != nil || ev.Thread.ID == "" {
			return
		}
		a.touch(ev.Thread.ID)
		a.learn(ev.Thread)
	case "thread/status/changed":
		var ev statusEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		a.touch(ev.ThreadID)
		r := a.threads[ev.ThreadID]
		if r == nil {
			a.find(ev.ThreadID)
			return
		}
		catchFailure := ev.Status.Type == statusSystemError && r.meta.Status.Type != statusSystemError && r.sub != subscribed
		r.statusChanged(ev.Status)
		r.meta.Status, r.refreshed = ev.Status, a.gen
		if catchFailure {
			a.catchFailure(r)
		}
		a.changedThread(r)
		a.update(r)
	case "thread/name/updated":
		var ev nameEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		a.touch(ev.ThreadID)
		if r := a.threads[ev.ThreadID]; r != nil {
			r.meta.Name, r.refreshed = ev.ThreadName, a.gen
			a.update(r)
		}
	case "thread/settings/updated":
		var ev settingsEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		a.touch(ev.ThreadID)
		if r := a.threads[ev.ThreadID]; r != nil {
			if ev.ThreadSettings.Model != nil {
				r.meta.Model = *ev.ThreadSettings.Model
			}
			r.meta.ReasoningEffort = ev.ThreadSettings.ReasoningEffort
			a.update(r)
		}
	case "thread/closed":
		var ev threadIDEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		a.touch(ev.ThreadID)
		if r := a.threads[ev.ThreadID]; r != nil {
			a.closed(r)
		}
	case "turn/started", "turn/completed":
		var ev turnEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		r := a.heard(ev.ThreadID, m)
		if r == nil {
			return
		}
		if m.Method == "turn/started" {
			a.contest(r.id)
			r.tx.started(ev.Turn)
			if r.heard == nil || r.heard.id != ev.Turn.ID {
				r.heard = &heardTurn{id: ev.Turn.ID}
			}
		} else {
			r.tx.completed(ev.Turn, now)
			a.ended(r, ev.Turn, now)
		}
		a.subagentTurn(r, m.Method == "turn/completed", ev.Turn)
		a.update(r)
	case "item/started", "item/completed":
		var ev itemEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		r := a.heard(ev.ThreadID, m)
		if r == nil {
			return
		}
		r.tx.live(ev.TurnID, ev.Item, now)
		r.prompting(ev.TurnID, ev.Item)
		if m.Method == "item/started" {
			r.tx.begun(ev.TurnID, ev.Item, a.gen)
		}
		a.subagentItem(r, ev.Item)
		a.itemSeen(r, ev.Item)
		a.update(r)
	case "item/agentMessage/delta":
		var ev deltaEvent
		if json.Unmarshal(m.Params, &ev) == nil {
			a.told(ev)
		}
	case "thread/tokenUsage/updated":
		var ev usageEvent
		if json.Unmarshal(m.Params, &ev) != nil {
			return
		}
		if r := a.heard(ev.ThreadID, m); r != nil {
			r.usage = &ev.TokenUsage
			a.update(r)
		}
	case "account/rateLimits/updated":
		var ev rateLimitsEvent
		if json.Unmarshal(m.Params, &ev) == nil {
			a.limits(ev.RateLimits)
		}
	case "thread/goal/updated", "thread/goal/cleared":
		var ev threadIDEvent
		if json.Unmarshal(m.Params, &ev) == nil {
			a.contest(ev.ThreadID)
		}
	case "serverRequest/resolved":
		var ev resolvedEvent
		if json.Unmarshal(m.Params, &ev) == nil {
			a.resolved(ev)
		}
	}
}

// told passes a piece of an agent message on to the hub as it is written,
// for a session on the page and a message heard from its start on this
// connection. What the hub does not hold is sent whole, and a message grown
// longer than the hub holds is sent no more.
func (a *Adapter) told(ev deltaEvent) {
	r := a.threads[ev.ThreadID]
	if r == nil || !r.own.shown() || r.refreshed != a.gen || a.c == nil {
		return
	}
	var e *entry
	for _, being := range r.tx.telling(a.gen) {
		if being.item.ID == ev.ItemID {
			e = being
		}
	}
	if e == nil || e.mute {
		return
	}
	e.told += ev.Delta
	err := hub.ErrNotHeld
	if e.writes > 0 {
		err = a.Hub.Say(Agent, r.id, e.item.ID, e.writes, ev.Delta)
	}
	if errors.Is(err, hub.ErrNotHeld) {
		e.writes = 0
		err = a.Hub.Say(Agent, r.id, e.item.ID, 0, e.told)
	}
	switch {
	case err == nil:
		e.writes++
	case errors.Is(err, hub.ErrTooLong):
		e.mute, e.told = true, ""
	}
}

// heard returns the record of a thread a turn's event is about, marking it
// changed. For a thread Slorp has no record of, such as a subagent's, which
// has no thread/started, the event is held until the thread is read.
func (a *Adapter) heard(id string, m message) *record {
	r := a.threads[id]
	if r == nil {
		if id != "" {
			a.keep(id, m)
		}
		return nil
	}
	r.blocked = false
	if r.own.shown() || r.own == child {
		r.refreshed = a.gen
	}
	return r
}

// closed handles a thread Codex has unloaded.
func (a *Adapter) closed(r *record) {
	switch r.own {
	case releasing, reserved, candidate:
		// The operation holding it finds out for itself.
		r.meta.Status.Type = statusNotLoaded
		return
	}
	a.gone(r)
}

// update tells the hub what a record now says, and reconsiders what the
// loop does for it.
func (a *Adapter) update(r *record) {
	if root := a.root(r); root != nil && root != r {
		a.update(root)
		return
	}
	a.publish(r)
	a.follow(r, time.Now())
	a.show(r)
	a.sendReplies(r)
}

func (a *Adapter) publish(r *record) {
	if !r.own.shown() || r.refreshed != a.gen || a.c == nil {
		return
	}
	a.Hub.Apply(Agent, r.id, func(s *hub.Session) { a.fill(r, s) })
}

func (a *Adapter) heartbeat(r *record) {
	if a.scanned {
		a.publish(r)
	}
}

// fill sets a session's fields from what the record says.
func (a *Adapter) fill(r *record, s *hub.Session) {
	th := r.meta
	v := r.tx.view()
	s.Title = str(th.Name)
	if th.Cwd != "" {
		s.Cwd = th.Cwd
	}
	if th.GitInfo != nil {
		s.Branch = str(th.GitInfo.Branch)
	}
	if th.CreatedAt > 0 {
		s.StartedAt = time.Unix(th.CreatedAt, 0)
	}
	active := v.active
	if at := time.Unix(th.UpdatedAt, 0); th.UpdatedAt > 0 && at.After(active) {
		active = at
	}
	if active.After(s.ActiveAt) {
		s.ActiveAt = active
	}
	if s.Pending == nil {
		s.Status, s.WaitingFor = state(th.Status, v.failed, v.failure)
	}
	r.file(s)
	if v.prompt != "" {
		if !v.promptAt.Before(s.PromptAt) {
			s.LastPrompt, s.PromptAt = hub.PromptHead(v.prompt), v.promptAt
		}
		var dropped int
		s.Said, dropped = hub.Kept(v.said)
		s.SaidEarlier = dropped
		s.LastReply = hub.Tail(v.reply, hub.ReplyLimit)
	}
	telling := r.tx.telling(a.gen)
	s.Saying = slices.DeleteFunc(s.Saying, func(b hub.Saying) bool {
		return !slices.ContainsFunc(telling, func(e *entry) bool { return e.item.ID == b.Key })
	})
	s.Model, s.Reasoning = th.Model, str(th.ReasoningEffort)
	if r.usage != nil {
		s.ContextTokens = r.usage.Last.TotalTokens
		if r.usage.ModelContextWindow != nil {
			s.ContextWindow = *r.usage.ModelContextWindow
		}
	}
	s.Used = a.used(r)
	if v.compacted != nil {
		s.Compacted = v.compacted
	}
	a.fillSubagents(r, s)
}

// used is what a session's responses have taken: its own and every
// descendant's, which Codex does not count in its parent's.
func (a *Adapter) used(r *record) hub.Tokens {
	var t hub.Tokens
	if r.usage != nil {
		u := r.usage.Total
		t = hub.Tokens{In: max(0, u.InputTokens-u.CachedInputTokens), CacheRead: u.CachedInputTokens, CacheWrite: u.CacheWriteInputTokens, Out: u.OutputTokens}
	}
	for _, id := range r.children {
		if c := a.threads[id]; c != nil {
			u := a.used(c)
			t.In, t.CacheRead, t.CacheWrite, t.Out = t.In+u.In, t.CacheRead+u.CacheRead, t.CacheWrite+u.CacheWrite, t.Out+u.Out
		}
	}
	return t
}

func state(st threadStatus, failed bool, failure string) (hub.Status, string) {
	switch st.Type {
	case statusActive:
		switch {
		case st.has(flagApproval):
			return hub.Waiting, "permission prompt"
		case st.has(flagInput):
			return hub.Waiting, "question"
		}
		return hub.Working, ""
	}
	if failed || st.Type == statusSystemError {
		if reason := head(failure, 200); reason != "" {
			return hub.Failed, reason
		}
		return hub.Failed, "Codex reported a system error"
	}
	return hub.Idle, ""
}

func head(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func (r *record) statusChanged(next threadStatus) {
	if r.meta.Status.Type != statusSystemError || next.Type == statusSystemError {
		return
	}
	r.failureRead++
	if next.Type == statusActive {
		r.tx.resumedAfterFailure()
	}
}

// wants reports whether Slorp needs a subscription to a thread: while it is
// working, has a request unresolved, is managed, has a reply waiting to go,
// or a catch-up read is under way.
func (a *Adapter) wants(r *record) bool {
	return r.meta.Status.Type == statusActive || r.requests.len() > 0 || r.own == managed || a.replyWaiting(r) || r.catchingUp
}

// follow moves a thread's subscription one step toward what Slorp wants of
// it, one subscribe or unsubscribe at a time.
func (a *Adapter) follow(r *record, now time.Time) {
	if a.c == nil || !a.scanned || !r.own.shown() || r.op != nil && r.op.holdsSubscription {
		return
	}
	switch r.sub {
	case unsubscribed:
		r.linger = time.Time{}
		if !a.wants(r) || !r.loaded() || now.Before(r.subRetry) {
			return
		}
		r.sub = subscribing
		a.call("thread/resume", map[string]any{"threadId": r.id, "excludeTurns": true}, func(raw json.RawMessage, err error) {
			if a.threads[r.id] != r || r.sub != subscribing {
				return
			}
			if err != nil {
				r.sub = unsubscribed
				r.subRetry = time.Now().Add(5 * time.Second)
				if notYet(err) {
					r.subRetry = time.Now().Add(time.Second)
				}
				return
			}
			r.sub = subscribed
			var res startResult
			if json.Unmarshal(raw, &res) == nil && res.Thread.ID == r.id {
				r.meta.Model, r.meta.ReasoningEffort = res.Thread.Model, res.Thread.ReasoningEffort
			}
			a.catchup(r)
			a.update(r)
		})
	case subscribed:
		if a.wants(r) {
			r.linger = time.Time{}
			return
		}
		if r.linger.IsZero() {
			r.linger = now.Add(a.Linger)
			return
		}
		if now.Before(r.linger) {
			return
		}
		a.unsubscribe(r, func(string, error) {})
	}
}

// unsubscribe ends Slorp's subscription to a thread and reports the app
// server's answer: unsubscribed, notSubscribed or notLoaded.
func (a *Adapter) unsubscribe(r *record, done func(string, error)) {
	r.sub, r.heard = unsubscribing, nil
	a.call("thread/unsubscribe", map[string]any{"threadId": r.id}, func(raw json.RawMessage, err error) {
		var res unsubscribeResult
		if err == nil {
			err = json.Unmarshal(raw, &res)
		}
		if a.threads[r.id] == r && r.sub == unsubscribing {
			r.sub = unsubscribed
			if err == nil {
				a.follow(r, time.Now())
			}
		}
		done(res.Status, err)
	})
}

// catchFailure reads the latest turn when Slorp finds a failed thread or
// misses the completion because it is still subscribing. The item pages
// used for transcript catch-up carry no turn status or error.
func (a *Adapter) catchFailure(r *record) {
	if !r.own.shown() {
		return
	}
	r.failureRead++
	read, epoch, gen := r.failureRead, r.epoch, a.gen
	params := map[string]any{"threadId": r.id, "itemsView": "summary", "sortDirection": "desc", "limit": 1}
	a.call("thread/turns/list", params, func(raw json.RawMessage, err error) {
		if err != nil || a.threads[r.id] != r || r.epoch != epoch || a.gen != gen ||
			r.failureRead != read || r.meta.Status.Type != statusSystemError {
			return
		}
		var p turnsPage
		if json.Unmarshal(raw, &p) == nil && len(p.Data) == 1 && r.tx.readFailure(p.Data[0]) {
			a.update(r)
		}
	})
}

// catchupPages is how many pages of items a catch-up read goes back.
const catchupPages = 5

// catchup reads a thread's latest items, back to its latest prompt, and
// lays them over what live events have told.
func (a *Adapter) catchup(r *record) {
	if a.c == nil || !a.scanned || !r.own.shown() || r.catchingUp || r.blocked {
		return
	}
	r.catchingUp = true
	requested, epoch, gen := time.Now(), r.epoch, a.gen
	var got []readEntry
	var page func(cursor json.RawMessage, n int)
	page = func(cursor json.RawMessage, n int) {
		params := map[string]any{"threadId": r.id, "sortDirection": "desc", "limit": 20}
		if len(cursor) > 0 && string(cursor) != "null" {
			params["cursor"] = cursor
		}
		a.call("thread/items/list", params, func(raw json.RawMessage, err error) {
			if a.threads[r.id] != r {
				return
			}
			current := r.epoch == epoch && a.gen == gen
			var p itemsPage
			if err == nil {
				err = json.Unmarshal(raw, &p)
			}
			if err != nil || !current {
				r.catchingUp = false
				if errors.Is(err, errTimeout) {
					r.blocked = true
				}
				return
			}
			for _, e := range p.Data {
				got = append(got, readEntry{turnID: e.TurnID, item: e.Item})
			}
			more := len(p.NextCursor) > 0 && string(p.NextCursor) != "null" && len(p.Data) > 0
			if more && !latestPromptSeen(got) && n < catchupPages {
				page(p.NextCursor, n+1)
				return
			}
			slices.Reverse(got)
			r.tx.merge(got, requested)
			r.catchingUp = false
			a.settleUnsure(r)
			for _, e := range got {
				a.itemSeen(r, e.item)
			}
			a.update(r)
		})
	}
	page(nil, 1)
}

// changedThread handles what a status change means beyond the fields.
func (a *Adapter) changedThread(r *record) {
	if r.meta.Status.Type == statusActive {
		r.blocked = false
	}
	a.released(r)
}
