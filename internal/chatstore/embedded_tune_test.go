package chatstore

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/tower/api"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func titleOf(t *testing.T, d *db.DB, conv int64) string {
	t.Helper()
	var title string
	require.NoError(t, d.QueryRow(`SELECT title FROM chat_conversations WHERE id = ?`, conv).Scan(&title))
	return title
}

// TestEmbeddedTurn_ComposedCompleteSetsAnEmptyTitle: a composed turn
// (TitleIfEmpty) that ends complete titles an untitled chat from its first
// owner line, newlines joined, 60 characters — TuningChatSurface's
// setTitleIfEmpty rule. A turn that is not composed titles nothing.
func TestEmbeddedTurn_ComposedCompleteSetsAnEmptyTitle(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newEmbeddedConversation(t, d)
	first := "  Make the brief\nquieter\n\nplease  "
	plain, err := s.BeginEmbedded(context.Background(), conv, &first, "t1", "")
	require.NoError(t, err)
	require.NoError(t, plain.Finalize(StatusComplete, nil))
	assert.Empty(t, titleOf(t, d, conv), "a turn that is not composed titles nothing")

	next := "Second message"
	et, err := s.BeginEmbedded(context.Background(), conv, &next, "t2", "")
	require.NoError(t, err)
	et.TitleIfEmpty = true
	require.NoError(t, et.Finalize(StatusComplete, nil))
	assert.Equal(t, "Make the brief quieter please", titleOf(t, d, conv), "the first owner line, not this turn's")

	long := strings.Repeat("é", 70)
	conv2 := newEmbeddedConversation(t, d)
	et2, err := s.BeginEmbedded(context.Background(), conv2, &long, "t1", "")
	require.NoError(t, err)
	et2.TitleIfEmpty = true
	require.NoError(t, et2.Finalize(StatusComplete, nil))
	assert.Equal(t, strings.Repeat("é", 60), titleOf(t, d, conv2), "cut at 60 characters")

	// A decomposed é (e + U+0301) is one character of two code points, and
	// a flag one of two: the cut counts characters, as Swift's prefix does.
	decomposed := strings.Repeat("e\u0301", 59) + "🇫🇷" + "tail"
	conv3 := newEmbeddedConversation(t, d)
	et3, err := s.BeginEmbedded(context.Background(), conv3, &decomposed, "t1", "")
	require.NoError(t, err)
	et3.TitleIfEmpty = true
	require.NoError(t, et3.Finalize(StatusComplete, nil))
	assert.Equal(t, strings.Repeat("e\u0301", 59)+"🇫🇷", titleOf(t, d, conv3), "60 grapheme clusters, not 60 runes")
}

// TestEmbeddedTurn_TitleKeptWhenSet: a chat that has a title keeps it.
func TestEmbeddedTurn_TitleKeptWhenSet(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newEmbeddedConversation(t, d)
	_, err := d.Exec(`UPDATE chat_conversations SET title = 'Mine' WHERE id = ?`, conv)
	require.NoError(t, err)
	text := "Make it quieter"
	et, err := s.BeginEmbedded(context.Background(), conv, &text, "t1", "")
	require.NoError(t, err)
	et.TitleIfEmpty = true
	require.NoError(t, et.Finalize(StatusComplete, nil))
	assert.Equal(t, "Mine", titleOf(t, d, conv))
}

