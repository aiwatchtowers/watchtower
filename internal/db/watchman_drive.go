package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentkind"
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
	ArmedAt               time.Time
}

// WatchmanArmedTargets lists the outermost armed targets that live on a
// workbench, oldest arming first, with when each was armed: a target under
// another armed target is covered by the outermost one's drive (one drive
// per subtree, whatever the arming order).
func (db *DB) WatchmanArmedTargets() ([]WatchmanArmedTarget, error) {
	rows, err := db.Query(`WITH RECURSIVE up(start, id) AS (
			SELECT a.ref_id, t.parent_id FROM watchman_arming a JOIN targets t ON t.id = a.ref_id
			WHERE a.scope = 'target' AND t.parent_id IS NOT NULL
			UNION
			SELECT up.start, t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT a.ref_id, t.project_id, a.armed_at FROM watchman_arming a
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
		var at string
		if err := rows.Scan(&a.TargetID, &a.WorkbenchID, &at); err != nil {
			return nil, err
		}
		if a.ArmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parsing watchman armed_at %q: %w", at, err)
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
	return targetWorkbenchOn(context.Background(), db, id)
}

// targetWorkbenchOn is targetWorkbench read through q.
func targetWorkbenchOn(ctx context.Context, q Querier, id int64) (int64, error) {
	var project sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT project_id FROM targets WHERE id = ?`, id).Scan(&project); err != nil {
		return 0, fmt.Errorf("reading target %d: %w", id, err)
	}
	return project.Int64, nil
}

// WatchmanTargetBusy reports whether the final merge of targetID itself (the
// armed target's branch into main) is queued, being decided or waiting for a
// fix: nothing more is started under a target that is landing. A leaf's own
// work in flight blocks that leaf only (WatchmanLeafBusy).
func (db *DB) WatchmanTargetBusy(targetID int64) (bool, error) {
	return watchmanTargetBusyOn(context.Background(), db, targetID)
}

