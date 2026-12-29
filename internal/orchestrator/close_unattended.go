package orchestrator

import (
	"context"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
)

// CloseUnattended closes a session the way close_session does, for the twin's
// pass after a merge (spec 2026-12-29-watchman-manager §4.6): the same looks
// before and after the stop as a check-in's close, with r.Still in place of
// the chat's scope. nil means the row is gone, whoever closed it; r.With was
// then written only if this close deleted it. What the checks or the cleanup
// would not take is a *watchmanact.CloseRefusal; any other error may pass, and
// the call is safe to repeat: a session it stopped and did not close is closed
// by the next one.
func CloseUnattended(ctx context.Context, d *db.DB, deps ToolDeps, r watchmanact.CloseRequest) error {
	if gone, _ := closeRowMark(ctx, d, r.SessionID); gone {
		return nil
	}
	by := closeBy{wb: r.WorkbenchID, unattended: true, still: r.Still, with: r.With}
	res, _, err := closeSession(ctx, d, deps, by, r.SessionID)
	if err != nil {
		if gone, _ := closeRowMark(ctx, d, r.SessionID); gone {
			return nil
		}
		return err
	}
	if !res.closed {
		return &watchmanact.CloseRefusal{Why: res.Line}
	}
	return nil
}
