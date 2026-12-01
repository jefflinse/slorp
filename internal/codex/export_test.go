package codex

import (
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
)

// ThreadA is a thread id the fake app server's scripts use.
const ThreadA = threadA

// AppServer is the fake app server, for tests outside the package, on one
// connection whose first roster is done.
type AppServer struct{ p *peer }

// Serve runs an adapter for h against a fake app server with no threads.
func Serve(t *testing.T, h *hub.Hub) (*Adapter, *AppServer) {
	t.Helper()
	f := newFake(t)
	a, _ := slorp(t, f, h)
	p := f.accept()
	p.connect()
	ready(t, a)
	return a, &AppServer{p}
}

// Expect waits for the adapter's next call of method.
func (s *AppServer) Expect(method string) { s.p.expect(method) }

// Answer waits for the adapter's next call of method and answers it with
// result.
func (s *AppServer) Answer(method string, result any) { s.p.reply(s.p.expect(method), result) }

// Drop ends the connection, leaving every call in flight unanswered.
func (s *AppServer) Drop() { s.p.ws.CloseNow() }

// Thread is a thread's description as the app server gives it.
func Thread(id string) map[string]any { return th(id) }
