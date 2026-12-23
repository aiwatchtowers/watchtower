package codexrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// relaySuffix names the relay's socket beside the app-server's link:
// cx-<hex>-r.
const relaySuffix = "-r"

// relayNative names the relay's link to its gate, which the registrations
// name: cx-<hex>-n.
const relayNative = "-n"

// relayGate names the relay's gate, the socket the host's own connections to
// the app-server go through: cx-<hex>-g.
const relayGate = "-g"

// threadMethods are the screen's requests that open the thread it shows.
var threadMethods = map[string]bool{"thread/start": true, "thread/resume": true, "thread/fork": true}

const (
	// relayHold is the longest a thread request waits for the host to take
	// the empty registration before it goes to the app-server anyway.
	relayHold = 2 * time.Second
	// relayRetry is the first pause before a failed registration is sent
	// again; each failure in a row doubles it, up to relayRetryMax.
	relayRetry    = 250 * time.Millisecond
	relayRetryMax = 5 * time.Second
	// relayAcceptRetry is the first pause after a later connection could
	// not be accepted for a passing cause (too many open files); each such
	// failure in a row doubles it, up to relayAcceptRetryMax.
	relayAcceptRetry    = 5 * time.Millisecond
	relayAcceptRetryMax = time.Second
)

// ErrRefused marks a registration the host refused for good (its answer is a
// refusal, not silence): it is not sent again, and the route stays unknown
// until a newer registration is taken.
var ErrRefused = errors.New("the session host refused the registration")

// errNativeStuck is a Native the relay could not remove: a held request must
// not go on, and the relay breaks.
var errNativeStuck = errors.New("its link to the app-server could not be removed")

// RelayOptions is what a Relay needs besides its two sockets.
type RelayOptions struct {
	// Register gives the session host the thread the screen shows, "" while
	// it switches, with its revision: each value the relay registers has a
	// higher one, and the host drops one older than what it holds. nil
	// registers nothing. It gets the relay's context, which Close cancels. A
	// failure is sent again, unless a newer value came or it wraps ErrRefused.
	Register func(ctx context.Context, thread string, revision uint64) error
	// Native is the path the registrations name: a symlink to Gate (to the
	// app-server's socket without one) that the relay made and owns. While
	// the host may hold a thread the screen left (route unknown) the relay
	// removes it, so a line the host gives the run's own channel cannot be
	// sent and is pasted. "" for none.
	Native string
	// Gate is the listener the host's own connections come through: the
	// relay forwards them to the app-server, and a turn/start only for the
	// thread the screen shows and the host holds, checked as it goes out
	// (P30). A connection opened before the screen switched is refused
	// that way too; Native's removal stops only new ones. The relay closes
	// it. nil for none.
	Gate net.Listener
	// After is the clock, a seam for tests; nil is time.After. Each thread
	// request asks it for one Hold, and each failed accept for one pause.
	After func(time.Duration) <-chan time.Time
	// Hold, Retry and RetryMax replace relayHold, relayRetry and
	// relayRetryMax when not zero.
	Hold, Retry, RetryMax time.Duration
	// Log takes one line per gate refusal or failure: no message text, no
	// secrets. nil logs nothing.
	Log func(line string)
	// Taken runs once the host took thread's registration and the relay
	// acted on it (Native is back if it was gone); a seam for tests, nil for
	// none.
	Taken func(thread string)

	remove       func(string) error         // removes Native; nil is os.Remove
	symlink      func(string, string) error // puts Native back; nil is os.Symlink
	screenEnds   func()                     // runs just before the relay ends the screen's first connection
	peer         func(net.Conn) int         // the process that connected, 0 when unknown; nil is peerPid
	laterEnds    func(id uint64)            // runs once a later screen connection ended
	gateEnds     func()                     // runs once a host connection through the gate ended, after its log line
	gateAwaits   func()                     // runs once a turn/start's write returned, before the gate waits for its answer
	gateHostWrap func(net.Conn) net.Conn    // wraps each host connection the gate accepts; nil is none
	gateWrap     func(net.Conn) net.Conn    // wraps the gate's connections to the app-server; nil is none
}

