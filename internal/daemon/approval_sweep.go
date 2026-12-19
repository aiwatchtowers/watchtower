package daemon

import (
	"context"
	"fmt"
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
// then drops the edited text of the artifact_edit rows a dead process left
// behind (db.ScrubStrandedArtifactEdits; no status changes), then redraws
// the Needs approval folder when its artifacts drifted from the
// open approvals (builtin.SweepApprovals): a reminder that came due —
// REMIND-01 has no flip a hook could see —, an approval whose hook could not
// enqueue, a closed or deleted one. Apart from those two writes it reads only, and it
// fires at most once a cycle; a write, read or enqueue error is logged and
// the cycle goes on.
func (d *Daemon) phaseApprovalSweep(ctx context.Context) {
	if d.db == nil {
		return
	}
	now := time.Now()
	closed, err := d.db.CloseStaleAgentActions(now)
	d.logStaleClosed("their Slack workspace is disabled or removed", closed.Gone)
	d.logStaleClosed("no answer in 7 days", closed.Expired)
	if err != nil {
		d.logger.Printf("approval sweep: closing stale proposals: %v", err)
	}
	if _, err := d.db.ScrubStrandedArtifactEdits(now); err != nil {
		d.logger.Printf("approval sweep: %v", err)
	}
	fired, err := builtin.SweepApprovals(ctx, d.db, now, d.wakeAutomationExecutor)
	switch {
	case err != nil:
		d.logger.Printf("approval sweep: %v", err)
	case fired:
		d.logger.Printf("approval sweep: the Needs approval folder drifted; a run is queued")
	}
}

// staleLogIDs caps the ids one approval-sweep line names.
const staleLogIDs = 20

// logStaleClosed logs the proposals the sweep closed for reason, naming the
// first staleLogIDs of them.
func (d *Daemon) logStaleClosed(reason string, ids []int64) {
	if len(ids) == 0 {
		return
	}
	more := ""
	if len(ids) > staleLogIDs {
		more = fmt.Sprintf(" and %d more", len(ids)-staleLogIDs)
	}
	d.logger.Printf("approval sweep: closed %d proposal(s), %s: ids %v%s",
		len(ids), reason, ids[:min(len(ids), staleLogIDs)], more)
}
