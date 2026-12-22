package codexrun

import (
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// gateRig is a relay rig whose screen shows thread A, taken by the host,
// and a connection of the host's through Native, initialized.
func gateRig(t *testing.T) (r *relayRig, screen, server, host, hostServer *websocket.Conn, taken chan string) {
	t.Helper()
	taken = make(chan string, 16)
	r = newRelayRig(t, func(o *RelayOptions) { o.Taken = func(thread string) { taken <- thread } })
	screen, server = r.screen()
	r.thread(screen, server, `{"id":1,"method":"thread/start","params":{}}`)
	r.tookThread(taken, "")
	pass(t, server, screen, `{"id":1,"result":{"thread":{"id":"A"}}}`)
	r.next("A")
	r.tookThread(taken, "A")
	host, hostServer = r.screen2(r.native)
	pass(t, host, hostServer, `{"id":1,"method":"initialize","params":{}}`)
	pass(t, hostServer, host, `{"id":1,"result":{}}`)
	pass(t, host, hostServer, `{"method":"initialized"}`)
	return r, screen, server, host, hostServer, taken
}

// screen2 connects to path as the host does, and the app-server's side.
func (r *relayRig) screen2(path string) (c, server *websocket.Conn) {
	r.t.Helper()
	c = dialUnix(r.t, path)
	select {
	case server = <-r.server.conns:
	case <-r.limit:
		r.t.Fatal("the gate never reached the app-server")
	}
	return c, server
}

// refusedTurn sends a turn/start for thread and expects the gate's refusal,
// with nothing of it at the app-server: the next message there is the
// marker sent after it.
func refusedTurn(t *testing.T, host, hostServer *websocket.Conn, thread string) {
	t.Helper()
	send(t, host, websocket.MessageText, `{"id":2,"method":"turn/start","params":{"threadId":"`+thread+`"}}`)
	_, msg, err := host.Read(t.Context())
	if err != nil {
		t.Fatalf("read the refusal: %v", err)
	}
	var m struct {
		ID    int `json:"id"`
		Error struct {
			Code *int `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(msg, &m) != nil || m.ID != 2 || m.Error.Code == nil || *m.Error.Code != gateRefused {
		t.Fatalf("got %s, want the refusal of request 2", msg)
	}
	pass(t, host, hostServer, `{"method":"initialized"}`) // the marker: the turn/start never came first
}

func TestRelayGate(t *testing.T) {
	t.Run("a turn/start for the thread the screen shows goes through", func(t *testing.T) {
		_, _, _, host, hostServer, _ := gateRig(t)
		pass(t, host, hostServer, `{"id":2,"method":"turn/start","params":{"threadId":"A"}}`)
		pass(t, hostServer, host, `{"id":2,"result":{"turn":{"id":"t1"}}}`)
	})
	t.Run("a turn/start for another thread, or another method, reaches nothing", func(t *testing.T) {
		_, _, _, host, hostServer, _ := gateRig(t)
		refusedTurn(t, host, hostServer, "B")
		refusedTurn(t, host, hostServer, "")
		send(t, host, websocket.MessageText, `{"id":3,"method":"thread/start","params":{}}`)
		if _, msg, err := host.Read(t.Context()); err != nil || !strings.Contains(string(msg), `"code":-32001`) || !strings.HasSuffix(string(msg), `"id":3}`) {
			t.Fatalf("got %s %v, want the refusal of request 3", msg, err)
		}
		pass(t, host, hostServer, `{"method":"initialized"}`)
	})
	// P30: the host's connection opened while the screen showed A. The
	// screen moves to B: from the moment its request is noted, the open
	// connection's turn/start for A goes nowhere, held, taken or past it.
	t.Run("a connection opened before the screen switched cannot start a turn in the thread it left", func(t *testing.T) {
		r, screen, server, host, hostServer, taken := gateRig(t)
		send(t, screen, websocket.MessageText, `{"id":2,"method":"thread/resume","params":{"threadId":"B"}}`)
		c := r.call("") // the request is noted, its registration under way
		refusedTurn(t, host, hostServer, "A")
		c.answer <- nil
		r.tookThread(taken, "")
		receive(t, server, websocket.MessageText, `{"id":2,"method":"thread/resume","params":{"threadId":"B"}}`)
		refusedTurn(t, host, hostServer, "A")
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"B"}}}`)
		r.next("B")
		r.tookThread(taken, "B")
		refusedTurn(t, host, hostServer, "A")
		pass(t, host, hostServer, `{"id":2,"method":"turn/start","params":{"threadId":"B"}}`)
	})
	t.Run("a registration the host did not take yet opens nothing", func(t *testing.T) {
		r, screen, server, host, hostServer, taken := gateRig(t)
		send(t, screen, websocket.MessageText, `{"id":2,"method":"thread/resume","params":{"threadId":"B"}}`)
		r.next("")
		r.tookThread(taken, "")
		receive(t, server, websocket.MessageText, `{"id":2,"method":"thread/resume","params":{"threadId":"B"}}`)
		pass(t, server, screen, `{"id":2,"result":{"thread":{"id":"B"}}}`)
		c := r.call("B")
		refusedTurn(t, host, hostServer, "B")
		c.answer <- nil
		r.tookThread(taken, "B")
		pass(t, host, hostServer, `{"id":2,"method":"turn/start","params":{"threadId":"B"}}`)
	})
	t.Run("the screen's first connection ended: nothing goes through", func(t *testing.T) {
		r, screen, _, host, hostServer, _ := gateRig(t)
		_ = screen.CloseNow()
		r.runEnded()
		refusedTurn(t, host, hostServer, "A")
	})
	t.Run("Close ends the host's connections and removes the gate", func(t *testing.T) {
		r, _, _, host, _, _ := gateRig(t)
		r.relay.Close()
		if _, _, err := host.Read(t.Context()); err == nil {
			t.Error("the host's connection outlived the relay")
		}
		if _, err := os.Lstat(r.gate); !os.IsNotExist(err) {
			t.Errorf("the gate's socket after Close = %v, want gone", err)
		}
		if _, err := net.Dial("unix", r.native); err == nil {
			t.Error("Native still reaches something after Close")
		}
	})
}
