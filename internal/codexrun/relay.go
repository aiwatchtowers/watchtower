package codexrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/coder/websocket"
)

// relaySuffix names the relay's socket beside the app-server's link:
// cx-<hex>-r.
const relaySuffix = "-r"

// threadMethods are the screen's requests that open the thread it shows.
var threadMethods = map[string]bool{"thread/start": true, "thread/resume": true, "thread/fork": true}

// Relay sits between the Codex screen and its app-server: it forwards every
// message both ways unchanged and reads only the screen's thread/start,
// thread/resume and thread/fork requests and their replies. Forwarding such
// a request registers an empty thread; a reply that names a thread which is
// not ephemeral registers that thread. register runs on a goroutine of its
// own, newest value only, so a slow host never holds a message up. It is the
// only writer of the run's address under codex-run.
type Relay struct {
	ln       net.Listener
	client   *http.Client
	register func(ctx context.Context, thread string)

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed once the relay ended; err is set then
	err    error

	mu      sync.Mutex
	pending map[string]uint64 // ids of the screen's thread requests → their number
	last    uint64            // the number of the screen's newest thread request

	box     latest
	drained chan struct{} // closed once the registering goroutine returned
}

// NewRelay accepts exactly one connection on ln, the screen's, and connects
// it to the app-server listening at the unix socket server. register (nil:
// none) gets the relay's context, which Close cancels. ln is closed once the
// screen connected, which removes its socket.
func NewRelay(ln net.Listener, server string, register func(ctx context.Context, thread string)) *Relay {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Relay{
		ln: ln,
		client: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", server)
		}}},
		register: register,
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		pending:  map[string]uint64{},
		box:      latest{wake: make(chan struct{}, 1)},
		drained:  make(chan struct{}),
	}
	go r.drain()
	go func() {
		defer close(r.done)
		r.err = r.serve()
	}()
	return r
}

// Done closes once the relay has ended: the screen left, the link broke or
// Close was called.
func (r *Relay) Done() <-chan struct{} { return r.done }

// Err is why the relay ended, read after Done: nil when the screen left its
// side (its own end follows) or Close ended it; otherwise the link between
// the screen and the app-server broke.
func (r *Relay) Err() error { return r.err }

// Close ends the relay and its registrations, and returns once nothing of it
// runs. A registration under way gets its context cancelled.
func (r *Relay) Close() {
	r.cancel()
	_ = r.ln.Close() // already closed once the screen connected
	<-r.done
	<-r.drained
	r.client.CloseIdleConnections()
}

// serve takes the screen's connection and relays it until one side ends.
func (r *Relay) serve() error {
	c, err := r.ln.Accept()
	_ = r.ln.Close() // one screen: a later connection is refused, the file goes
	if err != nil {
		return r.unlessClosed(fmt.Errorf("it took no connection from the screen: %w", err))
	}
	// Two answers at most: the handler's, and the connection's end before or
	// after it (StateClosed never comes for a hijacked one).
	result := make(chan error, 2)
	l := &oneConn{c: c, closed: make(chan struct{})}
	hs := &http.Server{
		ReadHeaderTimeout: readyLimit,
		ErrorLog:          log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			result <- r.relay(w, req)
		}),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed {
				select {
				case result <- errors.New("the screen's connection ended before it opened"):
				default:
				}
			}
		},
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = hs.Serve(l) // ErrServerClosed
	}()
	select {
	case err = <-result:
		_ = hs.Close()
		<-served
	case <-r.ctx.Done():
		_ = hs.Close()
		_ = c.Close() // upgraded or not, its reads end
		<-served
		if l.taken.Load() {
			// Its connection's end (StateClosed) or its handler, whose
			// pumps end with the context, answers.
			err = <-result
		}
	}
	return r.unlessClosed(err)
}

// unlessClosed is err, or nil once Close was called: a relay closed by
// codex-run did not break.
func (r *Relay) unlessClosed(err error) error {
	select {
	case <-r.ctx.Done():
		return nil
	default:
		return err
	}
}

// relay connects the screen's upgrade request to the app-server and pumps
// messages both ways until one side ends.
func (r *Relay) relay(w http.ResponseWriter, req *http.Request) error {
	var header http.Header
	if auth := req.Header.Get("Authorization"); auth != "" {
		header = http.Header{"Authorization": {auth}}
	}
	up, _, err := websocket.Dial(r.ctx, "ws://localhost"+req.URL.RequestURI(), &websocket.DialOptions{ //nolint:bodyclose // Dial closes the body itself
		HTTPClient: r.client, HTTPHeader: header, CompressionMode: websocket.CompressionDisabled,
		Subprotocols: offered(req),
	})
	if err != nil {
		http.Error(w, "the app-server did not answer", http.StatusBadGateway)
		return fmt.Errorf("the app-server did not answer: %w", err)
	}
	defer func() { _ = up.CloseNow() }()
	var chosen []string
	if p := up.Subprotocol(); p != "" {
		chosen = []string{p}
	}
	down, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled, Subprotocols: chosen})
	if err != nil {
		return fmt.Errorf("the screen's connection did not open: %w", err)
	}
	defer func() { _ = down.CloseNow() }()
	up.SetReadLimit(-1)
	down.SetReadLimit(-1)

	ends := make(chan error, 2)
	go func() { ends <- r.pump(down, up, true) }()
	go func() { ends <- r.pump(up, down, false) }()
	err = <-ends
	_, _ = up.CloseNow(), down.CloseNow()
	<-ends
	return err
}

