package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// TargetBlock is the step that unblocks a board task (#1397): Who can take it
// (owner, task or outside), On the awaited target with Who task, and Until,
// with Who outside, when to look again. At is when the block was stored,
// AskedAt when Watchman asked the agent about it, NeedsOwnerAt when it became
// the owner's.
type TargetBlock struct {
	Who                              string
	On                               int64
	Step, Why                        string
	Until, At, AskedAt, NeedsOwnerAt *time.Time
}

// SetTargetBlockTx stores b as targetID's block, replacing the one it had
// whole (needs_owner_text included); nil empties all ten columns, whatever
// the status. Whoever writes it owns it from then on: a hold that came from a
// plan is that no more (blocked_by_plan), and its line goes with it; the line
// the owner released the task from stays (blocked_plan_line). A status change
// empties them too (trigger targets_clear_block), so a caller that writes both
// writes the status first.
func (db *DB) SetTargetBlockTx(tx *sql.Tx, targetID int64, b *TargetBlock) error {
	return storeTargetBlockTx(tx, targetID, b, "")
}

// SetTargetPlanHoldTx is SetTargetBlockTx for a hold that comes from line, a
// plan's "Depends on:" line (PlanTask.Line, never ""): the only write that sets
// blocked_by_plan.
func (db *DB) SetTargetPlanHoldTx(tx *sql.Tx, targetID int64, line string, b *TargetBlock) error {
	return storeTargetBlockTx(tx, targetID, b, line)
}

// PlanReleased opens the blocked_plan_line of a task that the owner took out of
// a block that was not its plan's; the intent it had then follows. He released
// it from the line that the plan task it named then has at the next look,
// whatever that is (SetPlanHoldsTx); a task that names another one by then is
// not released from that. No line of a plan opens so: its path has no space.
// Trigger targets_clear_block writes it too, change them together.
const PlanReleased = "* "

// releasePlanHoldTx notes that the owner takes away what holds targetID while
// its status stays: the line of a plan's hold is kept, so that line never holds
// the task again; for any other block that is PlanReleased. With a status
// change trigger targets_clear_block does the same.
func releasePlanHoldTx(tx *sql.Tx, targetID int64) error {
	if _, err := tx.Exec(`UPDATE targets SET blocked_plan_line = CASE blocked_by_plan WHEN 1 THEN blocked_plan_line ELSE ? || intent END, blocked_by_plan = 0
			WHERE id = ?`, PlanReleased, targetID); err != nil {
		return fmt.Errorf("releasing target %d from its plan: %w", targetID, err)
	}
	return nil
}

func storeTargetBlockTx(tx *sql.Tx, targetID int64, b *TargetBlock, planLine string) error {
	if b == nil {
		b = &TargetBlock{}
	}
	at := func(t *time.Time) sql.NullString {
		if t == nil {
			return sql.NullString{}
		}
		return sql.NullString{String: wmTime(*t), Valid: true}
	}
	res, err := tx.Exec(`UPDATE targets SET blocked_who = ?, blocked_on = ?, blocked_step = ?, blocked_why = ?, blocked_until = ?,
			blocked_at = ?, blocked_asked_at = ?, needs_owner_at = ?, needs_owner_text = '', blocked_by_plan = ?9 != '',
			blocked_plan_line = CASE WHEN ?9 != '' OR blocked_by_plan = 1 THEN ?9 ELSE blocked_plan_line END WHERE id = ?10`,
		b.Who, sql.NullInt64{Int64: b.On, Valid: b.On != 0}, b.Step, b.Why, at(b.Until), at(b.At), at(b.AskedAt), at(b.NeedsOwnerAt), planLine, targetID)
	if err != nil {
		return fmt.Errorf("storing the block of target %d: %w", targetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("storing the block of target %d: %w", targetID, err)
	}
	if n == 0 {
		return fmt.Errorf("storing the block of target %d: %w", targetID, sql.ErrNoRows)
	}
	return nil
}

// TargetBlockTx reads targetID's stored block, nil when it carries none.
func TargetBlockTx(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, targetID int64) (*TargetBlock, error) {
	var b TargetBlock
	var on sql.NullInt64
	var stamps [4]sql.NullString
	if err := q.QueryRow(`SELECT blocked_who, blocked_on, blocked_step, blocked_why, blocked_until, blocked_at, blocked_asked_at, needs_owner_at
		FROM targets WHERE id = ?`, targetID).Scan(&b.Who, &on, &b.Step, &b.Why, &stamps[0], &stamps[1], &stamps[2], &stamps[3]); err != nil {
		return nil, fmt.Errorf("reading the block of target %d: %w", targetID, err)
	}
	if b.Who == "" {
		return nil, nil
	}
	b.On = on.Int64
	for i, at := range []**time.Time{&b.Until, &b.At, &b.AskedAt, &b.NeedsOwnerAt} {
		if !stamps[i].Valid {
			continue
		}
		v, err := time.Parse(time.RFC3339, stamps[i].String)
		if err != nil {
			return nil, fmt.Errorf("reading the block of target %d: %w", targetID, err)
		}
		*at = &v
	}
	return &b, nil
}

// SetTargetBlockWhyTx gives targetID's stored block another reason; the rest of
// it, with the times Watchman asked and told the owner, stays. A hold that came
// from a plan is its writer's from then on, as in SetTargetBlockTx.
func (db *DB) SetTargetBlockWhyTx(tx *sql.Tx, targetID int64, why string) error {
	if _, err := tx.Exec(`UPDATE targets SET blocked_why = ?, blocked_by_plan = 0,
			blocked_plan_line = CASE blocked_by_plan WHEN 1 THEN '' ELSE blocked_plan_line END WHERE id = ?`, why, targetID); err != nil {
		return fmt.Errorf("storing the block of target %d: %w", targetID, err)
	}
	return nil
}

// SameWait reports whether b and o are the same block: who, the awaited target,
// the step and until (to the second, as stored). A new reason makes no new
// block; the other times are not compared.
func (b TargetBlock) SameWait(o TargetBlock) bool {
	until := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return wmTime(*t)
	}
	return b.Who == o.Who && b.On == o.On && b.Step == o.Step && until(b.Until) == until(o.Until)
}

