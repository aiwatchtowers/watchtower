package codexrun

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeAppServer is Codex's app-server as far as the relay sees it: a
// WebSocket on a unix socket. Each connection comes out on conns.
type fakeAppServer struct {
	path  string
	conns chan *websocket.Conn
}

func newFakeAppServer(t *testing.T, dir string) *fakeAppServer {
	t.Helper()
	s := &fakeAppServer{path: filepath.Join(dir, "s"), conns: make(chan *websocket.Conn, 4)}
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
		s.conns <- c
		<-stop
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
	rec    *recorder
	clock  *relayClock
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()
	dir := shortDir(t)
	r := &relayRig{t: t, limit: deadline(t), server: newFakeAppServer(t, dir), path: filepath.Join(dir, "r"),
		native: filepath.Join(dir, "n"), rec: &recorder{entered: make(chan regCall)}, clock: newRelayClock()}
	if err := os.Symlink(r.server.path, r.native); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", r.path)
	if err != nil {
		t.Fatal(err)
	}
	r.relay = NewRelay(ln, r.server.path, RelayOptions{Register: r.rec.register, Native: r.native, After: r.clock.after})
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
	entered chan regCall
}

type regCall struct {
	thread string
	answer chan error
}

func (rc *recorder) register(ctx context.Context, thread string) error {
	rc.mu.Lock()
	rc.got = append(rc.got, thread)
	rc.mu.Unlock()
	c := regCall{thread: thread, answer: make(chan error, 1)}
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
	if v, _, ok := r.relay.take(); ok {
		extra = append(extra, v)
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
	return err == nil && target == r.server.path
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
	<-r.relay.Done()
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
		<-r.relay.Done()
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

func TestRelayFailures(t *testing.T) {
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
	t.Run("one screen only; the socket goes once it connected", func(t *testing.T) {
		r := newRelayRig(t)
		r.screen()
		if _, err := net.Dial("unix", r.path); err == nil {
			t.Error("a second connection reached the relay")
		}
	})
	t.Run("closed before a screen connected", func(t *testing.T) {
		r := newRelayRig(t)
		r.relay.Close()
		<-r.relay.Done()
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
