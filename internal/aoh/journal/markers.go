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
// Task 14's apply inserts the marker and deletes it in the same write
// transaction, so a crash or a closed host rolls both back and no marker
// survives a commit. A row found at startup comes from somewhere else (a
// manual edit, a restored file, a broken apply build) and would silence every
// trigger for good: every local change would go unlogged and never ship. It
// runs before the host's first apply or pack, so no apply is open while it
// runs; Task 14's apply is the marker's only other writer.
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
