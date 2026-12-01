package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type chatOutcomeRow struct {
	conv    int64
	outcome string
	lineID  sql.NullInt64
	addedAt string
}

func readChatOutcome(t *testing.T, d *DB, messageID int64) (chatOutcomeRow, bool) {
	t.Helper()
	var r chatOutcomeRow
	err := d.QueryRow(`SELECT conversation_id, outcome, line_id, added_at FROM instruction_chat_outcomes WHERE message_id = ?`,
		messageID).Scan(&r.conv, &r.outcome, &r.lineID, &r.addedAt)
	if err == sql.ErrNoRows {
		return r, false
	}
	require.NoError(t, err)
	return r, true
}

// TestMigration00214_InstructionChatOutcomes: the table exists with its
// CHECK on outcome and no foreign key (the chat rows it names may be
// deleted); Down drops it.
func TestMigration00214_InstructionChatOutcomes(t *testing.T) {
	d := openTestDB(t)
	_, err := d.Exec(`INSERT INTO instruction_chat_outcomes (message_id, conversation_id, outcome, line_id, added_at)
		VALUES (99, 98, 'added', 5, '2026-11-30T10:00:00Z')`)
	require.NoError(t, err, "no foreign key: message 99 does not exist")
	_, err = d.Exec(`INSERT INTO instruction_chat_outcomes (message_id, conversation_id, outcome, added_at)
		VALUES (100, 98, 'remembering', '2026-11-30T10:00:00Z')`)
	require.Error(t, err, "outcome is one of the recorded ones")

	require.NoError(t, gooseDownTo(d.DB, "migrations", 213))
	assert.Zero(t, countWhere(t, d, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'instruction_chat_outcomes'`))
}

// TestRecordRememberOutcome_EveryOutcome: each outcome the remember line
// can have is recorded by owner message, with the ledger line only for
// added.
func TestRecordRememberOutcome_EveryOutcome(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	outcomes := []string{"added", "already_present", "too_long", "empty", "not_owner_text", "failed"}
	for i, o := range outcomes {
		line := int64(0)
		if o == "added" {
			line = 42
		}
		require.NoError(t, d.RecordRememberOutcome(int64(i+1), 7, o, line, now), o)
	}
	for i, o := range outcomes {
		got, ok := readChatOutcome(t, d, int64(i+1))
		require.True(t, ok, o)
		assert.Equal(t, o, got.outcome)
		assert.Equal(t, int64(7), got.conv)
		assert.Equal(t, "2026-11-30T10:00:00Z", got.addedAt)
		assert.Equal(t, o == "added", got.lineID.Valid, "%s: a line id only for added", o)
		if o == "added" {
			assert.Equal(t, int64(42), got.lineID.Int64)
		}
	}
}

// TestRecordRememberOutcome_UnknownOutcomeIsRefused: a value outside the
// set is an error, never a row.
func TestRecordRememberOutcome_UnknownOutcomeIsRefused(t *testing.T) {
	d := openTestDB(t)
	require.Error(t, d.RecordRememberOutcome(1, 7, "remembering", 0, time.Now()))
	_, ok := readChatOutcome(t, d, 1)
	assert.False(t, ok)
}

// TestRecordRememberOutcome_SecondRecordReplacesTheFirst: one row per owner
// message; recording again (a failed record retried) keeps the newest.
func TestRecordRememberOutcome_SecondRecordReplacesTheFirst(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	require.NoError(t, d.RecordRememberOutcome(1, 7, "failed", 0, now))
	require.NoError(t, d.RecordRememberOutcome(1, 7, "added", 3, now.Add(time.Second)))
	got, ok := readChatOutcome(t, d, 1)
	require.True(t, ok)
	assert.Equal(t, "added", got.outcome)
	assert.Equal(t, int64(3), got.lineID.Int64)
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM instruction_chat_outcomes`))
}
