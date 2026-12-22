package sessionhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"watchtower/internal/codexrun"
	"watchtower/internal/sessionagent"
)

// relayAppServer is Codex's app-server as the end-to-end test needs it: it
// opens threads for the screen, accepts turn/start on any thread and records
// the thread each one names.
type relayAppServer struct {
	path string

	mu    sync.Mutex
	fresh []string      // the ids of the threads start and fork open, in order
	gate  chan struct{} // non-nil: the next thread reply waits for it to close
	turns []string      // the threadId of every turn/start
}

func newRelayAppServer(t *testing.T, fresh ...string) *relayAppServer {
	t.Helper()
	dir, err := os.MkdirTemp("", "cxe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := &relayAppServer{path: filepath.Join(dir, "app"), fresh: fresh}
	ln, err := net.Listen("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var handlers sync.WaitGroup
	hs := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		ws.SetReadLimit(-1)
		go func() {
			<-stop
			_ = ws.CloseNow()
		}()
		s.serve(ws)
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
		handlers.Wait()
	})
	return s
}

func (s *relayAppServer) serve(ws *websocket.Conn) {
	for {
		_, b, err := ws.Read(context.Background())
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ThreadID string `json:"threadId"`
			} `json:"params"`
		}
		if json.Unmarshal(b, &m) != nil || len(m.ID) == 0 {
			continue // initialized, a notification
		}
		var result any
		switch m.Method {
		case "initialize":
			result = map[string]any{"userAgent": "codex"}
		case "thread/start", "thread/fork", "thread/resume":
			s.mu.Lock()
			id := m.Params.ThreadID // resume
			if m.Method != "thread/resume" {
				id, s.fresh = s.fresh[0], s.fresh[1:]
			}
			gate := s.gate
			s.gate = nil
			s.mu.Unlock()
			if gate != nil {
				<-gate
			}
			result = map[string]any{"thread": map[string]any{"id": id, "ephemeral": false}}
		case "turn/start":
			s.mu.Lock()
			s.turns = append(s.turns, m.Params.ThreadID)
			n := len(s.turns)
			s.mu.Unlock()
			result = map[string]any{"turn": map[string]any{"id": fmt.Sprintf("turn-%d", n), "items": []any{}}}
		default:
			continue
		}
		out, _ := json.Marshal(map[string]any{"id": m.ID, "result": result})
		if ws.Write(context.Background(), websocket.MessageText, out) != nil {
			return
		}
	}
}

func (s *relayAppServer) holdNextThread() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = make(chan struct{})
	return s.gate
}

func (s *relayAppServer) turnThreads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.turns)
}

// relayScreen is Codex's screen on the relay: it opens threads.
type relayScreen struct {
	t  *testing.T
	ws *websocket.Conn
	id int
}

func (sc *relayScreen) request(method string, params map[string]any) {
	sc.t.Helper()
	sc.id++
	b, _ := json.Marshal(map[string]any{"id": sc.id, "method": method, "params": params})
	if err := sc.ws.Write(ctxT(sc.t), websocket.MessageText, b); err != nil {
		sc.t.Fatal(err)
	}
}

// reply reads the answer to the screen's last request.
func (sc *relayScreen) reply() {
	sc.t.Helper()
	if _, _, err := sc.ws.Read(ctxT(sc.t)); err != nil {
		sc.t.Fatal(err)
	}
}

// P30: a line goes to the thread the screen shows, through every way the
// screen changes it, and is pasted while the screen is between two threads.
func TestCodexLineFollowsTheScreensThread(t *testing.T) {
	server := newRelayAppServer(t, "thread-a", "thread-b", "thread-c", "thread-d", "thread-e")
	h := &nativeHost{
		clock:  &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		timers: &timerLog{asked: make(chan fakeTimer, 64)},
	}
	// The real codexRoute, dialling the app-server's socket.
	h.stubSession = newStub(t, Options{Now: h.clock.Now, after: h.timers.after}, "codex", nativeScript)
	h.started()
	hub, regHub := h.hub(), h.hub()

	// codex-run's relay, registering as cmd's codexRunRegister does.
	registered := make(chan string, 16)
	register := func(ctx context.Context, thread string) {
		err := regHub.RegisterRoute(ctx, RegisterRouteMsg{
			RunToken: h.token, Kind: sessionagent.RouteCodexAppServer, Socket: server.path, Conversation: thread,
		})
		if err != nil && ctx.Err() == nil {
			t.Errorf("register %q: %v", thread, err)
		}
		registered <- thread
	}
	relayPath := filepath.Join(filepath.Dir(server.path), "relay")
	ln, err := net.Listen("unix", relayPath)
	if err != nil {
		t.Fatal(err)
	}
	relay := codexrun.NewRelay(ln, server.path, register)
	t.Cleanup(relay.Close)

	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", relayPath)
	}}}
	t.Cleanup(client.CloseIdleConnections)
	ws, _, err := websocket.Dial(ctxT(t), "ws://localhost/", &websocket.DialOptions{HTTPClient: client, CompressionMode: websocket.CompressionDisabled}) //nolint:bodyclose // Dial closes it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	ws.SetReadLimit(-1)
	screen := &relayScreen{t: t, ws: ws}
	screen.request("initialize", map[string]any{"clientInfo": map[string]any{"name": "codex-tui"}})
	screen.reply()

	// until reads the relay's registrations up to want, the screen's thread.
	until := func(want string) {
		t.Helper()
		for got := range registered { // go test's -timeout bounds a missing one
			if got == want {
				return
			}
		}
	}
	var want []string
	// line delivers a line to the row's conversation, the hook having moved
	// the row to the screen's thread, and expects it there natively.
	line := func(thread, text string) {
		t.Helper()
		r := h.req(text)
		r.AllowNative, r.Conversation = true, thread
		wantOutcome(t, h.deliver(hub, r, nil), OutcomeSubmitted, "")
		wantBytes(t, h.written(), nil, "the PTY for "+text)
		want = append(want, thread)
		if got := server.turnThreads(); !slices.Equal(got, want) {
			t.Fatalf("turn/start threads = %q, want %q", got, want)
		}
	}

	for _, step := range []struct {
		name, method string
		params       map[string]any
		thread       string
	}{
		{"start", "thread/start", map[string]any{}, "thread-a"},
		{"/new", "thread/start", map[string]any{}, "thread-b"},
		{"/clear", "thread/start", map[string]any{}, "thread-c"},
		{"/resume", "thread/resume", map[string]any{"threadId": "thread-a"}, "thread-a"},
		{"fork", "thread/fork", map[string]any{"threadId": "thread-a"}, "thread-d"},
	} {
		screen.request(step.method, step.params)
		screen.reply()
		until(step.thread)
		line(step.thread, "after "+step.name)
	}

	// The screen opens a thread whose reply is held: the row still names
	// thread-d, the screen has left it, and the line is pasted.
	release := server.holdNextThread()
	screen.request("thread/start", map[string]any{})
	until("")
	r := h.req("between threads")
	r.AllowNative, r.Conversation = true, "thread-d"
	wantOutcome(t, h.deliver(hub, r, nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("between threads"), []byte{0x0D}), "pasted while the screen switches")
	if got := server.turnThreads(); !slices.Equal(got, want) {
		t.Fatalf("turn/start threads = %q, want %q: none while the screen switches", got, want)
	}
	close(release)
	screen.reply()
	until("thread-e")
	line("thread-e", "after the held start")
}
