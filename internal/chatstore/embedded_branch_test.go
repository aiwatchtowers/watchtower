package chatstore

import (
	"context"
	"testing"
	"time"

	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// formBegin starts a turn of conv in form, through the entry its chat uses.
type formBegin func(s *Store, conv int64, text *string, turn string, files []int64) (*EmbeddedTurn, error)

// formChats are the two Watchman chats with their entry and a fresh chat
// (the goal chat with one pending file, the console with none).
func formChats(ctx context.Context) map[string]struct {
	begin formBegin
	chat  func(t *testing.T, d *db.DB) (conv, file int64)
} {
	return map[string]struct {
		begin formBegin
		chat  func(t *testing.T, d *db.DB) (conv, file int64)
	}{
		db.WatchmanGoalContextType: {
			begin: func(s *Store, conv int64, text *string, turn string, files []int64) (*EmbeddedTurn, error) {
				return s.BeginEmbeddedWithFiles(ctx, conv, text, turn, "claude", files)
			},
			chat: goalChatWithFile,
		},
		db.OrchestratorContextType: {
			begin: func(s *Store, conv int64, text *string, turn string, files []int64) (*EmbeddedTurn, error) {
				return s.BeginOrchestratorTurnWithFiles(ctx, conv, text, turn, "claude", consoleAccess, 0, files)
			},
			chat: func(t *testing.T, d *db.DB) (int64, int64) {
				conv := newConsole(t, d)
				file, err := SaveAttachment(ctx, d, t.TempDir(), conv, "shot.png", AttachmentKind{"image", "image/png"}, []byte("png"), 1)
				require.NoError(t, err)
				return conv, file
			},
		},
	}
}

func pathIDs(t *testing.T, d *db.DB, conv int64) []int64 {
	t.Helper()
	path, err := d.ActiveChatPath(conv)
	require.NoError(t, err)
	ids := []int64{}
	for _, m := range path {
		ids = append(ids, m.ID)
	}
	return ids
}

func turnKeys(t *testing.T, d *db.DB, conv int64) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, conv).Scan(&n))
	return n
}

// TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf: an edit's owner row
// hangs under the edited message's parent (a root's edit is a root), its
// reply under it, and the leaf moves to the reply; the edited message's
// files are sent again and stay linked to it (#3014 D4b). The rows are in
// the database when the start returns, before the provider is spawned. A
// console edit records a new turn key with this turn's own access.
func TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, file := c.chat(t, d)
			first, second := "first", "second"
			one, err := c.begin(s, conv, &first, "t1", []int64{file})
			require.NoError(t, err)
			require.NoError(t, one.Finalize("complete", nil))
			two, err := c.begin(s, conv, &second, "t2", nil)
			require.NoError(t, err)
			require.NoError(t, two.Finalize("complete", nil))

			from, anchor, err := FormStart(ctx, d, conv, TurnForm{EditOf: two.OwnerID}, ptrTo("second, better"), 0)
			require.NoError(t, err)
			assert.Equal(t, one.MessageID, from, "the replay walks from the edited message's parent")
			assert.Equal(t, two.OwnerID, anchor.Row, "the start checks the edited message is still on the branch")

			edited := "second, better"
			ed := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{EditOf: two.OwnerID}, from), WithTreeAnchor(anchor))
			et, err := c.begin(ed, conv, &edited, "t3", nil)
			require.NoError(t, err)
			assert.Equal(t, one.MessageID, parentIDOf(t, d, et.OwnerID).Int64, "a sibling of the edited message")
			assert.Equal(t, et.OwnerID, parentIDOf(t, d, et.MessageID).Int64)
			assert.Equal(t, et.MessageID, leafIDOf(t, d, conv).Int64)
			assert.Equal(t, []int64{one.OwnerID, one.MessageID, et.OwnerID, et.MessageID}, pathIDs(t, d, conv))
			assert.Empty(t, et.Attachments, "the edited message had no files")
			require.NoError(t, et.Finalize("complete", nil))

			// The root's edit is a root and sends the root's file again.
			from, anchor, err = FormStart(ctx, d, conv, TurnForm{EditOf: one.OwnerID}, ptrTo(""), 0)
			require.NoError(t, err)
			assert.Equal(t, db.ChatPathNone, from, "a root's edit replays nothing")
			ed = New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{EditOf: one.OwnerID}, from), WithTreeAnchor(anchor))
			root, err := c.begin(ed, conv, ptrTo(""), "t4", nil)
			require.NoError(t, err, "an edit with no text resends the files")
			assert.False(t, parentIDOf(t, d, root.OwnerID).Valid, "a root")
			assert.Equal(t, root.OwnerID, parentIDOf(t, d, root.MessageID).Int64)
			assert.Equal(t, []int64{root.OwnerID, root.MessageID}, pathIDs(t, d, conv))
			require.Len(t, root.Attachments, 1)
			var linked int64
			require.NoError(t, d.QueryRow(`SELECT message_id FROM chat_attachments WHERE id = ?`, file).Scan(&linked))
			assert.Equal(t, one.OwnerID, linked, "the original stays linked to the edited message")
			var own int
			require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE message_id = ?`, root.OwnerID).Scan(&own))
			assert.Equal(t, 1, own, "the edit names the file in a row of its own")

			if name == db.OrchestratorContextType {
				for _, turn := range []struct {
					id    string
					owner int64
				}{{"t3", et.OwnerID}, {"t4", root.OwnerID}} {
					rec, found, err := db.OrchestratorTurn(d, conv, turn.id)
					require.NoError(t, err)
					require.True(t, found, turn.id)
					assert.Equal(t, turn.owner, rec.OwnerMessageID)
					assert.Equal(t, consoleAccess, rec.Access, "the edit's own access")
				}
			}
		})
	}
}

func ptrTo(s string) *string { return &s }

// TestEmbeddedTurn_RegenerateIsASiblingReply: a regenerate writes no owner
// row; its reply hangs under the owner of the reply it replaces, the leaf
// moves to it, and the owner's files are sent again. A console regenerate
// records a turn key copied from the replaced reply's turn (as Retry). A
// later Retry reruns the regenerated reply's owner, not the newest owner
// row of another branch.
func TestEmbeddedTurn_RegenerateIsASiblingReply(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, file := c.chat(t, d)
			first, second := "first", "second"
			one, err := c.begin(s, conv, &first, "t1", []int64{file})
			require.NoError(t, err)
			require.NoError(t, one.Finalize("complete", nil))
			two, err := c.begin(s, conv, &second, "t2", nil)
			require.NoError(t, err)
			require.NoError(t, two.Finalize("complete", nil))

			from, anchor, err := FormStart(ctx, d, conv, TurnForm{RegenerateOf: one.MessageID}, nil, 0)
			require.NoError(t, err)
			assert.Equal(t, one.OwnerID, from, "the replay walks from the owner the reply answers")
			before := convRows(t, d, conv)
			re := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{RegenerateOf: one.MessageID}, from), WithTreeAnchor(anchor))
			et, err := c.begin(re, conv, nil, "t3", nil)
			require.NoError(t, err)
			assert.Zero(t, et.OwnerID, "no owner row")
			assert.Equal(t, before+1, convRows(t, d, conv))
			assert.Equal(t, one.OwnerID, parentIDOf(t, d, et.MessageID).Int64, "a sibling of the replaced reply")
			assert.Equal(t, et.MessageID, leafIDOf(t, d, conv).Int64)
			assert.Equal(t, []int64{one.OwnerID, et.MessageID}, pathIDs(t, d, conv))
			require.Len(t, et.Attachments, 1, "the owner's file is sent again")
			require.NoError(t, et.Finalize("error", nil))

			if name == db.OrchestratorContextType {
				rec, found, err := db.OrchestratorTurn(d, conv, "t3")
				require.NoError(t, err)
				require.True(t, found)
				assert.Equal(t, one.OwnerID, rec.OwnerMessageID)
				assert.Equal(t, consoleAccess, rec.Access, "the replaced turn's access")
			}

			// A Retry of the regenerated reply reruns its owner.
			owner, err := RetryOwner(ctx, d, conv, et.MessageID)
			require.NoError(t, err)
			assert.Equal(t, one.OwnerID, owner)
			var retry *EmbeddedTurn
			if name == db.OrchestratorContextType {
				retry, err = s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t4", "claude", consoleAccess, et.MessageID, nil)
			} else {
				retry, err = c.begin(s, conv, nil, "t4", nil)
			}
			require.NoError(t, err)
			assert.Equal(t, one.OwnerID, parentIDOf(t, d, retry.MessageID).Int64, "the Retry stays under the regenerated reply's owner")
			assert.Equal(t, []int64{one.OwnerID, retry.MessageID}, pathIDs(t, d, conv))
		})
	}
}

// TestEmbeddedTurn_EditOnAMigratedChatIsASiblingOfTheOriginal: in a chat
// whose rows an older binary wrote with no links and no leaf, an edit's
// owner row is a sibling of the original — under the row before it on the
// effective path, or a root for the first row — and the path the chat reads
// afterwards is the new branch (#3014 D4b, D3b).
func TestEmbeddedTurn_EditOnAMigratedChatIsASiblingOfTheOriginal(t *testing.T) {
	ctx := context.Background()
	flat := func(t *testing.T) (*db.DB, int64) {
		d, _, _ := newStore(t)
		conv, _ := goalChatWithFile(t, d)
		_, err := d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id)
			VALUES (50, ?, 'user', 'q1', 'complete', 1, 'a'), (51, ?, 'assistant', 'a1', 'complete', 2, 'a'),
			(52, ?, 'user', 'q2', 'complete', 3, 'b'), (53, ?, 'assistant', 'a2', 'complete', 4, 'b')`, conv, conv, conv, conv)
		require.NoError(t, err)
		return d, conv
	}
	t.Run("a later message", func(t *testing.T) {
		d, conv := flat(t)
		from, anchor, err := FormStart(ctx, d, conv, TurnForm{EditOf: 52}, ptrTo("x"), 0)
		require.NoError(t, err)
		assert.Equal(t, int64(51), from)
		s := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{EditOf: 52}, from), WithTreeAnchor(anchor))
		et, err := s.BeginEmbedded(ctx, conv, ptrTo("q2, better"), "t1", "claude")
		require.NoError(t, err)
		assert.Equal(t, int64(51), parentIDOf(t, d, 52).Int64, "the original is chained under its effective parent")
		assert.Equal(t, int64(51), parentIDOf(t, d, et.OwnerID).Int64, "the edit is its sibling")
		assert.Equal(t, []int64{50, 51, et.OwnerID, et.MessageID}, pathIDs(t, d, conv))
	})
	t.Run("the first message", func(t *testing.T) {
		d, conv := flat(t)
		from, anchor, err := FormStart(ctx, d, conv, TurnForm{EditOf: 50}, ptrTo("x"), 0)
		require.NoError(t, err)
		assert.Equal(t, db.ChatPathNone, from)
		s := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{EditOf: 50}, from), WithTreeAnchor(anchor))
		et, err := s.BeginEmbedded(ctx, conv, ptrTo("q1, better"), "t1", "claude")
		require.NoError(t, err)
		assert.False(t, parentIDOf(t, d, et.OwnerID).Valid, "a root, as the original")
		assert.Equal(t, []int64{et.OwnerID, et.MessageID}, pathIDs(t, d, conv))
	})
}

