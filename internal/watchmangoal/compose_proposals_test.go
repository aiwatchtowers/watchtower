package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestWatchmanCompose_EarlierProposals: the next turn says what became of
// each proposal of this chat.
func TestWatchmanCompose_EarlierProposals(t *testing.T) {
	e := newChatEnv(t)
	applied := e.propose(t, agentLineName, e.lineArgs())
	e.decide(t, applied)
	e.sendErr = errors.New("#1 is not running")
	failed := e.propose(t, agentLineName, e.lineArgs())
	e.decide(t, failed)
	rejected := e.propose(t, instructionSetName, e.instructionArgs("target", e.target))
	ok, err := e.reg.Reject(rejected)
	require.NoError(t, err)
	require.True(t, ok)
	waiting := e.propose(t, goalSetName, e.goalArgs(1))
	// Another chat's row and another surface's are not this chat's proposals.
	for _, a := range []db.AgentAction{{Surface: ChatSurface, ConversationID: e.b.ConversationID + 1}, {Surface: "main", ConversationID: e.b.ConversationID}} {
		a.Tool, a.ArgsJSON = agentLineName, "{}"
		_, err := e.d.InsertAgentAction(a)
		require.NoError(t, err)
	}

	system, _, data := composed(t, e.d, e.b.ConversationID, "t2", "Did it work?", true)
	require.Len(t, data.Proposals, 4)
	assert.Zero(t, data.ProposalsNotShown)
	var got []string
	for i, p := range data.Proposals {
		assert.Equal(t, []int64{applied, failed, rejected, waiting}[i], p.ID, "oldest first")
		got = append(got, p.Tool+" "+p.Status)
	}
	assert.Equal(t, []string{"watchman_agent_line applied", "watchman_agent_line failed",
		"watchman_instruction_set rejected", "watchman_goal_set pending"}, got)
	assert.Contains(t, data.Proposals[0].Args, "Please run the tests.")
	assert.Contains(t, data.Proposals[0].Result, `"state":"queued"`)
	assert.Contains(t, data.Proposals[1].Error, "nothing was queued")
	assert.Contains(t, system, "Only an applied one is done")
	assert.Contains(t, system, "Do not propose again what is pending")
}

// TestWatchmanCompose_ProposalsAreBounded: ten proposals with cut texts; one
// that still waits is never pushed out by newer decided ones.
func TestWatchmanCompose_ProposalsAreBounded(t *testing.T) {
	e := newChatEnv(t)
	insert := func(status, args string) int64 {
		id, err := e.d.InsertAgentAction(db.AgentAction{Tool: goalSetName, Surface: ChatSurface, ConversationID: e.b.ConversationID, Status: status, ArgsJSON: args})
		require.NoError(t, err)
		return id
	}
	waiting := insert("pending", strings.Repeat("ж", 5000))
	insert("applied", "oldest decided")
	for range 12 {
		insert("applied", "{}")
	}
	_, _, data := composed(t, e.d, e.b.ConversationID, "t1", "Hi", true)
	require.Len(t, data.Proposals, maxChatProposals)
	assert.Equal(t, 4, data.ProposalsNotShown)
	assert.Equal(t, waiting, data.Proposals[0].ID)
	assert.LessOrEqual(t, len([]rune(data.Proposals[0].Args)), maxProposalRunes+1)
}

// TestWatchmanCompose_NoProposals: an empty list, not a missing one.
func TestWatchmanCompose_NoProposals(t *testing.T) {
	e := newChatEnv(t)
	_, prompt, _, _, err := Compose(context.Background(), e.d, e.b.ConversationID, "t1", "Hi", 0, false, false, nil, nil, t.Logf)
	require.NoError(t, err)
	assert.Contains(t, prompt, `"proposals":[]`)
}

