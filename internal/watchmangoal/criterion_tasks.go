package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// The tasks a criterion waits for (spec 2026-12-29-watchman-manager §5.6, D24,
// D25). watchman_criterion_tasks has three writers: this chat's tool, which
// replaces one criterion's list; the goal's writer (SetTx), which keeps the
// list with the row of an unchanged text and drops it with the row of any
// other; and a deleted target or criterion, whose rows cascade. Each is one
// transaction: the last one wins, and a call made from an old revision is
// refused. A task that was dismissed or moved out of the goal keeps its row
// and is left out by every reader (criterionLinks), so it counts again when it
// comes back.

// maxCriterionTasks is how many tasks one criterion may name.
const maxCriterionTasks = 30

type criterionTasksInput struct {
	Criterion int     `json:"criterion" jsonschema:"the criterion's position in the data, counted from 1"`
	Revision  int     `json:"revision" jsonschema:"the revision of the data, or of the result of the goal's rewrite in this turn"`
	TargetIDs []int64 `json:"target_ids" jsonschema:"the whole list of the tasks that deliver the criterion, at most 30; it replaces the stored list, empty removes it"`
	Reason    string  `json:"reason" jsonschema:"why, in one line"`
}

// errGoalMoved is the refusal of a list made from an old revision.
var errGoalMoved = &tools.ValidationError{Msg: "the goal changed; read it again"}

// criterionTasksTool names the tasks that deliver one criterion. It changes no
// text, no verdict and no revision, so it makes no judge run due.
func criterionTasksTool() *tools.Tool {
	t := chatTool(criterionTasksName, "Set which tasks under this chat's goal deliver one of its criteria. "+
		"The list replaces the stored one; the result carries the list it replaced.",
		cleanCriterionTasks,
		func(criterionTasksInput, chatScope) error { return nil },
		setCriterionTasks)
	// In place of chatTool's: this check reads the criterion and the board.
	t.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
		var in criterionTasksInput
		err := json.Unmarshal(raw, &in)
		if err == nil {
			err = cleanCriterionTasks(&in)
		}
		if err != nil {
			return &tools.ValidationError{Msg: err.Error()}
		}
		tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return fmt.Errorf("reading the goal's criteria: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		_, _, err = checkCriterionTasks(ctx, tx, in, b)
		return err
	}
	return t
}