// TestEmbeddedTurn_RegenerateOfAQuotaStoppedReplyIsRefused: a reply the
// provider's quota stopped (quota_exhausted, error or partial) is never
// replayed: its regenerate is ErrQuotaStopped at the compose read and at the
// start, nothing is written; an edit of its owner message still goes.
func TestEmbeddedTurn_RegenerateOfAQuotaStoppedReplyIsRefused(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			for _, status := range []string{"error", "partial"} {
				d, s, _ := newStore(t)
				conv, _ := c.chat(t, d)
				text := "how far?"
				one, err := c.begin(s, conv, &text, "t1", nil)
				require.NoError(t, err)
				require.NoError(t, one.Finalize("complete", nil))
				_, err = d.Exec(`UPDATE chat_messages SET status = ?, error_code = 'quota_exhausted' WHERE id = ?`, status, one.MessageID)
				require.NoError(t, err)

				f := TurnForm{RegenerateOf: one.MessageID}
				_, _, err = FormStart(ctx, d, conv, f, nil, 0)
				require.ErrorIs(t, err, ErrQuotaStopped, status)
				before := convRows(t, d, conv)
				_, err = c.begin(New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(f, 0)), conv, nil, "t2", nil)
				require.ErrorIs(t, err, ErrQuotaStopped, status)
				assert.Equal(t, before, convRows(t, d, conv), "%s: nothing was written", status)

				_, _, err = FormStart(ctx, d, conv, TurnForm{EditOf: one.OwnerID}, ptrTo("how far now?"), 0)
				require.NoError(t, err, "%s: the owner message is still edited", status)
			}
		})
	}
}