// Relay sits between the Codex screen and its app-server: it forwards every
// message both ways unchanged and reads only the screen's thread/start,
// thread/resume and thread/fork requests and their replies.
//
// The screen's first connection is the run's: its end ends the relay. The
// screen opens later ones itself (the /resume session picker); each gets a
// connection of its own to the app-server and the same reading, and its end
// ends only it. A later connection from any other process is refused.
//
// Such a request registers the empty thread, and goes to the app-server only
// once the host took it (P30: a line must never go to a thread the screen
// left), or after Hold: the route is unknown then until a registration as
// new is taken, and Native is gone meanwhile. A reply to the newest such
// request that names a thread which is not ephemeral registers that thread.
// One goroutine registers, the newest value only, and sends a failed one
// again after a pause that doubles up to RetryMax until it is taken, refused
// for good or superseded. While the route is unknown a thread request goes on
// at once: lines are pasted already. It is the only writer of the run's
// address under codex-run.
type Relay struct {
	ln     net.Listener
	server string
	client *http.Client
	// gateClient is client for the gate's own connections to the app-server.
	gateClient *http.Client
	o          RelayOptions

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed once the relay ended: the screen left, the link broke or Close was called
	broken chan struct{} // closed once the link broke; err is set then
	once   sync.Once
	err    error

	mu      sync.Mutex
	conns   uint64                // the number of the newest screen connection
	pending map[pendingKey]uint64 // the screen's newest thread request → its number
	last    uint64                // the number of the screen's newest thread request
	lastOn  uint64                // the screen connection it came on
	gone    map[uint64]uint64     // later screen connections seen ending, their replies register nothing → the request ending emptied the route for, 0 for none
	// The mailbox: the newest registration not sent yet, with the number of
	// the request it follows and its revision.
	want    string
	wantGen uint64
	wantRev uint64
	wantSet bool
	rev     uint64        // the newest revision given
	wake    chan struct{} // capacity 1
	// acked is the number of the newest registration the host took; taken
	// is closed and replaced at each.
	acked uint64
	taken chan struct{}
	// unknown: a request went out before its registration was taken, or
	// the screen connection of the newest request ended; it ends once the
	// host takes the registration of the revision newest then, or a newer
	// one. Revisions, not request numbers: a registration of the same
	// request that the host takes late (a thread the screen left) is older.
	unknown    bool
	unknownRev uint64
	closed     bool
	// tookRev and tookThread are the newest registration the host took;
	// ended: the screen's first connection ended.
	tookRev    uint64
	tookThread string
	ended      bool

	// fwd orders the gate's turn/start against the screen's thread
	// requests: one that passed the check is written to the app-server
	// before a request is noted. Taken before mu.
	fwd   sync.Mutex
	link  string         // Native's target
	gates sync.WaitGroup // the gate and its connections

	drained chan struct{} // closed once the registering goroutine returned
}

// NewRelay accepts the screen's connections on ln and connects each to the
// app-server listening at the unix socket server: the first, then later ones
// from the same process only. ln is closed, which removes its socket, once
// the first ends.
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
	if o.RetryMax == 0 {
		o.RetryMax = relayRetryMax
	}
	if o.remove == nil {
		o.remove = os.Remove
	}
	if o.symlink == nil {
		o.symlink = os.Symlink
	}
	if o.peer == nil {
		o.peer = peerPid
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
		pending: map[pendingKey]uint64{},
		gone:    map[uint64]uint64{},
		wake:    make(chan struct{}, 1),
		taken:   make(chan struct{}),
		drained: make(chan struct{}),
	}
	r.gateClient = r.client
	if o.gateWrap != nil {
		r.gateClient = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "unix", server)
			if err != nil {
				return nil, err //nolint:wrapcheck // the dial's own error
			}
			return o.gateWrap(c), nil
		}}}
	}
	r.link = server
	if o.Gate != nil {
		r.link = o.Gate.Addr().String()
		r.gates.Add(1)
		go r.serveGate()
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
	_ = r.ln.Close() // already closed once the screen's first connection ended
	if r.o.Gate != nil {
		_ = r.o.Gate.Close()
	}
	<-r.done
	<-r.drained
	r.gates.Wait()
	r.client.CloseIdleConnections()
	r.gateClient.CloseIdleConnections()
	r.mu.Lock()
	r.closed = true
	if r.o.Native != "" {
		_ = os.Remove(r.o.Native)
	}
	r.mu.Unlock()
}

