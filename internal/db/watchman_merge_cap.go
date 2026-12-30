package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// A goal's own merge rule, watchman_goals.merge_cap (00286, spec
// 2026-12-29-watchman-manager-design.md §5.8, D32): "" = as the project,
// umbrella = Watchman merges tasks and the owner merges into main, off = the
// owner merges everything. What is in force for a task is the narrowest of the
// project's auto_merge and the caps of every goal up the tree, and every merge
// decision reads it here (WatchmanMergeRuleOn), the judge's too.
//
// Writers of merge_cap and who wins:
//   - the owner, SetWatchmanMergeCap (the CLI verb `watchman goal merge-cap`,
//     which the Mac's menu calls): any value the project's auto_merge allows,
//     last write wins;
//   - Watchman, NarrowWatchmanMergeCapTx (watchman_instruction_set, in the
//     owner's turn or on a card he approved): only a narrower value, checked
//     in the UPDATE itself, so after a race the rule is never wider than the
//     owner's own write.
//
// The project narrowed later needs no write: the narrower one applies. A merge
// takes its pass in a transaction that reads the rule again (TakeMergeGuardPass,
// AnswerPromptByWatchmansMergePass), so a cap written before it wins and one
// written after it is for the next merge. A changed cap makes the judge due in
// the same transaction (markCapChangedOn): the rule says what finishes a goal.

var (
	// ErrMergeCapWider: the project's auto_merge does not allow this rule.
	ErrMergeCapWider = errors.New("the project allows less than that: change the project's rule first")
	// ErrMergeCapOwnerOnly: Watchman tried to widen or drop the rule.
	ErrMergeCapOwnerOnly = errors.New("merge_cap only narrows who merges for this goal: only the owner widens it, in the panel")
	// ErrNoWatchmanGoal: the target has no goal of its own.
	ErrNoWatchmanGoal = errors.New("this target has no goal")
)

// watchmanMergeCaps are the values of merge_cap in the order the owner's menu
// shows them.
var watchmanMergeCaps = []string{"", "umbrella", "off"}

// WatchmanMergeRule is who merges for one piece of work.
type WatchmanMergeRule struct {
	// Project is the project's effective auto_merge.
	Project string
	// Cap is the narrowest merge_cap over the work, "" when no goal has one; of
	// a goal's own rule (WatchmanGoalMergeRule) it is the one stored on it.
	Cap string
	// Mode is what is in force: the narrower of the two; off after an error.
	Mode string
	// Above: only the cap of another goal than the work's own one (the nearest
	// goal over it) sets Mode: one over that goal, or a parent session's. With
	// ByGoal it says whose rule a text names.
	Above bool
}

// ByGoal reports whether a goal's rule, not the project's, sets Mode.
func (r WatchmanMergeRule) ByGoal() bool { return r.Mode != r.Project }

// Allowed is every merge_cap the owner may set for a goal of this project.
func (r WatchmanMergeRule) Allowed() []string {
	return slices.DeleteFunc(slices.Clone(watchmanMergeCaps), func(c string) bool {
		return c != "" && narrowerMerge(r.Project, c) != c
	})
}

// narrowerMerge is the narrower of two merge modes, neither of them empty.
func narrowerMerge(a, b string) string {
	ra, _ := WatchmanSettingRank("auto_merge", a)
	if rb, _ := WatchmanSettingRank("auto_merge", b); rb < ra {
		return b
	}
	return a
}

// WatchmanEffectiveMerge is who merges the work of targetID on workbenchID:
// off, umbrella or all, the narrowest of the project's auto_merge and the
// merge_cap of every goal at or above the target (0 = no target). On an error
// it is off.
func (db *DB) WatchmanEffectiveMerge(workbenchID, targetID int64) (string, error) {
	r, err := db.WatchmanMergeRuleFor(context.Background(), workbenchID, 0, targetID)
	return r.Mode, err
}

