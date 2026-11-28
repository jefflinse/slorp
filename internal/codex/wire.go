package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// messageLimit is the largest message the adapter keeps. One larger is read
// to its end and dropped, and the connection carries on: every session on
// the machine shares it.
const messageLimit = 32 << 20

// writeTimeout bounds how long one message may take to send before the
// connection is given up.
const writeTimeout = 10 * time.Second

// inbound is what a connection's reader hands the loop: a message, a message
// too large to keep, or the end of the connection.
type inbound struct {
	gen       int
	msg       message
	oversized bool
	err       error
}

// conn is one connection to the app server: WebSocket over its Unix socket,
// one JSON-RPC message per text frame.
type conn struct {
	gen  int
	ws   *websocket.Conn
	out  chan []byte
	done chan struct{}
	once sync.Once
}

// dial connects to the app server listening on socket.
func dial(ctx context.Context, socket string) (*websocket.Conn, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		return nil, err
	}
	// The library's own limit closes the connection; readMessage applies one
	// that does not.
	ws.SetReadLimit(-1)
	return ws, nil
}

// start runs the connection's reader and writer until it closes, handing
// every message read to deliver in the order it arrived.
func start(gen int, ws *websocket.Conn, deliver func(inbound)) *conn {
	c := &conn{gen: gen, ws: ws, out: make(chan []byte, 1024), done: make(chan struct{})}
	go c.write()
	go func() {
		for {
			data, oversized, err := readMessage(context.Background(), ws, messageLimit)
			if err != nil {
				c.close()
				deliver(inbound{gen: gen, err: err})
				return
			}
			if oversized {
				deliver(inbound{gen: gen, oversized: true})
				continue
			}
			var m message
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			deliver(inbound{gen: gen, msg: m})
		}
	}()
	return c
}

// readMessage reads one text message whole when it is no larger than limit.
// A larger one is read to its end and discarded, and oversized is true.
func readMessage(ctx context.Context, ws *websocket.Conn, limit int64) (data []byte, oversized bool, err error) {
	for {
		kind, r, err := ws.Reader(ctx)
		if err != nil {
			return nil, false, err
		}
		data, err = io.ReadAll(io.LimitReader(r, limit+1))
		if err != nil {
			return nil, false, err
		}
		if int64(len(data)) > limit {
			if _, err := io.Copy(io.Discard, r); err != nil {
				return nil, false, err
			}
			return nil, true, nil
		}
		if kind == websocket.MessageText {
			return data, false, nil
		}
	}
}

func (c *conn) write() {
	for {
		select {
		case <-c.done:
			return
		case b := <-c.out:
			ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
			err := c.ws.Write(ctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				c.close()
				return
			}
		}
	}
}

// send queues a message, and closes the connection when the queue is full:
// a daemon that has stopped reading cannot be relied on for anything else.
func (c *conn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	select {
	case <-c.done:
		return errClosed
	case c.out <- b:
		return nil
	default:
		c.close()
		return errClosed
	}
}

func (c *conn) close() {
	c.once.Do(func() {
		close(c.done)
		c.ws.CloseNow()
	})
}

var errClosed = errors.New("codex: connection closed")