// watchmanTargetBusyOn is WatchmanTargetBusy read through q.
func watchmanTargetBusyOn(ctx context.Context, q Querier, targetID int64) (bool, error) {
	var busy bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_items
		WHERE kind = 'merge' AND ref_kind = 'target' AND ref_id = ? AND state IN ('queued', 'deciding', 'waiting_fix'))`,
		targetID).Scan(&busy); err != nil {
		return false, fmt.Errorf("reading the final merge of target %d: %w", targetID, err)
	}
	return busy, nil
}

// WatchmanLeafBusy reports whether work on leafID (with its subtree, when it
// has one) is still in flight, or stopped for the owner, so the drive starts
// nothing on it, and finishes no target it is under: a merge item
// queued, deciding or waiting for a fix; a handover not yet decided, or
// whose next session is still owed (its own start path starts it); a
// handover parked for the owner (whoever answered its ask since: the journal
// item is the owner's until he marks it done); a handover whose next session
// failed to start or may have started, until the owner marks it done or a
// real agent session (one that reported, or a confirmed start) was started
// in the subtree after it — a failed launch's leftover row is no evidence. A
// session stopped because nothing checked its calls holds only the drive's
// next start (WatchmanDriveHeld).
func (db *DB) WatchmanLeafBusy(ctx context.Context, leafID int64) (bool, error) {
	return watchmanLeafBusyOn(ctx, db, leafID)
}

// watchmanLeafBusyOn is WatchmanLeafBusy read through q.
func watchmanLeafBusyOn(ctx context.Context, q Querier, leafID int64) (bool, error) {
	project, err := targetWorkbenchOn(ctx, q, leafID)
	if err != nil {
		return false, err
	}
	var n int
	err = q.QueryRowContext(ctx, ticketSubtreeCTE+` SELECT COUNT(*) FROM watchman_items wi WHERE `+watchmanTargetItemsSQL+`
		AND ((wi.kind = 'merge' AND wi.state IN ('queued', 'deciding', 'waiting_fix'))
		  OR (wi.kind = 'handover' AND (wi.state IN ('queued', 'deciding')
		      OR (wi.state = 'done' AND wi.error IN (?3, ?4))
		      OR (wi.state = 'done' AND wi.outcome = 'parked' AND wi.owner_done_at IS NULL)
		      OR (wi.state = 'done' AND (substr(wi.error, 1, length(?5)) = ?5 OR wi.error = ?6) AND wi.owner_done_at IS NULL
		          AND NOT EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.target_id IN (SELECT id FROM down)
		              AND ts.`+NotDeletingSQL+` AND ts.created_at > COALESCE(wi.decided_at, wi.created_at)
		              AND (ts.agent_state_at IS NOT NULL
		                   OR EXISTS (SELECT 1 FROM watchman_starts st WHERE st.ok = 1 AND st.session_id = ts.id)))))))`,
		leafID, project, WatchmanStartPending, WatchmanStartClaimed,
		WatchmanHandoverStartFailedPrefix, WatchmanHandoverMayHaveStarted).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading the work in flight on target %d: %w", leafID, err)
	}
	return n > 0, nil
}

// WatchmanEligibleLeaves are the leaves under rootID the drive may start a
// session on at now, in board order: the open ones (WatchmanOpenLeaves) that
// nobody has — no unfinished agent session bound to them (the row a failed
// or a lost launch left, with no run behind it, is none: the caller asks the
// host about a lost one, WatchmanLostLaunches), and no start of any cause claimed for them within WatchmanStartInFlight, made or failed. So a
// leaf leaves the list at the claim, not when its agent sets it in progress.
func (db *DB) WatchmanEligibleLeaves(ctx context.Context, rootID int64, now time.Time) ([]Target, error) {
	return watchmanEligibleLeavesOn(ctx, db, rootID, now)
}

// watchmanEligibleLeavesOn is WatchmanEligibleLeaves read through q.
func watchmanEligibleLeavesOn(ctx context.Context, q Querier, rootID int64, now time.Time) ([]Target, error) {
	return watchmanOpenLeavesOn(ctx, q, rootID, `
		AND NOT EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.target_id = targets.id AND `+watchmanHoldsWorkSQL+` AND ts.`+NotDeletingSQL+`)
		AND NOT EXISTS (SELECT 1 FROM watchman_starts st WHERE st.target_id = targets.id AND st.started_at > ?3)`,
		wmTime(now.Add(-WatchmanStartInFlight)))
}

// watchmanLostLaunchSQL is a terminal_sessions row ts whose Watchman start
// died between the row and the launch's answer: its claim, older than ?3 (now
// less WatchmanStartInFlight), has no outcome, and no run ever reported on the
// row. A run whose agent reports nothing may still live behind it: only the
// session host can say. (agent_turns is no sign: the brief's claim is written
// before the launch.)
const watchmanLostLaunchSQL = `ts.agent_state_at IS NULL AND ts.agent_cwd IS NULL AND ts.agent_transcript_path IS NULL
	AND EXISTS (SELECT 1 FROM watchman_starts lost WHERE lost.session_id = ts.id AND lost.ok = 0 AND lost.failed = 0 AND lost.started_at <= ?3)`

// watchmanHoldsWorkSQL is an unfinished agent session ts that keeps the work it
// is bound to from the drive: neither a failed launch's row nor a lost one's.
// Each query adds NotDeletingSQL itself, where the guard on deleting rows
// sees it.
const watchmanHoldsWorkSQL = `ts.finished_at IS NULL AND ts.kind <> 'shell'
	AND NOT (` + watchmanLaunchFailedSQL + `) AND NOT (` + watchmanLostLaunchSQL + `)`

// watchmanGroupsCTE is the groups between leaf ?1 and the goal ?2: the leaf's
// ancestors strictly below the goal. UNION ends the walk of a parent loop.
const watchmanGroupsCTE = `WITH RECURSIVE groups_above(id) AS (
		SELECT parent_id FROM targets WHERE id = ?1 AND id <> ?2 AND parent_id <> ?2
		UNION
		SELECT t.parent_id FROM targets t JOIN groups_above g ON t.id = g.id WHERE t.parent_id <> ?2
	)`

// WatchmanGroupTaken reports whether a session holds a group between leafID
// and the goal root at now: it was told to work every leaf of its group, so
// the drive starts none of them beside it. A session on the goal itself takes
// one place of parallel_sessions and no leaf (spec 2026-12-29-watchman-manager
// §4.2). A session that finished with its hand-over not settled (to be
// decided, parked for the owner, or its next session still owed) holds the
// group too: the one that goes on with it works the same leaves.
func (db *DB) WatchmanGroupTaken(ctx context.Context, root, leafID int64, now time.Time) (bool, error) {
	return watchmanGroupTakenOn(ctx, db, root, leafID, now)
}

// watchmanGroupTakenOn is WatchmanGroupTaken read through q.
func watchmanGroupTakenOn(ctx context.Context, q Querier, root, leafID int64, now time.Time) (bool, error) {
	var taken bool
	if err := q.QueryRowContext(ctx, watchmanGroupsCTE+` SELECT EXISTS (SELECT 1 FROM terminal_sessions ts
		WHERE ts.target_id IN (SELECT id FROM groups_above) AND `+watchmanHoldsWorkSQL+` AND ts.`+NotDeletingSQL+`)
		OR EXISTS (SELECT 1 FROM watchman_items wi JOIN terminal_sessions ts ON ts.id = wi.session_id
			WHERE ts.target_id IN (SELECT id FROM groups_above) AND ts.`+NotDeletingSQL+` AND wi.kind = 'handover'
			  AND (wi.state IN ('queued', 'deciding')
			    OR (wi.state = 'done' AND (wi.error IN (?4, ?5) OR (wi.outcome = 'parked' AND wi.owner_done_at IS NULL)))))`,
		leafID, root, wmTime(now.Add(-WatchmanStartInFlight)), WatchmanStartPending, WatchmanStartClaimed).Scan(&taken); err != nil {
		return false, fmt.Errorf("reading the sessions on the groups of target %d: %w", leafID, err)
	}
	return taken, nil
}

// WatchmanLostLaunches are the unfinished sessions on leafID, or on a group
// between it and the goal root, whose start got no answer and which never
// reported (watchmanLostLaunchSQL), by id: they hold the leaf only while the
// session host has their run.
func (db *DB) WatchmanLostLaunches(ctx context.Context, root, leafID int64, now time.Time) ([]int64, error) {
	return readSessionIDs(ctx, db, watchmanGroupsCTE+` SELECT ts.id FROM terminal_sessions ts
		WHERE (ts.target_id = ?1 OR ts.target_id IN (SELECT id FROM groups_above)) AND ts.finished_at IS NULL AND ts.kind <> 'shell'
			AND ts.`+NotDeletingSQL+` AND `+watchmanLostLaunchSQL+`
		ORDER BY ts.id`, leafID, root, wmTime(now.Add(-WatchmanStartInFlight)))
}

// targetUnderOn reports whether targetID is top or below it, read through q.
// UNION ends the walk of a parent loop.
func targetUnderOn(ctx context.Context, q Querier, targetID, top int64) (bool, error) {
	var under bool
	if err := q.QueryRowContext(ctx, `WITH RECURSIVE up(id) AS (
			SELECT ?1
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		) SELECT EXISTS (SELECT 1 FROM up WHERE id = ?2)`, targetID, top).Scan(&under); err != nil {
		return false, fmt.Errorf("reading whether target %d is under %d: %w", targetID, top, err)
	}
	return under, nil
}

// watchmanNextTaskFreeOn reports whether the drive of root may still start a
// session on leafID at now: the caller's look, read again through the claim's
// transaction (all but the host's word on a lost launch).
func watchmanNextTaskFreeOn(ctx context.Context, q Querier, root, leafID int64, now time.Time) (bool, error) {
	if landing, err := watchmanTargetBusyOn(ctx, q, root); err != nil || landing {
		return false, err
	}
	if busy, err := watchmanLeafBusyOn(ctx, q, leafID); err != nil || busy {
		return false, err
	}
	if taken, err := watchmanGroupTakenOn(ctx, q, root, leafID, now); err != nil || taken {
		return false, err
	}
	leaves, err := watchmanEligibleLeavesOn(ctx, q, leafID, now)
	return slices.ContainsFunc(leaves, func(l Target) bool { return int64(l.ID) == leafID }), err
}

// WatchmanDriveHeld reports whether the drive starts no next task on targetID: a
// session of its subtree was stopped because nothing checked its calls
// (RecordPluginStop), so the next one would most likely fail the same way. It
// holds only that start: done work is still landed, by a session on the
// umbrella too, and the other starts do not ask. The item holds it until the
// owner closes it, takes the target back and hands it over again (refused while
// a session under it is open and silent, watchmangoal.TargetEnforced; without
// the Take back the arming stays the old one), or a session of the subtree has
// started since and ran:
// reported by its plugin's mark, for an agent that has a plugin; for another,
// by any state but a failed launch's (setLaunchError, no run behind it; a real
// run's failed turn left a cwd or a transcript). Seconds are compared: the
// item keeps no more.
func (db *DB) WatchmanDriveHeld(ctx context.Context, targetID int64) (bool, error) {
	return watchmanDriveHeldOn(ctx, db, targetID)
}

// watchmanDriveHeldOn is WatchmanDriveHeld read through q.
func watchmanDriveHeldOn(ctx context.Context, q Querier, targetID int64) (bool, error) {
	project, err := targetWorkbenchOn(ctx, q, targetID)
	if err != nil {
		return false, err
	}
	var held bool
	err = q.QueryRowContext(ctx, ticketSubtreeCTE+` SELECT EXISTS (SELECT 1 FROM watchman_items wi WHERE `+watchmanTargetItemsSQL+`
		AND wi.kind = 'guard' AND wi.outcome = 'parked' AND wi.question IN (?3, ?4)
		AND wi.owner_done_at IS NULL AND wi.feedback = ''
		AND substr(wi.created_at, 1, 19) >= COALESCE((SELECT substr(armed_at, 1, 19) FROM watchman_arming
			WHERE scope = 'target' AND ref_id = ?1), '')
		AND NOT EXISTS (SELECT 1 FROM terminal_sessions WHERE target_id IN (SELECT id FROM down) AND `+NotDeletingSQL+`
			AND substr(COALESCE(`+runStartExpr+`, created_at), 1, 19) >= substr(wi.created_at, 1, 19)
			AND CASE WHEN kind IN `+agentkind.SQLHookPlugins()+` THEN hook_plugin_at IS NOT NULL
				ELSE agent_state_at IS NOT NULL AND NOT (agent_failed_at IS NOT NULL AND agent_failed_at = agent_state_at
					AND agent_cwd IS NULL AND agent_transcript_path IS NULL) END))`,
		targetID, project, PluginSilentStop, PluginLostStop).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("reading whether the drive of target %d is held: %w", targetID, err)
	}
	return held, nil
}

// watchmanRootSessionSQL is a terminal_sessions row ts that takes a place of
// parallel_sessions: an unfinished agent session bound to a target of the
// subtree down. Each query adds NotDeletingSQL itself, where the guard on
// deleting rows sees it. A sub-session never takes one: its own
// limits bound it (tools.SubSessionLimits).
const watchmanRootSessionSQL = `ts.target_id IN (SELECT id FROM down) AND ts.finished_at IS NULL
		AND ts.kind <> 'shell' AND ts.parent_session_id IS NULL`

// WatchmanTargetSessions are the unfinished agent sessions bound to
// targetID or anywhere in its subtree (watchmanTreeCTE: nested armed
// targets' included), sub-sessions left out, by id, armed or not (whether
// their run is live is the session host's to say): the start path keeps at
// most parallel_sessions of them live per nearest armed target (D3).
func (db *DB) WatchmanTargetSessions(targetID int64) ([]int64, error) {
	return readSessionIDs(context.Background(), db, watchmanTreeCTE+` SELECT ts.id FROM terminal_sessions ts
		WHERE `+watchmanRootSessionSQL+` AND ts.`+NotDeletingSQL+`
		ORDER BY ts.id`, targetID)
}

// WatchmanSubSessionsOn are the unfinished agent sub-sessions bound to targetID
// itself, but the session except, by id. They take no place of
// parallel_sessions (WatchmanTargetSessions leaves them out).
func (db *DB) WatchmanSubSessionsOn(ctx context.Context, targetID, except int64) ([]int64, error) {
	return readSessionIDs(ctx, db, `SELECT ts.id FROM terminal_sessions ts
		WHERE ts.target_id = ?1 AND ts.id <> ?2 AND ts.parent_session_id IS NOT NULL
			AND ts.finished_at IS NULL AND ts.kind <> 'shell' AND ts.`+NotDeletingSQL+`
		ORDER BY ts.id`, targetID, except)
}

// watchmanGoneSubSessionsKey carries the sub-sessions with no live run to a
// helper's start.
type watchmanGoneSubSessionsKey struct{}

// WithWatchmanGoneSubSessions marks ctx with the sub-sessions on the target of
// a helper's start that the caller saw with no live run, as WatchmanStart.Gone
// does for the main sessions. Without it every unfinished one holds the start.
func WithWatchmanGoneSubSessions(ctx context.Context, ids []int64) context.Context {
	return context.WithValue(ctx, watchmanGoneSubSessionsKey{}, ids)
}

// watchmanSubSessionOn reports whether a sub-session other than s.SessionID
// works on s.TargetID. One the caller saw with no live run
// (WithWatchmanGoneSubSessions) does not, unless its row alone says it holds
// its place, as for a main session (watchmanStartRoom): launched a moment ago,
// or its restart is owed. One whose row came after the caller's look counts.
func watchmanSubSessionOn(ctx context.Context, q Querier, s WatchmanStart) (bool, error) {
	ids, _ := ctx.Value(watchmanGoneSubSessionsKey{}).([]int64)
	gone, err := json.Marshal(append([]int64{}, ids...))
	if err != nil {
		return false, fmt.Errorf("reading the sub-sessions on target %d: %w", s.TargetID, err)
	}
	var on bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions ts
		WHERE ts.target_id = ?1 AND ts.id <> ?2 AND ts.parent_session_id IS NOT NULL
			AND ts.finished_at IS NULL AND ts.kind <> 'shell' AND ts.`+NotDeletingSQL+`
			AND (ts.id NOT IN (SELECT value FROM json_each(?3))
				OR (ts.created_at > ?4 AND ts.created_at <= ?5
					AND NOT EXISTS (SELECT 1 FROM watchman_starts f WHERE f.session_id = ts.id AND f.failed = 1)
					AND NOT (`+watchmanLaunchFailedSQL+`))
				OR `+watchmanRestartOwedSQL()+`))`,
		s.TargetID, s.SessionID, string(gone), wmTime(s.StartedAt.Add(-WatchmanStartInFlight)), wmTime(s.StartedAt)).Scan(&on); err != nil {
		return false, fmt.Errorf("reading the sub-sessions on target %d: %w", s.TargetID, err)
	}
	return on, nil
}

