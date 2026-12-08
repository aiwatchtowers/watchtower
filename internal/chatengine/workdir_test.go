package chatengine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// TestChatWorkDir_EngineDeleteAndDiscardRemoveTheFolder: the engine's delete
// and its discard of an untouched draft remove the chat's own chat-work
// folder after the delete committed (off the caller, once the session let
// go of it); a discard that keeps the chat keeps its folder. The folders
// sit beside the file the handle has open — here the configured
// watchtower.db is a link to a file of another name — as the session made
// them (#2595 fix round 2, codex P2-3 / opus M-C).
func TestChatWorkDir_EngineDeleteAndDiscardRemoveTheFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{})
		require.NoError(t, g.r.Close(context.Background()))
		dir, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		link := filepath.Join(dir, "watchtower.db")
		require.NoError(t, os.Symlink("real.db", link))
		d, err := db.Open(link)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		g.d, g.cfg.DB, g.cfg.DBPath = d, d, link
		g.r = g.newEngine()
		t.Cleanup(func() { _ = g.r.Close(context.Background()) })
		ws, err := chat.DatabaseFile(d)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(dir, "real.db"), ws)

		deleted, draft, kept := newConversation(t, g.d), newConversation(t, g.d), newConversation(t, g.d)
		_, err = g.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'hi', 1, 't0')`, kept)
		require.NoError(t, err)
		for _, c := range []int64{deleted, draft, kept} {
			_, err := chat.EnsureChatWorkDir(ws, c)
			require.NoError(t, err)
		}
		require.NoError(t, g.r.Manage(context.Background(), ManageRequest{Conversation: deleted, Op: ManageDelete}))
		require.NoError(t, g.r.Manage(context.Background(), ManageRequest{Conversation: draft, Op: ManageDiscard}))
		require.NoError(t, g.r.Manage(context.Background(), ManageRequest{Conversation: kept, Op: ManageDiscard}))
		synctest.Wait()
		assert.NoDirExists(t, chat.ChatWorkDir(ws, deleted))
		assert.NoDirExists(t, chat.ChatWorkDir(ws, draft))
		assert.DirExists(t, chat.ChatWorkDir(ws, kept), "a touched chat is not discarded")
	})
}
