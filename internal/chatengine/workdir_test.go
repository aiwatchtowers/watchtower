package chatengine

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
)

// TestChatWorkDir_EngineDeleteAndDiscardRemoveTheFolder: the engine's delete
// and its discard of an untouched draft remove the chat's own chat-work
// folder after the delete committed (off the caller, once the session let
// go of it); a discard that keeps the chat keeps its folder.
func TestChatWorkDir_EngineDeleteAndDiscardRemoveTheFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{})
		require.NoError(t, g.r.Close(context.Background()))
		g.cfg.DBPath = filepath.Join(t.TempDir(), "watchtower.db")
		g.r = g.newEngine()
		t.Cleanup(func() { _ = g.r.Close(context.Background()) })
		ws := filepath.Dir(g.cfg.DBPath)

		deleted, draft, kept := newConversation(t, g.d), newConversation(t, g.d), newConversation(t, g.d)
		_, err := g.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'hi', 1, 't0')`, kept)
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
