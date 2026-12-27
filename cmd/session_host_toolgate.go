package cmd

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
)

// toolGateBusy is how long the gate's statements wait for another writer.
const toolGateBusy = 2 * time.Second

// sessionToolGate is the session host's sessionhost.ToolGate over the
// launch's database: one handle per held Return, one per exit.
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

// Open keeps one handle for the whole hold: a look comes every second, and
// opening an encrypted file derives its key each time.
func (sessionToolGate) Open(database string, row int64) (sessionhost.ToolHold, error) {
	d, err := openToolGateDB(database)
	if err != nil || d == nil {
		return nil, err // never a typed nil in the interface
	}
	return &sessionToolHold{db: d, row: row}, nil
}

// sessionToolHold is one held Return's sessionhost.ToolHold.
type sessionToolHold struct {
	db  *db.DB
	row int64
}

func (h *sessionToolHold) CatchUp() error {
	if err := h.db.ApplyKeptToolChanges(h.row); err != nil {
		return logredact.Errorf("recording the kept tool calls: %s", logredact.Text(err.Error()))
	}
	return nil
}

// Look decides by the rules of the delivery check itself (sessionline.Vouch,
// MayReturn). A session that is gone takes no Return.
func (h *sessionToolHold) Look(ctx context.Context, runStarted, now time.Time, idleOnly bool) (canSubmit, toolOpen bool, err error) {
	s, r, err := sessionline.Load(ctx, h.db, h.row, runStarted, now)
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

func (h *sessionToolHold) Close() { _ = h.db.Close() }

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
