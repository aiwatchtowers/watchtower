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
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// relaySuffix names the relay's socket beside the app-server's link:
// cx-<hex>-r.
const relaySuffix = "-r"

// relayNative names the relay's link to the app-server's socket, which the
// registrations name: cx-<hex>-n.
const relayNative = "-n"

// threadMethods are the screen's requests that open the thread it shows.
var threadMethods = map[string]bool{"thread/start": true, "thread/resume": true, "thread/fork": true}

const (
	// relayHold is the longest a thread request waits for the host to take
	// the empty registration before it goes to the app-server anyway.
	relayHold = 2 * time.Second
	// relayRetry is the pause before a failed registration is sent again.
	relayRetry = 250 * time.Millisecond
)

// RelayOptions is what a Relay needs besides its two sockets.
type RelayOptions struct {
	// Register gives the session host the thread the screen shows, "" while
	// it switches; nil registers nothing. It gets the relay's context, which
	// Close cancels. A failure is sent again, unless a newer value came.
	Register func(ctx context.Context, thread string) error
	// Native is the path the registrations name: a symlink to the
	// app-server's socket that the relay made and owns. While the host may
	// hold a thread the screen left (route unknown) the relay removes it, so
	// a line the host gives the run's own channel cannot be sent and is
	// pasted. "" for none.
	Native string
	// After is the clock, a seam for tests; nil is time.After.
	After func(time.Duration) <-chan time.Time
	// Hold and Retry replace relayHold and relayRetry when not zero.
	Hold, Retry time.Duration
}

// Relay sits between the Codex screen and its app-server: it forwards every
// message both ways unchanged and reads only the screen's thread/start,
// thread/resume and thread/fork requests and their replies.
//
// Such a request registers the empty thread, and goes to the app-server only
// once the host took it (P30: a line must never go to a thread the screen
// left), or after Hold: the route is unknown then until a registration as
// new is taken, and Native is gone meanwhile. A reply to the newest such
// request that names a thread which is not ephemeral registers that thread.
// One goroutine registers, the newest value only, and sends a failed one
// again after Retry until it is taken or a newer one supersedes it. It is the
// only writer of the run's address under codex-run.
type Relay struct {
	ln     net.Listener
	server string
	client *http.Client
	o      RelayOptions

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed once the relay ended
	broken chan struct{} // closed once the link broke; err is set then
	once   sync.Once
	err    error

	mu      sync.Mutex
	pending map[string]uint64 // id of the screen's newest thread request → its number
	last    uint64            // the number of the screen's newest thread request
	// The mailbox: the newest registration not sent yet, with the number of
	// the request it follows.
	want    string
	wantGen uint64
	wantSet bool
	wake    chan struct{} // capacity 1
	// acked is the number of the newest registration the host took; taken
	// is closed and replaced at each.
	acked uint64
	taken chan struct{}
	// unknown: a request went out before its registration was taken; it
	// ends with a taken registration of a request at least as new.
	unknown    bool
	unknownGen uint64
	closed     bool

	drained chan struct{} // closed once the registering goroutine returned
}

// NewRelay accepts exactly one connection on ln, the screen's, and connects
// it to the app-server listening at the unix socket server. ln is closed
// once the screen connected, which removes its socket.
func NewRelay(ln net.Listener, server string, o RelayOptions) *Relay {
	ctx, cancel := context.WithCancel(context.Background())
	if o.After == nil {
		o.After = time.After
	}
	if o.Hold == 0 {
		o.Hold = relayHold
	}
	if o.Retry == 0 {
		o.Retry = relayRetry
	}
	r := &Relay{
		ln:     ln,
		server: server,
		client: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", server)
		}}},
		o:       o,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
		broken:  make(chan struct{}),
		pending: map[string]uint64{},
		wake:    make(chan struct{}, 1),
		taken:   make(chan struct{}),
		drained: make(chan struct{}),
	}
	go r.drain()
	go func() {
		defer close(r.done)
		if err := r.serve(); err != nil {
			r.fail(err)
		}
	}()
	return r
}

// Done closes once the relay has ended: the screen left, the link broke or
// Close was called.
func (r *Relay) Done() <-chan struct{} { return r.done }

// Broken closes once the link between the screen and the app-server broke,
// before the relay ends the screen's connection: a screen that exits at
// once on that end is never taken for one that left by itself.
func (r *Relay) Broken() <-chan struct{} { return r.broken }

// Err is why the link broke, read after Broken; nil before, and when the
// screen left its side (its own end follows) or Close ended the relay.
func (r *Relay) Err() error {
	select {
	case <-r.broken:
		return r.err
	default:
		return nil
	}
}

// fail records the link's failure once; one after Close is none.
func (r *Relay) fail(err error) {
	if err = r.unlessClosed(err); err == nil {
		return
	}
	r.once.Do(func() {
		r.err = err
		close(r.broken)
	})
}

