package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/testdb"
)

// fake is an app server that plays what a test scripts, in the order it
// scripts it, on a temporary Unix socket.
type fake struct {
	t     *testing.T
	path  string
	ln    net.Listener
	conns chan *peer
}

// peer is one client connection to the fake.
type peer struct {
	t    *testing.T
	ws   *websocket.Conn
	mu   sync.Mutex
	got  []message
	more chan struct{}
	done chan struct{}
	ids  int
}

func newFake(t *testing.T) *fake {
	t.Helper()
	dir, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fake{t: t, path: filepath.Join(dir, "s"), conns: make(chan *peer, 4)}
	f.listen()
	return f
}

func (f *fake) listen() {
	ln, err := net.Listen("unix", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ln = ln
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ws.SetReadLimit(-1)
		p := &peer{t: f.t, ws: ws, more: make(chan struct{}, 1), done: make(chan struct{})}
		f.conns <- p
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				close(p.done)
				return
			}
			var m message
			if json.Unmarshal(b, &m) == nil {
				p.mu.Lock()
				p.got = append(p.got, m)
				p.mu.Unlock()
				select {
				case p.more <- struct{}{}:
				default:
				}
			}
		}
	})}
	go srv.Serve(ln)
	f.t.Cleanup(func() { srv.Close() })
}

// stop closes the fake's socket, ending every connection.
func (f *fake) stop() {
	f.ln.Close()
	os.Remove(f.path)
}

// accept waits for the adapter to connect.
func (f *fake) accept() *peer {
	f.t.Helper()
	select {
	case p := <-f.conns:
		return p
	case <-time.After(5 * time.Second):
		f.t.Fatal("the adapter did not connect")
	}
	return nil
}

// ready waits for the adapter to finish its first roster.
func ready(t *testing.T, a *Adapter) {
	t.Helper()
	until(t, a, "the first roster", func() bool { return a.scanned })
}

// handshake answers the adapter's initialize as a daemon a terminal named.
func (p *peer) handshake() {
	p.t.Helper()
	m := p.expect("initialize")
	p.reply(m, map[string]any{"userAgent": "codex-tui/0.173.0 (Mac OS 15; arm64) xterm (codex-tui; 0.173.0)", "codexHome": "/x"})
	p.expect("initialized")
}

// connect handshakes and answers the first roster with threads.
func (p *peer) connect(threads ...map[string]any) {
	p.t.Helper()
	p.handshake()
	var ids []string
	for _, th := range threads {
		ids = append(ids, th["id"].(string))
	}
	p.reply(p.expect("thread/loaded/list"), map[string]any{"data": ids, "nextCursor": nil})
	for range threads {
		m := p.expect("thread/read")
		id := param(m, "threadId")
		for _, th := range threads {
			if th["id"] == id {
				p.reply(m, map[string]any{"thread": th})
			}
		}
	}
}

// working answers the adapter's first roster with id as a working thread,
// and its catch-up reads and subscription with nothing new.
func (p *peer) working(id string) {
	p.t.Helper()
	p.connect(th(id, "status", active()))
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	p.reply(p.expect("thread/resume"), map[string]any{"thread": th(id, "status", active())})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
}

// expect waits for the next message of method from the adapter, leaving
// any other for later.
func (p *peer) expect(method string) message {
	p.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		p.mu.Lock()
		for i, m := range p.got {
			if m.Method == method {
				p.got = append(p.got[:i:i], p.got[i+1:]...)
				p.mu.Unlock()
				return m
			}
		}
		p.mu.Unlock()
		select {
		case <-p.more:
		case <-deadline:
			p.mu.Lock()
			var saw []string
			for _, m := range p.got {
				saw = append(saw, m.Method)
			}
			p.mu.Unlock()
			p.t.Fatalf("no %s from the adapter; it sent %v", method, saw)
		}
	}
}

