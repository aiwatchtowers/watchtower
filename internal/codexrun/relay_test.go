package codexrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeAppServer is Codex's app-server as far as the relay sees it: a
// WebSocket on a unix socket. Each connection comes out on conns.
type fakeAppServer struct {
	path  string
	conns chan *websocket.Conn
	mu    sync.Mutex
	gone  map[*websocket.Conn]chan struct{}
}

// drop ends the app-server's side of connection c and its handler.
func (s *fakeAppServer) drop(c *websocket.Conn) {
	_ = c.CloseNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	if g, ok := s.gone[c]; ok {
		close(g)
		delete(s.gone, c)
	}
}

func newFakeAppServer(t *testing.T, dir string) *fakeAppServer {
	t.Helper()
	s := &fakeAppServer{path: filepath.Join(dir, "s"), conns: make(chan *websocket.Conn, 4), gone: map[*websocket.Conn]chan struct{}{}}
	ln, err := net.Listen("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	hs := &http.Server{ReadHeaderTimeout: readyLimit, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		c.SetReadLimit(-1)
		gone := make(chan struct{})
		s.mu.Lock()
		s.gone[c] = gone
		s.mu.Unlock()
		s.conns <- c
		select {
		case <-stop:
		case <-gone:
		}
	})}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = hs.Serve(ln)
	}()
	t.Cleanup(func() {
		close(stop)
		_ = hs.Close()
		<-served
	})
	return s
}

// relayRig is a relay between a fake screen and a fake app-server.
type relayRig struct {
	t      *testing.T
	limit  chan struct{}
	relay  *Relay
	server *fakeAppServer
	path   string
	native string
	gate   string // the relay's gate, Native's target
	rec    *recorder
	clock  *relayClock
}

// rigScreenPid is the process every screen connection of a rig comes from
// unless an option says otherwise: the real lookup is darwin's only.
const rigScreenPid = 4242

func newRelayRig(t *testing.T, opts ...func(*RelayOptions)) *relayRig {
	t.Helper()
	return newRelayRigOn(t, nil, opts...)
}

// newRelayRigOn is newRelayRig whose relay listens through wrap(ln), when
// wrap is not nil.
func newRelayRigOn(t *testing.T, wrap func(net.Listener) net.Listener, opts ...func(*RelayOptions)) *relayRig {
	t.Helper()
	dir := shortDir(t)
	r := &relayRig{t: t, limit: deadline(t), server: newFakeAppServer(t, dir), path: filepath.Join(dir, "r"),
		native: filepath.Join(dir, "n"), gate: filepath.Join(dir, "g"), rec: &recorder{entered: make(chan regCall)}, clock: newRelayClock()}
	gate, err := net.Listen("unix", r.gate)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.gate, r.native); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", r.path)
	if err != nil {
		t.Fatal(err)
	}
	o := RelayOptions{Register: r.rec.register, Native: r.native, Gate: gate, After: r.clock.after,
		peer: func(net.Conn) int { return rigScreenPid }}
	for _, f := range opts {
		f(&o)
	}
	if wrap != nil {
		ln = wrap(ln)
	}
	r.relay = NewRelay(ln, r.server.path, o)
	t.Cleanup(r.relay.Close)
	return r
}

// screen connects to the relay as Codex's screen does, and the app-server's
// side of that connection.
func (r *relayRig) screen() (screen, server *websocket.Conn) {
	r.t.Helper()
	screen = dialUnix(r.t, r.path)
	select {
	case server = <-r.server.conns:
	case <-r.limit:
		r.t.Fatal("the relay never reached the app-server")
	}
	return screen, server
}

