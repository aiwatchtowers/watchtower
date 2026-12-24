package daemon

import (
	"context"
	"time"
)

const (
	// localStatePruneEvery is how often the skipped items are pruned.
	localStatePruneEvery = 24 * time.Hour
	// localSkippedKeep is how long an item the local model gave up on stays
	// recorded.
	localSkippedKeep = 30 * 24 * time.Hour
)

// phaseLocalState deletes, once a day, the old skipped rows of
// ai_local_state. A failure is logged and retried the next cycle.
func (d *Daemon) phaseLocalState(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	now, _ := d.localNow()
	if !d.lastLocalStatePrune.IsZero() && now.Sub(d.lastLocalStatePrune) < localStatePruneEvery {
		return
	}
	if err := d.db.PruneLocalSkipped(now.Add(-localSkippedKeep)); err != nil {
		d.logger.Printf("local model state: %v", err)
		return
	}
	d.lastLocalStatePrune = now
}