// screenConn is one of the screen's connections to the relay.
type screenConn struct {
	ctx   context.Context // ends the connection; the relay's for the first
	id    uint64
	first bool
}

// serve relays the screen's first connection until one side ends, and its
// later ones meanwhile.
func (r *Relay) serve() error {
	c, err := r.ln.Accept()
	if err != nil {
		_ = r.ln.Close()
		return r.unlessClosed(fmt.Errorf("it took no connection from the screen: %w", err))
	}
	laterCtx, endLater := context.WithCancel(r.ctx)
	accepting := make(chan struct{})
	var later sync.WaitGroup
	if pid := r.o.peer(c); pid != 0 {
		go r.acceptLater(laterCtx, pid, &later, accepting)
	} else {
		_ = r.ln.Close() // the screen's process is not known: no later connection
		close(accepting)
	}
	sc := screenConn{ctx: r.ctx, id: r.newConn(), first: true}
	err = r.serveConn(c, sc.ctx, func(w http.ResponseWriter, req *http.Request) error { return r.relay(sc, w, req) })
	r.screenEnded() // also when it never opened
	endLater()
	_ = r.ln.Close() // the run ends: the socket goes
	<-accepting
	later.Wait()
	return r.unlessClosed(err)
}

// acceptLater relays each later connection from process pid, the screen's,
// until ln closes; one from any other process is closed at once.
func (r *Relay) acceptLater(ctx context.Context, pid int, later *sync.WaitGroup, accepting chan struct{}) {
	defer close(accepting)
	var pause time.Duration
	for {
		c, err := r.ln.Accept()
		if err != nil {
			if !acceptAgain(err) {
				_ = r.ln.Close() // closed already, or broken: nothing more is accepted
				return
			}
			pause = min(max(2*pause, relayAcceptRetry), relayAcceptRetryMax)
			select {
			case <-ctx.Done():
				return // serve closes ln
			case <-r.o.After(pause):
			}
			continue
		}
		pause = 0
		if r.o.peer(c) != pid {
			_ = c.Close()
			continue
		}
		sc := screenConn{ctx: ctx, id: r.newConn()}
		later.Add(1)
		go func() {
			defer later.Done()
			_ = r.serveConn(c, sc.ctx, func(w http.ResponseWriter, req *http.Request) error { return r.relay(sc, w, req) }) // its end ends only it
		}()
	}
}

// acceptAgain tells whether a failed Accept may work later: the process or
// the system ran out of descriptors or memory for a moment, or the screen
// gave up the connection before it was taken.
func acceptAgain(err error) bool {
	for _, e := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED, syscall.EINTR} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// newConn numbers a screen connection.
func (r *Relay) newConn() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns++
	return r.conns
}

