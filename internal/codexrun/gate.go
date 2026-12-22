package codexrun

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// gateWriteLimit bounds the write of one message the gate forwards to the
// app-server: a turn/start written under fwd holds the screen's next thread
// request back meanwhile.
const gateWriteLimit = 10 * time.Second

// gateRefused is the JSON-RPC error code of a turn/start the gate did not
// forward. The host reads a refusal with a code as a line that was not sent.
const gateRefused = -32001

// serveGate relays each connection the gate accepts until Close. A failed
// accept that may work later is tried again after a pause; any other closes
// the gate, so the host's dials fail and its lines are pasted.
func (r *Relay) serveGate() {
	defer r.gates.Done()
	var pause time.Duration
	for {
		c, err := r.o.Gate.Accept()
		if err != nil {
			if r.ctx.Err() != nil || !acceptAgain(err) {
				_ = r.o.Gate.Close() // dials fail at once: the host pastes
				return
			}
			pause = min(max(2*pause, relayAcceptRetry), relayAcceptRetryMax)
			select {
			case <-r.ctx.Done():
				return
			case <-r.o.After(pause):
			}
			continue
		}
		pause = 0
		r.gates.Add(1)
		go func() {
			defer r.gates.Done()
			_ = r.serveConn(c, r.ctx, r.gateConn)
		}()
	}
}

// gateConn connects one of the host's connections to the app-server and
// pumps messages both ways until one side ends. The host's side carries
// initialize, initialized and turn/start only; anything else goes nowhere.
func (r *Relay) gateConn(w http.ResponseWriter, req *http.Request) error {
	up, _, err := websocket.Dial(r.ctx, "ws://localhost/", &websocket.DialOptions{ //nolint:bodyclose // Dial closes the body itself
		HTTPClient: r.client, CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		http.Error(w, "the app-server did not answer", http.StatusBadGateway)
		return fmt.Errorf("the app-server did not answer: %w", err)
	}
	defer func() { _ = up.CloseNow() }()
	down, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return fmt.Errorf("the host's connection did not open: %w", err)
	}
	defer func() { _ = down.CloseNow() }()
	up.SetReadLimit(-1)
	down.SetReadLimit(-1)

	ends := make(chan error, 2)
	go func() { ends <- r.gatePump(down, up) }()
	go func() {
		for {
			typ, msg, err := up.Read(r.ctx)
			if err == nil {
				err = down.Write(r.ctx, typ, msg)
			}
			if err != nil {
				ends <- err
				return
			}
		}
	}()
	err = <-ends
	_, _ = up.CloseNow(), down.CloseNow()
	<-ends
	return err
}

// gatePump forwards the host's messages to the app-server: initialize and
// initialized as they are, turn/start only for the thread the screen shows
// and the host holds. Any other turn/start is answered with a refusal, and
// nothing of it reaches the app-server.
func (r *Relay) gatePump(down, up *websocket.Conn) error {
	for {
		typ, msg, err := down.Read(r.ctx)
		if err != nil {
			return err
		}
		if typ != websocket.MessageText {
			continue
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ThreadID string `json:"threadId"`
			} `json:"params"`
		}
		if json.Unmarshal(msg, &m) != nil {
			continue
		}
		switch m.Method {
		case "initialize", "initialized":
			if err := r.forward(up, msg); err != nil {
				return err
			}
			continue
		case "turn/start":
			sent, err := r.startTurn(up, msg, m.Params.ThreadID)
			if err != nil {
				return err // how much went out is not known: no answer, the host keeps it unknown
			}
			if sent {
				continue
			}
		}
		if _, ok := idKey(m.ID); !ok {
			continue // a notification: no answer
		}
		out, _ := json.Marshal(map[string]any{"id": m.ID, "error": map[string]any{
			"code": gateRefused, "message": "not forwarded: the screen does not show this thread",
		}})
		if err := down.Write(r.ctx, websocket.MessageText, out); err != nil {
			return err
		}
	}
}

// forward writes msg to the app-server within gateWriteLimit.
func (r *Relay) forward(up *websocket.Conn, msg []byte) error {
	ctx, cancel := context.WithTimeout(r.ctx, gateWriteLimit)
	defer cancel()
	return up.Write(ctx, websocket.MessageText, msg)
}

// startTurn writes the turn/start msg to the app-server when thread is the
// one the screen shows and the host holds, checked under fwd: no thread
// request of the screen is noted between the check and the write.
func (r *Relay) startTurn(up *websocket.Conn, msg []byte, thread string) (sent bool, err error) {
	r.fwd.Lock()
	defer r.fwd.Unlock()
	if !r.shows(thread) {
		return false, nil
	}
	return true, r.forward(up, msg)
}

// shows reports whether thread is the one the screen shows and the host
// holds: the newest registration, taken, with the route known and the
// screen still there.
func (r *Relay) shows(thread string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return thread != "" && r.ctx.Err() == nil && !r.closed && !r.ended && !r.unknown &&
		r.tookRev == r.rev && r.tookThread == thread
}