// WatchmanMergeRuleFor is WatchmanMergeRuleOn on one snapshot of the database.
func (db *DB) WatchmanMergeRuleFor(ctx context.Context, workbenchID, sessionID, targetID int64) (WatchmanMergeRule, error) {
	off := WatchmanMergeRule{Mode: "off"}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return off, fmt.Errorf("reading who merges: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return WatchmanMergeRuleOn(ctx, tx, workbenchID, sessionID, targetID)
}

// WatchmanMergeRuleOn reads through q who merges the work of a session on a
// target (0 = none of either). The caps that count are those of every
// goal at or above the target and, for a session, its own target and the
// target of each session above it up to the one it is covered through (§4.3a):
// a sub-session never has a wider rule than its parent. An empty cap changes
// nothing. On an error, and where the goals up the tree were not all read, Mode
// is off.
func WatchmanMergeRuleOn(ctx context.Context, q Querier, workbenchID, sessionID, targetID int64) (WatchmanMergeRule, error) {
	off := WatchmanMergeRule{Mode: "off"}
	s, err := WatchmanEffectiveSettings(q, workbenchID)
	if err != nil {
		return off, fmt.Errorf("reading who merges: %w", err)
	}
	targets := []int64{targetID}
	if sessionID != 0 {
		above, err := coveringTargets(ctx, q, sessionID)
		if err != nil {
			return off, err
		}
		targets = append(targets, above...)
	}
	r := WatchmanMergeRule{Project: s.Values["auto_merge"].Value}
	r.Mode = r.Project
	own, ownRead := r.Project, false // who merges by the project and the work's own goal alone
	for _, target := range targets {
		if target == 0 {
			continue
		}
		caps, err := capsOver(ctx, q, target)
		if err != nil {
			return off, err
		}
		for _, c := range caps {
			nearest := !ownRead
			ownRead = true
			if c == "" {
				continue
			}
			if r.Cap == "" {
				r.Cap = c
			}
			r.Cap = narrowerMerge(r.Cap, c)
			r.Mode = narrowerMerge(r.Mode, c)
			if nearest {
				own = r.Mode
			}
		}
	}
	r.Above = r.Mode != own
	return r, nil
}

// capsOver is the merge_cap of every goal at or above target, the nearest goal
// first, "" for one that has none. A walk cut at watchmanUpLimit adds off as
// the last: a goal it did not reach may narrow the rule. A parent loop is no
// cut, its next target was read.
func capsOver(ctx context.Context, q Querier, target int64) ([]string, error) {
	fail := func(err error) error {
		return fmt.Errorf("reading the merge rules of the goals over target %d: %w", target, err)
	}
	rows, err := q.QueryContext(ctx, watchmanUpCTE+`
		SELECT merge_cap FROM (
			SELECT g.merge_cap, MIN(up.depth) AS depth FROM up JOIN watchman_goals g ON g.target_id = up.id GROUP BY g.target_id
			UNION ALL
			SELECT 'off', up.depth + 1 FROM up JOIN targets t ON t.id = up.id
			WHERE up.depth = `+watchmanUpLimit+` AND t.parent_id IS NOT NULL AND t.parent_id NOT IN (SELECT id FROM up)
		) ORDER BY depth`, target)
	if err != nil {
		return nil, fail(err)
	}
	defer rows.Close()
	var caps []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fail(err)
		}
		caps = append(caps, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fail(err)
	}
	return caps, nil
}

// markCapChangedOn makes the judge due for every goal the merge rule of
// targetID's goal reaches: the ones over it (and itself), whose tasks it
// holds, and the open ones below it.
func markCapChangedOn(ctx context.Context, tx *sql.Tx, targetID int64) error {
	now := time.Now()
	if err := markGoalsDueOn(tx, targetID, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, watchmanTreeCTE+` UPDATE watchman_goals SET judge_due_at = ?2
		WHERE target_id IN (SELECT id FROM down) AND reached_at IS NULL AND (judge_due_at IS NULL OR judge_due_at > ?2)`,
		targetID, wmTime(now.Add(WatchmanJudgeDelay))); err != nil {
		return fmt.Errorf("making the judge due under target %d: %w", targetID, err)
	}
	return nil
}

