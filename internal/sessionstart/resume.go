package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// ErrResumeEnded is Resume's answer when the resumed run ended within the
// launch watch: the agent refused to resume (its conversation is gone) or
// failed at start.
var ErrResumeEnded = errors.New("the resumed run ended at once")

// Resume reopens session sessionID with its stored conversation, as the
// Desktop's open does (reopen, under the control connection's lease): a run
// that is live is answered as is, a stopped one resumes in its launch folder.
// A row that is gone or being deleted is an error; so is a run that ended
// within the launch watch (ErrResumeEnded). Two opens of one session — this
// one and a Desktop or phone open, in this process or another — take the
// row's reopen lock (lockReopen) in turn, so the second lists the host after
// the first launched and answers the first's run.
func (p *Port) Resume(ctx context.Context, sessionID int64) error {
	if p.closed.Load() {
		return errPortClosed
	}
	r, err := loadExistingRow(ctx, p.d.DB, sessionID)
	if err != nil {
		return err
	}
	d := p.d
	d.host = p.control.lease
	if _, err := reopen(ctx, d, r); err != nil {
		return err
	}
	info, ok, err := p.find(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("reading session %d's run after the resume: %w", sessionID, err)
	}
	if !ok || info.Exited {
		if ok && info.Code != nil {
			return fmt.Errorf("%w (exit code %d)", ErrResumeEnded, *info.Code)
		}
		return ErrResumeEnded
	}
	return nil
}

// loadExistingRow is session sessionID as reopen reads it; a row that is
// gone or being deleted (#1716) is never reopened.
func loadExistingRow(ctx context.Context, q *db.DB, sessionID int64) (existingRow, error) {
	r := existingRow{id: sessionID}
	var wb sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT project_id, kind, folder_path, COALESCE(claude_session_id, '')
		FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).Scan(&wb, &r.kind, &r.folder, &r.agentSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("session %d: %w", sessionID, db.ErrTerminalSessionNotFound)
	}
	if err != nil {
		return r, fmt.Errorf("reading session %d: %w", sessionID, err)
	}
	if !wb.Valid {
		return r, fmt.Errorf("session %d belongs to no workbench", sessionID)
	}
	r.workbench = wb.Int64
	return r, nil
}

// reopenLocking and reopenLocked, when set (tests only), run just before the
// row's reopen lock is taken and once it is held (before the host is
// listed).
var reopenLocking, reopenLocked func(row int64)

// lockReopen takes the cross-process lock of row's reopen: a flock on
// <dbPath>.session-locks/<row>.lock, held from before the host is listed
// until the host holds the launch (reopen lets it go before the launch
// watch). The daemon's wake, the Desktop's and the
// phone's opens and `workbench session resume` all reopen through it, so
// one row never gets two launches; the loser answers the winner's run. It
// waits until ctx is done. A Deps with no DBPath (no file to lock beside)
// takes no lock. The lock files stay (one per reopened row, empty): removing
// one while another process waits on it would split the lock.
func lockReopen(ctx context.Context, dbPath string, row int64) (func(), error) {
	if dbPath == "" {
		return func() {}, nil
	}
	if reopenLocking != nil {
		reopenLocking(row)
	}
	dir := dbPath + ".session-locks"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("opening session %d: %w", row, err)
	}
	unlock, err := fsutil.LockFile(ctx, dir+"/"+strconv.FormatInt(row, 10)+".lock")
	if err != nil {
		return nil, fmt.Errorf("opening session %d: waiting for its other open: %w", row, err)
	}
	if reopenLocked != nil {
		reopenLocked(row)
	}
	return unlock, nil
}
