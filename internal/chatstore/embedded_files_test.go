package chatstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// TestOrchestratorTurnWithFiles_KeysAndLinks: a keyed Watchman goal chat
// turn with files records its turn key and links its pending files to the
// owner row in one transaction; a Retry refuses new files (ErrInvalid) as
// BeginEmbeddedWithFiles does, and a project console turn (which takes
// files too since #3014) naming a file pending in another chat gets
// ErrAttachmentMissing, nothing written either way.
func TestOrchestratorTurnWithFiles_KeysAndLinks(t *testing.T) {
	d, s, _ := newStore(t)
	ctx := context.Background()
	conv, file := goalChatWithFile(t, d)
	access := db.OrchestratorTurnAccess{Origin: "mac", Grants: `{"typing":true}`, SentAt: "2026-12-10T11:58:00Z"}
	text := "look at this"
	et, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, &text, "k1", "claude", access, 0, []int64{file})
	require.NoError(t, err)
	require.Len(t, et.Attachments, 1)
	rec, found, err := db.OrchestratorTurn(d, conv, "k1")
	require.NoError(t, err)
	require.True(t, found, "the keyed turn records its key")
	assert.Equal(t, db.OrchestratorTurnRecord{OwnerMessageID: et.OwnerID, Access: access}, rec)
	var linked int64
	require.NoError(t, d.QueryRow(`SELECT message_id FROM chat_attachments WHERE id = ?`, file).Scan(&linked))
	assert.Equal(t, et.OwnerID, linked)
	require.NoError(t, et.Finalize("complete", nil))

	_, more := goalChatWithFile(t, d)
	_, err = s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "k2", "claude", access, et.MessageID, []int64{more})
	require.ErrorIs(t, err, ErrInvalid)
	_, found, err = db.OrchestratorTurn(d, conv, "k2")
	require.NoError(t, err)
	assert.False(t, found, "a refused Retry records no key")

	console := newConsole(t, d)
	_, err = s.BeginOrchestratorTurnWithFiles(ctx, console, &text, "k3", "", access, 0, []int64{more})
	require.ErrorIs(t, err, ErrAttachmentMissing)
	assert.Equal(t, [][]any{{0.0, 0.0}}, rowsOf(t, d, fmt.Sprintf(
		`SELECT (SELECT COUNT(*) FROM chat_messages WHERE conversation_id = %d), (SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = %d)`,
		console, console)))
}

// TestEmbeddedTurn_SweepsStalePendingFiles: a Watchman turn deletes the
// chat's pending files attached more than seven days ago, and their files
// once no row points at them; a fresh pending file, the file the turn binds
// and another chat's stale file stay; a path another row still shares stays
// on disk. A main or other embedded chat's turn sweeps nothing.
func TestEmbeddedTurn_SweepsStalePendingFiles(t *testing.T) {
	d, s, clock := newStore(t)
	ctx := context.Background()
	root := t.TempDir()
	now := float64(clock.now().Unix())
	stale, fresh := now-stalePendingAge.Seconds()-1, now-60
	conv, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '7', 1, 1)`,
		db.WatchmanGoalContextType)
	require.NoError(t, err)
	goal, _ := conv.LastInsertId()
	other, _ := goalChatWithFile(t, d)
	n := 0
	save := func(c int64, at float64) (int64, string) {
		n++ // distinct bytes: equal bytes of one chat share a file
		id, err := SaveAttachment(ctx, d, root, c, "a.png", AttachmentKind{"image", "image/png"}, []byte(fmt.Sprint("png", n)), at)
		require.NoError(t, err)
		var p string
		require.NoError(t, d.QueryRow(`SELECT path FROM chat_attachments WHERE id = ?`, id).Scan(&p))
		return id, p
	}
	oldID, oldPath := save(goal, stale)
	sharedID, sharedPath := save(goal, stale)
	_, err = d.Exec(`INSERT INTO chat_attachments (conversation_id, name, mime, size, path, sha256, created_at)
		VALUES (?, 'b.png', 'image/png', 3, ?, 'x', ?)`, other, sharedPath, fresh)
	require.NoError(t, err)
	boundID, boundPath := save(goal, stale)
	freshID, _ := save(goal, fresh)
	otherStaleID, _ := save(other, stale)

	text := "look"
	et, err := s.BeginEmbeddedWithFiles(ctx, goal, &text, "t1", "claude", []int64{boundID})
	require.NoError(t, err)
	exists := func(id int64) bool {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE id = ?`, id).Scan(&n))
		return n == 1
	}
	assert.False(t, exists(oldID))
	assert.False(t, exists(sharedID))
	assert.True(t, exists(boundID) && exists(freshID) && exists(otherStaleID))
	assert.NoFileExists(t, oldPath)
	assert.FileExists(t, sharedPath, "another row still points at it")
	assert.FileExists(t, boundPath)
	require.Len(t, et.Attachments, 1)
}

