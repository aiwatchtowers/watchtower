package watchmangoal

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

func (e *chatEnv) capArgs(rule any) map[string]any {
	args := e.instructionArgs("target", e.target)
	args["text"], args["merge_cap"] = "", rule
	return args
}

func (e *chatEnv) mergeCap(t *testing.T) string {
	t.Helper()
	r, err := e.d.WatchmanGoalMergeRule(context.Background(), e.target)
	require.NoError(t, err)
	return r.Cap
}

// ownerSets is the owner's own write, as the panel's menu makes it.
func (e *chatEnv) ownerSets(t *testing.T, rule string) {
	t.Helper()
	_, err := e.d.SetWatchmanMergeCap(context.Background(), e.target, rule)
	require.NoError(t, err)
}

// TestMergeCap_WatchmanNarrowsOnlyInTheOwnersTurn (spec
// 2026-12-29-watchman-manager §5.8): in the owner's turn Watchman makes the
// goal's merge rule narrower at once; a wider or an empty one is refused and
// writes nothing; in a check-in the call is a card.
func TestMergeCap_WatchmanNarrowsOnlyInTheOwnersTurn(t *testing.T) {
	t.Run("the owner's turn narrows at once", func(t *testing.T) {
		e := newActingChatEnv(t)
		require.NoError(t, e.d.SetWatchmanInstruction("target", e.target, "the owner's own"))
		got := e.acted(t, instructionSetName, e.capArgs("umbrella"))
		assert.Equal(t, "umbrella", got["merge_cap"])
		assert.Equal(t, "", got["previous_merge_cap"])
		got = e.acted(t, instructionSetName, e.capArgs("off"))
		assert.Equal(t, "off", got["merge_cap"])
		assert.Equal(t, "umbrella", got["previous_merge_cap"])
		assert.Equal(t, "off", got["merges"], "what is in force, for the reply")
		assert.Equal(t, "off", e.mergeCap(t))
		assert.Equal(t, "the owner's own", e.instruction(t, "target", e.target), "a call about the rule alone leaves the instruction")
	})
	t.Run("the instruction and the rule in one call", func(t *testing.T) {
		e := newActingChatEnv(t)
		args := e.capArgs("off")
		args["text"] = "I merge this one myself"
		e.acted(t, instructionSetName, args)
		assert.Equal(t, "off", e.mergeCap(t))
		assert.Equal(t, "I merge this one myself", e.instruction(t, "target", e.target))
	})
	t.Run("without merge_cap the rule stays", func(t *testing.T) {
		e := newActingChatEnv(t)
		e.ownerSets(t, "off")
		got := e.acted(t, instructionSetName, e.instructionArgs("target", e.target))
		assert.NotContains(t, got, "merge_cap")
		assert.Equal(t, "off", e.mergeCap(t))
	})
	t.Run("a new goal text leaves the rule", func(t *testing.T) {
		e := newActingChatEnv(t)
		e.ownerSets(t, "off")
		e.acted(t, goalSetName, e.goalArgs(1))
		assert.Equal(t, "off", e.mergeCap(t))
	})
	for name, rule := range map[string]any{"wider": "umbrella", "empty": "", "all": "all", "the menu's name": "project"} {
		t.Run(name+" is refused", func(t *testing.T) {
			e := newActingChatEnv(t)
			e.ownerSets(t, "off")
			args := e.capArgs(rule)
			args["text"] = "merge it all"
			_, err := e.try(t, instructionSetName, args)
			require.ErrorContains(t, err, "only the owner widens it, in the panel")
			assert.Equal(t, "off", e.mergeCap(t))
			assert.Empty(t, e.instruction(t, "target", e.target), "nothing of the call is written")
			assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM agent_actions`), "no card either")
		})
	}
	t.Run("a session has no rule of its own", func(t *testing.T) {
		e := newActingChatEnv(t)
		args := e.instructionArgs("session", e.session)
		args["merge_cap"] = "off"
		_, err := e.try(t, instructionSetName, args)
		require.ErrorContains(t, err, "scope target")
	})
	t.Run("a target with no goal", func(t *testing.T) {
		e := newActingChatEnv(t)
		exec(t, e.d, `DELETE FROM watchman_goals`)
		_, err := e.try(t, instructionSetName, e.capArgs("off"))
		require.ErrorContains(t, err, "no goal")
	})
	t.Run("a check-in files a card, and the owner's approval runs it", func(t *testing.T) {
		e := newActingChatEnv(t)
		e.b.Unattended, e.b.TurnRunning = true, func() error { return nil }
		e.b.CardOnly = func(string) bool { return true }
		id := e.propose(t, instructionSetName, e.capArgs("off"))
		assert.Empty(t, e.mergeCap(t), "the card alone changes nothing")
		assert.Equal(t, "applied", e.decide(t, id).Status)
		assert.Equal(t, "off", e.mergeCap(t))
	})
	t.Run("a card approved after the owner narrowed further", func(t *testing.T) {
		e := newChatEnv(t)
		id := e.propose(t, instructionSetName, e.capArgs("umbrella"))
		e.ownerSets(t, "off")
		row := e.decide(t, id)
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "only the owner widens it")
		assert.Equal(t, "off", e.mergeCap(t))
	})
}

// TestMergeCap_OwnerWinsOverARunningCall: the owner narrows between the call's
// last scope check and its write. The write itself refuses, and the
// instruction of the same call is not written either.
func TestMergeCap_OwnerWinsOverARunningCall(t *testing.T) {
	e := newActingChatEnv(t)
	tool, ok := e.reg.Get(instructionSetName)
	require.True(t, ok)
	scope, checks := tool.Scope, 0
	tool.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
		require.NoError(t, scope(ctx, d, raw, b), "the check passes")
		if checks++; checks == 2 {
			e.ownerSets(t, "off")
		}
		return nil
	}
	args := e.capArgs("umbrella")
	args["text"] = "merge the tasks"
	rc, err := e.try(t, instructionSetName, args)
	require.NoError(t, err)
	require.Equal(t, 2, checks)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "only the owner widens it")
	assert.Equal(t, "off", e.mergeCap(t))
	assert.Empty(t, e.instruction(t, "target", e.target))
}