// TestEmbeddedTurn_EveryEndTitlesAnEmptyChat: a composed turn titles an
// untitled chat from its first owner line on every end — complete, error or
// stopped (partial) — as the Mac's Tune panel titled after each turn, so a
// first turn that failed still names the chat. Only an empty title is
// written, and a failed or stopped end still does not count as activity
// (updated_at, TestEmbeddedTurn_OnlyACompletedReplyTouchesTheConversation).
func TestEmbeddedTurn_EveryEndTitlesAnEmptyChat(t *testing.T) {
	d, s, _ := newStore(t)
	updatedAt := func(conv int64) float64 {
		var at float64
		require.NoError(t, d.QueryRow(`SELECT updated_at FROM chat_conversations WHERE id = ?`, conv).Scan(&at))
		return at
	}
	text := "Make it quieter"

	failedConv := newEmbeddedConversation(t, d)
	_, err := d.Exec(`UPDATE chat_conversations SET updated_at = 1 WHERE id = ?`, failedConv)
	require.NoError(t, err)
	failed, err := s.BeginEmbedded(context.Background(), failedConv, &text, "t1", "")
	require.NoError(t, err)
	failed.TitleIfEmpty = true
	require.NoError(t, failed.Apply(chat.Event{Type: chat.EventError, TurnID: "t1", Code: chat.CodeInternal, Message: "x"}))
	assert.Equal(t, "Make it quieter", titleOf(t, d, failedConv), "an error end titles the chat")
	assert.InDelta(t, 1, updatedAt(failedConv), 0, "a failed reply is still not activity")

	stoppedConv := newEmbeddedConversation(t, d)
	stopped, err := s.BeginEmbedded(context.Background(), stoppedConv, &text, "t1", "")
	require.NoError(t, err)
	stopped.TitleIfEmpty = true
	require.NoError(t, stopped.Finalize(StatusPartial, nil))
	assert.Equal(t, "Make it quieter", titleOf(t, d, stoppedConv), "a stopped end titles the chat")

	// A hidden turn on a chat with no owner row titles nothing.
	hiddenConv := newEmbeddedConversation(t, d)
	hidden, err := s.BeginEmbedded(context.Background(), hiddenConv, nil, "t1", "")
	require.NoError(t, err)
	hidden.TitleIfEmpty = true
	require.NoError(t, hidden.Finalize(StatusPartial, nil))
	assert.Empty(t, titleOf(t, d, hiddenConv))
}

// TestEmbeddedTurnExists: a row with the turn id in the conversation, the
// owner's or the reply's, is found; another conversation's is not.
func TestEmbeddedTurnExists(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newEmbeddedConversation(t, d)
	other := newEmbeddedConversation(t, d)
	_, err := s.BeginEmbedded(context.Background(), conv, nil, "hub-k", "")
	require.NoError(t, err)
	found, err := EmbeddedTurnExists(context.Background(), d, conv, "hub-k")
	require.NoError(t, err)
	assert.True(t, found, "the reply row alone (a Retry) is the turn")
	found, err = EmbeddedTurnExists(context.Background(), d, other, "hub-k")
	require.NoError(t, err)
	assert.False(t, found)
}

