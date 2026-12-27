package delivery

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionmsg"
)

// kindSession is a live session of an agent kind in a state.
func (w *world) kindSession(t *testing.T, kind, state string) int64 {
	t.Helper()
	id := w.session(t, "B", state, 0)
	_, err := w.d.Exec(`UPDATE terminal_sessions SET kind = ? WHERE id = ?`, kind, id)
	require.NoError(t, err)
	w.port.setRun(id, runStart, true)
	return id
}

// A turn, a run's mark or a dialog that comes up after the paste: an agent
// without mid-turn input gets no Return. The row settles typed, the sender is
// told, and nothing is pasted again once the turn ends.
func TestTurnDuringThePasteGetsNoReturnWithoutMidturnInput(t *testing.T) {
	for name, state := range map[string]string{"a turn": "working", "the mark alone": "", "a dialog": "approval"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			from, to := w.session(t, "A", "waiting", 0), w.kindSession(t, "copilot", "waiting")
			w.port.hostRule = true
			w.port.onPaste = func() { w.setState(t, to, state, sentAt, false) }
			id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

			w.del.Tick(t.Context())
			require.Len(t, w.port.checks, 1)
			assert.Equal(t, handlers.CheckAnswer{Fresh: true, AnswersDialog: state == "approval"}, w.port.checks[0])
			assert.Equal(t, row{state: "delivered", reason: "typed_not_submitted"}, w.row(t, id))
			requireTold(t, w, from, sessionmsg.TypedLine(to))

			w.port.onPaste = nil
			w.setState(t, to, "waiting", sentAt.Add(time.Minute), false)
			w.del.Tick(t.Context())
			w.deliverer().Tick(t.Context())
			assert.Len(t, w.port.deliveries(), 1, "never pasted again, also not by a new daemon")
		})
	}
}

// Claude and Codex take a line in a turn: their Return follows as before.
func TestTurnDuringThePasteKeepsTheReturnWithMidturnInput(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		for _, state := range []string{"working", ""} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				w := newWorld(t)
				from, to := w.session(t, "A", "waiting", 0), w.kindSession(t, kind, "waiting")
				w.port.hostRule = true
				w.port.onPaste = func() { w.setState(t, to, state, sentAt, false) }
				id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

				w.del.Tick(t.Context())
				assert.Equal(t, []handlers.CheckAnswer{{Fresh: true, CanSubmit: true}}, w.port.checks)
				assert.Equal(t, row{state: "delivered"}, w.row(t, id))
			})
		}
	}
}

// A Copilot row takes a message only after a turn ended: with no hook of this
// run, only its mark, a turn or a dialog the message stays queued, unpasted.
func TestCopilotMessageWaitsForATurnsEnd(t *testing.T) {
	for name, c := range map[string]struct {
		state string
		at    time.Time
	}{
		"no prompt yet":      {"waiting", runStart.Add(-time.Hour)}, // an earlier run's state
		"the mark alone":     {"", runStart.Add(time.Minute)},
		"a turn":             {"working", runStart.Add(time.Minute)},
		"a dialog on screen": {"approval", runStart.Add(time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			from, to := w.session(t, "A", "waiting", 0), w.kindSession(t, "copilot", "")
			w.setState(t, to, c.state, c.at, false)
			id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

			w.del.Tick(t.Context())
			assert.Empty(t, w.port.deliveries())
			assert.Equal(t, "queued", w.row(t, id).state)

			w.setState(t, to, "waiting", sentAt, false)
			w.del.Tick(t.Context())
			assert.Len(t, w.port.deliveries(), 1)
			assert.Equal(t, row{state: "delivered"}, w.row(t, id))
		})
	}
}

// A delivery to Copilot cut short after the paste may have landed: it fails
// as unknown, the sender is told once, and it is never pasted again.
func TestCopilotMessageCutShortIsFinal(t *testing.T) {
	for name, answer := range map[string]struct {
		res handlers.DeliverResult
		err error
	}{
		"the run ended":  {res: handlers.DeliverResult{Outcome: handlers.DeliverNoSession, Reason: sessionhost.LostAfterPaste}},
		"the host broke": {err: errors.New("connection reset")},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			from, to := w.session(t, "A", "waiting", 0), w.kindSession(t, "copilot", "waiting")
			w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
				return answer.res, answer.err, true
			}
			id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

			w.del.Tick(t.Context())
			assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonDeliveryUnknown}, w.row(t, id))
			assert.Len(t, w.toSession(t, from), 1, "the sender is told")

			w.port.setRun(to, runStart, true)
			w.deliverer().Tick(t.Context())
			sent := 0
			for _, r := range w.port.deliveries() {
				if r.SessionID == to {
					sent++
				}
			}
			assert.Equal(t, 1, sent, "never pasted again")
		})
	}
}
