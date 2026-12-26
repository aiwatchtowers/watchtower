package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"watchtower/internal/harness"
)

const (
	codexLine      = "Ask #7 answered"
	codexInitOK    = `{"id":1,"result":{"userAgent":"codex"}}`
	codexTurnOK    = `{"id":2,"result":{"turn":{"id":"turn-1","items":[]}}}`
	codexTurnError = `{"id":2,"error":{"code":-32600,"message":"no such thread"}}`
)

// codexAddr is a checked address for the tests that never reach a server.
var codexAddr = harness.LineAddress{Socket: "/tmp/acme/cx.sock", Conversation: "thread-0"}

// codexPeer is a fake app-server's end of the one connection a test makes.
type codexPeer struct {
	t    *testing.T
	nc   net.Conn
	ws   *websocket.Conn
	req  *http.Request
	got  []map[string]any // every message of the client, in order
	gone chan struct{}    // closed once the client's end is
}

// read returns false once the connection is over.
func (p *codexPeer) read() bool {
	typ, b, err := p.ws.Read(context.Background())
	if err != nil {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || typ != websocket.MessageText {
		p.t.Errorf("client sent %v %q: %v", typ, b, err)
	}
	p.got = append(p.got, m)
	return true
}

func (p *codexPeer) send(msg string) {
	_ = p.ws.Write(context.Background(), websocket.MessageText, []byte(msg))
}

// initialize plays the handshake up to and with the initialized notification.
func (p *codexPeer) initialize() {
	p.read()
	p.send(codexInitOK)
	p.read()
}

// takeTurn plays everything up to and with the turn/start request.
func (p *codexPeer) takeTurn() {
	p.initialize()
	p.read()
}

func (p *codexPeer) methods() string {
	var ms []string
	for _, m := range p.got {
		name, _ := m["method"].(string)
		ms = append(ms, name)
	}
	return strings.Join(ms, " ")
}

// codexListener hands out one connection.
type codexListener struct {
	conns chan net.Conn
	net.Conn
}

func (l codexListener) Accept() (net.Conn, error) {
	nc, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return nc, nil
}
func (l codexListener) Addr() net.Addr { return l.LocalAddr() }
func (l codexListener) Close() error   { return nil }

// codexConn runs a hook around the client's nth write: 1 the upgrade,
// 2 initialize, 3 initialized, 4 turn/start.
type codexConn struct {
	net.Conn
	n             atomic.Int32
	before, after func(n int)
}

func (c *codexConn) Write(b []byte) (int, error) {
	nth := int(c.n.Add(1))
	if c.before != nil {
		c.before(nth)
	}
	n, err := c.Conn.Write(b)
	if c.after != nil {
		c.after(nth)
	}
	return n, err
}

// codexFixture is a route to a fake app-server that plays script and then
// reads until the client is gone.
type codexFixture struct {
	t         *testing.T
	peer      *codexPeer
	conn      *codexConn
	route     *codexRoute
	endRun    func()
	addresses int // the addresses handed out by next
	paths     []string
}

// newCodex must run inside a synctest bubble, which also proves that a test
// leaves no goroutine: the bubble does not end with one blocked.
func newCodex(t *testing.T, script func(p *codexPeer)) *codexFixture {
	t.Helper()
	client, server := net.Pipe()
	f := &codexFixture{t: t, conn: &codexConn{Conn: client}, peer: &codexPeer{t: t, nc: server, gone: make(chan struct{})}}
	l := codexListener{conns: make(chan net.Conn, 1), Conn: server}
	l.conns <- server
	close(l.conns)
	srv := &http.Server{ReadHeaderTimeout: time.Hour, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(f.peer.gone)
		f.peer.req = r
		// Compression is offered, so a client that asks for it gets it.
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer func() { _ = ws.CloseNow() }()
		ws.SetReadLimit(-1)
		f.peer.ws = ws
		script(f.peer)
		for f.peer.read() {
		}
	})}
	go func() { _ = srv.Serve(l) }()

	runDone := make(chan struct{})
	f.endRun = func() { close(runDone) }
	f.route = &codexRoute{
		dial: func(_ context.Context, path string) (net.Conn, error) {
			f.paths = append(f.paths, path)
			return f.conn, nil
		},
		runDone: runDone,
	}
	t.Cleanup(func() { _ = srv.Close(); _ = client.Close() })
	return f
}