// TestEmbeddedTurn_FormOffThePathWritesNothing: an edit or a regenerate of a
// message off the active path, of the wrong role, or of a Watchman note is
// ErrNotOnBranch at the compose read and at the start, and writes nothing;
// a form in a chat with no tree, an edit with no text, a regenerate with
// text and an edit with neither text nor files are refused too.
func TestEmbeddedTurn_FormOffThePathWritesNothing(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := c.chat(t, d)
			first, second := "first", "second"
			one, err := c.begin(s, conv, &first, "t1", nil)
			require.NoError(t, err)
			require.NoError(t, one.Finalize("complete", nil))
			two, err := c.begin(s, conv, &second, "t2", nil)
			require.NoError(t, err)
			require.NoError(t, two.Finalize("complete", nil))
			ed := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{EditOf: two.OwnerID}, 0))
			edit, err := c.begin(ed, conv, ptrTo("second, better"), "t3", nil)
			require.NoError(t, err)
			require.NoError(t, edit.Finalize("complete", nil))
			res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id, client_key, parent_id)
				VALUES (?, 'assistant', 'goal reached', 'complete', 9, '', 'watchman:goal-reached:1', ?)`, conv, edit.MessageID)
			require.NoError(t, err)
			note, err := res.LastInsertId()
			require.NoError(t, err)
			_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, note, conv)
			require.NoError(t, err)

			for what, f := range map[string]TurnForm{
				"an edit off the path":      {EditOf: two.OwnerID},
				"a regenerate off the path": {RegenerateOf: two.MessageID},
				"an edit of a reply":        {EditOf: one.MessageID},
				"a regenerate of an owner":  {RegenerateOf: one.OwnerID},
				"a regenerate of a note":    {RegenerateOf: note},
				"an edit of a note":         {EditOf: note},
				"an edit of no message":     {EditOf: 9999},
			} {
				var text *string
				if f.EditOf != 0 {
					text = ptrTo("x")
				}
				_, _, err := FormStart(ctx, d, conv, f, text, 0)
				require.ErrorIs(t, err, ErrNotOnBranch, what)
				before, keys := convRows(t, d, conv), turnKeys(t, d, conv)
				_, err = c.begin(New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(f, 0)), conv, text, "t-"+what, nil)
				require.ErrorIs(t, err, ErrNotOnBranch, what)
				assert.Equal(t, before, convRows(t, d, conv), "%s: nothing was written", what)
				assert.Equal(t, keys, turnKeys(t, d, conv), "%s: no turn key", what)
				assert.Equal(t, note, leafIDOf(t, d, conv).Int64, "%s: the leaf stays", what)
			}

			for what, x := range map[string]struct {
				f    TurnForm
				text *string
				want error
			}{
				"an edit with no text":         {TurnForm{EditOf: edit.OwnerID}, nil, ErrInvalid},
				"a regenerate with text":       {TurnForm{RegenerateOf: edit.MessageID}, ptrTo("x"), ErrInvalid},
				"both forms":                   {TurnForm{EditOf: edit.OwnerID, RegenerateOf: edit.MessageID}, ptrTo("x"), ErrInvalid},
				"an edit with nothing to send": {TurnForm{EditOf: edit.OwnerID}, ptrTo(" "), ErrEditEmpty},
			} {
				_, _, err := FormStart(ctx, d, conv, x.f, x.text, 0)
				require.ErrorIs(t, err, x.want, "%s: refused at compose", what)
				before := convRows(t, d, conv)
				_, err = c.begin(New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(x.f, 0)), conv, x.text, "t-"+what, nil)
				require.ErrorIs(t, err, x.want, what)
				assert.Equal(t, before, convRows(t, d, conv), "%s: nothing was written", what)
			}
		})
	}

	t.Run("a chat with no tree", func(t *testing.T) {
		d, s, _ := newStore(t)
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', 'meeting', '1', 1, 1)`)
		require.NoError(t, err)
		conv, err := res.LastInsertId()
		require.NoError(t, err)
		one, err := s.BeginEmbedded(ctx, conv, ptrTo("hi"), "t1", "")
		require.NoError(t, err)
		_, err = New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(TurnForm{EditOf: one.OwnerID}, 0)).
			BeginEmbedded(ctx, conv, ptrTo("hi again"), "t2", "")
		require.ErrorIs(t, err, ErrInvalid)
		assert.Equal(t, 2, convRows(t, d, conv))
	})
}

