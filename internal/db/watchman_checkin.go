package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Watchman check-in (#3048, spec 2026-12-14-watchman-checkin-design.md §1–§2):
// the schedule of a goal's periodic report in its chat. The daemon claims a
// due slot, runs one turn for it and ends it with Finish, Defer, Fail or
// Drop. Every write after the claim is fenced by the claim itself (its slot
// and the lease end it wrote), so a run that outlived its lease changes
// nothing once another claimer took the slot again.

// The check-in's timings.
const (
	// WatchmanCheckinLease is how long a claimed slot is the claimer's; a run
	// lost with its daemon fires again with the same slot after it.
	WatchmanCheckinLease = 15 * time.Minute
	// watchmanFirstCheckin is the wait for the first check-in after a new
	// hand-over, when the interval is not shorter still.
	watchmanFirstCheckin = 5 * time.Minute
	// WatchmanCheckinBusyBackoff is the wait after an owner turn held the
	// goal chat; the failure is not counted.
	WatchmanCheckinBusyBackoff = 5 * time.Minute
	// WatchmanCheckinMaxFailures is the failed runs after which a slot is
	// skipped.
	WatchmanCheckinMaxFailures = 3
)

// ErrWatchmanCheckinLeaseLost is SetWatchmanCheckinAskTx's answer when the
// claim no longer holds its slot: the caller rolls its transaction back, and
// the run that took the slot over files the ask.
var ErrWatchmanCheckinLeaseLost = errors.New("the check-in's lease was lost to another run")

// ErrWatchmanCheckinGone is CheckWatchmanCheckinHoldTx's answer when the goal
// is reached, taken back or handed over again since the claim.
var ErrWatchmanCheckinGone = errors.New("the check-in's goal was reached or handed over again")

// watchmanCheckinSessionsKey is checkin_armed_at of a goal armed only through
// rows below its target (its sessions, or a task armed on its own): those
// come and go in a running tree, so they never start a new armed period.
// The column holds it with the hand-over's time (watchmanCheckinSessionsStamp),
// alone only in a row written before it had one, until the next claim pass.
const watchmanCheckinSessionsKey = "sessions"

// WatchmanCheckinClaim is one slot the claimer now runs; every write that
// ends it takes the claim back as its fence.
type WatchmanCheckinClaim struct {
	TargetID, WorkbenchID int64
	Slot                  time.Time     // the due time the slot is for; its id
	Lease                 time.Time     // the lease end this claim wrote; its token
	Interval              time.Duration // the project's checkin_every at the claim
	Failures              int           // failed runs of this slot so far
}

// watchmanCheckinIntervals are checkin_every's values other than off.
var watchmanCheckinIntervals = map[string]time.Duration{
	"6h": 6 * time.Hour, "4h": 4 * time.Hour, "3h": 3 * time.Hour, "2h": 2 * time.Hour, "1h": time.Hour,
	"30m": 30 * time.Minute, "15m": 15 * time.Minute,
}

// WatchmanCheckinInterval is the interval a checkin_every value stands for;
// false for off (and for a value that is not listed).
func WatchmanCheckinInterval(value string) (time.Duration, bool) {
	d, ok := watchmanCheckinIntervals[value]
	return d, ok
}

// watchmanCheckinIntervalOf is workbenchID's checkin_every through q; 0
// while it is off.
func watchmanCheckinIntervalOf(q Querier, workbenchID int64) (time.Duration, error) {
	s, err := WatchmanEffectiveSettings(q, workbenchID)
	if err != nil {
		return 0, err
	}
	d, _ := WatchmanCheckinInterval(s.Values["checkin_every"].Value)
	return d, nil
}

// watchmanCheckinEvery is the interval a stored checkin_every value ("" = no
// row, the default) stands for; 0 for off.
func watchmanCheckinEvery(stored string) time.Duration {
	if stored == "" {
		stored = watchmanProjectSettingDefault["checkin_every"]
	}
	d, _ := WatchmanCheckinInterval(effectiveWatchmanValue("checkin_every", stored))
	return d
}

// retimeWatchmanCheckins moves the pending check-ins of workbenchID's goals
// when checkin_every changes from the stored value `from` to `to` (#3048 codex 6):
// due = due − old interval + new one, inside the setting's own transaction.
// Only a waiting due time moves: a slot in flight (its lease, a busy or a
// failure back-off; all keep checkin_slot) is left alone, and so is a pending
// first report: no report finished since the hand-over
// (watchmanCheckinReported) and due within watchmanFirstCheckin of now. A due
// time further off came from the interval (switched on after the hand-over, or
// a skipped slot) and moves. off on either side
// changes nothing: while off the due time stays and the claim skips it, and
// switched back on it fires (from before off, it is already past).
func retimeWatchmanCheckins(ctx context.Context, q Querier, workbenchID int64, from, to string, changedAt time.Time) error {
	old, now := watchmanCheckinEvery(from), watchmanCheckinEvery(to)
	if old == 0 || now == 0 || old == now {
		return nil
	}
	all, err := pendingWatchmanCheckins(ctx, q, workbenchID)
	if err != nil {
		return fmt.Errorf("reading the check-ins of workbench %d: %w", workbenchID, err)
	}
	for _, p := range all {
		reported, err := watchmanCheckinReported(ctx, q, p)
		if err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339, p.due)
		if err != nil {
			return fmt.Errorf("reading the check-in due time %q of goal %d: %w", p.due, p.goal, err)
		}
		if !reported && !at.After(changedAt.Add(watchmanFirstCheckin)) {
			continue
		}
		if _, err := q.ExecContext(ctx, `UPDATE watchman_goals SET checkin_due_at = ? WHERE target_id = ? AND checkin_due_at = ? AND checkin_slot IS NULL`,
			wmTime(at.Add(now-old)), p.goal, p.due); err != nil {
			return fmt.Errorf("retiming the check-in of goal %d: %w", p.goal, err)
		}
	}
	return nil
}

