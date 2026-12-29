package delivery

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionmsg"
)

// held is a message row's state, reason and hold_reason.
type held struct{ state, reason, hold string }

func (w *world) held(t *testing.T, id int64) held {
	t.Helper()
	var h held
	require.NoError(t, w.d.QueryRow(`SELECT state, reason, hold_reason FROM session_messages WHERE id = ?`, id).
		Scan(&h.state, &h.reason, &h.hold))
	return h
}

// busy makes session id a Codex session in a turn: its row takes no line while
// it works, unlike Claude Code's, so a line to it is held.
func (w *world) busy(t *testing.T, id int64, at time.Time) {
	t.Helper()
	_, err := w.d.Exec(`UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?`, id)
	require.NoError(t, err)
	w.setState(t, id, "working", at, false)
}

// countUpdates counts the updates of session_messages from now on.
func (w *world) countUpdates(t *testing.T) func() int {
	t.Helper()
	_, err := w.d.Exec(`CREATE TABLE test_updates (id INTEGER);
		CREATE TRIGGER test_count_updates AFTER UPDATE ON session_messages
		BEGIN INSERT INTO test_updates (id) VALUES (NEW.id); END`)
	require.NoError(t, err)
	return func() int {
		t.Helper()
		var n int
		require.NoError(t, w.d.QueryRow(`SELECT COUNT(*) FROM test_updates`).Scan(&n))
		return n
	}
}

// TestHeldLineStoresItsReason: a line to an agent in a run stays queued and
// says why; the update that delivers it clears the reason.
func TestHeldLineStoresItsReason(t *testing.T) {
	g := newGoalWorld(t)
	id := g.agentLine(t)
	g.busy(t, g.to, g.now.Add(-time.Minute))
	g.del.Tick(t.Context())
	assert.Equal(t, held{state: "queued", hold: sessionline.HoldAgentBusy}, g.held(t, id))

	g.setState(t, g.to, "approval", g.now.Add(-30*time.Second), false)
	g.del.Tick(t.Context())
	assert.Equal(t, held{state: "queued", hold: sessionline.HoldNeedsApproval}, g.held(t, id), "the hold now, not the first one")

	g.setState(t, g.to, "waiting", g.now, false)
	g.del.Tick(t.Context())
	assert.Equal(t, held{state: "delivered"}, g.held(t, id))
}

// TestHoldReasonWrittenOnceWhileUnchanged: a tick runs every 2 s, and a
// commit makes the hub re-read the phone's database slices.
func TestHoldReasonWrittenOnceWhileUnchanged(t *testing.T) {
	g := newGoalWorld(t)
	id := g.agentLine(t)
	g.busy(t, g.to, g.now.Add(-time.Minute))
	updates := g.countUpdates(t)
	for range 5 {
		g.now = g.now.Add(2 * time.Second)
		g.del.Tick(t.Context())
	}
	assert.Equal(t, sessionline.HoldAgentBusy, g.held(t, id).hold)
	assert.Equal(t, 1, updates())
}

// TestHoldReasonSurvivesRestart: a new daemon's first tick finds the same
// hold and writes nothing.
func TestHoldReasonSurvivesRestart(t *testing.T) {
	g := newGoalWorld(t)
	id := g.agentLine(t)
	g.busy(t, g.to, g.now.Add(-time.Minute))
	g.del.Tick(t.Context())
	updates := g.countUpdates(t)
	g.del = g.deliverer()
	g.del.Tick(t.Context())
	assert.Equal(t, held{state: "queued", hold: sessionline.HoldAgentBusy}, g.held(t, id))
	assert.Zero(t, updates())
}

// A line the host held over text in the prompt carries that reason from the
// update that puts it back in the queue, and it is not written again.
func TestHoldReasonOfAHostHold(t *testing.T) {
	g := newGoalWorld(t)
	g.port.prompt = holdsText
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	id := g.agentLine(t)
	updates := g.countUpdates(t)
	for range 3 {
		g.del.Tick(t.Context())
	}
	assert.Equal(t, held{state: "queued", hold: sessionhost.HeldPromptHasText}, g.held(t, id))
	assert.Equal(t, 2, updates(), "the claim and the requeue")
}

