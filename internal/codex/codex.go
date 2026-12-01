// Package codex follows the Codex sessions on this machine through the
// shared app server Codex's terminal runs on, as one more client of it.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/jefflinse/slorp/internal/hub"
)

// Agent is the name the hub knows Codex sessions by.
const Agent = "codex"

// clientName is what Slorp calls itself to the app server.
const clientName = "slorp"

// Adapter keeps the hub's Codex sessions as the app server has them. All of
// its state belongs to the goroutine running Run, which makes every hub
// change it makes; other goroutines only compute or wait, and post what
// they found to it.
type Adapter struct {
	Hub *hub.Hub
	// Bin is the Codex executable. Empty turns Codex off.
	Bin string
	// CodexHome is Codex's home directory, where its control socket is.
	CodexHome string
	// Version is the Slorp version given to the app server.
	Version string
	// Interval is how often the adapter looks for the app server, and how
	// often it tells the hub its sessions are still open.
	Interval time.Duration
	// Settle is how long the adapter waits after the app server's socket
	// appears before connecting, so that a terminal starting it connects
	// first and names it. Roster is how often the loaded threads are listed
	// again; Linger how long a subscription Slorp no longer needs is held;
	// Silence how long a session goes unheard before it is dropped; Unload
	// how long after its last subscriber leaves Codex unloads a thread.
	Settle, Roster, Linger, Silence, Unload time.Duration
	// CallTimeout bounds every call to the app server.
	CallTimeout time.Duration

	// socket, when set, is the control socket in place of CodexHome's.
	socket string

	once    sync.Once
	in      chan inbound
	posts   chan func()
	stopped chan struct{}

	// Everything below belongs to the loop.
	c          *conn
	gen        int
	dialing    bool
	seenAt     time.Time
	lostAt     time.Time
	daemon     string
	cliVersion string
	lastErr    string
	nextID     int64
	calls      map[int64]*call
	later      []func()
	seq        uint64
	touched    map[string]uint64
	threads    map[string]*record
	finding    map[string]bool
	held       map[string][]message
	scan       *scan
	scanned    bool
	rosterAt   time.Time
	foundBin   bool
	binAt      time.Time
	plugin     hub.Plugin
	launches   launchGate
	spawns     map[string]spawned
	revision   int64
	unsure     map[string]string
	// sent are the client ids Slorp has given the messages it sent, the
	// latest sentKept of them, and sentOrder the same, the oldest first.
	sent      map[string]bool
	sentOrder []string
	// began is when Run began.
	began time.Time
}

type call struct {
	method   string
	deadline time.Time
	done     func(json.RawMessage, error)
}

var (
	errTimeout = errors.New("codex: no answer in time")
	errStale   = errors.New("codex: overtaken by an event")
	errOff     = errors.New("codex: turned off")
)

func (a *Adapter) init() {
	a.once.Do(func() {
		a.in = make(chan inbound)
		a.posts = make(chan func(), 64)
		a.stopped = make(chan struct{})
		a.calls = map[int64]*call{}
		a.touched = map[string]uint64{}
		a.threads = map[string]*record{}
		a.finding = map[string]bool{}
		a.held = map[string][]message{}
		a.spawns = map[string]spawned{}
		a.unsure = map[string]string{}
		a.sent = map[string]bool{}
		def := func(d *time.Duration, v time.Duration) {
			if *d <= 0 {
				*d = v
			}
		}
		def(&a.Interval, 2*time.Second)
		def(&a.Settle, 5*time.Second)
		def(&a.Roster, 30*time.Second)
		def(&a.Linger, 5*time.Second)
		def(&a.Silence, 30*time.Second)
		def(&a.Unload, 60*time.Second)
		def(&a.CallTimeout, 30*time.Second)
	})
}

// Socket is the app server's control socket.
func (a *Adapter) Socket() string {
	if a.socket != "" {
		return a.socket
	}
	return filepath.Join(a.CodexHome, "app-server-control", "app-server-control.sock")
}

// Run follows the app server until ctx ends.
func (a *Adapter) Run(ctx context.Context) {
	a.init()
	a.began = time.Now()
	defer close(a.stopped)
	changes, end := a.Hub.Subscribe()
	defer end()
	t := time.NewTicker(a.Interval)
	defer t.Stop()
	a.tick(time.Now())
	for {
		select {
		case <-ctx.Done():
			if a.c != nil {
				a.c.close()
			}
			return
		case f := <-a.in:
			a.receive(f)
		case fn := <-a.posts:
			fn()
		case <-changes:
			a.changed()
		case now := <-t.C:
			a.tick(now)
		}
		a.drain()
	}
}