// TestWatchmanCompose_LinesSayWhatBecameOfThem: a queued line is told apart
// from a delivered one, with what it waits for (#1483).
func TestWatchmanCompose_LinesSayWhatBecameOfThem(t *testing.T) {
	e := newChatEnv(t)
	insert := func(goal int64) int64 {
		id, err := e.d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: e.wb, Kind: "message", Text: "secret words",
			GoalTargetID: sql.NullInt64{Int64: goal, Valid: true}, GoalArmed: true})
		require.NoError(t, err)
		return id
	}
	failed, delivered, waiting := insert(e.target), insert(e.target), insert(e.target)
	insert(e.target + 1000) // another goal's
	old := insert(e.target) // before this chat: an earlier goal's
	_, err := e.d.Exec(`UPDATE session_messages SET created_at = '2020-01-01T00:00:00Z' WHERE id = ?`, old)
	require.NoError(t, err)
	require.NoError(t, e.d.FailQueuedSessionMessage(t.Context(), failed, "left_goal"))
	require.NoError(t, e.d.SettleSessionMessage(t.Context(), delivered, db.SessionMessageDelivered, "", time.Now()))
	_, err = e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key) VALUES (?, 'assistant', 'n', 1, ?)`,
		e.b.ConversationID, db.WatchmanLineChatKey(waiting, "held:prompt_has_text"))
	require.NoError(t, err)
	_, err = e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key) VALUES (?, 'assistant', 'n', 1, ?)`,
		e.b.ConversationID, db.WatchmanLineChatKey(waiting, "held:agent_busy"))
	require.NoError(t, err)

	require.NoError(t, e.d.SetSessionMessageHold(t.Context(), waiting, "agent_busy"))

	system, user, data := composed(t, e.d, e.b.ConversationID, "t1", "Did it arrive?", true)
	require.Len(t, data.Lines, 3)
	assert.Equal(t, []int64{failed, delivered, waiting}, []int64{data.Lines[0].MessageID, data.Lines[1].MessageID, data.Lines[2].MessageID})
	assert.Equal(t, "left_goal", data.Lines[0].Reason)
	assert.Equal(t, "delivered", data.Lines[1].State)
	assert.Equal(t, "queued", data.Lines[2].State)
	assert.Equal(t, []string{"prompt_has_text", "agent_busy"}, data.Lines[2].HeldBy)
	assert.Empty(t, data.Lines[2].LeftPromptAt)
	assert.NotContains(t, user, "secret words")
	assert.Contains(t, system, "say queued, never sent or received")
	assert.Contains(t, system, "except delivery_unknown, unknown_after_restart and not_running")
}

// TestWatchmanData_LinesListWaitingAndFailed: a waiting line carries what
// holds it now, also before its chat was told of the hold; a failed one its
// reason and no hold.
func TestWatchmanData_LinesListWaitingAndFailed(t *testing.T) {
	e := newChatEnv(t)
	insert := func() int64 {
		id, err := e.d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: e.wb, Kind: "message", Text: "secret words",
			GoalTargetID: sql.NullInt64{Int64: e.target, Valid: true}, GoalArmed: true})
		require.NoError(t, err)
		return id
	}
	failed, waiting := insert(), insert()
	for _, id := range []int64{failed, waiting} {
		require.NoError(t, e.d.SetSessionMessageHold(t.Context(), id, "agent_busy"))
	}
	require.NoError(t, e.d.FailQueuedSessionMessage(t.Context(), failed, "not_running"))

	system, user, data := composed(t, e.d, e.b.ConversationID, "t1", "Did it arrive?", true)
	require.Len(t, data.Lines, 2)
	assert.Equal(t, []string{"failed", "not_running", ""}, []string{data.Lines[0].State, data.Lines[0].Reason, data.Lines[0].Hold})
	assert.Equal(t, []string{"queued", "", "agent_busy"}, []string{data.Lines[1].State, data.Lines[1].Reason, data.Lines[1].Hold})
	assert.Empty(t, data.Lines[1].HeldBy, "the chat was not told yet")
	assert.Contains(t, user, `"hold":"agent_busy"`)
	assert.Equal(t, 1, strings.Count(system, "Do not send the same request again while one waits; read the reason."))
}

// TestWatchmanCompose_TypedLineAndTheCap: a line typed without Return says so
// and when it left the input; the newest maxChatLines are shown, oldest first.
func TestWatchmanCompose_TypedLineAndTheCap(t *testing.T) {
	e := newChatEnv(t)
	var ids []int64
	for range maxChatLines + 2 {
		id, err := e.d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: e.wb, Kind: "message", Text: "x",
			GoalTargetID: sql.NullInt64{Int64: e.target, Valid: true}})
		require.NoError(t, err)
		ids = append(ids, id)
	}
	typed := ids[len(ids)-1]
	require.NoError(t, e.d.SettleSessionMessage(t.Context(), typed, db.SessionMessageDelivered, db.SessionMessageTypedNotSubmitted, time.Now()))
	require.NoError(t, e.d.ClearPromptFlag(t.Context(), typed, time.Now()))
	_, _, data := composed(t, e.d, e.b.ConversationID, "t1", "Hi", true)
	require.Len(t, data.Lines, maxChatLines)
	assert.Equal(t, ids[2], data.Lines[0].MessageID)
	last := data.Lines[maxChatLines-1]
	assert.Equal(t, typed, last.MessageID)
	assert.Equal(t, db.SessionMessageTypedNotSubmitted, last.Reason)
	assert.NotEmpty(t, last.LeftPromptAt)
}
