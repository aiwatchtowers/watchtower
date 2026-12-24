package watchmangoal

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// The proposals travel in the data block, not in the replay: a model elsewhere
// gets no result or error while a source is kept on this Mac, and no arguments
// the local model wrote.
func TestWatchmanCompose_ProposalsStayOnThisMac(t *testing.T) {
	e := newChatEnv(t)
	conv := e.b.ConversationID
	for turn, provider := range map[string]string{"local": "ollama", "cloud": "claude"} {
		_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status, provider)
			VALUES (?, 'assistant', 'ok', 1, ?, 'complete', ?)`, conv, turn, provider)
		require.NoError(t, err)
		_, err = e.d.InsertAgentAction(db.AgentAction{Tool: goalSetName, Surface: ChatSurface, ConversationID: conv, TurnID: turn, Status: "failed",
			ArgsJSON: `{"goal":"args of the ` + turn + ` turn"}`})
		require.NoError(t, err)
	}
	_, err := e.d.Exec(`UPDATE agent_actions SET result_json = '{"r":"RAW-RESULT"}', error = 'RAW-ERROR' WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	args := func() (all, answers string) {
		_, _, data := composed(t, e.d, conv, "t2", "Next", true)
		require.Len(t, data.Proposals, 2)
		for _, p := range data.Proposals {
			assert.Equal(t, "failed", p.Status)
			all += p.Args
			answers += p.Result + p.Error
		}
		return all, answers
	}
	all, answers := args()
	assert.Contains(t, all, "args of the local turn")
	assert.Contains(t, answers, "RAW-RESULT")
	assert.Contains(t, answers, "RAW-ERROR")

	chat.LeaveOutLocalTurns(conv, true)
	t.Cleanup(func() { chat.LeaveOutLocalTurns(conv, false) })
	all, answers = args()
	assert.Contains(t, all, "args of the cloud turn", "its own words")
	assert.NotContains(t, all, "args of the local turn")
	assert.Empty(t, answers)
	_, _, data := composed(t, e.d, conv, "t2", "Next", true)
	raw, err := json.Marshal(data.Proposals)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"args":""`)
}
