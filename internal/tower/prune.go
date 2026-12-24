package tower

import (
	"context"
	"log"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
)

// PruneInterval is how often RunPrune prunes the request ledger.
const PruneInterval = time.Hour

// Prune deletes the request ledger rows of both states, and both hosts'
// press records (owner_presses), older than the hub's ledger window
// (actions.LedgerRetention), so the ledgers keep one window. It returns how
// many rows it deleted in all.
func Prune(ctx context.Context, d *db.DB, now time.Time) (int64, error) {
	cutoff := now.Add(-actions.LedgerRetention)
	n, err := d.PruneTowerRequests(ctx, cutoff)
	if err != nil {
		return n, err
	}
	m, err := d.PrunePressRecords(ctx, cutoff)
	return n + m, err
}

// RunPrune prunes at start and then every PruneInterval until ctx ends. The
// daemon runs it whether or not the hub runs.
func RunPrune(ctx context.Context, d *db.DB, now func() time.Time) {
	tick := time.NewTicker(PruneInterval)
	defer tick.Stop()
	for {
		if _, err := Prune(ctx, d, now()); err != nil && ctx.Err() == nil {
			log.Printf("tower: pruning the request ledger: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// StartPrune runs RunPrune in a goroutine and returns its stop: stop ends
// the loop and waits until it returned, so the daemon closes the database
// only after the last prune finished.
func StartPrune(ctx context.Context, d *db.DB, now func() time.Time) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunPrune(ctx, d, now)
	}()
	return func() {
		cancel()
		<-done
	}
}
