package codex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"watchtower/internal/harness"
)

const (
	// codexAnswerLimit is the whole time of one send, from the dial to the
	// answer to turn/start.
	codexAnswerLimit = 10 * time.Second
	// codexReadLimit is the longest message taken: the server sends every
	// client the thread's notifications, with whole tool outputs in them.
	codexReadLimit = 16 << 20

	codexInitializeID = 1
	codexTurnStartID  = 2
)

// codexRoute sends a line to a Codex session through its app-server:
// JSON-RPC in WebSocket text frames over the server's unix socket.
type codexRoute struct {
	dial    func(ctx context.Context, path string) (net.Conn, error)
	runDone <-chan struct{} // closes the kept connection
	// late: the unanswered line got its answer after Send had returned.
	late atomic.Bool
}

var (
	_ harness.LineRoute   = (*codexRoute)(nil)
	_ harness.NativeLines = module{}
)

// LineAddressComplete: an empty conversation is codex-run's relay while the
// screen opens another thread; the host matches no line to it, so lines paste.
func (module) LineAddressComplete(harness.LineAddress) bool { return true }

// NewLineRoute: Codex names its socket through one symbolic link.
func (module) NewLineRoute(env harness.LineRouteEnv) harness.LineRoute {
	return &codexRoute{runDone: env.RunDone, dial: func(ctx context.Context, path string) (net.Conn, error) {
		return env.Dial(ctx, path, true)
	}}
}

// codexAnswer is the server's answer to one request of ours.
type codexAnswer struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
	err    error           // the connection ended without an answer
}

func absent(v json.RawMessage) bool { return len(v) == 0 || string(v) == "null" }

// turnResult is what an answer to turn/start says about the line. A refusal
// lets the caller paste it, so anything but a clear one leaves it unknown.
func (a codexAnswer) turnResult() harness.LineResult {
	switch {
	case a.err != nil:
		return harness.LineUnknown
	case absent(a.Error):
		var r struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(a.Result, &r) == nil && r.Turn.ID != "" {
			return harness.LineSent
		}
	case absent(a.Result):
		var e struct {
			Code *float64 `json:"code"`
		}
		if json.Unmarshal(a.Error, &e) == nil && e.Code != nil {
			return harness.LineNotSent
		}
	}
	return harness.LineUnknown
}

// Send starts a turn with text. After harness.LineUnknown for want of an answer
// the connection stays open until the answer comes, it breaks or the run ends.
// The socket and the thread come from one address, addr.
func (r *codexRoute) Send(ctx context.Context, addr harness.LineAddress, text string) (harness.LineResult, string) {
	if addr.Socket == "" {
		return harness.LineNotSent, harness.WhyNoAddress
	}
	ctx, cancel := context.WithTimeout(ctx, codexAnswerLimit)
	defer cancel()
	ws, err := r.connect(ctx, addr.Socket)
	if err != nil {
		return harness.LineNotSent, harness.WhyDialRefused
	}
	kept := false
	defer func() {
		if !kept {
			_ = ws.CloseNow()
		}
	}()

	// Reading starts before the next write: a server that is itself writing
	// to us may not read until we do. The library closes a connection whose
	// read context ends, so this read must not have the send's limit; closing
	// the connection ends it.
	answer := make(chan codexAnswer, 1)
	go func() { answer <- readCodexAnswer(context.WithoutCancel(ctx), ws, codexTurnStartID) }()

	if err := writeCodex(ctx, ws, map[string]any{"method": "initialized"}); err != nil {
		return harness.LineNotSent, harness.WhyChannelOver
	}
	// The line is not out yet: do not start on a connection known to be over.
	if ctx.Err() != nil {
		return harness.LineNotSent, harness.WhyChannelOver
	}
	select {
	case <-answer:
		return harness.LineNotSent, harness.WhyChannelOver
	default:
	}
	if err := writeCodex(ctx, ws, map[string]any{
		"id": codexTurnStartID, "method": "turn/start", "params": map[string]any{
			"threadId":            addr.Conversation,
			"clientUserMessageId": rand.Text(),
			"input":               []map[string]any{{"type": "text", "text": text}},
		},
	}); err != nil {
		return harness.LineUnknown, "" // how much of the frame went out is not known
	}

	select {
	case a := <-answer:
		return lineOutcome(a)
	case <-r.runDone:
	case <-ctx.Done():
	}
	// select picks by chance when the answer is there as well.
	select {
	case a := <-answer:
		return lineOutcome(a)
	default:
	}
	kept = true
	go r.awaitLate(ws, answer)
	return harness.LineUnknown, ""
}

