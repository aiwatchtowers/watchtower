package inboxfeed

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// An idea's delete takes its Discuss chat with it (DeleteIdeaTx): the
// chat's own chat-work folder goes after the commit; a live chat's folder
// stays (#2595 fix round 1, I3/P2-9).
func TestChatWorkDir_IdeaDeleteRemovesItsChatFolder(t *testing.T) {
	prev := removeChatWorkDirs
	removeChatWorkDirs = func(d *db.DB) {
		require.NoError(t, chat.RemoveOrphanChatWorkDirs(d, chat.DatabaseFile(d)))
	}
	t.Cleanup(func() { removeChatWorkDirs = prev })
	d, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO ideas (id, kind, title, essence, status, updated_at) VALUES (1, 'idea', 'Acme', 'e', 'active', '2026-11-16T07:00:00Z')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (2, 'Discuss', 'idea', '1', 1, 1)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (3, 'Other', 1, 1)`)
	require.NoError(t, err)
	file := chat.DatabaseFile(d)
	for _, c := range []int64{2, 3} {
		_, err := chat.EnsureChatWorkDir(file, c)
		require.NoError(t, err)
	}
	b, err := json.Marshal(map[string]any{"id": 1, "request_id": "idea-del-1"})
	require.NoError(t, err)
	resp := callScreen(screenTower(d, actNow, ActDeps{}), "ideas.delete", b, socket)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.NoDirExists(t, chat.ChatWorkDir(file, 2))
	assert.DirExists(t, chat.ChatWorkDir(file, 3), "a live chat keeps its folder")
}
