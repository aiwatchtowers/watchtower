package cmd

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionline"
)

// toolGateBusy is how long the gate's statements wait for another writer.
const toolGateBusy = 2 * time.Second

// sessionToolGate is the session host's sessionhost.ToolGate over the
// launch's database: opened per call, as a Return is held rarely and a run
// exits once.
type sessionToolGate struct{}

// openToolGateDB opens the existing file only, with no migration (see
// openCodexWatchStore); nil, nil for a file older than the column.
func openToolGateDB(dbPath string) (*db.DB, error) {
	d, err := db.OpenExistingRW(dbPath, toolGateBusy)
	if err != nil {
		return nil, logredact.Errorf("opening the database: %s", logredact.Text(err.Error()))
	}
	ok, err := d.HasColumns("terminal_sessions", "agent_open_tools")
	if err != nil || !ok {
		_ = d.Close()
		if err != nil {
			return nil, logredact.Errorf("reading the open tools column: %s", logredact.Text(err.Error()))
		}
		return nil, nil
	}
	return d, nil
}

// Look decides by the rules of the delivery check itself (sessionline.Vouch,
// MayReturn). A session that is gone takes no Return.
func (sessionToolGate) Look(ctx context.Context, database string, row int64, runStarted, now time.Time, idleOnly bool) (canSubmit, toolOpen bool, err error) {
	d, err := openToolGateDB(database)
	if err != nil || d == nil {
		return false, false, err
	}
	defer d.Close()
	s, r, err := sessionline.Load(ctx, d, row, runStarted, now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, logredact.Errorf("reading the session: %s", logredact.Text(err.Error()))
	}
	_, canSubmit, _, toolOpen = sessionline.Vouch(r, s, true)
	if idleOnly && !sessionline.MayReturn(r, now, sessionagent.CapsOf(r.Kind)) {
		canSubmit = false
	}
	return canSubmit, toolOpen, nil
}

// Ended closes every call the exited process left open.
func (sessionToolGate) Ended(database string, row int64, at time.Time) error {
	d, err := openToolGateDB(database)
	if err != nil || d == nil {
		return err
	}
	defer d.Close()
	if err := d.ApplyToolChange(row, db.ToolChange{Op: db.ToolCloseAll}, at); err != nil {
		return logredact.Errorf("closing the open tools: %s", logredact.Text(err.Error()))
	}
	return nil
}
