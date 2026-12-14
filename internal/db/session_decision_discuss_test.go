package db

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionDecisionDiscussContextID(t *testing.T) {
	assert.Equal(t, "4:9", SessionDecisionDiscussContextID(4, 9))
	assert.Equal(t, "session_decision_discuss.4:", SessionDecisionDiscussDraftKeyPrefix(4))
}

func TestSessionDecisionDiscussWorkbenchID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"4:9", 4, true},
		{"12:345", 12, true},
		{"4", 0, false},
		{"x:9", 0, false},
		{"4:x", 0, false},
		{"0:9", 0, false},
		{"4:0", 0, false},
		{"", 0, false},
		{"04:9", 0, false},
		{"4:09", 0, false},
		{"+4:9", 0, false},
		{"4:-9", 0, false},
		{"4:9:q1", 0, false},
		{"4:9:", 0, false},
		{strings.Repeat("4:", 1000) + "9", 0, false},
	} {
		got, ok := SessionDecisionDiscussWorkbenchID(tc.in)
		assert.Equal(t, tc.ok, ok, tc.in)
		assert.Equal(t, tc.want, got, tc.in)
	}
}

// A queued follow-up of a deleted Discuss chat is not saved; one under the
// key a merge replaced lands on the chat's current key.
func TestQueuedDraftFollowsASessionDecisionDiscussChat(t *testing.T) {
	d := openTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('q', ?, '7:3', 0, 0)`, SessionDecisionDiscussContextType)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	live := "session_decision_discuss.7:3." + itoa(id)
	stale := "session_decision_discuss.4:3." + itoa(id)
	gone := "session_decision_discuss.4:3." + itoa(id+100)
	for _, key := range []string{stale, gone} {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return SaveQueuedDraftTx(tx, key, "and B?", 1) }))
	}
	var keys []string
	rows, err := d.Query(`SELECT surface_key FROM chat_queued_drafts`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		keys = append(keys, k)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{live}, keys, "the merged key is rewritten; a deleted chat's draft is dropped")
}
