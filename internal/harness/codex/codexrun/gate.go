package codexrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// gateLimit bounds each of the gate's waits on the app-server: the
// handshake of a host's connection, the write of a message it forwards, and
// for a turn/start the write and the app-server's answer together. A
// turn/start holds fwd until that answer, so a screen's thread request
// waits at most this long behind one (the host's own limit is 10 s). Not
// relayHold's 2 s: the tests' clock tells the waits apart by duration.
const gateLimit = 1500 * time.Millisecond

// gateRefused is the JSON-RPC error code of a turn/start the gate did not
// forward. The host reads a refusal with a code as a line that was not sent.
const gateRefused = -32001

// serveGate relays each connection the gate accepts until Close. A failed
// accept that may work later is tried again after a pause; any other closes
// the gate, so the host's dials fail and its lines are pasted.
func (r *Relay) serveGate() {
	defer r.gates.Done()
	var pause time.Duration
	for {
		c, err := r.o.Gate.Accept()
		if err != nil {
			if r.ctx.Err() != nil || !acceptAgain(err) {
				_ = r.o.Gate.Close() // dials fail at once: the host pastes
				if r.ctx.Err() == nil {
					r.log("the gate closed: accept failed: %v", err) // after the close: a log line is a signal that it is done
				}
				return
			}
			pause = min(max(2*pause, relayAcceptRetry), relayAcceptRetryMax)
			select {
			case <-r.ctx.Done():
				return
			case <-r.o.After(pause):
			}
			continue
		}
		pause = 0
		if r.o.gateHostWrap != nil {
			c = r.o.gateHostWrap(c)
		}
		r.gates.Add(1)
		go func() {
			defer r.gates.Done()
			err := r.serveConn(c, r.ctx, r.gateConn)
			if err != nil && r.ctx.Err() == nil {
				r.log("a host connection through the gate ended: %v", err)
			}
			if r.o.gateEnds != nil {
				r.o.gateEnds()
			}
		}()
	}
}

// hostEnded is the end of the host's side of a gate connection: the host
// closed it, which it does after each message it has delivered. Not a failure,
// so it is not logged.
type hostEnded struct{ error }

// describeErr is err for codex-run.log: a fixed category or a close status,
// never err's own text, which can carry a close reason a peer chose.
func describeErr(err error) string {
	switch status := websocket.CloseStatus(err); {
	case status != -1:
		return fmt.Sprintf("the peer closed the connection with status %d", int(status))
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed), errors.Is(err, io.ErrClosedPipe):
		return "the connection ended"
	default:
		return "a network error"
	}
}

// gateConn connects one of the host's connections to the app-server and
// pumps messages both ways until one side ends. The host's side carries
// initialize, initialized and turn/start only; anything else goes nowhere.
// The host's side ending is nil: only a failure is returned.
func (r *Relay) gateConn(w http.ResponseWriter, req *http.Request) error {
	dialCtx, cancel := context.WithTimeout(req.Context(), gateLimit)
	stop := context.AfterFunc(r.ctx, cancel)
	up, _, err := websocket.Dial(dialCtx, "ws://localhost/", &websocket.DialOptions{ //nolint:bodyclose // Dial closes the body itself
		HTTPClient: r.gateClient, CompressionMode: websocket.CompressionDisabled,
	})
	stop()
	cancel()
	if err != nil {
		http.Error(w, "the app-server did not answer", http.StatusBadGateway)
		return fmt.Errorf("the app-server did not answer: %s", describeErr(err))
	}
	defer func() { _ = up.CloseNow() }()
	down, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return fmt.Errorf("the host's connection did not open: %s", describeErr(err))
	}
	defer func() { _ = down.CloseNow() }()
	up.SetReadLimit(-1)
	down.SetReadLimit(-1)

	a := &gateAnswers{gone: make(chan struct{})}
	ends := make(chan error, 2)
	go func() { ends <- r.gatePump(down, up, a) }()
	go func() {
		defer close(a.gone)
		for {
			typ, msg, err := up.Read(r.ctx)
			if err != nil {
				ends <- fmt.Errorf("the app-server's side ended: %s", describeErr(err))
				return
			}
			if err := down.Write(r.ctx, typ, msg); err != nil {
				if a.pending() { // the answer may be lost: the delivery's outcome stays unknown
					ends <- fmt.Errorf("the host's side ended before it took the answer to a turn/start: %s", describeErr(err))
				} else {
					ends <- hostEnded{err}
				}
				return
			}
			a.answered(msg)
		}
	}()
	err = <-ends
	_, _ = up.CloseNow(), down.CloseNow()
	<-ends
	if errors.As(err, new(hostEnded)) {
		return nil
	}
	return err
}

// gateAnswers is the turn/start of a gate connection waiting for the
// app-server's answer, and the end of the app-server's side.
type gateAnswers struct {
	mu   sync.Mutex
	id   string        // the awaited answer's id
	got  chan struct{} // closed once it was passed to the host; nil when none is awaited
	gone chan struct{} // closed once the app-server's side ended
}

// expect awaits the answer to request id.
func (a *gateAnswers) expect(id string) <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.id, a.got = id, make(chan struct{})
	return a.got
}

// pending reports whether a turn/start's answer is awaited, not yet passed on.
func (a *gateAnswers) pending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got != nil
}

// answered notes msg, passed to the host: the awaited answer when it is a
// result or an error with its id.
func (a *gateAnswers) answered(msg []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.got == nil {
		return
	}
	f, ok := exactFields(msg)
	if !ok {
		return
	}
	_, isResult := f["result"]
	_, isError := f["error"]
	_, isCall := f["method"]
	if id, ok := idKey(f["id"]); ok && id == a.id && !isCall && (isResult || isError) {
		close(a.got)
		a.got = nil
	}
}

