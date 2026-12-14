package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Watchman check-in (#3048, spec 2026-12-14-watchman-checkin-design.md §1–§2):
// the schedule of a goal's periodic report in its chat. The daemon claims a
// due slot, runs one turn for it and ends it with Finish, Defer, Fail or
// Drop. Every write after the claim is guarded by the slot it ends, so a
// writer whose lease ran out (another claimer took the slot again) changes
// nothing.

// The check-in's timings.
const (
	// WatchmanCheckinLease is how long a claimed slot is the claimer's; a run
	// lost with its daemon fires again with the same slot after it.
	WatchmanCheckinLease = 15 * time.Minute
	// WatchmanCheckinBusyBackoff is the wait after an owner turn held the
	// goal chat; the failure is not counted.
	WatchmanCheckinBusyBackoff = 5 * time.Minute
	// WatchmanCheckinMaxFailures is the failed runs after which a slot is
	// skipped.
	WatchmanCheckinMaxFailures = 3
)

// watchmanCheckinSessionsKey is checkin_armed_at of a goal armed only through
// rows below its target (its sessions, or a task armed on its own): those
// come and go in a running tree, so they never start a new armed period.
const watchmanCheckinSessionsKey = "sessions"

// WatchmanCheckinClaim is one slot the claimer now runs.
type WatchmanCheckinClaim struct {
	TargetID, WorkbenchID int64
	Slot                  time.Time     // the due time the slot is for; its id
	Interval              time.Duration // the project's checkin_every at the claim
	Failures              int           // failed runs of this slot so far
}

// watchmanCheckinIntervals are checkin_every's values other than off.
var watchmanCheckinIntervals = map[string]time.Duration{
	"6h": 6 * time.Hour, "4h": 4 * time.Hour, "3h": 3 * time.Hour, "2h": 2 * time.Hour, "1h": time.Hour,
}

// WatchmanCheckinInterval is the interval a checkin_every value stands for;
// false for off (and for a value that is not listed).
func WatchmanCheckinInterval(value string) (time.Duration, bool) {
	d, ok := watchmanCheckinIntervals[value]
	return d, ok
}

// watchmanCheckinIntervalOf is workbenchID's checkin_every through q; false
// while it is off.
func watchmanCheckinIntervalOf(q Querier, workbenchID int64) (time.Duration, bool, error) {
	s, err := WatchmanEffectiveSettings(q, workbenchID)
	if err != nil {
		return 0, false, err
	}
	d, ok := WatchmanCheckinInterval(s.Values["checkin_every"].Value)
	return d, ok, nil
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

// watchmanCheckinRow is a goal's check-in state as the claim reads it.
type watchmanCheckinRow struct {
	targetID, workbenchID int64
	due, slot, armedAt    sql.NullString
	failures              int
	askAnswered           bool
}

// ClaimWatchmanCheckins takes, in one write transaction, every due slot of
// a goal that is armed, not reached and whose project's checkin_every is not
// off. On the way it keeps each goal's schedule:
//   - not armed: checkin_armed_at is cleared, and so is the due time unless a
//     run still holds its lease (that run ends with Drop);
//   - armed under another handover than checkin_armed_at (a new hand-over,
//     even one taken back and given again between two passes): due =
//     now + interval, failures 0, the old slot and ask dropped — unless a
//     run still holds its lease, which ends first;
//   - no due time yet: due = now + interval, nothing claimed;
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
	goals, err := watchmanCheckinCandidates(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []WatchmanCheckinClaim
	for _, g := range goals {
		c, err := claimWatchmanCheckin(ctx, tx, g, now)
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

// watchmanCheckinCandidates reads the unreached goals, the longest due first.
func watchmanCheckinCandidates(ctx context.Context, q Querier) ([]watchmanCheckinRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT g.target_id, t.project_id, g.checkin_due_at, g.checkin_slot, g.checkin_armed_at, g.checkin_failures,
			EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = g.checkin_ask_id AND a.status IN ('answered', 'delivered')
				AND a.answered_at != '' AND (g.checkin_at IS NULL OR julianday(a.answered_at) > julianday(g.checkin_at)))
		FROM watchman_goals g JOIN targets t ON t.id = g.target_id
		WHERE g.reached_at IS NULL ORDER BY g.checkin_due_at IS NULL, g.checkin_due_at, g.target_id`)
	if err != nil {
		return nil, fmt.Errorf("reading the goals to check in on: %w", err)
	}
	defer rows.Close()
	var out []watchmanCheckinRow
	for rows.Next() {
		var g watchmanCheckinRow
		if err := rows.Scan(&g.targetID, &g.workbenchID, &g.due, &g.slot, &g.armedAt, &g.failures, &g.askAnswered); err != nil {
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
func claimWatchmanCheckin(ctx context.Context, tx *sql.Tx, g watchmanCheckinRow, now time.Time) (*WatchmanCheckinClaim, error) {
	key, armed, err := watchmanCheckinArmKey(ctx, tx, g.targetID)
	if err != nil {
		return nil, err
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
		if leased {
			return nil, set(`UPDATE watchman_goals SET checkin_armed_at = NULL WHERE target_id = ?`)
		}
		return nil, set(`UPDATE watchman_goals SET checkin_armed_at = NULL, checkin_due_at = NULL, checkin_slot = NULL,
			checkin_failures = 0 WHERE target_id = ?`)
	}
	interval, on, err := watchmanCheckinIntervalOf(tx, g.workbenchID)
	if err != nil {
		return nil, err
	}
	if !g.armedAt.Valid || g.armedAt.String != key {
		if leased {
			return nil, nil
		}
		g.due = sql.NullString{}
		if on {
			g.due = sql.NullString{String: wmTime(now.Add(interval)), Valid: true}
		}
		return nil, set(`UPDATE watchman_goals SET checkin_armed_at = ?, checkin_due_at = ?, checkin_slot = NULL,
			checkin_failures = 0, checkin_ask_id = NULL WHERE target_id = ?`,
			key, g.due)
	}
	if !on {
		return nil, nil
	}
	if !g.due.Valid {
		return nil, set(`UPDATE watchman_goals SET checkin_due_at = ? WHERE target_id = ?`, wmTime(now.Add(interval)))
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
	res, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET checkin_slot = COALESCE(checkin_slot, checkin_due_at), checkin_due_at = ?
		WHERE target_id = ? AND checkin_due_at = ?`, wmTime(now.Add(WatchmanCheckinLease)), g.targetID, g.due.String)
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
	return &WatchmanCheckinClaim{TargetID: g.targetID, WorkbenchID: g.workbenchID, Slot: at, Interval: interval, Failures: g.failures}, nil
}

// endWatchmanCheckin runs one write of the slot's end, guarded by the slot;
// query ends with `WHERE target_id = ? AND checkin_slot = ?`.
func (db *DB) endWatchmanCheckin(ctx context.Context, query string, targetID int64, slot time.Time, args ...any) error {
	args = append(args, targetID, wmTime(slot))
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("ending the check-in of goal %d: %w", targetID, err)
	}
	return nil
}

// FinishWatchmanCheckin ends slot with its reply replyID landed at replyAt:
// the next one is due an interval (the project's at this moment) after the
// reply. While checkin_every is off the due time stays unset, and the claim
// schedules it once the setting is back on. A slot that is no longer in
// flight changes nothing.
func (db *DB) FinishWatchmanCheckin(ctx context.Context, targetID int64, slot, replyAt time.Time, replyID int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("finishing the check-in of goal %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	due, err := watchmanCheckinNextDue(ctx, tx, targetID, replyAt)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET checkin_at = ?, checkin_due_at = ?, checkin_slot = NULL,
			checkin_failures = 0, checkin_reply_id = ? WHERE target_id = ? AND checkin_slot = ?`,
		wmTime(replyAt), due, replyID, targetID, wmTime(slot)); err != nil {
		return fmt.Errorf("finishing the check-in of goal %d: %w", targetID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finishing the check-in of goal %d: %w", targetID, err)
	}
	return nil
}

// watchmanCheckinNextDue is from + the interval of targetID's project; NULL
// while it is off or the goal is gone.
func watchmanCheckinNextDue(ctx context.Context, q Querier, targetID int64, from time.Time) (sql.NullString, error) {
	var wb int64
	err := q.QueryRowContext(ctx, `SELECT project_id FROM targets WHERE id = ?`, targetID).Scan(&wb)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullString{}, nil
	}
	if err != nil {
		return sql.NullString{}, fmt.Errorf("reading the workbench of goal %d: %w", targetID, err)
	}
	interval, on, err := watchmanCheckinIntervalOf(q, wb)
	if err != nil || !on {
		return sql.NullString{}, err
	}
	return sql.NullString{String: wmTime(from.Add(interval)), Valid: true}, nil
}

// DropWatchmanCheckin ends slot without a report: the goal was reached or
// taken back while it was in flight. The due time stays; the claim skips the
// goal while it is reached or not armed.
func (db *DB) DropWatchmanCheckin(ctx context.Context, targetID int64, slot time.Time) error {
	return db.endWatchmanCheckin(ctx, `UPDATE watchman_goals SET checkin_slot = NULL, checkin_failures = 0
		WHERE target_id = ? AND checkin_slot = ?`, targetID, slot)
}

// DeferWatchmanCheckin puts slot off by WatchmanCheckinBusyBackoff: an owner
// turn held the goal chat. The slot stays and the failure is not counted.
func (db *DB) DeferWatchmanCheckin(ctx context.Context, targetID int64, slot, now time.Time) error {
	return db.endWatchmanCheckin(ctx, `UPDATE watchman_goals SET checkin_due_at = ? WHERE target_id = ? AND checkin_slot = ?`, targetID, slot, wmTime(now.Add(WatchmanCheckinBusyBackoff)))
}

// FailWatchmanCheckin counts a failed run of slot; the lease stays, so the
// slot fires again when it ends. The WatchmanCheckinMaxFailures-th failure
// skips the slot (skipped true): the next one is due an interval after now,
// the count back at 0. A slot that is no longer in flight changes nothing.
func (db *DB) FailWatchmanCheckin(ctx context.Context, targetID int64, slot, now time.Time) (skipped bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failing the check-in of goal %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	var failures int
	err = tx.QueryRowContext(ctx, `UPDATE watchman_goals SET checkin_failures = checkin_failures + 1
		WHERE target_id = ? AND checkin_slot = ? RETURNING checkin_failures`, targetID, wmTime(slot)).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failing the check-in of goal %d: %w", targetID, err)
	}
	if failures >= WatchmanCheckinMaxFailures {
		due, err := watchmanCheckinNextDue(ctx, tx, targetID, now)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET checkin_slot = NULL, checkin_failures = 0, checkin_due_at = ?
			WHERE target_id = ?`, due, targetID); err != nil {
			return false, fmt.Errorf("skipping the check-in of goal %d: %w", targetID, err)
		}
		skipped = true
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failing the check-in of goal %d: %w", targetID, err)
	}
	return skipped, nil
}

// SetWatchmanCheckinAskTx records askID as the ask the goal's last check-in
// filed; its answer brings the next check-in forward once.
func SetWatchmanCheckinAskTx(tx *sql.Tx, targetID, askID int64) error {
	if _, err := tx.Exec(`UPDATE watchman_goals SET checkin_ask_id = ? WHERE target_id = ?`, askID, targetID); err != nil {
		return fmt.Errorf("recording the check-in ask of goal %d: %w", targetID, err)
	}
	return nil
}