func dialUnix(t *testing.T, path string) *websocket.Conn {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
	t.Cleanup(client.CloseIdleConnections)
	c, _, err := websocket.Dial(t.Context(), "ws://localhost/", &websocket.DialOptions{HTTPClient: client, CompressionMode: websocket.CompressionDisabled}) //nolint:bodyclose // Dial closes it
	if err != nil {
		t.Fatalf("dial the relay: %v", err)
	}
	c.SetReadLimit(-1)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func send(t *testing.T, c *websocket.Conn, typ websocket.MessageType, msg string) {
	t.Helper()
	if err := c.Write(t.Context(), typ, []byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func receive(t *testing.T, c *websocket.Conn, typ websocket.MessageType, msg string) {
	t.Helper()
	gotType, got, err := c.Read(t.Context())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if gotType != typ || !bytes.Equal(got, []byte(msg)) {
		t.Fatalf("got %v %.80q (%d bytes), want %v %.80q (%d bytes)", gotType, got, len(got), typ, msg, len(msg))
	}
}

// pass sends msg from one side and checks the other gets it unchanged.
func pass(t *testing.T, from, to *websocket.Conn, msg string) {
	t.Helper()
	send(t, from, websocket.MessageText, msg)
	receive(t, to, websocket.MessageText, msg)
}

// recorder is the relay's register: each call comes out on entered, one at
// a time, and returns what the test answers.
type recorder struct {
	mu      sync.Mutex
	got     []string
	revs    []uint64
	entered chan regCall
}

type regCall struct {
	thread string
	rev    uint64
	answer chan error
}

func (rc *recorder) register(ctx context.Context, thread string, rev uint64) error {
	rc.mu.Lock()
	rc.got = append(rc.got, thread)
	rc.revs = append(rc.revs, rev)
	rc.mu.Unlock()
	c := regCall{thread: thread, rev: rev, answer: make(chan error, 1)}
	select {
	case rc.entered <- c:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-c.answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// call is the relay's next registration, still under way: the test answers it.
func (r *relayRig) call(want string) regCall {
	r.t.Helper()
	select {
	case c := <-r.rec.entered:
		if c.thread != want {
			r.t.Fatalf("registered %q, want %q", c.thread, want)
		}
		return c
	case <-r.limit:
		r.t.Fatalf("no registration of %q", want)
	}
	return regCall{}
}

// next is the relay's next registration, which the host takes.
func (r *relayRig) next(want string) { r.call(want).answer <- nil }

// refused is the relay's next registration, which fails.
func (r *relayRig) refused(want string) { r.call(want).answer <- errors.New("host_timeout") }

// refusedForGood is the relay's next registration, which the host refuses.
func (r *relayRig) refusedForGood(want string) {
	r.call(want).answer <- fmt.Errorf("%w: bad_route", ErrRefused)
}

// thread sends the screen's thread request msg: the host takes its "" and
// only then does the app-server get it.
func (r *relayRig) thread(screen, server *websocket.Conn, msg string) {
	r.t.Helper()
	send(r.t, screen, websocket.MessageText, msg)
	r.next("")
	receive(r.t, server, websocket.MessageText, msg)
}

// settled closes the relay and fails on any registration after the ones
// call took, sent or still queued.
func (r *relayRig) settled(took int) {
	r.t.Helper()
	r.relay.Close()
	r.rec.mu.Lock()
	extra := slices.Clone(r.rec.got[took:])
	r.rec.mu.Unlock()
	if v, ok := r.relay.take(); ok {
		extra = append(extra, v.thread)
	}
	if len(extra) > 0 {
		r.t.Errorf("registered more than expected: %q", extra)
	}
}

// nativeUp reports whether the relay's link to the app-server is there.
func (r *relayRig) nativeUp() bool {
	r.t.Helper()
	target, err := os.Readlink(r.native)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	return err == nil && target == r.gate
}

// asked returns once the relay has waited d n times in all, those waits
// still not passed.
func (r *relayRig) asked(d time.Duration, n int) {
	r.t.Helper()
	k := r.clock
	k.mu.Lock()
	defer k.mu.Unlock()
	for {
		seen := 0
		for _, w := range k.kept {
			if w.d == d {
				seen++
			}
		}
		if seen >= n {
			return
		}
		select {
		case w := <-k.asked:
			k.kept = append(k.kept, w)
		case <-r.limit:
			r.t.Fatalf("the relay waited %s %d times, want %d", d, seen, n)
		}
	}
}

// waitAck returns once the host took a registration of request n or newer.
func (r *relayRig) waitAck(n uint64) {
	r.t.Helper()
	for {
		r.relay.mu.Lock()
		acked, taken := r.relay.acked, r.relay.taken
		r.relay.mu.Unlock()
		if acked >= n {
			return
		}
		select {
		case <-taken:
		case <-r.limit:
			r.t.Fatalf("the host never took request %d's registration", n)
		}
	}
}

// relayClock is the relay's clock: a duration passes when the test fires it.
type relayClock struct {
	asked chan relayTimer
	mu    sync.Mutex
	kept  []relayTimer // asked for, not fired yet
}

type relayTimer struct {
	d time.Duration
	c chan time.Time
}

func newRelayClock() *relayClock { return &relayClock{asked: make(chan relayTimer, 64)} }

func (k *relayClock) after(d time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	k.asked <- relayTimer{d, c}
	return c
}

// fire lets the oldest wait of d pass, once the relay asked for one.
func (r *relayRig) fire(d time.Duration) {
	r.t.Helper()
	k := r.clock
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, w := range k.kept {
		if w.d == d {
			k.kept = slices.Delete(k.kept, i, i+1)
			w.c <- time.Time{}
			return
		}
	}
	for {
		select {
		case w := <-k.asked:
			if w.d == d {
				w.c <- time.Time{}
				return
			}
			k.kept = append(k.kept, w)
		case <-r.limit:
			r.t.Fatalf("the relay never waited %s", d)
		}
	}
}

func TestRelayForwardsEveryMessageUnchanged(t *testing.T) {
	r := newRelayRig(t)
	screen, server := r.screen()

	big := `{"jsonrpc":"2.0","id":1,"method":"turn/start","params":{"input":"` + strings.Repeat("x", 40<<10) + `"}}`
	pass(t, screen, server, `{"id":0,"method":"initialize","params":{"clientInfo":{"name":"codex-tui"}}}`)
	pass(t, server, screen, `{"id":0,"result":{"userAgent":"codex"}}`)
	pass(t, screen, server, big)
	pass(t, server, screen, `{"method":"item/agentMessage/delta","params":{"delta":"`+strings.Repeat("y", 40<<10)+`"}}`)
	// A request of the app-server's and the screen's answer to it.
	pass(t, server, screen, `{"id":"approve-1","method":"item/commandExecution/requestApproval","params":{"command":"ls"}}`)
	pass(t, screen, server, `{"id":"approve-1","result":{"decision":"accept"}}`)
	// Bytes the relay cannot read pass as they are.
	pass(t, screen, server, `not json {`)
	send(t, server, websocket.MessageBinary, "\x00\x01binary")
	receive(t, screen, websocket.MessageBinary, "\x00\x01binary")

	// The screen leaving its side is not a broken link.
	_ = screen.Close(websocket.StatusNormalClosure, "")
	<-r.relay.done
	if err := r.relay.Err(); err != nil {
		t.Errorf("Err after the screen left = %v, want nil", err)
	}
	r.settled(0)
}

func TestRelayRegistersTheScreensThread(t *testing.T) {
	t.Run("start, resume and fork, numeric and string ids", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		for i, step := range []struct{ req, reply, thread string }{
			{`{"id":1,"method":"thread/start","params":{"cwd":"/w"}}`, `{"id":1,"result":{"thread":{"id":"thread-a","ephemeral":false}}}`, "thread-a"},
			{`{"id":"2","method":"thread/resume","params":{"threadId":"thread-x"}}`, `{"id":"2","result":{"thread":{"id":"thread-x"}}}`, "thread-x"},
			{`{"id":3,"method":"thread/fork","params":{"threadId":"thread-x"}}`, `{"id":3,"result":{"thread":{"id":"thread-f"}}}`, "thread-f"},
		} {
			r.thread(screen, server, step.req)
			pass(t, server, screen, step.reply)
			r.next(step.thread)
			if t.Failed() {
				t.Fatalf("step %d", i)
			}
		}
		r.settled(6)
	})
	t.Run("an ephemeral thread is skipped", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		pass(t, screen, server, `{"id":1,"method":"thread/start","params":{"ephemeral":true}}`)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"title-helper","ephemeral":true}}}`)
		r.thread(screen, server, `{"id":2,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"helper-2","ephemeral":true}}}`)
		r.settled(1)
	})
	t.Run("an error reply leaves no thread", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/resume","params":{"threadId":"gone"}}`)
		pass(t, server, screen, `{"id":1,"error":{"code":-32600,"message":"no rollout"},"result":{"thread":{"id":"gone"}}}`)
		r.settled(1)
	})
	t.Run("a closed connection leaves no thread", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		_ = server.CloseNow()
		<-r.relay.Broken()
		<-r.relay.done
		if r.relay.Err() == nil {
			t.Error("Err = nil after the app-server's connection ended, want the broken link")
		}
		r.settled(1)
	})
	t.Run("only the newest request's reply counts", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		r.thread(screen, server, `{"id":2,"method":"thread/resume","params":{"threadId":"thread-b"}}`)
		r.relay.mu.Lock()
		if len(r.relay.pending) != 1 {
			t.Errorf("pending = %v, want only the newest request", r.relay.pending)
		}
		r.relay.mu.Unlock()
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		// Other messages carrying the id are not replies.
		pass(t, server, screen, `{"id":2,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"method":"thread/started","params":{"thread":{"id":"thread-z"}}}`)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"thread-b"}}}`)
		r.next("thread-b")
		// A second reply to the same id is no longer waited for.
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"thread-c"}}}`)
		r.settled(3)
	})
	t.Run("a thread request waits for its registration; replies never do", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		req := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req)
		c := r.call("")       // under way
		r.asked(relayHold, 1) // the request's pump waits for it
		pass(t, server, screen, `{"method":"thread/status/changed","params":{}}`)
		c.answer <- nil
		receive(t, server, websocket.MessageText, req) // the first the app-server gets
		r.settled(1)
	})
	t.Run("a refused registration is sent again until the host takes it", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		req := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req)
		r.refused("")
		r.fire(relayRetry)
		r.next("")
		receive(t, server, websocket.MessageText, req)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		r.refused("thread-a")
		r.fire(relayRetry)
		r.next("thread-a")
		if !r.nativeUp() {
			t.Error("the relay's link went while every request was held until taken")
		}
		r.settled(4)
		// A value sent again keeps its revision; a newer value has a higher one.
		if !slices.Equal(r.rec.revs, []uint64{1, 1, 2, 2}) {
			t.Errorf("revisions = %v, want [1 1 2 2]", r.rec.revs)
		}
	})
	t.Run("past Hold the request goes, and lines cannot be sent until a registration is taken", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		req := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req)
		r.refused("") // the host is down
		r.fire(relayHold)
		receive(t, server, websocket.MessageText, req)
		if r.nativeUp() {
			t.Fatal("the relay's link is there while the host may hold the thread the screen left")
		}
		r.fire(relayRetry)
		r.next("")
		r.waitAck(1)
		if !r.nativeUp() {
			t.Error("the relay's link did not come back once the host took the empty thread")
		}
		r.settled(2)
	})
	t.Run("overlapping requests: a reply to the older one never registers", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		req2 := `{"id":2,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req2) // before the reply to 1
		c := r.call("")
		r.asked(relayHold, 2) // req2 is recorded
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		c.answer <- nil
		receive(t, server, websocket.MessageText, req2)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"thread-b"}}}`)
		r.next("thread-b")
		r.settled(3)
	})
	t.Run("overlapping requests: a newer request supersedes a refused thread", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		a := r.call("thread-a")
		req2 := `{"id":2,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req2)
		r.asked(relayHold, 2) // req2 is recorded and its "" waits in the mailbox
		a.answer <- errors.New("host_timeout")
		r.next("") // not thread-a again: B's switch wins
		receive(t, server, websocket.MessageText, req2)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"thread-b"}}}`)
		r.next("thread-b")
		r.settled(4)
	})
	t.Run("Close cancels a register under way", func(t *testing.T) {
		r := newRelayRig(t)
		screen, _ := r.screen()
		send(t, screen, websocket.MessageText, `{"id":1,"method":"thread/start","params":{}}`)
		r.call("")   // never answered
		r.settled(1) // returns: the register's context ended
	})
}

