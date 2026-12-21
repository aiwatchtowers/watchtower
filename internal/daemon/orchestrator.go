package daemon

import (
	"context"
	"time"

	"watchtower/internal/orchestrator"
)

// orchestratorRetention is how long the orchestrator chat keeps its
// messages and turn keys (spec §6.1); orchestratorRetentionEvery is how
// often the cycle sweeps them.
const (
	orchestratorRetention      = 14 * 24 * time.Hour
	orchestratorRetentionEvery = 24 * time.Hour
)

// orchestratorPhases are the cycle's orchestrator phases: the chat's
// retention and the settling of interrupted actions, mechanical, so they run
// paused too.
func (d *Daemon) orchestratorPhases(ctx context.Context, now time.Time) {
	d.phaseOrchestratorRetention(ctx, now)
	d.phaseOrchestratorSettle(ctx)
}

// phaseOrchestratorRetention deletes the orchestrator chat older than 14 days
// once a day. The last run is kept in memory: a restart runs it again, which
// the idempotent delete absorbs; a failed run is tried next cycle. The day is
// wall time: a monotonic reading stops while the Mac sleeps.
func (d *Daemon) phaseOrchestratorRetention(ctx context.Context, now time.Time) {
	now = now.Round(0)
	if d.db == nil || (!d.orchestratorRetain.IsZero() && now.Sub(d.orchestratorRetain) < orchestratorRetentionEvery) {
		return
	}
	n, err := d.db.DeleteOrchestratorHistoryBefore(ctx, now.Add(-orchestratorRetention))
	if err != nil {
		if ctx.Err() == nil {
			d.logger.Printf("orchestrator: retention: %v", err)
		}
		return
	}
	d.orchestratorRetain = now
	if n > 0 {
		d.logger.Printf("orchestrator: retention deleted %d messages older than 14 days", n)
	}
}

// phaseOrchestratorSettle settles the orchestrator chat's actions whose
// process went away mid-write (failed, interrupted — result unknown), so
// none stays executing; a live turn or a running Confirm holds its locks and
// is left alone. A failure is logged and tried next cycle.
func (d *Daemon) phaseOrchestratorSettle(ctx context.Context) {
	if d.db == nil {
		return
	}
	dir, err := orchestrator.DatabaseDir(ctx, d.db)
	if err == nil {
		var n int
		n, err = orchestrator.SettleInterrupted(ctx, d.db, dir)
		if n > 0 {
			d.logger.Printf("orchestrator: settled %d interrupted actions", n)
		}
	}
	if err != nil && ctx.Err() == nil {
		d.logger.Printf("orchestrator: settling interrupted actions: %v", err)
	}
}
