package codexrun

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/coder/websocket"
)

// The screen's later connections: Codex's TUI opens one to its --remote
// address for the /resume session picker, from the same process.

// laterRig is a relay rig whose later screen connections report their end.
func laterRig(t *testing.T, opts ...func(*RelayOptions)) (*relayRig, chan uint64) {
	t.Helper()
	ended := make(chan uint64, 8)
	r := newRelayRig(t, append([]func(*RelayOptions){func(o *RelayOptions) {
		o.laterEnds = func(id uint64) { ended <- id }
	}}, opts...)...)
	return r, ended
}

// laterEnded returns once a later screen connection of the relay ended.
func (r *relayRig) laterEnded(ended chan uint64) {
	r.t.Helper()
	select {
	case <-ended:
	case <-r.limit:
		r.t.Fatal("the relay never ended the later connection")
	}
}

// runEnded returns once the relay ended.
func (r *relayRig) runEnded() {
	r.t.Helper()
	select {
	case <-r.relay.Done():
	case <-r.limit:
		r.t.Fatal("the relay never ended")
	}
}

// dialRefused dials the relay and expects no WebSocket to open.
func dialRefused(t *testing.T, path string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
	t.Cleanup(client.CloseIdleConnections)
	c, resp, err := websocket.Dial(t.Context(), "ws://localhost/", &websocket.DialOptions{HTTPClient: client})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		_ = c.CloseNow()
		t.Fatal("a connection from another process reached the app-server")
	}
}

// otherPeer makes every connection after the first come from another
// process.
func otherPeer(o *RelayOptions) {
	var n atomic.Int32
	o.peer = func(net.Conn) int { return 100 + int(n.Add(1)) }
}

