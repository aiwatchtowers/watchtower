package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/agentkind"
)

// Watchman arming (00202, spec §2): which sessions and targets the owner
// handed to the twin. One row
// per (scope, ref_id); the last write wins.

// WatchmanArming is one armed session or target.
type WatchmanArming struct {
	Scope   string // session | target
	RefID   int64
	ArmedAt time.Time
	ArmedBy string // desktop | cli | phone | orchestrator | watchman
}

// ArmedSession is a live session the twin may decide for.
type ArmedSession struct {
	SessionID, WorkbenchID  int64
	Folder, WorkbenchFolder string
	TargetID                int64  // the session's ticket; 0 = none
	Kind                    string // the agent: claude or codex
}

// wmArmTime keeps nanoseconds in a fixed width, so two presses in one second stay distinct and sort in time order.
func wmArmTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// UpsertWatchmanArming writes the whole row; a second write of the same
// (scope, ref_id) replaces the first's armed_at and armed_by.
func (db *DB) UpsertWatchmanArming(a WatchmanArming) error {
	_, err := db.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES (?, ?, ?, ?)
		ON CONFLICT(scope, ref_id) DO UPDATE SET armed_at = excluded.armed_at, armed_by = excluded.armed_by`,
		a.Scope, a.RefID, wmArmTime(a.ArmedAt), a.ArmedBy)
	if err != nil {
		return fmt.Errorf("arming watchman %s %d: %w", a.Scope, a.RefID, err)
	}
	return nil
}

// ArmWatchman inserts the row unless (scope, ref_id) is already armed, which
// keeps its armed_at and armed_by; inserted reports a new row.
func (db *DB) ArmWatchman(a WatchmanArming) (inserted bool, err error) {
	return armWatchman(db, a)
}

// sqlExecer is a *DB or a *sql.Tx.
type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// armWatchman is ArmWatchman's statement on ex (the handle or a tx).
func armWatchman(ex sqlExecer, a WatchmanArming) (inserted bool, err error) {
	res, err := ex.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES (?, ?, ?, ?)
		ON CONFLICT(scope, ref_id) DO NOTHING`, a.Scope, a.RefID, wmArmTime(a.ArmedAt), a.ArmedBy)
	if err != nil {
		return false, fmt.Errorf("arming watchman %s %d: %w", a.Scope, a.RefID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteWatchmanArming removes one row for the owner, and the marks of closes
// that stood on it (LiftUncoveredCloses); false when there was none.
func (db *DB) DeleteWatchmanArming(scope string, refID int64) (gone bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM watchman_arming WHERE scope = ? AND ref_id = ?`, scope, refID)
		if err != nil {
			return err
		}
		if gone, err = rowsChanged(res, "disarming"); err != nil || !gone {
			return err
		}
		return LiftUncoveredCloses(context.Background(), tx)
	})
	if err != nil {
		return false, fmt.Errorf("disarming watchman %s %d: %w", scope, refID, err)
	}
	return gone, nil
}

// DeleteWatchmanArmingTx removes one row inside tx and returns it; nil when
// there was none.
func DeleteWatchmanArmingTx(tx *sql.Tx, scope string, refID int64) (*WatchmanArming, error) {
	a := WatchmanArming{Scope: scope, RefID: refID}
	var at string
	err := tx.QueryRow(`DELETE FROM watchman_arming WHERE scope = ? AND ref_id = ? RETURNING armed_at, armed_by`,
		scope, refID).Scan(&at, &a.ArmedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		a.ArmedAt, err = time.Parse(time.RFC3339Nano, at)
	}
	if err != nil {
		return nil, fmt.Errorf("disarming watchman %s %d: %w", scope, refID, err)
	}
	return &a, nil
}

// ClearWatchmanArming removes every row, and every Undo copy of an earlier
// Take back and every mark of an unsettled close (LiftUncoveredCloses) with
// them; n is how many rows there were.
func (db *DB) ClearWatchmanArming() (n int64, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM watchman_arming`)
		if err != nil {
			return err
		}
		if n, err = res.RowsAffected(); err != nil {
			return err
		}
		if _, err = tx.Exec(`DELETE FROM watchman_takebacks`); err != nil {
			return err
		}
		return LiftUncoveredCloses(context.Background(), tx)
	})
	if err != nil {
		return 0, fmt.Errorf("disarming watchman: %w", err)
	}
	return n, nil
}