// serveConn serves one connection with handle until it ends or ctx does.
func (r *Relay) serveConn(c net.Conn, ctx context.Context, handle func(http.ResponseWriter, *http.Request) error) error {
	// Two answers at most: the handler's, and the connection's end before or
	// after it (StateClosed never comes for a hijacked one).
	result := make(chan error, 2)
	l := &oneConn{c: c, closed: make(chan struct{})}
	hs := &http.Server{
		ReadHeaderTimeout: readyLimit,
		ErrorLog:          log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			result <- handle(w, req)
		}),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed {
				select {
				case result <- errors.New("a connection ended before it opened"):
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
	var err error
	select {
	case err = <-result:
		_ = hs.Close()
		<-served
	case <-ctx.Done():
		_ = hs.Close()
		_ = c.Close() // upgraded or not, its reads end
		<-served
		if l.taken.Load() {
			// Its connection's end (StateClosed) or its handler, whose
			// pumps end with the context, answers.
			err = <-result
		}
	}
	return err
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
// messages both ways until one side ends. Only the first connection's
// failure breaks the link, and a Native that could not be removed for any.
func (r *Relay) relay(sc screenConn, w http.ResponseWriter, req *http.Request) error {
	var header http.Header
	if auth := req.Header.Get("Authorization"); auth != "" {
		header = http.Header{"Authorization": {auth}}
	}
	up, _, err := websocket.Dial(sc.ctx, "ws://localhost"+req.URL.RequestURI(), &websocket.DialOptions{ //nolint:bodyclose // Dial closes the body itself
		HTTPClient: r.client, HTTPHeader: header, CompressionMode: websocket.CompressionDisabled,
		Subprotocols: offered(req),
	})
	if err != nil {
		err = fmt.Errorf("the app-server did not answer: %w", err)
		if sc.first {
			r.fail(err) // before the screen hears of it
			r.endingScreen()
		}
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
	go func() { ends <- r.pump(sc, down, up, true) }()
	go func() { ends <- r.pump(sc, up, down, false) }()
	err = <-ends
	if sc.first {
		r.screenEnded()
	}
	if !sc.first {
		if eerr := r.ending(sc); eerr != nil {
			r.abort(eerr) // a held line could reach a thread no screen shows
			if err == nil {
				err = eerr
			}
		}
	}
	switch {
	case sc.first:
		if err != nil {
			r.fail(err) // before the screen's connection ends
		}
		r.endingScreen()
	case errors.Is(err, errNativeStuck):
		r.abort(err) // a held line could reach a thread no screen shows
	}
	_, _ = up.CloseNow(), down.CloseNow()
	// The other side can end with a stuck Native too: a request held while
	// the app-server ended this connection.
	if err2 := <-ends; errors.Is(err2, errNativeStuck) {
		r.abort(err2)
		if err == nil {
			err = err2
		}
	}
	if !sc.first {
		if sc.ctx.Err() == nil {
			if lerr := r.left(sc.id); lerr != nil {
				r.abort(lerr)
				if err == nil {
					err = lerr
				}
			}
		}
		r.forget(sc.id)
		if r.o.laterEnds != nil {
			r.o.laterEnds(sc.id)
		}
	}
	return err
}

// screenEnded notes that the screen's first connection ended: no turn/start
// goes through the gate from now on.
func (r *Relay) screenEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
}

// log writes one line through Log.
func (r *Relay) log(format string, args ...any) {
	if r.o.Log != nil {
		r.o.Log(fmt.Sprintf(format, args...))
	}
}

func (r *Relay) endingScreen() {
	if r.o.screenEnds != nil {
		r.o.screenEnds()
	}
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
func (r *Relay) pump(sc screenConn, from, to *websocket.Conn, fromScreen bool) error {
	for {
		typ, msg, err := from.Read(sc.ctx)
		if err != nil {
			if fromScreen {
				if !sc.first {
					return r.ending(sc) // a reply after this registers nothing
				}
				return nil
			}
			return fmt.Errorf("the app-server's connection ended: %w", err)
		}
		if typ == websocket.MessageText {
			if fromScreen {
				if gen := r.request(sc.id, msg); gen != 0 {
					if err := r.hold(sc.ctx, gen); err != nil {
						return err
					}
				}
			} else {
				r.reply(sc.id, msg)
			}
		}
		if err := to.Write(sc.ctx, typ, msg); err != nil {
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
// other message. conn is the screen connection it came on.
func (r *Relay) request(conn uint64, msg []byte) uint64 {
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
	r.fwd.Lock() // after a turn/start the gate passed, before any it checks next
	defer r.fwd.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last++
	clear(r.pending) // an older request's reply can no longer register
	r.pending[pendingKey{conn, key}] = r.last
	r.lastOn = conn
	r.put("", r.last)
	return r.last
}

// pendingKey is a thread request: its screen connection and its id there
// (each connection numbers its own requests).
type pendingKey struct {
	conn uint64
	id   string
}

// ending marks a later screen connection as ending: a reply read on it from
// now on registers nothing, as no screen may show its thread. If the screen's
// newest thread request came on it, answered or not, the thread the screen
// shows is not known from now on: in the same step the empty thread is
// queued and the route is unknown (Native gone, the gate refusing), so a
// registration of that thread the host takes meanwhile opens nothing. Once
// the relay ends (sc.ctx done) it only marks. An error is a Native that
// could not be removed.
func (r *Relay) ending(sc screenConn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.gone[sc.id]; ok {
		return nil
	}
	r.gone[sc.id] = 0
	if sc.ctx.Err() != nil || r.last == 0 || r.lastOn != sc.id {
		return nil
	}
	r.gone[sc.id] = r.last
	r.put("", r.last)
	return r.setUnknown()
}

// forget drops the mark of a later screen connection that ended.
func (r *Relay) forget(conn uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.gone, conn)
}

// left notes the end of a later screen connection. If the screen's newest
// thread request came on it after ending emptied the route (or ending did
// not), no screen connection that asked for that thread is left, so the
// thread the screen shows is not known: the empty thread is registered, and
// the route is unknown (Native gone) until the host takes it, since
// meanwhile it may hold the thread that connection asked for. An error is a
// Native that could not be removed.
func (r *Relay) left(conn uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.pending {
		if k.conn == conn {
			delete(r.pending, k)
		}
	}
	if r.last == 0 || r.lastOn != conn || r.gone[conn] == r.last {
		return nil
	}
	r.put("", r.last)
	return r.setUnknown()
}

// hold returns once the host took a registration of request gen or a newer
// one, after Hold, or at Close. Past Hold, or at once while the route is
// unknown already, the route is unknown until such a registration is taken:
// Native is gone before hold returns. An error is a Native that could not be
// removed: the request must not go on.
func (r *Relay) hold(ctx context.Context, gen uint64) error {
	limit := r.o.After(r.o.Hold)
	for {
		r.mu.Lock()
		if r.acked >= gen {
			r.mu.Unlock()
			return nil
		}
		if r.unknown { // lines are pasted already: no wait for this one
			err := r.setUnknown()
			r.mu.Unlock()
			return err
		}
		taken := r.taken
		r.mu.Unlock()
		select {
		case <-taken:
		case <-ctx.Done():
			return ctx.Err() // the request must not go on
		case <-limit:
			r.mu.Lock()
			var err error
			if r.acked < gen {
				err = r.setUnknown()
			}
			r.mu.Unlock()
			return err
		}
	}
}

// reply registers the thread a reply to the screen's newest thread request
// names, unless it is ephemeral. An error, or the reply to an older request,
// leaves the address as it is. conn is the screen connection it goes to.
func (r *Relay) reply(conn uint64, msg []byte) {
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
	n, ok := r.pending[pendingKey{conn, key}]
	delete(r.pending, pendingKey{conn, key})
	_, ending := r.gone[conn]
	if !ok || n != r.last || failed || ending {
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

// put leaves thread, which follows request gen, in the mailbox with the next
// revision; r.mu held.
func (r *Relay) put(thread string, gen uint64) {
	r.rev++
	r.want, r.wantGen, r.wantRev, r.wantSet = thread, gen, r.rev, true
	select {
	case r.wake <- struct{}{}:
	default: // a wake is queued: it takes this value too
	}
}

// registration is one value of the mailbox.
type registration struct {
	thread   string
	gen, rev uint64
}

// take empties the mailbox.
func (r *Relay) take() (registration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := registration{r.want, r.wantGen, r.wantRev}, r.wantSet
	r.wantSet = false
	return v, ok
}

// newerPending reports whether a registration newer than revision rev waits.
func (r *Relay) newerPending(rev uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wantSet && r.wantRev > rev
}

// again puts back a registration that failed, unless a newer one came.
func (r *Relay) again(v registration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wantSet {
		r.want, r.wantGen, r.wantRev, r.wantSet = v.thread, v.gen, v.rev, true
	}
}

// refused records that the host refused a registration for good: the route
// is unknown until a newer registration is taken, and a request held for it
// goes on.
func (r *Relay) refused() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.setUnknown()
	close(r.taken) // wakes hold, which finds the route unknown
	r.taken = make(chan struct{})
	return err
}

// ack records that the host took registration v.
func (r *Relay) ack(v registration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen, rev := v.gen, v.rev
	if rev > r.tookRev {
		r.tookRev, r.tookThread = rev, v.thread
	}
	if gen > r.acked {
		r.acked = gen
		close(r.taken)
		r.taken = make(chan struct{})
	}
	if r.unknown && rev >= r.unknownRev {
		if r.o.Native != "" && !r.closed {
			if err := r.restoreNative(); err != nil {
				// The route stays unknown, so lines go on being pasted, and
				// the next registration taken tries again.
				r.log("codex relay: native link not restored: %v", err)
				return
			}
		}
		r.unknown = false
	}
}

// restoreNative puts Native back as a link to the relay's own target; r.mu
// held. A Native already there that names that target is back too. The
// error is the system's cause only: no path, no token.
func (r *Relay) restoreNative() error {
	err := r.o.symlink(r.link, r.o.Native)
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrExist) {
		if target, rerr := os.Readlink(r.o.Native); rerr == nil && target == r.link {
			return nil
		}
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err //nolint:wrapcheck // the cause alone, without the paths
	}
	return err
}

// setUnknown removes Native until the host takes the newest registration
// given so far or a newer one; r.mu held. An error is a Native still there.
func (r *Relay) setUnknown() error {
	r.unknown, r.unknownRev = true, r.rev
	if r.o.Native == "" {
		return nil
	}
	if err := r.o.remove(r.o.Native); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", errNativeStuck, err)
	}
	return nil
}

// drain sends the newest registration, one at a time, until Close; a failed
// one again after a pause that doubles up to RetryMax, unless a newer one
// came meanwhile, and one refused for good never again.
func (r *Relay) drain() {
	defer close(r.drained)
	pause := r.o.Retry
	var sent uint64 // the revision the last attempt carried
	for {
		v, ok := r.take()
		if !ok {
			select {
			case <-r.ctx.Done():
				return
			case <-r.wake:
			}
			continue
		}
		if v.rev != sent {
			sent, pause = v.rev, r.o.Retry // a newer registration does not inherit the old backoff
		}
		var err error
		if r.o.Register != nil {
			err = r.o.Register(r.ctx, v.thread, v.rev)
		}
		if r.ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
			pause = r.o.Retry
			r.ack(v)
			if r.o.Taken != nil {
				r.o.Taken(v.thread)
			}
			continue
		case errors.Is(err, ErrRefused):
			if err := r.refused(); err != nil {
				r.abort(err)
				return
			}
			continue
		}
		r.again(v)
		timer := r.o.After(pause)
	wait:
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-timer:
				break wait
			case <-r.wake:
				if r.newerPending(v.rev) { // a newer one: no pause for it
					break wait
				}
			}
		}
		pause = min(2*pause, r.o.RetryMax)
	}
}

// abort breaks the link with err and ends the relay: the screen ends with it.
func (r *Relay) abort(err error) {
	r.fail(err)
	r.cancel()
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
