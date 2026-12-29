package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWatchmanLongCalls_OnePutPerCall: the row keeps the call's start to the
// fraction of a second, a second put of it writes nothing, and a newer call
// replaces it.
func TestWatchmanLongCalls_OnePutPerCall(t *testing.T) {
	d := openTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'claude', 's', '/tmp/acme')`, wb)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	first := time.Date(2026, 12, 10, 8, 0, 0, 123456789, time.UTC)
	put := func(at time.Time) (ok bool) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			ok, err = PutWatchmanLongCallTx(tx, id, at, at.Add(2*time.Hour))
			return err
		}))
		return ok
	}
	at, err := d.WatchmanLongCallCarded(id)
	require.NoError(t, err)
	assert.True(t, at.IsZero())
	assert.True(t, put(first))
	assert.False(t, put(first))
	at, err = d.WatchmanLongCallCarded(id)
	require.NoError(t, err)
	assert.True(t, at.Equal(first), "got %v", at)
	newer := first.Add(time.Millisecond)
	assert.True(t, put(newer))

	del := func(at time.Time) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return DeleteWatchmanLongCallTx(tx, id, at) }))
	}
	del(first)
	at, err = d.WatchmanLongCallCarded(id)
	require.NoError(t, err)
	assert.True(t, at.Equal(newer), "a newer call's row stays")
	del(newer)
	at, err = d.WatchmanLongCallCarded(id)
	require.NoError(t, err)
	assert.True(t, at.IsZero())
	assert.True(t, put(newer), "asked again")
}

// TestPendingLongCallCards_OnlyTheirOwn: a model's restart proposal, a decided
// card and another tool's row are no card of the pass; one whose argument is
// no time still is, so that it can be closed.
func TestPendingLongCallCards_OnlyTheirOwn(t *testing.T) {
	d := openTestDB(t)
	at := time.Date(2026, 12, 10, 8, 0, 0, 5000, time.UTC)
	add := func(tool, args, status string) int64 {
		id, err := d.InsertAgentAction(AgentAction{Tool: tool, ArgsJSON: args, Surface: "watchman", Status: status, TrustAtCreate: "ask"})
		require.NoError(t, err)
		return id
	}
	card := `{"session_id":5,"long_call_started_at":"` + WatchmanLongCallTime(at) + `","long_call_id":"toolu_a"}`
	mine := add("restart_session", card, "pending")
	add("restart_session", `{"session_id":5}`, "pending")
	add("restart_session", card, "rejected")
	add("send_to_session", card, "pending")
	odd := add("restart_session", `{"session_id":6,"long_call_started_at":"soon"}`, "pending")
	got, err := d.PendingLongCallCards()
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, mine, got[0].ActionID)
	assert.EqualValues(t, 5, got[0].SessionID)
	assert.True(t, got[0].Started.Equal(at))
	assert.Equal(t, "toolu_a", got[0].CallID)
	assert.Equal(t, LongCallCard{ActionID: odd, SessionID: 6}, got[1])
}