// expectFor waits for the next message of method about thread id.
func (p *peer) expectFor(method, id string) message {
	p.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		p.mu.Lock()
		for i, m := range p.got {
			if m.Method == method && param(m, "threadId") == id {
				p.got = append(p.got[:i:i], p.got[i+1:]...)
				p.mu.Unlock()
				return m
			}
		}
		p.mu.Unlock()
		select {
		case <-p.more:
		case <-deadline:
			p.t.Fatalf("no %s for %s from the adapter", method, id)
		}
	}
}

// quiet asserts the adapter sends no message of method for d.
func (p *peer) quiet(method string, d time.Duration) {
	p.t.Helper()
	deadline := time.After(d)
	for {
		p.mu.Lock()
		for _, m := range p.got {
			if m.Method == method {
				p.mu.Unlock()
				p.t.Fatalf("the adapter sent %s: %s", method, m.Params)
			}
		}
		p.mu.Unlock()
		select {
		case <-p.more:
		case <-deadline:
			return
		}
	}
}

// response waits for the adapter's answer to the server request id.
func (p *peer) response(id int) message {
	p.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		p.mu.Lock()
		for i, m := range p.got {
			if m.isResponse() && string(m.ID) == fmt.Sprint(id) {
				p.got = append(p.got[:i:i], p.got[i+1:]...)
				p.mu.Unlock()
				return m
			}
		}
		p.mu.Unlock()
		select {
		case <-p.more:
		case <-deadline:
			p.t.Fatalf("no answer to request %d", id)
		}
	}
}

// unanswered asserts the adapter answers none of the server requests ids
// for d.
func (p *peer) unanswered(d time.Duration, ids ...int) {
	p.t.Helper()
	deadline := time.After(d)
	for {
		p.mu.Lock()
		for _, m := range p.got {
			for _, id := range ids {
				if m.isResponse() && string(m.ID) == fmt.Sprint(id) {
					p.mu.Unlock()
					p.t.Fatalf("the adapter answered request %d: %s", id, m.Result)
				}
			}
		}
		p.mu.Unlock()
		select {
		case <-p.more:
		case <-deadline:
			return
		}
	}
}

func (p *peer) send(v any) {
	p.t.Helper()
	b, _ := json.Marshal(v)
	if err := p.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		p.t.Fatalf("writing to the adapter: %v", err)
	}
}

func (p *peer) reply(m message, result any) {
	p.t.Helper()
	p.send(map[string]any{"id": m.ID, "result": result})
}

func (p *peer) fail(m message, text string) {
	p.t.Helper()
	p.send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32600, "message": text}})
}

func (p *peer) notify(method string, params any) {
	p.t.Helper()
	p.send(map[string]any{"method": method, "params": params})
}

// ask puts a request to the adapter and returns its id.
func (p *peer) ask(method string, params any) int {
	p.t.Helper()
	p.ids++
	p.send(map[string]any{"id": p.ids, "method": method, "params": params})
	return p.ids
}

func param(m message, key string) string {
	var params map[string]any
	_ = json.Unmarshal(m.Params, &params)
	s, _ := params[key].(string)
	return s
}

// thread is a thread as the app server describes one.
func th(id string, fields ...any) map[string]any {
	th := map[string]any{"id": id, "name": nil, "preview": "", "cwd": "/work", "model": "gpt-test", "reasoningEffort": "medium",
		"gitInfo": map[string]any{"branch": "main"}, "createdAt": 1795844299, "updatedAt": 1795844299, "status": map[string]any{"type": "idle"},
		"ephemeral": false, "parentThreadId": nil, "path": nil}
	for i := 0; i+1 < len(fields); i += 2 {
		th[fields[i].(string)] = fields[i+1]
	}
	return th
}

const commandApproval = "item/commandExecution/requestApproval"

