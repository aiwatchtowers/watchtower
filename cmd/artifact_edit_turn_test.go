package cmd

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// artifact_edit under the bindings a live chat really gets: the running turn
// comes from a turn file written by chat.WriteTurnFile and read by
// chat.TurnFileReader, through `ai session`'s in-process binding and
// `mcp --chat --turn-file`'s, with no static TurnID (it was refused as "the
// chat or the answer was deleted" in every live chat).
func TestArtifactEdit_TurnFileBindings(t *testing.T) {
	const turn = "turn-live"
	for name, build := range map[string]func(t *testing.T, d *db.DB, conv int64, turnFile string) tools.Binding{
		"ai session": func(_ *testing.T, d *db.DB, conv int64, turnFile string) tools.Binding {
			return sessionToolBinding(sessionWiring{database: d, conv: &db.ChatConversation{ID: conv}, turnFile: turnFile})
		},
		"mcp --chat --turn-file": func(t *testing.T, _ *db.DB, conv int64, turnFile string) tools.Binding {
			resetMCPFlags(t)
			resetMCPChatBindingFlags(t)
			mcpFlagSurface, mcpFlagConversation = "main", conv
			_, fn, err := mcpTurnBinding(true, "", turnFile)
			require.NoError(t, err)
			b, err := mcpChatBinding("", fn)
			require.NoError(t, err)
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := openMCPTestDB(t)
			conv := seedArtifactEditChat(t, d, turn)
			turnFile := filepath.Join(t.TempDir(), "turn")
			b := build(t, d, conv, turnFile)
			require.Empty(t, b.TurnID)
			reg := buildToolRegistryFor(&config.Config{ActiveWorkspace: "test-ws"}, d, true)
			args := json.RawMessage(`{"key":"q4","base_version":1,"edits":[{"old_text":"two","new_text":"TWO"}],"reason":"r"}`)

			// No turn file yet: refused, no row and no version.
			_, err := reg.Propose(context.Background(), tools.ArtifactEditTool, args, b)
			var refused *tools.ValidationError
			require.ErrorAs(t, err, &refused)
			var rows int
			require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
			assert.Zero(t, rows)

			require.NoError(t, chat.WriteTurnFile(turnFile, turn))
			rc, err := reg.Propose(context.Background(), tools.ArtifactEditTool, args, b)
			require.NoError(t, err)
			require.Equal(t, "applied", rc.Status, rc.Error)
			var version int
			var msg, answer int64
			require.NoError(t, d.QueryRow(`SELECT MAX(version) FROM chat_artifacts WHERE artifact_key = 'q4'`).Scan(&version))
			require.NoError(t, d.QueryRow(`SELECT message_id FROM chat_artifacts WHERE artifact_key = 'q4' AND version = 2`).Scan(&msg))
			require.NoError(t, d.QueryRow(`SELECT id FROM chat_messages WHERE role = 'assistant' AND turn_id = ?`, turn).Scan(&answer))
			assert.Equal(t, 2, version)
			assert.Equal(t, answer, msg)
		})
	}
}

// seedArtifactEditChat is a main chat with artifact q4 (v1, from an earlier
// answer) and a running answer of turn.
func seedArtifactEditChat(t *testing.T, d *db.DB, turn string) int64 {
	t.Helper()
	exec := func(q string, a ...any) int64 {
		res, err := d.Exec(q, a...)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	conv := exec(`INSERT INTO chat_conversations (created_at, updated_at) VALUES (1, 1)`)
	user := exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'plan', 100, 'turn-0')`, conv)
	earlier := exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, parent_id, turn_id) VALUES (?, 'assistant', 'done', 101, ?, 'turn-0')`, conv, user)
	user2 := exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, parent_id, turn_id) VALUES (?, 'user', 'change it', 102, ?, ?)`, conv, earlier, turn)
	answer := exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, parent_id, turn_id, status) VALUES (?, 'assistant', '', 103, ?, ?, 'partial')`, conv, user2, turn)
	exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, answer, conv)
	exec(`INSERT INTO chat_turn_leases (conversation_id, owner, owner_id, turn_id, started_at_ms, heartbeat_at_ms) VALUES (?, 'hub', 'h', ?, 1, 1)`, conv, turn)
	exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, meta_json, edited, created_at)
		VALUES (?, ?, 'q4', 1, 'document', 'Q4 plan', 'one'||char(10)||'two'||char(10)||'three'||char(10), '{}', 0, 100)`, conv, earlier)
	return conv
}