// readSessionIDs runs query with targetID as ?1 and args after it.
func readSessionIDs(ctx context.Context, q Querier, query string, targetID int64, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, append([]any{targetID}, args...)...)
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

// watchmanTargetMergesSQL is what WatchmanTargetMerges reads after its columns:
// target ?1 on workbench ?2, whose home folder is ?3. watchmanCloseDueSQL reads
// the same items.
var watchmanTargetMergesSQL = ` FROM watchman_items wi WHERE ` + watchmanTargetItemsSQL + `
		AND wi.kind = 'merge' AND wi.state = 'done'
		AND ` + strings.ReplaceAll(watchmanMergeFolderSQL, ":home", "?3") + ` = COALESCE((SELECT own.workbench_folder_id FROM targets own WHERE own.id = ?1), ?3)`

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
	rows, err := db.QueryContext(ctx, ticketSubtreeCTE+` SELECT `+watchmanItemCols+watchmanTargetMergesSQL+`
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
// in it.Question, the approved head in it.ApprovedHead and the approving
// round in it.RoundID (the merge step checks it is still the session's
// newest approved round), the target's folder the caller read in
// it.WorkbenchFolderID (0 = none: the home folder; a target moved since, or
// an approving round whose merge item is another folder's, gets nothing
// written, WatchmanFinalKept) — in one write transaction that re-reads the
// target's arming (a target taken back gets nothing). Only one open such
// item can exist per target (the ref), so an existing one is reused: put
// back in the queue when it is done, carries no merge-call mark (WATCHMAN-03;
// never merged twice) and requeue accepts it as read in this transaction;
// else kept; a requeued item takes its target's current folder. The
// fix-request count stays with the item, so the branch's fix budget holds
// across a requeue. One exception: an item that finished merged
// on another head (the umbrella landed, then newer work was approved on it)
// is moved off the ref as history — ref_id -<its id>, everything else kept,
// its merge-call mark and its PR included, so that PR is never merged again —
// and a new item takes the ref for the new head.
func (db *DB) QueueWatchmanFinalMerge(ctx context.Context, it WatchmanItem, now time.Time, requeue func(WatchmanItem) bool) (int64, WatchmanFinalMergeResult, error) {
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
	// The approval the caller read is its folder's: a target moved since is
	// not queued (the next pass reads the new folder's).
	folder, err := watchmanMergeFolderTx(tx, it)
	if err != nil {
		return 0, WatchmanFinalKept, err
	}
	if folder.Int64 != it.WorkbenchFolderID {
		return 0, WatchmanFinalKept, nil
	}
	// And the approving round's merge item is the target's folder's: the
	// caller's merges and its target were read apart.
	if it.RoundID != 0 {
		same, err := watchmanRoundItemInTargetFolderTx(ctx, tx, it.WorkbenchID, it.RoundID, it.TargetID)
		if err != nil || !same {
			return 0, WatchmanFinalKept, err
		}
	}
	id, inserted, err := QueueWatchmanMergeTx(tx, it)
	if err != nil {
		return 0, WatchmanFinalKept, err
	}
	if !inserted {
		cur, err := scanWatchmanItem(tx.QueryRowContext(ctx, `SELECT `+watchmanItemCols+` FROM watchman_items WHERE id = ?`, id))
		if err != nil {
			return 0, WatchmanFinalKept, fmt.Errorf("reading the final merge item %d: %w", id, err)
		}
		if cur.State == "done" && cur.Outcome == "merged" && cur.ApprovedHead != it.ApprovedHead && requeue != nil && requeue(*cur) {
			return db.queueNextFinalMerge(ctx, tx, it, cur.ID)
		}
		if cur.State != "done" || strings.HasPrefix(cur.Error, WatchmanMergeCallPrefix) || requeue == nil || !requeue(*cur) {
			return id, WatchmanFinalKept, nil
		}
		q := []rune(it.Question)
		if len(q) > watchmanQuestionMax {
			q = q[:watchmanQuestionMax]
		}
		// An item superseded because its target moved to another folder
		// resumes in the new one.
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'queued', outcome = '', attempts = 0,
				lease_until = NULL, not_before = NULL, question = ?, approved_head = ?, choice = '', rationale = '',
				park_reason = '', delivery = '', error = '', fix_reason = '', fix_head = '', fix_requested_at = NULL,
				decided_at = NULL, owner_done_at = NULL, created_at = ?, round_id = ?, workbench_folder_id = ?
			WHERE id = ? AND state = 'done'`, string(q), it.ApprovedHead, wmTime(now), wmNullID(it.RoundID), folder, id); err != nil {
			return 0, WatchmanFinalKept, fmt.Errorf("requeueing the final merge item %d: %w", id, err)
		}
		// A new cycle: a refusal the owner dismissed in the last one is told again.
		if err := closeWatchmanRefusalCardsTx(ctx, tx, it.TargetID, WatchmanStartFix, id, ""); err != nil {
			return 0, WatchmanFinalKept, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET round_id = ? WHERE id = ?`, wmNullID(it.RoundID), id); err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("recording the approving round of final merge item %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("queueing the final merge of target %d: %w", it.TargetID, err)
	}
	return id, WatchmanFinalQueued, nil
}

// queueNextFinalMerge moves the landed final item landed off the target's
// ref (ref_id -landed: kept as the merge history it is) and queues a new
// final item for it, inside QueueWatchmanFinalMerge's transaction.
func (db *DB) queueNextFinalMerge(ctx context.Context, tx *sql.Tx, it WatchmanItem, landed int64) (int64, WatchmanFinalMergeResult, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET ref_id = -id WHERE id = ? AND kind = 'merge' AND ref_kind = 'target'
			AND state = 'done' AND outcome = 'merged'`, landed); err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("moving landed final merge item %d to the history: %w", landed, err)
	}
	id, inserted, err := QueueWatchmanMergeTx(tx, it)
	if err != nil {
		return 0, WatchmanFinalKept, err
	}
	if !inserted {
		return 0, WatchmanFinalKept, fmt.Errorf("final merge of target %d: the ref is still taken after moving item %d", it.TargetID, landed)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_items SET round_id = ? WHERE id = ?`, wmNullID(it.RoundID), id); err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("recording the approving round of final merge item %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, WatchmanFinalKept, fmt.Errorf("queueing the final merge of target %d: %w", it.TargetID, err)
	}
	return id, WatchmanFinalQueued, nil
}

// WatchmanTargetArmedTx reports, inside tx, whether targetID or one of its
// ancestors is armed (a write that must not land after a Take back re-reads
// it in its own transaction).
func WatchmanTargetArmedTx(ctx context.Context, tx *sql.Tx, targetID int64) (bool, error) {
	return watchmanTargetArmedTx(ctx, tx, targetID)
}

// WatchmanParkPRClosed is the park reason of a merge item whose PR was
// closed: terminal for that PR (a merge call on it is settled, never made
// again).
const WatchmanParkPRClosed = "the PR was closed"

// WatchmanParkWrongBasePrefix leads the park reason of a merge item whose
// PR, still open, targets another base than the one it should merge into:
// terminal, and a merge call it carries is settled (it does not block
// another item's merge) and released on its PR — that PR, pointed back at
// the base, is never merged by Watchman again (WatchmanReleasedMergeCalls).
// Rows written before WatchmanParkMergedWrongBasePrefix carry this prefix
// for a PR merged into another base too, which fails safe.
const WatchmanParkWrongBasePrefix = "the PR targets "

// WatchmanParkMergedWrongBasePrefix leads the park reason of a merge item
// whose PR was merged into another base than the one it should merge into:
// terminal, and a merge call it carries is settled — its fate is known, so
// it neither blocks another item's merge nor is reconciled as merged by one.
const WatchmanParkMergedWrongBasePrefix = "the PR merged into "

// watchmanSettleableSQL picks a merge item whose fate another pass may
// record: not merged yet, and not leased by a live pass (done, queued,
// waiting on a fix, or deciding past its lease — an item taken back is
// never leased again). ? is now. A pass still running past its lease is
// harmless: its gh calls run under a context that ends with the lease, and
// every write it makes (the merge mark, the finish, a deferral) is a
// compare-and-set on its lease_until, which the settle clears — so it
// writes nothing after the settle.
const watchmanSettleableSQL = `kind = 'merge' AND outcome != 'merged' AND (state != 'deciding' OR lease_until < ?)`

// SettleWatchmanMergedTx finishes merge item id merged — a PR the owner
// merged by hand after the item ended (parked or superseded), or Watchman's
// own merge call another pass found landed — with choice and rationale;
// false when it already reads merged or a live pass holds it.
func SettleWatchmanMergedTx(ctx context.Context, tx *sql.Tx, id int64, choice, rationale string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'merged', choice = ?, rationale = ?,
			lease_until = NULL, not_before = NULL, decided_at = ?, `+dropOwnerMerge+`
		WHERE id = ? AND `+watchmanSettleableSQL, choice, rationale, wmTime(now), id, wmTime(now))
	if err != nil {
		return false, fmt.Errorf("settling merge item %d merged: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SettleWatchmanMergeClosedTx finishes merge item id parked "the PR was
// closed" (WatchmanParkPRClosed): the PR its merge call named was closed, so
// that call no longer holds the branch (a new PR on a reused branch may be
// merged); its merge-call mark stays. False when it already reads merged or
// a live pass holds it.
func SettleWatchmanMergeClosedTx(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?,
			lease_until = NULL, not_before = NULL, decided_at = ?, `+dropOwnerMerge+`
		WHERE id = ? AND `+watchmanSettleableSQL, WatchmanParkPRClosed, wmTime(now), id, wmTime(now))
	if err != nil {
		return false, fmt.Errorf("settling merge item %d closed: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// InsertWatchmanTargetFinished journals "the target is done" once: a drive
// item ref ('target', targetID), done answered with choice, inserted only
// when none is there yet and the target is still armed (re-read in the same
// transaction). inserted is false when it was already there or the target
// was taken back.
func (db *DB) InsertWatchmanTargetFinished(ctx context.Context, workbenchID, targetID int64, choice string, now time.Time) (bool, error) {
	return db.insertWatchmanDriveEntry(ctx, workbenchID, targetID, "target", targetID, "answered", choice, "", now)
}

// ParkWatchmanDriveCard parks the drive of targetID for the owner, once per
// target ever: a drive item ref ('target', -targetID), done parked with
// reason, written only while the target is armed. inserted is false when the
// card was already there or the target was taken back.
func (db *DB) ParkWatchmanDriveCard(ctx context.Context, workbenchID, targetID int64, reason string, now time.Time) (bool, error) {
	return db.insertWatchmanDriveEntry(ctx, workbenchID, targetID, "target", -targetID, "parked", "", reason, now)
}

// watchmanRoundItemInTargetFolderTx reports whether review round round's
// merge item was queued for targetID's current workbench folder (the home
// folder matched by id, whether stored as NULL or by id). No such item:
// false.
func watchmanRoundItemInTargetFolderTx(ctx context.Context, tx *sql.Tx, workbenchID, round, targetID int64) (bool, error) {
	var home int64
	switch f, err := homeFolderOn(ctx, tx, workbenchID); {
	case err == nil:
		home = f.ID
	case !errors.Is(err, ErrWorkbenchNotFound):
		return false, fmt.Errorf("reading the home folder of workbench %d: %w", workbenchID, err)
	}
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(wi.workbench_folder_id, ?1) = COALESCE(t.workbench_folder_id, ?1)
		FROM watchman_items wi, targets t
		WHERE wi.ref_kind = 'round' AND wi.ref_id = ?2 AND wi.kind = 'merge' AND t.id = ?3`, home, round, targetID).Scan(&same)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the folder of round %d's merge item: %w", round, err)
	}
	return same, nil
}

