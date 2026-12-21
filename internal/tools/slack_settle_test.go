package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// strandSend proposes a send and leaves its row executing, as an automation
// run that stopped mid-effect would (AOH Task 20).
func strandSend(t *testing.T, env *slackSendEnv, args string) int64 {
	t.Helper()
	rc, err := env.propose(t, args)
	require.NoError(t, err)
	_, err = env.d.Exec(`UPDATE agent_actions SET status = 'executing' WHERE id = ?`, rc.ActionID)
	require.NoError(t, err)
	return rc.ActionID
}

// TestAOHEffectSlackSettlesByItsOwnMessage: a stranded send is settled by
// the owner's own message: found → applied with the found ts, never posted
// again; none → not handled, ErrNoTrace (the old holder may still post it:
// the executor settles it outcome_unknown); a lookup that cannot tell → not
// handled; a fence that refuses after the lookup → nothing written. The
// row is left executing in every unhandled case.
func TestAOHEffectSlackSettlesByItsOwnMessage(t *testing.T) {
	t.Run("landed", func(t *testing.T) {
		env := newSlackSendEnv(t)
		id := strandSend(t, env, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
		row := mustRow(t, env.d, id)
		handled, err := env.reg.SettleStranded(context.Background(), *row, noFence)
		require.NoError(t, err)
		assert.True(t, handled)
		row = mustRow(t, env.d, id)
		assert.Equal(t, "applied", row.Status, row.Error)
		var result map[string]any
		require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &result))
		assert.Equal(t, "1800000000.000002", result["ts"])
		assert.Empty(t, env.sender.posts)
	})
	t.Run("not landed", func(t *testing.T) {
		env := newSlackSendEnv(t)
		id := strandSend(t, env, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "something else", TS: "1800000000.000002"}}
		handled, err := env.reg.SettleStranded(context.Background(), *mustRow(t, env.d, id), noFence)
		require.ErrorIs(t, err, ErrNoTrace)
		assert.False(t, handled)
		assert.Equal(t, "executing", mustRow(t, env.d, id).Status)
		assert.Empty(t, env.sender.posts)
	})
	t.Run("fenced after the lookup", func(t *testing.T) {
		env := newSlackSendEnv(t)
		id := strandSend(t, env, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
		moved := errors.New("lease moved")
		handled, err := env.reg.SettleStranded(context.Background(), *mustRow(t, env.d, id), func() error { return moved })
		require.ErrorIs(t, err, moved)
		assert.False(t, handled)
		assert.Equal(t, "executing", mustRow(t, env.d, id).Status)
	})
	t.Run("cannot tell", func(t *testing.T) {
		env := newSlackSendEnv(t)
		id := strandSend(t, env, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		env.sender.recentErr = errors.New("ratelimited")
		handled, err := env.reg.SettleStranded(context.Background(), *mustRow(t, env.d, id), noFence)
		require.ErrorContains(t, err, "ratelimited")
		assert.False(t, handled)
		assert.Equal(t, "executing", mustRow(t, env.d, id).Status)
		assert.Empty(t, env.sender.posts)
	})
	t.Run("settled meanwhile", func(t *testing.T) {
		env := newSlackSendEnv(t)
		id := strandSend(t, env, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		row := mustRow(t, env.d, id)
		_, err := env.d.Exec(`UPDATE agent_actions SET status = 'failed', error = 'forced' WHERE id = ?`, id)
		require.NoError(t, err)
		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
		handled, err := env.reg.SettleStranded(context.Background(), *row, noFence)
		assert.True(t, handled)
		require.ErrorIs(t, err, ErrBadTransition)
		assert.Equal(t, "forced", mustRow(t, env.d, id).Error, "the first writer wins")
	})
}

func noFence() error { return nil }

// TestAOHEffectSlackRetryAfterARefusedBarrier: a row's "not made: " error
// (the barrier refused its LAST attempt) says nothing of an earlier one,
// which may have posted and timed out. The owner's retry still looks the
// message up first: found → reported, never posted again.
func TestAOHEffectSlackRetryAfterARefusedBarrier(t *testing.T) {
	env := newSlackSendEnv(t)
	id := strandSend(t, env, `{"channel":"#ops","text":"ship it","reason":"r"}`)
	_, err := env.d.Exec(`UPDATE agent_actions SET status = 'failed', error = ? WHERE id = ?`, EffectNotMadePrefix+"relay down", id)
	require.NoError(t, err)
	attempted, _, err := slackAttemptState(env.d, Call{ActionID: id, Retry: true})
	require.NoError(t, err)
	assert.True(t, attempted, "an earlier attempt may have landed")

	env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
	row, err := env.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Contains(t, row.ResultJSON, `"reused":true`)
	assert.Contains(t, row.ResultJSON, `"ts":"1800000000.000002"`)
	assert.Empty(t, env.sender.posts, "never posted twice")
}

// TestAOHEffectBarrierNeverMadeSkipsTheLookup: a barrier that refused the
// row's first attempt (and every retry since) fails it
// EffectNeverMadePrefix — still a "not made" error — so the owner's retry
// posts without a lookup, even when a same-text message of the owner's is
// there (it is not this row's). Once an attempt got past the barrier, a
// later refusal is plain EffectNotMadePrefix and the retry looks first.
func TestAOHEffectBarrierNeverMadeSkipsTheLookup(t *testing.T) {
	refuse := Binding{BeforeEffect: func(context.Context, int64) error { return errors.New("relay down") }}
	t.Run("first attempt refused", func(t *testing.T) {
		env := newSlackSendEnv(t)
		rc, err := env.propose(t, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		require.NoError(t, err)
		approve(t, env.d, rc.ActionID)
		row, err := env.reg.apply(context.Background(), rc.ActionID, refuse)
		require.NoError(t, err)
		require.Equal(t, "failed", row.Status)
		assert.True(t, strings.HasPrefix(row.Error, EffectNeverMadePrefix), row.Error)
		assert.True(t, strings.HasPrefix(row.Error, EffectNotMadePrefix), "still a not-made error")

		// A retry refused again: still no attempt reached the effect.
		row, err = env.reg.apply(context.Background(), rc.ActionID, refuse)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(row.Error, EffectNeverMadePrefix), row.Error)

		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
		row, err = env.reg.Apply(context.Background(), rc.ActionID)
		require.NoError(t, err)
		require.Equal(t, "applied", row.Status, row.Error)
		assert.NotContains(t, row.ResultJSON, `"reused"`)
		assert.Len(t, env.sender.posts, 1, "posted, not taken for the owner's other message")
		assert.Empty(t, env.sender.recentArgs, "no lookup")
	})
	t.Run("an earlier attempt passed the barrier", func(t *testing.T) {
		env := newSlackSendEnv(t)
		rc, err := env.propose(t, `{"channel":"#ops","text":"ship it","reason":"r"}`)
		require.NoError(t, err)
		approve(t, env.d, rc.ActionID)
		// Attempt 1 posted and timed out; attempt 2 is refused.
		_, err = env.d.Exec(`UPDATE agent_actions SET status = 'failed', error = 'context deadline exceeded' WHERE id = ?`, rc.ActionID)
		require.NoError(t, err)
		row, err := env.reg.apply(context.Background(), rc.ActionID, refuse)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(row.Error, EffectNotMadePrefix), row.Error)
		assert.False(t, strings.HasPrefix(row.Error, EffectNeverMadePrefix), row.Error)

		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
		row, err = env.reg.Apply(context.Background(), rc.ActionID)
		require.NoError(t, err)
		require.Equal(t, "applied", row.Status, row.Error)
		assert.Contains(t, row.ResultJSON, `"reused":true`)
		assert.Empty(t, env.sender.posts, "never posted twice")
	})
}

// TestAOHEffectRetryClaimIsTheReadItDecidedFrom: two retries of a row whose
// error said never attempted. B reads the row; before B claims, A claims,
// posts, times out and fails the row again. B's claim was decided from the
// old error, so it loses (nothing posted); the next retry reads the new
// error and looks the message up.
func TestAOHEffectRetryClaimIsTheReadItDecidedFrom(t *testing.T) {
	env := newSlackSendEnv(t)
	rc, err := env.propose(t, `{"channel":"#ops","text":"ship it","reason":"r"}`)
	require.NoError(t, err)
	approve(t, env.d, rc.ActionID)
	_, err = env.d.Exec(`UPDATE agent_actions SET status = 'failed', error = ? WHERE id = ?`, EffectNeverMadePrefix+"relay down", rc.ActionID)
	require.NoError(t, err)

	applyClaimHook = func(id int64) {
		applyClaimHook = nil
		// A, between B's read and B's claim: it posted and timed out.
		_, err := env.d.Exec(`UPDATE agent_actions SET status = 'failed', error = 'context deadline exceeded' WHERE id = ?`, id)
		require.NoError(t, err)
		env.sender.recent = []SlackPosted{{User: "UOWNER", Text: "ship it", TS: "1800000000.000002"}}
	}
	t.Cleanup(func() { applyClaimHook = nil })
	_, err = env.reg.Apply(context.Background(), rc.ActionID)
	require.ErrorIs(t, err, ErrBadTransition, "B decided from an error that is gone")
	assert.Empty(t, env.sender.posts)

	row, err := env.reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Contains(t, row.ResultJSON, `"reused":true`)
	assert.Empty(t, env.sender.posts, "never posted twice")
}