// N2: a host that keeps failing is asked less and less often, one that
// refuses for good is not asked again, and the screen stalls for one Hold at
// most: once the route is unknown, lines are pasted, so a request goes on.
func TestRelayRegistrationLimits(t *testing.T) {
	t.Run("each failure in a row doubles the pause, up to RetryMax; a taken one resets it", func(t *testing.T) {
		r := newRelayRig(t, func(o *RelayOptions) { o.Hold = time.Hour }) // apart from every pause
		screen, server := r.screen()
		req := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req)
		r.refused("")
		for _, d := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second,
			2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
			r.fire(d)
			r.refused("")
		}
		r.fire(relayRetryMax)
		r.next("")
		receive(t, server, websocket.MessageText, req)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		r.refused("thread-a")
		r.fire(relayRetry)
		r.next("thread-a")
		r.settled(11)
	})
	t.Run("a newer registration starts at the first pause, not at the one older failures built", func(t *testing.T) {
		r := newRelayRig(t, func(o *RelayOptions) { o.Hold = time.Hour })
		screen, server := r.screen()
		req1 := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req1)
		r.refused("")
		r.fire(relayRetry)
		r.refused("")
		r.fire(2 * relayRetry)
		r.refused("") // revision 1 now waits a second
		r.asked(4*relayRetry, 1)
		r.fire(time.Hour) // the Hold passes: request 1 goes on, so request 2 is read
		receive(t, server, websocket.MessageText, req1)
		send(t, screen, websocket.MessageText, `{"id":2,"method":"thread/start","params":{}}`)
		c := r.call("")
		if c.rev != 2 {
			t.Fatalf("registered revision %d, want 2", c.rev)
		}
		c.answer <- errors.New("host_timeout")
		r.asked(relayRetry, 1) // not the second the old failures built
	})
	t.Run("a wake with no newer registration pending does not skip the pause", func(t *testing.T) {
		var calls atomic.Int32
		var paused atomic.Bool
		early := make(chan bool, 1)
		r := newRelayRig(t, func(o *RelayOptions) {
			o.Hold = time.Hour
			reg := o.Register
			o.Register = func(ctx context.Context, th string, rev uint64) error {
				if calls.Add(1) == 3 {
					early <- !paused.Load()
				}
				return reg(ctx, th, rev)
			}
		})
		screen, server := r.screen()
		req1 := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req1)
		c1 := r.call("") // under way while request 2 comes: its wake is queued
		r.fire(time.Hour)
		receive(t, server, websocket.MessageText, req1)
		req2 := `{"id":2,"method":"thread/start","params":{}}`
		pass(t, screen, server, req2) // registration 2 is in the mailbox
		c1.answer <- nil
		r.refused("") // registration 2 fails; the wake of its own put is still queued
		r.asked(relayRetry, 1)
		paused.Store(true)
		r.fire(relayRetry)
		r.next("")
		if <-early {
			t.Error("the retry went before the pause passed")
		}
	})
	t.Run("a registration refused for good is not sent again, and the route stays unknown", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		req1 := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req1)
		r.refusedForGood("")
		receive(t, server, websocket.MessageText, req1) // no Hold passed
		if r.nativeUp() {
			t.Fatal("the relay's link is there while the host holds the thread the screen left")
		}
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		a := r.call("thread-a")
		req2 := `{"id":2,"method":"thread/start","params":{}}`
		pass(t, screen, server, req2) // at once: the route is unknown
		a.answer <- nil               // request 1's thread: the screen has left it
		r.next("")
		r.waitAck(2)
		if !r.nativeUp() {
			t.Error("the relay's link did not come back once the host took request 2's empty thread")
		}
		r.settled(3)
	})
	t.Run("once past Hold, a later request goes at once until a registration is taken", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		req1 := `{"id":1,"method":"thread/start","params":{}}`
		send(t, screen, websocket.MessageText, req1)
		r.refused("")
		r.fire(relayHold)
		receive(t, server, websocket.MessageText, req1)
		pass(t, screen, server, `{"id":2,"method":"thread/start","params":{}}`) // no second Hold
		r.next("")                                                              // request 2's, at once: no pause for a newer one
		r.waitAck(2)
		if !r.nativeUp() {
			t.Error("the relay's link did not come back once the host took request 2's empty thread")
		}
		r.settled(2)
	})
	noRemove := func(o *RelayOptions) { o.remove = func(string) error { return fs.ErrPermission } }
	for name, refuse := range map[string]func(*relayRig){
		"past Hold":        func(r *relayRig) { r.refused(""); r.fire(relayHold) },
		"refused for good": func(r *relayRig) { r.refusedForGood("") },
	} {
		t.Run("a link that cannot be removed breaks the relay; the request never goes: "+name, func(t *testing.T) {
			r := newRelayRig(t, noRemove)
			screen, server := r.screen()
			send(t, screen, websocket.MessageText, `{"id":1,"method":"thread/start","params":{}}`)
			refuse(r)
			select {
			case <-r.relay.Broken():
			case <-r.limit:
				t.Fatal("the relay did not break")
			}
			if err := r.relay.Err(); err == nil || !strings.Contains(err.Error(), "could not be removed") {
				t.Errorf("Err = %v, want the link that stayed", err)
			}
			if _, msg, err := server.Read(t.Context()); err == nil {
				t.Errorf("the app-server got %q, want nothing past a link that stayed", msg)
			}
			r.relay.Close()
		})
	}
}