// WatchmanSessionArmingPrunedSQL is true for a session-scope watchman_arming
// row (unaliased) nothing can be decided for any more: its session is gone,
// finished or being deleted — unless the session finished normally (still
// there, not being deleted) and its handover is still the twin's (queued,
// deciding, or answered "Continue" with its next session still owed) or its
// merge item is still open (queued, deciding or waiting_fix: the merge step
// runs after the session ended) or its approved work still waits for the
// parent session's merge (HelperMergeWaits; the mark goes in the transaction
// that queues the merge item, so no moment is without either). A session whose
// close after its merge is due (watchmanCloseDueSQL, the condition of
// WatchmanClosableSessions) keeps its row until it is deleted, marked by a
// close under way or not: the close re-reads the row at each step, and a row
// gone means the owner took the session back. It binds two positional ?:
// WatchmanStartPending, WatchmanStartClaimed. PruneWatchmanArming deletes
// these rows.
var WatchmanSessionArmingPrunedSQL = wmArmingPrunedHead + wmArmingPrunedTail

// WatchmanSessionArmingPrunedAfterCloseSQL is WatchmanSessionArmingPrunedSQL
// as upkeep sees it once CloseStaleWatchmanHandovers has run: a held
// handover (WatchmanHandoverHeld) of a finished session never passes its
// finish, so it is closed (by upkeep, or by its worker under a live lease)
// and does not keep the row. A reader that must ignore every row upkeep is
// about to drop uses it; it binds the same two ?.
var WatchmanSessionArmingPrunedAfterCloseSQL = wmArmingPrunedHead + ` AND wi.error != ` + watchmanHeldSQL + wmArmingPrunedTail

// wmArmingPrunedHead and wmArmingPrunedTail are the two halves of
// WatchmanSessionArmingPrunedSQL around the handover branch's own filter.
const wmArmingPrunedHead = `NOT EXISTS (SELECT 1 FROM terminal_sessions ts
			WHERE ts.id = watchman_arming.ref_id AND ts.finished_at IS NULL AND ts.` + NotDeletingSQL + `)
		 AND NOT (EXISTS (SELECT 1 FROM terminal_sessions ts
				WHERE ts.id = watchman_arming.ref_id AND ts.finished_at IS NOT NULL AND ts.` + NotDeletingSQL + `)
			AND EXISTS (SELECT 1 FROM watchman_items wi
				WHERE wi.session_id = watchman_arming.ref_id
				  AND ((wi.kind = 'handover'`

var wmArmingPrunedTail = ` AND (wi.state IN ('queued', 'deciding') OR (wi.state = 'done' AND wi.error IN (?, ?))))
				    OR (wi.kind = 'merge' AND wi.state IN ('queued', 'deciding', 'waiting_fix'))
				    OR (wi.kind = 'review_code' AND wi.state = 'done' AND wi.outcome = 'approved' AND wi.error LIKE '` + helperMergeWaits + `%'))))
		 AND NOT EXISTS (SELECT 1 FROM terminal_sessions ts JOIN targets ON targets.id = ts.target_id
				WHERE ts.id = watchman_arming.ref_id AND ` + watchmanCloseDueSQL + `)`

// PruneWatchmanArming removes arming rows nothing can be decided for any
// more: a session row upkeep may drop (WatchmanSessionArmingPrunedSQL) and
// a target row whose target is gone. A target with no live session stays
// armed (a new session under it is handed to the twin). n is how many went.
//
// Upkeep calls it after the goal chats' lines, which are only read while a
// row is left. The other writers are the owner's hand-over and Take back and
// a goal's reach. One statement decides on the session's state at that
// moment, so a row written for a live session stays, and a row another
// writer took first is not counted.
func (db *DB) PruneWatchmanArming() (n int64, err error) {
	res, err := db.Exec(`DELETE FROM watchman_arming WHERE
		(scope = 'session' AND `+WatchmanSessionArmingPrunedSQL+`)
		OR (scope = 'target' AND NOT EXISTS (SELECT 1 FROM targets t WHERE t.id = watchman_arming.ref_id))`,
		WatchmanStartPending, WatchmanStartClaimed)
	if err != nil {
		return 0, fmt.Errorf("pruning watchman arming: %w", err)
	}
	return res.RowsAffected()
}

// ListWatchmanArming returns every arming row, oldest first.
func (db *DB) ListWatchmanArming() ([]WatchmanArming, error) {
	return db.ListWatchmanArmingContext(context.Background())
}

