package daemon

import (
	"context"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
)

// NeedsApprovalPrimitives is approvals.list over the daemon's database.
func (d *Daemon) NeedsApprovalPrimitives() map[string]automations.PrimitiveFunc {
	return builtin.ApprovalsPrimitives(d.db, time.Now)
}

// phaseApprovalSweep first closes the proposals that no longer wait on the
// owner (db.CloseStaleAgentActions, board #1237: a Slack send to a disabled
// or removed workspace, and anything unanswered for db.ApprovalMaxWait),
// then redraws the Needs approval folder when its artifacts drifted from the
// open approvals (builtin.SweepApprovals): a reminder that came due —
// REMIND-01 has no flip a hook could see —, an approval whose hook could not
// enqueue, a closed or deleted one. Apart from those closes it reads only, and it
// fires at most once a cycle; a write, read or enqueue error is logged and
// the cycle goes on.
func (d *Daemon) phaseApprovalSweep(ctx context.Context) {
	if d.db == nil {
		return
	}
	now := time.Now()
	closed, err := d.db.CloseStaleAgentActions(now)
	switch {
	case err != nil:
		d.logger.Printf("approval sweep: closing stale proposals: %v", err)
	case len(closed) > 0:
		d.logger.Printf("approval sweep: closed %d proposal(s) that no longer wait on the owner", len(closed))
	}
	fired, err := builtin.SweepApprovals(ctx, d.db, now, d.wakeAutomationExecutor)
	switch {
	case err != nil:
		d.logger.Printf("approval sweep: %v", err)
	case fired:
		d.logger.Printf("approval sweep: the Needs approval folder drifted; a run is queued")
	}
}
