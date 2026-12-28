package delivery

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionmsg"
)

// resumedAgy is an agy session that runs since runStart and was resumed: its
// idle state is its last run's, and nobody has prompted it since.
func (w *world) resumedAgy(t *testing.T) int64 {
	t.Helper()
	id := w.session(t, "B", "waiting", 0)
	_, err := w.d.Exec(`UPDATE terminal_sessions SET kind = 'agy' WHERE id = ?`, id)
	require.NoError(t, err)
	w.setState(t, id, "waiting", runStart.Add(-time.Hour), false)
	w.port.setRun(id, runStart, true)
	return id
}

// A resumed agy session nobody prompts takes no message: after HeldLifetime
// the message fails, its sender is told, and nothing was typed.
func TestAgyResumedHeldLineExpires(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.resumedAgy(t)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state)
	w.now = sentAt.Add(HeldLifetime)
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "exactly 24 h is not past")
	w.now = sentAt.Add(HeldLifetime + time.Second)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "expired"}, w.row(t, id))
	requireTold(t, w, from, sessionmsg.FailureLine(to, "expired"))
	assert.Empty(t, w.port.deliveries())
}

// A daemon started again over the same row and run holds the message too; the
// end of the first turn of this run lets it go, once.
func TestAgyResumedHoldSurvivesRestart(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.resumedAgy(t)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	w.del = w.deliverer()
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state)
	assert.Empty(t, w.port.deliveries())

	w.setState(t, to, "waiting", runStart.Add(time.Minute), false)
	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, id).state)
	assert.Len(t, w.port.deliveries(), 1)
}
