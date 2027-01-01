package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Watchman autofinish (00215, spec 2026-12-01-watchman-autofinish-design.md,
// Data): the merge items, the relevance verdicts, the automatic starts and
// the helpers the twin worker's merge, drive and relevance passes read the
// board through.

// watchmanLeafStartSource is the watchman_cursors source of the leaf-start
// check (one row per workbench; the cursor is a target_status_history id).
const watchmanLeafStartSource = "leaf_starts"

// QueueWatchmanMergeTx queues a merge item inside tx. A plain insert that
// conflicts only with another merge item on the same ref: a review_code row
// on the same (ref_kind, ref_id) never blocks it. inserted is false when the
// merge item already exists; id is then the existing item's. The item's
// workbench folder is read here, once (watchmanMergeFolderTx), so a session
// deleted later never moves its merges to another repository.
func QueueWatchmanMergeTx(tx *sql.Tx, it WatchmanItem) (id int64, inserted bool, err error) {
	created := it.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	q := []rune(it.Question)
	if len(q) > watchmanQuestionMax {
		q = q[:watchmanQuestionMax]
	}
	folder, err := watchmanMergeFolderTx(tx, it)
	if err != nil {
		return 0, false, err
	}
	res, err := tx.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, not_before, question, approved_head, created_at, workbench_folder_id)
		VALUES (?, ?, ?, 'merge', ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		it.WorkbenchID, wmNullID(it.SessionID), wmNullID(it.TargetID), it.RefKind, it.RefID, wmNullTime(it.NotBefore),
		string(q), it.ApprovedHead, wmTime(created), folder)
	if err != nil {
		return 0, false, fmt.Errorf("queueing watchman merge item %s/%d: %w", it.RefKind, it.RefID, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		id, err = res.LastInsertId()
		return id, true, err
	}
	err = tx.QueryRow(`SELECT id FROM watchman_items WHERE ref_kind = ? AND ref_id = ? AND kind = 'merge'`, it.RefKind, it.RefID).Scan(&id)
	if err != nil {
		return 0, false, fmt.Errorf("reading queued watchman merge item %s/%d: %w", it.RefKind, it.RefID, err)
	}
	return id, false, nil
}

// WaitFixWatchmanItem puts a deciding merge item to wait for the agent's fix
// until notBefore: state waiting_fix, the reason and the PR head it was asked
// at kept, one more fix request counted and the attempt not spent
// (attempts-1). requestedAt is stamped as fix_requested_at, which
// DeferWatchmanItem never moves (DeferFixStartWatchmanItem stamps it for a
// refused fix start), so the wait's deadline survives a restart. The item is
// off the owner-merge gate: its card, but for a kept reason (leaveOwnerMerge),
// and its gesture are dropped (served and now: ownerMergeNotBefore). False when the lease is stale.
func (db *DB) WaitFixWatchmanItem(id int64, lease, notBefore time.Time, reason, head string, requestedAt time.Time, served OwnerMergeAsk, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET state = 'waiting_fix', lease_until = NULL, attempts = MAX(attempts - 1, 0),
			`+ownerMergeNotBefore+`, fix_reason = ?, fix_head = ?, fix_requests = fix_requests + 1, fix_requested_at = ?,
			`+leaveOwnerMerge+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, served.Ask, served.At, wmTime(now), wmTime(notBefore), reason, head, wmTime(requestedAt), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("putting watchman item %d to wait for a fix: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// NoteFixRequestWatchmanItem records, under the caller's lease and before
// the fix line is typed, that a fix of reason was asked for at head: the
// fix's reason, head and fix_requested_at set, one more fix request counted,
// the state left deciding. A pass that leases the item again finds fix_head
// set and goes to the wait (spec 2026-12-02 §6a), so the line is typed at
// most once per head. The owner-merge marker and card are dropped (a fix is
// not the owner's merge), the gesture is left to the write that ends the pass,
// which reads whether it came meanwhile. False when the lease is stale.
func (db *DB) NoteFixRequestWatchmanItem(id int64, lease time.Time, reason, head string, at time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET fix_reason = ?, fix_head = ?, fix_requests = fix_requests + 1, fix_requested_at = ?,
			owner_merge_since = NULL, `+keepMergeReason+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, reason, head, wmTime(at), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("noting the fix request of watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UnnoteFixRequestWatchmanItem takes back NoteFixRequestWatchmanItem's note
// when nothing was typed (no live session took the line, or it was dropped):
// fix_head emptied, the request uncounted and fix_requested_at put back to
// prev (nil = NULL), so the item is decided again as a fresh request. A fix
// session started before prev does not count for that request, so a dropped
// one is taken back with prev = now. False when the lease is stale.
func (db *DB) UnnoteFixRequestWatchmanItem(id int64, lease time.Time, prev *time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET fix_head = '', fix_requests = MAX(fix_requests - 1, 0), fix_requested_at = ?
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, wmNullTime(prev), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("taking back the fix request of watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeferFixStartWatchmanItem hands a deciding merge item whose fix session
// could not be started now (another live session on the target, a start
// already under way) back to the queue until notBefore, the attempt not
// spent and no fix request counted. fix_requested_at keeps the first
// refusal's time (fix_head stays empty, so the item is still decided as a
// fresh request): a merge item is one request cycle, since a pushed head
// supersedes it and the new review queues a new item. The owner-merge card
// and gesture are dropped (served and now: ownerMergeNotBefore). False when
// the lease is stale.
func (db *DB) DeferFixStartWatchmanItem(id int64, lease, notBefore time.Time, reason string, requestedAt time.Time, served OwnerMergeAsk, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET state = 'queued', lease_until = NULL, attempts = MAX(attempts - 1, 0),
			`+ownerMergeNotBefore+`, fix_reason = ?, fix_requested_at = COALESCE(fix_requested_at, ?),
			`+leaveOwnerMerge+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, served.Ask, served.At, wmTime(now), wmTime(notBefore), reason, wmTime(requestedAt), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("deferring the fix start of watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanFixStartMade returns when the newest confirmed fix start of the
// merge item itemID on targetID was made at or after since (made false when
// there is none): the current request's fix session, so a crash between the
// start and the wait does not start a second one.
func (db *DB) WatchmanFixStartMade(targetID, itemID int64, since time.Time) (made bool, startedAt time.Time, err error) {
	var at string
	switch err = db.QueryRow(`SELECT started_at FROM watchman_starts
		WHERE target_id = ? AND cause = ? AND item_id = ? AND ok = 1 AND started_at >= ?
		ORDER BY started_at DESC LIMIT 1`, targetID, WatchmanStartFix, itemID, wmTime(since)).Scan(&at); {
	case errors.Is(err, sql.ErrNoRows):
		return false, time.Time{}, nil
	case err != nil:
		return false, time.Time{}, fmt.Errorf("reading the fix starts of watchman item %d: %w", itemID, err)
	}
	if startedAt, err = time.Parse(time.RFC3339, at); err != nil {
		return false, time.Time{}, fmt.Errorf("parsing watchman start time %q: %w", at, err)
	}
	return true, startedAt, nil
}

// WatchmanFixSession is the session the newest confirmed fix start of the
// merge item itemID made (0 = none).
func (db *DB) WatchmanFixSession(itemID int64) (int64, error) {
	var id int64
	err := db.QueryRow(`SELECT session_id FROM watchman_starts WHERE item_id = ? AND cause = ? AND ok = 1
		ORDER BY id DESC LIMIT 1`, itemID, WatchmanStartFix).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the fix session of watchman item %d: %w", itemID, err)
	}
	return id, nil
}

// RewaitFixWatchmanItem puts a deciding merge item back to waiting_fix until
// notBefore, the attempt not spent, its error set to errText — one that
// looked at its PR during a fix wait (errText then carries the latest
// refusal of a fix session's place, read by the wait's park), or one whose
// fix request NoteFixRequestWatchmanItem recorded before its line was typed;
// the fix's reason, head, count and fix_requested_at stay as they are, the
// owner-merge card and gesture are dropped (served and now:
// ownerMergeNotBefore). False when the lease is stale.
func (db *DB) RewaitFixWatchmanItem(id int64, lease, notBefore time.Time, errText string, served OwnerMergeAsk, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET state = 'waiting_fix', lease_until = NULL, attempts = MAX(attempts - 1, 0),
			`+ownerMergeNotBefore+`, error = ?, `+leaveOwnerMerge+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, served.Ask, served.At, wmTime(now), wmTime(notBefore), errText, id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("putting watchman item %d back to wait for a fix: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanRelevance is the last relevance verdict on a leaf: what main's head
// was when it was judged, the verdict (current, done_already, obsolete), why,
// the commits that show it, and the status the leaf was closed to ("" = not
// closed). OwnerKept means the owner reopened it: Watchman never closes it
// again.
type WatchmanRelevance struct {
	TargetID                                         int64
	MainHead, Verdict, Reason, Commits, ClosedStatus string
	// ClosedHistoryID is the target_status_history row the close wrote (0 = none); Undo reverses only that row.
	ClosedHistoryID int64
	OwnerKept       bool
	CheckedAt       time.Time
}

// PutWatchmanRelevance writes r as its leaf's verdict. owner_kept is never
// written here (a new row gets 0, a second write keeps it): the flag changes
// only through SetWatchmanRelevanceOwnerKept.
func (db *DB) PutWatchmanRelevance(r WatchmanRelevance) error {
	return putWatchmanRelevance(db, r)
}

// PutWatchmanRelevanceTx is PutWatchmanRelevance inside tx, so a verdict and
// the board move it justifies commit (or roll back) together.
func PutWatchmanRelevanceTx(tx *sql.Tx, r WatchmanRelevance) error {
	return putWatchmanRelevance(tx, r)
}

func putWatchmanRelevance(ex sqlExecer, r WatchmanRelevance) error {
	_, err := ex.Exec(`INSERT INTO watchman_relevance (target_id, main_head, verdict, reason, commits, closed_status, closed_history_id, owner_kept, checked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?)
		ON CONFLICT(target_id) DO UPDATE SET main_head = excluded.main_head, verdict = excluded.verdict, reason = excluded.reason,
			commits = excluded.commits, closed_status = excluded.closed_status, closed_history_id = excluded.closed_history_id, checked_at = excluded.checked_at`,
		r.TargetID, r.MainHead, r.Verdict, r.Reason, r.Commits, r.ClosedStatus, r.ClosedHistoryID, wmTime(r.CheckedAt))
	if err != nil {
		return fmt.Errorf("writing the watchman relevance of target %d: %w", r.TargetID, err)
	}
	return nil
}

// SetWatchmanRelevanceOwnerKept marks the leaf as one the owner keeps open
// (the Desktop Undo, override detection): Watchman never closes it again.
// False when the leaf has no verdict row.
func (db *DB) SetWatchmanRelevanceOwnerKept(targetID int64) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_relevance SET owner_kept = 1 WHERE target_id = ?`, targetID)
	if err != nil {
		return false, fmt.Errorf("keeping target %d open for the owner: %w", targetID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanRelevanceFor is targetID's verdict row; nil when it has none.
func (db *DB) WatchmanRelevanceFor(targetID int64) (*WatchmanRelevance, error) {
	return watchmanRelevanceOn(context.Background(), db, targetID)
}

func watchmanRelevanceOn(ctx context.Context, q Querier, targetID int64) (*WatchmanRelevance, error) {
	r := WatchmanRelevance{TargetID: targetID}
	var kept int
	var checked string
	err := q.QueryRowContext(ctx, `SELECT main_head, verdict, reason, commits, closed_status, closed_history_id, owner_kept, checked_at
		FROM watchman_relevance WHERE target_id = ?`, targetID).
		Scan(&r.MainHead, &r.Verdict, &r.Reason, &r.Commits, &r.ClosedStatus, &r.ClosedHistoryID, &kept, &checked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the watchman relevance of target %d: %w", targetID, err)
	}
	r.OwnerKept = kept != 0
	if r.CheckedAt, err = time.Parse(time.RFC3339, checked); err != nil {
		return nil, fmt.Errorf("parsing watchman relevance checked_at %q: %w", checked, err)
	}
	return &r, nil
}

// The causes of an automatic start.
const (
	WatchmanStartDrive   = "drive"
	WatchmanStartFix     = "fix"
	WatchmanStartRestart = "restart"
)

// WatchmanStart is one automatic start of an agent on a target: ItemID the
// journal item that asked for it (0 = none), StartedAt when it was claimed.
type WatchmanStart struct {
	TargetID int64
	// RootID is the armed target whose subtree the daily cap counts
	// (WatchmanArmedAncestor of TargetID, resolved by the caller); 0 =
	// TargetID. The row itself keeps TargetID.
	RootID    int64
	Cause     string
	ItemID    int64
	StartedAt time.Time
	// Replacing is the session a restart puts this one in the place of (0 =
	// none): such a start is never refused by parallel_sessions.
	Replacing int64
	// Gone are unfinished sessions of the subtree the caller saw with no live
	// run. The claim does not count them, unless the row alone says the
	// session holds its place: it may still be being launched, or its restart
	// is owed (watchmanStartRoom). A session that appeared after the caller's
	// look is not in it, so it counts.
	Gone []int64
	// Alone refuses the start, below parallel_sessions too, while a session is
	// bound to TargetID itself or another start of it is in flight. For a
	// hand-over (SessionID set: a helper's) a sub-session there refuses it too
	// (watchmanSubSessionOn, WithWatchmanGoneSubSessions).
	Alone bool
	// SessionID is a session whose own arming allows the start too (a
	// hand-over's; 0 = only a target's arming does): with no armed target
	// above TargetID, RootID is TargetID itself.
	SessionID int64
	// NextTask marks the drive's start on an open leaf (TargetID): refused
	// while the drive is held (WatchmanDriveHeld), and once the leaf is no
	// longer free (WatchmanEligibleLeaves, WatchmanLeafBusy).
	NextTask bool
	// Intent is the intent of the next task's leaf as the caller judged it (nil
	// = not compared): one that reads otherwise by the claim may wait for other
	// tasks of its plan, so it is refused as taken.
	Intent *string
	// DriveRoot is the armed target a next task's drive runs on, the outermost
	// one (0 = RootID): its hold, its final merge and its parallel_sessions
	// bound the start, so a nested arming gives no second limit. The daily cap
	// stays RootID's.
	DriveRoot int64
	// AskHold makes a start that is not a next task's (a check-in's restart)
	// honour the holds too: the drive's on DriveRoot, and a plan's on TargetID
	// (WatchmanStartHeld).
	AskHold bool
}

// ClaimWatchmanStart records a start before it is made, so a crash between
// the claim and the start still counts against the daily cap. The count of
// the starts since `since` under s.RootID (its subtree) and the insert run in
// one write transaction: with limit starts already counted nothing is inserted and ok is
// false. A StartedAt before `since` (a zero one included) is an error: the count would never see the row.
// The returned id goes to MarkWatchmanStartMade once a session exists.
func (db *DB) ClaimWatchmanStart(ctx context.Context, s WatchmanStart, limit int, since time.Time) (id int64, ok bool, err error) {
	id, res, err := db.claimWatchmanStart(ctx, s, limit, since, false)
	return id, res == WatchmanClaimMade, err
}

// WatchmanClaim is how a claim of a start ended.
type WatchmanClaim int

const (
	WatchmanClaimMade     WatchmanClaim = iota // a row was written
	WatchmanClaimCapped                        // the daily cap is reached
	WatchmanClaimDisarmed                      // the target (and its ancestors) is no longer armed
	// WatchmanClaimMoved: the target's nearest armed ancestor changed since
	// the caller read it, or it left the DriveRoot.
	WatchmanClaimMoved
	// WatchmanClaimHeld: a next task's start or one with AskHold, and a hold
	// stands (WatchmanDriveHeld, WatchmanStartHeld).
	WatchmanClaimHeld
	// WatchmanClaimAtLimit: the goal has parallel_sessions live sessions, or
	// (Alone) its target has one.
	WatchmanClaimAtLimit
	// WatchmanClaimTaken: a next task's start, and its leaf is no longer free
	// (watchmanNextTaskFreeOn) or has another Intent; or a restart of a
	// session restarted, or started by a restart, within
	// WatchmanRestartAgainAfter.
	WatchmanClaimTaken
)

// ClaimWatchmanStartArmed is ClaimWatchmanStart with the target's nearest
// armed ancestor re-read inside the same write transaction: an owner's Take
// back since the caller's own check (none left) is WatchmanClaimDisarmed, and
// a target moved under another armed target (one other than s.RootID), or a
// next task's no longer under s.DriveRoot, is WatchmanClaimMoved — never a
// claim or a cap, so the count and the arming read the same tree. A next
// task's start held by a plugin stop recorded since the caller's look is
// WatchmanClaimHeld, and one whose leaf was taken since then is
// WatchmanClaimTaken, so two passes never start one leaf twice. Unless
// s.Replacing, the claim also counts, in the same transaction, the goal's
// live sessions and the starts in flight against the project's
// parallel_sessions (watchmanStartRoom): WatchmanClaimAtLimit, so two
// processes never both take the last place. A restart asks no room, but one
// session is restarted once within WatchmanRestartAgainAfter, and so is its
// replacement (WatchmanRestartedSince): when the stall watch and a check-in
// both decide to restart it, the later claim is WatchmanClaimTaken.
func (db *DB) ClaimWatchmanStartArmed(ctx context.Context, s WatchmanStart, limit int, since time.Time) (int64, WatchmanClaim, error) {
	return db.claimWatchmanStart(ctx, s, limit, since, true)
}

func (db *DB) claimWatchmanStart(ctx context.Context, s WatchmanStart, limit int, since time.Time, requireArmed bool) (id int64, res WatchmanClaim, err error) {
	if s.StartedAt.IsZero() {
		return 0, WatchmanClaimCapped, fmt.Errorf("claiming a watchman start on target %d: StartedAt is zero", s.TargetID)
	}
	if s.StartedAt.Before(since) {
		return 0, WatchmanClaimCapped, fmt.Errorf("claiming a watchman start on target %d: StartedAt %s is before the window %s", s.TargetID, wmTime(s.StartedAt), wmTime(since))
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, WatchmanClaimCapped, fmt.Errorf("claiming a watchman start on target %d: %w", s.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	root := s.RootID
	if root == 0 {
		root = s.TargetID
	}
	if requireArmed {
		armed, err := watchmanArmedAncestorOn(ctx, tx, s.TargetID)
		if err != nil {
			return 0, WatchmanClaimCapped, err
		}
		if armed == 0 && s.SessionID != 0 {
			own, err := watchmanStartArmedTx(ctx, tx, s.SessionID, s.TargetID)
			if err != nil {
				return 0, WatchmanClaimCapped, err
			}
			if own {
				armed = s.TargetID
			}
		}
		if armed == 0 {
			return 0, WatchmanClaimDisarmed, nil
		}
		if armed != root {
			return 0, WatchmanClaimMoved, nil
		}
	}
	goal := root // whose parallel_sessions the start takes a place of
	if requireArmed && s.Replacing != 0 {
		again, err := watchmanRestartedSinceOn(ctx, tx, s.Replacing, s.StartedAt.Add(-WatchmanRestartAgainAfter))
		if err != nil {
			return 0, WatchmanClaimCapped, err
		}
		if again {
			return 0, WatchmanClaimTaken, nil
		}
	}
	if s.NextTask || s.AskHold {
		if s.DriveRoot != 0 {
			goal = s.DriveRoot
		}
		if goal != root { // root was read as an ancestor just now, the goal was not
			under, err := targetUnderOn(ctx, tx, s.TargetID, goal)
			if err != nil {
				return 0, WatchmanClaimCapped, err
			}
			if !under {
				return 0, WatchmanClaimMoved, nil
			}
		}
		held, err := watchmanDriveHeldOn(ctx, tx, goal)
		if err == nil && !held && s.AskHold {
			held, err = planHeldOn(ctx, tx, s.TargetID)
		}
		if err != nil {
			return 0, WatchmanClaimCapped, err
		}
		if held {
			return 0, WatchmanClaimHeld, nil
		}
	}
	if s.NextTask {
		free, err := watchmanNextTaskFreeOn(ctx, tx, goal, s.TargetID, s.StartedAt)
		if err != nil {
			return 0, WatchmanClaimCapped, err
		}
		if free && s.Intent != nil {
			if err := tx.QueryRowContext(ctx, `SELECT intent = ? FROM targets WHERE id = ?`, *s.Intent, s.TargetID).Scan(&free); err != nil {
				return 0, WatchmanClaimCapped, fmt.Errorf("reading the intent of target %d: %w", s.TargetID, err)
			}
		}
		if !free {
			return 0, WatchmanClaimTaken, nil
		}
	}
	n, err := countWatchmanStartsUnder(ctx, tx, root, since)
	if err != nil {
		return 0, WatchmanClaimCapped, err
	}
	if n >= limit {
		return 0, WatchmanClaimCapped, nil
	}
	if requireArmed && s.Replacing == 0 {
		room, err := db.watchmanStartRoom(ctx, tx, s, goal)
		if err != nil {
			return 0, WatchmanClaimCapped, err
		}
		if !room {
			return 0, WatchmanClaimAtLimit, nil
		}
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO watchman_starts (target_id, cause, item_id, started_at, replaces_session_id) VALUES (?, ?, ?, ?, ?)`,
		s.TargetID, s.Cause, s.ItemID, wmTime(s.StartedAt), s.Replacing)
	if err != nil {
		return 0, WatchmanClaimCapped, fmt.Errorf("claiming a watchman start on target %d: %w", s.TargetID, err)
	}
	if id, err = r.LastInsertId(); err != nil {
		return 0, WatchmanClaimCapped, fmt.Errorf("claiming a watchman start on target %d: %w", s.TargetID, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, WatchmanClaimCapped, fmt.Errorf("claiming a watchman start on target %d: %w", s.TargetID, err)
	}
	return id, WatchmanClaimMade, nil
}

// WatchmanStartInFlight is how long a claim with no known outcome holds a
// place of parallel_sessions: its launch may still be under way, or the
// process that made it died.
const WatchmanStartInFlight = 10 * time.Minute

// WatchmanRestartAgainAfter is how long after a restart of a session was
// claimed, made or not, the same session is not restarted again, and neither is
// the session that restart started.
const WatchmanRestartAgainAfter = 10 * time.Minute

// WatchmanRestartedSince reports whether after since a restart of session id
// was claimed, whatever came of it, or one that started id. A replacement that
// did not start, or whose start nobody recorded, may be restarted.
func (db *DB) WatchmanRestartedSince(ctx context.Context, id int64, since time.Time) (bool, error) {
	return watchmanRestartedSinceOn(ctx, db, id, since)
}

func watchmanRestartedSinceOn(ctx context.Context, q Querier, id int64, since time.Time) (again bool, err error) {
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_starts
			WHERE cause = ? AND (replaces_session_id = ? OR (session_id = ? AND ok = 1)) AND started_at > ?)`,
		WatchmanStartRestart, id, id, wmTime(since)).Scan(&again); err != nil {
		return false, fmt.Errorf("reading the restarts of session %d: %w", id, err)
	}
	return again, nil
}

// WatchmanStartHeld reports whether a start on targetID under the drive of
// goal is held: the drive is (WatchmanDriveHeld), or a plan holds targetID.
// The claim of a start with AskHold asks the same.
func (db *DB) WatchmanStartHeld(ctx context.Context, goal, targetID int64) (bool, error) {
	if held, err := watchmanDriveHeldOn(ctx, db, goal); err != nil || held {
		return held, err
	}
	return planHeldOn(ctx, db, targetID)
}

// planHeldOn reports whether targetID is held (TargetHeldSQL: on a board with no
// Blocked column too) by its plan's "Depends on".
func planHeldOn(ctx context.Context, q Querier, targetID int64) (held bool, err error) {
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM targets t WHERE t.id = ? AND t.blocked_by_plan = 1 AND `+TargetHeldSQL("t")+`)`,
		targetID).Scan(&held); err != nil {
		return false, fmt.Errorf("reading the plan hold of target %d: %w", targetID, err)
	}
	return held, nil
}

// WatchmanStallRestarting is a stall row's last_delivery while a restart of its
// session is owed: written before the old run is stopped, cleared when the
// replacement took over, the stall was parked, or the run turned out to be
// another one. Until then the session's place is reserved (watchmanStartRoom).
const WatchmanStallRestarting = "restarting"

// WatchmanStartRoom is the claim's count read ahead of it, on s.RootID: a
// start it refuses costs nothing (no place made, no cap card). The claim's own
// count decides.
func (db *DB) WatchmanStartRoom(ctx context.Context, s WatchmanStart) (bool, error) {
	return db.watchmanStartRoom(ctx, db, s, s.RootID)
}

// watchmanRestartOwedSQL is a terminal_sessions row ts whose restart is owed
// (WatchmanStallRestarting) while Watchman still has it in its own right (it
// restarts no other). A function, as
// armedSessionsFrom.
func watchmanRestartOwedSQL() string {
	return `(ts.id IN (SELECT id FROM (` + ownArmedSessionsFrom() + `))
		AND EXISTS (SELECT 1 FROM watchman_stalls st WHERE st.session_id = ts.id AND st.last_delivery = '` + WatchmanStallRestarting + `'))`
}

// watchmanStartRoom reports whether s may add a session under root: the
// unfinished root sessions of root's subtree (WatchmanTargetSessions, but
// s.Gone) and the claims in flight there are fewer than the project's
// parallel_sessions, read through q so a changed setting applies to the next
// start; and, with s.Alone, none of either is on s.TargetID, nor, for a
// hand-over, a sub-session (watchmanSubSessionOn).
//
// A session in s.Gone holds its place all the same in two cases:
//   - its row is younger than WatchmanStartInFlight and its launch is not
//     known to have failed (by its claim, or by the row's own launch error,
//     watchmanLaunchFailedSQL). The row is written before the run goes live,
//     so the caller may have looked in between — at another Watchman process's
//     start, marked made since, or at the owner's, which has no claim. A
//     session that exited that soon holds its place until then too.
//   - its restart is owed (WatchmanStallRestarting) while Watchman still has
//     it. The marker is written before the old run is stopped, so a fix, a
//     hand-over or the drive (another goroutine or process) never takes the
//     place of a restart: it is refused here until the marker is cleared,
//     and the replacement (s.Replacing) is never asked. The owner is asked
//     nothing: his own start always wins, the replacement runs beside it.
//
// One start takes one place. A claim is counted only until its session's row
// is there (LinkWatchmanStartTx links the two as the row is written), and
// while a restart is owed, the reserved session stands for its claim and for
// its replacement's row too. The claim of a sub-session's restart takes no
// place, as the sub-session.
func (db *DB) watchmanStartRoom(ctx context.Context, q Querier, s WatchmanStart, root int64) (bool, error) {
	workbench, err := targetWorkbenchOn(ctx, q, root)
	if err != nil {
		return false, err
	}
	limit, err := db.WatchmanParallelSessions(ctx, q, workbench)
	if err != nil {
		return false, err
	}
	gone, err := json.Marshal(append([]int64{}, s.Gone...))
	if err != nil {
		return false, fmt.Errorf("counting the live sessions under target %d: %w", root, err)
	}
	var all, own int
	if err := q.QueryRowContext(ctx, watchmanTreeCTE+`, reserved(id) AS (
			SELECT ts.id FROM terminal_sessions ts WHERE `+watchmanRootSessionSQL+` AND ts.`+NotDeletingSQL+`
				AND `+watchmanRestartOwedSQL()+`
		), taken(target_id) AS (
			SELECT ts.target_id FROM terminal_sessions ts WHERE `+watchmanRootSessionSQL+` AND ts.`+NotDeletingSQL+`
				AND (ts.id NOT IN (SELECT value FROM json_each(?3))
					OR (ts.created_at > ?4 AND ts.created_at <= ?5
						AND NOT EXISTS (SELECT 1 FROM watchman_starts f WHERE f.session_id = ts.id AND f.failed = 1)
						AND NOT (`+watchmanLaunchFailedSQL+`))
					OR ts.id IN (SELECT id FROM reserved))
				AND NOT EXISTS (SELECT 1 FROM watchman_starts r WHERE r.session_id = ts.id AND r.failed = 0
					AND r.replaces_session_id IN (SELECT id FROM reserved))
			UNION ALL
			SELECT target_id FROM watchman_starts WHERE target_id IN (SELECT id FROM down) AND ok = 0 AND failed = 0 AND started_at > ?4
				AND session_id = 0 AND COALESCE(replaces_session_id, 0) NOT IN (SELECT id FROM reserved)
				AND NOT EXISTS (SELECT 1 FROM terminal_sessions o WHERE o.id = replaces_session_id AND o.parent_session_id IS NOT NULL)
		)
		SELECT COUNT(*), COUNT(CASE WHEN target_id = ?2 THEN 1 END) FROM taken`,
		root, s.TargetID, string(gone), wmTime(s.StartedAt.Add(-WatchmanStartInFlight)), wmTime(s.StartedAt)).Scan(&all, &own); err != nil {
		return false, fmt.Errorf("counting the live sessions under target %d: %w", root, err)
	}
	if all >= limit || s.Alone && own > 0 {
		return false, nil
	}
	if s.Alone && s.SessionID != 0 {
		sub, err := watchmanSubSessionOn(ctx, q, s)
		return !sub, err
	}
	return true, nil
}

// FailWatchmanStart records that the claimed start id's launch failed, with
// the session row it left (0: none), in one statement. A claim linked to its
// row (LinkWatchmanStartTx) with neither ok nor failed is a launch whose
// outcome nobody recorded.
func (db *DB) FailWatchmanStart(id, sessionID int64) error {
	if _, err := db.Exec(`UPDATE watchman_starts SET failed = 1, session_id = CASE WHEN ? != 0 THEN ? ELSE session_id END WHERE id = ?`,
		sessionID, sessionID, id); err != nil {
		return fmt.Errorf("marking watchman start %d failed: %w", id, err)
	}
	return nil
}

// CountWatchmanStartsUnder counts the starts claimed on rootID or anywhere in
// its own subtree (watchmanOwnSubtreeCTE: a nested target armed itself keeps
// its own budget, D3) at or after since (made or not: a failed start still
// spends the cap) — the daily cap of an armed target, its sub-targets
// included.
func (db *DB) CountWatchmanStartsUnder(rootID int64, since time.Time) (int, error) {
	return countWatchmanStartsUnder(context.Background(), db, rootID, since)
}

// watchmanOwnSubtreeCTE is target ?1 and its descendants, except the subtree
// of any descendant armed itself (a nested armed target is a root of its
// own: its budget is its own, D3). It follows
// parent_id with no workbench filter, as the armed-ancestor walk does, so
// the two read the same tree; UNION ends the walk on a row already seen.
const watchmanOwnSubtreeCTE = `WITH RECURSIVE down(id) AS (
		SELECT ?1
		UNION
		SELECT t.id FROM targets t JOIN down ON t.parent_id = down.id
		WHERE NOT EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id = t.id)
	)`

// watchmanTreeCTE is target ?1 and every descendant, armed or not, with no
// workbench filter; UNION ends the walk on a row already seen. The live
// check reads it on the nearest armed target: every root session on it or
// under it takes a place of parallel_sessions there (D3).
const watchmanTreeCTE = `WITH RECURSIVE down(id) AS (
		SELECT ?1
		UNION
		SELECT t.id FROM targets t JOIN down ON t.parent_id = down.id
	)`

func countWatchmanStartsUnder(ctx context.Context, q Querier, rootID int64, since time.Time) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, watchmanOwnSubtreeCTE+`
		SELECT COUNT(*) FROM watchman_starts WHERE target_id IN (SELECT id FROM down) AND started_at >= ?2`,
		rootID, wmTime(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting watchman starts under target %d: %w", rootID, err)
	}
	return n, nil
}

// CloseTargetIfTx is a compare-and-set of a target's status inside tx: it
// re-reads the status and the newest target_status_history id, and moves the
// target to newStatus only when the status is wantStatus and (wantHistoryID is
// not 0) the newest history row is wantHistoryID — nothing moved it since the
// caller decided. With column set (a board column title or id) the target
// lands in that column of its board; else only the status is written. The
// write is recorded as ActorSystem. False, with nothing written, when
// anything moved, or the target is held (TargetHeldSQL): Watchman never closes
// a blocked task, also one blocked since the caller decided.
func CloseTargetIfTx(tx *sql.Tx, id int64, wantStatus string, wantHistoryID int64, newStatus, column string) (bool, error) {
	var status string
	var project sql.NullInt64
	var held bool
	if err := tx.QueryRow(`SELECT status, project_id, `+TargetHeldSQL("")+` FROM targets WHERE id = ?`, id).Scan(&status, &project, &held); err != nil {
		return false, fmt.Errorf("reading target %d for a guarded close: %w", id, err)
	}
	if status != wantStatus || held {
		return false, nil
	}
	if wantHistoryID != 0 {
		var last int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM target_status_history WHERE target_id = ?`, id).Scan(&last); err != nil {
			return false, fmt.Errorf("reading target %d status history: %w", id, err)
		}
		if last != wantHistoryID {
			return false, nil
		}
	}
	if column == "" {
		if err := updateTargetStatusOn(tx, int(id), newStatus, ActorSystem); err != nil {
			return false, fmt.Errorf("closing target %d: %w", id, err)
		}
		return true, nil
	}
	if !project.Valid {
		return false, fmt.Errorf("closing target %d to column %q: the target is on no board", id, column)
	}
	cols, err := getBoardColumnsOn(tx, project.Int64)
	if err != nil {
		return false, fmt.Errorf("closing target %d to column %q: %w", id, column, err)
	}
	colStatus, colID, ok := cols.Resolve(column)
	if !ok {
		return false, fmt.Errorf("closing target %d: board column %q not found", id, column)
	}
	if colStatus != newStatus {
		return false, fmt.Errorf("closing target %d: board column %q is of status %s, not %s", id, column, colStatus, newStatus)
	}
	if err := setTargetColumnTx(tx, id, colStatus, colID, ActorSystem); err != nil {
		return false, fmt.Errorf("closing target %d to column %q: %w", id, column, err)
	}
	return true, nil
}

// watchmanLeafSQL is the SQL test that a targets row has no live sub-target:
// dismissed children do not count, as in the progress recompute (targets.go).
const watchmanLeafSQL = `NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = targets.id AND c.status != 'dismissed')`

// WatchmanSessionLeaves are the leaves a session worked: its bound target
// when that is a leaf, else the leaves of its subtree in progress or in
// review whose branch is branch (the branch the caller reviewed; the session's
// own worktree_branch is NULL in the workbench folder and stale after a
// switch) and that live in the session's folder (a leaf with no folder and a
// session with none are both the home folder: two repos may share a name).
// A held leaf (Target.Held) is among them: the merge gate judges it too, and
// a caller that closes what it reads skips it. A sub-session that
// inherited its parent's target has none (SessionTargetInherited): the
// parent finishes and merges those leaves, once.
func (db *DB) WatchmanSessionLeaves(ctx context.Context, sessionID int64, branch string) ([]Target, error) {
	// One read-only transaction: a home-folder change between the reads must
	// not pair a session with another repo's leaves.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the leaves of session %d: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	return watchmanSessionLeavesTx(ctx, tx, sessionID, branch)
}

func watchmanSessionLeavesTx(ctx context.Context, tx *sql.Tx, sessionID int64, branch string) ([]Target, error) {
	var bound, project, folder sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT target_id, project_id, workbench_folder_id FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, sessionID).
		Scan(&bound, &project, &folder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading session %d for its leaves: %w", sessionID, err)
	}
	if !bound.Valid {
		return nil, nil
	}
	if inherited, err := SessionTargetInherited(ctx, tx, sessionID); err != nil || inherited {
		return nil, err
	}
	// NULL is the home folder on both sides: a CLI-started session carries the
	// home folder's real id, a target with no folder stores NULL.
	var home int64
	if f, err := homeFolderOn(ctx, tx, project.Int64); err == nil {
		home = f.ID
	} else if !errors.Is(err, ErrWorkbenchNotFound) {
		return nil, fmt.Errorf("reading the home folder of workbench %d: %w", project.Int64, err)
	}
	if !folder.Valid {
		folder = sql.NullInt64{Int64: home, Valid: true}
	}
	rows, err := tx.QueryContext(ctx, ticketSubtreeCTE+` SELECT `+targetSelectCols+` FROM targets WHERE id IN (SELECT id FROM down)
		AND `+watchmanLeafSQL+`
		AND (id = ?1 OR (status IN ('in_progress','in_review') AND ?3 != '' AND `+trimmedBranch+` = ?3
			AND COALESCE(workbench_folder_id, ?5) = ?4))
		ORDER BY id`, bound.Int64, project.Int64, strings.TrimSpace(branch), folder.Int64, home)
	if err != nil {
		return nil, fmt.Errorf("reading the leaves of session %d: %w", sessionID, err)
	}
	return scanTargetRows(rows)
}

// WatchmanOpenLeaves are the leaves of targetID's subtree still to do: status
// todo, not held by a step (TargetHeldSQL) and no open ask on them, by
// priority (high first), then id.
func (db *DB) WatchmanOpenLeaves(targetID int64) ([]Target, error) {
	return watchmanOpenLeavesOn(context.Background(), db, targetID, "")
}

// watchmanOpenLeavesOn is WatchmanOpenLeaves read through q, narrowed by and
// (an SQL condition starting with AND, its arguments from ?3 on).
func watchmanOpenLeavesOn(ctx context.Context, q Querier, targetID int64, and string, args ...any) ([]Target, error) {
	project, err := targetWorkbenchOn(ctx, q, targetID)
	if err != nil {
		return nil, fmt.Errorf("the open leaves of target %d: %w", targetID, err)
	}
	rows, err := q.QueryContext(ctx, ticketSubtreeCTE+` SELECT `+targetSelectCols+` FROM targets WHERE id IN (SELECT id FROM down)
		AND status = 'todo' AND NOT `+TargetHeldSQL("")+` AND `+watchmanLeafSQL+`
		AND NOT EXISTS (SELECT 1 FROM owner_asks a WHERE a.target_id = targets.id AND a.status = 'open')`+and+`
		ORDER BY CASE priority WHEN 'high' THEN 0 WHEN 'medium' THEN 1 ELSE 2 END, id`, append([]any{targetID, project}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("reading the open leaves of target %d: %w", targetID, err)
	}
	return scanTargetRows(rows)
}

// WatchmanDoneLeavesInColumn are the done leaves of targetID's subtree that
// sit in the board column titled column (an umbrella's leaves merged into it,
// moved on when the umbrella lands in main) as the board shows them: when it
// is the done status's first column, a done leaf with no column shows there
// too (BoardColumnLayout's effectiveColumn) and is listed. None when the board defines no done column
// of that title.
func (db *DB) WatchmanDoneLeavesInColumn(targetID int64, column string) ([]Target, error) {
	var project sql.NullInt64
	if err := db.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, targetID).Scan(&project); err != nil {
		return nil, fmt.Errorf("reading target %d for its done leaves: %w", targetID, err)
	}
	cols, err := db.GetBoardColumns(project.Int64)
	if err != nil {
		return nil, fmt.Errorf("reading the board of target %d: %w", targetID, err)
	}
	status, colID, ok := cols.Resolve(column)
	if !ok || status != "done" || colID == nil {
		return nil, nil
	}
	// Only the leaves in targetID's own repository (NULL = the home folder on
	// both sides): another folder's leaves did not land with its merge.
	home, err := db.homeFolderOrZero(context.Background(), project.Int64)
	if err != nil {
		return nil, fmt.Errorf("reading the home folder of workbench %d: %w", project.Int64, err)
	}
	inColumn := `board_column_id = ?3`
	if first := slices.IndexFunc(cols.Columns, func(c BoardColumn) bool { return c.Status == "done" }); first >= 0 && cols.Columns[first].ID == *colID {
		// The first done column also shows the done leaves with no column (a
		// trigger keeps a stored column one of the status's own).
		inColumn = `(board_column_id = ?3 OR board_column_id IS NULL)`
	}
	rows, err := db.Query(ticketSubtreeCTE+` SELECT `+targetSelectCols+` FROM targets WHERE id IN (SELECT id FROM down)
		AND status = 'done' AND `+inColumn+` AND `+watchmanLeafSQL+`
		AND COALESCE(workbench_folder_id, ?4) = COALESCE((SELECT workbench_folder_id FROM targets WHERE id = ?1), ?4)
		ORDER BY id`, targetID, project.Int64, *colID, home)
	if err != nil {
		return nil, fmt.Errorf("reading the done leaves of target %d: %w", targetID, err)
	}
	return scanTargetRows(rows)
}

// WatchmanUnfinishedLeaves are the leaves of targetID's subtree not done or
// dismissed (todo, blocked, in progress, in review, snoozed — with or
// without an open ask): while any is left, the umbrella does not go into main.
func (db *DB) WatchmanUnfinishedLeaves(targetID int64) ([]Target, error) {
	var project sql.NullInt64
	if err := db.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, targetID).Scan(&project); err != nil {
		return nil, fmt.Errorf("reading target %d for its unfinished leaves: %w", targetID, err)
	}
	rows, err := db.Query(ticketSubtreeCTE+` SELECT `+targetSelectCols+` FROM targets WHERE id IN (SELECT id FROM down)
		AND status NOT IN ('done', 'dismissed') AND `+watchmanLeafSQL+` ORDER BY id`, targetID, project.Int64)
	if err != nil {
		return nil, fmt.Errorf("reading the unfinished leaves of target %d: %w", targetID, err)
	}
	return scanTargetRows(rows)
}

// watchmanMergeFolderSQL is a merge item's (alias wi) workbench folder, the
// one stored when it was queued; NULL reads as the home folder :home. Two
// repositories of one workbench may share a branch name or a PR number, so a
// merge is always keyed by its folder too.
const watchmanMergeFolderSQL = `COALESCE(wi.workbench_folder_id, :home)`

// watchmanMergeFolderTx is the workbench folder a new merge item is queued
// for: its session's folder, or the umbrella target's for a final item (ref
// target); NULL = the home folder.
func watchmanMergeFolderTx(tx *sql.Tx, it WatchmanItem) (sql.NullInt64, error) {
	var folder sql.NullInt64
	var err error
	switch {
	case it.RefKind == "target":
		err = tx.QueryRow(`SELECT workbench_folder_id FROM targets WHERE id = ?`, it.RefID).Scan(&folder)
	case it.SessionID != 0:
		err = tx.QueryRow(`SELECT workbench_folder_id FROM terminal_sessions WHERE id = ?`, it.SessionID).Scan(&folder)
	default:
		return folder, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, nil
	}
	if err != nil {
		return folder, fmt.Errorf("reading the folder of merge item %s/%d: %w", it.RefKind, it.RefID, err)
	}
	return folder, nil
}

// WatchmanFinalFolderMoved reports whether merge item itemID, an umbrella's
// final item (ref 'target'), is queued for another workbench folder than its
// target's current one (update_target, or the folder's removal, moved the
// target since; spec 2026-12-02 §6d). The home folder matches by its id,
// whether stored as NULL or by id. False for any other item.
func (db *DB) WatchmanFinalFolderMoved(ctx context.Context, itemID int64) (bool, error) {
	return watchmanFinalFolderMoved(ctx, db, itemID)
}

// WatchmanFinalFolderMovedTx is WatchmanFinalFolderMoved read inside tx (the
// transaction that records the merge and its board moves).
func WatchmanFinalFolderMovedTx(ctx context.Context, tx *sql.Tx, itemID int64) (bool, error) {
	return watchmanFinalFolderMoved(ctx, tx, itemID)
}

func watchmanFinalFolderMoved(ctx context.Context, q Querier, itemID int64) (bool, error) {
	var wb int64
	var refKind string
	var stored, cur sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT wi.workbench_id, wi.ref_kind, wi.workbench_folder_id, t.workbench_folder_id
		FROM watchman_items wi LEFT JOIN targets t ON wi.ref_kind = 'target' AND t.id = wi.ref_id
		WHERE wi.id = ?`, itemID).Scan(&wb, &refKind, &stored, &cur)
	if err != nil {
		return false, fmt.Errorf("reading the folder of merge item %d: %w", itemID, err)
	}
	if refKind != "target" || stored == cur {
		return false, nil
	}
	var home int64
	switch f, err := homeFolderOn(ctx, q, wb); {
	case err == nil:
		home = f.ID
	case !errors.Is(err, ErrWorkbenchNotFound):
		return false, fmt.Errorf("reading the home folder of workbench %d: %w", wb, err)
	}
	orHome := func(id sql.NullInt64) int64 {
		if !id.Valid {
			return home
		}
		return id.Int64
	}
	return orHome(stored) != orHome(cur), nil
}

// homeFolderOrZero is workbenchID's home folder id, 0 when it has none.
func (db *DB) homeFolderOrZero(ctx context.Context, workbenchID int64) (int64, error) {
	home, err := db.HomeFolderID(ctx, workbenchID)
	if errors.Is(err, ErrWorkbenchNotFound) {
		return 0, nil
	}
	return home, err
}

// WatchmanBranchFixRequests counts the fixes Watchman asked for on merge item
// itemID's branch, in its workbench folder, since the branch last merged
// there: the sum over those merge items (one per Approve) after the newest
// one that finished merged, so the cap holds across request → push → new
// review → new item cycles.
func (db *DB) WatchmanBranchFixRequests(ctx context.Context, itemID int64) (int, error) {
	var wb int64
	if err := db.QueryRowContext(ctx, `SELECT workbench_id FROM watchman_items WHERE id = ?`, itemID).Scan(&wb); err != nil {
		return 0, fmt.Errorf("reading merge item %d: %w", itemID, err)
	}
	home, err := db.homeFolderOrZero(ctx, wb)
	if err != nil {
		return 0, fmt.Errorf("reading the home folder of workbench %d: %w", wb, err)
	}
	var n int
	err = db.QueryRowContext(ctx, `WITH m AS (
			SELECT wi.id, wi.question, wi.outcome, wi.fix_requests, `+watchmanMergeFolderSQL+` AS folder
			FROM watchman_items wi WHERE wi.kind = 'merge' AND wi.workbench_id = :wb),
		me AS (SELECT question, folder FROM m WHERE id = :item)
		SELECT COALESCE(SUM(m.fix_requests), 0) FROM m, me
		WHERE m.question = me.question AND m.folder = me.folder
		  AND m.id > COALESCE((SELECT MAX(m2.id) FROM m m2
			WHERE m2.question = me.question AND m2.folder = me.folder AND m2.outcome = 'merged'), 0)`,
		sql.Named("home", home), sql.Named("wb", wb), sql.Named("item", itemID)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting the fix requests of merge item %d: %w", itemID, err)
	}
	return n, nil
}

// WatchmanMergedBySomeoneElse is the rationale of a merge item that found its
// PR merged by someone else (the owner by hand): that merge is the owner's.
const WatchmanMergedBySomeoneElse = "merged by someone else"

// WatchmanMergedByOwner is the rationale of a merge item that waited for the
// owner (its project's auto_merge stopped it) and found the merge landed; and
// WatchmanSettledByOwner of one the owner settled on his word, without a
// check (#2730). Both merges are the owner's, as WatchmanMergedBySomeoneElse.
const (
	WatchmanMergedByOwner  = "merged by the owner"
	WatchmanSettledByOwner = "settled by the owner without a check"
)

// WatchmanOwnerMergeRationale reports whether a merged item with this
// rationale is the owner's merge, not Watchman's (WATCHMAN-03).
func WatchmanOwnerMergeRationale(rationale string) bool {
	switch rationale {
	case WatchmanMergedBySomeoneElse, WatchmanMergedByOwner, WatchmanSettledByOwner:
		return true
	}
	return false
}

// WatchmanOwnerMergeClause is WatchmanOwnerMergeRationale as the WHERE clause
// of a finished item (alias-free columns).
const WatchmanOwnerMergeClause = `outcome = 'merged' AND rationale IN ('` +
	WatchmanMergedBySomeoneElse + `', '` + WatchmanMergedByOwner + `', '` + WatchmanSettledByOwner + `')`

// WatchmanMergeCallPrefix leads the error of a merge item once its gh pr
// merge was called: "<prefix>#<n> at <RFC3339>" (the PR and the call time).
// The mark stays on the item in every state after.
const WatchmanMergeCallPrefix = "gh pr merge called "

// WatchmanMergedPRNumbers are the PRs of workbench folder folderID that
// Watchman's merge step merged or called the merge on: every merge item
// carrying the merge-call mark, whatever its state, and every one finished
// merged with a "PR #<n> into <base>" choice that is not the owner's
// (WatchmanOwnerMergeRationale); and every one the agent merged by Watchman's
// pass (AllowGuardMergeTx). The git learning source leaves them out (WATCHMAN-03).
func (db *DB) WatchmanMergedPRNumbers(ctx context.Context, workbenchID, folderID int64) (map[int64]bool, error) {
	home, err := db.homeFolderOrZero(ctx, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading the home folder of workbench %d: %w", workbenchID, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT wi.choice, wi.error, wi.outcome, wi.rationale,
			CASE WHEN wi.kind = 'guard' AND json_valid(wi.merge_pr) THEN COALESCE(json_extract(wi.merge_pr, '$.number'), 0) ELSE 0 END
		FROM watchman_items wi
		WHERE (wi.kind = 'merge' OR (wi.kind = 'guard' AND wi.merge_pr != '' AND wi.pass_by = '`+GuardByWatchman+`' AND wi.pass_used_at IS NOT NULL))
		  AND wi.workbench_id = :wb AND `+watchmanMergeFolderSQL+` = :folder`,
		sql.Named("wb", workbenchID), sql.Named("home", home), sql.Named("folder", folderID))
	if err != nil {
		return nil, fmt.Errorf("reading Watchman's merges on workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var choice, errText, outcome, rationale string
		var n int64
		if err := rows.Scan(&choice, &errText, &outcome, &rationale, &n); err != nil {
			return nil, err
		}
		if n > 0 {
			out[n] = true
			continue
		}
		if strings.HasPrefix(errText, WatchmanMergeCallPrefix) {
			if _, err := fmt.Sscanf(strings.TrimPrefix(errText, WatchmanMergeCallPrefix), "#%d", &n); err == nil && n > 0 {
				out[n] = true
			}
		}
		if outcome == "merged" && !WatchmanOwnerMergeRationale(rationale) {
			if _, err := fmt.Sscanf(choice, "PR #%d into", &n); err == nil && n > 0 {
				out[n] = true
			}
		}
	}
	return out, rows.Err()
}

// WatchmanLatestRound is the session's newest review round in any state (an
// open one the owner started included); nil when it has none.
func (db *DB) WatchmanLatestRound(projectID, sessionID int64) (*ReviewRound, error) {
	return db.oneReviewRound(`SELECT `+reviewRoundCols+` FROM review_rounds
		WHERE project_id = ? AND session_id = ? ORDER BY id DESC LIMIT 1`, projectID, sessionID)
}

func scanTargetRows(rows *sql.Rows) ([]Target, error) {
	defer rows.Close()
	var out []Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning a target: %w", err)
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// WatchmanLeafStartCursor is the last target_status_history id the leaf-start
// check of workbenchID has seen; 0 when it has none, so a restart resumes
// where it stopped.
func (db *DB) WatchmanLeafStartCursor(workbenchID int64) (int64, error) {
	c, err := db.WatchmanCursor(workbenchID, watchmanLeafStartSource)
	if err != nil || c == "" {
		return 0, err
	}
	n, err := strconv.ParseInt(c, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parsing the watchman leaf-start cursor %q of workbench %d: %w", c, workbenchID, err)
	}
	return n, nil
}

// SetWatchmanLeafStartCursor saves the leaf-start cursor of workbenchID.
func (db *DB) SetWatchmanLeafStartCursor(workbenchID, historyID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("saving the watchman leaf-start cursor: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := db.SetWatchmanCursor(tx, workbenchID, watchmanLeafStartSource, strconv.FormatInt(historyID, 10)); err != nil {
		return err
	}
	return tx.Commit()
}

// LeafStart is a leaf that moved to in_progress under an armed target.
type LeafStart struct {
	HistoryID, LeafID, ArmedTargetID, WorkbenchID int64
}

// WatchmanLeafStarts lists the moves to in_progress with a history id above
// afterHistoryID whose target is a leaf under an armed target, oldest first.
// Under several armed targets the one armed first (armed_at, then target id)
// is ArmedTargetID, the choice WatchmanSessionsUnderArmedTargets and
// WatchmanSessionInstructions make.
func (db *DB) WatchmanLeafStarts(afterHistoryID int64) ([]LeafStart, error) {
	rows, err := db.Query(`WITH RECURSIVE sub(armed, id) AS (
			SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT sub.armed, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		)
		SELECT h.id, t.id, sub.armed, t.project_id
		FROM target_status_history h
		JOIN targets t ON t.id = h.target_id
		JOIN sub ON sub.id = t.id
		JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.armed
		WHERE h.to_status = 'in_progress' AND h.id > ? AND t.project_id IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed')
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
			continue // a later armed ancestor of the same move
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// MaxTargetStatusHistoryID is the newest target_status_history id; 0 when
// there is none.
func (db *DB) MaxTargetStatusHistoryID() (int64, error) {
	var n int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM target_status_history`).Scan(&n); err != nil {
		return 0, fmt.Errorf("reading the newest status history id: %w", err)
	}
	return n, nil
}