func cleanCriterionTasks(in *criterionTasksInput) error {
	if in.Criterion < 1 {
		return errors.New("criterion is a position counted from 1")
	}
	ids := []int64{}
	for _, id := range in.TargetIDs {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > maxCriterionTasks {
		return fmt.Errorf("%d tasks for one criterion, at most %d", len(ids), maxCriterionTasks)
	}
	in.TargetIDs = ids
	return nil
}

func setCriterionTasks(ctx context.Context, d *db.DB, in criterionTasksInput, call tools.Call) (any, error) {
	// A check-in's turn may have ended since the call's check.
	if err := call.Binding.UnattendedTurnRuns(); err != nil {
		return nil, err //nolint:wrapcheck // says the check-in has ended
	}
	var previous []int64
	err := d.WithTx(func(tx *sql.Tx) error {
		// Checked again under the write lock: the owner may have edited the
		// goal or the board, or taken the goal back, since the call's check.
		target, criterion, err := checkCriterionTasks(ctx, tx, in, call.Binding)
		if err != nil {
			return err
		}
		if call.Binding.Unattended {
			armed, _, err := db.WatchmanFeedStillValidTx(ctx, tx, target, 0)
			if err != nil {
				return err //nolint:wrapcheck // names the read
			}
			if !armed {
				return &tools.ValidationError{Msg: fmt.Sprintf("goal #%d is not handed to Watchman; report it", target)}
			}
		}
		if previous, err = targetIDs(tx.QueryContext(ctx, `SELECT target_id FROM watchman_criterion_tasks WHERE criterion_id = ? ORDER BY target_id`,
			criterion)); err != nil {
			return fmt.Errorf("reading the tasks of criterion %d: %w", in.Criterion, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM watchman_criterion_tasks WHERE criterion_id = ?`, criterion); err != nil {
			return fmt.Errorf("replacing the tasks of criterion %d: %w", in.Criterion, err)
		}
		for _, id := range in.TargetIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_criterion_tasks (criterion_id, target_id) VALUES (?, ?)`, criterion, id); err != nil {
				return fmt.Errorf("setting the tasks of criterion %d: %w", in.Criterion, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"criterion": in.Criterion, "target_ids": in.TargetIDs, "previous": previous}, nil
}

// checkCriterionTasks refuses a list for an old revision, for a criterion the
// goal does not have, or with a target that is not a task of the goal now. It
// returns the goal's target and the criterion's id.
func checkCriterionTasks(ctx context.Context, tx *sql.Tx, in criterionTasksInput, b tools.Binding) (target, criterion int64, err error) {
	s, err := readScopeTx(ctx, tx, b)
	if err != nil {
		return 0, 0, err
	}
	if in.Revision != s.revision || s.revision == 0 {
		return 0, 0, errGoalMoved
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(CASE WHEN pos = ? THEN id END), 0) FROM watchman_criteria WHERE target_id = ?`,
		in.Criterion-1, s.target).Scan(&n, &criterion); err != nil {
		return 0, 0, fmt.Errorf("reading the criteria of target %d: %w", s.target, err)
	}
	if criterion == 0 {
		return 0, 0, &tools.ValidationError{Msg: fmt.Sprintf("the goal has %d criteria, there is no criterion %d", n, in.Criterion)}
	}
	var workbench int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(project_id, 0) FROM targets WHERE id = ?`, s.target).Scan(&workbench); err != nil {
		return 0, 0, fmt.Errorf("reading target %d: %w", s.target, err)
	}
	tasks, err := targetIDs(tx.QueryContext(ctx, subtree+`SELECT t.id FROM sub JOIN targets t ON t.id = sub.id WHERE `+isTask, s.target, workbench))
	if err != nil {
		return 0, 0, fmt.Errorf("reading the tasks of target %d: %w", s.target, err)
	}
	for _, id := range in.TargetIDs {
		if !slices.Contains(tasks, id) {
			return 0, 0, &tools.ValidationError{Msg: fmt.Sprintf("target #%d is not a task of this goal: "+
				"a task is a target under the goal with no targets under it", id)}
		}
	}
	return s.target, criterion, nil
}

func targetIDs(rows *sql.Rows, err error) ([]int64, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// criterionLinks are the tasks each criterion of root's goal waits for, by
// criterion id and in the board's order: of the stored links, those on a task
// the goal has now.
func criterionLinks(ctx context.Context, tx *sql.Tx, root, workbench int64) (map[int64][]int64, error) {
	rows, err := tx.QueryContext(ctx, subtree+`SELECT l.criterion_id, l.target_id
		FROM watchman_criteria c JOIN watchman_criterion_tasks l ON l.criterion_id = c.id JOIN targets t ON t.id = l.target_id
		WHERE c.target_id = ?1 AND t.id IN (SELECT id FROM sub) AND `+isTask+` ORDER BY l.criterion_id, l.target_id`, root, workbench)
	if err != nil {
		return nil, fmt.Errorf("reading the tasks of the criteria of target %d: %w", root, err)
	}
	defer func() { _ = rows.Close() }()
	links := map[int64][]int64{}
	for rows.Next() {
		var criterion, target int64
		if err := rows.Scan(&criterion, &target); err != nil {
			return nil, fmt.Errorf("reading the tasks of the criteria of target %d: %w", root, err)
		}
		links[criterion] = append(links[criterion], target)
	}
	return links, rows.Err()
}

// CriterionProgress is how far one criterion's tasks are.
type CriterionProgress struct {
	ID     int64 `json:"id"`
	Tasks  int   `json:"tasks"` // 0: Watchman named none
	Merged int   `json:"merged"`
	// WaitsFor is its tasks that are not merged, in the board's order.
	WaitsFor []int64 `json:"waits_for"`
	// Uncheckable is the judge's mark: nothing could settle the text, so it
	// needs a new one.
	Uncheckable bool `json:"uncheckable"`
	// JudgedAfterMerge: all its tasks are merged, the judge read it after the
	// last merge and has no run to do. False with all merged: it is checked
	// now.
	JudgedAfterMerge bool `json:"judged_after_merge"`
}

// criterionProgress adds the goal's counters, one CriterionProgress per
// criterion in the goal's order, and HeldByRewrite. It runs after history,
// which knows when a task was merged.
func (s snapshot) criterionProgress(ctx context.Context, p *Progress) error {
	links, err := criterionLinks(ctx, s.tx, s.root, s.workbench)
	if err != nil {
		return err
	}
	rows, err := s.tx.QueryContext(ctx, `SELECT c.id, c.verdict, c.uncheckable, c.judged_at, g.judge_due_at IS NOT NULL
		FROM watchman_criteria c JOIN watchman_goals g ON g.target_id = c.target_id WHERE c.target_id = ? ORDER BY c.pos`, s.root)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	uncheckable, unmet := 0, 0
	for rows.Next() {
		c := CriterionProgress{WaitsFor: []int64{}}
		var verdict string
		var judged sql.NullString
		var due bool
		if err := rows.Scan(&c.ID, &verdict, &c.Uncheckable, &judged, &due); err != nil {
			return err
		}
		judgedAt, err := optionalTime(judged)
		if err != nil {
			return err
		}
		var last time.Time
		for _, id := range links[c.ID] {
			c.Tasks++
			at, merged := s.done[id]
			if !merged {
				c.WaitsFor = append(c.WaitsFor, id)
				continue
			}
			c.Merged++
			if at.After(last) {
				last = at
			}
		}
		c.JudgedAfterMerge = c.Tasks > 0 && c.Merged == c.Tasks && judgedAt != nil && !judgedAt.Before(last) && !due
		switch {
		case verdict == "met":
			p.Met++
		case c.Uncheckable:
			uncheckable++
		default:
			unmet++
		}
		p.Criteria = append(p.Criteria, c)
	}
	p.Total = len(p.Criteria)
	p.HeldByRewrite = p.Tasks > 0 && p.Merged == p.Tasks && uncheckable > 0 && unmet == 0
	return rows.Err()
}

// MarkRewriteCardTx records, in the transaction that files the card of a goal
// rewrite (args), which criteria the judge cannot check it gives another text:
// args of another revision mark nothing. With refuse a second card at that
// revision for the same criterion is refused, whatever became of the first, so
// a rerun or a declined card files no more; an edit makes a new revision, which
// may get one. The judge never writes rewrite_card_rev.
func MarkRewriteCardTx(ctx context.Context, tx *sql.Tx, args json.RawMessage, refuse bool) error {
	var in goalSetInput
	if err := json.Unmarshal(args, &in); err != nil {
		return &tools.ValidationError{Msg: err.Error()}
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.id, c.text, c.rewrite_card_rev FROM watchman_criteria c
		JOIN watchman_goals g ON g.target_id = c.target_id WHERE c.target_id = ? AND g.revision = ? AND c.uncheckable = 1 ORDER BY c.pos`,
		in.TargetID, in.Revision)
	if err != nil {
		return fmt.Errorf("reading the criteria of target %d: %w", in.TargetID, err)
	}
	defer func() { _ = rows.Close() }()
	var reworded []int64
	for rows.Next() {
		var id int64
		var text string
		var rev int
		if err := rows.Scan(&id, &text, &rev); err != nil {
			return fmt.Errorf("reading the criteria of target %d: %w", in.TargetID, err)
		}
		if slices.ContainsFunc(in.Criteria, func(c string) bool { return strings.TrimSpace(c) == text }) {
			continue
		}
		if refuse && rev == in.Revision {
			return &tools.ValidationError{Msg: fmt.Sprintf("a new text for %q was proposed at this revision already: "+
				"keep it as it is and report that it needs the owner", line(text))}
		}
		reworded = append(reworded, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading the criteria of target %d: %w", in.TargetID, err)
	}
	_ = rows.Close()
	for _, id := range reworded {
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_criteria SET rewrite_card_rev = ? WHERE id = ?`, in.Revision, id); err != nil {
			return fmt.Errorf("marking the rewrite of criterion %d: %w", id, err)
		}
	}
	return nil
}