// gateMessage is a host's message as the gate reads it.
type gateMessage struct {
	id     json.RawMessage
	method string
	thread string // params.threadId
}

// readGateMessage reads msg with Codex's own rules for the keys the gate
// checks: spelled exactly, each at most once. ok is false for anything else.
func readGateMessage(msg []byte) (m gateMessage, ok bool) {
	f, ok := exactFields(msg)
	if !ok {
		return m, false
	}
	m.id = f["id"]
	if raw, has := f["method"]; has && json.Unmarshal(raw, &m.method) != nil {
		return m, false
	}
	if raw, has := f["params"]; has && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		p, ok := exactFields(raw)
		if !ok {
			return m, false
		}
		if t, has := p["threadId"]; has && json.Unmarshal(t, &m.thread) != nil {
			return m, false
		}
	}
	return m, true
}

// exactFields is the JSON object raw's fields by their exact names; ok is
// false when raw is no object or names a field twice (serde refuses both,
// where encoding/json would match keys in any case and keep the last).
func exactFields(raw []byte) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	f := map[string]json.RawMessage{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, false
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, false
		}
		if _, dup := f[key]; dup {
			return nil, false
		}
		f[key] = v
	}
	if _, err := d.Token(); err != nil {
		return nil, false
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, false // something after the object
	}
	return f, true
}

// gatePump forwards the host's messages to the app-server: initialize and
// initialized as they are, turn/start only for the thread the screen shows
// and the host holds. Any other turn/start is answered with a refusal, and
// nothing of it reaches the app-server.
func (r *Relay) gatePump(down, up *websocket.Conn, a *gateAnswers) error {
	for {
		typ, msg, err := down.Read(r.ctx)
		if err != nil {
			return hostEnded{err}
		}
		if typ != websocket.MessageText {
			continue
		}
		m, ok := readGateMessage(msg)
		if !ok {
			r.log("the gate dropped a message it could not read")
			continue
		}
		id, hasID := idKey(m.id)
		switch m.method {
		case "initialize", "initialized":
			if err := r.forward(up, msg); err != nil {
				return err
			}
			continue
		case "turn/start":
			if !hasID {
				r.log("the gate dropped a turn/start without an id")
				continue
			}
			sent, err := r.startTurn(up, msg, m.thread, id, a)
			if err != nil {
				return err // how much went out is not known: no answer, the host keeps it unknown
			}
			if sent {
				continue
			}
		}
		if !hasID {
			continue // a notification: no answer
		}
		r.log("the gate refused %s request: the screen does not show its thread", gateMethodName(m.method))
		out, _ := json.Marshal(map[string]any{"id": m.id, "error": map[string]any{
			"code": gateRefused, "message": "not forwarded: the screen does not show this thread",
		}})
		if err := down.Write(r.ctx, websocket.MessageText, out); err != nil {
			return hostEnded{err}
		}
	}
}

// gateMethodName is method for the log: one of the host's own, or "another"
// (no text a host's peer chose reaches the log).
func gateMethodName(method string) string {
	if method == "turn/start" {
		return "a turn/start"
	}
	return "another"
}

// gateDeadline is a context of the relay's that ends after gateLimit on its
// clock; release ends it sooner.
func (r *Relay) gateDeadline() (ctx context.Context, release func()) {
	ctx, cancel := context.WithCancel(r.ctx)
	limit := r.o.After(gateLimit)
	done := make(chan struct{})
	go func() {
		select {
		case <-limit:
			cancel()
		case <-done:
		}
	}()
	return ctx, func() { close(done); cancel() }
}

// forward writes msg to the app-server within gateLimit.
func (r *Relay) forward(up *websocket.Conn, msg []byte) error {
	ctx, release := r.gateDeadline()
	defer release()
	if err := up.Write(ctx, websocket.MessageText, msg); err != nil {
		return fmt.Errorf("a message to the app-server failed: %s", describeErr(err))
	}
	return nil
}

// startTurn writes the turn/start msg, request id, to the app-server when
// thread is the one the screen shows and the host holds, and waits for the
// app-server's answer, all under fwd: no thread request of the screen is
// noted between the check and the answer, so the app-server has taken the
// turn before it can see the screen's next /new or /resume. A write that
// fails, an app-server side that ends, or no answer within gateLimit is an
// error: the turn may have started or not.
func (r *Relay) startTurn(up *websocket.Conn, msg []byte, thread, id string, a *gateAnswers) (sent bool, err error) {
	r.fwd.Lock()
	defer r.fwd.Unlock()
	if !r.shows(thread) {
		return false, nil
	}
	got := a.expect(id)
	ctx, release := r.gateDeadline()
	defer release()
	if err := up.Write(ctx, websocket.MessageText, msg); err != nil {
		return true, fmt.Errorf("a turn/start to the app-server failed: %s", describeErr(err))
	}
	if r.o.gateAwaits != nil {
		r.o.gateAwaits()
	}
	select {
	case <-got:
		return true, nil
	case <-a.gone:
		select {
		case <-got:
			return true, nil // passed on just before the side ended
		default:
		}
		return true, errors.New("the app-server's side ended before it answered a turn/start")
	case <-ctx.Done():
		return true, fmt.Errorf("the app-server did not answer a turn/start within %s", gateLimit)
	}
}

// shows reports whether thread is the one the screen shows and the host
// holds: the newest registration, taken, with the route known and the
// screen still there.
func (r *Relay) shows(thread string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return thread != "" && r.ctx.Err() == nil && !r.closed && !r.ended && !r.unknown &&
		r.tookRev == r.rev && r.tookThread == thread
}