// Close ends the relay and its registrations, removes Native, and returns
// once nothing of it runs. A registration under way gets its context
// cancelled.
func (r *Relay) Close() {
	r.cancel()
	_ = r.ln.Close() // already closed once the screen connected
	<-r.done
	<-r.drained
	r.client.CloseIdleConnections()
	r.mu.Lock()
	r.closed = true
	if r.o.Native != "" {
		_ = os.Remove(r.o.Native)
	}
	r.mu.Unlock()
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
		err = fmt.Errorf("the app-server did not answer: %w", err)
		r.fail(err) // before the screen hears of it
		http.Error(w, "the app-server did not answer", http.StatusBadGateway)
		if f, ok := w.(http.Flusher); ok {
			f.Flush() // out before serve closes the connection
		}
		return err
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
	if err != nil {
		r.fail(err) // before the screen's connection ends
	}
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
				if gen := r.request(msg); gen != 0 {
					r.hold(gen)
				}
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
// leaves the one it showed. It returns the request's number, 0 for any
// other message.
func (r *Relay) request(msg []byte) uint64 {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Ephemeral *bool `json:"ephemeral"`
		} `json:"params"`
	}
	if json.Unmarshal(msg, &m) != nil || !threadMethods[m.Method] || len(m.ID) == 0 {
		return 0
	}
	if m.Params.Ephemeral != nil && *m.Params.Ephemeral {
		return 0 // the screen's title helpers: not the thread it shows
	}
	key, ok := idKey(m.ID)
	if !ok {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last++
	clear(r.pending) // an older request's reply can no longer register
	r.pending[key] = r.last
	r.put("", r.last)
	return r.last
}

// hold returns once the host took a registration of request gen or a newer
// one, after Hold, or at Close. Past Hold the route is unknown: Native goes
// until such a registration is taken.
func (r *Relay) hold(gen uint64) {
	var limit <-chan time.Time
	for {
		r.mu.Lock()
		if r.acked >= gen {
			r.mu.Unlock()
			return
		}
		taken := r.taken
		r.mu.Unlock()
		if limit == nil {
			limit = r.o.After(r.o.Hold)
		}
		select {
		case <-taken:
		case <-r.ctx.Done():
			return
		case <-limit:
			r.mu.Lock()
			if r.acked < gen {
				r.setUnknown(gen)
			}
			r.mu.Unlock()
			return
		}
	}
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
	failed := (len(m.Error) > 0 && !bytes.Equal(m.Error, []byte("null"))) || m.Result == nil || m.Result.Thread == nil ||
		m.Result.Thread.ID == "" || m.Result.Thread.Ephemeral
	// The check and the mailbox under one lock: a newer request's "" can
	// never be replaced by this thread.
	r.mu.Lock()
	defer r.mu.Unlock()
	n, ok := r.pending[key]
	delete(r.pending, key)
	if !ok || n != r.last || failed {
		return
	}
	r.put(m.Result.Thread.ID, n)
}

// idKey is a JSON-RPC id in one spelling: a string or a number.
func idKey(raw json.RawMessage) (string, bool) {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil || b.Len() == 0 || b.String() == "null" {
		return "", false
	}
	return b.String(), true
}

// put leaves thread, which follows request gen, in the mailbox; r.mu held.
func (r *Relay) put(thread string, gen uint64) {
	r.want, r.wantGen, r.wantSet = thread, gen, true
	select {
	case r.wake <- struct{}{}:
	default: // a wake is queued: it takes this value too
	}
}

// take empties the mailbox.
func (r *Relay) take() (string, uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, g, ok := r.want, r.wantGen, r.wantSet
	r.wantSet = false
	return v, g, ok
}

// again puts back a registration that failed, unless a newer one came.
func (r *Relay) again(thread string, gen uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wantSet {
		r.want, r.wantGen, r.wantSet = thread, gen, true
	}
}

// ack records that the host took the registration of request gen.
func (r *Relay) ack(gen uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen > r.acked {
		r.acked = gen
		close(r.taken)
		r.taken = make(chan struct{})
	}
	if r.unknown && gen >= r.unknownGen {
		r.unknown = false
		if r.o.Native != "" && !r.closed {
			_ = os.Symlink(r.server, r.o.Native)
		}
	}
}

// setUnknown removes Native until a registration of request gen or a newer
// one is taken; r.mu held.
func (r *Relay) setUnknown(gen uint64) {
	r.unknown, r.unknownGen = true, gen
	if r.o.Native != "" {
		_ = os.Remove(r.o.Native)
	}
}

// drain sends the newest registration, one at a time, until Close; a failed
// one again after Retry, unless a newer one came meanwhile.
func (r *Relay) drain() {
	defer close(r.drained)
	for {
		thread, gen, ok := r.take()
		if !ok {
			select {
			case <-r.ctx.Done():
				return
			case <-r.wake:
			}
			continue
		}
		var err error
		if r.o.Register != nil {
			err = r.o.Register(r.ctx, thread)
		}
		if r.ctx.Err() != nil {
			return
		}
		if err == nil {
			r.ack(gen)
			continue
		}
		r.again(thread, gen)
		select {
		case <-r.ctx.Done():
			return
		case <-r.o.After(r.o.Retry):
		case <-r.wake: // a newer one: no pause for it
		}
	}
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
