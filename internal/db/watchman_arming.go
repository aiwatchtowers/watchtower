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
	// ReplacedBy marks the row a check-in's restart left with the session it
	// replaced: the session that replaced it, 0 = none (00288). One Take back
	// of that session releases this row too (ReleaseReplacedSessionsTx).
	ReplacedBy int64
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
	res, err := ex.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by, replaced_by_session_id) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(scope, ref_id) DO NOTHING`, a.Scope, a.RefID, wmArmTime(a.ArmedAt), a.ArmedBy, a.ReplacedBy)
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
	err := tx.QueryRow(`DELETE FROM watchman_arming WHERE scope = ? AND ref_id = ? RETURNING armed_at, armed_by, replaced_by_session_id`,
		scope, refID).Scan(&at, &a.ArmedBy, &a.ReplacedBy)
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

// watchmanSessionArmingPrunedSQL is true for a session-scope watchman_arming
// row (unaliased) nothing can be decided for any more: its session is gone,
// finished or being deleted — unless the session finished normally (still
// there, not being deleted) and its handover is still the twin's (queued,
// deciding, or answered "Continue" with its next session still owed) or its
// merge item is still open (queued, deciding or waiting_fix: the merge step
// runs after the session ended) or its approved work still waits for the
// parent session's merge (HelperMergeWaits; the mark goes in the transaction
// that queues the merge item, so no moment is without either) or a live
// sub-session, at any depth, is covered through it, or a finished one with
// work still open (coversWorkSQL) — or, whatever became of the session, an
// approved branch waits, or a review is being decided under a running lease,
// under its name (heldThroughMarkSQL): the row is then how the next pass knows that a deleted
// parent was not taken back, and the owner's card ends the mark. A session whose
// close after its merge is due (watchmanCloseDueSQL, the condition of
// WatchmanClosableSessions) keeps its row until it is deleted, marked by a
// close under way or not: the close re-reads the row at each step, and a row
// gone means the owner took the session back. It binds three positional ?:
// WatchmanStartPending, WatchmanStartClaimed, wmTime(now). PruneWatchmanArming deletes
// these rows, and an Undo puts back none of them
// (RestoreReplacedSessionsTx). A function, as armedSessionsFrom.
func watchmanSessionArmingPrunedSQL() string {
	return `NOT EXISTS (SELECT 1 FROM terminal_sessions ts
			WHERE ts.id = watchman_arming.ref_id AND ts.finished_at IS NULL AND ts.` + NotDeletingSQL + `)
		 AND NOT (EXISTS (SELECT 1 FROM terminal_sessions ts
				WHERE ts.id = watchman_arming.ref_id AND ts.finished_at IS NOT NULL AND ts.` + NotDeletingSQL + `)
			AND EXISTS (SELECT 1 FROM watchman_items wi
				WHERE wi.session_id = watchman_arming.ref_id
				  AND ((wi.kind = 'handover' AND (wi.state IN ('queued', 'deciding') OR (wi.state = 'done' AND wi.error IN (?, ?))))
				    OR (wi.kind = 'merge' AND wi.state IN ('queued', 'deciding', 'waiting_fix'))
				    OR (` + helperMergeOwedSQL + `))))
		 AND watchman_arming.ref_id NOT IN (` + coversWorkSQL() + `)
		 AND NOT ` + heldThroughMarkSQL(helperMergeHoldsSQL, "watchman_arming.ref_id") + wmArmingPrunedTail
}

// wmArmingPrunedTail is the end of watchmanSessionArmingPrunedSQL: no close is
// due. Its own declaration, as it alone reads a session being deleted on
// purpose (TestProj17_DeletingRowsLeaveEveryList names it).
var wmArmingPrunedTail = `
		 AND NOT EXISTS (SELECT 1 FROM terminal_sessions ts JOIN targets ON targets.id = ts.target_id
				WHERE ts.id = watchman_arming.ref_id AND ` + watchmanCloseDueSQL + `)`

// PruneWatchmanArming removes arming rows nothing can be decided for any
// more: a session row upkeep may drop (watchmanSessionArmingPrunedSQL) and
// a target row whose target is gone. A target with no live session stays
// armed (a new session under it is handed to the twin). n is how many went.
//
// Upkeep calls it after the goal chats' lines, which are only read while a
// row is left. The other writers are the owner's hand-over and Take back and
// a goal's reach. One statement decides on the session's state at that
// moment, so a row written for a live session stays, and a row another
// writer took first is not counted. A sub-session whose row is written after
// it is not covered: the parent's row was gone first.
func (db *DB) PruneWatchmanArming() (n int64, err error) {
	return db.PruneWatchmanArmingAt(time.Now())
}

// PruneWatchmanArmingAt is PruneWatchmanArming at now.
func (db *DB) PruneWatchmanArmingAt(now time.Time) (n int64, err error) {
	res, err := db.Exec(`DELETE FROM watchman_arming WHERE
		(scope = 'session' AND `+watchmanSessionArmingPrunedSQL()+`)
		OR (scope = 'target' AND NOT EXISTS (SELECT 1 FROM targets t WHERE t.id = watchman_arming.ref_id))`,
		WatchmanStartPending, WatchmanStartClaimed, wmTime(now))
	if err != nil {
		return 0, fmt.Errorf("pruning watchman arming: %w", err)
	}
	return res.RowsAffected()
}

// ListWatchmanArming returns the arming in force, oldest first. The row of a
// session that is deleted or being deleted is left out, whether it waits for
// the upkeep or for the owner's card of an approved branch
// (heldThroughMarkSQL): it hands nothing over, so it is not shown and keeps no
// Mac awake.
func (db *DB) ListWatchmanArming() ([]WatchmanArming, error) {
	return db.ListWatchmanArmingContext(context.Background())
}

// ListWatchmanArmingContext is ListWatchmanArming under ctx.
func (db *DB) ListWatchmanArmingContext(ctx context.Context) ([]WatchmanArming, error) {
	rows, err := db.QueryContext(ctx, `SELECT scope, ref_id, armed_at, armed_by, replaced_by_session_id FROM watchman_arming
		WHERE scope <> 'session' OR EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.id = watchman_arming.ref_id AND ts.`+NotDeletingSQL+`)
		ORDER BY armed_at, id`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman arming: %w", err)
	}
	defer rows.Close()
	var out []WatchmanArming
	for rows.Next() {
		var a WatchmanArming
		var at string
		if err := rows.Scan(&a.Scope, &a.RefID, &at, &a.ArmedBy, &a.ReplacedBy); err != nil {
			return nil, err
		}
		if a.ArmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parsing watchman armed_at %q: %w", at, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Which sessions Watchman has comes in two readings (spec 4.3a, D34).
//
// Covered in its own right: the session has its own arming row, or its ticket
// sits in the subtree of an armed target. It is what Watchman needs to act on
// a branch, a target or a session's life: a merge, a start, a restart, a
// close (ownArmedSessionsFrom, WatchmanItemArmed).
//
// Covered: that, or its parent session is covered and both are in one
// workbench, at any depth. It is what Watchman needs to decide or speak for
// the session: its asks, reviews, permission requests, checks, lines, pings
// (armedSessionsFrom, WatchmanItemCovered).
//
// Nothing of it is stored: each read computes it, so a Take back, a finish or
// a moved target counts from the next one. The walk is written here only.

// armedSessionsFrom selects the live (not finished, not being deleted)
// sessions Watchman covers. A session of a kind it cannot take
// (agentkind.Descriptor.Unguarded) is never one. A function: the kinds
// register after this package's init.
func armedSessionsFrom() string { return armedSessionsOn(watchmanArmingTable) }

func armedSessionsOn(arming string) string {
	return armedTargetsCTE(arming) + `, ` + coveredCTE(arming) + `
	SELECT ts.id, ts.project_id, ts.folder_path, p.folder_path, COALESCE(ts.target_id, 0) AS target_id, ts.kind
	FROM terminal_sessions ts JOIN projects p ON p.id = ts.project_id
	WHERE ts.finished_at IS NULL AND ts.` + NotDeletingSQL + ` AND ts.id IN (SELECT id FROM covered)`
}

// ownArmedSessionsFrom is armedSessionsFrom of the sessions covered in their
// own right only.
func ownArmedSessionsFrom() string { return ownArmedSessionsOn(watchmanArmingTable) }

func ownArmedSessionsOn(arming string) string {
	return armedTargetsCTE(arming) + `
	SELECT ts.id, ts.project_id, ts.folder_path, p.folder_path, COALESCE(ts.target_id, 0) AS target_id, ts.kind
	FROM terminal_sessions ts JOIN projects p ON p.id = ts.project_id
	WHERE ts.finished_at IS NULL AND ts.` + NotDeletingSQL + ` AND ` + ownArmedSQL("ts", arming)
}

// ownArmedSQL is true for the terminal_sessions row ts, finished or not, that
// is covered in its own right under arming; the statement has a CTE sub with
// the column id (armedTargetsCTE).
func ownArmedSQL(ts, arming string) string {
	return coverableSQL(ts) + `
	  AND (` + ts + `.id IN (SELECT ref_id FROM ` + arming + ` WHERE scope = 'session')
	       OR ` + ts + `.target_id IN (SELECT id FROM sub))`
}

// coverableSQL is true for a terminal_sessions row ts Watchman could have at
// all: not being deleted, not a shell, of a kind with a guard.
func coverableSQL(ts string) string {
	return ts + `.` + NotDeletingSQL + ` AND ` + ts + `.kind <> 'shell'` + agentkind.SQLGuarded(ts+".kind")
}

// coveredCTE is the walk: the CTEs own(id, project_id) and covered(id,
// project_id, via), to follow a CTE sub with the column id. Finished sessions
// are in both, so a sub-session stays covered through a finished parent; via
// is the covering session, the nearest one at or above id that is covered in
// its own right (id itself then). It goes down from own by parent_session_id
// and stops at another workbench and at what coverableSQL refuses. UNION ends
// a loop of parents. The reads here and below also write NotDeletingSQL out,
// where TestProj17_DeletingRowsLeaveEveryList looks for it.
func coveredCTE(arming string) string {
	return `own(id, project_id) AS (
		SELECT o.id, o.project_id FROM terminal_sessions o WHERE o.` + NotDeletingSQL + ` AND ` + ownArmedSQL("o", arming) + `
	), covered(id, project_id, via) AS (
		SELECT id, project_id, id FROM own
		UNION
		SELECT c.id, c.project_id, covered.via
		FROM covered JOIN terminal_sessions c ON c.parent_session_id = covered.id AND c.project_id = covered.project_id
		WHERE c.id NOT IN (SELECT id FROM own) AND c.` + NotDeletingSQL + ` AND ` + coverableSQL("c") + `
	)`
}

// coversLiveSubSessionSQL selects the sessions a live sub-session, at any
// depth, is covered through.
func coversLiveSubSessionSQL() string {
	return armedTargetsCTE(watchmanArmingTable) + `, ` + coveredCTE(watchmanArmingTable) + `
	SELECT covered.via FROM covered JOIN terminal_sessions ts ON ts.id = covered.id
	WHERE covered.via <> covered.id AND ts.finished_at IS NULL AND ts.` + NotDeletingSQL
}

// coversWorkSQL is coversLiveSubSessionSQL plus the finished sub-sessions
// with work left: a handover still to be decided, which nobody would answer
// without the cover, or an approved branch no parent has taken yet, which
// nobody would tell the owner about (ParkLeftBranch).
func coversWorkSQL() string {
	return armedTargetsCTE(watchmanArmingTable) + `, ` + coveredCTE(watchmanArmingTable) + `
	SELECT covered.via FROM covered JOIN terminal_sessions ts ON ts.id = covered.id
	WHERE covered.via <> covered.id AND ts.` + NotDeletingSQL + ` AND (ts.finished_at IS NULL
	  OR EXISTS (SELECT 1 FROM watchman_items wi WHERE wi.session_id = ts.id
		AND ((wi.kind = 'handover' AND wi.state IN ('queued', 'deciding')) OR (` + helperMergeOwedSQL + `))))`
}

// WatchmanCoversLiveSubSession reports whether a live sub-session, at any
// depth, is covered through sessionID.
func (db *DB) WatchmanCoversLiveSubSession(ctx context.Context, sessionID int64) (covers bool, err error) {
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (`+coversLiveSubSessionSQL()+` AND covered.via = ?))`,
		sessionID).Scan(&covers); err != nil {
		return false, fmt.Errorf("reading the sub-sessions of session %d: %w", sessionID, err)
	}
	return covers, nil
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

