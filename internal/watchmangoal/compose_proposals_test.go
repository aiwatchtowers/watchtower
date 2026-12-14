package watchmangoal

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
)

// TestWatchmanCompose_EarlierProposals: the next turn says what became of
// each proposal of this chat.
func TestWatchmanCompose_EarlierProposals(t *testing.T) {
	e := newChatEnv(t)
	e.delivery = askanswer.DeliverySubmitted
	applied := e.propose(t, agentLineName, e.lineArgs())
	e.decide(t, applied)
	e.delivery = askanswer.DeliveryCannotType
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
	assert.Contains(t, data.Proposals[0].Result, askanswer.DeliverySubmitted)
	assert.Contains(t, data.Proposals[1].Error, "nothing was typed")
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
	_, prompt, _, err := Compose(context.Background(), e.d, e.b.ConversationID, "t1", "Hi", 0, false, false, nil, t.Logf)
	require.NoError(t, err)
	assert.Contains(t, prompt, `"proposals":[]`)
}