// approval is a command approval of threadA as Codex 0.173.0 asks one,
// changed by set's kv.
func approval(item string, kv ...any) map[string]any {
	return set(map[string]any{
		"threadId": threadA, "turnId": turn1, "itemId": item, "startedAtMs": 1795844305441, "kind": "command",
		"command": "/bin/zsh -lc 'ls'", "cwd": "/work", "reason": "to look", "environmentId": "local",
		"availableDecisions":          []any{"accept", map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": []string{"ls"}}}, "cancel"},
		"commandActions":              []any{map[string]any{"command": "ls", "type": "unknown"}},
		"proposedExecpolicyAmendment": []string{"ls"},
	}, kv...)
}

// unset, as a value given to set, removes the member.
type unset struct{}

// set returns a copy of params with each key of kv given the value after it.
func set(params map[string]any, kv ...any) map[string]any {
	out := maps.Clone(params)
	for i := 0; i+1 < len(kv); i += 2 {
		if _, ok := kv[i+1].(unset); ok {
			delete(out, kv[i].(string))
		} else {
			out[kv[i].(string)] = kv[i+1]
		}
	}
	return out
}

func active(flags ...string) map[string]any {
	if flags == nil {
		flags = []string{}
	}
	return map[string]any{"type": "active", "activeFlags": flags}
}

// adapter runs an adapter against f with a hub of its own.
func adapter(t *testing.T, f *fake, with ...func(*Adapter)) (*Adapter, *hub.Hub) {
	t.Helper()
	st := testdb.Open(t)
	h := hub.New(testdb.KB(t, st), st)
	a, _ := slorp(t, f, h, with...)
	return a, h
}

// slorp runs an adapter against f for h until the function it returns is
// called or the test ends.
func slorp(t *testing.T, f *fake, h *hub.Hub, with ...func(*Adapter)) (*Adapter, func()) {
	t.Helper()
	h.SetSettings(hub.Settings{AnswerPermissions: true})
	a := &Adapter{Hub: h, Bin: "codex", CodexHome: t.TempDir(), socket: f.path, Interval: 20 * time.Millisecond,
		Settle: time.Millisecond, Linger: 50 * time.Millisecond, Silence: 300 * time.Millisecond, Unload: 200 * time.Millisecond, CallTimeout: 2 * time.Second}
	for _, w := range with {
		w(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	exit := sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(exit)
	return a, exit
}

// session waits until the hub's session id satisfies ok, and returns it.
func session(t *testing.T, h *hub.Hub, id string, what string, ok func(hub.Session) bool) hub.Session {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last *hub.Session
	for time.Now().Before(deadline) {
		last = nil
		for _, s := range h.Sessions() {
			if s.ID == id {
				last = &s
				if ok(s) {
					return s
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if last == nil {
		t.Fatalf("%s: session %s is not open", what, id)
	}
	t.Fatalf("%s: session %s is %+v", what, id, *last)
	return hub.Session{}
}

// absent waits until the hub has no open session id.
func absent(t *testing.T, h *hub.Hub, id, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		for _, s := range h.Sessions() {
			found = found || s.ID == id
		}
		if !found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s: session %s is still open", what, id)
}

// never asserts the hub does not list session id for d.
func never(t *testing.T, h *hub.Hub, id string, d time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		for _, s := range h.Sessions() {
			if s.ID == id {
				t.Fatalf("%s: session %s is open: %+v", what, id, s)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// steady asserts the hub's session id satisfies ok throughout d.
func steady(t *testing.T, h *hub.Hub, id string, d time.Duration, what string, ok func(hub.Session) bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		for _, s := range h.Sessions() {
			if s.ID == id && !ok(s) {
				t.Fatalf("%s: session %s is %+v", what, id, s)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func userItem(id, text string, at int64) map[string]any {
	return map[string]any{"type": "userMessage", "id": id, "clientId": nil, "content": []any{map[string]any{"type": "text", "text": text}}, "startedAtMs": at, "completedAtMs": at}
}

func agentItem(id, text, phase string, at int64) map[string]any {
	return map[string]any{"type": "agentMessage", "id": id, "text": text, "phase": phase, "startedAtMs": at, "completedAtMs": at}
}

// until waits for ok, checked on the adapter's loop.
func until(t *testing.T, a *Adapter, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var done bool
		a.do(context.Background(), func() { done = ok() })
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s: it did not happen", what)
}
