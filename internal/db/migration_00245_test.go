package db

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// channelUserLiveIndexSQL is the stored definition 00245 creates; the channel
// stats queries pin their plans on this index name.
const channelUserLiveIndexSQL = "CREATE INDEX idx_messages_channel_user_live ON messages(channel_id, user_id, ts_unix) WHERE is_deleted = 0"

// messagesSchemaRows lists every sqlite_master entry attached to messages
// (the table, its indexes and triggers) as "type name: sql".
func messagesSchemaRows(t *testing.T, d *DB) []string {
	t.Helper()
	return mfDump(t, d.DB, `SELECT type || ' ' || name || ': ' || COALESCE(sql, '')
		FROM sqlite_master WHERE tbl_name = 'messages' ORDER BY type, name`)
}

// TestMigration_ChannelUserLiveIndex pins 00245: after Open the partial
// covering index exists with its column list and WHERE clause, its Down
// removes only that index, and a down/up cycle leaves the messages schema as
// a fresh Open has it.
func TestMigration_ChannelUserLiveIndex(t *testing.T) {
	t.Parallel()
	fresh, err := Open(filepath.Join(t.TempDir(), "fresh.db"))
	require.NoError(t, err)
	defer fresh.Close()

	var def string
	require.NoError(t, fresh.QueryRow(`SELECT sql FROM sqlite_master
		WHERE type = 'index' AND name = 'idx_messages_channel_user_live'`).Scan(&def))
	assert.Equal(t, channelUserLiveIndexSQL, def)

	cols := mfDump(t, fresh.DB, `SELECT name FROM pragma_index_info('idx_messages_channel_user_live') ORDER BY seqno`)
	assert.Equal(t, []string{"channel_id", "user_id", "ts_unix"}, cols)
	var partial int
	require.NoError(t, fresh.QueryRow(`SELECT partial FROM pragma_index_list('messages')
		WHERE name = 'idx_messages_channel_user_live'`).Scan(&partial))
	assert.Equal(t, 1, partial, "the index must be partial (WHERE is_deleted = 0)")

	// Down drops the index and nothing else on messages.
	raw := openRawDBAtVersion(t, 245)
	require.NoError(t, gooseDownTo(raw, "migrations", 244))
	down := &DB{DB: raw}
	assert.Zero(t, mfCount(t, raw, `SELECT COUNT(*) FROM sqlite_master
		WHERE name = 'idx_messages_channel_user_live'`))
	withIndex := messagesSchemaRows(t, fresh)
	afterDown := messagesSchemaRows(t, down)
	assert.Len(t, afterDown, len(withIndex)-1, "Down must remove exactly one messages entry")

	cycled := openAfterMigrationCycle(t, 245)
	assert.Equal(t, withIndex, messagesSchemaRows(t, cycled),
		"messages schema after 00245 down/up must match a fresh Open")
}