// WatchmanSessionOwnArmed reports whether live session sessionID is covered in
// its own right: Watchman may restart, stop or close it, not only answer it.
func (db *DB) WatchmanSessionOwnArmed(ctx context.Context, sessionID int64) (bool, error) {
	return watchmanSessionOwnArmed(ctx, db, sessionID)
}

func watchmanSessionOwnArmed(ctx context.Context, q Querier, sessionID int64) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+ownArmedSessionsFrom()+` AND ts.id = ?)`, sessionID).Scan(&n); err != nil {
		return false, fmt.Errorf("checking whether session %d is handed over by itself: %w", sessionID, err)
	}
	return n > 0, nil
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
// its own arming row, and only taking the target back returns it. A session
// covered only through its parent is not in it (WatchmanSessionArmings names
// its covering session).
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

// WatchmanSessionArming is why a live session is armed. SessionID is the
// covering session, the nearest one above it that is covered in its own
// right; 0 = the session is itself. TargetID is the armed target whose subtree
// holds the ticket of the session (the covering one, when SessionID is set); 0
// = that session's own arming row, which wins when both exist (Take back
// removes that one).
type WatchmanSessionArming struct {
	ArmedAt   time.Time
	ArmedBy   string
	TargetID  int64
	SessionID int64
}

// OwnRow reports whether the session's own arming row decides: the only one a
// Take back of the session removes.
func (a WatchmanSessionArming) OwnRow() bool { return a.TargetID == 0 && a.SessionID == 0 }

