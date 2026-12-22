package codexrun

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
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

func TestPeerPIDIsTheDialler(t *testing.T) {
	dir := shortDir(t)
	ln, err := net.Listen("unix", dir+"/p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			got <- c
		}
	}()
	d, err := net.Dial("unix", dir+"/p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	var c net.Conn
	select {
	case c = <-got:
	case <-deadline(t):
		t.Fatal("no connection")
	}
	t.Cleanup(func() { _ = c.Close() })
	pid := peerPid(c)
	if pid == 0 {
		t.Skip("no peer pid on this platform")
	}
	if pid != os.Getpid() {
		t.Errorf("peerPid = %d, want %d", pid, os.Getpid())
	}
}