type pendingWatchmanCheckin struct {
	goal            int64
	due             string
	reportAt, armed sql.NullString
}

// watchmanCheckinReported reports whether a report of p's goal has finished
// since its hand-over: checkin_at is later than the arming time, taken from
// checkin_armed_at or, for a goal armed only through rows below its target,
// from the earliest of those rows.
func watchmanCheckinReported(ctx context.Context, q Querier, p pendingWatchmanCheckin) (bool, error) {
	if !p.reportAt.Valid {
		return false, nil
	}
	at, err := time.Parse(time.RFC3339, p.reportAt.String)
	if err != nil {
		return false, fmt.Errorf("reading the last check-in %q of goal %d: %w", p.reportAt.String, p.goal, err)
	}
	if since, err := time.Parse(time.RFC3339Nano, p.armed.String); err == nil {
		return at.After(since), nil
	}
	rows, err := WatchmanGoalArming(ctx, q, p.goal)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if at.After(r.ArmedAt) {
			return true, nil
		}
	}
	return false, nil
}

// pendingWatchmanCheckins reads the waiting due times retimeWatchmanCheckins
// moves; all rows are read before any update runs on the same transaction.
func pendingWatchmanCheckins(ctx context.Context, q Querier, workbenchID int64) ([]pendingWatchmanCheckin, error) {
	rows, err := q.QueryContext(ctx, `SELECT g.target_id, g.checkin_due_at, g.checkin_at, g.checkin_armed_at
		FROM watchman_goals g JOIN targets t ON t.id = g.target_id
		WHERE t.project_id = ? AND g.checkin_due_at IS NOT NULL AND g.checkin_slot IS NULL AND g.checkin_failures = 0`, workbenchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []pendingWatchmanCheckin
	for rows.Next() {
		var p pendingWatchmanCheckin
		if err := rows.Scan(&p.goal, &p.due, &p.reportAt, &p.armed); err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	return all, rows.Err()
}

// watchmanCheckinArmKey is the handover the goal of targetID is armed under
// (Review Focus 1): the armed_at of its own target row, else of the nearest
// armed target above it; watchmanCheckinSessionsKey when only rows below arm
// it (WatchmanGoalArming); armed false when nothing does (WatchmanGoalArmed).
func watchmanCheckinArmKey(ctx context.Context, q Querier, targetID int64) (key string, armed bool, err error) {
	since, err := WatchmanArmedAncestorSince(ctx, q, targetID)
	if err != nil {
		return "", false, err
	}
	if !since.IsZero() {
		return wmArmTime(since), true, nil
	}
	rows, err := WatchmanGoalArming(ctx, q, targetID)
	if err != nil || len(rows) == 0 {
		return "", false, err
	}
	return watchmanCheckinSessionsKey, true, nil
}

// watchmanCheckinSessionsStamp is checkin_armed_at of a goal handed over at
// `at` through rows below it alone. The claim pass is its only writer, and
// writes it once per hand-over, in its write transaction: a take back or a
// hand-over is wholly before it or after it, and the next pass sees that one.
func watchmanCheckinSessionsStamp(at time.Time) string {
	return watchmanCheckinSessionsKey + ":" + wmArmTime(at)
}

// watchmanCheckinUntimed reports whether stored (checkin_armed_at) is a
// sessions key with no time that can be read.
func watchmanCheckinUntimed(stored string) bool {
	if stored == watchmanCheckinSessionsKey {
		return true
	}
	stamp, ok := strings.CutPrefix(stored, watchmanCheckinSessionsKey+":")
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, stamp)
	return err != nil
}

// watchmanCheckinArmedUnder reports whether stored (checkin_armed_at) is the
// hand-over of key (watchmanCheckinArmKey). The time of a sessions stamp does
// not count: rows below come and go within one hand-over.
func watchmanCheckinArmedUnder(stored sql.NullString, key string) bool {
	if key == watchmanCheckinSessionsKey && strings.HasPrefix(stored.String, watchmanCheckinSessionsKey+":") {
		return true
	}
	return stored.Valid && stored.String == key
}

// watchmanGoalFirstArming is the earliest arming of WatchmanGoalArming's rows
// for targetID; zero when there is none.
func watchmanGoalFirstArming(ctx context.Context, q Querier, targetID int64) (first time.Time, err error) {
	rows, err := WatchmanGoalArming(ctx, q, targetID)
	if err != nil {
		return time.Time{}, err
	}
	for _, a := range rows {
		if first.IsZero() || a.ArmedAt.Before(first) {
			first = a.ArmedAt.UTC()
		}
	}
	return first, nil
}

// watchmanCheckinRow is a goal's check-in state as the claim reads it.
type watchmanCheckinRow struct {
	targetID, workbenchID int64
	due, slot, armedAt    sql.NullString
	failures              int
	reached, askAnswered  bool
	startPending          bool // its start turn is still ahead
}

// clear reports whether the row holds no schedule to drop.
func (g watchmanCheckinRow) clear() bool {
	return !g.due.Valid && !g.slot.Valid && !g.armedAt.Valid && g.failures == 0
}

// watchmanCheckinCandidatesWhere picks the workbench goals the claim looks
// at: the unreached ones, and the reached ones whose schedule is not yet
// cleared. A personal goal (no workbench) has no checkin_every.
const watchmanCheckinCandidatesWhere = `t.project_id IS NOT NULL AND (g.reached_at IS NULL OR g.checkin_armed_at IS NOT NULL
	OR g.checkin_due_at IS NOT NULL OR g.checkin_slot IS NOT NULL OR g.checkin_failures != 0)`

// ClaimWatchmanCheckins takes, in one write transaction, every due slot of
// a goal that is armed, not reached and whose project's checkin_every is not
// off. The intervals are read before it. On the way it keeps each goal's
// schedule:
//   - reached or not armed: checkin_armed_at is cleared, and so is the due
//     time unless a run still holds its lease (that run ends with Drop); a
//     row already clear is not written;
//   - armed under another handover than checkin_armed_at (a new hand-over,
//     even one taken back and given again between two passes): due =
//     now + interval, failures 0, the old slot dropped, the ask id kept only
//     while that ask is open — unless a run still holds its lease, which ends
//     first. For a goal armed only through rows below, the hand-over's time is
//     stamped here and stays while such rows come and go; a take back and a
//     hand-over through them between two passes are not seen;
//   - no due time yet (handed over while off, and reports are on now): due =
//     now + 5 min while the start turn is ahead (a shorter interval wins), else
//     now + interval, nothing claimed;
//   - the last check-in's ask answered and no slot in flight: due = now,
//     the ask id cleared (one early check-in).
//
// A goal is claimed when its due time is past: the slot is the one in flight
// (a lease ran out) or the due time, and the due time becomes the lease's end.
// The compare on the due time read lets one claimer only take a slot.
func (db *DB) ClaimWatchmanCheckins(ctx context.Context, now time.Time) ([]WatchmanCheckinClaim, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("claiming watchman check-ins: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Read inside the write transaction, which serialises with a setting save.
	intervals, err := watchmanCheckinIntervalsOf(ctx, tx)
	if err != nil {
		return nil, err
	}
	goals, err := watchmanCheckinCandidates(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []WatchmanCheckinClaim
	for _, g := range goals {
		c, err := claimWatchmanCheckin(ctx, tx, g, intervals, now)
		if err != nil {
			return nil, err
		}
		if c != nil {
			out = append(out, *c)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("claiming watchman check-ins: %w", err)
	}
	return out, nil
}

// watchmanCheckinIntervalsOf is checkin_every of every workbench with a
// candidate goal (0 while off), read in one query: a project's stored row
// wins, else the default, as WatchmanEffectiveSettings resolves it.
func watchmanCheckinIntervalsOf(ctx context.Context, q Querier) (map[int64]time.Duration, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT t.project_id, s.value
		FROM watchman_goals g JOIN targets t ON t.id = g.target_id
		LEFT JOIN watchman_project_settings s ON s.workbench_id = t.project_id AND s.key = 'checkin_every'
		WHERE `+watchmanCheckinCandidatesWhere)
	if err != nil {
		return nil, fmt.Errorf("reading the check-in intervals: %w", err)
	}
	defer rows.Close()
	out := map[int64]time.Duration{}
	for rows.Next() {
		var wb int64
		var stored sql.NullString
		if err := rows.Scan(&wb, &stored); err != nil {
			return nil, fmt.Errorf("reading the check-in intervals: %w", err)
		}
		if stored.Valid { // a stored row, "" too, reads as WatchmanEffectiveSettings reads it
			out[wb], _ = WatchmanCheckinInterval(effectiveWatchmanValue("checkin_every", stored.String))
		} else {
			out[wb] = watchmanCheckinEvery("")
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the check-in intervals: %w", err)
	}
	return out, nil
}

// watchmanCheckinCandidates reads the candidate goals, the longest due first.
func watchmanCheckinCandidates(ctx context.Context, q Querier) ([]watchmanCheckinRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT g.target_id, t.project_id, g.checkin_due_at, g.checkin_slot, g.checkin_armed_at, g.checkin_failures,
			g.reached_at IS NOT NULL, g.start_done_at = '',
			EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = g.checkin_ask_id AND a.status IN ('answered', 'delivered')
				AND a.answered_at != '' AND (g.checkin_at IS NULL OR julianday(a.answered_at) > julianday(g.checkin_at)))
		FROM watchman_goals g JOIN targets t ON t.id = g.target_id
		WHERE `+watchmanCheckinCandidatesWhere+` ORDER BY g.checkin_due_at IS NULL, g.checkin_due_at, g.target_id`)
	if err != nil {
		return nil, fmt.Errorf("reading the goals to check in on: %w", err)
	}
	defer rows.Close()
	var out []watchmanCheckinRow
	for rows.Next() {
		var g watchmanCheckinRow
		if err := rows.Scan(&g.targetID, &g.workbenchID, &g.due, &g.slot, &g.armedAt, &g.failures, &g.reached, &g.startPending, &g.askAnswered); err != nil {
			return nil, fmt.Errorf("reading the goals to check in on: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the goals to check in on: %w", err)
	}
	return out, nil
}

// claimWatchmanCheckin keeps one goal's schedule and claims its slot when
// due; nil when nothing is claimed.
func claimWatchmanCheckin(ctx context.Context, tx *sql.Tx, g watchmanCheckinRow, intervals map[int64]time.Duration, now time.Time) (*WatchmanCheckinClaim, error) {
	key, armed := "", false
	if !g.reached {
		var err error
		if key, armed, err = watchmanCheckinArmKey(ctx, tx, g.targetID); err != nil {
			return nil, err
		}
	}
	// A run holds its lease while its slot is in flight and the due time
	// (the lease's end or the busy back-off) is still ahead.
	leased := g.slot.Valid && g.due.Valid && g.due.String > wmTime(now)
	// set runs one schedule write; query ends with `WHERE target_id = ?`.
	set := func(query string, args ...any) error {
		args = append(args, g.targetID)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("scheduling the check-in of goal %d: %w", g.targetID, err)
		}
		return nil
	}
	if !armed {
		switch {
		case leased && g.armedAt.Valid:
			return nil, set(`UPDATE watchman_goals SET checkin_armed_at = NULL WHERE target_id = ?`)
		case leased || g.clear():
			return nil, nil
		}
		return nil, set(`UPDATE watchman_goals SET checkin_armed_at = NULL, checkin_due_at = NULL, checkin_slot = NULL,
			checkin_failures = 0 WHERE target_id = ?`)
	}
	interval, known := intervals[g.workbenchID]
	if !known {
		return nil, nil // the goal came after the intervals were read: the next pass
	}
	if g.armedAt.Valid && key == watchmanCheckinSessionsKey && watchmanCheckinUntimed(g.armedAt.String) {
		// Written before the key had a time, or with one that cannot be read:
		// the hand-over goes on, with the time as well as it is still known.
		at, err := WatchmanCheckinHandover(ctx, tx, g.targetID)
		if err != nil {
			return nil, err
		}
		if err := set(`UPDATE watchman_goals SET checkin_armed_at = ? WHERE target_id = ?`, watchmanCheckinSessionsStamp(at)); err != nil {
			return nil, err
		}
	}
	if !watchmanCheckinArmedUnder(g.armedAt, key) {
		if leased {
			return nil, nil
		}
		if key == watchmanCheckinSessionsKey {
			at, err := watchmanGoalFirstArming(ctx, tx, g.targetID)
			if err != nil {
				return nil, err
			}
			key = watchmanCheckinSessionsStamp(at)
		}
		g.due = sql.NullString{}
		if interval > 0 {
			g.due = sql.NullString{String: wmTime(now.Add(min(watchmanFirstCheckin, interval))), Valid: true}
		}
		// The ask id stays only while that ask is open: an answer given
		// before the new hand-over must not bring its first check-in forward.
		// The digest goes: a new hand-over's first report always comes.
		return nil, set(`UPDATE watchman_goals SET checkin_armed_at = ?, checkin_due_at = ?, checkin_slot = NULL, checkin_failures = 0, checkin_digest = '',
			checkin_ask_id = CASE WHEN EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = checkin_ask_id AND a.status = 'open')
				THEN checkin_ask_id END
			WHERE target_id = ?`, key, g.due)
	}
	if interval == 0 {
		return nil, nil
	}
	if !g.due.Valid {
		wait := interval
		if g.startPending {
			wait = min(watchmanFirstCheckin, interval)
		}
		return nil, set(`UPDATE watchman_goals SET checkin_due_at = ? WHERE target_id = ?`, wmTime(now.Add(wait)))
	}
	if !g.slot.Valid && g.askAnswered {
		g.due.String = wmTime(now)
		if err := set(`UPDATE watchman_goals SET checkin_due_at = ?, checkin_ask_id = NULL WHERE target_id = ?`, g.due.String); err != nil {
			return nil, err
		}
	}
	if g.due.String > wmTime(now) {
		return nil, nil
	}
	lease := now.Add(WatchmanCheckinLease)
	res, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET checkin_slot = COALESCE(checkin_slot, checkin_due_at), checkin_due_at = ?
		WHERE target_id = ? AND checkin_due_at = ?`, wmTime(lease), g.targetID, g.due.String)
	if err != nil {
		return nil, fmt.Errorf("claiming the check-in of goal %d: %w", g.targetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("claiming the check-in of goal %d: %w", g.targetID, err)
	}
	if n != 1 {
		return nil, nil
	}
	slot := g.due.String
	if g.slot.Valid {
		slot = g.slot.String
	}
	at, err := time.Parse(time.RFC3339, slot)
	if err != nil {
		return nil, fmt.Errorf("reading the check-in slot %q of goal %d: %w", slot, g.targetID, err)
	}
	return &WatchmanCheckinClaim{TargetID: g.targetID, WorkbenchID: g.workbenchID, Slot: at,
		Lease: lease.Truncate(time.Second), Interval: interval, Failures: g.failures}, nil
}

// endWatchmanCheckin runs one write of the claim's end, fenced by it; query
// ends with `WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`.
func (db *DB) endWatchmanCheckin(ctx context.Context, query string, c WatchmanCheckinClaim, args ...any) error {
	args = append(args, c.TargetID, wmTime(c.Slot), wmTime(c.Lease))
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("ending the check-in of goal %d: %w", c.TargetID, err)
	}
	return nil
}

// WatchmanCheckinDigest is the digest of what goal targetID's last check-in
// read; "" = none stored yet, sql.ErrNoRows = no such goal.
func (db *DB) WatchmanCheckinDigest(ctx context.Context, targetID int64) (string, error) {
	var digest string
	if err := db.QueryRowContext(ctx, `SELECT checkin_digest FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&digest); err != nil {
		return "", fmt.Errorf("reading the check-in digest of goal %d: %w", targetID, err)
	}
	return digest, nil
}

// SetWatchmanCheckinDigest stores the digest of claim c's slot, while c still
// holds it: call it before the write that ends the claim, with "" for a report
// whose digest is not known. The other writers of checkin_digest are
// FinishWatchmanCheckinDigestLost and FailWatchmanCheckin (the skip after the
// last failure), which clear it under the same claim, and the claim pass,
// which clears it for a new hand-over and leaves a goal alone while a lease
// runs. So two writers are two runs of one slot: the one that holds the lease
// wins, and a run that lost it changes nothing (no error, as with the claim's
// other writes).
func (db *DB) SetWatchmanCheckinDigest(ctx context.Context, c WatchmanCheckinClaim, digest string) error {
	return db.endWatchmanCheckin(ctx, `UPDATE watchman_goals SET checkin_digest = ?
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`, c, digest)
}

// WatchmanCheckinPRSeen is the last PR line read of each armed session of goal
// targetID that had a PR, and the stored text itself, which
// SetWatchmanCheckinPRSeen takes back. A text that does not parse is an empty
// map: the lines are only a memory, and the next write replaces it.
func (db *DB) WatchmanCheckinPRSeen(ctx context.Context, targetID int64) (seen map[int64]string, stored string, err error) {
	if err := db.QueryRowContext(ctx, `SELECT checkin_pr_seen FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&stored); err != nil {
		return nil, "", fmt.Errorf("reading the PR lines of goal %d: %w", targetID, err)
	}
	if stored == "" || json.Unmarshal([]byte(stored), &seen) != nil || seen == nil {
		seen = map[int64]string{}
	}
	return seen, stored, nil
}

// SetWatchmanCheckinPRSeen replaces the PR lines read as stored with seen. The
// digest of a goal's slot is the only writer of checkin_pr_seen. It holds no
// lease here (the lines are a reading, not the slot's result), so a run that
// outlived its lease can meet the one that took the slot over: the first to
// write wins, and the other's reading is dropped without an error. The next
// digest reads the PRs again, so the worst of it is one turn too many.
func (db *DB) SetWatchmanCheckinPRSeen(ctx context.Context, targetID int64, stored string, seen map[int64]string) error {
	next := ""
	if len(seen) > 0 {
		raw, err := json.Marshal(seen)
		if err != nil {
			return fmt.Errorf("storing the PR lines of goal %d: %w", targetID, err)
		}
		next = string(raw)
	}
	if next == stored {
		return nil
	}
	if _, err := db.ExecContext(ctx, `UPDATE watchman_goals SET checkin_pr_seen = ? WHERE target_id = ? AND checkin_pr_seen = ?`,
		next, targetID, stored); err != nil {
		return fmt.Errorf("storing the PR lines of goal %d: %w", targetID, err)
	}
	return nil
}

// endWatchmanCheckinDue is endWatchmanCheckin for a write that sets the next
// due time: the interval is read in the same write transaction as the write,
// so a setting saved while the slot ran (its retime skips the slot) is not
// missed. args gets the due time and returns the query's leading arguments.
func (db *DB) endWatchmanCheckinDue(ctx context.Context, query string, c WatchmanCheckinClaim, from time.Time, args func(due string) []any) error {
	return db.endWatchmanCheckinNext(ctx, query, c, from.Add, args)
}

// endWatchmanCheckinNext is endWatchmanCheckinDue with the due time next makes
// of the interval.
func (db *DB) endWatchmanCheckinNext(ctx context.Context, query string, c WatchmanCheckinClaim,
	next func(interval time.Duration) time.Time, args func(due string) []any) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ending the check-in of goal %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	due, err := watchmanCheckinNextDue(tx, c, next)
	if err != nil {
		return err
	}
	a := append(args(due), c.TargetID, wmTime(c.Slot), wmTime(c.Lease))
	if _, err := tx.ExecContext(ctx, query, a...); err != nil {
		return fmt.Errorf("ending the check-in of goal %d: %w", c.TargetID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("ending the check-in of goal %d: %w", c.TargetID, err)
	}
	return nil
}

// watchmanCheckinNextDue is the due time next makes of the project's interval
// at this moment (next is mostly from.Add); while checkin_every is off, of the
// claim's interval, so the setting switched back on fires a due time already
// past on the next pass, and when the claim's workbench is gone (merged away
// while the slot ran).
func watchmanCheckinNextDue(q Querier, c WatchmanCheckinClaim, next func(interval time.Duration) time.Time) (string, error) {
	interval, err := watchmanCheckinIntervalOf(q, c.WorkbenchID)
	if err != nil && !errors.Is(err, ErrWorkbenchNotFound) {
		return "", err
	}
	if interval == 0 { // off, or the workbench was merged away mid-flight
		interval = c.Interval
	}
	return wmTime(next(interval)), nil
}

// FinishWatchmanCheckin ends claim c with its reply replyID landed at
// replyAt: the next check-in is due an interval after the reply (see
// watchmanCheckinNextDue), and checkin_at, where the next digest starts
// (WatchmanCheckinSince), is digestAt, no later than when this turn read its
// digest, so a change made while the model wrote is in the next report. A
// claim that lost its slot changes nothing. checkin_digest stays what
// SetWatchmanCheckinDigest made it.
func (db *DB) FinishWatchmanCheckin(ctx context.Context, c WatchmanCheckinClaim, replyAt, digestAt time.Time, replyID int64) error {
	return db.finishWatchmanCheckin(ctx, c, replyAt, digestAt, replyID, false)
}

// FinishWatchmanCheckinDigestLost is FinishWatchmanCheckin for a report whose
// SetWatchmanCheckinDigest failed: the digest still stored is an older
// report's, and is cleared in the same write, so the next slot runs.
func (db *DB) FinishWatchmanCheckinDigestLost(ctx context.Context, c WatchmanCheckinClaim, replyAt, digestAt time.Time, replyID int64) error {
	return db.finishWatchmanCheckin(ctx, c, replyAt, digestAt, replyID, true)
}

func (db *DB) finishWatchmanCheckin(ctx context.Context, c WatchmanCheckinClaim, replyAt, digestAt time.Time, replyID int64, digestLost bool) error {
	return db.endWatchmanCheckinDue(ctx, `UPDATE watchman_goals SET checkin_at = ?, checkin_due_at = ?, checkin_slot = NULL,
		checkin_failures = 0, checkin_reply_id = ?, checkin_digest = CASE WHEN ? THEN '' ELSE checkin_digest END
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`,
		c, replyAt, func(due string) []any { return []any{wmTime(digestAt), due, replyID, digestLost} })
}

// DropWatchmanCheckin ends claim c without a report: the goal was reached or
// taken back while it was in flight. The due time stays; the claim skips the
// goal while it is reached or not armed.
func (db *DB) DropWatchmanCheckin(ctx context.Context, c WatchmanCheckinClaim) error {
	return db.endWatchmanCheckin(ctx, `UPDATE watchman_goals SET checkin_slot = NULL, checkin_failures = 0
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`, c)
}

// SkipWatchmanCheckin ends claim c without a report or a failure: the slot
// went stale (the owner chatted past its failed run, so its trigger would
// sit off the chat's leaf). The next check-in is due an interval after now
// (see watchmanCheckinNextDue). A claim that lost its slot changes nothing.
func (db *DB) SkipWatchmanCheckin(ctx context.Context, c WatchmanCheckinClaim, now time.Time) error {
	return db.endWatchmanCheckinDue(ctx, `UPDATE watchman_goals SET checkin_due_at = ?, checkin_slot = NULL, checkin_failures = 0
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`, c, now, func(due string) []any { return []any{due} })
}

// SkipWatchmanCheckinQuiet ends claim c without a turn: nothing changed since
// the last report. It only schedules the next slot, an interval (see
// watchmanCheckinNextDue) after this one, so the passes' delays do not add up,
// or after now when that is already past (the Mac slept). checkin_at and
// checkin_digest stay, so the next report covers this time too. A claim that
// lost its slot, also since the runner checked it, changes nothing and is no
// error: the new holder's run decides.
func (db *DB) SkipWatchmanCheckinQuiet(ctx context.Context, c WatchmanCheckinClaim, now time.Time) error {
	return db.endWatchmanCheckinNext(ctx, `UPDATE watchman_goals SET checkin_due_at = ?, checkin_slot = NULL, checkin_failures = 0
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`, c, func(interval time.Duration) time.Time {
		if next := c.Slot.Add(interval); next.After(now) {
			return next
		}
		return now.Add(interval)
	}, func(due string) []any { return []any{due} })
}

// CheckWatchmanCheckinHoldTx reports, inside a write transaction, whether
// claim c still holds its slot for the goal it claimed:
// ErrWatchmanCheckinLeaseLost when another claim took the slot,
// ErrWatchmanCheckinGone when the goal is gone, reached, taken back or
// handed over again since the claim (a claim holds while checkin_armed_at,
// which the claim matched to the goal's hand-over, still matches it; the
// claim pass leaves it alone while a lease runs).
func CheckWatchmanCheckinHoldTx(ctx context.Context, tx *sql.Tx, c WatchmanCheckinClaim) error {
	var reached bool
	var armedAt sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT reached_at IS NOT NULL, checkin_armed_at FROM watchman_goals
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`, c.TargetID, wmTime(c.Slot), wmTime(c.Lease)).Scan(&reached, &armedAt)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = ?)`, c.TargetID).Scan(&exists); err != nil {
			return fmt.Errorf("reading the check-in of goal %d: %w", c.TargetID, err)
		}
		if !exists {
			return ErrWatchmanCheckinGone
		}
		return ErrWatchmanCheckinLeaseLost
	}
	if err != nil {
		return fmt.Errorf("reading the check-in of goal %d: %w", c.TargetID, err)
	}
	if reached {
		return ErrWatchmanCheckinGone
	}
	key, armed, err := watchmanCheckinArmKey(ctx, tx, c.TargetID)
	if err != nil {
		return err
	}
	if !armed || !watchmanCheckinArmedUnder(armedAt, key) {
		return ErrWatchmanCheckinGone
	}
	return nil
}

// DeferWatchmanCheckin puts claim c's slot off by WatchmanCheckinBusyBackoff:
// an owner turn held the goal chat. The slot stays and the failure is not
// counted; the claim ends here.
func (db *DB) DeferWatchmanCheckin(ctx context.Context, c WatchmanCheckinClaim, now time.Time) error {
	return db.endWatchmanCheckin(ctx, `UPDATE watchman_goals SET checkin_due_at = ?
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`, c, wmTime(now.Add(WatchmanCheckinBusyBackoff)))
}

// FailWatchmanCheckin counts a failed run of claim c; the lease stays, so the
// slot fires again when it ends. The WatchmanCheckinMaxFailures-th failure
// skips the slot (skipped true): the next one is due an interval after now
// (see watchmanCheckinNextDue), the count back at 0, and the stored digest is
// cleared: the skipped slot reported nothing, so the next one is never quiet.
// A claim that lost its slot changes nothing.
func (db *DB) FailWatchmanCheckin(ctx context.Context, c WatchmanCheckinClaim, now time.Time) (skipped bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failing the check-in of goal %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	due, err := watchmanCheckinNextDue(tx, c, now.Add)
	if err != nil {
		return false, err
	}
	var failures int
	err = tx.QueryRowContext(ctx, `UPDATE watchman_goals SET checkin_failures = checkin_failures + 1
		WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ? RETURNING checkin_failures`,
		c.TargetID, wmTime(c.Slot), wmTime(c.Lease)).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failing the check-in of goal %d: %w", c.TargetID, err)
	}
	if failures >= WatchmanCheckinMaxFailures {
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET checkin_slot = NULL, checkin_failures = 0, checkin_due_at = ?,
			checkin_digest = '' WHERE target_id = ?`, due, c.TargetID); err != nil {
			return false, fmt.Errorf("skipping the check-in of goal %d: %w", c.TargetID, err)
		}
		skipped = true
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failing the check-in of goal %d: %w", c.TargetID, err)
	}
	return skipped, nil
}

