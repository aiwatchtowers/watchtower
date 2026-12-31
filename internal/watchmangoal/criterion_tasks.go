package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	// null and a list left out are a mistake of the call, not the wish to clear.
	if in.TargetIDs == nil {
		return errors.New("target_ids is missing: give the whole list, [] to remove it")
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
	if err := rows.Err(); err != nil || len(links) == 0 {
		return links, err
	}
	rank, err := boardRank(ctx, tx, root, workbench)
	if err != nil {
		return nil, fmt.Errorf("reading the board order under target %d: %w", root, err)
	}
	for _, ids := range links {
		slices.SortFunc(ids, func(a, b int64) int { return cmp.Compare(rank[a], rank[b]) })
	}
	return links, nil
}

// boardRank is the place of each target under root as the board shows them:
// depth first, siblings in the board's sibling order.
func boardRank(ctx context.Context, tx *sql.Tx, root, workbench int64) (map[int64]int, error) {
	rows, err := tx.QueryContext(ctx, subtree+`SELECT id, COALESCE(parent_id, 0) FROM targets
		WHERE id IN (SELECT id FROM sub) ORDER BY `+db.BoardSiblingOrder, root, workbench)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	children := map[int64][]int64{}
	for rows.Next() {
		var id, parent int64
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, err
		}
		if id != root {
			children[parent] = append(children[parent], id)
		}
	}
	rank := map[int64]int{}
	var walk func(int64)
	walk = func(id int64) {
		rank[id] = len(rank)
		for _, child := range children[id] {
			walk(child)
		}
	}
	walk(root)
	return rank, rows.Err()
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
	rows, err := s.tx.QueryContext(ctx, `SELECT c.id, c.verdict, c.uncheckable, c.judged_at, g.judge_due_at IS NOT NULL, g.plan_finished
		FROM watchman_criteria c JOIN watchman_goals g ON g.target_id = c.target_id WHERE c.target_id = ? ORDER BY c.pos`, s.root)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	uncheckable, unmet, finished := 0, 0, false
	for rows.Next() {
		c := CriterionProgress{WaitsFor: []int64{}}
		var verdict string
		var judged sql.NullString
		var due, planFinished bool
		if err := rows.Scan(&c.ID, &verdict, &c.Uncheckable, &judged, &due, &planFinished); err != nil {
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
		finished = planFinished && !due
	}
	p.Total = len(p.Criteria)
	// Whether the plan is finished is the judge's answer (plan_finished): it
	// goes by the merge mode and reads GitHub, which no progress read may do. A
	// task that went back to work since then is seen here.
	atWork := slices.ContainsFunc(p.Items, func(it TaskProgress) bool { return it.Blocked || (it.Stage != "merged" && it.Stage != "review") })
	p.HeldByRewrite = p.Tasks > 0 && finished && !atWork && uncheckable > 0 && unmet == 0
	return rows.Err()
}

// rewords says that a goal rewrite with these criteria drops text, or gives it
// another wording.
func rewords(criteria []string, text string) bool {
	return !slices.ContainsFunc(criteria, func(c string) bool { return strings.TrimSpace(c) == text })
}

