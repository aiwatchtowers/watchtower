package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every update that fails a message says when, and a delivery does not.
func TestSessionMessage_FailedAt(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	from, to := newTestSession(t, d, wb), newTestSession(t, d, wb)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	add := func() int64 { return newTestMessage(t, d, wb, from, to) }
	failedAt := func(id int64) sql.NullString {
		t.Helper()
		var v sql.NullString
		require.NoError(t, d.QueryRow(`SELECT failed_at FROM session_messages WHERE id = ?`, id).Scan(&v))
		return v
	}
	queued, settled, direct, inFlight, delivered := add(), add(), add(), add(), add()
	assert.False(t, failedAt(queued).Valid)

	before := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	require.NoError(t, d.FailQueuedSessionMessage(t.Context(), queued, "expired"))
	require.NoError(t, d.SettleSessionMessage(t.Context(), settled, SessionMessageFailed, "not_running", at))
	require.NoError(t, d.SettleSessionMessage(t.Context(), delivered, SessionMessageDelivered, "", at))
	_, err := d.ClaimSessionMessage(t.Context(), direct)
	require.NoError(t, err)
	require.NoError(t, d.FailSessionMessage(t.Context(), direct, "not_found", nil))
	_, err = d.ClaimSessionMessage(t.Context(), inFlight)
	require.NoError(t, err)
	_, err = d.FailInFlightSessionMessages(t.Context(), "unknown_after_restart", nil)
	require.NoError(t, err)

	assert.Equal(t, "2026-12-10T09:00:00Z", failedAt(settled).String)
	assert.False(t, failedAt(delivered).Valid)
	for name, id := range map[string]int64{"queued": queued, "direct": direct, "in flight": inFlight} {
		v := failedAt(id).String
		_, err := time.Parse(time.RFC3339, v)
		require.NoError(t, err, name)
		assert.GreaterOrEqual(t, v, before, name)
	}
}
