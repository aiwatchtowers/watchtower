package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Watchman's relevance check (spec 2026-12-01-watchman-autofinish §3): the
// reads the sweep and the leaf-start check make, and the one transaction a
// close is.

// WatchmanArmedAncestor is the nearest of targetID and its ancestors that is
// armed itself (scope target): the daily budget, the cap card, the live
// check and the launch lock key on it (D3). 0 when none is, or when the
// ancestry loops (a parent cycle gets no automatic start).
func (db *DB) WatchmanArmedAncestor(targetID int64) (int64, error) {
	return watchmanArmedAncestorOn(context.Background(), db, targetID)
}

// WatchmanArmedAncestorIn is WatchmanArmedAncestor read through q.
func WatchmanArmedAncestorIn(ctx context.Context, q Querier, targetID int64) (int64, error) {
	return watchmanArmedAncestorOn(ctx, q, targetID)
}

// watchmanArmedAncestorOn is WatchmanArmedAncestor read through q (a write
// transaction re-reads it in its own snapshot). The walk has no fixed depth:
// it carries the ids it visited (",id,id,") and stops, flagged, on the first
// parent already in that path — the ancestry loops.
func watchmanArmedAncestorOn(ctx context.Context, q Querier, targetID int64) (int64, error) {
	var looped int
	var near sql.NullInt64
	err := q.QueryRowContext(ctx, `WITH RECURSIVE up(id, depth, path, looped) AS (
			SELECT ?1, 0, ',' || ?1 || ',', 0 WHERE ?1 > 0
			UNION ALL
			SELECT t.parent_id, up.depth + 1, up.path || t.parent_id || ',', instr(up.path, ',' || t.parent_id || ',') > 0
			FROM targets t JOIN up ON t.id = up.id
			WHERE t.parent_id IS NOT NULL AND up.looped = 0
		)
		SELECT EXISTS (SELECT 1 FROM up WHERE looped),
			(SELECT up.id FROM up JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = up.id ORDER BY up.depth LIMIT 1)`,
		targetID).Scan(&looped, &near)
	if err != nil {
		return 0, fmt.Errorf("reading the armed ancestor of target %d: %w", targetID, err)
	}
	if looped != 0 {
		return 0, nil
	}
	return near.Int64, nil
}

// WatchmanArmedAncestorSince is when the nearest armed one of targetID and
// its ancestors (WatchmanArmedAncestor) was armed, read through q; zero when
// none is.
func WatchmanArmedAncestorSince(ctx context.Context, q Querier, targetID int64) (time.Time, error) {
	near, err := watchmanArmedAncestorOn(ctx, q, targetID)
	if err != nil || near == 0 {
		return time.Time{}, err
	}
	var at string
	err = q.QueryRowContext(ctx, `SELECT armed_at FROM watchman_arming WHERE scope = 'target' AND ref_id = ?`, near).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the arming of target %d: %w", near, err)
	}
	since, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the arming of target %d: %w", near, err)
	}
	return since, nil
}

// WatchmanArmedWorkbench is a workbench with an armed target: ArmedAt is the
// earliest arming among its armed targets.
type WatchmanArmedWorkbench struct {
	WorkbenchID int64
	ArmedAt     time.Time
}

