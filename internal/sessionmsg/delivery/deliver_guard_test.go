package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionmsg"
)

// Every row is re-checked before typing, whoever queued it: a row addressed
// to a shell row or to another bench's session fails without telling
// anyone, and nothing is typed.
func TestNeverDeliveredToANonPeer(t *testing.T) {
	w := newWorld(t)
	from := w.session(t, "A", "waiting", 0)
	res, err := w.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'shell', 'zsh', '/tmp/acme')`, w.wb)
	require.NoError(t, err)
	shell, err := res.LastInsertId()
	require.NoError(t, err)
	other, err := w.d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	res, err = w.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'codex', 'x', '/tmp/x')`, other)
	require.NoError(t, err)
	elsewhere, err := res.LastInsertId()
	require.NoError(t, err)
	w.port.setRun(shell, runStart, true)
	w.port.setRun(elsewhere, runStart, true)
	toShell := w.queue(t, sessionmsg.KindFailure, from, shell, "[Message to #1 not delivered: x]")
	toOther := w.queue(t, sessionmsg.KindMessage, from, elsewhere, "hi")

	w.del.Tick(t.Context())

	assert.Equal(t, row{state: "failed", reason: "not_a_peer"}, w.row(t, toShell))
	assert.Equal(t, row{state: "failed", reason: "not_a_peer"}, w.row(t, toOther))
	assert.Empty(t, w.port.deliveries())
	assert.Empty(t, w.toSession(t, from), "nobody is told")
}

// A permission prompt that opened after the gate read: the host writes
// nothing (held_dialog) and the row goes back to the queue.
func TestHeldAtADialogIsRequeued(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverHeld, Reason: sessionhost.HeldDialog}}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state)
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, id).state)
}

// A run lost after the paste is final: never requeued (it may have landed),
// the sender told it may not have arrived; a finished line too.
func TestRunLostAfterThePasteIsFinal(t *testing.T) {
	w := newWorld(t)
	parent := w.session(t, "Lead", "waiting", 0)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", parent)
	w.port.setRun(to, runStart, true)
	w.port.setRun(parent, runStart, true)
	lost := handlers.DeliverResult{Outcome: handlers.DeliverNoSession, Reason: sessionhost.LostAfterPaste}
	w.port.outcomes = []handlers.DeliverResult{lost, lost}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	fin := w.queue(t, sessionmsg.KindFinished, to, parent, "done")

	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "delivery_unknown"}, w.row(t, id))
	assert.Equal(t, row{state: "failed", reason: "delivery_unknown"}, w.row(t, fin))
	requireTold(t, w, from, sessionmsg.DeliveryUnknownLine(to))

	w.del.Tick(t.Context())
	assert.Len(t, w.port.deliveries(), 2, "each pasted once, never again")
}

// A Return the terminal refused after the paste is final and unconfirmed for
// a message: the paste is in. A finished line still waits for its parent's
// next run.
func TestReturnLostAfterThePasteIsNotConfirmed(t *testing.T) {
	w := newWorld(t)
	parent := w.session(t, "Lead", "waiting", 0)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", parent)
	w.port.setRun(to, runStart, true)
	w.port.setRun(parent, runStart, true)
	lost := handlers.DeliverResult{Outcome: handlers.DeliverNoSession, Reason: sessionhost.ReturnLost}
	w.port.outcomes = []handlers.DeliverResult{lost, lost}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	fin := w.queue(t, sessionmsg.KindFinished, to, parent, "done")
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "delivery_unknown"}, w.row(t, id))
	assert.Equal(t, "queued", w.row(t, fin).state)
	requireTold(t, w, from, sessionmsg.DeliveryUnknownLine(to))
}

// delivered_at keeps milliseconds: a prompt's `working` stamped in the same
// second but before the paste never clears the flag; one after it does.
func TestPromptFlagSubSecondPrecision(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	pasted := sentAt.Add(500 * time.Millisecond)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	_, err := w.d.ClaimSessionMessage(t.Context(), id)
	require.NoError(t, err)
	require.NoError(t, w.d.SettleSessionMessage(t.Context(), id, db.SessionMessageDelivered,
		db.SessionMessageTypedNotSubmitted, pasted))

	w.setState(t, to, "working", sentAt.Add(200*time.Millisecond), false)
	w.del.Tick(t.Context())
	assert.False(t, w.row(t, id).cleared, "a prompt from before the paste, same second")

	w.setState(t, to, "working", sentAt.Add(800*time.Millisecond), false)
	w.del.Tick(t.Context())
	assert.True(t, w.row(t, id).cleared)
}

// A row another tick claimed meanwhile is never failed by this tick's stale
// read of the queue, and nobody is told.
func TestPreClaimFailuresNeverTouchAClaimedRow(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	queued, err := w.d.QueuedSessionMessages(t.Context())
	require.NoError(t, err)
	require.Len(t, queued, 1)
	claimed, err := w.d.ClaimSessionMessage(t.Context(), id)
	require.NoError(t, err)
	require.True(t, claimed)

	w.del.init()
	w.del.deliver(t.Context(), queued[0], map[int64]time.Time{}, wakes{}) // target not running
	assert.Equal(t, "delivering", w.row(t, id).state)
	assert.Empty(t, w.toSession(t, from))
}

