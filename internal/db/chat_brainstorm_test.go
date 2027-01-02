package db

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatBrainstormOpen(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	conv := insertChatConversation(t, d, "target", "7")
	for mark, want := range map[string]bool{"": false, "open": true, "accepted": false} {
		_, err := d.Exec(`UPDATE chat_conversations SET brainstorm = ? WHERE id = ?`, mark, conv)
		require.NoError(t, err)
		open, err := d.ChatBrainstormOpen(ctx, conv)
		require.NoError(t, err)
		assert.Equal(t, want, open, "mark %q", mark)
	}
	for _, id := range []int64{0, conv + 1} {
		open, err := d.ChatBrainstormOpen(ctx, id)
		require.NoError(t, err, "conversation %d", id)
		assert.False(t, open, "conversation %d", id)
	}

	_, err := d.Exec(`ALTER TABLE chat_conversations RENAME COLUMN brainstorm TO brainstorm_gone`)
	require.NoError(t, err)
	_, err = d.ChatBrainstormOpen(ctx, conv)
	assert.Error(t, err, "a failed read is an error, never \"not open\"")
}