// TestChatDelete_RemovesTheTuneLockFileAfterCommit: deleting an Inbox Tune
// chat removes its turn lock file (chat_turns/<conversation>.lock) once the
// delete committed; a refused delete and another chat type's keep theirs.
func TestChatDelete_RemovesTheTuneLockFileAfterCommit(t *testing.T) {
	tw, d, _ := chatTower(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (2, 'T', 'target', '7', 1, 1), (3, '', 'inbox_tuning', '1', 1, 1)`)
	require.NoError(t, err)
	var file string
	require.NoError(t, d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file))
	dbDir := filepath.Dir(file)
	tune, target := TurnLockPath(dbDir, 3), TurnLockPath(dbDir, 2)
	assert.Equal(t, filepath.Join(dbDir, "chat_turns", "3.lock"), tune)
	require.NoError(t, os.MkdirAll(filepath.Dir(tune), 0o700))
	require.NoError(t, os.WriteFile(tune, nil, 0o600))
	require.NoError(t, os.WriteFile(target, nil, 0o600))

	resp := callChat(t, tw, "chat.delete", "d1", json.RawMessage(`{"conversation_id":3,"context_type":"target"}`), "socket")
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.FileExists(t, tune, "a refused delete keeps the lock file")

	resp = callChat(t, tw, "chat.delete", "d2", json.RawMessage(`{"conversation_id":3,"context_type":"inbox_tuning"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.NoFileExists(t, tune)

	resp = callChat(t, tw, "chat.delete", "d3", json.RawMessage(`{"conversation_id":2,"context_type":"target"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.FileExists(t, target, "only a Tune chat has a turn lock")
}

// TestChatDelete_RemovesTheWatchmanLockFile: a goal's chat is composed too.
func TestChatDelete_RemovesTheWatchmanLockFile(t *testing.T) {
	tw, d, _ := chatTower(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (3, '', 'watchman_goal', '7', 1, 1)`)
	require.NoError(t, err)
	var file string
	require.NoError(t, d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file))
	lock := TurnLockPath(filepath.Dir(file), 3)
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o700))
	require.NoError(t, os.WriteFile(lock, nil, 0o600))
	resp := callChat(t, tw, "chat.delete", "d1", json.RawMessage(`{"conversation_id":3,"context_type":"watchman_goal"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.NoFileExists(t, lock)
}

// TestTurnLockPathFor_ResolvesASymlinkedFile: a database reached through a
// symlinked file (or folder) names the lock beside the real file.
func TestTurnLockPathFor_ResolvesASymlinkedFile(t *testing.T) {
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	file := filepath.Join(realDir, "wt.db")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	link := filepath.Join(t.TempDir(), "wt.db")
	require.NoError(t, os.Symlink(file, link))
	want := TurnLockPath(realDir, 7)
	for _, p := range []string{file, link} {
		got, err := TurnLockPathFor(p, 7)
		require.NoError(t, err)
		assert.Equal(t, want, got, p)
	}
	_, err = TurnLockPathFor(filepath.Join(realDir, "missing.db"), 7)
	assert.Error(t, err)
}

// TestChatDelete_LockRemovalFailureLogsNoPath: a lock file that cannot be
// removed is logged with the chat id and an error class, never the
// workspace path the error names (FILES-01).
func TestChatDelete_LockRemovalFailureLogsNoPath(t *testing.T) {
	tw, d, _ := chatTower(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (3, '', 'inbox_tuning', '1', 1, 1)`)
	require.NoError(t, err)
	var file string
	require.NoError(t, d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file))
	lock, err := TurnLockPathFor(file, 3)
	require.NoError(t, err)
	// A non-empty folder where the lock file goes: os.Remove fails.
	require.NoError(t, os.MkdirAll(filepath.Join(lock, "x"), 0o700))
	var logged bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

	resp := callChat(t, tw, "chat.delete", "d1", json.RawMessage(`{"conversation_id":3,"context_type":"inbox_tuning"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	out := logged.String()
	assert.Contains(t, out, "chat 3 deleted, its turn lock file was not removed (other)")
	assert.NotContains(t, out, filepath.Dir(file), "no workspace path")
	assert.NotContains(t, out, "chat_turns")
}

// TestNewestTuneReply_BothOrders: the newest reply by the chat's own order
// (created_at, then id) and by id, from one read, even when ids and times
// disagree; a Tune chat with no reply is found with zeros, a gone or
// non-Tune chat is not found.
func TestNewestTuneReply_BothOrders(t *testing.T) {
	d, _, _ := newStore(t)
	tuneChat := func() int64 {
		var id int64
		require.NoError(t, d.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
			VALUES ('', 'inbox_tuning', '3', 1, 1) RETURNING id`).Scan(&id))
		return id
	}
	conv := tuneChat()
	var later, earlier int64
	require.NoError(t, d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id)
		VALUES (?, 'assistant', 'later', 'complete', 20, 'a') RETURNING id`, conv).Scan(&later))
	require.NoError(t, d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id)
		VALUES (?, 'assistant', 'earlier', 'complete', 10, 'b') RETURNING id`, conv).Scan(&earlier))
	require.Greater(t, earlier, later, "the ids disagree with the times")
	got, found, err := NewestTuneReply(context.Background(), d, conv)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, TuneNewestReply{ByOrder: later, MaxID: earlier}, got)

	empty := tuneChat()
	got, found, err = NewestTuneReply(context.Background(), d, empty)
	require.NoError(t, err)
	assert.True(t, found, "a Tune chat with no reply exists")
	assert.Zero(t, got)

	_, found, err = NewestTuneReply(context.Background(), d, 9999)
	require.NoError(t, err)
	assert.False(t, found, "a gone chat is missing, not empty")
	_, found, err = NewestTuneReply(context.Background(), d, newEmbeddedConversation(t, d))
	require.NoError(t, err)
	assert.False(t, found, "another surface's chat is not a Tune chat")
}

// A decision line or a goal's report written after the newest reply leaves a
// Retry of that reply valid.
func TestNewestReply_SkipsWatchmanNotes(t *testing.T) {
	d, _, _ := newStore(t)
	var conv, reply int64
	require.NoError(t, d.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'inbox_tuning', '3', 1, 1) RETURNING id`).Scan(&conv))
	require.NoError(t, d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id, client_key)
		VALUES (?, 'assistant', 'reply', 'complete', 10, 'a', 'phone-1') RETURNING id`, conv).Scan(&reply))
	for i, key := range []string{db.WatchmanItemChatKey(7), db.WatchmanChatKeyPrefix + "reached:1:2"} {
		_, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
			VALUES (?, 'assistant', 'note', ?, '', ?)`, conv, 20+i, key)
		require.NoError(t, err)
	}
	got, found, err := NewestTuneReply(context.Background(), d, conv)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, TuneNewestReply{ByOrder: reply, MaxID: reply}, got)
}