// WatchmanSessionArmings maps every armed session (the rule of
// WatchmanArmedSessions) to its arming row: its own one, else the
// oldest-armed target that covers it, else the row of its covering session
// by the same order.
func WatchmanSessionArmings(ctx context.Context, q Querier) (map[int64]WatchmanSessionArming, error) {
	rows, err := q.QueryContext(ctx, `
		WITH RECURSIVE sub(root, id) AS (
			SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT sub.root, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		), `+coveredCTE(watchmanArmingTable)+`, armed(session, target, at, by) AS (
			SELECT ref_id, 0, armed_at, armed_by FROM watchman_arming WHERE scope = 'session'
			UNION ALL
			SELECT ts.id, sub.root, a.armed_at, a.armed_by
			FROM terminal_sessions ts JOIN sub ON ts.target_id = sub.id
			JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
		)
		SELECT covered.id, CASE WHEN covered.via = covered.id THEN 0 ELSE covered.via END, armed.target, armed.at, armed.by
		FROM covered JOIN armed ON armed.session = covered.via JOIN terminal_sessions ts ON ts.id = covered.id
		WHERE ts.finished_at IS NULL AND ts.`+NotDeletingSQL+`
		ORDER BY covered.id, armed.target <> 0, armed.at, armed.target`)
	if err != nil {
		return nil, fmt.Errorf("listing why sessions are armed: %w", err)
	}
	defer rows.Close()
	out := map[int64]WatchmanSessionArming{}
	for rows.Next() {
		var session int64
		var a WatchmanSessionArming
		var at string
		if err := rows.Scan(&session, &a.SessionID, &a.TargetID, &at, &a.ArmedBy); err != nil {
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
