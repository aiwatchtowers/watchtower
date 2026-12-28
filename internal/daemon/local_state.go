package daemon

import (
	"context"
	"errors"
	"time"
)

const (
	// localStatePruneEvery is how often ai_local_state and ai_local_sent are
	// pruned.
	localStatePruneEvery = 24 * time.Hour
	// LocalStateKeep is how long an item the local model failed at or gave
	// up on, and a call sent while it was missing, stay recorded. `ai local
	// sent` lists as much.
	LocalStateKeep = 30 * 24 * time.Hour
)

// phaseLocalState deletes, once a day, the old skipped and failing rows of
// ai_local_state and the old calls of ai_local_sent. A failure is logged and
// retried the next cycle.
func (d *Daemon) phaseLocalState(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	now, _ := d.localNow()
	if !d.lastLocalStatePrune.IsZero() && now.Sub(d.lastLocalStatePrune) < localStatePruneEvery {
		return
	}
	before := now.Add(-LocalStateKeep)
	if err := errors.Join(d.db.PruneLocalState(before), d.db.PruneLocalSent(before)); err != nil {
		d.logger.Printf("local model state: %v", err)
		return
	}
	d.lastLocalStatePrune = now
}