func TestRelayFailures(t *testing.T) {
	t.Run("a cancel during the hold never forwards the request", func(t *testing.T) {
		r := newRelayRig(t, func(o *RelayOptions) { o.Hold = time.Hour })
		screen, server := r.screen()
		send(t, screen, websocket.MessageText, `{"id":1,"method":"thread/start","params":{}}`)
		r.asked(time.Hour, 1) // held
		r.relay.abort(errors.New("broken"))
		<-r.relay.done
		// A request still held at the cancel is an error, which pump drops.
		if err := r.relay.hold(r.relay.ctx, 1); err == nil {
			t.Error("hold after the cancel = nil, want an error: the request would go on")
		}
		if _, msg, err := server.Read(t.Context()); err == nil {
			t.Errorf("the app-server got %q after the cancel", msg)
		}
	})
	t.Run("the break is recorded before the screen's connection ends", func(t *testing.T) {
		ending, resume := make(chan struct{}, 1), make(chan struct{})
		var once sync.Once
		r := newRelayRig(t, func(o *RelayOptions) {
			o.screenEnds = func() {
				ending <- struct{}{}
				<-resume
			}
		})
		t.Cleanup(func() { once.Do(func() { close(resume) }) })
		screen, server := r.screen()
		_ = server.CloseNow()
		select {
		case <-ending:
		case <-r.limit:
			t.Fatal("the relay never ended the screen's connection")
		}
		select {
		case <-r.relay.Broken():
		default:
			t.Error("the screen's connection ends before the link's break is recorded")
		}
		once.Do(func() { close(resume) })
		if _, _, err := screen.Read(t.Context()); err == nil {
			t.Error("the screen's connection did not end")
		}
	})
	t.Run("the app-server does not answer", func(t *testing.T) {
		dir := shortDir(t)
		ln, err := net.Listen("unix", filepath.Join(dir, "r"))
		if err != nil {
			t.Fatal(err)
		}
		relay := NewRelay(ln, filepath.Join(dir, "none"), RelayOptions{})
		t.Cleanup(relay.Close)
		client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", filepath.Join(dir, "r"))
		}}}
		t.Cleanup(client.CloseIdleConnections)
		_, resp, err := websocket.Dial(t.Context(), "ws://localhost/", &websocket.DialOptions{HTTPClient: client})
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil || resp == nil || resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("dial = %v, %v; want 502", resp, err)
		}
		<-relay.Broken()
		if relay.Err() == nil {
			t.Error("Err = nil, want the app-server's silence")
		}
	})
	t.Run("closed before a screen connected", func(t *testing.T) {
		r := newRelayRig(t)
		r.relay.Close()
		<-r.relay.done
		if err := r.relay.Err(); err != nil {
			t.Errorf("Err = %v, want nil after Close", err)
		}
		if _, err := net.Dial("unix", r.path); err == nil {
			t.Error("the relay's socket still answers after Close")
		}
	})
	t.Run("closed while the screen is connected", func(t *testing.T) {
		r := newRelayRig(t)
		screen, _ := r.screen()
		r.relay.Close()
		if r.relay.Err() != nil {
			t.Errorf("Err = %v, want nil after Close", r.relay.Err())
		}
		if _, _, err := screen.Read(t.Context()); err == nil || errors.Is(err, context.Canceled) {
			t.Errorf("the screen's read after Close = %v, want its connection ended", err)
		}
	})
}

