package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"watchtower/internal/agentkind"
)

// watchmanCloseDueSQL is the SQL test that a targets row's session is due its
// close: the target is a done leaf and the merge step merged work of it. The
// close pass (WatchmanClosableSessionsOn) and the prune that must not drop a
// session still waiting for that pass (WatchmanSessionArmingPrunedSQL) share
// it. It is wider than watchmanact.MergedHeads, the judge of the merge.
const watchmanCloseDueSQL = `targets.status = 'done' AND ` + watchmanLeafSQL + `
			  AND EXISTS (SELECT 1 FROM watchman_items wm
			       WHERE wm.kind = 'merge' AND wm.state = 'done' AND wm.outcome = 'merged'
			         AND wm.rationale IS NOT '` + WatchmanSettledByOwner + `'
			         AND (wm.target_id = targets.id OR (wm.ref_kind = 'target' AND wm.ref_id = targets.id)
			           OR wm.session_id IN (SELECT s.id FROM terminal_sessions s WHERE s.target_id = targets.id)))`

// WatchmanClosableSessions are the sessions the twin may close after their
// merge (spec 2026-12-29-watchman-manager §4.6), finished ones too, by id:
// each has coverage of its own (its own arming row, or its target or one
// above it armed; a covered parent session gives none), its close is due
// (watchmanCloseDueSQL), no agent session names it as its parent, and nothing
// of it is still waited for: no open ask, no twin item still to be decided, no
// next session its hand-over owes. only != 0 asks about that session alone.
// Whether the merge is evidence for this session, and whether anything unsaved
// is left, is not read here (watchmanact.MergedHeads,
// sessioncleanup.CloseChecks).
func (db *DB) WatchmanClosableSessions(ctx context.Context, only int64) ([]ArmedSession, error) {
	return WatchmanClosableSessionsOn(ctx, db, only)
}

// WatchmanClosableSessionsOn is WatchmanClosableSessions read through q.
func WatchmanClosableSessionsOn(ctx context.Context, q Querier, only int64) ([]ArmedSession, error) {
	rows, err := q.QueryContext(ctx, armedTargetsCTE(watchmanArmingTable)+`
		SELECT ts.id, ts.project_id, ts.folder_path, p.folder_path, ts.target_id, ts.kind
		FROM terminal_sessions ts JOIN projects p ON p.id = ts.project_id JOIN targets ON targets.id = ts.target_id
		WHERE ts.`+NotDeletingSQL+` AND ts.kind <> 'shell'`+agentkind.SQLGuarded("ts.kind")+`
		  AND (?1 = 0 OR ts.id = ?1)
		  AND (EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'session' AND a.ref_id = ts.id)
		       OR ts.target_id IN (SELECT id FROM sub))
		  AND `+watchmanCloseDueSQL+`
		  AND NOT EXISTS (SELECT 1 FROM terminal_sessions c WHERE c.parent_session_id = ts.id AND c.kind <> 'shell')
		  AND NOT EXISTS (SELECT 1 FROM owner_asks o WHERE o.session_id = ts.id AND o.status = 'open')
		  AND NOT EXISTS (SELECT 1 FROM watchman_items wi WHERE wi.session_id = ts.id
		       AND (wi.state IN ('queued', 'deciding', 'waiting_fix')
		         OR (wi.kind = 'handover' AND wi.state = 'done' AND wi.error IN (?2, ?3))))
		ORDER BY ts.id`, only, WatchmanStartPending, WatchmanStartClaimed)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions to close after their merge: %w", err)
	}
	list, err := scanArmedSessions(rows)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions to close after their merge: %w", err)
	}
	return list, nil
}

// watchmanCloseSource prefixes the watchman_cursors source of a close the twin
// began; the session id follows.
const watchmanCloseSource = "close_session:"

// WatchmanCloseIntent is a close the twin began and has not settled: written
// with the session's mark (Stamp), dropped with its delete. One that is left
// is a close that died or was refused in between. Only the twin writes it.
type WatchmanCloseIntent struct {
	WorkbenchID int64  `json:"-"`
	SessionID   int64  `json:"session"`
	TargetID    int64  `json:"target"`
	Stamp       string `json:"stamp"`
	Stopped     bool   `json:"stopped"` // the close stopped the session's agent
}

// SetWatchmanCloseIntent records i in the mark's transaction.
func (db *DB) SetWatchmanCloseIntent(tx *sql.Tx, i WatchmanCloseIntent) error {
	raw, err := json.Marshal(i)
	if err != nil {
		return fmt.Errorf("recording the close of session %d: %w", i.SessionID, err)
	}
	return db.SetWatchmanCursor(tx, i.WorkbenchID, watchmanCloseSource+strconv.FormatInt(i.SessionID, 10), string(raw))
}

// DropWatchmanCloseIntent forgets session's intent; false when there is none.
func DropWatchmanCloseIntent(ctx context.Context, tx *sql.Tx, session int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM watchman_cursors WHERE source = ?`, watchmanCloseSource+strconv.FormatInt(session, 10))
	if err != nil {
		return false, fmt.Errorf("forgetting the close of session %d: %w", session, err)
	}
	return rowsChanged(res, fmt.Sprintf("forgetting the close of session %d", session))
}

// WatchmanCloseIntents are the closes the twin has not settled.
func (db *DB) WatchmanCloseIntents(ctx context.Context) ([]WatchmanCloseIntent, error) {
	rows, err := db.QueryContext(ctx, `SELECT workbench_id, cursor FROM watchman_cursors
		WHERE source GLOB '`+watchmanCloseSource+`*' ORDER BY workbench_id, source`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman's unsettled closes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []WatchmanCloseIntent
	for rows.Next() {
		var wb int64
		var raw string
		if err := rows.Scan(&wb, &raw); err != nil {
			return nil, fmt.Errorf("listing watchman's unsettled closes: %w", err)
		}
		var i WatchmanCloseIntent
		if err := json.Unmarshal([]byte(raw), &i); err != nil {
			return nil, fmt.Errorf("reading an unsettled close of workbench %d: %w", wb, err)
		}
		i.WorkbenchID = wb
		out = append(out, i)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing watchman's unsettled closes: %w", err)
	}
	return out, nil
}

// SettleWatchmanClose ends the unsettled close i, in one transaction, so a
// crash leaves it whole for the next pass. The row can have two other writers:
// the app's launch requeue, which finishes a marked delete, and the owner. The
// first to delete the row or change its stamp wins:
//   - the row is gone: closed runs, once, whoever deleted it;
//   - the row still carries the close's stamp: the mark is taken back (true),
//     so the session is listed again and closed anew with every check;
//   - another mark, or none: the close is over and nothing is written.
func (db *DB) SettleWatchmanClose(ctx context.Context, i WatchmanCloseIntent, closed func(*sql.Tx) error) (lifted bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		had, err := DropWatchmanCloseIntent(ctx, tx, i.SessionID)
		if err != nil || !had {
			return err
		}
		var at sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT delete_requested_at FROM terminal_sessions WHERE id = ?`, i.SessionID).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return closed(tx)
		}
		if err != nil || at.String != i.Stamp {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ? AND delete_requested_at = ?`, i.SessionID, i.Stamp)
		lifted = err == nil
		return err
	})
	if err != nil {
		return false, fmt.Errorf("settling the close of session %d: %w", i.SessionID, err)
	}
	return lifted, nil
}