// lineOutcome is Send's answer for a: a refusal is the only harness.LineNotSent.
func lineOutcome(a codexAnswer) (harness.LineResult, string) {
	res := a.turnResult()
	if res == harness.LineNotSent {
		return res, harness.WhyTurnRefused
	}
	return res, ""
}

// LateConfirmed is true once after a late answer, a turn id or a refusal, came
// for the unanswered line; never after a break or the end of the run.
func (r *codexRoute) LateConfirmed() bool {
	select {
	case <-r.runDone:
		return false
	default:
		return r.late.Swap(false)
	}
}

// connect opens a connection to the app-server and initializes it.
func (r *codexRoute) connect(ctx context.Context, socket string) (*websocket.Conn, error) {
	nc, err := r.dial(ctx, socket)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return nc, nil },
	}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{ //nolint:bodyclose // Dial closes the body itself
		HTTPClient: hc, CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		_ = nc.Close()
		return nil, fmt.Errorf("codex app-server: %w", err)
	}
	ws.SetReadLimit(codexReadLimit)
	if err := initializeCodex(ctx, ws); err != nil {
		_ = ws.CloseNow()
		return nil, err
	}
	return ws, nil
}

// initializeCodex sends the initialize request and waits for its answer.
func initializeCodex(ctx context.Context, ws *websocket.Conn) error {
	if err := writeCodex(ctx, ws, map[string]any{
		"id": codexInitializeID, "method": "initialize", "params": map[string]any{
			"clientInfo":   map[string]any{"name": "watchtower", "version": "1"},
			"capabilities": map[string]any{"experimentalApi": true},
		},
	}); err != nil {
		return err
	}
	a := readCodexAnswer(ctx, ws, codexInitializeID)
	if a.err != nil {
		return a.err
	}
	if !absent(a.Error) || absent(a.Result) {
		return errors.New("codex app-server: not initialized")
	}
	return nil
}

// awaitLate waits on the connection of an unanswered send until its answer
// comes, it breaks or the run ends.
func (r *codexRoute) awaitLate(ws *websocket.Conn, answer <-chan codexAnswer) {
	defer func() { _ = ws.CloseNow() }()
	select {
	case a := <-answer:
		if a.turnResult() != harness.LineUnknown {
			r.late.Store(true)
		}
	case <-r.runDone:
	}
}

func writeCodex(ctx context.Context, ws *websocket.Conn, msg map[string]any) error {
	msg["jsonrpc"] = "2.0"
	b, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("codex app-server: %w", err)
	}
	if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
		return fmt.Errorf("codex app-server: %w", err)
	}
	return nil
}

// readCodexAnswer reads until the answer to request id. Everything else is
// skipped: notifications, and the server's own requests (they have a method,
// and may have an equal id), which are the Codex screen's to answer.
func readCodexAnswer(ctx context.Context, ws *websocket.Conn, id int) codexAnswer {
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			return codexAnswer{err: fmt.Errorf("codex app-server: %w", err)}
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			codexAnswer
		}
		if json.Unmarshal(b, &m) != nil || m.Method != "" || string(m.ID) != strconv.Itoa(id) {
			continue
		}
		return m.codexAnswer
	}
}
