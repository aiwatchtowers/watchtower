package sessioncleanup

import (
	"context"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
)

// CloseChecks says why r's session may not be closed by Watchman, nil = it may
// (spec 2026-12-29-watchman-manager D17, §4.6): its leaf is done and merged by
// the merge step (watchmanact.MergedHeads), and the close would strand nothing
// (CloseReady). Both closes nobody asked for run it, a check-in's
// close_session and the twin's after a merge. What the close would lose comes
// as a *watchmanact.CloseRefusal; a read that failed does not. It only reads.
func CloseChecks(ctx context.Context, database *db.DB, d Deps, r Request) error {
	heads, err := watchmanact.MergedHeads(ctx, database, r.SessionID)
	if err != nil {
		return err //nolint:wrapcheck // says why the work is not merged
	}
	blocks, err := CloseReady(ctx, d, r, heads)
	if err != nil {
		return err
	}
	if len(blocks) > 0 {
		return &watchmanact.CloseRefusal{Why: strings.Join(blocks, "; ")}
	}
	return nil
}
