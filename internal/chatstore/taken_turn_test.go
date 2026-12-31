package chatstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func storeTaken(t *testing.T, d *db.DB, conv int64, turnID, text string, files ...int64) {
	t.Helper()
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	require.NoError(t, db.InsertTakenTurn(context.Background(), d, db.TakenTurn{TurnID: turnID, ConversationID: conv, Device: "phone-1",
		Text: text, AttachmentIDs: files, SentAt: at, TakenAt: at}))
}

// A file older than seven days that a taken message names is not swept while
// the message waits; one nobody names is.
func TestSweepPending_KeepsATakenMessagesFile(t *testing.T) {
	ctx := context.Background()
	d, s, clock := newStore(t)
	conv, files := keyedGoalChatWithFiles(t, d, 2, float64(clock.now().Unix())-stalePendingAge.Seconds()-1)
	storeTaken(t, d, conv, "hub-w", "see the file", files[1])
	text := "hi"
	_, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, &text, "mac-1", "", goalMacAccess, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(1), countOf(t, d, `SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ?`, conv))
	assert.Equal(t, files[1], countOf(t, d, `SELECT id FROM chat_attachments WHERE conversation_id = ?`, conv))
}

// The taken row goes with the owner's message, in one transaction; a message
// that does not wait, or whose goal is not handed over, writes nothing.
func TestTakenTurn_ClaimedWithTheOwnersMessage(t *testing.T) {
	ctx := context.Background()
	d, s, clock := newStore(t)
	WithTakenTurn()(s)
	conv, _ := keyedGoalChatWithFiles(t, d, 1, float64(clock.now().Unix()))
	begin := func(turn string) error {
		text := "do it"
		_, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, &text, turn, "", goalMacAccess, nil)
		return err
	}
	rows := func(q string) int64 { return countOf(t, d, q) }

	storeTaken(t, d, conv, "hub-1", "do it")
	require.ErrorIs(t, begin("hub-1"), ErrHandOverEnded)
	assert.Equal(t, int64(1), rows(`SELECT COUNT(*) FROM chat_taken_turns WHERE error = ''`), "the drain returns it, not the child")

	_, err := d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by)
		SELECT 'target', context_id, '2026-12-01T00:00:00Z', 'desktop' FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	require.ErrorIs(t, begin("hub-2"), ErrTakenTurnGone)
	assert.Zero(t, rows(`SELECT COUNT(*) FROM chat_messages`))

	require.NoError(t, begin("hub-1"))
	assert.Zero(t, rows(`SELECT COUNT(*) FROM chat_taken_turns`))
	assert.Equal(t, int64(1), rows(`SELECT COUNT(*) FROM chat_messages WHERE role = 'user' AND turn_id = 'hub-1'`))
}
