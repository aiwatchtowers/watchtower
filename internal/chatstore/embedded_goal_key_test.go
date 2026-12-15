package chatstore

import (
	"context"
	"testing"

	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	goalMacAccess   = db.OrchestratorTurnAccess{Origin: "mac"}
	goalPhoneAccess = db.OrchestratorTurnAccess{Origin: "phone", Grants: "typing", SentAt: "2026-12-14T10:00:00Z"}
)

// keyedGoalTurn starts and completes a keyed goal chat turn with access.
func keyedGoalTurn(t *testing.T, s *Store, conv int64, text, turn string, access db.OrchestratorTurnAccess) *EmbeddedTurn {
	t.Helper()
	et, err := s.BeginOrchestratorTurnWithFiles(context.Background(), conv, &text, turn, "claude", access, 0, nil)
	require.NoError(t, err)
	require.NoError(t, et.Finalize("complete", nil))
	return et
}

func goalTurnKey(t *testing.T, d *db.DB, conv int64, turn string) (db.OrchestratorTurnRecord, bool) {
	t.Helper()
	rec, found, err := db.OrchestratorTurn(d, conv, turn)
	require.NoError(t, err)
	return rec, found
}

// TestGoalRegenerate_KeysWithTheAskingTurnsAccess: the phone regenerating a
// Mac reply runs as the phone — its key holds the asking turn's origin,
// grants and send time, and only the owner message comes from the replaced
// reply (spec 2026-12-13-watchman-chat-session-control §4). A Mac
// regenerate of a phone reply runs as the Mac.
func TestGoalRegenerate_KeysWithTheAskingTurnsAccess(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name          string
		replied, asks db.OrchestratorTurnAccess
	}{
		{"phone regenerates a Mac reply", goalMacAccess, goalPhoneAccess},
		{"Mac regenerates a phone reply", goalPhoneAccess, goalMacAccess},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := goalChatWithFile(t, d)
			one := keyedGoalTurn(t, s, conv, "first", "t1", c.replied)

			from, anchor, err := FormStart(ctx, d, conv, TurnForm{RegenerateOf: one.MessageID}, nil, 0)
			require.NoError(t, err)
			re := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{RegenerateOf: one.MessageID}, from), WithTreeAnchor(anchor))
			et, err := re.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", c.asks, 0, nil)
			require.NoError(t, err)
			require.NoError(t, et.Finalize("complete", nil))

			rec, found := goalTurnKey(t, d, conv, "t2")
			require.True(t, found, "a regenerate is keyed")
			assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: one.OwnerID, Access: c.asks}, rec,
				"the replaced reply's owner, the asking turn's access")
		})
	}
}

// TestGoalRegenerate_OfAnUnkeyedReplyKeysTheAskingTurn: a reply an unkeyed
// turn wrote (BeginEmbedded, an older binary) is regenerated under its own
// owner with the asking turn's access; nothing is borrowed from it.
func TestGoalRegenerate_OfAnUnkeyedReplyKeysTheAskingTurn(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	text := "first"
	one, err := s.BeginEmbedded(ctx, conv, &text, "t1", "claude")
	require.NoError(t, err)
	require.NoError(t, one.Finalize("complete", nil))
	_, found := goalTurnKey(t, d, conv, "t1")
	require.False(t, found)

	from, anchor, err := FormStart(ctx, d, conv, TurnForm{RegenerateOf: one.MessageID}, nil, 0)
	require.NoError(t, err)
	re := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{RegenerateOf: one.MessageID}, from), WithTreeAnchor(anchor))
	et, err := re.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", goalPhoneAccess, 0, nil)
	require.NoError(t, err)
	require.NoError(t, et.Finalize("complete", nil))
	rec, found := goalTurnKey(t, d, conv, "t2")
	require.True(t, found)
	assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: one.OwnerID, Access: goalPhoneAccess}, rec)
}

// TestGoalRetry_KeysWithTheAskingTurnsAccess: a goal chat Retry reruns the
// newest reply's owner with the asking turn's access, whether or not it
// names the reply (--expect-reply): the phone retrying a Mac reply runs as
// the phone.
func TestGoalRetry_KeysWithTheAskingTurnsAccess(t *testing.T) {
	ctx := context.Background()
	for _, named := range []bool{true, false} {
		t.Run(map[bool]string{true: "named", false: "unnamed"}[named], func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := goalChatWithFile(t, d)
			one := keyedGoalTurn(t, s, conv, "first", "t1", goalMacAccess)
			var reply int64
			if named {
				reply = one.MessageID
			}
			et, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", goalPhoneAccess, reply, nil)
			require.NoError(t, err)
			assert.Equal(t, one.OwnerID, parentIDOf(t, d, et.MessageID).Int64)
			require.NoError(t, et.Finalize("complete", nil))
			rec, found := goalTurnKey(t, d, conv, "t2")
			require.True(t, found)
			assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: one.OwnerID, Access: goalPhoneAccess}, rec)
		})
	}
}

