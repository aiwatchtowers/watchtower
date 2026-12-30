package db

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first note with a key is written under the chat's leaf and becomes it;
// a second one writes nothing, says so and moves no leaf.
func TestInsertWatchmanChatNoteTx(t *testing.T) {
	d := OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '1', 1, 1)`, WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	note := func(text, key string) (inserted bool) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			inserted, err = InsertWatchmanChatNoteTx(tx, conv, text, key)
			return err
		}))
		return inserted
	}
	leaf := func() (text string) {
		t.Helper()
		require.NoError(t, d.QueryRow(`SELECT m.text FROM chat_conversations c JOIN chat_messages m ON m.id = c.active_leaf_message_id
			WHERE c.id = ?`, conv).Scan(&text))
		return text
	}

	assert.True(t, note("one", "watchman:a"))
	assert.Equal(t, "one", leaf())
	assert.True(t, note("two", "watchman:b"))
	assert.Equal(t, "two", leaf())
	assert.False(t, note("again", "watchman:a"))
	assert.Equal(t, "two", leaf(), "a skipped note moves no leaf")
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE role = 'assistant' AND turn_id = ''`).Scan(&n))
	assert.Equal(t, 2, n)
}

func TestWatchmanHandoverChatKey(t *testing.T) {
	assert.Equal(t, "watchman:handover:1000000005", WatchmanHandoverChatKey(time.Unix(1, 5)))
}