// next is the address a caller checked; a later one is a later registration.
func (f *codexFixture) next() harness.LineAddress {
	f.addresses++
	n := string(rune('0' + f.addresses))
	return harness.LineAddress{
		Socket: "/tmp/acme/cx-" + n + ".sock", Conversation: "thread-" + n,
	}
}

// send sends the line and wants the result after exactly the time given.
func (f *codexFixture) send(want harness.LineResult, after time.Duration) {
	f.t.Helper()
	start := time.Now()
	if got, _ := f.route.Send(context.Background(), f.next(), codexLine); got != want {
		f.t.Errorf("Send = %v, want %v", got, want)
	}
	if took := time.Since(start); took != after {
		f.t.Errorf("Send took %s, want %s", took, after)
	}
}

func (f *codexFixture) wantClosed(closed bool) {
	f.t.Helper()
	synctest.Wait()
	select {
	case <-f.peer.gone:
		if !closed {
			f.t.Fatal("the connection is closed")
		}
	default:
		if closed {
			f.t.Fatal("the connection is still open")
		}
	}
}

// wantLate asks for the late confirmation; it is given at most once.
func (f *codexFixture) wantLate(want bool) {
	f.t.Helper()
	synctest.Wait()
	if got := f.route.LateConfirmed(); got != want {
		f.t.Errorf("LateConfirmed = %v, want %v", got, want)
	}
	if f.route.LateConfirmed() {
		f.t.Error("LateConfirmed is true a second time")
	}
}

// P6: a turn id is the confirmation, and the line went into the thread that
// belongs to the socket it was sent to.
func TestCodexSendAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCodex(t, func(p *codexPeer) {
			p.takeTurn()
			p.send(codexTurnOK)
		})
		f.send(harness.LineSent, 0)
		f.wantClosed(true)
		f.wantLate(false)

		if f.addresses != 1 || !reflect.DeepEqual(f.paths, []string{"/tmp/acme/cx-1.sock"}) {
			t.Errorf("sent to %d addresses and dialled %q", f.addresses, f.paths)
		}
		if r := f.peer.req; r.Host != "localhost" || r.URL.Path != "/" || r.Header.Get("Sec-WebSocket-Extensions") != "" {
			t.Errorf("upgrade request: host %q, path %q, extensions %q", r.Host, r.URL.Path, r.Header.Get("Sec-WebSocket-Extensions"))
		}
		got := f.peer.got
		if len(got) != 3 {
			t.Fatalf("client sent %v", got)
		}
		params, _ := got[2]["params"].(map[string]any)
		id, _ := params["clientUserMessageId"].(string)
		if len(id) < 20 {
			t.Errorf("clientUserMessageId = %q, want a random one", id)
		}
		want := []map[string]any{
			{"jsonrpc": "2.0", "id": 1.0, "method": "initialize", "params": map[string]any{
				"clientInfo":   map[string]any{"name": "watchtower", "version": "1"},
				"capabilities": map[string]any{"experimentalApi": true},
			}},
			{"jsonrpc": "2.0", "method": "initialized"},
			{"jsonrpc": "2.0", "id": 2.0, "method": "turn/start", "params": map[string]any{
				"threadId": "thread-1", "clientUserMessageId": id,
				"input": []any{map[string]any{"type": "text", "text": codexLine}},
			}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("client sent\n%v\nwant\n%v", got, want)
		}
	})
}

