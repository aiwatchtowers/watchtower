package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"watchtower/internal/agentkind"
)

// watchmanCloseDueSQL is the SQL test that a targets row's session is due its
// close: the target is a done leaf, and the last of its WatchmanTargetMerges
// landed and was not settled by the owner without a check. The close pass
// (WatchmanClosableSessionsOn) and the prune that must not drop a session
// still waiting for that pass (watchmanSessionArmingPrunedSQL) share it. It is
// the rule of watchmanact.MergedHeads, the judge of the merge: one that
// MergedHeads refuses must not be due here, or its row would never be pruned.
var watchmanCloseDueSQL = `targets.status = 'done' AND ` + watchmanLeafSQL + `
			  AND COALESCE((` + strings.NewReplacer("?1", "targets.id", "?2", "targets.project_id", "?3", watchmanHomeOfTargetSQL).Replace(
	ticketSubtreeCTE+` SELECT wi.outcome = 'merged' AND wi.rationale IS NOT '`+WatchmanSettledByOwner+`'`+watchmanTargetMergesSQL) + `
			       ORDER BY COALESCE(wi.decided_at, wi.created_at) DESC, wi.id DESC LIMIT 1), 0)`

// watchmanHomeOfTargetSQL is homeFolderOrZero of a targets row's workbench.
const watchmanHomeOfTargetSQL = `COALESCE((SELECT f.id FROM workbench_folders f JOIN projects p ON p.id = f.workbench_id
			         WHERE f.workbench_id = targets.project_id ` + homeFolderOrderSQL + `), 0)`

// WatchmanClosableSessions are the sessions the twin may close after their
// merge (spec 2026-12-29-watchman-manager §4.6), finished ones too, by id:
// each has coverage of its own (its own arming row, or its target or one
// above it armed; a covered parent session gives none), its close is due
// (watchmanCloseDueSQL), no agent session names it as its parent, and nothing
// of it is still waited for: no open ask, no twin item still to be decided, no
// next session its hand-over owes. only != 0 asks about that session alone.
// Which heads were merged, and whether anything unsaved is left, is not read
// here (watchmanact.MergedHeads, sessioncleanup.CloseChecks).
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
// or a check-in began; the session id follows.
const watchmanCloseSource = "close_session:"

// WatchmanCloseIntent is a close that the twin, or a check-in, began and has not
// settled: written with the session's mark (Stamp), dropped with its delete.
// One that is left is a close that died or was refused in between. The mark is
// taken by one close at a time, so a session has one intent.
type WatchmanCloseIntent struct {
	WorkbenchID int64  `json:"-"`
	SessionID   int64  `json:"session"`
	TargetID    int64  `json:"target"`
	Stamp       string `json:"stamp"`
	Stopped     bool   `json:"stopped"` // the close stopped the session's agent
	// Checkin: a check-in's close, in another process than the twin's, which
	// says itself how it ended.
	Checkin bool `json:"checkin,omitempty"`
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

// LiftUncoveredCloses ends, in the transaction of the owner's Take back (or
// disarm), each unsettled close of a session that has no coverage of its own
// left: its mark goes, if the row still carries the close's stamp, and its
// intent, so no "Closed" line follows. The app's launch requeue then finds no
// mark, its delete by the old stamp removes nothing, and a close under way gets
// ErrCloseMarkLost. A worktree already removed is not brought back. A row
// already gone was closed before the owner came: its intent stays for the line
// (SettleWatchmanClose). A mark with no intent is another writer's delete, the
// owner's own among them, and stays.
func LiftUncoveredCloses(ctx context.Context, tx *sql.Tx) error {
	intents, err := watchmanCloseIntentsOn(ctx, tx)
	if err != nil {
		return err
	}
	for _, i := range intents {
		var covered bool
		err := tx.QueryRowContext(ctx, armedTargetsCTE(watchmanArmingTable)+`
			SELECT EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'session' AND a.ref_id = ts.id)
			    OR EXISTS (SELECT 1 FROM sub WHERE sub.id = ts.target_id)
			FROM terminal_sessions ts WHERE ts.id = ?`, i.SessionID).Scan(&covered)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && covered) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading who covers session %d: %w", i.SessionID, err)
		}
		if err := i.liftMark(ctx, tx); err != nil {
			return err
		}
		if _, err := DropWatchmanCloseIntent(ctx, tx, i.SessionID); err != nil {
			return err
		}
	}
	return nil
}

// liftMark takes the close's own mark off its session; another's stays.
func (i WatchmanCloseIntent) liftMark(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ? AND delete_requested_at = ?`, i.SessionID, i.Stamp)
	if err != nil {
		return fmt.Errorf("taking the close mark off session %d: %w", i.SessionID, err)
	}
	return nil
}

// WatchmanCloseIntents are the closes not settled yet. One that
// cannot be read is logged and left out: it must not keep the others hidden.
func (db *DB) WatchmanCloseIntents(ctx context.Context) ([]WatchmanCloseIntent, error) {
	return watchmanCloseIntentsOn(ctx, db)
}

func watchmanCloseIntentsOn(ctx context.Context, q Querier) ([]WatchmanCloseIntent, error) {
	rows, err := q.QueryContext(ctx, `SELECT workbench_id, cursor FROM watchman_cursors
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
			// Not its text: this package cannot redact it (logredact imports it).
			log.Printf("db: an unsettled close of workbench %d is unreadable (%T, %d bytes); skipped", wb, err, len(raw))
			continue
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
// the app's launch requeue, which finishes a marked delete, and the owner,
// whose Take back ends the close itself (LiftUncoveredCloses). The first to
// delete the row or change its stamp wins:
//   - the row is gone: closed runs, once, whoever deleted it;
//   - the row still carries the close's stamp: the mark is taken back (true),
//     so the session is listed again and closed anew with every check;
//   - another mark, or none: the close is over and nothing is written.
//
// A check-in's close may be under way while its mark stands, so it is left
// alone then: one that died there is finished by the app's launch requeue, or
// lifted by a Take back. Once the mark is gone only the intent is dropped. An
// intent another close wrote since i was read (another stamp) is not i's.
func (db *DB) SettleWatchmanClose(ctx context.Context, i WatchmanCloseIntent, closed func(*sql.Tx) error) (lifted bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		var still bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_cursors
			WHERE source = ? AND json_valid(cursor) AND json_extract(cursor, '$.stamp') = ?)`,
			watchmanCloseSource+strconv.FormatInt(i.SessionID, 10), i.Stamp).Scan(&still); err != nil || !still {
			return err
		}
		var at sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT delete_requested_at FROM terminal_sessions WHERE id = ?`, i.SessionID).Scan(&at)
		gone := errors.Is(err, sql.ErrNoRows)
		if err != nil && !gone {
			return err
		}
		if i.Checkin && !gone && at.String == i.Stamp {
			return nil
		}
		if _, err := DropWatchmanCloseIntent(ctx, tx, i.SessionID); err != nil || i.Checkin {
			return err
		}
		if gone {
			return closed(tx)
		}
		if at.String != i.Stamp {
			return nil
		}
		err = i.liftMark(ctx, tx)
		lifted = err == nil
		return err
	})
	if err != nil {
		return false, fmt.Errorf("settling the close of session %d: %w", i.SessionID, err)
	}
	return lifted, nil
}