func TestRelayLaterScreenConnections(t *testing.T) {
	t.Run("the screen's own later connection is relayed, its socket stays until the run ends", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		picker, pickerServer := r.screen()
		pass(t, picker, pickerServer, `{"id":1,"method":"thread/list","params":{}}`)
		pass(t, pickerServer, picker, `{"id":1,"result":{"data":[]}}`)
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
		if _, err := os.Stat(r.path); err != nil {
			t.Errorf("the relay socket is gone while the screen is connected: %v", err)
		}
		r.settled(0) // a list moves nothing
		if _, err := os.Lstat(r.path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the relay socket after the run = %v, want gone", err)
		}
	})
	t.Run("a connection from another process is refused", func(t *testing.T) {
		r := newRelayRig(t, otherPeer)
		screen, server := r.screen()
		dialRefused(t, r.path)
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
		select {
		case <-r.server.conns:
			t.Error("the refused connection reached the app-server")
		default:
		}
		select {
		case <-r.relay.Done():
			t.Error("a refused connection ended the run")
		default:
		}
	})
	t.Run("a resume on the picker's connection moves the route; ids are per connection", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"A"}}}`)
		r.next("A")
		picker, pickerServer := r.screen()
		r.thread(picker, pickerServer, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		// The main connection's own id 1 is not the picker's request.
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"X"}}}`)
		pass(t, pickerServer, picker, `{"id":1,"result":{"thread":{"id":"B"}}}`)
		r.next("B")
		r.settled(4)
	})
	t.Run("a list on the picker's connection leaves the route", func(t *testing.T) {
		r, ended := laterRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"A"}}}`)
		r.next("A")
		picker, pickerServer := r.screen()
		pass(t, picker, pickerServer, `{"id":"initialize","method":"initialize","params":{}}`)
		pass(t, pickerServer, picker, `{"id":"initialize","result":{}}`)
		pass(t, picker, pickerServer, `{"id":1,"method":"thread/list","params":{}}`)
		pass(t, pickerServer, picker, `{"id":1,"result":{"data":[{"id":"B"}]}}`)
		_ = picker.Close(websocket.StatusNormalClosure, "")
		r.laterEnded(ended)
		r.thread(screen, server, `{"id":2,"method":"thread/resume","params":{"threadId":"A"}}`)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"A"}}}`)
		r.next("A")
		r.settled(4)
	})
	t.Run("the picker's connection closes mid-request: the route goes empty", func(t *testing.T) {
		r, ended := laterRig(t)
		screen, server := r.screen()
		r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
		pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"A"}}}`)
		r.next("A")
		picker, pickerServer := r.screen()
		r.thread(picker, pickerServer, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		_ = picker.CloseNow()
		r.next("") // no screen shows the thread it asked for
		r.laterEnded(ended)
		// Its reply comes too late: the connection is gone.
		_ = pickerServer.Write(t.Context(), websocket.MessageText, []byte(`{"id":1,"result":{"thread":{"id":"B"}}}`))
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
		r.settled(4)
	})
	t.Run("the picker's connection closes while its request is held", func(t *testing.T) {
		r, ended := laterRig(t)
		screen, server := r.screen()
		picker, _ := r.screen()
		send(t, picker, websocket.MessageText, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		c := r.call("")
		_ = picker.CloseNow()
		c.answer <- nil
		r.next("")
		r.laterEnded(ended)
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
		r.settled(2)
	})
	t.Run("a later connection that ends after a newer request elsewhere moves nothing", func(t *testing.T) {
		r, ended := laterRig(t)
		screen, server := r.screen()
		picker, pickerServer := r.screen()
		r.thread(picker, pickerServer, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		pass(t, pickerServer, picker, `{"id":1,"result":{"thread":{"id":"B"}}}`)
		r.next("B")
		r.thread(screen, server, `{"id":2,"method":"thread/resume","params":{"threadId":"B"}}`)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"B"}}}`)
		r.next("B")
		_ = picker.CloseNow()
		r.laterEnded(ended)
		r.settled(4)
	})
	t.Run("the app-server ends a later connection: the run goes on", func(t *testing.T) {
		r, ended := laterRig(t)
		screen, server := r.screen()
		picker, pickerServer := r.screen()
		_ = pickerServer.CloseNow()
		r.laterEnded(ended)
		if _, _, err := picker.Read(t.Context()); err == nil {
			t.Error("the picker's connection did not end")
		}
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
		select {
		case <-r.relay.Broken():
			t.Errorf("a later connection's end broke the run: %v", r.relay.Err())
		default:
		}
	})
	t.Run("the app-server is lost while two connections are open", func(t *testing.T) {
		r := newRelayRig(t)
		screen, server := r.screen()
		picker, pickerServer := r.screen()
		_, _ = server.CloseNow(), pickerServer.CloseNow()
		r.runEnded()
		if err := r.relay.Err(); err == nil || !strings.Contains(err.Error(), "app-server") {
			t.Errorf("Err = %v, want the app-server's end", err)
		}
		for _, c := range []*websocket.Conn{screen, picker} {
			if _, _, err := c.Read(t.Context()); err == nil {
				t.Error("a screen connection did not end")
			}
		}
	})
	t.Run("the first connection ends while a later one is open: the run ends", func(t *testing.T) {
		r := newRelayRig(t)
		screen, _ := r.screen()
		picker, _ := r.screen()
		_ = screen.CloseNow()
		r.runEnded()
		if err := r.relay.Err(); err != nil {
			t.Errorf("Err = %v, want nil: the screen left", err)
		}
		if _, _, err := picker.Read(t.Context()); err == nil {
			t.Error("the later connection outlived the run")
		}
		if _, err := os.Lstat(r.path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the relay socket after the run = %v, want gone", err)
		}
	})
	t.Run("a link that cannot be removed for a later connection's request breaks the run", func(t *testing.T) {
		r := newRelayRig(t, func(o *RelayOptions) {
			o.remove = func(string) error { return fs.ErrPermission }
		})
		screen, _ := r.screen()
		picker, pickerServer := r.screen()
		send(t, picker, websocket.MessageText, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		r.refused("")
		r.fire(relayHold)
		r.runEnded()
		if err := r.relay.Err(); err == nil || !strings.Contains(err.Error(), "could not be removed") {
			t.Errorf("Err = %v, want the link's removal", err)
		}
		if _, msg, err := pickerServer.Read(t.Context()); err == nil {
			t.Errorf("the app-server got %q: the request went on", msg)
		}
		for _, c := range []*websocket.Conn{screen, picker} {
			if _, _, err := c.Read(t.Context()); err == nil {
				t.Error("a screen connection did not end")
			}
		}
	})
}

// takenRig is a later-connections rig that reports each registration the
// host took, once the relay acted on it.
func takenRig(t *testing.T, opts ...func(*RelayOptions)) (r *relayRig, ended chan uint64, taken chan string) {
	t.Helper()
	taken = make(chan string, 16)
	r, ended = laterRig(t, append([]func(*RelayOptions){func(o *RelayOptions) {
		o.Taken = func(thread string) { taken <- thread }
	}}, opts...)...)
	return r, ended, taken
}

