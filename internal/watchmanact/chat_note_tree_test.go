package watchmanact

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestInsertChatNote_LinksUnderTheLeaf: Watchman's note joins the goal
// chat's tree under the leaf and becomes the leaf (#3014 D1b); a second
// note with the same key writes nothing and moves nothing, though its
// LastInsertId would name a stale row.
func TestInsertChatNote_LinksUnderTheLeaf(t *testing.T) {
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '1', 1, 1)`, db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)

	note := func(key string) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			_, err := db.InsertWatchmanChatNoteTx(tx, conv, "note "+key, key)
			return err
		}))
	}
	type row struct {
		id     int64
		parent sql.NullInt64
	}
	rowsOf := func() []row {
		t.Helper()
		rs, err := d.Query(`SELECT id, parent_id FROM chat_messages WHERE conversation_id = ? ORDER BY id`, conv)
		require.NoError(t, err)
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			require.NoError(t, rs.Scan(&r.id, &r.parent))
			out = append(out, r)
		}
		require.NoError(t, rs.Err())
		return out
	}
	leaf := func() int64 {
		t.Helper()
		var l sql.NullInt64
		require.NoError(t, d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, conv).Scan(&l))
		return l.Int64
	}

	note(db.WatchmanChatKeyPrefix + "a")
	note(db.WatchmanChatKeyPrefix + "b")
	got := rowsOf()
	require.Len(t, got, 2)
	assert.False(t, got[0].parent.Valid, "the first note is a root")
	assert.Equal(t, got[0].id, got[1].parent.Int64, "the next hangs under the leaf")
	assert.Equal(t, got[1].id, leaf())

	note(db.WatchmanChatKeyPrefix + "a")
	assert.Len(t, rowsOf(), 2, "one note per key")
	assert.Equal(t, got[1].id, leaf(), "a skipped note leaves the leaf")
}