// TestRelayAckKeepsTheRouteUnknownWhileNativeIsNotBack: a registration taken
// clears the unknown route only once Native is a link to the relay's target
// again. A failed restore is logged (the cause, no path) and leaves the route
// unknown, so lines go on being pasted and the next one taken tries again.
func TestRelayAckKeepsTheRouteUnknownWhileNativeIsNotBack(t *testing.T) {
	newUnknown := func(t *testing.T, symlink func(string, string) error) (*Relay, *[]string) {
		t.Helper()
		dir := shortDir(t)
		var logs []string
		r := &Relay{taken: make(chan struct{}), link: filepath.Join(dir, "g"), unknown: true, unknownRev: 1,
			o: RelayOptions{Native: filepath.Join(dir, "n"), Log: func(line string) { logs = append(logs, line) }, symlink: symlink}}
		return r, &logs
	}
	pointsAtTarget := func(r *Relay) bool {
		target, err := os.Readlink(r.o.Native)
		return err == nil && target == r.link
	}
	t.Run("a failed restore keeps the route unknown and logs the cause, and the next ack tries again", func(t *testing.T) {
		fail := true
		r, logs := newUnknown(t, func(old, native string) error {
			if fail {
				return &os.LinkError{Op: "symlink", Old: old, New: native, Err: fs.ErrPermission}
			}
			return os.Symlink(old, native)
		})
		r.ack(registration{gen: 1, rev: 1})
		if !r.unknown {
			t.Fatal("the route counts as known with Native not back")
		}
		if len(*logs) != 1 || !strings.Contains((*logs)[0], "native link not restored") || !strings.Contains((*logs)[0], fs.ErrPermission.Error()) {
			t.Fatalf("logs = %q, want one line with the cause", *logs)
		}
		if strings.Contains((*logs)[0], r.o.Native) || strings.Contains((*logs)[0], r.link) {
			t.Errorf("the log line %q carries a path", (*logs)[0])
		}
		fail = false
		r.ack(registration{gen: 2, rev: 2})
		if r.unknown || !pointsAtTarget(r) {
			t.Errorf("unknown = %v, link back = %v after a restore that worked", r.unknown, pointsAtTarget(r))
		}
	})
	t.Run("a Native already linked to the target counts as back", func(t *testing.T) {
		r, logs := newUnknown(t, os.Symlink)
		if err := os.Symlink(r.link, r.o.Native); err != nil {
			t.Fatal(err)
		}
		r.ack(registration{gen: 1, rev: 1})
		if r.unknown || len(*logs) != 0 {
			t.Errorf("unknown = %v, logs = %q; want known, no log", r.unknown, *logs)
		}
	})
	t.Run("a Native that names another target keeps the route unknown", func(t *testing.T) {
		r, logs := newUnknown(t, os.Symlink)
		if err := os.Symlink(r.link+"x", r.o.Native); err != nil {
			t.Fatal(err)
		}
		r.ack(registration{gen: 1, rev: 1})
		if !r.unknown || len(*logs) != 1 {
			t.Errorf("unknown = %v, logs = %q; want unknown, one log line", r.unknown, *logs)
		}
	})
}