// TestEmbeddedTurn_RemovesGoneChatsFolders: after a Watchman turn's sweep
// commits, a <root>/conversations/<id> folder whose chat is gone (a file
// saved while the chat was deleted, or a chat cleared with its target)
// goes; the folder of a live chat, of an id never given yet, a non-numeric
// name, a zero-padded id and a link to a gone chat's id all stay, and the
// link's target is never followed.
func TestEmbeddedTurn_RemovesGoneChatsFolders(t *testing.T) {
	d, s, _ := newStore(t)
	ctx := context.Background()
	root := filesRoot(ctx, d)
	require.NotEmpty(t, root)
	conv, file := goalChatWithFile(t, d)
	gone, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '8', 1, 1)`,
		db.WatchmanGoalContextType)
	require.NoError(t, err)
	goneID, _ := gone.LastInsertId()
	_, err = d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, goneID)
	require.NoError(t, err)

	dirs := filepath.Join(root, "conversations")
	mk := func(name string) string {
		p := filepath.Join(dirs, name)
		require.NoError(t, os.MkdirAll(p, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(p, "f.png"), []byte("x"), 0o600))
		return p
	}
	goneDir, liveDir := mk(fmt.Sprint(goneID)), mk(fmt.Sprint(conv))
	futureDir, oddDir, paddedDir := mk(fmt.Sprint(goneID+50)), mk("notes"), mk(fmt.Sprintf("0%d", goneID))
	outside := filepath.Join(t.TempDir(), "elsewhere")
	require.NoError(t, os.MkdirAll(outside, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600))
	_, err = d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM chat_conversations WHERE id = (SELECT MAX(id) FROM chat_conversations)`)
	require.NoError(t, err)
	var linkID int64
	require.NoError(t, d.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'chat_conversations'`).Scan(&linkID))
	link := filepath.Join(dirs, fmt.Sprint(linkID))
	require.NoError(t, os.Symlink(outside, link))

	text := "look"
	_, err = s.BeginEmbeddedWithFiles(ctx, conv, &text, "t1", "claude", []int64{file})
	require.NoError(t, err)
	assert.NoDirExists(t, goneDir)
	for _, kept := range []string{liveDir, futureDir, oddDir, paddedDir} {
		assert.DirExists(t, kept)
	}
	_, err = os.Lstat(link)
	assert.NoError(t, err, "a link stays")
	assert.FileExists(t, filepath.Join(outside, "keep"), "a link is never followed")
}

// consoleChatWithFiles is a project console chat and n pending files of it
// (distinct bytes, attached at `at`), saved under the store's files root.
func consoleChatWithFiles(t *testing.T, d *db.DB, n int, at float64) (conv int64, files []int64) {
	t.Helper()
	conv = newConsole(t, d)
	root := filesRoot(context.Background(), d)
	require.NotEmpty(t, root)
	for i := range n {
		id, err := SaveAttachment(context.Background(), d, root, conv, fmt.Sprintf("shot-%d.png", i),
			AttachmentKind{"image", "image/png"}, []byte(fmt.Sprint("png", i)), at)
		require.NoError(t, err)
		files = append(files, id)
	}
	return conv, files
}

// countOf is query's one integer answer.
func countOf(t *testing.T, d *db.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, d.QueryRow(query, args...).Scan(&n), query)
	return n
}

// consoleAccess is a Mac console turn's access.
var consoleAccess = db.OrchestratorTurnAccess{Origin: "mac"}

// TestEmbeddedTurn_ConsoleFilesBoundToTheOwnerRow: a project console turn
// binds its pending files to the owner row in the start transaction, the
// way a goal turn does (#3014 A1), and hands them to the run.
func TestEmbeddedTurn_ConsoleFilesBoundToTheOwnerRow(t *testing.T) {
	d, s, clock := newStore(t)
	conv, files := consoleChatWithFiles(t, d, 2, float64(clock.now().Unix()))
	text := "look at these"
	et, err := s.BeginOrchestratorTurnWithFiles(context.Background(), conv, &text, "mac-1", "claude", consoleAccess, 0, files)
	require.NoError(t, err)
	require.Len(t, et.Attachments, 2)
	assert.Equal(t, "shot-0.png", et.Attachments[0].Name)
	assert.Equal(t, "shot-1.png", et.Attachments[1].Name)
	var bound int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE message_id = ?`, et.OwnerID).Scan(&bound))
	assert.Equal(t, 2, bound)
	_, found, err := db.OrchestratorTurn(d, conv, "mac-1")
	require.NoError(t, err)
	assert.True(t, found, "the turn key is recorded with the files")

	// Files need a new owner message: a Retry carries none of its own.
	_, err = s.BeginOrchestratorTurnWithFiles(context.Background(), conv, nil, "retry-1", "", consoleAccess, et.MessageID, files)
	require.ErrorIs(t, err, ErrInvalid)
}

