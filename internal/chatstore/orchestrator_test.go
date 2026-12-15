package chatstore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// newConsole is a Watchman goal chat: since the project console went
// (#3058) the only chat whose turns are keyed.
func newConsole(t *testing.T, d *db.DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '7', 1, 1)`, db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	return conv
}

// TestOrchestratorTurn_KeyOutlivesClear: BeginOrchestratorTurn records the
// turn key and its access with the owner's row, in one transaction; the key
// stays when the messages go (Clear), so a resend is still found.
func TestOrchestratorTurn_KeyOutlivesClear(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newConsole(t, d)
	access := db.OrchestratorTurnAccess{Origin: "phone", Grants: `{"typing":true}`, SentAt: "2026-12-10T11:58:00Z"}

	text := "stop the billing session"
	et, err := s.BeginOrchestratorTurn(context.Background(), conv, &text, "hub-k1", "", access, 0)
	require.NoError(t, err)
	rec, found, err := db.OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: et.OwnerID, Access: access}, rec)

	_, err = d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	_, found, err = db.OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	assert.True(t, found, "Clear keeps the key")

	other := newEmbeddedConversation(t, d)
	_, err = s.BeginOrchestratorTurn(context.Background(), other, &text, "hub-k2", "", access, 0)
	require.ErrorIs(t, err, ErrNotConsole)
	assert.Equal(t, [][]any{{1.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM orchestrator_turns`), "only goal chats record keys")
}

// TestOrchestratorTurn_RetryCopiesItsOriginal: a Retry that names its reply
// (--expect-reply) and sends that turn's owner text again records a copy of
// that turn's key — the same owner message, origin, grants and send time
// (decision #62); its own flags never widen it. A Retry with no keyed turn
// to anchor to records none.
func TestOrchestratorTurn_RetryCopiesItsOriginal(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newConsole(t, d)
	access := db.OrchestratorTurnAccess{Origin: "phone", Grants: `{"typing":true}`, SentAt: "2026-12-10T11:58:00Z"}
	text := "stop the billing session"
	first, err := s.BeginOrchestratorTurn(context.Background(), conv, &text, "hub-k1", "", access, 0)
	require.NoError(t, err)
	require.NoError(t, first.Finalize("error", nil))

	_, err = s.BeginOrchestratorTurn(context.Background(), conv, nil, "retry-1", "", db.OrchestratorTurnAccess{Origin: "mac"},
		first.MessageID)
	require.NoError(t, err)
	rec, found, err := db.OrchestratorTurn(d, conv, "retry-1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: first.OwnerID, Access: access}, rec,
		"the retry's own flags never widen it")
	newest, err := db.NewestOrchestratorTurn(d, conv)
	require.NoError(t, err)
	assert.Equal(t, "retry-1", newest)

	_, err = d.Exec(`DELETE FROM orchestrator_turns`)
	require.NoError(t, err)
	_, err = s.BeginOrchestratorTurn(context.Background(), conv, nil, "retry-2", "", access,
		first.MessageID)
	require.NoError(t, err)
	_, found, err = db.OrchestratorTurn(d, conv, "retry-2")
	require.NoError(t, err)
	assert.False(t, found, "nothing to copy, no key")
}

// TestOrchestratorTurn_RetryNeverBorrowsNewerGrants: a Retry whose prompt is
// not the named reply's turn — no --expect-reply, or another text — reads
// only: an older read-only prompt never runs with a newer Mac turn's write
// grants (codex-2 P1).
func TestOrchestratorTurn_RetryNeverBorrowsNewerGrants(t *testing.T) {
	ctx := context.Background()
	mac := db.OrchestratorTurnAccess{Origin: "mac"}
	for _, c := range []struct {
		name   string
		retry  func(macReply int64) int64
		access db.OrchestratorTurnAccess
	}{
		{"no --expect-reply", func(int64) int64 {
			return 0
		}, db.OrchestratorTurnAccess{}},
		{"an unknown reply named", func(r int64) int64 {
			return r + 1000
		}, db.OrchestratorTurnAccess{}},
		{"the Mac reply named, its prompt sent", func(r int64) int64 {
			return r
		}, mac},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv := newConsole(t, d)
			older := "what is running?"
			first, err := s.BeginOrchestratorTurn(ctx, conv, &older, "phone-1", "",
				db.OrchestratorTurnAccess{Origin: "stale"}, 0)
			require.NoError(t, err)
			require.NoError(t, first.Finalize("complete", nil))
			newer := "stop the billing session"
			second, err := s.BeginOrchestratorTurn(ctx, conv, &newer, "mac-1", "", mac, 0)
			require.NoError(t, err)
			require.NoError(t, second.Finalize("error", nil))

			_, err = s.BeginOrchestratorTurn(ctx, conv, nil, "retry-1", "", mac, c.retry(second.MessageID))
			require.NoError(t, err)
			rec, found, err := db.OrchestratorTurn(d, conv, "retry-1")
			require.NoError(t, err)
			require.True(t, found, "a read-only Retry still has a key, so its reads mount")
			assert.Equal(t, c.access, rec.Access)
		})
	}
}

// TestOrchestratorTurn_RetryWithFollowUpsKeepsItsAccess: a Retry that names
// its reply (--expect-reply) keeps that turn's access even when the text it
// sends is not the owner message — the owner's queued follow-ups ride along
// (coordinator ruling, fix round 3): the reply pins the turn.
func TestOrchestratorTurn_RetryWithFollowUpsKeepsItsAccess(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newConsole(t, d)
	mac := db.OrchestratorTurnAccess{Origin: "mac"}
	text := "stop the billing session"
	first, err := s.BeginOrchestratorTurn(context.Background(), conv, &text, "mac-1", "", mac, 0)
	require.NoError(t, err)
	require.NoError(t, first.Finalize("error", nil))

	_, err = s.BeginOrchestratorTurn(context.Background(), conv, nil, "retry-1", "", db.OrchestratorTurnAccess{},
		first.MessageID)
	require.NoError(t, err)
	rec, found, err := db.OrchestratorTurn(d, conv, "retry-1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: first.OwnerID, Access: mac}, rec)
}

// TestEmbedded_RetiredConsoleStartsNoTurn: an old project console chat stays
// readable, but no new turn starts in it (#3058): a plain embedded turn, with
// or without files, and a keyed one are refused before any row is written.
func TestEmbedded_RetiredConsoleStartsNoTurn(t *testing.T) {
	d, s, _ := newStore(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('old console', ?, '7', 1, 1)`, db.OrchestratorContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	text := "stop the billing session"
	ctx := context.Background()

	_, err = s.BeginEmbedded(ctx, conv, &text, "t1", "")
	require.ErrorIs(t, err, ErrConsoleRetired)
	_, err = s.BeginEmbedded(ctx, conv, nil, "t2", "")
	require.ErrorIs(t, err, ErrConsoleRetired, "a Retry too")
	_, err = s.BeginEmbeddedWithFiles(ctx, conv, &text, "t3", "", nil)
	require.ErrorIs(t, err, ErrConsoleRetired)
	_, err = s.BeginOrchestratorTurn(ctx, conv, &text, "t4", "", db.OrchestratorTurnAccess{Origin: "mac"}, 0)
	require.ErrorIs(t, err, ErrConsoleRetired)
	assert.Equal(t, [][]any{{0.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM chat_messages`))
	assert.Equal(t, [][]any{{0.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM orchestrator_turns`))
}
