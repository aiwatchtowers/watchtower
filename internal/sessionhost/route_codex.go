package sessionhost

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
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
	// address is read once per send: the socket and the thread belong together.
	address func() (RegisterRouteMsg, bool)
	dial    func(ctx context.Context, path string) (net.Conn, error)
	late    func()          // called once when a late answer arrives
	runDone <-chan struct{} // closes the kept connection
}

// codexAnswer is the server's answer to one request of ours.
type codexAnswer struct {
	refused bool
	result  json.RawMessage
	err     error // the connection ended without an answer
}

// turnResult is what an answer to turn/start says about the line.
func (a codexAnswer) turnResult() nativeResult {
	if a.err != nil {
		return nativeUnknown
	}
	if a.refused {
		return nativeNotSent
	}
	var r struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(a.result, &r); err != nil || r.Turn.ID == "" {
		return nativeUnknown
	}
	return nativeSent
}

// Send starts a turn with text. After nativeUnknown for want of an answer
// the connection stays open until the answer comes, it breaks or the run ends.
func (r *codexRoute) Send(ctx context.Context, text string) nativeResult {
	addr, ok := r.address()
	if !ok {
		return nativeNotSent
	}
	ctx, cancel := context.WithTimeout(ctx, codexAnswerLimit)
	defer cancel()
	ws, err := r.connect(ctx, addr.Socket)
	if err != nil {
		return nativeNotSent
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
		return nativeNotSent
	}
	if err := writeCodex(ctx, ws, map[string]any{
		"id": codexTurnStartID, "method": "turn/start", "params": map[string]any{
			"threadId":            addr.Conversation,
			"clientUserMessageId": rand.Text(),
			"input":               []map[string]any{{"type": "text", "text": text}},
		},
	}); err != nil {
		return nativeUnknown // how much of the frame went out is not known
	}

	select {
	case a := <-answer:
		return a.turnResult()
	case <-r.runDone:
		return nativeUnknown
	case <-ctx.Done():
		kept = true
		go r.awaitLate(ws, answer)
		return nativeUnknown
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
	if a.refused {
		return errors.New("codex app-server: initialize refused")
	}
	return nil
}

// awaitLate waits on the connection of an unanswered send.
func (r *codexRoute) awaitLate(ws *websocket.Conn, answer <-chan codexAnswer) {
	var a codexAnswer
	select {
	case a = <-answer:
	case <-r.runDone:
		_ = ws.CloseNow()
		return
	}
	_ = ws.CloseNow()
	if a.turnResult() != nativeUnknown {
		r.late()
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
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(b, &m) != nil || m.Method != "" || string(m.ID) != strconv.Itoa(id) {
			continue
		}
		refused := len(m.Error) > 0 && string(m.Error) != "null"
		return codexAnswer{refused: refused, result: m.Result}
	}
}