// TestEmbeddedTurn_ConsoleForeignFileWritesNothing: an id that is a file of
// another chat (or no file at all) fails the console turn's start with
// ErrAttachmentMissing: no row, no key, the files stay where they were.
func TestEmbeddedTurn_ConsoleForeignFileWritesNothing(t *testing.T) {
	d, s, clock := newStore(t)
	conv, files := consoleChatWithFiles(t, d, 1, float64(clock.now().Unix()))
	_, foreign := goalChatWithFile(t, d)
	text := "look"
	for name, ids := range map[string][]int64{"another chat's file": {files[0], foreign}, "a missing id": {999}} {
		_, err := s.BeginOrchestratorTurnWithFiles(context.Background(), conv, &text, "mac-"+name, "", consoleAccess, 0, ids)
		require.ErrorIs(t, err, ErrAttachmentMissing, name)
	}
	assert.Zero(t, countOf(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv))
	assert.Zero(t, countOf(t, d, `SELECT COUNT(*) FROM orchestrator_turns`))
	assert.Equal(t, int64(2), countOf(t, d, `SELECT COUNT(*) FROM chat_attachments WHERE message_id IS NULL`))
}

// TestEmbeddedTurn_ConsoleRetryResendsTheFiles: a console Retry (no owner
// text) resends the files of the owner message whose reply it retries —
// not the newest owner message's.
func TestEmbeddedTurn_ConsoleRetryResendsTheFiles(t *testing.T) {
	d, s, clock := newStore(t)
	ctx := context.Background()
	conv, files := consoleChatWithFiles(t, d, 2, float64(clock.now().Unix()))
	first, second := "first", "second"
	one, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, &first, "mac-1", "", consoleAccess, 0, files[:1])
	require.NoError(t, err)
	require.NoError(t, one.Finalize("error", nil))
	two, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, &second, "mac-2", "", consoleAccess, 0, files[1:])
	require.NoError(t, err)
	require.NoError(t, two.Finalize("error", nil))

	retry, err := s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "retry-1", "", consoleAccess, one.MessageID, nil)
	require.NoError(t, err)
	require.Len(t, retry.Attachments, 1)
	assert.Equal(t, one.Attachments[0].Path, retry.Attachments[0].Path)
	require.NoError(t, retry.Finalize("complete", nil))

	retry, err = s.BeginOrchestratorTurnWithFiles(ctx, conv, nil, "retry-2", "", consoleAccess, two.MessageID, nil)
	require.NoError(t, err)
	require.Len(t, retry.Attachments, 1)
	assert.Equal(t, two.Attachments[0].Path, retry.Attachments[0].Path)
}

// TestEmbeddedTurn_ConsoleFailedStartLeavesFilesPending: a console start
// that fails after binding (before its commit) rolls the bind back: no
// owner row, the files still pending for the next send.
func TestEmbeddedTurn_ConsoleFailedStartLeavesFilesPending(t *testing.T) {
	d, s, clock := newStore(t)
	conv, files := consoleChatWithFiles(t, d, 2, float64(clock.now().Unix()))
	_, err := d.Exec(`CREATE TRIGGER fail_reply BEFORE INSERT ON chat_messages WHEN NEW.role = 'assistant'
		BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)
	text := "look"
	_, err = s.BeginOrchestratorTurnWithFiles(context.Background(), conv, &text, "mac-1", "", consoleAccess, 0, files)
	require.Error(t, err)
	assert.Zero(t, countOf(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv))
	assert.Equal(t, int64(2), countOf(t, d, `SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ? AND message_id IS NULL`, conv))
}

// TestSweep_ConsolePendingOlderThanAWeek: a console turn sweeps the chat's
// pending files attached more than seven days ago (a phone upload never
// sent), and their files; a fresh pending file stays.
func TestSweep_ConsolePendingOlderThanAWeek(t *testing.T) {
	d, s, clock := newStore(t)
	now := float64(clock.now().Unix())
	conv, stale := consoleChatWithFiles(t, d, 1, now-stalePendingAge.Seconds()-1)
	var stalePath string
	require.NoError(t, d.QueryRow(`SELECT path FROM chat_attachments WHERE id = ?`, stale[0]).Scan(&stalePath))
	fresh, err := SaveAttachment(context.Background(), d, filesRoot(context.Background(), d), conv, "new.png",
		AttachmentKind{"image", "image/png"}, []byte("fresh"), now-60)
	require.NoError(t, err)

	text := "hi"
	_, err = s.BeginOrchestratorTurnWithFiles(context.Background(), conv, &text, "mac-1", "", consoleAccess, 0, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(1), countOf(t, d, `SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ?`, conv))
	assert.Equal(t, fresh, countOf(t, d, `SELECT id FROM chat_attachments WHERE conversation_id = ?`, conv))
	assert.NoFileExists(t, stalePath)
}
