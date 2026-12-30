package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// One Take back releases a chain of restarts (spec 4.3a). A session that was
// restarted may keep its own arming row for its open work or its live
// sub-sessions. The owner sees the new session only, so taking that one back
// releases the rows of the sessions it replaced too, and its Undo puts them
// back.

// WatchmanReplaced is the removed arming row of a replaced session.
type WatchmanReplaced struct {
	SessionID int64  `json:"session_id"`
	ArmedBy   string `json:"armed_by"`
	// ReplacedBy is the row's replaced_by_session_id, which an Undo writes
	// back unchanged.
	ReplacedBy int64 `json:"replaced_by_session_id"`
}

// replacedSessionsCTE opens a statement with old(id, linked): the sessions of
// the JSON array bound first and, with linked = 1, every session they
// replaced, directly or through others. It follows both links: a stall
// restart's watchman_starts.replaces_session_id and a check-in restart's
// watchman_arming.replaced_by_session_id.
const replacedSessionsCTE = `
	WITH RECURSIVE old(id, linked) AS (
		SELECT value, 0 FROM json_each(?)
		UNION
		SELECT s.replaces_session_id, 1 FROM watchman_starts s JOIN old ON s.session_id = old.id
		WHERE s.replaces_session_id <> 0 AND s.session_id <> 0
		UNION
		SELECT a.ref_id, 1 FROM watchman_arming a JOIN old ON a.replaced_by_session_id = old.id
		WHERE a.scope = 'session' AND a.replaced_by_session_id <> 0
	)`

// ReleaseReplacedSessionsTx deletes the own arming rows of every session that
// one of sessions replaced, directly or through others, and returns them by
// session id. The rows of sessions themselves are the caller's. Its callers
// are the four ways to release: a Take back of a session, disarm, a Take
// back of a target and a reached goal, each in the transaction that deletes
// its own row.
func ReleaseReplacedSessionsTx(tx *sql.Tx, sessions []int64) ([]WatchmanReplaced, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	seeds, err := json.Marshal(sessions)
	if err != nil {
		return nil, fmt.Errorf("releasing the replaced sessions: %w", err)
	}
	rows, err := tx.Query(replacedSessionsCTE+`
		DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id IN (SELECT id FROM old WHERE linked = 1)
		RETURNING ref_id, armed_by, replaced_by_session_id`, string(seeds))
	if err != nil {
		return nil, fmt.Errorf("releasing the replaced sessions: %w", err)
	}
	defer rows.Close()
	var out []WatchmanReplaced
	for rows.Next() {
		var r WatchmanReplaced
		if err := rows.Scan(&r.SessionID, &r.ArmedBy, &r.ReplacedBy); err != nil {
			return nil, fmt.Errorf("releasing the replaced sessions: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("releasing the replaced sessions: %w", err)
	}
	slices.SortFunc(out, func(a, b WatchmanReplaced) int { return int(a.SessionID - b.SessionID) })
	return out, nil
}

// ReplacedSessionIDs lists the sessions of rows.
func ReplacedSessionIDs(rows []WatchmanReplaced) []int64 {
	var out []int64 // nil for no rows, so a result without them has no list
	for _, r := range rows {
		out = append(out, r.SessionID)
	}
	return out
}

// RestoreReplacedSessionsTx is the Undo of ReleaseReplacedSessionsTx: it puts
// back the rows whose reason holds — the prune's own rule
// (watchmanSessionArmingPrunedSQL), so the upkeep never drops one just put
// back — and returns their sessions. A session handed over again since keeps
// the row it has.
func RestoreReplacedSessionsTx(tx *sql.Tx, replaced []WatchmanReplaced, now time.Time) ([]int64, error) {
	var put []int64
	for _, r := range replaced {
		ok, err := armWatchman(tx, WatchmanArming{Scope: "session", RefID: r.SessionID, ArmedAt: now, ArmedBy: r.ArmedBy, ReplacedBy: r.ReplacedBy})
		if err != nil {
			return nil, err
		}
		if ok {
			put = append(put, r.SessionID)
		}
	}
	if len(put) == 0 {
		return nil, nil
	}
	ids, err := json.Marshal(put)
	if err != nil {
		return nil, fmt.Errorf("putting back the replaced sessions: %w", err)
	}
	// All are in before one is judged: what covers a sub-session may be
	// another row of the same chain.
	//nolint:gosec // G202: watchmanSessionArmingPrunedSQL is the package's own constant predicate; every value is a bound arg.
	rows, err := tx.Query(`DELETE FROM watchman_arming WHERE scope = 'session'
		AND `+watchmanSessionArmingPrunedSQL()+`
		AND ref_id IN (SELECT value FROM json_each(?)) RETURNING ref_id`,
		WatchmanStartPending, WatchmanStartClaimed, wmTime(now), string(ids))
	if err != nil {
		return nil, fmt.Errorf("putting back the replaced sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("putting back the replaced sessions: %w", err)
		}
		put = slices.DeleteFunc(put, func(p int64) bool { return p == id })
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("putting back the replaced sessions: %w", err)
	}
	return put, nil
}

// linkReplacedSessionsTx writes newID as the replacement on the own arming
// row of every session oldID had replaced, by either link, so a later Take
// back of newID reaches them also when oldID keeps no row.
func linkReplacedSessionsTx(tx *sql.Tx, oldID, newID int64) error {
	if _, err := tx.Exec(replacedSessionsCTE+`
		UPDATE watchman_arming SET replaced_by_session_id = ?
		WHERE scope = 'session' AND ref_id <> ? AND ref_id IN (SELECT id FROM old WHERE linked = 1)`,
		fmt.Sprintf("[%d]", oldID), newID, newID); err != nil {
		return fmt.Errorf("linking the sessions %d replaced to %d: %w", oldID, newID, err)
	}
	return nil
}

// WatchmanSessionsUnderTargetTx lists the sessions, in any state, whose
// target is target or one below it: whose replaced sessions a Take back of
// target releases.
func WatchmanSessionsUnderTargetTx(tx *sql.Tx, target int64) ([]int64, error) {
	rows, err := tx.Query(`WITH RECURSIVE sub(id) AS (
			SELECT ? UNION SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id)
		SELECT ts.id FROM terminal_sessions ts WHERE ts.target_id IN (SELECT id FROM sub) ORDER BY ts.id`, target)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions under target %d: %w", target, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("listing the sessions under target %d: %w", target, err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the sessions under target %d: %w", target, err)
	}
	return out, nil
}

// DisarmWatchmanTarget takes target back in one transaction: its arming row,
// the own rows of the sessions replaced by a session under it, and the marks of
// closes that stood on either (LiftUncoveredCloses). ok is
// false, and nothing is written, when the target was not handed over.
func (db *DB) DisarmWatchmanTarget(target int64) (ok bool, released []int64, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		a, err := DeleteWatchmanArmingTx(tx, "target", target)
		if err != nil || a == nil {
			return err
		}
		sessions, err := WatchmanSessionsUnderTargetTx(tx, target)
		if err != nil {
			return err
		}
		rows, err := ReleaseReplacedSessionsTx(tx, sessions)
		if err != nil {
			return err
		}
		ok, released = true, ReplacedSessionIDs(rows)
		return LiftUncoveredCloses(context.Background(), tx)
	})
	if err != nil {
		return false, nil, fmt.Errorf("taking back target %d: %w", target, err)
	}
	return ok, released, nil
}