// coveringTargets is the target of sessionID and of each session above it, the
// nearest first, up to and with the one it is covered through; a session covered by none goes to
// the top. A session being deleted ends the walk, as it ends the cover.
func coveringTargets(ctx context.Context, q Querier, sessionID int64) ([]int64, error) {
	ids, err := readSessionIDs(ctx, q, armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+`,
		above(id, parent, project_id, target, depth) AS (
			SELECT id, parent_session_id, project_id, target_id, 0 FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL+`
			UNION
			SELECT p.id, p.parent_session_id, p.project_id, p.target_id, above.depth + 1
			FROM above JOIN terminal_sessions p ON p.id = above.parent AND p.project_id = above.project_id
			WHERE above.depth < 64 AND p.`+NotDeletingSQL+` AND above.id NOT IN (SELECT id FROM own)
		) SELECT target FROM above WHERE target IS NOT NULL GROUP BY target ORDER BY MIN(depth)`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading the targets over session %d: %w", sessionID, err)
	}
	return ids, nil
}

// WatchmanGoalMergeRule is the rule of the goal targetID itself carries, as
// the owner's menu shows it: Cap is the goal's stored one, Mode what is in
// force there. A target with no goal is ErrNoWatchmanGoal.
func (db *DB) WatchmanGoalMergeRule(ctx context.Context, targetID int64) (WatchmanMergeRule, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WatchmanMergeRule{Mode: "off"}, fmt.Errorf("reading who merges: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return goalMergeRuleOn(ctx, tx, targetID)
}

func goalMergeRuleOn(ctx context.Context, q Querier, targetID int64) (WatchmanMergeRule, error) {
	var workbench int64
	var stored string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(t.project_id, 0), g.merge_cap FROM watchman_goals g JOIN targets t ON t.id = g.target_id
		WHERE g.target_id = ?`, targetID).Scan(&workbench, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return WatchmanMergeRule{Mode: "off"}, fmt.Errorf("target %d: %w", targetID, ErrNoWatchmanGoal)
	}
	if err != nil {
		return WatchmanMergeRule{Mode: "off"}, fmt.Errorf("reading the goal of target %d: %w", targetID, err)
	}
	r, err := WatchmanMergeRuleOn(ctx, q, workbench, 0, targetID)
	if err == nil {
		r.Cap = stored
	}
	return r, err
}

// SetWatchmanMergeCap is the owner's write of targetID's goal. A value the
// project does not allow is ErrMergeCapWider and nothing is written; the rule
// that is in force comes back either way.
func (db *DB) SetWatchmanMergeCap(ctx context.Context, targetID int64, mergeCap string) (WatchmanMergeRule, error) {
	r := WatchmanMergeRule{Mode: "off"}
	if !slices.Contains(watchmanMergeCaps, mergeCap) {
		return r, fmt.Errorf("a goal's merge rule is umbrella, off or empty, not %q", mergeCap)
	}
	var refused error
	err := db.WithTx(func(tx *sql.Tx) error {
		var err error
		if r, err = goalMergeRuleOn(ctx, tx, targetID); err != nil {
			return err
		}
		if !slices.Contains(r.Allowed(), mergeCap) {
			refused = ErrMergeCapWider
			return nil
		}
		changed := r.Cap != mergeCap
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET merge_cap = ?, updated_by = 'owner_ui' WHERE target_id = ?`,
			mergeCap, targetID); err != nil {
			return fmt.Errorf("writing the merge rule of target %d: %w", targetID, err)
		}
		if changed {
			if err := markCapChangedOn(ctx, tx, targetID); err != nil {
				return err
			}
		}
		r, err = goalMergeRuleOn(ctx, tx, targetID)
		return err
	})
	if err != nil {
		return WatchmanMergeRule{Mode: "off"}, err
	}
	return r, refused
}

// NarrowWatchmanMergeCapTx is Watchman's write of targetID's goal: umbrella or
// off, and only where the goal's rule is not narrower already. The check and
// the write are one UPDATE. Anything else is ErrMergeCapOwnerOnly.
func NarrowWatchmanMergeCapTx(ctx context.Context, tx *sql.Tx, targetID int64, mergeCap string) error {
	if mergeCap != "umbrella" && mergeCap != "off" {
		return ErrMergeCapOwnerOnly
	}
	var stored string
	err := tx.QueryRowContext(ctx, `SELECT merge_cap FROM watchman_goals WHERE target_id = ?`, targetID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("target %d: %w", targetID, ErrNoWatchmanGoal)
	}
	if err != nil {
		return fmt.Errorf("reading the goal of target %d: %w", targetID, err)
	}
	// What umbrella or off may replace: any wider rule, or itself.
	res, err := tx.ExecContext(ctx, `UPDATE watchman_goals SET merge_cap = ?1,
			updated_by = CASE WHEN merge_cap = ?1 THEN updated_by ELSE 'owner_chat' END
		WHERE target_id = ?2 AND merge_cap IN ('', 'umbrella', ?1)`, mergeCap, targetID)
	if err != nil {
		return fmt.Errorf("writing the merge rule of target %d: %w", targetID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("writing the merge rule of target %d: %w", targetID, err)
	}
	if n == 0 {
		return ErrMergeCapOwnerOnly
	}
	if stored == mergeCap {
		return nil
	}
	return markCapChangedOn(ctx, tx, targetID)
}
