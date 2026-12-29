package db

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

var targetSelectCols = `id, text, intent, level, custom_label, period_start, period_end,
	parent_id, status, priority, ownership,
	ball_on, due_date, snooze_until, blocking, tags, sub_items, notes,
	progress, source_type, source_id, ai_level_confidence, created_at, updated_at,
	next_step, next_step_at, next_step_attempts, next_step_attempted_at, project_id, branch, pr, workbench_folder_id, ` + TargetHeldSQL("")

func scanTarget(row interface{ Scan(...any) error }) (*Target, error) {
	var t Target
	if err := row.Scan(
		&t.ID, &t.Text, &t.Intent, &t.Level, &t.CustomLabel, &t.PeriodStart, &t.PeriodEnd,
		&t.ParentID, &t.Status, &t.Priority, &t.Ownership,
		&t.BallOn, &t.DueDate, &t.SnoozeUntil, &t.Blocking, &t.Tags, &t.SubItems, &t.Notes,
		&t.Progress, &t.SourceType, &t.SourceID, &t.AILevelConfidence, &t.CreatedAt, &t.UpdatedAt,
		&t.NextStep, &t.NextStepAt, &t.NextStepAttempts, &t.NextStepAttemptedAt, &t.WorkbenchID,
		&t.Branch, &t.PR, &t.WorkbenchFolderID, &t.Held,
	); err != nil {
		return nil, err
	}
	return &t, nil
}

// CreateTarget inserts a new target and returns its ID.
func (db *DB) CreateTarget(t Target) (int64, error) {
	t = withTargetDefaults(t)

	if err := checkParentBoard(db, t.ParentID, t.WorkbenchID); err != nil {
		return 0, err
	}

	// Derive initial progress from status (no children yet).
	progress := statusToProgress(t.Status)

	var id int64
	err := db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO targets
		(text, intent, level, custom_label, period_start, period_end, parent_id,
		 status, priority, ownership, ball_on, due_date, snooze_until, blocking,
		 tags, sub_items, notes, progress, source_type, source_id, ai_level_confidence, project_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.Text, t.Intent, t.Level, t.CustomLabel, t.PeriodStart, t.PeriodEnd, t.ParentID,
			t.Status, t.Priority, t.Ownership, t.BallOn, t.DueDate, t.SnoozeUntil, t.Blocking,
			t.Tags, t.SubItems, t.Notes, progress, t.SourceType, t.SourceID, t.AILevelConfidence, t.WorkbenchID,
		)
		if err != nil {
			return fmt.Errorf("inserting target: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return markGoalsDueOnParents(tx, t.ParentID)
	})
	if err != nil {
		return 0, err
	}

	// Propagate progress to parent if one is set.
	if t.ParentID.Valid {
		if rerr := db.RecomputeParentProgress(t.ParentID.Int64); rerr != nil {
			// non-fatal
			_ = rerr
		}
	}
	return id, nil
}

// withTargetDefaults fills the columns CreateTarget defaults: empty JSON
// lists, level day, a period of today.
func withTargetDefaults(t Target) Target {
	if t.Tags == "" {
		t.Tags = "[]"
	}
	if t.SubItems == "" {
		t.SubItems = "[]"
	}
	if t.Notes == "" {
		t.Notes = "[]"
	}
	if t.Level == "" {
		t.Level = "day"
	}
	if t.PeriodStart == "" {
		t.PeriodStart = time.Now().UTC().Format("2006-01-02")
	}
	if t.PeriodEnd == "" {
		t.PeriodEnd = t.PeriodStart
	}
	return t
}

// UpdateTargetText updates only a target's text and intent, touching nothing
// else — status, progress, tags and every other field are left exactly as
// they were. Unlike UpdateTarget's full-row rewrite (which re-derives a
// leaf's progress from its status on every call), this is safe for a caller
// that only means to rename or reword a target: the project board's
// update_target tool uses it so renaming an in-progress target never resets
// the progress the owner or agent set earlier (I4, docs/inventory/workbench.md).
func (db *DB) UpdateTargetText(id int, text, intent string) error {
	return updateTargetTextOn(db, id, text, intent)
}

// UpdateTargetTextTx is UpdateTargetText inside the caller's transaction.
func (db *DB) UpdateTargetTextTx(tx *sql.Tx, id int, text, intent string) error {
	return updateTargetTextOn(tx, id, text, intent)
}

// UpdateTargetGitLinksTx sets a project target's branch and/or pull request
// (board drift, PROJ-07) inside the caller's transaction; a nil pointer
// leaves that field alone, "" clears it.
func (db *DB) UpdateTargetGitLinksTx(tx *sql.Tx, id int, branch, pr *string) error {
	if branch == nil && pr == nil {
		return nil
	}
	// A re-set to the same values writes nothing: updated_at is the drift
	// check's movement clock, which a no-op must not reset.
	if _, err := tx.Exec(`UPDATE targets SET branch = COALESCE(?1, branch), pr = COALESCE(?2, pr),
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE id = ?3 AND (branch != COALESCE(?1, branch) OR pr != COALESCE(?2, pr))`, branch, pr, id); err != nil {
		return fmt.Errorf("updating target %d git links: %w", id, err)
	}
	return nil
}

// UpdateTargetPriorityTx sets only a target's priority (high, medium, low)
// inside the caller's transaction, leaving every other field alone.
func (db *DB) UpdateTargetPriorityTx(tx *sql.Tx, id int, priority string) error {
	if !slices.Contains(TargetPriorities, priority) {
		return fmt.Errorf("invalid target priority %q", priority)
	}
	if _, err := tx.Exec(`UPDATE targets SET priority = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, priority, id); err != nil {
		return fmt.Errorf("updating target %d priority: %w", id, err)
	}
	return nil
}

// TargetPriorities mirrors the targets.priority CHECK.
var TargetPriorities = []string{"high", "medium", "low"}

func updateTargetTextOn(q targetsQuerier, id int, text, intent string) error {
	_, err := q.Exec(`UPDATE targets SET text = ?, intent = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`,
		text, intent, id)
	if err != nil {
		return fmt.Errorf("updating target %d text: %w", id, err)
	}
	return nil
}

// UpdateTarget updates all mutable fields of an existing target.
// It captures the old parent_id before the update, recomputes progress
// (mirroring UpdateTargetStatus semantics for leaf targets), and propagates
// progress to both old and new parents when parent_id changes — all in one
// transaction, so a failed rollup leaves the row as it was.
func (db *DB) UpdateTarget(t Target) error {
	return db.WithTx(func(tx *sql.Tx) error { return updateTargetOn(tx, t) })
}

// UpdateTargetTx is UpdateTarget inside tx, for a caller that pairs it with
// another write (targets update --parent moves a personal target first).
func (db *DB) UpdateTargetTx(tx *sql.Tx, t Target) error {
	return updateTargetOn(tx, t)
}

func updateTargetOn(q targetsQuerier, t Target) error {
	if err := checkParentBoard(q, t.ParentID, t.WorkbenchID); err != nil {
		return err
	}
	if err := checkChildrenBoard(q, int64(t.ID), t.WorkbenchID); err != nil {
		return err
	}

	// Capture old parent before mutating.
	var oldParentID sql.NullInt64
	if err := q.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, t.ID).Scan(&oldParentID); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("loading target %d's parent: %w", t.ID, err)
	}
	// Only a parent change is checked, so a row already in a cycle can still
	// be edited; the check runs in the write transaction, so a concurrent
	// move cannot slip between it and the write.
	if t.ParentID.Valid && t.ParentID != oldParentID {
		if err := checkParentCycle(q, int64(t.ID), t.ParentID); err != nil {
			return err
		}
	}

	// Derive progress from status (applied when target has no non-dismissed children).
	progress := statusToProgress(t.Status)

	res, err := q.Exec(`UPDATE targets SET
		text = ?, intent = ?, level = ?, custom_label = ?, period_start = ?, period_end = ?,
		parent_id = ?, status = ?, priority = ?, ownership = ?,
		ball_on = ?, due_date = ?, snooze_until = ?, blocking = ?,
		tags = ?, sub_items = ?, notes = ?, source_type = ?, source_id = ?, project_id = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE id = ?`,
		t.Text, t.Intent, t.Level, t.CustomLabel, t.PeriodStart, t.PeriodEnd,
		t.ParentID, t.Status, t.Priority, t.Ownership,
		t.BallOn, t.DueDate, t.SnoozeUntil, t.Blocking,
		t.Tags, t.SubItems, t.Notes, t.SourceType, t.SourceID, t.WorkbenchID,
		t.ID,
	)
	if err != nil {
		return fmt.Errorf("updating target %d: %w", t.ID, err)
	}
	// A row deleted meanwhile moved nowhere.
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("updating target %d: %w", t.ID, err)
	}
	if n > 0 && t.ParentID != oldParentID {
		if err := markGoalsDueOnParents(q, oldParentID, t.ParentID); err != nil {
			return err
		}
	}

	// Update own progress when it has no non-dismissed children (leaf
	// semantics). Every rollup error fails the update: the caller's
	// transaction then leaves the row as it was, never stale progress.
	if _, err := q.Exec(`UPDATE targets SET progress = ? WHERE id = ? AND
		NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = targets.id AND c.status != 'dismissed')`,
		progress, t.ID); err != nil {
		return fmt.Errorf("updating target %d progress: %w", t.ID, err)
	}

	// Propagate progress to parent(s). Always recompute new parent.
	if t.ParentID.Valid {
		if err := recomputeParentProgressOn(q, t.ParentID.Int64); err != nil {
			return fmt.Errorf("recomputing target %d's parent progress: %w", t.ID, err)
		}
	}
	// If parent changed, also recompute old parent (so its average no longer includes this target).
	if oldParentID.Valid && oldParentID.Int64 != t.ParentID.Int64 {
		if err := recomputeParentProgressOn(q, oldParentID.Int64); err != nil {
			return fmt.Errorf("recomputing target %d's old parent progress: %w", t.ID, err)
		}
	}
	return nil
}

// MovePersonalTargetTx nests personal target id under parent, or moves it to
// the top level when parent is not Valid. Both must exist (sql.ErrNoRows
// otherwise) and be personal targets (ErrNotPersonalTarget for a workbench
// one); parent must not be the target or one of its sub-targets
// (ErrParentCycle). A closed (done/dismissed) parent is allowed. An unchanged
// parent writes nothing. The old and new parents' progress is recomputed in
// tx, as UpdateTarget does on a re-parent.
func (db *DB) MovePersonalTargetTx(tx *sql.Tx, id int64, parent sql.NullInt64) error {
	if err := checkPersonalTarget(tx, id); err != nil {
		return err
	}
	if parent.Valid {
		if err := checkPersonalTarget(tx, parent.Int64); err != nil {
			return err
		}
		if err := checkParentCycle(tx, id, parent); err != nil {
			return err
		}
	}
	return reparentTargetOn(tx, id, parent)
}

// GetTargetByID returns a single target by ID.
func (db *DB) GetTargetByID(id int) (*Target, error) {
	row := db.QueryRow(`SELECT `+targetSelectCols+` FROM targets WHERE id = ?`, id)
	t, err := scanTarget(row)
	if err != nil {
		return nil, fmt.Errorf("getting target %d: %w", id, err)
	}
	return t, nil
}

// TargetsByBranches maps each of branches to workbench projectID's target
// whose branch it is, open or closed; of several targets on one branch the
// newest wins. Branches with no target (and "") are absent from the map.
// Names compare trimmed on both sides (an older writer,
// UpdateTargetGitLinksTx, stores the branch as given) and the map is keyed
// by the trimmed name.
func (db *DB) TargetsByBranches(projectID int64, branches []string) (map[string]Target, error) {
	out := make(map[string]Target, len(branches))
	const chunk = 500
	for start := 0; start < len(branches); start += chunk {
		part := branches[start:min(start+chunk, len(branches))]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, 0, len(part)+1)
		args = append(args, projectID)
		for _, b := range part {
			args = append(args, strings.TrimSpace(b))
		}
		// Oldest first, so the newest row of a branch is the one left in the map.
		rows, err := db.Query(`SELECT `+targetSelectCols+` FROM targets
			WHERE project_id = ? AND `+trimmedBranch+` != '' AND `+trimmedBranch+` IN (`+marks+`)
			ORDER BY created_at, id`, args...)
		if err != nil {
			return nil, fmt.Errorf("reading targets by branch: %w", err)
		}
		if err := scanTargetsByBranch(rows, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// trimmedBranch is targets.branch without the whitespace strings.TrimSpace
// drops from an ASCII name (space, tab, newline, carriage return, vertical
// tab, form feed).
const trimmedBranch = `trim(branch, ' ' || char(9, 10, 11, 12, 13))`

func scanTargetsByBranch(rows *sql.Rows, out map[string]Target) error {
	defer rows.Close()
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return fmt.Errorf("reading targets by branch: %w", err)
		}
		out[strings.TrimSpace(t.Branch)] = *t
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading targets by branch: %w", err)
	}
	return nil
}

// SetTargetNextStep stores an AI-generated next-step suggestion (JSON) and the
// time it was generated. It deliberately does NOT bump updated_at: staleness is
// detected by comparing next_step_at against updated_at, so a later user edit
// (which does bump updated_at) makes the suggestion appear stale and eligible
// for regeneration.
func (db *DB) SetTargetNextStep(id int, nextStep, generatedAt string) error {
	_, err := db.Exec(
		`UPDATE targets SET next_step = ?, next_step_at = ? WHERE id = ?`,
		nextStep, generatedAt, id,
	)
	if err != nil {
		return fmt.Errorf("setting next_step for target %d: %w", id, err)
	}
	return nil
}

// RecordTargetNextStepAttempt records that a next-step generation attempt was
// made for a target, whether it succeeded or failed. It is the sole writer of
// the per-target attempt budget consulted by GetTargetsNeedingNextStep;
// callers compute `attempts` themselves (see targets.nextAttemptCount) since
// the reset-vs-increment decision needs the target's own updated_at, which
// this function does not have.
func (db *DB) RecordTargetNextStepAttempt(id, attempts int, attemptedAt string) error {
	_, err := db.Exec(
		`UPDATE targets SET next_step_attempts = ?, next_step_attempted_at = ? WHERE id = ?`,
		attempts, attemptedAt, id,
	)
	if err != nil {
		return fmt.Errorf("recording next_step attempt for target %d: %w", id, err)
	}
	return nil
}

// GetTargetsNeedingNextStep returns active targets (todo/in_progress/blocked)
// whose next_step is missing or stale — i.e. never generated, or generated
// before the target's last edit. Ordered by priority then nearest due date so
// the most pressing targets are refreshed first. limit <= 0 means no cap.
//
// Staleness here is deliberately NARROWER than the Desktop badge's
// (Target.isNextStepStale, WatchtowerCore): the Desktop also ages a suggestion
// when the target's assistant chat had a turn, while this query sees only
// targets.updated_at. A badge is free; a daemon pass here is a strong-model
// call per target, so chat-only aging is left to the operator's one click.
// If that trade is revisited, the two rules move together.
//
// A per-target attempt budget (next_step_attempts/next_step_attempted_at,
// migration 00068) additionally excludes a target that has already burned its
// daily budget of failed attempts, UNLESS one of two escape hatches applies:
// the target was edited since its last attempt (a fresh problem, not a
// retry of the same failure — always eligible regardless of attempts), or
// the UTC calendar day has rolled over since the last attempt (the daily
// budget resets). This is deliberately per-row: a global counter would let
// one perpetually-failing target silence next-step generation for every
// other target that also needs a refresh that day. See RecordTargetNextStepAttempt.
//
// Fixed in wave 5 (was a known limitation): the "edited since" escape hatch
// is keyed on raw updated_at, and RecomputeParentProgress (below) used to
// bump a PARENT target's updated_at on every call, whether or not its
// computed progress actually changed — CreateTarget (a new child added),
// UpdateTarget (any field edit on a child, both the old and new parent on a
// re-parent), UpdateTargetStatus (a child status transition), DeleteTarget
// (a child removed), and PromoteSubItemToChild (a sub-item promoted into a
// child) could all make a non-leaf target look "freshly edited" on every
// cycle and exceed the 3/day budget indefinitely. All of those routes funnel
// through the single implementation recomputeParentProgressOn, not five
// separate call sites as an earlier draft of this comment claimed — the fix
// is the one-site `AND progress != ?` guard on its UPDATE, which now bumps
// updated_at only when the computed average actually moved. The ancestor
// walk itself is unchanged: it still visits every ancestor and still repairs
// progress drift left by a direct write (e.g. Desktop's
// TargetQueries.updateProgress), it just no longer touches updated_at on a
// no-op leg.
//
// nextStepAttemptBudget is the per-target daily cap this predicate enforces
// (targets.next_step_attempts, migration 00068) — a separate knob from the
// daemon's own maxDailyAIAttempts (internal/daemon/daemon.go), which caps
// the unrelated day-plan/briefing pipelines daemon-wide, not per target.
const nextStepAttemptBudget = 3

func (db *DB) GetTargetsNeedingNextStep(limit int) ([]Target, error) {
	query := fmt.Sprintf(`SELECT `+targetSelectCols+` FROM targets
		WHERE status IN ('todo','in_progress','blocked')
		  AND project_id IS NULL
		  AND (next_step_at = '' OR next_step_at < updated_at)
		  AND (
		    next_step_attempted_at < updated_at
		    OR next_step_attempts < %d
		    OR date(next_step_attempted_at) < date('now')
		  )
		ORDER BY
		  CASE priority WHEN 'high' THEN 0 WHEN 'medium' THEN 1 ELSE 2 END,
		  CASE WHEN due_date = '' THEN 1 ELSE 0 END,
		  due_date`, nextStepAttemptBudget)
	if limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("querying targets needing next_step: %w", err)
	}
	defer rows.Close()

	var targets []Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		targets = append(targets, *t)
	}
	return targets, rows.Err()
}

// workbenchScope is the PROJ-01 clause of GetTargets: 0 keeps project targets
// out, N selects only project N's board (docs/inventory/workbench.md), less
// its archived targets unless includeArchived (PROJ-15).
func workbenchScope(workbenchID int64, includeArchived bool) (string, []any) {
	switch {
	case workbenchID <= 0:
		return "project_id IS NULL", nil
	case includeArchived:
		return "project_id = ?", []any{workbenchID}
	}
	return `project_id = ? AND id NOT IN (SELECT target_id FROM workbench_target_archive
		WHERE project_id = ? AND archived = 1)`, []any{workbenchID, workbenchID}
}

// GetTargets returns targets matching the filter.
func (db *DB) GetTargets(f TargetFilter) ([]Target, error) {
	query := `SELECT ` + targetSelectCols + ` FROM targets`
	var conditions []string
	var args []any

	// The default "exclude done/dismissed" clause only applies when the
	// caller didn't ask for a specific status — ANDing it with an explicit
	// Status="done"/"dismissed" filter would be mutually exclusive and
	// always return zero rows.
	if !f.IncludeDone && f.Status == "" {
		conditions = append(conditions, "status NOT IN ('done','dismissed')")
	}
	scope, scopeArgs := workbenchScope(f.WorkbenchID, f.IncludeArchived)
	conditions = append(conditions, scope)
	args = append(args, scopeArgs...)
	if f.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, f.Status)
	}
	if f.Priority != "" {
		conditions = append(conditions, "priority = ?")
		args = append(args, f.Priority)
	}
	if f.Ownership != "" {
		conditions = append(conditions, "ownership = ?")
		args = append(args, f.Ownership)
	}
	if f.Level != "" {
		conditions = append(conditions, "level = ?")
		args = append(args, f.Level)
	}
	if f.ParentID != nil {
		conditions = append(conditions, "parent_id = ?")
		args = append(args, *f.ParentID)
	}
	if f.SourceType != "" {
		conditions = append(conditions, "source_type = ?")
		args = append(args, f.SourceType)
	}
	if f.SourceID != "" {
		conditions = append(conditions, "source_id = ?")
		args = append(args, f.SourceID)
	}
	if f.Search != "" {
		conditions = append(conditions, `(text LIKE ? ESCAPE '\' OR intent LIKE ? ESCAPE '\')`+``)
		like := "%" + escapeLike(f.Search) + "%"
		args = append(args, like, like)
	}

	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += ` ORDER BY
		CASE level WHEN 'quarter' THEN 0 WHEN 'month' THEN 1 WHEN 'week' THEN 2 WHEN 'day' THEN 3 ELSE 4 END,
		period_start ASC,
		CASE priority WHEN 'high' THEN 0 WHEN 'medium' THEN 1 WHEN 'low' THEN 2 END,
		CASE WHEN due_date = '' THEN 1 ELSE 0 END,
		due_date ASC,
		created_at DESC`
	if f.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", f.Limit)
	}

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying targets: %w", err)
	}
	defer rows.Close()

	var targets []Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning target: %w", err)
		}
		targets = append(targets, *t)
	}
	return targets, rows.Err()
}

// UpdateTargetStatus changes the status of a target and recomputes parent
// progress. The write claims no status actor, so a project target's history
// records it as the owner (migration 00086).
func (db *DB) UpdateTargetStatus(id int, newStatus string) error {
	return updateTargetStatusOn(db, id, newStatus, "")
}

// UpdateTargetStatusAsTx is UpdateTargetStatus inside the caller's
// transaction, claiming actor (ActorAgent, ActorOwner, ActorSystem; "" =
// none) for the project target's status history (PROJ-06). Any error — a
// cascade failure included — is the caller's cue to roll back; the
// "persisted" wording applies to the auto-commit form. A target that is not
// there is sql.ErrNoRows wrapped, so the caller's transaction never commits a
// status write that touched no row.
func (db *DB) UpdateTargetStatusAsTx(tx *sql.Tx, id int, newStatus, actor string) error {
	var one int
	if err := tx.QueryRow(`SELECT 1 FROM targets WHERE id = ?`, id).Scan(&one); err != nil {
		return fmt.Errorf("updating target %d status: %w", id, err)
	}
	return updateTargetStatusOn(tx, id, newStatus, actor)
}

func updateTargetStatusOn(q targetsQuerier, id int, newStatus, actor string) error {
	return setTargetStatusOn(q, id, newStatus, actor, nil)
}

// setTargetStatusOn writes newStatus (and, when column is non-nil, the board
// column in the same statement — SetTargetColumnTx, PROJ-19), then runs the
// status follow-ups.
func setTargetStatusOn(q targetsQuerier, id int, newStatus, actor string, column *sql.NullInt64) error {
	// Fetch parent_id before updating. A failed read is reported after the
	// status write (the parent's progress is then not recomputed); no row
	// reads as no parent.
	var parentID sql.NullInt64
	parentErr := q.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, id).Scan(&parentID)
	if errors.Is(parentErr, sql.ErrNoRows) {
		parentErr = nil
	}
	// The status it leaves, for the goal judge's trigger; a failed read only
	// misses the end of a review (the judge's pass catches up on those).
	var oldStatus string
	oldErr := q.QueryRow(`SELECT status FROM targets WHERE id = ?`, id).Scan(&oldStatus)
	if errors.Is(oldErr, sql.ErrNoRows) {
		oldErr = nil
	}

	var err error
	if column == nil {
		_, err = q.Exec(`UPDATE targets SET status = ?, status_actor = ?,
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
			WHERE id = ?`, newStatus, nullableActor(actor), id)
	} else {
		_, err = q.Exec(`UPDATE targets SET status = ?, board_column_id = ?, status_actor = ?,
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
			WHERE id = ?`, newStatus, *column, nullableActor(actor), id)
	}
	if err != nil {
		return fmt.Errorf("updating target %d status: %w", id, err)
	}

	// A follow-up failure (the parent read, the own-progress recompute, the
	// cascades below) is returned with the status write's outcome left to the
	// caller: the auto-commit form keeps it, a caller's transaction rolls it
	// back.
	var cascadeErr error
	if parentErr != nil {
		cascadeErr = fmt.Errorf("looking up target %d parent failed, so its progress was not recomputed: %w",
			id, parentErr)
	}

	if oldErr != nil {
		cascadeErr = errors.Join(cascadeErr, fmt.Errorf("reading target %d's status before its change: %w", id, oldErr))
	}
	// A task done or dismissed, or its review over, makes the judge due for the goals over
	// it (watchman mode spec §5).
	if judgeWorthy(oldStatus, newStatus) {
		if err := markGoalsDueOn(q, int64(id), time.Now()); err != nil {
			cascadeErr = errors.Join(cascadeErr, err)
		}
	}

	// Recompute own progress from status (leaf target with no children).
	progress := statusToProgress(newStatus)
	if _, err := q.Exec(`UPDATE targets SET progress = ? WHERE id = ? AND
		NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = targets.id AND c.status != 'dismissed')`,
		progress, id); err != nil {
		cascadeErr = errors.Join(cascadeErr, fmt.Errorf(
			"updating target %d progress after the status change: %w", id, err))
	}

	// BEHAVIOR INBOX-02 — closing a target resolves its target_due inbox item
	// so the user never has to close the same thing twice (mirrors how
	// auto-resolve works for slack/jira/calendar). See
	// docs/inventory/inbox-pulse.md.
	if newStatus == "done" || newStatus == "dismissed" {
		if _, err := q.Exec(`UPDATE inbox_items
			SET status = 'resolved',
			    resolved_reason = 'target_closed',
			    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
			WHERE target_id = ? AND trigger_type = 'target_due' AND status = 'pending'`, id); err != nil {
			cascadeErr = errors.Join(cascadeErr, fmt.Errorf(
				"resolving target_due inbox items for target %d (status change persisted): %w", id, err))
		}
	}

	// Like the inbox cascade above, a recompute failure is surfaced to the
	// caller (joined with any cascade error) — the status change persisted,
	// so the error only signals that the parent's progress is now stale.
	if parentID.Valid {
		if rerr := recomputeParentProgressOn(q, parentID.Int64); rerr != nil {
			cascadeErr = errors.Join(cascadeErr, fmt.Errorf(
				"recomputing parent %d progress for target %d (status change persisted): %w",
				parentID.Int64, id, rerr))
		}
	}
	return cascadeErr
}

// DeleteTarget removes a target by ID.
func (db *DB) DeleteTarget(id int) error {
	_, err := db.DeleteTargetChats(id)
	return err
}

// DeleteTargetChats is DeleteTarget answering the target's Watchman chats
// the delete took (trigger targets_watchman_chat_ad), read in the delete's
// transaction so a chat opened meanwhile is named too: the caller removes
// their file folders after the commit (#3014 F2).
func (db *DB) DeleteTargetChats(id int) (chats []int64, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		// The parent is read in the delete's transaction: a reparent
		// committed meanwhile cannot make the rollup walk the old parent.
		var parentID sql.NullInt64
		if err := tx.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, id).Scan(&parentID); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("deleting target %d: reading its parent: %w", id, err)
		}
		taken, derr := deleteTargetOn(tx, int64(id), parentID)
		if derr != nil {
			return derr
		}
		chats = taken
		// A failed rollup never undoes the delete (as before #3014).
		if parentID.Valid {
			if err := recomputeParentProgressOn(tx, parentID.Int64); err != nil {
				log.Printf("db: recomputing the parent's progress after deleting target %d failed: %v", id, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return chats, nil
}

// GetTargetCounts returns (active, overdue) target counts.
func (db *DB) GetTargetCounts() (int, int, error) {
	var active, overdue int
	now := time.Now().UTC().Format("2006-01-02T15:04")
	err := db.QueryRow(`SELECT
		COUNT(*),
		COALESCE(SUM(CASE WHEN due_date != '' AND due_date < ? THEN 1 ELSE 0 END), 0)
		FROM targets WHERE status NOT IN ('done','dismissed') AND project_id IS NULL`, now).Scan(&active, &overdue)
	return active, overdue, err
}

// UnsnoozeExpiredTargets moves snoozed targets with expired snooze_until back
// to todo. A daemon write, so a project target's history records it as the
// system's (PROJ-06).
func (db *DB) UnsnoozeExpiredTargets() (int, error) {
	now := time.Now().UTC().Format("2006-01-02T15:04")
	res, err := db.Exec(`UPDATE targets SET status = 'todo', snooze_until = '', status_actor = 'system',
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE status = 'snoozed' AND snooze_until != '' AND snooze_until <= ?`, now)
	if err != nil {
		return 0, fmt.Errorf("unsnoozing targets: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// GetTargetsForBriefing returns active targets relevant for the daily briefing.
func (db *DB) GetTargetsForBriefing() ([]Target, error) {
	rows, err := db.Query(`SELECT ` + targetSelectCols + ` FROM targets
		WHERE status IN ('todo','in_progress','blocked') AND project_id IS NULL
		ORDER BY
			CASE level WHEN 'quarter' THEN 0 WHEN 'month' THEN 1 WHEN 'week' THEN 2 WHEN 'day' THEN 3 ELSE 4 END,
			CASE priority WHEN 'high' THEN 0 WHEN 'medium' THEN 1 WHEN 'low' THEN 2 END,
			CASE WHEN due_date = '' THEN 1 ELSE 0 END,
			due_date ASC,
			created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("querying targets for briefing: %w", err)
	}
	defer rows.Close()

	var targets []Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning target for briefing: %w", err)
		}
		targets = append(targets, *t)
	}
	return targets, rows.Err()
}

// recomputeParentProgressMaxDepth caps the ancestor walk to prevent infinite
// loops from cycles or unexpectedly deep hierarchies.
const recomputeParentProgressMaxDepth = 20

// targetsQuerier is the subset of *sql.DB / *sql.Tx used by the parent-progress
// walker, so the same logic can run inside a transaction or against the pool.
type targetsQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

// RecomputeParentProgress updates parent.progress to AVG of non-dismissed children's progress,
// then walks up the ancestor chain iteratively (max 20 levels). Cycles are detected via a
// visited set; exceeding max depth logs a warning and stops without returning an error.
func (db *DB) RecomputeParentProgress(parentID int64) error {
	return recomputeParentProgressOn(db, parentID)
}

// recomputeParentProgressOn is the shared implementation used by both the
// auto-commit `RecomputeParentProgress` (taking *sql.DB) and the in-tx variant
// invoked from `PromoteSubItemToChild` (taking *sql.Tx) so the recompute is
// part of the same atomic unit as the mutations that triggered it.
//
// Dual path: the Desktop writes targets directly and ports this walk as
// TargetQueries.recomputeParentProgress (WatchtowerCore). Both sides replay
// testdata/target_progress_cases.json — change them together.
func recomputeParentProgressOn(q targetsQuerier, parentID int64) error {
	visited := make(map[int64]bool)
	current := parentID

	for range recomputeParentProgressMaxDepth {
		if visited[current] {
			log.Printf("db: RecomputeParentProgress detected cycle at target %d — stopping", current)
			return nil
		}
		visited[current] = true

		var avg sql.NullFloat64
		err := q.QueryRow(`SELECT AVG(progress) FROM targets
			WHERE parent_id = ? AND status != 'dismissed'`, current).Scan(&avg)
		if err != nil {
			return fmt.Errorf("averaging children progress for target %d: %w", current, err)
		}

		var newProgress float64
		if avg.Valid {
			newProgress = avg.Float64
		} else {
			// No non-dismissed children: derive from own status.
			var status string
			if serr := q.QueryRow(`SELECT status FROM targets WHERE id = ?`, current).Scan(&status); serr == nil {
				newProgress = statusToProgress(status)
			}
		}

		// The AND progress != ? guard is what keeps this write — and the
		// updated_at bump that rides it — from firing on every call: see the
		// "fixed in wave 5" comment above GetTargetsNeedingNextStep for why
		// updated_at must move only when the computed progress actually
		// changes.
		_, err = q.Exec(`UPDATE targets SET progress = ?,
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
			WHERE id = ? AND progress != ?`, newProgress, current, newProgress)
		if err != nil {
			return fmt.Errorf("updating parent %d progress: %w", current, err)
		}

		// Walk up to the next ancestor.
		var nextParent sql.NullInt64
		if gerr := q.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, current).Scan(&nextParent); gerr != nil || !nextParent.Valid {
			break // reached the root or target not found
		}
		current = nextParent.Int64
	}

	if visited[current] {
		// Already handled the cycle case above; nothing more to do.
		return nil
	}
	// If we exhausted max depth without a cycle, log a warning.
	if len(visited) >= recomputeParentProgressMaxDepth {
		log.Printf("db: RecomputeParentProgress reached max depth (%d) at target %d — stopping", recomputeParentProgressMaxDepth, current)
	}
	return nil
}

// escapeLike escapes backslash, percent, and underscore in s so it is safe
// to embed in a SQLite LIKE pattern with ESCAPE '\'.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// statusToProgress maps a target status to a leaf-level progress value.
func statusToProgress(status string) float64 {
	switch status {
	case "done":
		return 1.0
	case "in_progress":
		return 0.5
	case "in_review":
		return 0.8
	case "blocked":
		return 0.2
	default: // todo, snoozed, dismissed
		return 0.0
	}
}

// SetTargetProgress stores an explicit progress (0..1) on one target and
// recomputes its parent's. A target with children has its progress
// re-derived from them on their next change; this is for leaves.
func (db *DB) SetTargetProgress(id int, progress float64) error {
	return setTargetProgressOn(db, id, progress)
}

// SetTargetProgressTx is SetTargetProgress inside the caller's transaction.
func (db *DB) SetTargetProgressTx(tx *sql.Tx, id int, progress float64) error {
	return setTargetProgressOn(tx, id, progress)
}

func setTargetProgressOn(q targetsQuerier, id int, progress float64) error {
	var parentID sql.NullInt64
	if err := q.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, id).Scan(&parentID); err != nil {
		return fmt.Errorf("loading target %d: %w", id, err)
	}
	if _, err := q.Exec(`UPDATE targets SET progress = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, progress, id); err != nil {
		return fmt.Errorf("setting target %d progress: %w", id, err)
	}
	if parentID.Valid {
		return recomputeParentProgressOn(q, parentID.Int64)
	}
	return nil
}