// TestEmbeddedTurn_FileOnlyEditKeepsItsFiles: an edit that drops the text of
// a message with files gets rows of its own for those files (the same
// stored files; the originals stay linked to the edited message), so its
// replay, a Retry with no text and a regenerate still send them (#3014 D4b,
// codex round 1).
func TestEmbeddedTurn_FileOnlyEditKeepsItsFiles(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, file := c.chat(t, d)
			first := "first"
			one, err := c.begin(s, conv, &first, "t1", []int64{file})
			require.NoError(t, err)
			require.NoError(t, one.Finalize("complete", nil))

			form := TurnForm{EditOf: one.OwnerID}
			from, anchor, err := FormStart(ctx, d, conv, form, ptrTo(""), 0)
			require.NoError(t, err)
			ed := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor))
			edit, err := c.begin(ed, conv, ptrTo(""), "t2", nil)
			require.NoError(t, err)
			require.NoError(t, edit.Finalize("error", nil))

			var path, ownPath string
			require.NoError(t, d.QueryRow(`SELECT path FROM chat_attachments WHERE id = ?`, file).Scan(&path))
			require.NoError(t, d.QueryRow(`SELECT path FROM chat_attachments WHERE message_id = ?`, edit.OwnerID).Scan(&ownPath),
				"the edit's owner row names the files it sent")
			assert.Equal(t, path, ownPath, "the same stored file, not a copy on disk")
			var linked int64
			require.NoError(t, d.QueryRow(`SELECT message_id FROM chat_attachments WHERE id = ?`, file).Scan(&linked))
			assert.Equal(t, one.OwnerID, linked, "the original stays linked to the edited message")

			// A Retry with no text of the failed edit resends its files.
			rs := New(d, db.ChatLeaseHub, "hub-1", WithRetryWithoutText())
			var retry *EmbeddedTurn
			if name == db.OrchestratorContextType {
				retry, err = rs.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "t3", "claude", consoleAccess, edit.MessageID, nil)
			} else {
				retry, err = c.begin(rs, conv, nil, "t3", nil)
			}
			require.NoError(t, err)
			assert.Len(t, retry.Attachments, 1)
			assert.Equal(t, edit.OwnerID, parentIDOf(t, d, retry.MessageID).Int64)
		})
	}
}

// TestEmbeddedTurn_RegenerateOfALegacyRetryIsItsSibling: in a chat an older
// binary wrote, a Retry's reply was chained under the first reply (00241
// chains by id). Its regenerate hangs under the same parent as the reply it
// replaces, so the two are siblings (#3014 D4b, codex round 1).
func TestEmbeddedTurn_RegenerateOfALegacyRetryIsItsSibling(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	_, err := d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id)
		VALUES (50, ?, 'user', 'q1', 'complete', 1, 'a'), (51, ?, 'assistant', 'a1', 'complete', 2, 'a'),
		(52, ?, 'assistant', 'a1 again', 'complete', 3, 'b')`, conv, conv, conv)
	require.NoError(t, err)
	form := TurnForm{RegenerateOf: 52}
	from, anchor, err := FormStart(ctx, d, conv, form, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(50), from, "the replay walks from the owner the reply answers")
	s := New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor))
	et, err := s.BeginEmbedded(ctx, conv, nil, "t1", "claude")
	require.NoError(t, err)
	assert.Equal(t, parentIDOf(t, d, 52), parentIDOf(t, d, et.MessageID), "a sibling of the replaced reply")
	assert.Equal(t, []int64{50, 51, et.MessageID}, pathIDs(t, d, conv))
}

// TestEmbeddedTurn_EditRefusedWhenRetentionMovedItsParent: retention that
// deletes the edited message's parent between the compose and the start
// re-roots the message, so the edit would land as a root whose prompt still
// held the deleted history. The start compares the row the compose replayed
// from and refuses (ErrBranchMoved), writing nothing (#3014 D3b/D4b, codex
// round 1).
func TestEmbeddedTurn_EditRefusedWhenRetentionMovedItsParent(t *testing.T) {
	ctx := context.Background()
	d, s, _ := newStore(t)
	conv := newConsole(t, d)
	for i, text := range []string{"first", "second"} {
		et, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, ptrTo(text), "t"+text, "claude", consoleAccess, 0, nil)
		require.NoError(t, err)
		require.NoError(t, et.Finalize("complete", nil))
		if i == 0 {
			_, err = d.Exec(`UPDATE chat_messages SET created_at = 1 WHERE id IN (?, ?)`, et.OwnerID, et.MessageID)
			require.NoError(t, err)
		}
	}
	var second int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM chat_messages WHERE conversation_id = ? AND role = 'user'`, conv).Scan(&second))
	form := TurnForm{EditOf: second}
	from, anchor, err := FormStart(ctx, d, conv, form, ptrTo("second, better"), 0)
	require.NoError(t, err)
	require.NotEqual(t, db.ChatPathNone, from, "the compose replays the first turn")

	n, err := d.DeleteOrchestratorHistoryBefore(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	before, keys := convRows(t, d, conv), turnKeys(t, d, conv)
	_, err = New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor)).
		BeginOrchestratorTurnWithFiles(ctx, conv, ptrTo("second, better"), "t3", "claude", consoleAccess, 0, nil)
	require.ErrorIs(t, err, ErrBranchMoved)
	assert.Equal(t, before, convRows(t, d, conv), "nothing was written")
	assert.Equal(t, keys, turnKeys(t, d, conv), "no turn key")
}