// SetWatchmanCheckinAskTx records askID as the ask claim c's check-in filed;
// its answer brings the next check-in forward once. ErrWatchmanCheckinLeaseLost
// when c no longer holds its slot: the caller rolls the ask back.
func SetWatchmanCheckinAskTx(tx *sql.Tx, c WatchmanCheckinClaim, askID int64) error {
	res, err := tx.Exec(`UPDATE watchman_goals SET checkin_ask_id = ? WHERE target_id = ? AND checkin_slot = ? AND checkin_due_at = ?`,
		askID, c.TargetID, wmTime(c.Slot), wmTime(c.Lease))
	if err != nil {
		return fmt.Errorf("recording the check-in ask of goal %d: %w", c.TargetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("recording the check-in ask of goal %d: %w", c.TargetID, err)
	}
	if n != 1 {
		return ErrWatchmanCheckinLeaseLost
	}
	return nil
}

// WatchmanCheckinSince is where the digest of goalID's check-in for slot
// starts (#3048 §4): the later of the last report (checkin_at) and the
// goal's hand-over. The hand-over is checkin_armed_at when it is a time (it
// holds the arm key: a time, or watchmanCheckinSessionsKey alone or with a
// stamp, which this does not read as a time), else the armed ancestor's
// arming time (WatchmanArmedAncestorSince). A report at or after
// slot is this slot's own or a later one (an owner's Retry or Regenerate of
// a report reruns its slot): it does not count, and the slot minus the
// project's checkin_every, floored at the hand-over, stands in — close to
// what the slot read, not exactly (a few old lines may come again). With
// neither a report nor a hand-over, that interval back from the slot. Never
// before the goal's target was made. A goal with no row
// answers sql.ErrNoRows.
func WatchmanCheckinSince(ctx context.Context, q Querier, goalID int64, slot time.Time) (time.Time, error) {
	var last, armed sql.NullString
	var created string
	var workbench sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT g.checkin_at, g.checkin_armed_at, t.created_at, t.project_id
		FROM watchman_goals g JOIN targets t ON t.id = g.target_id WHERE g.target_id = ?`, goalID).
		Scan(&last, &armed, &created, &workbench)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the check-in of goal %d: %w", goalID, err)
	}
	floor, err := time.Parse(time.RFC3339, created)
	if err != nil {
		return time.Time{}, fmt.Errorf("goal %d: reading its target's created_at: %w", goalID, err)
	}
	floor, slot = floor.UTC(), slot.UTC()
	var since time.Time
	// later: the slot already has its report (an owner's rerun of it): its
	// checkin_at is no since; slot minus the interval, floored at the
	// hand-over, stands in (approximate, #3048 §3).
	later := false
	if at, err := time.Parse(time.RFC3339, last.String); last.Valid && err == nil {
		if at.Before(slot) {
			since = at.UTC()
		} else {
			later = true
		}
	}
	handover, err := watchmanCheckinHandover(ctx, q, goalID, armed)
	if err != nil {
		return time.Time{}, err
	}
	if handover.After(since) {
		since = handover
	}
	if (since.IsZero() || later) && workbench.Valid {
		interval, err := watchmanCheckinIntervalOf(q, workbench.Int64)
		if err != nil {
			return time.Time{}, err
		}
		if w := slot.Add(-interval); interval > 0 && w.After(since) {
			since = w
		}
	}
	if since.Before(floor) {
		return floor, nil
	}
	return since, nil
}

// WatchmanCheckinHandover is when goalID was handed to Watchman, read through
// q: watchmanCheckinHandover, else, for a goal armed only through rows below
// it, the time the claim pass stamped (watchmanCheckinSessionsStamp), which
// stays when a session closes. A goal no pass has stamped yet starts at the
// earliest arming still left; under a key written before it had a time, or
// with one that cannot be read, no later than its last report, which came
// after the hand-over. Zero when nothing arms it.
func WatchmanCheckinHandover(ctx context.Context, q Querier, goalID int64) (time.Time, error) {
	var armed, last sql.NullString
	err := q.QueryRowContext(ctx, `SELECT checkin_armed_at, checkin_at FROM watchman_goals WHERE target_id = ?`, goalID).Scan(&armed, &last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("reading the hand-over of goal %d: %w", goalID, err)
	}
	at, err := watchmanCheckinHandover(ctx, q, goalID, armed)
	if err != nil || !at.IsZero() {
		return at, err
	}
	untimed := watchmanCheckinUntimed(armed.String)
	if stamp, ok := strings.CutPrefix(armed.String, watchmanCheckinSessionsKey+":"); ok && !untimed {
		at, err = time.Parse(time.RFC3339Nano, stamp)
		return at.UTC(), err
	}
	if at, err = watchmanGoalFirstArming(ctx, q, goalID); err != nil || at.IsZero() || !untimed {
		return at, err
	}
	if reported, err := time.Parse(time.RFC3339, last.String); err == nil && reported.Before(at) {
		at = reported.UTC()
	}
	return at, nil
}

// watchmanCheckinHandover is goalID's hand-over time: checkin_armed_at when
// it is a time, else its armed ancestor's arming time; zero when neither
// gives one.
func watchmanCheckinHandover(ctx context.Context, q Querier, goalID int64, armed sql.NullString) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339Nano, armed.String); armed.Valid && err == nil {
		return at.UTC(), nil
	}
	at, err := WatchmanArmedAncestorSince(ctx, q, goalID)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the hand-over of goal %d: %w", goalID, err)
	}
	return at.UTC(), nil
}