// offered is the subprotocols the screen asked for, passed to the app-server.
func offered(req *http.Request) []string {
	var out []string
	for _, v := range req.Header.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// pump forwards from → to until a read or a write fails. The screen's end
// (its read, or a write to it) is nil: codex-run waits for the screen
// itself. The app-server's end is the link's failure.
func (r *Relay) pump(from, to *websocket.Conn, fromScreen bool) error {
	for {
		typ, msg, err := from.Read(r.ctx)
		if err != nil {
			if fromScreen {
				return nil
			}
			return fmt.Errorf("the app-server's connection ended: %w", err)
		}
		if typ == websocket.MessageText {
			if fromScreen {
				r.request(msg)
			} else {
				r.reply(msg)
			}
		}
		if err := to.Write(r.ctx, typ, msg); err != nil {
			if fromScreen {
				return fmt.Errorf("a message to the app-server failed: %w", err)
			}
			return nil
		}
	}
}

// request notes a screen's thread request before it is forwarded, so its
// reply is never read first, and registers the empty thread: the screen
// leaves the one it showed.
func (r *Relay) request(msg []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Ephemeral *bool `json:"ephemeral"`
		} `json:"params"`
	}
	if json.Unmarshal(msg, &m) != nil || !threadMethods[m.Method] || len(m.ID) == 0 {
		return
	}
	if m.Params.Ephemeral != nil && *m.Params.Ephemeral {
		return // the screen's title helpers: not the thread it shows
	}
	key, ok := idKey(m.ID)
	if !ok {
		return
	}
	r.mu.Lock()
	r.last++
	r.pending[key] = r.last
	r.mu.Unlock()
	r.box.put("")
}

// reply registers the thread a reply to the screen's newest thread request
// names, unless it is ephemeral. An error, or the reply to an older request,
// leaves the address as it is.
func (r *Relay) reply(msg []byte) {
	r.mu.Lock()
	waiting := len(r.pending) > 0
	r.mu.Unlock()
	if !waiting {
		return
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Error  json.RawMessage `json:"error"`
		Result *struct {
			Thread *struct {
				ID        string `json:"id"`
				Ephemeral bool   `json:"ephemeral"`
			} `json:"thread"`
		} `json:"result"`
	}
	if json.Unmarshal(msg, &m) != nil || m.Method != "" || len(m.ID) == 0 {
		return // a notification or a request of the app-server's
	}
	key, ok := idKey(m.ID)
	if !ok {
		return
	}
	r.mu.Lock()
	n, ok := r.pending[key]
	delete(r.pending, key)
	newest := n == r.last
	r.mu.Unlock()
	if !ok || !newest {
		return
	}
	if (len(m.Error) > 0 && !bytes.Equal(m.Error, []byte("null"))) || m.Result == nil || m.Result.Thread == nil ||
		m.Result.Thread.ID == "" || m.Result.Thread.Ephemeral {
		return
	}
	r.box.put(m.Result.Thread.ID)
}

// idKey is a JSON-RPC id in one spelling: a string or a number.
func idKey(raw json.RawMessage) (string, bool) {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil || b.Len() == 0 || b.String() == "null" {
		return "", false
	}
	return b.String(), true
}

// drain sends the newest registration, one at a time, until Close.
func (r *Relay) drain() {
	defer close(r.drained)
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.box.wake:
		}
		if thread, ok := r.box.take(); ok && r.register != nil {
			r.register(r.ctx, thread)
		}
	}
}

// latest holds the newest value put; take empties it.
type latest struct {
	mu   sync.Mutex
	val  string
	set  bool
	wake chan struct{} // capacity 1
}

func (l *latest) put(v string) {
	l.mu.Lock()
	l.val, l.set = v, true
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default: // a wake is queued: it takes this value too
	}
}

func (l *latest) take() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.val, l.set
	l.set = false
	return v, ok
}

// oneConn is a listener of one connection, then nothing until Close.
type oneConn struct {
	c      net.Conn
	taken  atomic.Bool
	once   sync.Once
	closed chan struct{}
	shut   sync.Once
}

func (l *oneConn) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.c })
	if c != nil {
		l.taken.Store(true)
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error {
	l.shut.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }
