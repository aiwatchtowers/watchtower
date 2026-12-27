package daemon

import (
	"context"
	"time"
)

const (
	// localStatePruneEvery is how often ai_local_state is pruned.
	localStatePruneEvery = 24 * time.Hour
	// localStateKeep is how long an item the local model failed at or gave
	// up on stays recorded.
	localStateKeep = 30 * 24 * time.Hour
)

// phaseLocalState deletes, once a day, the old skipped and failing rows of
// ai_local_state. A failure is logged and retried the next cycle.
func (d *Daemon) phaseLocalState(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	now, _ := d.localNow()
	if !d.lastLocalStatePrune.IsZero() && now.Sub(d.lastLocalStatePrune) < localStatePruneEvery {
		return
	}
	if err := d.db.PruneLocalState(now.Add(-localStateKeep)); err != nil {
		d.logger.Printf("local model state: %v", err)
		return
	}
	d.lastLocalStatePrune = now
}