// ParkWatchmanPlaceCard parks the drive of targetID for the owner when its
// umbrella session's place cannot be made (spec 2026-12-02 §6b), once per
// target ever and apart from ParkWatchmanDriveCard's read-failure card: a
// drive item ref ('session', -targetID), done parked with reason, written
// only while the target is armed.
func (db *DB) ParkWatchmanPlaceCard(ctx context.Context, workbenchID, targetID int64, reason string, now time.Time) (bool, error) {
	return db.insertWatchmanDriveEntry(ctx, workbenchID, targetID, "session", -targetID, "parked", "", reason, now)
}

// ParkWatchmanRoundWaitCard tells the owner, once per review round, that the
// drive of targetID waits for his review of round: a drive item ref
// ('round', -round), done parked with reason, written only while the target
// is armed.
func (db *DB) ParkWatchmanRoundWaitCard(ctx context.Context, workbenchID, targetID, round int64, reason string, now time.Time) (bool, error) {
	return db.insertWatchmanDriveEntry(ctx, workbenchID, targetID, "round", -round, "parked", "", reason, now)
}

// WatchmanUnsettledMergeCalls are the merge items other than itemID on its
// branch (question) in its workbench folder that carry a merge-call mark and
// did not finish merged, parked on the PR's close or parked on a wrong base
// (WatchmanParkWrongBasePrefix, WatchmanParkMergedWrongBasePrefix), oldest
// first: a merge was called on that branch's PR and its fate is not
// recorded, so no second merge may be called. A call settled on its PR's
// close or on its open retarget releases the branch only for another PR:
// WatchmanReleasedMergeCalls lists those, and no merge is called on a PR one
// of them names (a reopened or re-retargeted PR keeps its number).
func (db *DB) WatchmanUnsettledMergeCalls(ctx context.Context, itemID int64) ([]WatchmanItem, error) {
	return db.watchmanMergeCallsBeside(ctx, itemID, `wi.outcome != 'merged' AND NOT (wi.outcome = 'parked'
		AND (wi.park_reason = :closed OR substr(wi.park_reason, 1, length(:wrongbase)) = :wrongbase
		  OR substr(wi.park_reason, 1, length(:mergedwrongbase)) = :mergedwrongbase))`)
}