// P6: what Codex refused, or never saw, may be pasted.
func TestCodexSendRefused(t *testing.T) {
	const untilInit, untilTurn = "initialize", "initialize initialized turn/start"
	for _, tc := range []struct {
		name   string
		script func(p *codexPeer)
		seen   string
		after  time.Duration
	}{
		{name: "initialize refused", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			p.send(`{"id":1,"error":{"code":-32600,"message":"no"}}`)
		}},
		{name: "initialize answered with an odd error", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			p.send(`{"id":1,"result":{},"error":"no"}`)
		}},
		{name: "initialize answered without a result", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			p.send(`{"id":1}`)
		}},
		{name: "initialize answered with a null result", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			p.send(`{"id":1,"result":null}`)
		}},
		{name: "closed before the initialize answer", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			_ = p.nc.Close()
		}},
		{name: "initialize never answered", seen: untilInit, after: 10 * time.Second, script: func(p *codexPeer) { p.read() }},
		{name: "closed after the initialize answer", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			p.send(codexInitOK)
			_ = p.nc.Close()
		}},
		{name: "turn/start refused", seen: untilTurn, script: func(p *codexPeer) {
			p.takeTurn()
			p.send(codexTurnError)
		}},
		{name: "turn/start refused with a null result", seen: untilTurn, script: func(p *codexPeer) {
			p.takeTurn()
			p.send(`{"id":2,"result":null,"error":{"code":-32600}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, tc.script)
				f.send(harness.LineNotSent, tc.after)
				f.wantClosed(true)
				f.wantLate(false)
				if got := f.peer.methods(); got != tc.seen {
					t.Errorf("client sent %q, want %q", got, tc.seen)
				}
			})
		})
	}
	// Between initialized and turn/start no byte of the line is out yet.
	t.Run("break seen before turn/start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, func(p *codexPeer) {
				p.initialize()
				_ = p.nc.Close()
			})
			f.conn.after = func(n int) {
				if n == 3 {
					time.Sleep(time.Second) // the reader sees the break
				}
			}
			f.send(harness.LineNotSent, time.Second)
			f.wantLate(false)
		})
	})
	t.Run("caller gone before turn/start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, (*codexPeer).takeTurn)
			ctx, cancel := context.WithCancel(t.Context())
			f.conn.after = func(n int) {
				if n == 3 {
					cancel()
				}
			}
			if got, _ := f.route.Send(ctx, f.next(), codexLine); got != harness.LineNotSent {
				t.Errorf("Send = %v, want harness.LineNotSent", got)
			}
			f.wantClosed(true)
			if got := f.peer.methods(); got != "initialize initialized" {
				t.Errorf("client sent %q", got)
			}
		})
	})
	t.Run("empty address", func(t *testing.T) {
		r := &codexRoute{
			dial: func(context.Context, string) (net.Conn, error) { t.Error("dialled"); return nil, io.EOF },
		}
		if got, why := r.Send(t.Context(), harness.LineAddress{}, codexLine); got != harness.LineNotSent || why != harness.WhyNoAddress {
			t.Errorf("Send = %v (%s), want harness.LineNotSent (%s)", got, why, harness.WhyNoAddress)
		}
	})
	t.Run("dial fails", func(t *testing.T) {
		r := &codexRoute{
			dial: func(context.Context, string) (net.Conn, error) { return nil, errors.New("no socket") },
		}
		if got, why := r.Send(t.Context(), codexAddr, codexLine); got != harness.LineNotSent || why != harness.WhyDialRefused {
			t.Errorf("Send = %v (%s), want harness.LineNotSent (%s)", got, why, harness.WhyDialRefused)
		}
	})
	t.Run("no websocket", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client, server := net.Pipe()
			go func() {
				_, _ = server.Read(make([]byte, 4096))
				_, _ = io.WriteString(server, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
			}()
			r := &codexRoute{
				dial: func(context.Context, string) (net.Conn, error) { return client, nil },
			}
			if got, _ := r.Send(t.Context(), codexAddr, codexLine); got != harness.LineNotSent {
				t.Errorf("Send = %v, want harness.LineNotSent", got)
			}
			if _, err := server.Read(make([]byte, 1)); err == nil {
				t.Error("the connection is still open")
			}
		})
	})
}

// P6: once turn/start is on its way, nothing but Codex's own refusal says
// that the line did not arrive.
func TestCodexSendClosedAfterRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script func(p *codexPeer)
		after  time.Duration
	}{
		{name: "closed after the request", script: func(p *codexPeer) {
			p.takeTurn()
			_ = p.nc.Close()
		}},
		{name: "the frame is never taken", after: 10 * time.Second, script: func(p *codexPeer) {
			p.initialize()
			time.Sleep(time.Minute)
		}},
		{name: "a frame over the read limit", script: func(p *codexPeer) {
			p.takeTurn()
			p.send(strings.Repeat("x", 16<<20+1))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, tc.script)
				f.send(harness.LineUnknown, tc.after)
				time.Sleep(time.Hour)
				f.wantClosed(true)
				f.wantLate(false)
			})
		})
	}
}

// P6: the write of the frame fails: how much of it went out is not known.
func TestCodexSendWriteFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCodex(t, (*codexPeer).initialize)
		f.conn.before = func(n int) {
			if n == 4 {
				_ = f.peer.nc.Close()
			}
		}
		f.send(harness.LineUnknown, 0)
		f.wantClosed(true)
		f.wantLate(false)
	})
}

// codexOddAnswers neither confirm the line nor refuse it.
var codexOddAnswers = []string{
	`{"id":2}`,
	`{"id":2,"result":{}}`,
	`{"id":2,"result":{"turn":{"id":""}}}`,
	`{"id":2,"result":{"turn":{"id":"turn-1"}},"error":"warn"}`,
	`{"id":2,"result":{"turn":{"id":"turn-1"}},"error":{"code":1,"message":"warn"}}`,
	`{"id":2,"result":{},"error":{"code":1,"message":"no"}}`,
	`{"id":2,"error":"x"}`,
	`{"id":2,"error":{"message":"no"}}`,
	`{"id":2,"error":{"code":null}}`,
	`{"id":2,"error":{"code":"1"}}`,
	`{"id":2,"error":[1]}`,
}

// P6: an answer that is neither may not lead to a paste, and as a late answer
// it does not confirm.
func TestCodexSendOddAnswer(t *testing.T) {
	for _, odd := range codexOddAnswers {
		t.Run(odd, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, func(p *codexPeer) { p.takeTurn(); p.send(odd) })
				f.send(harness.LineUnknown, 0)
				f.wantClosed(true)
				f.wantLate(false)
			})
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, func(p *codexPeer) {
					p.takeTurn()
					time.Sleep(time.Minute)
					p.send(odd)
				})
				f.send(harness.LineUnknown, 10*time.Second)
				time.Sleep(time.Minute)
				f.wantClosed(true)
				f.wantLate(false)
			})
		})
	}
	t.Run("null error beside a turn id", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, func(p *codexPeer) {
				p.takeTurn()
				p.send(`{"id":2,"error":null,"result":{"turn":{"id":"turn-1"}}}`)
			})
			f.send(harness.LineSent, 0)
		})
	})
}

// The answer and the limit at the same moment: the answer is told by Send or
// by LateConfirmed, never by both or neither. Repeated, for the order is chance.
func TestCodexSendAnswerAtTheLimit(t *testing.T) {
	for range 50 {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, func(p *codexPeer) {
				p.takeTurn()
				time.Sleep(10 * time.Second)
				p.send(codexTurnOK)
			})
			got, _ := f.route.Send(t.Context(), f.next(), codexLine)
			if got != harness.LineSent && got != harness.LineUnknown {
				t.Errorf("Send = %v", got)
			}
			f.wantClosed(true)
			f.wantLate(got == harness.LineUnknown)
		})
		// An answer that is there when Send looks is always taken.
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, func(p *codexPeer) {
				p.takeTurn()
				p.send(codexTurnOK)
			})
			f.conn.after = func(n int) {
				if n == 4 {
					time.Sleep(10 * time.Second)
				}
			}
			f.send(harness.LineSent, 10*time.Second)
			f.wantClosed(true)
			f.wantLate(false)
		})
	}
}

// Only the answer to our own request counts, whatever else the server sends
// and whenever: here also while the client still has requests to write.
func TestCodexSendSkipsForeignTraffic(t *testing.T) {
	big := `{"method":"item/completed","params":{"turn":{"id":"turn-0"},"text":"` + strings.Repeat("x", 1<<20) + `"}}`
	foreign := func(p *codexPeer) {
		p.send(big)
		p.send(`{"id":1,"method":"item/commandExecution/requestApproval","params":{"command":"ls"}}`)
		p.send(`{"id":2,"method":"item/commandExecution/requestApproval","params":{"command":"ls"}}`)
		p.send(`{"id":"2","error":{"code":1,"message":"not ours"}}`)
		p.send(`{"id":3,"error":{"code":1,"message":"not ours"}}`)
		p.send(`{"id":null,"error":{"code":1,"message":"not ours"}}`)
		p.send(`not json`)
		p.send(big)
	}
	synctest.Test(t, func(t *testing.T) {
		f := newCodex(t, func(p *codexPeer) {
			p.read()
			foreign(p)
			p.send(codexInitOK)
			foreign(p)
			p.read()
			foreign(p)
			p.read()
			foreign(p)
			p.send(codexTurnOK)
		})
		f.send(harness.LineSent, 0)
		f.wantClosed(true)
		if got := f.peer.methods(); got != "initialize initialized turn/start" {
			t.Errorf("client sent %q", got)
		}
	})
}

// P10's Codex half: after an unanswered send the connection stays open for
// the late answer, which LateConfirmed tells once.
func TestCodexSendUnknownAfter10sKeepsTheConnection(t *testing.T) {
	const answerAfter = time.Hour
	for _, tc := range []struct {
		name string
		then func(p *codexPeer)
		late bool
	}{
		{name: "late turn id", late: true, then: func(p *codexPeer) { p.send(codexTurnOK); p.send(codexTurnOK) }},
		{name: "late refusal", late: true, then: func(p *codexPeer) { p.send(codexTurnError) }},
		{name: "break", then: func(p *codexPeer) { _ = p.nc.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, func(p *codexPeer) {
					p.read()
					time.Sleep(4 * time.Second) // the limit is for the whole send
					p.send(codexInitOK)
					p.read()
					p.read()
					time.Sleep(answerAfter)
					tc.then(p)
				})
				f.send(harness.LineUnknown, 10*time.Second)
				f.wantClosed(false)
				f.wantLate(false)
				time.Sleep(answerAfter)
				f.wantClosed(true)
				f.wantLate(tc.late)
				f.endRun()
				f.wantLate(false)
			})
		})
	}
	t.Run("run ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, (*codexPeer).takeTurn)
			f.send(harness.LineUnknown, 10*time.Second)
			f.wantClosed(false)
			f.endRun()
			f.wantClosed(true)
			f.wantLate(false)
		})
	})
	t.Run("run ends after the late answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, func(p *codexPeer) {
				p.takeTurn()
				time.Sleep(answerAfter)
				p.send(codexTurnOK)
			})
			f.send(harness.LineUnknown, 10*time.Second)
			time.Sleep(answerAfter)
			f.wantClosed(true)
			f.endRun()
			f.wantLate(false)
		})
	})
	t.Run("run ends during the send", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, (*codexPeer).takeTurn)
			time.AfterFunc(time.Second, f.endRun)
			f.send(harness.LineUnknown, time.Second)
			f.wantClosed(true)
			f.wantLate(false)
		})
	})
	t.Run("caller gives up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, func(p *codexPeer) {
				p.takeTurn()
				time.Sleep(answerAfter)
				p.send(codexTurnOK)
			})
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			if got, _ := f.route.Send(ctx, f.next(), codexLine); got != harness.LineUnknown {
				t.Errorf("Send = %v, want harness.LineUnknown", got)
			}
			f.wantClosed(false)
			time.Sleep(answerAfter)
			f.wantClosed(true)
			f.wantLate(true)
		})
	})
}

// The host's longest delivery is built on harness.LineSendLimit.
func TestCodexAnswerLimitIsInsideTheHosts(t *testing.T) {
	if codexAnswerLimit > harness.LineSendLimit {
		t.Fatalf("codexAnswerLimit = %s, past the host's %s", codexAnswerLimit, harness.LineSendLimit)
	}
}
