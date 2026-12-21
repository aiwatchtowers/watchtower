package sessionhost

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

	"watchtower/internal/sessionagent"
)

const (
	codexLine      = "Ask #7 answered"
	codexInitOK    = `{"id":1,"result":{"userAgent":"codex"}}`
	codexTurnOK    = `{"id":2,"result":{"turn":{"id":"turn-1","items":[]}}}`
	codexTurnError = `{"id":2,"error":{"code":-32600,"message":"no such thread"}}`
)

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

// codexFixture is a route to a fake app-server that plays script and then
// reads until the client is gone.
type codexFixture struct {
	t         *testing.T
	peer      *codexPeer
	route     *codexRoute
	endRun    func()
	late      atomic.Int32
	addresses int
	paths     []string
}

// newCodex must run inside a synctest bubble, which also proves that a test
// leaves no goroutine: the bubble does not end with one blocked.
func newCodex(t *testing.T, script func(p *codexPeer)) *codexFixture {
	t.Helper()
	client, server := net.Pipe()
	f := &codexFixture{t: t, peer: &codexPeer{t: t, nc: server, gone: make(chan struct{})}}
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
		address: func() (RegisterRouteMsg, bool) {
			// A later read sees a later registration.
			f.addresses++
			n := string(rune('0' + f.addresses))
			return RegisterRouteMsg{
				Kind: sessionagent.RouteCodexAppServer, Socket: "/tmp/acme/cx-" + n + ".sock", Conversation: "thread-" + n,
			}, true
		},
		dial: func(_ context.Context, path string) (net.Conn, error) {
			f.paths = append(f.paths, path)
			return client, nil
		},
		late:    func() { f.late.Add(1) },
		runDone: runDone,
	}
	t.Cleanup(func() { _ = srv.Close(); _ = client.Close() })
	return f
}

// send sends the line and wants the result after exactly the time given.
func (f *codexFixture) send(want nativeResult, after time.Duration) {
	f.t.Helper()
	start := time.Now()
	if got := f.route.Send(context.Background(), codexLine); got != want {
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

func (f *codexFixture) wantLate(n int32) {
	f.t.Helper()
	synctest.Wait()
	if got := f.late.Load(); got != n {
		f.t.Errorf("late ran %d times, want %d", got, n)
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
		f.send(nativeSent, 0)
		f.wantClosed(true)
		f.wantLate(0)

		if f.addresses != 1 || !reflect.DeepEqual(f.paths, []string{"/tmp/acme/cx-1.sock"}) {
			t.Errorf("read the address %d times and dialled %q", f.addresses, f.paths)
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
		{name: "initialize refused for a reason of an odd shape", seen: untilInit, script: func(p *codexPeer) {
			p.read()
			p.send(`{"id":1,"error":"no"}`)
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, tc.script)
				f.send(nativeNotSent, tc.after)
				f.wantClosed(true)
				f.wantLate(0)
				if got := f.peer.methods(); got != tc.seen {
					t.Errorf("client sent %q, want %q", got, tc.seen)
				}
			})
		})
	}
	t.Run("no address", func(t *testing.T) {
		r := &codexRoute{
			address: func() (RegisterRouteMsg, bool) { return RegisterRouteMsg{}, false },
			dial:    func(context.Context, string) (net.Conn, error) { t.Error("dialled"); return nil, io.EOF },
		}
		if got := r.Send(t.Context(), codexLine); got != nativeNotSent {
			t.Errorf("Send = %v, want nativeNotSent", got)
		}
	})
	t.Run("dial fails", func(t *testing.T) {
		r := &codexRoute{
			address: func() (RegisterRouteMsg, bool) { return RegisterRouteMsg{}, true },
			dial:    func(context.Context, string) (net.Conn, error) { return nil, errors.New("no socket") },
		}
		if got := r.Send(t.Context(), codexLine); got != nativeNotSent {
			t.Errorf("Send = %v, want nativeNotSent", got)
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
				address: func() (RegisterRouteMsg, bool) { return RegisterRouteMsg{}, true },
				dial:    func(context.Context, string) (net.Conn, error) { return client, nil },
			}
			if got := r.Send(t.Context(), codexLine); got != nativeNotSent {
				t.Errorf("Send = %v, want nativeNotSent", got)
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
		{name: "closed before the frame was taken", script: func(p *codexPeer) {
			p.initialize()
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
		{name: "a result without a turn id", script: func(p *codexPeer) {
			p.takeTurn()
			p.send(`{"id":2,"result":{}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCodex(t, tc.script)
				f.send(nativeUnknown, tc.after)
				time.Sleep(time.Hour)
				f.wantClosed(true)
				f.wantLate(0)
			})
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
		f.send(nativeSent, 0)
		f.wantClosed(true)
		if got := f.peer.methods(); got != "initialize initialized turn/start" {
			t.Errorf("client sent %q", got)
		}
	})
}

// P10's Codex half: after an unanswered send the connection stays open for
// the late answer, which is told once.
func TestCodexSendUnknownAfter10sKeepsTheConnection(t *testing.T) {
	const answerAfter = time.Hour
	for _, tc := range []struct {
		name string
		then func(p *codexPeer)
		late int32
	}{
		{name: "late turn id", late: 1, then: func(p *codexPeer) { p.send(codexTurnOK); p.send(codexTurnOK) }},
		{name: "late refusal", late: 1, then: func(p *codexPeer) { p.send(codexTurnError) }},
		{name: "late result without a turn id", then: func(p *codexPeer) { p.send(`{"id":2,"result":{}}`) }},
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
				f.send(nativeUnknown, 10*time.Second)
				f.wantClosed(false)
				f.wantLate(0)
				time.Sleep(answerAfter)
				f.wantClosed(true)
				f.wantLate(tc.late)
				f.endRun()
				f.wantLate(tc.late)
			})
		})
	}
	t.Run("run ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, (*codexPeer).takeTurn)
			f.send(nativeUnknown, 10*time.Second)
			f.wantClosed(false)
			f.endRun()
			f.wantClosed(true)
			f.wantLate(0)
		})
	})
	t.Run("run ends during the send", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCodex(t, (*codexPeer).takeTurn)
			time.AfterFunc(time.Second, f.endRun)
			f.send(nativeUnknown, time.Second)
			f.wantClosed(true)
			f.wantLate(0)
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
			if got := f.route.Send(ctx, codexLine); got != nativeUnknown {
				t.Errorf("Send = %v, want nativeUnknown", got)
			}
			f.wantClosed(false)
			time.Sleep(answerAfter)
			f.wantClosed(true)
			f.wantLate(1)
		})
	})
}
