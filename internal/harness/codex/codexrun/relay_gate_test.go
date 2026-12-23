package codexrun

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/coder/websocket"
)

// gateRig is a relay rig whose screen shows thread A, taken by the host,
// and a connection of the host's through Native, initialized.
func gateRig(t *testing.T, opts ...func(*RelayOptions)) (r *relayRig, screen, server, host, hostServer *websocket.Conn, taken chan string) {
	t.Helper()
	taken = make(chan string, 16)
	r = newRelayRig(t, append([]func(*RelayOptions){func(o *RelayOptions) { o.Taken = func(thread string) { taken <- thread } }}, opts...)...)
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

// gateLogs collects the relay's log lines.
func gateLogs(logs chan string) func(*RelayOptions) {
	return func(o *RelayOptions) { o.Log = func(line string) { logs <- line } }
}

// logged returns once the relay logged a line that contains want.
func (r *relayRig) logged(logs chan string, want string) {
	r.t.Helper()
	for {
		select {
		case line := <-logs:
			if strings.Contains(line, want) {
				return
			}
		case <-r.limit:
			r.t.Fatalf("the relay never logged %q", want)
		}
	}
}

// gateEnded reads the relay's log up to the end of a host connection, which
// must name want (when set) and follow no refusal: a turn/start whose outcome
// is not known is never refused. The gate logs a refusal before its
// connection ends, so a refusal is always seen here.
func (r *relayRig) gateEnded(logs chan string, want string) { r.gateEndedLine(logs, want) }

// gateEndedLine is gateEnded, returning the line.
func (r *relayRig) gateEndedLine(logs chan string, want string) string {
	r.t.Helper()
	for {
		select {
		case line := <-logs:
			if strings.Contains(line, "refused") {
				r.t.Fatalf("the gate refused after the turn/start went out: %s", line)
			}
			if strings.Contains(line, "a host connection through the gate ended") {
				if want != "" && !strings.Contains(line, want) {
					r.t.Fatalf("the host connection ended with %q, want %q", line, want)
				}
				return line
			}
		case <-r.limit:
			r.t.Fatal("the gate never ended the host's connection")
		}
	}
}

// failConn is a connection whose writes fail once fail is set.
type failConn struct {
	net.Conn
	fail atomic.Bool
}

func (c *failConn) Write(p []byte) (int, error) {
	if c.fail.Load() {
		return 0, syscall.EPIPE
	}
	return c.Conn.Write(p) //nolint:wrapcheck // a test double
}

// unanswered expects the host's connection to end with no message: a
// turn/start whose outcome is not known gets no answer, never a refusal.
func unanswered(t *testing.T, host *websocket.Conn) {
	t.Helper()
	if _, msg, err := host.Read(t.Context()); err == nil {
		t.Fatalf("the host got %s, want its connection closed with no answer", msg)
	}
}

// The gate's waits on its clock: the initialize and initialized writes of
// gateRig, then the turn/start's.
const gateRigWaits = 2

func TestRelayGateWaitsForTheAnswer(t *testing.T) {
	const turn = `{"id":2,"method":"turn/start","params":{"threadId":"A"}}`
	// Codex P1, round 5: until the app-server answered the turn/start, the
	// screen's next thread request is not noted (fwd held), so the
	// app-server never sees a /new before the turn it must start first.
	t.Run("the screen's next thread request waits for the turn/start's answer", func(t *testing.T) {
		r, screen, server, host, hostServer, taken := gateRig(t)
		pass(t, host, hostServer, turn)
		send(t, screen, websocket.MessageText, `{"id":2,"method":"thread/start","params":{}}`)
		if r.relay.fwd.TryLock() {
			r.relay.fwd.Unlock()
			t.Fatal("fwd is free while the turn/start waits for its answer")
		}
		r.relay.mu.Lock()
		last := r.relay.last
		r.relay.mu.Unlock()
		if last != 1 {
			t.Fatalf("the screen's request was noted (last %d) before the answer", last)
		}
		pass(t, hostServer, host, `{"id":2,"result":{"turn":{"id":"t1"}}}`)
		r.next("")
		r.tookThread(taken, "")
		receive(t, server, websocket.MessageText, `{"id":2,"method":"thread/start","params":{}}`)
	})
	t.Run("an error answer is passed on and ends the wait", func(t *testing.T) {
		_, _, _, host, hostServer, _ := gateRig(t)
		pass(t, host, hostServer, turn)
		pass(t, hostServer, host, `{"id":2,"error":{"code":-32600,"message":"no such thread"}}`)
		pass(t, host, hostServer, `{"method":"initialized"}`)
	})
	t.Run("a notification or another id does not end the wait", func(t *testing.T) {
		r, _, _, host, hostServer, _ := gateRig(t)
		pass(t, host, hostServer, turn)
		pass(t, hostServer, host, `{"method":"turn/started","params":{"id":2}}`)
		pass(t, hostServer, host, `{"id":3,"result":{}}`)
		if r.relay.fwd.TryLock() {
			r.relay.fwd.Unlock()
			t.Fatal("the wait ended without the turn/start's answer")
		}
		pass(t, hostServer, host, `{"id":2,"result":{"turn":{"id":"t1"}}}`)
	})
}

// §6.6: a turn/start that may have reached the app-server is never refused.
// Each failure after the check closes the host's connection with no answer
// (the host keeps the line unknown) and releases fwd.
func TestRelayGateFailures(t *testing.T) {
	const turn = `{"id":2,"method":"turn/start","params":{"threadId":"A"}}`
	free := func(r *relayRig) {
		r.t.Helper()
		r.relay.fwd.Lock() // blocks until startTurn let go
		defer r.relay.fwd.Unlock()
	}
	// The write itself fails while the app-server's side stays up: the up
	// pump's read keeps blocked, so the gate always reaches the write.
	t.Run("the write of the turn/start fails", func(t *testing.T) {
		logs := make(chan string, 16)
		wrapped := make(chan *failConn, 4)
		r, _, _, host, _, _ := gateRig(t, gateLogs(logs), func(o *RelayOptions) {
			o.gateWrap = func(c net.Conn) net.Conn { fc := &failConn{Conn: c}; wrapped <- fc; return fc }
		})
		select {
		case fc := <-wrapped:
			fc.fail.Store(true) // the one connection of gateRig's host
		case <-r.limit:
			t.Fatal("the gate's connection to the app-server never went through gateWrap")
		}
		send(t, host, websocket.MessageText, turn)
		unanswered(t, host)
		r.gateEnded(logs, "a turn/start to the app-server failed")
		free(r)
	})
	// The host's side breaks while the answer is on its way: the host may
	// never have it, so this is logged (and the connection ends unanswered).
	t.Run("the host's side fails before it took the answer", func(t *testing.T) {
		logs := make(chan string, 16)
		wrapped := make(chan *failConn, 4)
		r, _, _, host, hostServer, _ := gateRig(t, gateLogs(logs), func(o *RelayOptions) {
			o.gateHostWrap = func(c net.Conn) net.Conn { fc := &failConn{Conn: c}; wrapped <- fc; return fc }
		})
		var fc *failConn // the gate accepted one connection only: gateRig's host's
		select {
		case fc = <-wrapped:
		case <-r.limit:
			t.Fatal("the host's connection never went through gateHostWrap")
		}
		send(t, host, websocket.MessageText, turn)
		receive(t, hostServer, websocket.MessageText, turn)
		fc.fail.Store(true)
		send(t, hostServer, websocket.MessageText, `{"id":2,"result":{"turn":{"id":"t1"}}}`)
		r.gateEnded(logs, "before it took the answer to a turn/start")
		free(r)
	})
	t.Run("the app-server ends after the turn/start went out", func(t *testing.T) {
		logs := make(chan string, 16)
		r, _, _, host, hostServer, _ := gateRig(t, gateLogs(logs))
		pass(t, host, hostServer, turn)
		_ = hostServer.CloseNow()
		unanswered(t, host)
		r.gateEnded(logs, "") // the app-server's read error ends it first
		free(r)
	})
	// The deadline passes once the write returned: the app-server can read
	// the turn/start before the gate's write returns, and a deadline that
	// passes during the write closes the connection (coder/websocket's write
	// timeout), which the app-server's side may report first (#3441).
	t.Run("no answer within gateLimit", func(t *testing.T) {
		logs := make(chan string, 16)
		awaits := make(chan struct{}, 1)
		r, _, _, host, hostServer, _ := gateRig(t, gateLogs(logs), func(o *RelayOptions) {
			o.gateAwaits = func() { awaits <- struct{}{} }
		})
		pass(t, host, hostServer, turn)
		select {
		case <-awaits:
		case <-r.limit:
			t.Fatal("the gate's write of the turn/start never returned")
		}
		r.asked(gateLimit, gateRigWaits+1)
		for range gateRigWaits + 1 { // the stale waits of the writes before, then the turn/start's
			r.fire(gateLimit)
		}
		unanswered(t, host)
		r.gateEnded(logs, "did not answer a turn/start within "+gateLimit.String())
		free(r)
	})
	t.Run("a refusal is logged without the message", func(t *testing.T) {
		logs := make(chan string, 16)
		r, _, _, host, hostServer, _ := gateRig(t, gateLogs(logs))
		refusedTurn(t, host, hostServer, "B")
		r.logged(logs, "the gate refused a turn/start request")
	})
}

// No text a peer chose reaches the log: a close reason is not in the line.
func TestRelayGateLogsNoPeerText(t *testing.T) {
	logs := make(chan string, 16)
	r, _, _, host, hostServer, _ := gateRig(t, gateLogs(logs))
	pass(t, host, hostServer, `{"id":2,"method":"turn/start","params":{"threadId":"A"}}`)
	_ = hostServer.Close(websocket.StatusInternalError, "peer-chosen-reason")
	unanswered(t, host)
	line := r.gateEndedLine(logs, "")
	if strings.Contains(line, "peer-chosen-reason") || !strings.Contains(line, "status 1011") {
		t.Errorf("got %q, want the close status and no reason", line)
	}
}

// A host that ends its connection after a delivered message is the normal
// case: nothing is logged for it.
func TestRelayGateLogsNothingForANormalClose(t *testing.T) {
	logs := make(chan string, 16)
	ended := make(chan struct{}, 4)
	r, _, _, host, hostServer, _ := gateRig(t, gateLogs(logs), func(o *RelayOptions) {
		o.gateEnds = func() { ended <- struct{}{} }
	})
	pass(t, host, hostServer, `{"id":2,"method":"turn/start","params":{"threadId":"A"}}`)
	pass(t, hostServer, host, `{"id":2,"result":{"turn":{"id":"t1"}}}`)
	_ = host.CloseNow()
	select {
	case <-ended:
	case <-r.limit:
		t.Fatal("the gate never ended the host's connection")
	}
	select {
	case line := <-logs:
		t.Errorf("a normal close logged %q", line)
	default:
	}
}

// closeSpy notes that its listener was closed.
type closeSpy struct {
	net.Listener
	closed *atomic.Bool
}

func (l *closeSpy) Close() error { l.closed.Store(true); return l.Listener.Close() }

func TestRelayGateAcceptFails(t *testing.T) {
	emfile := &net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept", syscall.EMFILE)}
	flaky := func(fail ...error) func(*RelayOptions) {
		return func(o *RelayOptions) { o.Gate = &flakyListener{Listener: o.Gate, fail: fail} }
	}
	t.Run("too many open files: the gate accepts again after a pause", func(t *testing.T) {
		r, _, _, _, _, _ := gateRig(t, flaky(emfile))
		r.fire(relayAcceptRetry)
		host, hostServer := r.screen2(r.native)
		pass(t, host, hostServer, `{"id":1,"method":"initialize","params":{}}`)
	})
	t.Run("any other failure closes the gate, logged", func(t *testing.T) {
		logs := make(chan string, 16)
		var closed atomic.Bool
		var closedAtLog atomic.Bool
		r, _, _, _, _, _ := gateRig(t, flaky(errors.New("broken")), func(o *RelayOptions) {
			o.Gate = &closeSpy{Listener: o.Gate, closed: &closed}
			o.Log = func(line string) {
				if strings.Contains(line, "accept failed") {
					closedAtLog.Store(closed.Load())
				}
				logs <- line
			}
		})
		r.logged(logs, "the gate closed: accept failed: broken")
		if !closedAtLog.Load() {
			t.Error("the gate logged its close before the listener was closed")
		}
		if _, err := os.Lstat(r.gate); !os.IsNotExist(err) {
			t.Errorf("the gate's socket after its close = %v, want gone", err)
		}
		if c, err := net.Dial("unix", r.native); err == nil {
			_ = c.Close()
			t.Error("Native still reaches something after the gate closed")
		}
	})
}

// Round 5: the screen's first connection counts as ended once its pump
// reported the end, before the relay's teardown of it.
func TestRelayGateClosesAtTheScreensEnd(t *testing.T) {
	var relay atomic.Pointer[Relay] // set before the screen ends, read by the hook
	shown := make(chan bool, 1)
	rig, screen, _, _, _, _ := gateRig(t, func(o *RelayOptions) {
		o.screenEnds = func() { shown <- relay.Load().shows("A") }
	})
	relay.Store(rig.relay)
	_ = screen.CloseNow()
	select {
	case s := <-shown:
		if s {
			t.Error("the gate still passes a turn/start for A once the screen's pump ended")
		}
	case <-rig.limit:
		t.Fatal("the relay never ended the screen's connection")
	}
}

// Nit 6, round 5: the gate reads keys as Codex does, exact and once.
func TestReadGateMessage(t *testing.T) {
	for msg, want := range map[string]*gateMessage{
		`{"id":2,"method":"turn/start","params":{"threadId":"A"}}`:                {method: "turn/start", thread: "A"},
		`{"id":2,"Method":"turn/start","params":{"threadId":"A"}}`:                {thread: "A"},
		`{"id":2,"method":"turn/start","params":{"ThreadId":"A"}}`:                {method: "turn/start"},
		`{"id":2,"method":"turn/start","method":"initialize"}`:                    nil,
		`{"id":2,"method":"turn/start","params":{"threadId":"A","threadId":"B"}}`: nil,
		`{"id":2,"method":"initialize","params":null}`:                            {method: "initialize"},
		`[1]`:               nil,
		`{"id":2} {"id":3}`: nil,
		`{"method":7}`:      nil,
	} {
		got, ok := readGateMessage([]byte(msg))
		if want == nil {
			if ok {
				t.Errorf("%s: read as %+v, want refused", msg, got)
			}
			continue
		}
		if !ok || got.method != want.method || got.thread != want.thread {
			t.Errorf("%s: got %+v %v, want %+v", msg, got, ok, *want)
		}
	}
}
