package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	internalmcp "watchtower/internal/mcp"
	"watchtower/internal/tools"
)

// TGT-BRIEF-03: the arguments a chat starts its tools' server with carry the
// chat's number, and the server finds that chat's open brainstorm by it: a
// call of a tool the owner trusts waits for Approve there. In a target's chat
// with no brainstorm the same call runs.
func TestMCPChat_BrainstormWaitsForApproveByTheConversationFlag(t *testing.T) {
	pinConfigDefault(t)
	turnFile := filepath.Join(t.TempDir(), "turn")
	require.NoError(t, os.WriteFile(turnFile, []byte("t1"), 0o600))

	for name, argsOf := range map[string]func(*testing.T, int64) []string{
		"ai query": func(t *testing.T, conv int64) []string {
			setAIChatFlags(t, "target", conv, "t1", "target", "7")
			return chatMCPArgs()
		},
		"ai session": func(_ *testing.T, conv int64) []string {
			return sessionMCPArgs("target", &db.ChatConversation{ID: conv, ContextType: "target", ContextID: "7"}, turnFile, 0)
		},
	} {
		for _, tc := range []struct{ mark, others, status, trust string }{
			{mark: "open", others: "", status: "pending", trust: "ask"},
			{mark: "", others: "open", status: "applied", trust: "execute"},
		} {
			t.Run(name+" mark="+strconv.Quote(tc.mark), func(t *testing.T) {
				database := openMCPTestDB(t)
				require.NoError(t, database.SetToolTrust("create_target", "target", string(tools.TrustExecute)))
				// The same target's chats before and after it have the other mark.
				var conv int64
				for i, mark := range []string{tc.others, tc.mark, tc.others} {
					res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at, brainstorm)
						VALUES ('Chat', 'target', '7', 1, 1, ?)`, mark)
					require.NoError(t, err)
					if i == 1 {
						conv, err = res.LastInsertId()
						require.NoError(t, err)
					}
				}

				ls := chatServerFrom(t, database, argsOf(t, conv))
				text, isErr, err := ls.Call(context.Background(), "create_target", map[string]any{"text": "Follow up", "reason": "agent"})
				require.NoError(t, err)
				require.False(t, isErr, text)

				rows, err := database.ListAgentActions(db.AgentActionFilter{})
				require.NoError(t, err)
				require.Len(t, rows, 1)
				assert.Equal(t, conv, rows[0].ConversationID)
				assert.Equal(t, tc.status, rows[0].Status)
				assert.Equal(t, tc.trust, rows[0].TrustAtCreate)
				var targets int
				require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM targets`).Scan(&targets))
				assert.Equal(t, tc.status == "applied", targets == 1, "%d targets", targets)
			})
		}
	}
}

// chatServerFrom starts the chat server from args the way a provider does
// (`watchtower mcp <args>`) and connects to it.
func chatServerFrom(t *testing.T, database *db.DB, args []string) *internalmcp.LocalSession {
	t.Helper()
	resetMCPFlags(t)
	t.Cleanup(func() { resetSetFlags(mcpCmd) }) // or a later `mcp` run finds them set
	require.NoError(t, mcpCmd.Flags().Parse(args))
	turn, turnFunc, err := mcpTurnBinding(mcpFlagChat, mcpFlagTurn, mcpFlagTurnFile)
	require.NoError(t, err)
	opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, turn, turnFunc)
	require.NoError(t, err)
	_, ls := localToolNames(t, database, opts)
	return ls
}
