package codexrun

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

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
	rec    *recorder
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()
	dir := shortDir(t)
	r := &relayRig{t: t, limit: deadline(t), server: newFakeAppServer(t, dir), path: filepath.Join(dir, "r"), rec: newRecorder()}
	ln, err := net.Listen("unix", r.path)
	if err != nil {
		t.Fatal(err)
	}
	r.relay = NewRelay(ln, r.server.path, r.rec.register)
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
// a time, and holds while hold is open.
type recorder struct {
	mu      sync.Mutex
	got     []string
	entered chan string
	hold    chan struct{}
}

func newRecorder() *recorder {
	released := make(chan struct{})
	close(released)
	return &recorder{entered: make(chan string), hold: released}
}

func (rc *recorder) register(ctx context.Context, thread string) {
	rc.mu.Lock()
	rc.got = append(rc.got, thread)
	hold := rc.hold
	rc.mu.Unlock()
	select {
	case rc.entered <- thread:
	case <-ctx.Done():
		return
	}
	select {
	case <-hold:
	case <-ctx.Done():
	}
}

// next is the relay's next registration.
func (r *relayRig) next(want string) {
	r.t.Helper()
	select {
	case got := <-r.rec.entered:
		if got != want {
			r.t.Fatalf("registered %q, want %q", got, want)
		}
	case <-r.limit:
		r.t.Fatalf("no registration of %q", want)
	}
}

// settled closes the relay and fails on any registration after the ones
// next took, sent or still queued.
func (r *relayRig) settled(took int) {
	r.t.Helper()
	r.relay.Close()
	r.rec.mu.Lock()
	extra := slices.Clone(r.rec.got[took:])
	r.rec.mu.Unlock()
	if v, ok := r.relay.box.take(); ok {
		extra = append(extra, v)
	}
	if len(extra) > 0 {
		r.t.Errorf("registered more than expected: %q", extra)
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
			pass(t, screen, server, step.req)
			r.next("")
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
		pass(t, screen, server, `{"id":2,"method":"thread/start","params":{}}`)
		r.next("")
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"helper-2","ephemeral":true}}}`)
		r.settled(1)
	})
	t.Run("an error reply leaves no thread", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		pass(t, screen, server, `{"id":1,"method":"thread/resume","params":{"threadId":"gone"}}`)
		r.next("")
		pass(t, server, screen, `{"id":1,"error":{"code":-32600,"message":"no rollout"},"result":{"thread":{"id":"gone"}}}`)
		r.settled(1)
	})
	t.Run("a closed connection leaves no thread", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		pass(t, screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		r.next("")
		_ = server.CloseNow()
		<-r.relay.Done()
		if r.relay.Err() == nil {
			t.Error("Err = nil after the app-server's connection ended, want the broken link")
		}
		r.settled(1)
	})
	t.Run("only the newest request's reply counts", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		pass(t, screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		r.next("")
		pass(t, screen, server, `{"id":2,"method":"thread/resume","params":{"threadId":"thread-b"}}`)
		r.next("")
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
	t.Run("a slow register never delays a forward; only the newest is sent", func(t *testing.T) {
		r := newRelayRig(t)
		hold := make(chan struct{})
		r.rec.mu.Lock()
		r.rec.hold = hold
		r.rec.mu.Unlock()
		screen, server := r.screen()
		pass(t, screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		r.next("") // and holds
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"thread-a"}}}`)
		pass(t, screen, server, `{"id":2,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"thread-b"}}}`)
		pass(t, screen, server, `{"id":3,"method":"turn/start","params":{"threadId":"thread-b"}}`)
		r.rec.mu.Lock()
		close(hold)
		r.rec.mu.Unlock()
		r.next("thread-b")
		r.settled(2)
	})
	t.Run("Close cancels a register under way", func(t *testing.T) {
		r := newRelayRig(t)
		r.rec.mu.Lock()
		r.rec.hold = make(chan struct{}) // never opens
		r.rec.mu.Unlock()
		screen, server := r.screen()
		pass(t, screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		r.next("")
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
		relay := NewRelay(ln, filepath.Join(dir, "none"), nil)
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
		<-relay.Done()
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
