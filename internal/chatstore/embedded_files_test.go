package chatstore

import (
	"context"
	"testing"

	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goalChatWithFile is a Watchman goal chat and one pending file of it.
func goalChatWithFile(t *testing.T, d *db.DB) (conv, file int64) {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '7', 1, 1)`,
		db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err = res.LastInsertId()
	require.NoError(t, err)
	file, err = SaveAttachment(context.Background(), d, t.TempDir(), conv, "shot.png", AttachmentKind{"image", "image/png"}, []byte("png"), 1)
	require.NoError(t, err)
	return conv, file
}

// TestEmbeddedTurn_LinksPendingAttachments: a Watchman goal chat turn links
// its pending files to the owner row in the start transaction and hands
// them to the run; a Retry resends the newest owner message's files, read
// by message id (they survive a restart between attach and send).
func TestEmbeddedTurn_LinksPendingAttachments(t *testing.T) {
	d, s, _ := newStore(t)
	ctx := context.Background()
	conv, file := goalChatWithFile(t, d)
	text := "look"
	et, err := s.BeginEmbeddedWithFiles(ctx, conv, &text, "t1", "claude", []int64{file})
	require.NoError(t, err)
	require.Len(t, et.Attachments, 1)
	assert.Equal(t, "image/png", et.Attachments[0].Mime)
	var linked int64
	require.NoError(t, d.QueryRow(`SELECT message_id FROM chat_attachments WHERE id = ?`, file).Scan(&linked))
	assert.Equal(t, et.OwnerID, linked)
	require.NoError(t, et.Finalize("complete", nil))

	retry, err := s.BeginEmbedded(ctx, conv, nil, "t2", "claude")
	require.NoError(t, err)
	require.Len(t, retry.Attachments, 1)
	assert.Equal(t, et.Attachments[0].Path, retry.Attachments[0].Path)
}

// TestEmbeddedTurn_AttachmentMissingWritesNothing: a file discarded or
// already sent meanwhile fails the start with ErrAttachmentMissing and no
// row is written (the composer keeps the draft); files never go with a
// Retry, nor to a chat other than a Watchman goal chat.
func TestEmbeddedTurn_AttachmentMissingWritesNothing(t *testing.T) {
	d, s, _ := newStore(t)
	ctx := context.Background()
	conv, file := goalChatWithFile(t, d)
	text := "look"
	_, err := s.BeginEmbeddedWithFiles(ctx, conv, &text, "t1", "", []int64{file, 999})
	require.ErrorIs(t, err, ErrAttachmentMissing)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv).Scan(&n))
	assert.Zero(t, n)
	var pending int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE id = ? AND message_id IS NULL`, file).Scan(&pending))
	assert.Equal(t, 1, pending, "the refused start linked a file")

	_, err = s.BeginEmbeddedWithFiles(ctx, conv, nil, "t1", "", []int64{file})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = s.BeginEmbeddedWithFiles(ctx, newEmbeddedConversation(t, d), &text, "t1", "", []int64{file})
	require.ErrorIs(t, err, ErrNotAttachable)
}