// tookThread returns once the host took the registration of want.
func (r *relayRig) tookThread(taken chan string, want string) {
	r.t.Helper()
	select {
	case got := <-taken:
		if got != want {
			r.t.Fatalf("the host took %q, want %q", got, want)
		}
	case <-r.limit:
		r.t.Fatalf("the host never took %q", want)
	}
}

func TestRelayLaterConnectionEnds(t *testing.T) {
	t.Run("without the screen's pid there is one screen connection only", func(t *testing.T) {
		r := newRelayRig(t, func(o *RelayOptions) { o.peer = func(net.Conn) int { return 0 } })
		screen, server := r.screen()
		if _, err := os.Lstat(r.path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the relay socket while the screen is connected = %v, want gone", err)
		}
		dialRefused(t, r.path)
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
	})
	t.Run("the connection of an answered request ends: no Native until the host takes the empty thread", func(t *testing.T) {
		r, ended, taken := takenRig(t)
		_, _ = r.screen()
		picker, pickerServer := r.screen()
		r.thread(picker, pickerServer, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		r.tookThread(taken, "")
		pass(t, pickerServer, picker, `{"id":1,"result":{"thread":{"id":"B"}}}`)
		r.next("B")
		r.tookThread(taken, "B")
		if !r.nativeUp() {
			t.Fatal("no Native while the host holds the thread on screen")
		}
		_ = picker.CloseNow()
		c := r.call("")
		r.laterEnded(ended)
		if r.nativeUp() {
			t.Error("Native is there while the host may still hold the thread the screen left")
		}
		c.answer <- nil
		r.tookThread(taken, "")
		if !r.nativeUp() {
			t.Error("Native did not come back once the host took the empty thread")
		}
		r.settled(3)
	})
	t.Run("the thread the screen left, taken late, brings no Native back", func(t *testing.T) {
		r, ended, taken := takenRig(t)
		_, _ = r.screen()
		picker, pickerServer := r.screen()
		r.thread(picker, pickerServer, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		r.tookThread(taken, "")
		pass(t, pickerServer, picker, `{"id":1,"result":{"thread":{"id":"B"}}}`)
		late := r.call("B")
		_ = picker.CloseNow()
		r.laterEnded(ended)
		late.answer <- nil
		r.tookThread(taken, "B")
		if r.nativeUp() {
			t.Error("Native came back with the thread the screen left")
		}
		r.next("")
		r.tookThread(taken, "")
		if !r.nativeUp() {
			t.Error("Native did not come back once the host took the empty thread")
		}
		r.settled(3)
	})
	t.Run("a reply read after its connection began to end registers nothing", func(t *testing.T) {
		r := newRelayRig(t)
		sc := screenConn{ctx: t.Context(), id: 7}
		if gen := r.relay.request(sc.id, []byte(`{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)); gen == 0 {
			t.Fatal("the resume was not taken for a thread request")
		}
		r.next("")
		if err := r.relay.ending(sc); err != nil {
			t.Fatal(err)
		}
		r.next("") // ending empties the route: the newest request came on it
		r.relay.reply(sc.id, []byte(`{"id":1,"result":{"thread":{"id":"B"}}}`))
		r.settled(2)
	})
	t.Run("the connection of the newest request begins to end: the thread it asked for, taken meanwhile, opens nothing", func(t *testing.T) {
		taken := make(chan string, 16)
		r := newRelayRig(t, func(o *RelayOptions) { o.Taken = func(thread string) { taken <- thread } })
		sc := screenConn{ctx: t.Context(), id: 7}
		if gen := r.relay.request(sc.id, []byte(`{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)); gen == 0 {
			t.Fatal("the resume was not taken for a thread request")
		}
		r.next("")
		r.tookThread(taken, "")
		r.relay.reply(sc.id, []byte(`{"id":1,"result":{"thread":{"id":"B"}}}`))
		late := r.call("B") // under way while the connection ends
		if err := r.relay.ending(sc); err != nil {
			t.Fatal(err)
		}
		if r.nativeUp() {
			t.Error("Native is there once the connection of the newest request began to end")
		}
		late.answer <- nil
		r.tookThread(taken, "B")
		if r.nativeUp() || r.relay.shows("B") {
			t.Error("the thread the ending connection asked for opened the run's own channel")
		}
		r.next("")
		r.tookThread(taken, "")
		if !r.nativeUp() {
			t.Error("Native did not come back once the host took the empty thread")
		}
		if err := r.relay.left(sc.id); err != nil {
			t.Fatal(err)
		}
		r.settled(3) // left adds nothing: ending emptied the route already
	})
	t.Run("a held request's Native cannot be removed after the app-server ended its connection: the run breaks", func(t *testing.T) {
		r := newRelayRig(t, func(o *RelayOptions) {
			o.remove = func(string) error { return fs.ErrPermission }
		})
		screen, _ := r.screen()
		picker, pickerServer := r.screen()
		send(t, picker, websocket.MessageText, `{"id":1,"method":"thread/resume","params":{"threadId":"B"}}`)
		r.refused("")
		// A newer request on the first connection: the picker's end alone
		// does not empty the route, only its held request can break the run.
		send(t, screen, websocket.MessageText, `{"id":2,"method":"thread/resume","params":{"threadId":"A"}}`)
		r.refused("")
		_ = pickerServer.CloseNow()
		// The relay ended the picker's connection: the app-server's side
		// ended first, the request is still held.
		if _, _, err := picker.Read(t.Context()); err == nil {
			t.Fatal("the picker's connection did not end")
		}
		r.fire(relayHold)
		r.runEnded()
		if err := r.relay.Err(); err == nil || !strings.Contains(err.Error(), "could not be removed") {
			t.Errorf("Err = %v, want the link's removal", err)
		}
		if _, _, err := screen.Read(t.Context()); err == nil {
			t.Error("the screen's connection did not end")
		}
	})
}

// flakyListener fails its Accept calls with fail, in order, after the first
// one, then accepts as ln does.
type flakyListener struct {
	net.Listener
	mu    sync.Mutex
	calls int
	fail  []error
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	l.calls++
	if l.calls > 1 && len(l.fail) > 0 {
		err := l.fail[0]
		l.fail = l.fail[1:]
		l.mu.Unlock()
		return nil, err
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

func TestRelayAcceptFails(t *testing.T) {
	emfile := &net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept", syscall.EMFILE)}
	t.Run("too many open files: the relay accepts again after a pause that grows", func(t *testing.T) {
		r := newRelayRigOn(t, func(ln net.Listener) net.Listener {
			return &flakyListener{Listener: ln, fail: []error{emfile, emfile}}
		})
		screen, server := r.screen()
		r.fire(relayAcceptRetry)
		r.fire(2 * relayAcceptRetry)
		picker, pickerServer := r.screen()
		pass(t, picker, pickerServer, `{"id":1,"method":"thread/list","params":{}}`)
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
		r.settled(0)
	})
	t.Run("any other failure ends later connections, not the run", func(t *testing.T) {
		r := newRelayRigOn(t, func(ln net.Listener) net.Listener {
			return &flakyListener{Listener: ln, fail: []error{errors.New("broken")}}
		})
		screen, server := r.screen()
		dialRefused(t, r.path)
		pass(t, screen, server, `{"id":7,"method":"config/read"}`)
	})
}

func TestRelayPickerChurnLeavesNothing(t *testing.T) {
	const n = 40
	r, ended := laterRig(t)
	screen, server := r.screen()
	pass(t, screen, server, `{"id":7,"method":"config/read"}`)
	open := func() int {
		d, err := os.Open("/dev/fd")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = d.Close() }()
		fds, err := d.Readdirnames(-1)
		if err != nil {
			t.Fatal(err)
		}
		return len(fds)
	}
	goroutines, fds := runtime.NumGoroutine(), open()
	for range n {
		picker, pickerServer := r.screen()
		pass(t, picker, pickerServer, `{"id":1,"method":"thread/list","params":{}}`)
		pass(t, pickerServer, picker, `{"id":1,"result":{"data":[]}}`)
		_ = picker.CloseNow()
		r.laterEnded(ended)
		r.server.drop(pickerServer)
	}
	// A leak of each picker's connection would add n or more of both; the
	// last picker's goroutines may still be on their way out.
	if grew := runtime.NumGoroutine() - goroutines; grew >= n/2 {
		t.Errorf("%d pickers left %d more goroutines", n, grew)
	}
	if grew := open() - fds; grew >= n/2 {
		t.Errorf("%d pickers left %d more open files", n, grew)
	}
	pass(t, screen, server, `{"id":8,"method":"config/read"}`)
	r.settled(0)
}
