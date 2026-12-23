package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var pressAt = time.Date(2026, 12, 22, 10, 0, 0, 500_000_000, time.UTC)

func pressTx(t *testing.T, d *DB, fn func(tx *sql.Tx) error) error {
	t.Helper()
	tx, err := d.Begin()
	require.NoError(t, err)
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ownPress reads this host's row of pressID as state and request id.
func ownPress(t *testing.T, d *DB, pressID string) (state, requestID, result string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT state, request_id, result_json FROM owner_presses WHERE host = '' AND press_id = ?`, pressID).
		Scan(&state, &requestID, &result))
	return state, requestID, result
}

func TestPressRecords_UpsertOnlyOverVoid(t *testing.T) {
	d := openTestDB(t)
	k := PressKey{PressID: "p1", Command: "inbox.act", Target: "42", Verb: "resolve"}

	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return BeginPressTx(tx, k, "r1", pressAt) }))
	assert.ErrorIs(t, pressTx(t, d, func(tx *sql.Tx) error { return BeginPressTx(tx, k, "r2", pressAt) }), ErrPressRecorded)
	assert.ErrorIs(t, pressTx(t, d, func(tx *sql.Tx) error { return RecordDonePressTx(tx, k, "r2", `{}`, pressAt) }), ErrPressRecorded)
	state, req, _ := ownPress(t, d, "p1")
	assert.Equal(t, []string{"begun", "r1"}, []string{state, req}, "a refused second delivery leaves the row as it was")

	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return VoidPressTx(tx, "p1", pressAt) }))
	state, _, _ = ownPress(t, d, "p1")
	assert.Equal(t, "void", state)

	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return BeginPressTx(tx, k, "r3", pressAt) }))
	state, req, _ = ownPress(t, d, "p1")
	assert.Equal(t, []string{"begun", "r3"}, []string{state, req}, "a void row is taken over by a new delivery")

	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return FinishPressTx(tx, "p1", `{"ok":true}`, pressAt) }))
	state, req, res := ownPress(t, d, "p1")
	assert.Equal(t, []string{"done", "r3", `{"ok":true}`}, []string{state, req, res})

	assert.ErrorIs(t, pressTx(t, d, func(tx *sql.Tx) error { return RecordDonePressTx(tx, k, "r4", `{}`, pressAt) }), ErrPressRecorded)
	assert.Error(t, pressTx(t, d, func(tx *sql.Tx) error { return FinishPressTx(tx, "p1", `{}`, pressAt) }), "a done row is not begun")
	assert.Error(t, pressTx(t, d, func(tx *sql.Tx) error { return VoidPressTx(tx, "p1", pressAt) }), "a done row is not begun")
	assert.Error(t, pressTx(t, d, func(tx *sql.Tx) error { return FinishPressTx(tx, "missing", `{}`, pressAt) }))
	assert.Error(t, pressTx(t, d, func(tx *sql.Tx) error { return VoidPressTx(tx, "missing", pressAt) }))

	// A guarded verb records done straight away, and over a void row too.
	k2 := PressKey{PressID: "p2", Command: "inbox.act", Target: "43", Verb: "dismiss"}
	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return RecordDonePressTx(tx, k2, "r5", `{"a":1}`, pressAt) }))
	state, req, res = ownPress(t, d, "p2")
	assert.Equal(t, []string{"done", "r5", `{"a":1}`}, []string{state, req, res})
	_, err := d.Exec(`UPDATE owner_presses SET state = 'void' WHERE press_id = 'p2'`)
	require.NoError(t, err)
	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return RecordDonePressTx(tx, k2, "r6", `{"a":2}`, pressAt) }))
	state, req, res = ownPress(t, d, "p2")
	assert.Equal(t, []string{"done", "r6", `{"a":2}`}, []string{state, req, res})
}

func TestPressRecords_ReadsBothHosts(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	peerAt := "2026-12-22T09:00:00.250Z"
	_, err := d.Exec(`INSERT INTO owner_presses (host, origin_id, press_id, command, target, verb, state, result_json, request_id, at)
		VALUES ('host-b', 7, 'p1', 'inbox.act', '42', 'resolve', 'begun', '', 'rb', ?)`, peerAt)
	require.NoError(t, err)
	peerBefore := peerRow(t, d)

	k := PressKey{PressID: "p1", Command: "inbox.act", Target: "42", Verb: "resolve"}
	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return BeginPressTx(tx, k, "r1", pressAt) }))
	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error {
		return RecordDonePressTx(tx, PressKey{PressID: "p2", Command: "inbox.act", Target: "43", Verb: "dismiss"}, "r2", `{}`, pressAt)
	}))

	got, err := d.PressRecords(ctx, "p1")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, PressRecord{Host: "", PressID: "p1", Command: "inbox.act", Target: "42", Verb: "resolve",
		State: "begun", RequestID: "r1", At: pressAt}, got[0], "own row first")
	assert.Equal(t, PressRecord{Host: "host-b", PressID: "p1", Command: "inbox.act", Target: "42", Verb: "resolve",
		State: "begun", RequestID: "rb", At: time.Date(2026, 12, 22, 9, 0, 0, 250_000_000, time.UTC)}, got[1])

	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return VoidPressTx(tx, "p1", pressAt) }))
	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return BeginPressTx(tx, k, "r3", pressAt) }))
	require.NoError(t, pressTx(t, d, func(tx *sql.Tx) error { return FinishPressTx(tx, "p1", `{}`, pressAt) }))
	assert.ErrorIs(t, pressTx(t, d, func(tx *sql.Tx) error { return RecordDonePressTx(tx, k, "r4", `{}`, pressAt) }), ErrPressRecorded)
	assert.Equal(t, peerBefore, peerRow(t, d), "the peer's row is never touched")

	none, err := d.PressRecords(ctx, "p9")
	require.NoError(t, err)
	assert.Empty(t, none)
}

func peerRow(t *testing.T, d *DB) []string {
	t.Helper()
	var state, result, request, at string
	require.NoError(t, d.QueryRow(`SELECT state, result_json, request_id, at FROM owner_presses WHERE host = 'host-b' AND origin_id = 7`).
		Scan(&state, &result, &request, &at))
	return []string{state, result, request, at}
}
