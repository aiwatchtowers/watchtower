package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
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
// one and a Desktop or phone open — both list the host under their lease and
// the host keeps one running launch per row, so the second answers the
// first's run.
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