// WatchmanReleasedMergeCalls are the merge items other than itemID on its
// branch in its workbench folder whose merge call was released on its PR —
// marked, parked WatchmanParkPRClosed or with WatchmanParkWrongBasePrefix
// (retargeted while open) — oldest first.
func (db *DB) WatchmanReleasedMergeCalls(ctx context.Context, itemID int64) ([]WatchmanItem, error) {
	return db.watchmanMergeCallsBeside(ctx, itemID, `wi.outcome = 'parked'
		AND (wi.park_reason = :closed OR substr(wi.park_reason, 1, length(:wrongbase)) = :wrongbase)`)
}

// watchmanMergeCallsBeside reads the marked merge items beside itemID (same
// workbench, branch and folder) that match fate (SQL over wi, :closed,
// :wrongbase and :mergedwrongbase bound).
func (db *DB) watchmanMergeCallsBeside(ctx context.Context, itemID int64, fate string) ([]WatchmanItem, error) {
	var wb int64
	if err := db.QueryRowContext(ctx, `SELECT workbench_id FROM watchman_items WHERE id = ?`, itemID).Scan(&wb); err != nil {
		return nil, fmt.Errorf("reading merge item %d: %w", itemID, err)
	}
	home, err := db.homeFolderOrZero(ctx, wb)
	if err != nil {
		return nil, fmt.Errorf("reading the home folder of workbench %d: %w", wb, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+watchmanItemCols+` FROM watchman_items wi
		WHERE wi.kind = 'merge' AND wi.workbench_id = :wb AND wi.id != :item
		  AND wi.question = (SELECT question FROM watchman_items WHERE id = :item)
		  AND `+watchmanMergeFolderSQL+` = (SELECT `+watchmanMergeFolderSQL+` FROM watchman_items wi WHERE wi.id = :item)
		  AND substr(wi.error, 1, length(:mark)) = :mark AND `+fate+`
		ORDER BY wi.id`,
		sql.Named("home", home), sql.Named("wb", wb), sql.Named("item", itemID), sql.Named("mark", WatchmanMergeCallPrefix),
		sql.Named("closed", WatchmanParkPRClosed), sql.Named("wrongbase", WatchmanParkWrongBasePrefix),
		sql.Named("mergedwrongbase", WatchmanParkMergedWrongBasePrefix))
	if err != nil {
		return nil, fmt.Errorf("reading the merge calls beside merge item %d: %w", itemID, err)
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

func (db *DB) insertWatchmanDriveEntry(ctx context.Context, workbenchID, targetID int64, refKind string, refID int64, outcome, choice, park string,
	now time.Time) (bool, error) {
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
		VALUES (?, ?, 'drive', ?, ?, 'done', ?, ?, ?, ?, ?)
		ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		workbenchID, targetID, refKind, refID, outcome, choice, park, wmTime(now), wmTime(now))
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