// AskAnsweredSinceTx reports that the owner answered an ask on targetID after
// since.
func (db *DB) AskAnsweredSinceTx(tx *sql.Tx, targetID int64, since time.Time) (bool, error) {
	var answered bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM owner_asks WHERE target_id = ? AND status IN ('answered', 'delivered')
		AND datetime(answered_at) > datetime(?))`, targetID, wmTime(since)).Scan(&answered)
	if err != nil {
		return false, fmt.Errorf("reading the answered asks of target %d: %w", targetID, err)
	}
	return answered, nil
}

// TargetBlockCircleTx reports whether targetID waiting for on closes a circle:
// on is targetID or a target above it (which finishes only when targetID
// does), or the walk from on leads back to one of those: from a held task to
// the one it waits for, and from a target to its open sub-targets, which it
// finishes with. UNION ends each walk on a target already seen, so a loop that is
// there already does not hold it.
func (db *DB) TargetBlockCircleTx(tx *sql.Tx, targetID, on int64) (bool, error) {
	return targetBlockCircleOn(context.Background(), tx, targetID, on)
}

// targetBlockCircleOn is TargetBlockCircleTx read through q.
func targetBlockCircleOn(ctx context.Context, q Querier, targetID, on int64) (bool, error) {
	var circle bool
	err := q.QueryRowContext(ctx, `WITH RECURSIVE waits(id) AS (
			SELECT ?2
			UNION
			SELECT t.blocked_on FROM targets t JOIN waits ON t.id = waits.id
			WHERE t.blocked_who = 'task' AND t.blocked_on IS NOT NULL AND `+TargetHeldSQL("t")+`
			UNION
			SELECT t.id FROM targets t JOIN waits ON t.parent_id = waits.id WHERE t.status NOT IN ('done', 'dismissed')
		), up(id) AS (
			SELECT ?1
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT EXISTS (SELECT 1 FROM waits JOIN up ON up.id = waits.id)`, targetID, on).Scan(&circle)
	if err != nil {
		return false, fmt.Errorf("following the waits of target %d: %w", on, err)
	}
	return circle, nil
}

// TargetHeldSQL is the one rule for "this task is blocked", over the targets
// row alias ("" = the table itself, unaliased): its status is blocked, or it
// is open, carries a step and has no live sub-target (as watchmanLeafSQL). A
// step is stored with another status only on a board where the owner turned
// `blocked` off, and a status change empties it, so the board itself is not
// read. A parent's state comes from its sub-targets: a step it carries from
// before it had any counts for nothing.
func TargetHeldSQL(alias string) string {
	if alias == "" {
		alias = "targets"
	}
	return `(` + alias + `.status = 'blocked' OR (` + alias + `.blocked_who != '' AND ` + alias + `.status NOT IN ('done', 'dismissed')
		AND NOT EXISTS (SELECT 1 FROM targets sub_target WHERE sub_target.parent_id = ` + alias + `.id AND sub_target.status != 'dismissed')))`
}