// PROJ-23 under the draft model (spec 2026-11-24-workchat-polish §6, ask
// #1757), the deliverer's side: while the host answers held over the owner's
// text (prompt_has_text) the message goes back to queued and is tried again on
// the next tick (unless the prompt read still finds the text:
// TestHeldOverPromptTextWritesNothing); the first try the host does not hold
// delivers it, once; every try asks the host to hold over text. The host's answers are scripted here
// (standing in for a draft "ab" erased by two Backspaces): the draft model
// itself — an erased draft answers no hold — is
// sessionhost.TestPromptState_ReleaseRetriesHeld.
func TestProj23_ReleasedPromptDeliversOnNextTry(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "Planner", "waiting", 0), w.session(t, "Worker", "waiting", 0)
	w.port.setRun(to, runStart, true)
	overDraft := handlers.DeliverResult{Outcome: handlers.DeliverHeld, Reason: sessionhost.HeldPromptHasText}
	w.port.outcomes = []handlers.DeliverResult{overDraft, overDraft} // "ab", then one Backspace
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hello")

	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "held while text is left")
	require.Len(t, w.port.deliveries(), 2)

	w.del.Tick(t.Context()) // the second Backspace erased it
	assert.Equal(t, "delivered", w.row(t, id).state)
	w.del.Tick(t.Context())
	got := w.port.deliveries()
	require.Len(t, got, 3, "delivered once")
	for _, r := range got {
		assert.True(t, r.HoldIfPromptText, "every try asks the host to hold over text")
	}
}

var heldOverText = handlers.DeliverResult{Outcome: handlers.DeliverHeld, Reason: sessionhost.HeldPromptHasText}

// A message the host held over text in the prompt writes nothing while it
// waits: every commit makes the hub re-read the phone's database slices
// (#3434). It goes once the text is gone, and an unreadable prompt leaves the
// hold to the host.
func TestHeldOverPromptTextWritesNothing(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.prompt = func(context.Context) (bool, bool, error) { return true, true, nil }
	w.port.outcomes = []handlers.DeliverResult{heldOverText, heldOverText}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	require.Len(t, w.port.deliveries(), 1, "the first try is the host's to answer")

	_, err := w.d.ExecContext(t.Context(), `CREATE TEMP TABLE writes (id INTEGER);
		CREATE TEMP TRIGGER count_writes AFTER UPDATE ON main.session_messages BEGIN INSERT INTO writes VALUES (NEW.id); END`)
	require.NoError(t, err)
	for range 5 {
		w.del.Tick(t.Context())
	}
	var writes int
	require.NoError(t, w.d.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM temp.writes`).Scan(&writes))
	assert.Zero(t, writes, "waiting writes nothing")
	assert.Len(t, w.port.deliveries(), 1)
	assert.Equal(t, "queued", w.row(t, id).state)

	w.port.prompt = func(context.Context) (bool, bool, error) { return false, false, context.DeadlineExceeded }
	w.del.Tick(t.Context())
	require.Len(t, w.port.deliveries(), 2, "an unknown prompt is left to the host")
	assert.Equal(t, "queued", w.row(t, id).state)

	w.port.prompt = func(context.Context) (bool, bool, error) { return false, true, nil }
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, id).state)
	assert.Len(t, w.port.deliveries(), 3)
}

// A run that takes no paste fails its line at once, text in its prompt or
// not: only the host knows, so the prompt read never replaces the first try.
func TestPromptTextNeverHidesARunThatCannotType(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.prompt = func(context.Context) (bool, bool, error) { return true, true, nil }
	w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverNoPasteMode}}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonCannotType}, w.row(t, id))
}

// A permission prompt that opens during the prompt read holds the row: the
// session's state is read after it, never before (PROJ-23).
func TestApprovalOpenedDuringThePromptReadHolds(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.outcomes = []handlers.DeliverResult{heldOverText}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	require.Len(t, w.port.deliveries(), 1)
	w.port.prompt = func(context.Context) (bool, bool, error) {
		w.setState(t, to, "approval", runStart.Add(2*time.Minute), false)
		return false, true, nil
	}
	w.del.Tick(t.Context())
	assert.Len(t, w.port.deliveries(), 1, "nothing goes to a permission prompt")
	assert.Equal(t, "queued", w.row(t, id).state)
}

// A row waiting on the prompt read still expires, naming the prompt.
func TestHeldByThePromptReadExpiresAsPromptNotCleared(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.prompt = func(context.Context) (bool, bool, error) { return true, true, nil }
	w.port.outcomes = []handlers.DeliverResult{heldOverText}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	w.now = sentAt.Add(HeldLifetime + time.Minute)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonPromptNotCleared}, w.row(t, id))
	assert.Len(t, w.port.deliveries(), 1)
}