// WatchmanArmedTargetWorkbenches lists the workbenches that have an armed
// target, by id.
func (db *DB) WatchmanArmedTargetWorkbenches() ([]WatchmanArmedWorkbench, error) {
	rows, err := db.Query(`SELECT t.project_id, MIN(a.armed_at) FROM watchman_arming a JOIN targets t ON t.id = a.ref_id
		WHERE a.scope = 'target' AND t.project_id IS NOT NULL GROUP BY t.project_id ORDER BY t.project_id`)
	if err != nil {
		return nil, fmt.Errorf("listing the workbenches with an armed target: %w", err)
	}
	defer rows.Close()
	var out []WatchmanArmedWorkbench
	for rows.Next() {
		var w WatchmanArmedWorkbench
		var at string
		if err := rows.Scan(&w.WorkbenchID, &at); err != nil {
			return nil, fmt.Errorf("scanning a workbench with an armed target: %w", err)
		}
		if w.ArmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parsing watchman armed_at %q: %w", at, err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WatchmanHistoryIDBefore is the newest target_status_history id written
// before at (second precision, as changed_at is stored); 0 when none. A move
// in at's own second counts as after it.
func (db *DB) WatchmanHistoryIDBefore(at time.Time) (int64, error) {
	var n int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM target_status_history WHERE changed_at < ?`,
		wmTime(at.Truncate(time.Second))).Scan(&n); err != nil {
		return 0, fmt.Errorf("reading the status history before %s: %w", wmTime(at), err)
	}
	return n, nil
}

// WatchmanDoneSiblings are the titles of leafID's done siblings (the other
// children of its parent), at most limit, by id. None for a root target.
func (db *DB) WatchmanDoneSiblings(leafID int64, limit int) ([]string, error) {
	rows, err := db.Query(`SELECT s.text FROM targets s JOIN targets me ON me.id = ?
		WHERE me.parent_id IS NOT NULL AND s.parent_id = me.parent_id AND s.id != me.id AND s.status = 'done'
		ORDER BY s.id LIMIT ?`, leafID, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the done siblings of target %d: %w", leafID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("scanning a done sibling of target %d: %w", leafID, err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// WatchmanRelevanceClose is one relevance close: the leaf moves from
// WantStatus (and, when not 0, the newest history row WantHistoryID) to
// NewStatus (done for done_already, dismissed for obsolete).
type WatchmanRelevanceClose struct {
	WorkbenchID, LeafID int64
	WantStatus          string
	WantHistoryID       int64
	NewStatus           string
	// Choice is the journal item's choice: "done" or "obsolete".
	Choice                    string
	Verdict, MainHead, Reason string
	Commits                   string // the full commit ids, space-separated (the verdict row)
	Title                     string // the leaf's title, the item's question
	Comment                   string // the comment on the leaf
	Rationale                 string // the journal item's rationale
	At                        time.Time
}

// CloseWatchmanLeafForRelevance closes a leaf on a relevance verdict in one
// transaction: the leaf's arming (it or an ancestor armed) and owner_kept are
// re-read, the move is a CloseTargetIfTx compare-and-set, then the comment,
// the journal item (kind relevance, ref ('target', leaf), done answered,
// unsure) and the verdict with closed_status and the history row the close
// wrote. False, nothing written, when the target was taken back, the owner
// keeps the leaf, it is no longer a leaf (a live sub-target), a todo leaf
// got an open ask, it is held by a step, or anything moved it since the
// caller read it.
func (db *DB) CloseWatchmanLeafForRelevance(ctx context.Context, c WatchmanRelevanceClose) (bool, error) {
	closed := false
	err := db.WithTx(func(tx *sql.Tx) error {
		armed, err := watchmanTargetArmedTx(ctx, tx, c.LeafID)
		if err != nil || !armed {
			return err
		}
		var kept int
		err = tx.QueryRowContext(ctx, `SELECT owner_kept FROM watchman_relevance WHERE target_id = ?`, c.LeafID).Scan(&kept)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading the watchman relevance of target %d: %w", c.LeafID, err)
		}
		if kept != 0 {
			return nil
		}
		var blockers int
		if err := tx.QueryRowContext(ctx, `SELECT
				(SELECT COUNT(*) FROM targets c WHERE c.parent_id = ?1 AND c.status != 'dismissed')
				+ (SELECT COUNT(*) FROM owner_asks a WHERE a.target_id = ?1 AND a.status = 'open' AND ?2 = 'todo')`,
			c.LeafID, c.WantStatus).Scan(&blockers); err != nil {
			return fmt.Errorf("re-reading target %d for a relevance close: %w", c.LeafID, err)
		}
		if blockers > 0 {
			return nil
		}
		ok, err := CloseTargetIfTx(tx, c.LeafID, c.WantStatus, c.WantHistoryID, c.NewStatus, "")
		if err != nil || !ok {
			return err
		}
		var hist int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM target_status_history WHERE target_id = ?`, c.LeafID).Scan(&hist); err != nil {
			return fmt.Errorf("reading the close of target %d: %w", c.LeafID, err)
		}
		if _, err := db.AddWorkbenchCommentTx(tx, WorkbenchComment{WorkbenchID: c.WorkbenchID, TargetID: sql.NullInt64{Int64: c.LeafID, Valid: true},
			Author: "agent", AgentLabel: "Watchman", Body: c.Comment}); err != nil {
			return fmt.Errorf("commenting the close of target %d: %w", c.LeafID, err)
		}
		q := []rune(c.Title)
		if len(q) > watchmanQuestionMax {
			q = q[:watchmanQuestionMax]
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
				question, choice, rationale, unsure, created_at, decided_at)
			VALUES (?, ?, 'relevance', 'target', ?, 'done', 'answered', ?, ?, ?, 1, ?, ?)`,
			c.WorkbenchID, c.LeafID, c.LeafID, string(q), c.Choice, c.Rationale, wmTime(c.At), wmTime(c.At)); err != nil {
			return fmt.Errorf("journalling the close of target %d: %w", c.LeafID, err)
		}
		if err := PutWatchmanRelevanceTx(tx, WatchmanRelevance{TargetID: c.LeafID, MainHead: c.MainHead, Verdict: c.Verdict,
			Reason: c.Reason, Commits: c.Commits, ClosedStatus: c.NewStatus, ClosedHistoryID: hist, CheckedAt: c.At}); err != nil {
			return err
		}
		closed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return closed, nil
}

// WatchmanRelevanceOverride is a leaf Watchman closed whose status is no
// longer the one it closed it to (the agent or the owner moved it since),
// with its relevance journal item (0 when it has none).
type WatchmanRelevanceOverride struct {
	LeafID, ItemID int64
}

// WatchmanRelevanceOverrides lists the leaves of rootID's subtree that
// Watchman closed, that the owner does not keep yet, and whose status moved
// off the closed one.
func (db *DB) WatchmanRelevanceOverrides(rootID int64) ([]WatchmanRelevanceOverride, error) {
	var project sql.NullInt64
	if err := db.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, rootID).Scan(&project); err != nil {
		return nil, fmt.Errorf("reading target %d for its overridden closes: %w", rootID, err)
	}
	rows, err := db.Query(ticketSubtreeCTE+` SELECT r.target_id, COALESCE(i.id, 0) FROM watchman_relevance r
		JOIN targets t ON t.id = r.target_id
		LEFT JOIN watchman_items i ON i.kind = 'relevance' AND i.ref_kind = 'target' AND i.ref_id = r.target_id
		WHERE r.target_id IN (SELECT id FROM down) AND r.closed_status != '' AND r.owner_kept = 0 AND t.status != r.closed_status
		ORDER BY r.target_id`, rootID, project.Int64)
	if err != nil {
		return nil, fmt.Errorf("reading the overridden closes under target %d: %w", rootID, err)
	}
	defer rows.Close()
	var out []WatchmanRelevanceOverride
	for rows.Next() {
		var o WatchmanRelevanceOverride
		if err := rows.Scan(&o.LeafID, &o.ItemID); err != nil {
			return nil, fmt.Errorf("scanning an overridden close: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// MarkWatchmanItemOverridden marks a finished relevance item overridden: the
// agent or the owner moved the leaf Watchman closed. False when id is not a
// finished relevance item or is already marked.
func (db *DB) MarkWatchmanItemOverridden(id int64) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET outcome = 'overridden'
		WHERE id = ? AND kind = 'relevance' AND state = 'done' AND outcome != 'overridden'`, id)
	if err != nil {
		return false, fmt.Errorf("marking watchman item %d overridden: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ErrWatchmanSessionGone is WatchmanOwnerChangedLeaves' answer for a session
// that is being deleted or is gone: the owner's last word on its work, never
// "nothing changed".
var ErrWatchmanSessionGone = errors.New("the session is being deleted or is gone")

// WatchmanOwnerChangedLeaves reports whether the owner moved a leaf sessionID
// worked on branch — its bound target when that is a leaf, or a leaf of its
// subtree on branch in the session's folder (NULL is the home folder on both
// sides, as WatchmanSessionLeaves reads them) — back to todo or to dismissed
// at or after since (a status history row of actor owner that is a move, not
// the creation). A session being deleted, or gone, is ErrWatchmanSessionGone.
func (db *DB) WatchmanOwnerChangedLeaves(ctx context.Context, sessionID int64, branch string, since time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("reading the leaves of session %d: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	var bound, project, folder sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT target_id, project_id, workbench_folder_id FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, sessionID).
		Scan(&bound, &project, &folder)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("session %d: %w", sessionID, ErrWatchmanSessionGone)
	}
	if err == nil && !bound.Valid {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading session %d for its leaves: %w", sessionID, err)
	}
	var home int64
	if f, err := homeFolderOn(ctx, tx, project.Int64); err == nil {
		home = f.ID
	} else if !errors.Is(err, ErrWorkbenchNotFound) {
		return false, fmt.Errorf("reading the home folder of workbench %d: %w", project.Int64, err)
	}
	if !folder.Valid {
		folder = sql.NullInt64{Int64: home, Valid: true}
	}
	var n int
	err = tx.QueryRowContext(ctx, ticketSubtreeCTE+` SELECT COUNT(*) FROM targets WHERE id IN (SELECT id FROM down)
		AND `+watchmanLeafSQL+`
		AND (id = ?1 OR (?3 != '' AND `+trimmedBranch+` = ?3 AND COALESCE(workbench_folder_id, ?6) = ?5))
		AND EXISTS (SELECT 1 FROM target_status_history h WHERE h.target_id = targets.id AND h.actor = 'owner'
			AND h.from_status IS NOT NULL AND h.to_status IN ('todo', 'dismissed') AND h.changed_at >= ?4)`,
		bound.Int64, project.Int64, strings.TrimSpace(branch), wmTime(since), folder.Int64, home).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading the owner's moves on the leaves of session %d: %w", sessionID, err)
	}
	return n > 0, nil
}

// PutWatchmanRelevanceVerdict writes a verdict that closed nothing (main's
// head, the verdict, why, the commits). It never touches a recorded close: a
// row whose closed_status is set is left as it is (false), so a stale check
// that read the leaf before Watchman's own close cannot erase the close.
func (db *DB) PutWatchmanRelevanceVerdict(r WatchmanRelevance) (bool, error) {
	res, err := db.Exec(`INSERT INTO watchman_relevance (target_id, main_head, verdict, reason, commits, checked_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(target_id) DO UPDATE SET main_head = excluded.main_head, verdict = excluded.verdict, reason = excluded.reason,
			commits = excluded.commits, checked_at = excluded.checked_at
		WHERE watchman_relevance.closed_status = ''`,
		r.TargetID, r.MainHead, r.Verdict, r.Reason, r.Commits, wmTime(r.CheckedAt))
	if err != nil {
		return false, fmt.Errorf("writing the watchman relevance verdict of target %d: %w", r.TargetID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanArmedTargetIDs lists the armed targets (scope target), by id.
func (db *DB) WatchmanArmedTargetIDs() ([]int64, error) {
	rows, err := db.Query(`SELECT ref_id FROM watchman_arming WHERE scope = 'target' ORDER BY ref_id`)
	if err != nil {
		return nil, fmt.Errorf("listing the armed targets: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning an armed target: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// watchmanCoveredStartWhere is the test that a leaf's move to in_progress
// (h, its leaf t) was made while an arming covering the leaf (a) stood: the
// move's history row is no older than that arming (second precision; a
// move in the arming's own second counts).
const watchmanCoveredStartWhere = `h.to_status = 'in_progress' AND t.project_id IS NOT NULL
		  AND h.changed_at >= substr(a.armed_at, 1, 19) || 'Z'
		  AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed')`

// WatchmanLeafStartCovered reports whether the leaf start historyID still
// counts as WatchmanCoveredLeafStarts counts it: an arming of the leaf or of
// one of its ancestors stands and is no newer than the move. A take-back and
// a re-arm since leave an older start uncovered. It walks the start's
// ancestors only.
func (db *DB) WatchmanLeafStartCovered(historyID int64) (bool, error) {
	var ok bool
	err := db.QueryRow(`WITH RECURSIVE up(id) AS (
			SELECT target_id FROM target_status_history WHERE id = ?1
			UNION
			SELECT p.parent_id FROM targets p JOIN up ON p.id = up.id WHERE p.parent_id IS NOT NULL
		)
		SELECT EXISTS (SELECT 1 FROM target_status_history h
			JOIN targets t ON t.id = h.target_id
			JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id IN (SELECT id FROM up)
			WHERE h.id = ?1 AND `+watchmanCoveredStartWhere+`)`, historyID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("reading whether leaf start %d is covered by an arming: %w", historyID, err)
	}
	return ok, nil
}

// WatchmanCoveredLeafStarts is WatchmanLeafStarts restricted to the moves
// made while an arming covering the leaf stood: the move's history row is no
// older than that arming (second precision; a move in the arming's own
// second counts). Among several such armings the one armed first is
// ArmedTargetID.
func (db *DB) WatchmanCoveredLeafStarts(afterHistoryID int64) ([]LeafStart, error) {
	rows, err := db.Query(`WITH RECURSIVE sub(armed, id) AS (
			SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT sub.armed, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		)
		SELECT h.id, t.id, sub.armed, t.project_id FROM target_status_history h
		JOIN targets t ON t.id = h.target_id
		JOIN sub ON sub.id = t.id
		JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.armed
		WHERE h.id > ? AND `+watchmanCoveredStartWhere+`
		ORDER BY h.id, a.armed_at, sub.armed`, afterHistoryID)
	if err != nil {
		return nil, fmt.Errorf("listing watchman leaf starts: %w", err)
	}
	defer rows.Close()
	var out []LeafStart
	for rows.Next() {
		var s LeafStart
		if err := rows.Scan(&s.HistoryID, &s.LeafID, &s.ArmedTargetID, &s.WorkbenchID); err != nil {
			return nil, fmt.Errorf("scanning a watchman leaf start: %w", err)
		}
		if n := len(out); n > 0 && out[n-1].HistoryID == s.HistoryID {
			continue // a later covering arming of the same move
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// LatestTargetStatusHistoryID is the newest target_status_history id of
// targetID; 0 when it has none.
func (db *DB) LatestTargetStatusHistoryID(targetID int64) (int64, error) {
	var n int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM target_status_history WHERE target_id = ?`, targetID).Scan(&n); err != nil {
		return 0, fmt.Errorf("reading the status history of target %d: %w", targetID, err)
	}
	return n, nil
}

// WatchmanItemOpenAndArmed reports whether item id is still open (not done)
// and Watchman may still act for it (WatchmanItemArmed on its session and
// target). False for an item that is gone.
func (db *DB) WatchmanItemOpenAndArmed(id int64) (bool, error) {
	var state string
	var session, target sql.NullInt64
	err := db.QueryRow(`SELECT state, session_id, target_id FROM watchman_items WHERE id = ?`, id).Scan(&state, &session, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading watchman item %d: %w", id, err)
	}
	if state == "done" {
		return false, nil
	}
	return db.WatchmanItemArmed(session.Int64, target.Int64)
}

// WatchmanGateLeaf is a leaf the merge gate decides on, with its verdict row
// (nil when it has none).
type WatchmanGateLeaf struct {
	Target    Target
	Relevance *WatchmanRelevance
}

// WatchmanSessionGate reads, in one read-only transaction, what the merge
// gate decides on: the reason of a leaf of sessionID Watchman's own
// relevance close dismissed as obsolete at or after since ("" when none, see
// watchmanSessionObsoleteLeafTx), and the session's leaves on branch (as
// WatchmanSessionLeaves) each with its verdict. One snapshot: a close the
// relevance pass commits meanwhile is seen whole (leaf status, verdict and
// close) or not at all.
func (db *DB) WatchmanSessionGate(ctx context.Context, sessionID int64, branch string, since time.Time) (string, []WatchmanGateLeaf, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", nil, fmt.Errorf("reading the merge gate of session %d: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	reason, err := watchmanSessionObsoleteLeafTx(ctx, tx, sessionID, branch, since)
	if err != nil || reason != "" {
		return reason, nil, err
	}
	leaves, err := watchmanSessionLeavesTx(ctx, tx, sessionID, branch)
	if err != nil {
		return "", nil, err
	}
	out := make([]WatchmanGateLeaf, len(leaves))
	for i := range leaves {
		rel, err := watchmanRelevanceOn(ctx, tx, int64(leaves[i].ID))
		if err != nil {
			return "", nil, err
		}
		out[i] = WatchmanGateLeaf{Target: leaves[i], Relevance: rel}
	}
	return reason, out, nil
}

// watchmanSessionObsoleteLeafTx is the reason of a leaf sessionID worked on
// branch (its bound target, or a leaf of its subtree on branch in its
// folder, as WatchmanOwnerChangedLeaves scopes them) that Watchman's own
// relevance close dismissed as obsolete at or after since, that is still
// dismissed by that close (its newest status move) and not kept by the
// owner; "" when none.
func watchmanSessionObsoleteLeafTx(ctx context.Context, tx *sql.Tx, sessionID int64, branch string, since time.Time) (string, error) {
	var bound, project, folder sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT target_id, project_id, workbench_folder_id FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, sessionID).
		Scan(&bound, &project, &folder)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !bound.Valid) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading session %d for its leaves: %w", sessionID, err)
	}
	var home int64
	if f, err := homeFolderOn(ctx, tx, project.Int64); err == nil {
		home = f.ID
	} else if !errors.Is(err, ErrWorkbenchNotFound) {
		return "", fmt.Errorf("reading the home folder of workbench %d: %w", project.Int64, err)
	}
	if !folder.Valid {
		folder = sql.NullInt64{Int64: home, Valid: true}
	}
	var reason string
	err = tx.QueryRowContext(ctx, ticketSubtreeCTE+` SELECT r.reason FROM targets JOIN watchman_relevance r ON r.target_id = targets.id
		JOIN target_status_history h ON h.id = r.closed_history_id
		WHERE targets.id IN (SELECT id FROM down) AND `+watchmanLeafSQL+`
		AND (targets.id = ?1 OR (?3 != '' AND trim(targets.branch, ' ' || char(9, 10, 11, 12, 13)) = ?3 AND COALESCE(targets.workbench_folder_id, ?6) = ?5))
		AND targets.status = 'dismissed' AND r.closed_status = 'dismissed' AND r.owner_kept = 0 AND h.changed_at >= ?4
		AND h.id = (SELECT MAX(l.id) FROM target_status_history l WHERE l.target_id = targets.id)
		ORDER BY targets.id LIMIT 1`,
		bound.Int64, project.Int64, strings.TrimSpace(branch), wmTime(since), folder.Int64, home).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading Watchman's dismissals on the leaves of session %d: %w", sessionID, err)
	}
	return reason, nil
}
