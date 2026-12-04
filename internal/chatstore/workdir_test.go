package chatstore

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/tower/api"
)

// inlineWorkDirRemoval runs removeWorkDirs on the caller's goroutine for t.
func inlineWorkDirRemoval(t *testing.T) {
	t.Helper()
	prev := removeWorkDirs
	removeWorkDirs = func(ws string, convs []int64) {
		for _, c := range convs {
			require.NoError(t, chat.RemoveChatWorkDir(ws, c))
		}
	}
	t.Cleanup(func() { removeWorkDirs = prev })
}

// TestChatWorkDir_DeleteCommandsRemoveTheFolder: every tower command that
// deletes a conversation removes its own chat-work folder after the commit
// — chat.delete, the draft rekey that replaces an empty chat, and the empty
// code questions' clean-up — and a refused delete keeps it.
func TestChatWorkDir_DeleteCommandsRemoveTheFolder(t *testing.T) {
	inlineWorkDirRemoval(t)
	tw, d, _ := chatTower(t)
	ws := dbDir(context.Background(), d)
	require.NotEmpty(t, ws)
	for _, row := range []string{
		`(2, 'T', 'target', '7', 1, 1)`,               // chat.delete
		`(3, 'Old', 'automation', 'acme', 1, 1)`,      // replaced by the draft
		`(4, 'Draft', 'automation_draft', 'd', 1, 1)`, // the draft
		`(5, 'Q', 'code_question', '9:x', 1, 1)`,      // an empty code question
	} {
		_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at) VALUES ` + row)
		require.NoError(t, err)
	}
	for _, c := range []int64{2, 3, 4, 5} {
		_, err := chat.EnsureChatWorkDir(ws, c)
		require.NoError(t, err)
	}

	resp := callChat(t, tw, "chat.delete", "d1", json.RawMessage(`{"conversation_id":2,"context_type":"track"}`), "socket")
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.DirExists(t, chat.ChatWorkDir(ws, 2), "a refused delete keeps the folder")
	resp = callChat(t, tw, "chat.delete", "d2", json.RawMessage(`{"conversation_id":2,"context_type":"target"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.NoDirExists(t, chat.ChatWorkDir(ws, 2))

	resp = callChat(t, tw, "chat.context", "c1",
		json.RawMessage(`{"conversation_id":4,"context_type":"automation","context_id":"acme"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.NoDirExists(t, chat.ChatWorkDir(ws, 3), "the empty chat the draft replaced")
	assert.DirExists(t, chat.ChatWorkDir(ws, 4), "the draft lives on")

	resp = callChat(t, tw, "chat.code_question.delete_empty", "q1",
		json.RawMessage(`{"workbench_id":9,"created_before":2}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.NoDirExists(t, chat.ChatWorkDir(ws, 5))
}
