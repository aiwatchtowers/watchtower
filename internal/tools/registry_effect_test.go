package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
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

// TestAOHEffectFencedSettleLostRace: with the fence open, a row that left
// executing between the claim and the permanent failure's settle (an owner
// reject or dismiss landing meanwhile) is not settled: ErrBadTransition, the
// row as the other writer left it, and no approval notification.
func TestAOHEffectFencedSettleLostRace(t *testing.T) {
	f := newAutoFixture(t)
	var moved *db.AgentAction
	var mu sync.Mutex
	var notified []string
	require.NoError(t, f.reg.Register(f.tool(t, "ext_gone_raced", func(tl *tools.Tool) {
		tl.External = true
		tl.Execute = func(_ context.Context, d *db.DB, call tools.Call) (any, error) {
			_, err := d.Exec(`UPDATE agent_actions SET status = 'rejected', dismissed_at = '2026-12-01T00:00:00Z' WHERE id = ?`, call.ActionID)
			require.NoError(t, err)
			moved, err = d.GetAgentAction(call.ActionID)
			require.NoError(t, err)
			d.SetApprovalHook(func(ref string) { mu.Lock(); notified = append(notified, ref); mu.Unlock() })
			return nil, tools.Permanent(errors.New("the workspace is gone"))
		}
	})))
	t.Cleanup(func() { f.d.SetApprovalHook(nil) })
	rc, err := f.reg.Propose(context.Background(), "ext_gone_raced", json.RawMessage(autoCallArgs), tools.Binding{Surface: "main"})
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	_, err = f.d.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = ?`, rc.ActionID)
	require.NoError(t, err)

	// The run's own fence (Binding.Fence) is the one the end write asks; a
	// Fenced registry's fences the claim only.
	fenceAsked := 0
	_, err = f.reg.ApplyWithBindingForTest(context.Background(), rc.ActionID, tools.Binding{Fence: func() error { fenceAsked++; return nil }})
	require.ErrorIs(t, err, tools.ErrBadTransition)
	require.NotNil(t, moved, "Execute ran")
	row, err := f.d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, moved, row, "the row stays as the other writer left it")
	assert.Positive(t, fenceAsked, "the settle went through the fence")
	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, notified, "a settle that closed nothing notifies nothing")
}

// TestAOHEffectOwnerApprovedEndLandsAfterTheLeaseMoved: an owner-approved
// External row applied through a Fenced registry (the phone's Inbox approve)
// has its claim fenced, but its end write is not: the lease moving while
// Execute runs still records applied (or failed) — nothing would ever settle
// an owner-approved row left executing.
func TestAOHEffectOwnerApprovedEndLandsAfterTheLeaseMoved(t *testing.T) {
	for _, tc := range []struct {
		name, tool, want string
		fail             bool
	}{
		{name: "applied", tool: "ext_reply_ok", want: "applied"},
		{name: "failed", tool: "ext_reply_fail", want: "failed", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoFixture(t)
			var mu sync.Mutex
			leaseMoved := false
			fence := func() error {
				mu.Lock()
				defer mu.Unlock()
				if leaseMoved {
					return errors.New("not the lease holder")
				}
				return nil
			}
			require.NoError(t, f.reg.Register(f.tool(t, tc.tool, func(tl *tools.Tool) {
				tl.External = true
				tl.Execute = func(context.Context, *db.DB, tools.Call) (any, error) {
					mu.Lock()
					leaseMoved = true // the lease moves mid-Execute
					mu.Unlock()
					if tc.fail {
						return nil, errors.New("the remote side refused")
					}
					return map[string]any{"ok": true}, nil
				}
			})))
			reg := f.reg.Fenced(fence)
			rc, err := reg.Propose(context.Background(), tc.tool, json.RawMessage(autoCallArgs), tools.Binding{Surface: "main"})
			require.NoError(t, err)
			require.Equal(t, "pending", rc.Status)
			ok, err := reg.Approve(context.Background(), rc.ActionID, nil)
			require.NoError(t, err)
			require.True(t, ok)

			row, _ := reg.Apply(context.Background(), rc.ActionID)
			got, err := f.d.GetAgentAction(rc.ActionID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Status, "the end of a claimed owner-approved row lands")
			if row != nil {
				assert.Equal(t, tc.want, row.Status)
			}

			// The claim stays fenced: a lease lost before it runs nothing.
			rc2, err := f.reg.Propose(context.Background(), tc.tool, json.RawMessage(autoCallArgs), tools.Binding{Surface: "main"})
			require.NoError(t, err)
			ok, err = f.reg.Approve(context.Background(), rc2.ActionID, nil)
			require.NoError(t, err)
			require.True(t, ok)
			_, err = reg.Apply(context.Background(), rc2.ActionID)
			require.Error(t, err)
			got, err = f.d.GetAgentAction(rc2.ActionID)
			require.NoError(t, err)
			assert.Equal(t, "approved", got.Status, "a fenced claim writes nothing")
		})
	}
}