// TestEmbeddedTurn_EditSendsItsFilesInThePrecheckOrder: an edit that adds a
// file sends the edited message's files first, then the new ones, the order
// the precheck checked (text files are inlined in that order), though the
// new file's pending row is older than the edit's copied rows (#3014 D4b,
// codex re-review 1).
func TestEmbeddedTurn_EditSendsItsFilesInThePrecheckOrder(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := c.chat(t, d)
			dir := t.TempDir()
			text := AttachmentKind{"text", "text/plain"}
			old, err := SaveAttachment(ctx, d, dir, conv, "old.txt", text, []byte("old"), 1)
			require.NoError(t, err)
			first := "first"
			one, err := c.begin(s, conv, &first, "t1", []int64{old})
			require.NoError(t, err)
			require.NoError(t, one.Finalize("complete", nil))

			added, err := SaveAttachment(ctx, d, dir, conv, "new.txt", text, []byte("new"), 2)
			require.NoError(t, err)
			form := TurnForm{EditOf: one.OwnerID}
			from, anchor, err := FormStart(ctx, d, conv, form, ptrTo("first, better"), 1)
			require.NoError(t, err)
			edit, err := c.begin(New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor)),
				conv, ptrTo("first, better"), "t2", []int64{added})
			require.NoError(t, err)
			var names []string
			for _, a := range edit.Attachments {
				names = append(names, a.Name)
			}
			assert.Equal(t, []string{"old.txt", "new.txt"}, names)
		})
	}
}

// TestEmbeddedTurn_RepeatedAttachmentIsSentOnce: an edit that names a new
// file twice sends it once and binds it once, so the files a replay reads
// back are the files the turn sent (#3014 D4b, codex re-review 2).
func TestEmbeddedTurn_RepeatedAttachmentIsSentOnce(t *testing.T) {
	ctx := context.Background()
	for name, c := range formChats(ctx) {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv, _ := c.chat(t, d)
			dir := t.TempDir()
			text := AttachmentKind{"text", "text/plain"}
			old, err := SaveAttachment(ctx, d, dir, conv, "old.txt", text, []byte("old"), 1)
			require.NoError(t, err)
			first := "first"
			one, err := c.begin(s, conv, &first, "t1", []int64{old})
			require.NoError(t, err)
			require.NoError(t, one.Finalize("complete", nil))

			added, err := SaveAttachment(ctx, d, dir, conv, "new.txt", text, []byte("new"), 2)
			require.NoError(t, err)
			form := TurnForm{EditOf: one.OwnerID}
			from, anchor, err := FormStart(ctx, d, conv, form, ptrTo("first, better"), 2)
			require.NoError(t, err)
			edit, err := c.begin(New(d, db.ChatLeaseHub, "hub-1", WithTurnForm(form, from), WithTreeAnchor(anchor)),
				conv, ptrTo("first, better"), "t2", []int64{added, added})
			require.NoError(t, err)
			sent := map[string]int{}
			for _, a := range edit.Attachments {
				sent[a.Name]++
			}
			assert.Equal(t, map[string]int{"old.txt": 1, "new.txt": 1}, sent, "each file once")
			bound := map[string]int{}
			rows, err := d.Query(`SELECT name FROM chat_attachments WHERE message_id = ?`, edit.OwnerID)
			require.NoError(t, err)
			defer rows.Close()
			for rows.Next() {
				var n string
				require.NoError(t, rows.Scan(&n))
				bound[n]++
			}
			require.NoError(t, rows.Err())
			assert.Equal(t, sent, bound, "a replay reads back what was sent")
		})
	}
}
