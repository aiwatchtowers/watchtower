package watchmanact

import (
	"context"
	"log"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// SidecarWarning is AddOwnerLimit's and RemoveOwnerLimit's error when the
// change is stored but the arm sidecar was not rewritten (the daemon's upkeep
// rewrites it next cycle): the other results are valid and the change stands.
type SidecarWarning struct{ Err error }

func (w *SidecarWarning) Error() string { return w.Err.Error() }
func (w *SidecarWarning) Unwrap() error { return w.Err }

// AddOwnerLimit adds a limit the owner gave via (chat or cli) and rewrites the
// sidecar, so the guard applies it when it cannot read the database. A limit
// he already has answers its id with created false and keeps its first via, so
// an undo of this add must remove only what it created. A *SidecarWarning
// leaves the limit stored; any other error means nothing was.
func AddOwnerLimit(ctx context.Context, workspace string, d *db.DB, kind, pattern, via string) (id int64, created bool, err error) {
	kind, pattern = strings.TrimSpace(kind), strings.TrimSpace(pattern)
	if err := watchman.ValidateLimitPattern(kind, pattern); err != nil {
		return 0, false, err
	}
	id, created, err = d.AddWatchmanExtraLimit(kind, pattern, via)
	if err != nil {
		return 0, false, err
	}
	return id, created, refreshLimitsSidecar(ctx, workspace, d)
}

// RemoveOwnerLimit removes one of the owner's limits and rewrites the sidecar;
// false when no limit of his has that id. A *SidecarWarning leaves it removed.
func RemoveOwnerLimit(ctx context.Context, workspace string, d *db.DB, id int64) (bool, error) {
	removed, err := d.DeleteWatchmanExtraLimit(id)
	if err != nil || !removed {
		return false, err
	}
	return true, refreshLimitsSidecar(ctx, workspace, d)
}

func refreshLimitsSidecar(ctx context.Context, workspace string, d *db.DB) error {
	if _, err := RefreshSidecar(ctx, workspace, d); err != nil {
		log.Printf("watchman: the owner's limits changed but the sidecar was not rewritten: %v", err)
		return &SidecarWarning{Err: err}
	}
	return nil
}