// rewriteProposed is which criteria of g the judge cannot check have a
// proposed new text at g's revision, by id. Such a proposal is a card a
// check-in filed (rewrite_card_rev), whatever became of it, or a goal card of
// the owner's own turns in the goal's chat, which carries no mark: one that can
// still be applied, or was declined. An owner's card that failed changed
// nothing and does not count. The row except (0 = none) is left out.
func rewriteProposed(ctx context.Context, tx *sql.Tx, g Goal, except int64) (map[int64]bool, error) {
	proposed := map[int64]bool{}
	var open []Criterion
	for _, c := range g.Criteria {
		switch {
		case !c.Uncheckable:
		case c.rewriteCardRev == g.Revision:
			proposed[c.ID] = true
		default:
			open = append(open, c)
		}
	}
	if len(open) == 0 {
		return proposed, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.args_json FROM chat_conversations c JOIN agent_actions a ON a.conversation_id = c.id
		WHERE c.context_type = ? AND c.context_id = ? AND a.tool = ? AND a.id <> ? AND a.status IN ('pending', 'approved', 'executing', 'rejected')`,
		db.WatchmanGoalContextType, strconv.FormatInt(g.TargetID, 10), goalSetName, except)
	if err != nil {
		return nil, fmt.Errorf("reading the goal cards of target %d: %w", g.TargetID, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("reading the goal cards of target %d: %w", g.TargetID, err)
		}
		var in goalSetInput
		if json.Unmarshal([]byte(raw), &in) != nil || in.TargetID != g.TargetID || in.Revision != g.Revision {
			continue // args that do not decode can change no text
		}
		for _, c := range open {
			if rewords(in.Criteria, c.Text) {
				proposed[c.ID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the goal cards of target %d: %w", g.TargetID, err)
	}
	return proposed, nil
}

// MarkRewriteCardTx records, in the transaction that files a check-in's card of
// a goal rewrite (row action, with args), which criteria the judge cannot check
// it gives another text: args of another revision mark nothing. A second
// proposal at that revision for the same criterion is refused
// (rewriteProposed), so a rerun or a declined card files no more; an edit makes
// a new revision, which may get one. The judge never writes rewrite_card_rev.
func MarkRewriteCardTx(ctx context.Context, tx *sql.Tx, action int64, args json.RawMessage) error {
	var in goalSetInput
	if err := json.Unmarshal(args, &in); err != nil {
		return &tools.ValidationError{Msg: err.Error()}
	}
	g, err := GetTx(ctx, tx, in.TargetID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if in.Revision != g.Revision {
		return nil
	}
	proposed, err := rewriteProposed(ctx, tx, g, action)
	if err != nil {
		return err
	}
	for _, c := range g.Criteria {
		if !c.Uncheckable || !rewords(in.Criteria, c.Text) {
			continue
		}
		if proposed[c.ID] {
			return &tools.ValidationError{Msg: fmt.Sprintf("a new text for %q was proposed at this revision already: "+
				"keep it as it is and report that it needs the owner", line(c.Text))}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_criteria SET rewrite_card_rev = ? WHERE id = ?`, g.Revision, c.ID); err != nil {
			return fmt.Errorf("marking the rewrite of criterion %d: %w", c.ID, err)
		}
	}
	return nil
}

// maxRewriteTries is how many check-ins may run to propose a new text for a
// criterion the judge cannot check: a turn that cannot file the card (no tools,
// a spent budget) would else run at every slot, with nothing new to read.
const maxRewriteTries = 3

// RewriteCardMissing says that target's goal has a criterion the judge cannot
// check with no proposed new text (rewriteProposed), and that a check-in may
// still try: fewer than maxRewriteTries slots of the goal's chat had a turn
// since the criterion was judged or the goal was edited last. The count is of
// the chat's trigger rows, so it survives a restart.
func RewriteCardMissing(ctx context.Context, d *db.DB, target int64) (bool, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("reading the goal of target %d: %w", target, err)
	}
	defer func() { _ = tx.Rollback() }()
	g, err := GetTx(ctx, tx, target)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	proposed, err := rewriteProposed(ctx, tx, g, 0)
	if err != nil {
		return false, err
	}
	for _, c := range g.Criteria {
		if !c.Uncheckable || proposed[c.ID] {
			continue
		}
		since := g.UpdatedAt
		if c.JudgedAt != nil && c.JudgedAt.After(since) {
			since = *c.JudgedAt
		}
		var tries int
		// A key ends in its slot's time, so keys sort by time; ';' follows ':'.
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_conversations c JOIN chat_messages m ON m.conversation_id = c.id
			WHERE c.context_type = ? AND c.context_id = ? AND m.client_key >= ? AND m.client_key < ?`,
			db.WatchmanGoalContextType, strconv.FormatInt(target, 10), db.CheckinTriggerKey(target, since),
			fmt.Sprintf("%s%d;", db.CheckinTriggerKeyPrefix, target)).Scan(&tries); err != nil {
			return false, fmt.Errorf("counting the check-ins of target %d: %w", target, err)
		}
		if tries < maxRewriteTries {
			return true, nil
		}
	}
	return false, nil
}
