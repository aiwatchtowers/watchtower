package tools_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// TestAOHEffectBeforeEffectRunsUnderTheClaim: an automation run's External
// write runs Binding.BeforeEffect after Apply claimed the row executing and
// before Execute (Task 20: the begun record ships first); a refusal leaves
// the effect unmade and the row failed with EffectNotMadePrefix.
func TestAOHEffectBeforeEffectRunsUnderTheClaim(t *testing.T) {
	f := newAutoFixture(t)
	a := f.seedAuto(t, "poster", `llm("x")`)
	f.grant(t, a.ID, "ext_write")
	run := f.claimRun(t, a.ID)

	var seen string
	b := autoBinding(run)
	b.BeforeEffect = func(_ context.Context, id int64) error {
		require.NoError(t, f.d.QueryRow(`SELECT status FROM agent_actions WHERE id = ?`, id).Scan(&seen))
		calls, _ := f.executed()
		assert.Empty(t, calls, "no effect before the barrier")
		return nil
	}
	rc, _ := f.propose(t, "ext_write", b)
	assert.Equal(t, "applied", rc.Status)
	assert.Equal(t, "executing", seen, "the barrier runs under the claim")
	calls, _ := f.executed()
	require.Len(t, calls, 1)

	b.BeforeEffect = func(context.Context, int64) error { return errors.New("journal not shipped") }
	rc, row := f.propose(t, "ext_write", b)
	assert.Equal(t, "failed", rc.Status)
	assert.True(t, strings.HasPrefix(row.Error, tools.EffectNotMadePrefix), row.Error)
	calls, _ = f.executed()
	assert.Len(t, calls, 1, "a refused barrier makes no effect")
}

// TestAOHEffectPermanentFailureSettleIsFenced: an automation run's External
// write that fails permanently (tools.Permanent) settles its row through the
// run's Binding.Fence, as the run's other end writes do: a host that lost the
// lease writes nothing (the row stays executing for the new holder's settle
// pass), and an open fence settles it failed and dismissed.
func TestAOHEffectPermanentFailureSettleIsFenced(t *testing.T) {
	f := newAutoFixture(t)
	a := f.seedAuto(t, "poster", `llm("x")`)
	f.grant(t, a.ID, "ext_gone")
	run := f.claimRun(t, a.ID)

	b := autoBinding(run)
	b.Fence = func() error { return errors.New("lease moved") }
	rc, row := f.propose(t, "ext_gone", b)
	assert.Equal(t, "executing", rc.Status, "a fenced settle writes nothing")
	assert.Equal(t, "executing", row.Status, "the row waits for the new holder's settle pass")
	assert.Empty(t, row.DismissedAt)
	assert.Empty(t, row.AppliedAt)

	b.Fence = func() error { return nil }
	rc, row = f.propose(t, "ext_gone", b)
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, "failed", row.Status)
	assert.NotEmpty(t, row.DismissedAt, "an open fence settles the row for good")
}
