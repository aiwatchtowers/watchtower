package watchmangoal

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// Ask #2543: under the trust migration 00234 seeds, the chat's three tools
// act inside the call, without a card.

// acted proposes tool and requires it applied at once; it returns the row's
// result.
func (e *chatEnv) acted(t *testing.T, tool string, args map[string]any) map[string]any {
	t.Helper()
	rc, err := e.try(t, tool, args)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	row, err := e.d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &out))
	return out
}

func TestWatchmanChatActions_ActWithoutACard(t *testing.T) {
	e := newActingChatEnv(t)
	e.acted(t, agentLineName, e.lineArgs())
	e.acted(t, instructionSetName, e.instructionArgs("target", e.target))
	e.acted(t, goalSetName, e.goalArgs(1))
	assert.Equal(t, []string{fmt.Sprintf("%d:Please run the tests.", e.session)}, e.lines)
	assert.Equal(t, "be careful", e.instruction(t, "target", e.target))
	assert.Equal(t, 2, get(t, e.d, e.target).Revision)
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM agent_actions WHERE status <> 'applied'`), "no card waits")
}

func TestInstructionSet_ResultCarriesPrevious(t *testing.T) {
	e := newActingChatEnv(t)
	got := e.acted(t, instructionSetName, e.instructionArgs("session", e.session))
	assert.Equal(t, "", got["previous"], "nothing was replaced")
	require.NoError(t, e.d.SetWatchmanInstruction("session", e.session, "the owner's own"))
	args := e.instructionArgs("session", e.session)
	args["text"] = "be quick"
	got = e.acted(t, instructionSetName, args)
	assert.Equal(t, "the owner's own", got["previous"], "the text it replaced, for an undo by hand")
	assert.Equal(t, "be quick", e.instruction(t, "session", e.session))
}

func TestGoalSet_ResultCarriesPrevious(t *testing.T) {
	e := newActingChatEnv(t)
	got := e.acted(t, goalSetName, e.goalArgs(1))
	assert.Equal(t, map[string]any{"goal": "ship it", "criteria": []any{"tests pass"}}, got["previous"])
	assert.EqualValues(t, 2, got["revision"])
	g := get(t, e.d, e.target)
	assert.Equal(t, "ship it faster", g.Goal)
	assert.Equal(t, "owner_chat", g.UpdatedBy)
}

// TestGoalSet_CASStillRefusesAChangedGoal: the owner edits the goal in the app
// between the call's scope check and its write. The owner wins: the call
// fails with "Goal changed — ask again" and the goal stays the owner's.
func TestGoalSet_CASStillRefusesAChangedGoal(t *testing.T) {
	e := newActingChatEnv(t)
	tool, ok := e.reg.Get(goalSetName)
	require.True(t, ok)
	// The call checks its scope when proposed and again right before the
	// write; the owner's edit lands after the second check passed.
	scope, checks := tool.Scope, 0
	tool.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
		require.NoError(t, scope(ctx, d, raw, b), "the check passes")
		if checks++; checks == 2 {
			mustSet(t, e.d, e.target, 1, "the owner's own")
		}
		return nil
	}
	rc, err := e.try(t, goalSetName, e.goalArgs(1))
	require.NoError(t, err)
	require.Equal(t, 2, checks)
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, "Goal changed — ask again", rc.Error)
	g := get(t, e.d, e.target)
	assert.Equal(t, 2, g.Revision)
	assert.Equal(t, []string{"the owner's own"}, texts(g))
}