// After a restart a line the host held over text in the prompt is still only
// watched: a claim could end in a crash, which fails a line that never went
// in as unknown. It goes in once the prompt clears.
func TestPromptHoldSurvivesRestart(t *testing.T) {
	g := newGoalWorld(t)
	g.port.prompt = holdsText
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	id := g.agentLine(t)
	g.del.Tick(t.Context())
	require.Equal(t, held{state: "queued", hold: sessionhost.HeldPromptHasText}, g.held(t, id))
	tried := len(g.port.deliveries())
	updates := g.countUpdates(t)

	g.del = g.deliverer()
	for range 3 {
		g.del.Tick(t.Context())
	}
	assert.Equal(t, held{state: "queued", hold: sessionhost.HeldPromptHasText}, g.held(t, id))
	assert.Len(t, g.port.deliveries(), tried, "not tried again")
	assert.Zero(t, updates(), "not claimed")

	g.port.prompt = nil
	g.del.Tick(t.Context())
	assert.Equal(t, held{state: "delivered"}, g.held(t, id))
}

// A line that expires right after a restart still names the text in the
// prompt that held it.
func TestPromptHoldExpiresByNameAfterRestart(t *testing.T) {
	g := newGoalWorld(t)
	g.port.prompt = holdsText
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	id := g.agentLine(t)
	g.del.Tick(t.Context())
	g.del = g.deliverer()
	g.now = time.Now().Add(2 * QueuedLifetime)
	g.del.Tick(t.Context())
	assert.Equal(t, held{state: "failed", reason: sessionmsg.ReasonPromptNotCleared}, g.held(t, id))
}

// TestLineOfAClosedSessionFails: the session closes, is taken back or never
// reads the line in time while it waits: the row fails with the reason it has
// today and holds nothing.
func TestLineOfAClosedSessionFails(t *testing.T) {
	for name, tc := range map[string]struct {
		end    func(t *testing.T, g *goalWorld)
		reason string
	}{
		"stopped":    {func(_ *testing.T, g *goalWorld) { g.port.setRun(g.to, runStart, false) }, sessionmsg.ReasonNotRunning},
		"taken back": {func(t *testing.T, g *goalWorld) { g.takeBack(t); g.setState(t, g.to, "waiting", g.now, false) }, sessionmsg.ReasonLeftGoal},
		"expired":    {func(_ *testing.T, g *goalWorld) { g.now = time.Now().Add(2 * QueuedLifetime) }, sessionmsg.ReasonExpired},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoalWorld(t)
			id := g.agentLine(t)
			g.busy(t, g.to, g.now.Add(-time.Minute))
			g.del.Tick(t.Context())
			require.Equal(t, sessionline.HoldAgentBusy, g.held(t, id).hold)
			tc.end(t, &g)
			g.del.Tick(t.Context())
			assert.Equal(t, held{state: "failed", reason: tc.reason}, g.held(t, id))
		})
	}
}

// A message whose receiver stopped waits for its next run: nothing holds it,
// so the reason of the last hold goes, once.
func TestHoldReasonClearedWhenTheReceiverStops(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.busy(t, b, w.now.Add(-time.Minute))
	w.port.setRun(b, runStart, true)
	id := w.notice(t, a, b, "note")
	w.del.Tick(t.Context())
	require.Equal(t, held{state: "queued", hold: sessionline.HoldAgentBusy}, w.held(t, id))
	w.port.setRun(b, runStart, false)
	updates := w.countUpdates(t)
	for range 3 {
		w.del.Tick(t.Context())
	}
	assert.Equal(t, held{state: "queued"}, w.held(t, id))
	assert.Equal(t, 1, updates())
}

// The daemon stopped mid-delivery: the row fails at the next start and holds
// nothing.
func TestHoldReasonClearedForAnInFlightRow(t *testing.T) {
	g := newGoalWorld(t)
	id := g.agentLine(t)
	_, err := g.d.Exec(`UPDATE session_messages SET state = 'delivering', hold_reason = ? WHERE id = ?`, sessionline.HoldAgentBusy, id)
	require.NoError(t, err)
	_, err = g.d.FailInFlightSessionMessages(t.Context(), sessionmsg.ReasonUnknownAfterRestart, func(db.SessionMessage) *db.SessionMessage { return nil })
	require.NoError(t, err)
	assert.Equal(t, held{state: "failed", reason: sessionmsg.ReasonUnknownAfterRestart}, g.held(t, id))
}