// post runs fn on the loop, and reports false when the loop has ended.
func (a *Adapter) post(fn func()) bool {
	a.init()
	select {
	case a.posts <- fn:
		return true
	case <-a.stopped:
		return false
	}
}

// do runs fn on the loop and waits for it, or for ctx.
func (a *Adapter) do(ctx context.Context, fn func()) error {
	done := make(chan struct{})
	if !a.post(func() { fn(); close(done) }) {
		return errors.New("codex: Slorp is shutting down")
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Adapter) deliver(f inbound) {
	select {
	case a.in <- f:
	case <-a.stopped:
	}
}

// soon runs fn on the loop once the current step is done.
func (a *Adapter) soon(fn func()) { a.later = append(a.later, fn) }

func (a *Adapter) drain() {
	for len(a.later) > 0 {
		fn := a.later[0]
		a.later = a.later[1:]
		fn()
	}
}

func (a *Adapter) off() bool { return a.Bin == "" || a.Hub.Settings().CodexOff }

func (a *Adapter) tick(now time.Time) {
	a.status(now)
	if a.off() {
		if a.c != nil {
			a.lose(errOff)
		}
	} else if a.c == nil {
		a.connect(now)
	} else {
		a.expire(now)
		if a.scanned && a.scan == nil && now.Sub(a.rosterAt) >= a.Roster {
			a.startScan(false)
		}
		for _, r := range a.threads {
			a.follow(r, now)
			a.heartbeat(r)
		}
		a.clocks(now)
	}
	a.grace(now)
	a.Hub.Retire(Agent, a.Silence)
}

// connect dials the app server once its socket has been there for Settle.
func (a *Adapter) connect(now time.Time) {
	path := a.Socket()
	if _, err := os.Stat(path); err != nil {
		a.seenAt = time.Time{}
		return
	}
	if a.seenAt.IsZero() {
		a.seenAt = now
	}
	if a.dialing || now.Sub(a.seenAt) < a.Settle {
		return
	}
	a.dialing = true
	go func() {
		// The control socket is a link into a short directory of Codex's
		// own; dialing the target keeps within the length a socket path may
		// have, which a long Codex home exceeds.
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			target = path
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ws, err := dial(ctx, target)
		cancel()
		if !a.post(func() {
			a.dialing = false
			if err != nil {
				if err.Error() != a.lastErr {
					slog.Info("cannot connect to the Codex app server", "socket", path, "error", err)
				}
				a.lastErr = err.Error()
				return
			}
			if a.off() || a.c != nil {
				ws.CloseNow()
				return
			}
			a.connected(ws)
		}) && ws != nil {
			ws.CloseNow()
		}
	}()
}

func (a *Adapter) connected(ws *websocket.Conn) {
	a.gen++
	a.c = start(a.gen, ws, a.deliver)
	a.scanned, a.scan, a.lastErr = false, nil, ""
	info := map[string]any{"name": clientName, "title": "Slorp", "version": cmp.Or(a.Version, "dev")}
	a.call("initialize", map[string]any{"clientInfo": info, "capabilities": map[string]any{}}, func(raw json.RawMessage, err error) {
		if err != nil {
			a.lose(fmt.Errorf("codex: initialize: %w", err))
			return
		}
		var res initializeResult
		_ = json.Unmarshal(raw, &res)
		a.daemon, a.cliVersion = agentOf(res.UserAgent)
		a.notify("initialized", map[string]any{})
		slog.Info("connected to the Codex app server", "daemon", a.daemon, "version", a.cliVersion)
		a.startScan(true)
		a.call("account/rateLimits/read", nil, func(raw json.RawMessage, err error) {
			if err != nil {
				return
			}
			var res rateLimitsEvent
			if json.Unmarshal(raw, &res) == nil {
				a.limits(res.RateLimits)
			}
		})
	})
}

// lose ends the connection: every call still waiting fails, and what the
// connection held goes with it.
func (a *Adapter) lose(err error) {
	if a.c == nil {
		return
	}
	if err != nil && !errors.Is(err, errOff) {
		a.lastErr = err.Error()
		slog.Info("lost the Codex app server", "error", err)
	}
	a.c.close()
	a.c, a.lostAt, a.scan, a.scanned = nil, time.Now(), nil, false
	a.held, a.finding = map[string][]message{}, map[string]bool{}
	calls := a.calls
	a.calls = map[int64]*call{}
	for _, c := range calls {
		a.soon(func() { c.done(nil, errClosed) })
	}
	for _, r := range a.threads {
		a.disconnected(r)
	}
	a.launches.disconnected()
}

func (a *Adapter) call(method string, params any, done func(json.RawMessage, error)) {
	if a.c == nil {
		a.soon(func() { done(nil, errClosed) })
		return
	}
	a.nextID++
	id := a.nextID
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	a.calls[id] = &call{method: method, deadline: time.Now().Add(a.CallTimeout), done: done}
	if err := a.c.send(msg); err != nil {
		delete(a.calls, id)
		a.soon(func() { done(nil, err) })
		a.lose(err)
	}
}

func (a *Adapter) notify(method string, params any) {
	if a.c != nil {
		if err := a.c.send(map[string]any{"method": method, "params": params}); err != nil {
			a.lose(err)
		}
	}
}

// respond answers a request the app server made.
func (a *Adapter) respond(id json.RawMessage, result any) {
	if a.c != nil {
		if err := a.c.send(map[string]any{"id": id, "result": result}); err != nil {
			a.lose(err)
		}
	}
}

func (a *Adapter) expire(now time.Time) {
	for id, c := range a.calls {
		if now.After(c.deadline) {
			delete(a.calls, id)
			a.soon(func() { c.done(nil, errTimeout) })
		}
	}
}

func (a *Adapter) receive(f inbound) {
	if a.c == nil || f.gen != a.gen {
		return
	}
	switch {
	case f.err != nil:
		a.lose(f.err)
	case f.oversized:
		slog.Warn("Codex sent a message larger than Slorp keeps; it was dropped", "limit", messageLimit)
	case f.msg.isResponse():
		id, ok := f.msg.callID()
		c := a.calls[id]
		if !ok || c == nil {
			return
		}
		delete(a.calls, id)
		var err error
		if f.msg.Error != nil {
			err = f.msg.Error
		}
		c.done(f.msg.Result, err)
	case f.msg.isRequest():
		a.request(f.msg)
	case f.msg.isNotification():
		a.notification(f.msg)
	}
}

// status tells the hub how Codex stands, for Settings.
func (a *Adapter) status(now time.Time) {
	if a.Bin == "" {
		return
	}
	if now.Sub(a.binAt) >= 30*time.Second {
		_, err := exec.LookPath(a.Bin)
		a.foundBin, a.binAt = err == nil, now
	}
	p := hub.Plugin{Installed: a.foundBin || a.c != nil, Enabled: !a.off(), Running: a.c != nil && a.scanned}
	if p.Running {
		p.Version, p.Daemon = a.cliVersion, a.daemon
	} else if p.Enabled && a.lastErr != "" && a.seenAt.IsZero() == false {
		p.Error = a.lastErr
	}
	if p != a.plugin {
		a.plugin = p
		a.Hub.SetPlugin(Agent, p)
	}
}

// limits tells the hub the account's usage windows.
func (a *Adapter) limits(rl rateLimits) {
	var windows []hub.Limit
	for _, w := range []*rateLimitWindow{rl.Primary, rl.Secondary} {
		if w == nil {
			continue
		}
		l := hub.Limit{Kind: windowKind(w.WindowDurationMins), PercentUsed: max(0, w.UsedPercent)}
		if w.ResetsAt != nil && *w.ResetsAt > 0 {
			l.ResetsAt = time.Unix(*w.ResetsAt, 0)
		}
		windows = append(windows, l)
	}
	if len(windows) > 0 {
		a.Hub.SetLimits(Agent, time.Now(), windows)
	}
}

func windowKind(mins *int) string {
	if mins == nil {
		return "window"
	}
	switch m := *mins; {
	case m == 300:
		return "five_hour"
	case m == 10080:
		return "seven_day"
	case m%1440 == 0:
		return fmt.Sprintf("%dd", m/1440)
	case m%60 == 0:
		return fmt.Sprintf("%dh", m/60)
	default:
		return fmt.Sprintf("%dm", m)
	}
}