// ListWatchmanArmingContext is ListWatchmanArming under ctx.
func (db *DB) ListWatchmanArmingContext(ctx context.Context) ([]WatchmanArming, error) {
	rows, err := db.QueryContext(ctx, `SELECT scope, ref_id, armed_at, armed_by FROM watchman_arming ORDER BY armed_at, id`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman arming: %w", err)
	}
	defer rows.Close()
	var out []WatchmanArming
	for rows.Next() {
		var a WatchmanArming
		var at string
		if err := rows.Scan(&a.Scope, &a.RefID, &at, &a.ArmedBy); err != nil {
			return nil, err
		}
		if a.ArmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parsing watchman armed_at %q: %w", at, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// armedSessionsFrom selects live (not finished, not being deleted) sessions
// armed directly, or whose ticket sits in the subtree of an armed target. A
// session of a kind Watchman cannot take (agentkind.Descriptor.Unguarded) is
// in neither. A function: the kinds register after this package's init.
func armedSessionsFrom() string { return armedSessionsOn(watchmanArmingTable) }

func armedSessionsOn(arming string) string {
	return armedTargetsCTE(arming) + `
	SELECT ts.id, ts.project_id, ts.folder_path, p.folder_path, COALESCE(ts.target_id, 0) AS target_id, ts.kind
	FROM terminal_sessions ts JOIN projects p ON p.id = ts.project_id
	WHERE ts.finished_at IS NULL AND ts.` + NotDeletingSQL + ` AND ts.kind <> 'shell'` + agentkind.SQLGuarded("ts.kind") + `
	  AND (EXISTS (SELECT 1 FROM ` + arming + ` a WHERE a.scope = 'session' AND a.ref_id = ts.id)
	       OR ts.target_id IN (SELECT id FROM sub))`
}

// armedTargetsCTE opens a statement with sub(id): the armed targets of
// arming and every target below them.
func armedTargetsCTE(arming string) string {
	return `
	WITH RECURSIVE sub(id) AS (
		SELECT ref_id FROM ` + arming + ` WHERE scope = 'target'
		UNION
		SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id
	)`
}

// WatchmanLiveSessions lists the live workbench agent sessions — the ones
// that can be armed — by id.
func (db *DB) WatchmanLiveSessions() ([]ArmedSession, error) {
	rows, err := db.Query(`SELECT ts.id, ts.project_id, ts.folder_path, p.folder_path, COALESCE(ts.target_id, 0), ts.kind
		FROM terminal_sessions ts JOIN projects p ON p.id = ts.project_id
		WHERE ts.finished_at IS NULL AND ts.` + NotDeletingSQL + ` AND ts.kind <> 'shell'` + agentkind.SQLGuarded("ts.kind") + ` ORDER BY ts.id`)
	if err != nil {
		return nil, fmt.Errorf("listing live workbench sessions: %w", err)
	}
	return scanArmedSessions(rows)
}

// WatchmanTargetWorkbench is the workbench target id lives on; 0 when it
// lives on no workbench, sql.ErrNoRows when there is no such target.
func (db *DB) WatchmanTargetWorkbench(id int64) (int64, error) {
	var wb sql.NullInt64
	if err := db.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, id).Scan(&wb); err != nil {
		return 0, fmt.Errorf("reading target %d: %w", id, err)
	}
	return wb.Int64, nil
}

func scanArmedSessions(rows *sql.Rows) ([]ArmedSession, error) {
	defer rows.Close()
	var out []ArmedSession
	for rows.Next() {
		var s ArmedSession
		if err := rows.Scan(&s.SessionID, &s.WorkbenchID, &s.Folder, &s.WorkbenchFolder, &s.TargetID, &s.Kind); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// WatchmanArmedSessions lists the live sessions the twin may decide for.
func (db *DB) WatchmanArmedSessions() ([]ArmedSession, error) {
	return db.WatchmanArmedSessionsContext(context.Background())
}

// WatchmanArmedSessionsContext is WatchmanArmedSessions under ctx.
func (db *DB) WatchmanArmedSessionsContext(ctx context.Context) ([]ArmedSession, error) {
	rows, err := db.QueryContext(ctx, armedSessionsFrom()+` ORDER BY ts.id`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman armed sessions: %w", err)
	}
	return scanArmedSessions(rows)
}

// WatchmanSessionsTargetWouldCover lists the sessions arming target alone would cover,
// by id: the rule of armedSessionsOn over that one row, as if it were armed.
// Read in the arm's transaction it is what the arming covers when it commits.
func WatchmanSessionsTargetWouldCover(ctx context.Context, q Querier, target int64) ([]ArmedSession, error) {
	rows, err := q.QueryContext(ctx, `WITH one_arming(scope, ref_id) AS (SELECT 'target', ?)
		SELECT * FROM (`+armedSessionsOn("one_arming")+`) ORDER BY id`, target)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions under target %d: %w", target, err)
	}
	list, err := scanArmedSessions(rows)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions under target %d: %w", target, err)
	}
	return list, nil
}

// WatchmanSessionArmed reports whether sessionID is one of the armed sessions.
func (db *DB) WatchmanSessionArmed(sessionID int64) (bool, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM (`+armedSessionsFrom()+` AND ts.id = ?)`, sessionID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking watchman arming of session %d: %w", sessionID, err)
	}
	return n > 0, nil
}

// WatchmanArmedSession is session sessionID when it is armed, in one read
// (the guard hook's whole cost on an unarmed session); armed is false
// otherwise.
func (db *DB) WatchmanArmedSession(sessionID int64) (s ArmedSession, armed bool, err error) {
	rows, err := db.Query(armedSessionsFrom()+` AND ts.id = ?`, sessionID)
	if err != nil {
		return ArmedSession{}, false, fmt.Errorf("reading watchman arming of session %d: %w", sessionID, err)
	}
	list, err := scanArmedSessions(rows)
	if err != nil || len(list) == 0 {
		return ArmedSession{}, false, err
	}
	return list[0], true, nil
}

// WatchmanSessionsUnderArmedTargets maps each live session whose ticket sits
// in the subtree of an armed target to that target (the oldest-armed one
// when several cover it): such a session is decided by the twin whatever
// its own arming row, and only taking the target back returns it.
func (db *DB) WatchmanSessionsUnderArmedTargets() (map[int64]int64, error) {
	rows, err := db.Query(`
		WITH RECURSIVE sub(root, id) AS (
			SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT sub.root, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		)
		SELECT ts.id, sub.root
		FROM terminal_sessions ts
		JOIN sub ON ts.target_id = sub.id
		JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
		WHERE ts.finished_at IS NULL AND ts.` + NotDeletingSQL + ` AND ts.kind <> 'shell'` + agentkind.SQLGuarded("ts.kind") + `
		ORDER BY ts.id, a.armed_at, sub.root`)
	if err != nil {
		return nil, fmt.Errorf("listing sessions under armed targets: %w", err)
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var session, target int64
		if err := rows.Scan(&session, &target); err != nil {
			return nil, err
		}
		if _, ok := out[session]; !ok {
			out[session] = target
		}
	}
	return out, rows.Err()
}

// WatchmanSessionArming is why a live session is armed. TargetID is the
// armed target whose subtree holds the session's ticket; 0 = the session's
// own arming row, which wins when both exist (Take back removes that one).
type WatchmanSessionArming struct {
	ArmedAt  time.Time
	ArmedBy  string
	TargetID int64
}

// WatchmanSessionArmings maps every armed session (the rule of
// WatchmanArmedSessions) to its arming row: its own one, else the
// oldest-armed target that covers it.
func WatchmanSessionArmings(ctx context.Context, q Querier) (map[int64]WatchmanSessionArming, error) {
	rows, err := q.QueryContext(ctx, `
		WITH RECURSIVE sub(root, id) AS (
			SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT sub.root, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		), armed(session, target, at, by) AS (
			SELECT ref_id, 0, armed_at, armed_by FROM watchman_arming WHERE scope = 'session'
			UNION ALL
			SELECT ts.id, sub.root, a.armed_at, a.armed_by
			FROM terminal_sessions ts JOIN sub ON ts.target_id = sub.id
			JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
		)
		SELECT armed.session, armed.target, armed.at, armed.by
		FROM armed JOIN terminal_sessions ts ON ts.id = armed.session
		WHERE ts.finished_at IS NULL AND ts.`+NotDeletingSQL+` AND ts.kind <> 'shell'`+agentkind.SQLGuarded("ts.kind")+`
		ORDER BY armed.session, armed.target <> 0, armed.at, armed.target`)
	if err != nil {
		return nil, fmt.Errorf("listing why sessions are armed: %w", err)
	}
	defer rows.Close()
	out := map[int64]WatchmanSessionArming{}
	for rows.Next() {
		var session int64
		var a WatchmanSessionArming
		var at string
		if err := rows.Scan(&session, &a.TargetID, &at, &a.ArmedBy); err != nil {
			return nil, err
		}
		if _, ok := out[session]; ok {
			continue
		}
		if a.ArmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parsing watchman armed_at %q: %w", at, err)
		}
		out[session] = a
	}
	return out, rows.Err()
}
