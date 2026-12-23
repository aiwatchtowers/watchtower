package journal

import (
	"context"
	"database/sql"
	"fmt"
	"log"
)

// ClearStaleMarker removes a handback_applying row left at startup and
// returns how many it removed (0 or 1).
//
// The marker's other writers each insert it and delete it in the same write
// transaction: Apply (Task 14), Replay (seed.go, a reseed's set-aside rows
// written back), the watermark rewind (RewindVoidedWatermarks) and the
// tower's press prune (owner_presses, #3277). A crash or a closed host
// rolls both back, so no marker survives a commit. A row found at startup
// comes from somewhere else (a manual edit, a restored file, a broken
// writer build) and would silence every trigger for good: every local
// change would go unlogged and never ship. It runs before the host's first
// apply or pack; a writer's marker is never committed, so this delete (its
// own write, behind the write lock) never takes one that a running apply,
// rewind or prune still needs.
func ClearStaleMarker(ctx context.Context, d *sql.DB) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM handback_applying`)
	if err != nil {
		return 0, fmt.Errorf("aoh journal: clearing the apply marker: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("aoh journal: clearing the apply marker: %w", err)
	}
	if n > 0 {
		log.Printf("aoh journal: cleared %d stale apply marker(s) at startup; local changes were not logged while it stood", n)
	}
	return n, nil
}
