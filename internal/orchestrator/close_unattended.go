package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
)

// CloseUnattended closes a session the way close_session does, for the twin's
// pass after a merge (spec 2026-12-29-watchman-manager §4.6): the same looks
// before and after the stop as a check-in's close, with r.Still in place of
// the chat's scope. nil means the row is gone, whoever closed it; r.With was
// then written only if this close deleted it. What the checks or the cleanup
// would not take, and anything that held the close after it stopped the agent,
// or the owner's lines that could not be saved, is a *watchmanact.CloseRefusal; any other error may pass, one of a close cut
// by ctx being cancelled among them (notDone). The call is safe to
// repeat: a session it stopped and did not close is closed by the next one.
func CloseUnattended(ctx context.Context, d *db.DB, deps ToolDeps, r watchmanact.CloseRequest) error {
	if gone, _ := closeRowMark(ctx, d, r.SessionID); gone {
		return nil
	}
	by := closeBy{wb: r.WorkbenchID, unattended: true, covered: r.Still, onMark: r.Marked, with: r.With,
		still: func(ctx context.Context) error {
			tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				return uncovered(err)
			}
			defer func() { _ = tx.Rollback() }()
			return uncovered(r.Still(ctx, tx))
		}}
	res, stopped, err := closeSession(ctx, d, deps, by, r.SessionID)
	switch {
	case err == nil && res.closed:
		return nil
	case err == nil:
		return &watchmanact.CloseRefusal{Why: closeWhy(r.SessionID, res.Line), Stopped: stopped}
	}
	if gone, _ := closeRowMark(ctx, d, r.SessionID); gone {
		return nil
	}
	if !stopped || ctx.Err() != nil {
		return err
	}
	why := closeWhy(r.SessionID, lineWords(err))
	var refused *watchmanact.CloseRefusal
	if errors.As(err, &refused) {
		why = refused.Why
	}
	return &watchmanact.CloseRefusal{Why: why, Stopped: true}
}

// closeWhy is a close's line without what the refusal says itself: which
// session, that it stays and whether its agent was stopped.
func closeWhy(id int64, line string) string {
	for _, said := range []string{"Stopped #%d, ", "#%d was stopped; ", "#%d was stopped but ", "#%d was not running; ", "#%d was not running and was "} {
		line = strings.TrimPrefix(line, fmt.Sprintf(said, id))
	}
	return strings.TrimPrefix(strings.TrimPrefix(line, "kept the row: "), "kept: ")
}
