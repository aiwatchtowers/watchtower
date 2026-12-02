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
// armed itself (scope target); 0 when none is.
func (db *DB) WatchmanArmedAncestor(targetID int64) (int64, error) {
	var id sql.NullInt64
	err := db.QueryRow(`WITH RECURSIVE up(id, depth) AS (
			SELECT ?, 0 WHERE ? > 0
			UNION
			SELECT t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL AND up.depth < 64
		)
		SELECT up.id FROM up JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = up.id
		ORDER BY up.depth LIMIT 1`, targetID, targetID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the armed ancestor of target %d: %w", targetID, err)
	}
	return id.Int64, nil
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
	Commits                   string // the commits, space-separated
	Title                     string // the leaf's title, the item's question
	Comment                   string // the comment on the leaf
	At                        time.Time
}

// CloseWatchmanLeafForRelevance closes a leaf on a relevance verdict in one
// transaction: the leaf's arming (it or an ancestor armed) and owner_kept are
// re-read, the move is a CloseTargetIfTx compare-and-set, then the comment,
// the journal item (kind relevance, ref ('target', leaf), done answered,
// unsure) and the verdict with closed_status and the history row the close
// wrote. False, nothing written, when the target was taken back, the owner
// keeps the leaf, or anything moved it since the caller read it.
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
		rationale := strings.TrimSpace(c.Reason)
		if c.Commits != "" {
			rationale += " (" + c.Commits + ")"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
				question, choice, rationale, unsure, created_at, decided_at)
			VALUES (?, ?, 'relevance', 'target', ?, 'done', 'answered', ?, ?, ?, 1, ?, ?)`,
			c.WorkbenchID, c.LeafID, c.LeafID, string(q), c.Choice, rationale, wmTime(c.At), wmTime(c.At)); err != nil {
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

// WatchmanOwnerChangedLeaves reports whether the owner moved a leaf sessionID
// worked on branch — its bound target when that is a leaf, or a leaf of its
// subtree on branch — back to todo or to dismissed at or after since (a
// status history row of actor owner that is a move, not the creation).
func (db *DB) WatchmanOwnerChangedLeaves(ctx context.Context, sessionID int64, branch string, since time.Time) (bool, error) {
	var bound, project sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT target_id, project_id FROM terminal_sessions WHERE id = ?`, sessionID).Scan(&bound, &project)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !bound.Valid) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading session %d for its leaves: %w", sessionID, err)
	}
	var n int
	err = db.QueryRowContext(ctx, ticketSubtreeCTE+` SELECT COUNT(*) FROM targets WHERE id IN (SELECT id FROM down)
		AND `+watchmanLeafSQL+`
		AND (id = ?1 OR (?3 != '' AND `+trimmedBranch+` = ?3))
		AND EXISTS (SELECT 1 FROM target_status_history h WHERE h.target_id = targets.id AND h.actor = 'owner'
			AND h.from_status IS NOT NULL AND h.to_status IN ('todo', 'dismissed') AND h.changed_at >= ?4)`,
		bound.Int64, project.Int64, strings.TrimSpace(branch), wmTime(since)).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading the owner's moves on the leaves of session %d: %w", sessionID, err)
	}
	return n > 0, nil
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
