package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// The drive step's reads and writes (spec 2026-12-01-watchman-autofinish
// §4): which targets are armed, what of a target's merge and handover work
// is still in flight, its sessions, its merges, the umbrella's final merge
// item, the drive's own park card and the "Target #N finished" entry.

// Handover start errors the twin writes (watchmanact's startFailedPrefix and
// mayHaveStarted; a test there keeps them equal): a Continue whose next
// session could not be started, or may have started unconfirmed.
const (
	WatchmanHandoverStartFailedPrefix = "starting the next session: "
	WatchmanHandoverMayHaveStarted    = "next session may have started — check the workbench"
)

// WatchmanArmedTarget is one target the owner handed to Watchman.
type WatchmanArmedTarget struct {
	TargetID, WorkbenchID int64
}

// WatchmanArmedTargets lists the outermost armed targets that live on a
// workbench, oldest arming first: a target under another armed target is
// covered by that one's drive (one drive per subtree, whichever was armed
// first).
func (db *DB) WatchmanArmedTargets() ([]WatchmanArmedTarget, error) {
	rows, err := db.Query(`WITH RECURSIVE up(start, id) AS (
			SELECT a.ref_id, t.parent_id FROM watchman_arming a JOIN targets t ON t.id = a.ref_id
			WHERE a.scope = 'target' AND t.parent_id IS NOT NULL
			UNION
			SELECT up.start, t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT a.ref_id, t.project_id FROM watchman_arming a
		JOIN targets t ON t.id = a.ref_id
		WHERE a.scope = 'target' AND t.project_id IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM up JOIN watchman_arming b ON b.scope = 'target' AND b.ref_id = up.id
			WHERE up.start = a.ref_id)
		ORDER BY a.armed_at, a.id`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman armed targets: %w", err)
	}
	defer rows.Close()
	var out []WatchmanArmedTarget
	for rows.Next() {
		var a WatchmanArmedTarget
		if err := rows.Scan(&a.TargetID, &a.WorkbenchID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// watchmanTargetItemsSQL selects the watchman_items (alias wi) that belong to
// target ?1's subtree (ticketSubtreeCTE, ?2 its workbench): the target's own
// items (its final merge), items on a target of the subtree, and items of a
// session bound into the subtree.
const watchmanTargetItemsSQL = `((wi.ref_kind = 'target' AND wi.ref_id = ?1)
	OR wi.target_id IN (SELECT id FROM down)
	OR wi.session_id IN (SELECT ts.id FROM terminal_sessions ts WHERE ts.target_id IN (SELECT id FROM down)))`

// targetWorkbench is the workbench target id lives on.
func (db *DB) targetWorkbench(id int64) (int64, error) {
	var project sql.NullInt64
	if err := db.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, id).Scan(&project); err != nil {
		return 0, fmt.Errorf("reading target %d: %w", id, err)
	}
	return project.Int64, nil
}

// WatchmanTargetBusy reports whether work on targetID's subtree is still in
// flight, or stopped for the owner, so the drive step waits: a merge item
// queued, deciding or waiting for a fix; a handover not yet decided, or
// whose next session is still owed (its own start path starts it); a
// handover parked while its ask is still open (the owner's call); a
// handover whose next session failed to start or may have started, until a
// session is started in the subtree after it (the owner picked it up).
func (db *DB) WatchmanTargetBusy(targetID int64) (bool, error) {
	project, err := db.targetWorkbench(targetID)
	if err != nil {
		return false, err
	}
	var n int
	err = db.QueryRow(ticketSubtreeCTE+` SELECT COUNT(*) FROM watchman_items wi WHERE `+watchmanTargetItemsSQL+`
		AND ((wi.kind = 'merge' AND wi.state IN ('queued', 'deciding', 'waiting_fix'))
		  OR (wi.kind = 'handover' AND (wi.state IN ('queued', 'deciding')
		      OR (wi.state = 'done' AND wi.error IN (?3, ?4))
		      OR (wi.state = 'done' AND wi.outcome = 'parked' AND wi.ref_kind = 'ask'
		          AND EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = wi.ref_id AND a.status = 'open'))
		      OR (wi.state = 'done' AND (substr(wi.error, 1, length(?5)) = ?5 OR wi.error = ?6)
		          AND NOT EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.target_id IN (SELECT id FROM down)
		              AND ts.created_at > COALESCE(wi.decided_at, wi.created_at))))))`,
		targetID, project, WatchmanStartPending, WatchmanStartClaimed,
		WatchmanHandoverStartFailedPrefix, WatchmanHandoverMayHaveStarted).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading the work in flight on target %d: %w", targetID, err)
	}
	return n > 0, nil
}

// WatchmanTargetSessions are the unfinished agent sessions bound to
// targetID or anywhere in its subtree, by id, armed or not (whether their
// run is live is the session host's to say): the start path keeps one live
// session per target subtree.
func (db *DB) WatchmanTargetSessions(targetID int64) ([]int64, error) {
	project, err := db.targetWorkbench(targetID)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ticketSubtreeCTE+` SELECT ts.id FROM terminal_sessions ts
		WHERE ts.target_id IN (SELECT id FROM down) AND ts.finished_at IS NULL AND ts.`+NotDeletingSQL+` AND ts.kind <> 'shell'
		ORDER BY ts.id`, targetID, project)
	if err != nil {
		return nil, fmt.Errorf("reading the sessions of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// WatchmanTargetMerges are the finished merge items of targetID's subtree in
// the target's own repository (its folder, NULL = the home folder; a merge
// in another folder of the workbench is another repository's), oldest first
// by when they finished.
func (db *DB) WatchmanTargetMerges(ctx context.Context, targetID int64) ([]WatchmanItem, error) {
	project, err := db.targetWorkbench(targetID)
	if err != nil {
		return nil, err
	}
	home, err := db.homeFolderOrZero(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("reading the home folder of workbench %d: %w", project, err)
	}
	folder := strings.ReplaceAll(watchmanMergeFolderSQL, ":home", "?3")
	rows, err := db.QueryContext(ctx, ticketSubtreeCTE+` SELECT `+watchmanItemCols+` FROM watchman_items wi WHERE `+watchmanTargetItemsSQL+`
		AND wi.kind = 'merge' AND wi.state = 'done'
		AND `+folder+` = COALESCE((SELECT workbench_folder_id FROM targets WHERE id = ?1), ?3)
		ORDER BY COALESCE(wi.decided_at, wi.created_at), wi.id`, targetID, project, home)
	if err != nil {
		return nil, fmt.Errorf("reading the merges of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []WatchmanItem
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// WatchmanFinalMergeResult is how QueueWatchmanFinalMerge ended.
type WatchmanFinalMergeResult int

const (
	// WatchmanFinalKept: an item was there and is left as it is.
	WatchmanFinalKept WatchmanFinalMergeResult = iota
	// WatchmanFinalQueued: a new item was inserted, or a finished one put back
	// in the queue on the new approved head.
	WatchmanFinalQueued
	// WatchmanFinalDisarmed: the target was taken back; nothing written.
	WatchmanFinalDisarmed
)

// QueueWatchmanFinalMerge queues the umbrella's final merge item of target
// it.TargetID — kind merge, ref ('target', it.TargetID), the umbrella branch
// in it.Question, the approved head in it.ApprovedHead — in one write
// transaction that re-reads the target's arming (a target taken back gets
// nothing). Only one such item can exist per target, so an existing one is
// reused: one that finished deferred_to_end is put back in the queue; one
// superseded only on a new approved head (the same head would supersede
// again); one parked only on a new approved head and when requeueParked
// accepts its park reason (a cause a push remedies — never the owner's
// closing the PR). An open or merged item, and one whose merge call was made
// (its mark must stay: WATCHMAN-03), are kept. The fix-request count stays
// with the item, so the branch's fix budget holds across a requeue.
func (db *DB) QueueWatchmanFinalMerge(ctx context.Context, it WatchmanItem, now time.Time, requeueParked func(reason string) bool) (int64, WatchmanFinalMergeResult, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("queueing the final merge of target %d: %w", it.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	armed, err := watchmanTargetArmedTx(ctx, tx, it.TargetID)
	if err != nil {
		return 0, WatchmanFinalKept, err
	}
	if !armed {
		return 0, WatchmanFinalDisarmed, nil
	}
	it.RefKind, it.RefID, it.SessionID, it.CreatedAt = "target", it.TargetID, 0, now
	id, inserted, err := QueueWatchmanMergeTx(tx, it)
	if err != nil {
		return 0, WatchmanFinalKept, err
	}
	if !inserted {
		var state, outcome, head, errText, park string
		if err := tx.QueryRowContext(ctx, `SELECT state, outcome, approved_head, error, park_reason FROM watchman_items WHERE id = ?`, id).
			Scan(&state, &outcome, &head, &errText, &park); err != nil {
			return 0, WatchmanFinalKept, fmt.Errorf("reading the final merge item %d: %w", id, err)
		}
		moved := head != it.ApprovedHead
		requeue := state == "done" && !strings.HasPrefix(errText, WatchmanMergeCallPrefix) &&
			(outcome == "deferred_to_end" || (outcome == "superseded" && moved) ||
				(outcome == "parked" && moved && requeueParked != nil && requeueParked(park)))
		if !requeue {
			return id, WatchmanFinalKept, nil
		}
		q := []rune(it.Question)
		if len(q) > watchmanQuestionMax {
			q = q[:watchmanQuestionMax]
		}
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'queued', outcome = '', attempts = 0,
				lease_until = NULL, not_before = NULL, question = ?, approved_head = ?, choice = '', rationale = '',
				park_reason = '', delivery = '', error = '', fix_reason = '', fix_head = '', fix_requested_at = NULL,
				decided_at = NULL, owner_done_at = NULL, created_at = ?
			WHERE id = ? AND state = 'done'`, string(q), it.ApprovedHead, wmTime(now), id); err != nil {
			return 0, WatchmanFinalKept, fmt.Errorf("requeueing the final merge item %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("queueing the final merge of target %d: %w", it.TargetID, err)
	}
	return id, WatchmanFinalQueued, nil
}

// InsertWatchmanTargetFinished journals "the target is done" once: a drive
// item ref ('target', targetID), done answered with choice, inserted only
// when none is there yet and the target is still armed (re-read in the same
// transaction). inserted is false when it was already there or the target
// was taken back.
func (db *DB) InsertWatchmanTargetFinished(ctx context.Context, workbenchID, targetID int64, choice string, now time.Time) (bool, error) {
	return db.insertWatchmanDriveEntry(ctx, workbenchID, targetID, targetID, "answered", choice, "", now)
}

// ParkWatchmanDriveCard parks the drive of targetID for the owner, once per
// target ever: a drive item ref ('target', -targetID), done parked with
// reason, written only while the target is armed. inserted is false when the
// card was already there or the target was taken back.
func (db *DB) ParkWatchmanDriveCard(ctx context.Context, workbenchID, targetID int64, reason string, now time.Time) (bool, error) {
	return db.insertWatchmanDriveEntry(ctx, workbenchID, targetID, -targetID, "parked", "", reason, now)
}

func (db *DB) insertWatchmanDriveEntry(ctx context.Context, workbenchID, targetID, refID int64, outcome, choice, park string, now time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("writing the drive entry of target %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	armed, err := watchmanTargetArmedTx(ctx, tx, targetID)
	if err != nil || !armed {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome,
			choice, park_reason, created_at, decided_at)
		VALUES (?, ?, 'drive', 'target', ?, 'done', ?, ?, ?, ?, ?)
		ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		workbenchID, targetID, refID, outcome, choice, park, wmTime(now), wmTime(now))
	if err != nil {
		return false, fmt.Errorf("writing the drive entry of target %d: %w", targetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("writing the drive entry of target %d: %w", targetID, err)
	}
	return n > 0, nil
}
