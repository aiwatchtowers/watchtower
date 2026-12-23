package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/tower/commands"
)

// inbox.act writes approvals itself (a reminder's Done and Snooze, a stuck
// target's Try again), outside the tools registry. They are covered because
// towerActDeps builds the registry with buildToolRegistry on the tower's own
// handle, which installs the approval hook: each write queues the
// Needs approval run through the hook (inbox.act's own fallback Fire runs
// only on a handle without one).
func TestTowerActDeps_ApprovalWritersFireTheHook(t *testing.T) {
	cases := []struct {
		name   string
		seed   string
		target string
		verb   api.ActVerb
		params api.ActParams
	}{
		{"reminder done", `INSERT INTO reminders (id, note, remind_at) VALUES (1, 'Call back', '2026-11-16T09:00:00Z')`,
			"r1", api.ActRef, api.ActParams{RefKind: "reminder", RefID: 1, RefVerb: api.RefDone}},
		{"reminder snooze", `INSERT INTO reminders (id, note, remind_at) VALUES (1, 'Call back', '2026-11-16T09:00:00Z')`,
			"r1", api.ActRef, api.ActParams{RefKind: "reminder", RefID: 1, RefVerb: api.RefSnooze, Until: "2026-11-16T11:00:00Z"}},
		// executing since long past targetStuckAfter: Try again first moves
		// it to failed (inbox.act's own TransitionAgentAction).
		{"stuck target retry", `INSERT INTO agent_actions (id, tool, args_json, context_type, context_id, status, decided_at)
			VALUES (1, 'no_such_tool', '{}', '` + db.InboxButtonContextType + `', '1', 'executing', '2000-01-01T00:00:00Z')`,
			"a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalRetry}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := writeActionsConfig(t)
			cfg, err := workspaceConfigFromFlags()
			require.NoError(t, err)
			id := seedRunnableNeedsApproval(t, d)
			_, err = d.Exec(c.seed)
			require.NoError(t, err)
			require.False(t, d.HasApprovalHook())

			var r tower.Registry
			commands.RegisterAll(&r, commands.Deps{Act: towerActDeps(cfg, d, func() {}, nil, nil)})
			require.True(t, d.HasApprovalHook(), "towerActDeps hooks the tower's handle")
			tw := tower.New(d, tower.Options{Registry: &r})

			params, err := json.Marshal(api.ActRequest{
				WriteParams: api.WriteParams{RequestID: fmt.Sprintf("00000000-0000-4000-8000-%012d", 800000+i)},
				Target:      c.target, Verb: c.verb, Params: c.params})
			require.NoError(t, err)
			desktop := tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
			resp := tw.Call(context.Background(),
				api.Request{V: api.EnvelopeVersion, ID: "1", Command: "inbox.act", Params: params}, desktop)
			require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
			assert.Equal(t, 1, eventRunCount(t, d, id), "the write queued the Needs approval run")
		})
	}
}

// TestTowerActDeps_ReminderDoneWithoutLeaseQueuesNothing: on a linked host
// without the writer lease a reminder's Done through the tower queues no
// Needs approval run — the run is a journalled row, the holder's approval
// sweep redraws the card. This covers the cmd hook towerActDeps installs
// (buildToolRegistry → installApprovalHook): the hook of a cmd process, and
// of the daemon's handle until Run replaces it with the daemon's own
// (Daemon.installApprovalHook, gated on leaseAllows("approval-hook");
// internal/daemon's TestAOHApprovalHookQueuesOnlyWithLease). Either way the
// handle has a hook, so inbox.act's own fallback Fire is never reached.
func TestTowerActDeps_ReminderDoneWithoutLeaseQueuesNothing(t *testing.T) {
	d := writeActionsConfig(t)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	id := seedRunnableNeedsApproval(t, d)
	_, err = d.Exec(`INSERT INTO reminders (id, note, remind_at) VALUES (1, 'Call back', '2026-11-16T09:00:00Z')`)
	require.NoError(t, err)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	orig := aohHostHoldsLease
	aohHostHoldsLease = func() bool { return false }
	t.Cleanup(func() { aohHostHoldsLease = orig })
	origLog := approvalHookLogf
	approvalHookLogf = func(string, ...any) {}
	t.Cleanup(func() { approvalHookLogf = origLog })

	var r tower.Registry
	commands.RegisterAll(&r, commands.Deps{Act: towerActDeps(cfg, d, func() {}, nil, func() bool { return false })})
	require.True(t, d.HasApprovalHook())
	tw := tower.New(d, tower.Options{Registry: &r})
	params, err := json.Marshal(api.ActRequest{
		WriteParams: api.WriteParams{RequestID: "00000000-0000-4000-8000-000000900001"},
		Target:      "r1", Verb: api.ActRef, Params: api.ActParams{RefKind: "reminder", RefID: 1, RefVerb: api.RefDone}})
	require.NoError(t, err)
	desktop := tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
	resp := tw.Call(context.Background(),
		api.Request{V: api.EnvelopeVersion, ID: "1", Command: "inbox.act", Params: params}, desktop)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Zero(t, eventRunCount(t, d, id), "no Needs approval run queued without the lease")
}