// TestGoalRetry_WithNoOwnerStartsUnkeyed: a goal chat Retry whose reply has
// no owner message left above it still starts, under the leaf, with no key
// and no error: its session tools only read.
func TestGoalRetry_WithNoOwnerStartsUnkeyed(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	one := keyedGoalTurn(t, s, conv, "first", "t1", goalMacAccess)
	// The reply is detached first: parent_id cascades, so deleting its
	// owner would take it too.
	_, err := d.Exec(`UPDATE chat_messages SET parent_id = NULL WHERE id = ?`, one.MessageID)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM chat_messages WHERE id = ?`, one.OwnerID)
	require.NoError(t, err)
	require.Equal(t, 1, convRows(t, d, conv), "the ownerless reply survives")

	et, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", goalPhoneAccess, one.MessageID, nil)
	require.NoError(t, err, "the Retry starts")
	assert.Equal(t, one.MessageID, parentIDOf(t, d, et.MessageID).Int64, "under the surviving reply, the leaf")
	require.NoError(t, et.Finalize("complete", nil))
	_, found := goalTurnKey(t, d, conv, "t2")
	assert.False(t, found, "no owner, no key")
}

// TestGoalRerun_FailedKeyWritesNothing: a goal Retry or regenerate whose key
// cannot be written (the turn id is taken) rolls the whole start back: no
// reply row, no key, the leaf unmoved.
func TestGoalRerun_FailedKeyWritesNothing(t *testing.T) {
	ctx := context.Background()
	for _, regenerate := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "regenerate"}[regenerate], func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := goalChatWithFile(t, d)
			one := keyedGoalTurn(t, s, conv, "first", "t1", goalMacAccess)
			other, _ := goalChatWithFile(t, d)
			keyedGoalTurn(t, s, other, "elsewhere", "taken", goalMacAccess)
			rows, leaf := convRows(t, d, conv), leafIDOf(t, d, conv)

			start := s
			if regenerate {
				from, anchor, err := FormStart(ctx, d, conv, TurnForm{RegenerateOf: one.MessageID}, nil, 0)
				require.NoError(t, err)
				start = New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{RegenerateOf: one.MessageID}, from), WithTreeAnchor(anchor))
			}
			retryReply := one.MessageID
			if regenerate {
				retryReply = 0
			}
			_, err := start.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "taken", "claude", goalPhoneAccess, retryReply, nil)
			require.ErrorContains(t, err, "recording orchestrator turn", "the key's write fails")
			assert.Equal(t, rows, convRows(t, d, conv), "no reply row")
			assert.Equal(t, leaf, leafIDOf(t, d, conv), "the leaf stays")
			_, found := goalTurnKey(t, d, conv, "taken")
			assert.False(t, found)
		})
	}
}

// TestGoalRetry_OfAQuotaStoppedReplyIsRefused: a goal chat Retry whose newest
// reply the provider's quota stopped (error or partial) is ErrQuotaStopped at
// the compose read (RetryOwner) and at the start, and writes nothing, as a
// regenerate of it is; a Retry of another error still starts.
func TestGoalRetry_OfAQuotaStoppedReplyIsRefused(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{"error", "partial"} {
		t.Run(status, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := goalChatWithFile(t, d)
			one := keyedGoalTurn(t, s, conv, "first", "t1", goalMacAccess)
			_, err := d.Exec(`UPDATE chat_messages SET status = ?, error_code = 'quota_exhausted' WHERE id = ?`, status, one.MessageID)
			require.NoError(t, err)

			_, err = RetryOwner(ctx, d, conv, one.MessageID)
			require.ErrorIs(t, err, ErrQuotaStopped)
			before := convRows(t, d, conv)
			for _, reply := range []int64{one.MessageID, 0} {
				_, err = s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", goalPhoneAccess, reply, nil)
				require.ErrorIs(t, err, ErrQuotaStopped, "reply %d", reply)
			}
			_, err = s.BeginEmbedded(ctx, conv, nil, "t2", "claude")
			require.ErrorIs(t, err, ErrQuotaStopped, "the unkeyed start too")
			assert.Equal(t, before, convRows(t, d, conv), "nothing was written")
			_, found := goalTurnKey(t, d, conv, "t2")
			assert.False(t, found, "no key")

			_, err = d.Exec(`UPDATE chat_messages SET error_code = 'provider_error' WHERE id = ?`, one.MessageID)
			require.NoError(t, err)
			et, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t2", "claude", goalPhoneAccess, one.MessageID, nil)
			require.NoError(t, err, "another error is retried")
			require.NoError(t, et.Finalize("complete", nil))
		})
	}
}
