package db

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// WorkbenchTargetInput is one item of a CreateWorkbenchTargetsTx batch. Its parent
// is an existing target of the same workbench (ParentID) or an earlier item of
// the same batch (BatchParent, 1-based; 0 = none) — never both — so a whole
// plan (feature → tasks → steps) lands in one call.
type WorkbenchTargetInput struct {
	Title       string
	Intent      string
	Priority    string // high | medium | low; "" = medium
	ParentID    sql.NullInt64
	BatchParent int
	Branch      string // the git branch carrying the work (board drift, PROJ-07); "" = none
	PR          string // the pull request, a number or URL; "" = none
	// FolderID is the workbench folder the work is in (spec 2026-11-18
	// §6.10); invalid = none (the home folder). A folder of another
	// workbench fails the item with ErrNotInWorkbench.
	FolderID sql.NullInt64
}

// CreateWorkbenchTargetsTx inserts items, in order, as targets of workbench
// workbenchID inside tx and returns their ids. Every item gets the board
// defaults: level custom, custom_label project (persisted, kept by the rename), period = the UTC day of
// creation, source chat, ownership mine, status todo, and priority medium
// unless the item sets one. The creation is recorded as actor's (status_actor,
// PROJ-06): ActorAgent for the agent's create_targets tool, ActorOwner for
// `watchtower workbench target add`. The first invalid item
// fails the call; the caller's transaction then rolls the whole batch back.
func (db *DB) CreateWorkbenchTargetsTx(tx *sql.Tx, workbenchID int64, actor string, items []WorkbenchTargetInput) ([]int64, error) {
	if actor != ActorAgent && actor != ActorOwner {
		return nil, fmt.Errorf("invalid creation actor %q", actor)
	}
	if err := requireWorkbench(tx, workbenchID); err != nil {
		return nil, err
	}
	day := time.Now().UTC().Format("2006-01-02")
	ids := make([]int64, 0, len(items))
	for i, it := range items {
		id, err := insertWorkbenchTarget(tx, workbenchID, day, actor, it, ids)
		if err != nil {
			return nil, fmt.Errorf("target %d of %d: %w", i+1, len(items), err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func insertWorkbenchTarget(tx *sql.Tx, workbenchID int64, day, actor string, it WorkbenchTargetInput, created []int64) (int64, error) {
	title := strings.TrimSpace(it.Title)
	if title == "" {
		return 0, errors.New("empty title")
	}
	priority := it.Priority
	if priority == "" {
		priority = "medium"
	}
	if !slices.Contains(TargetPriorities, priority) {
		return 0, fmt.Errorf("invalid priority %q", it.Priority)
	}
	parent, err := resolveWorkbenchParent(tx, workbenchID, it, created)
	if err != nil {
		return 0, err
	}
	if it.FolderID.Valid {
		if err := checkOwnedBy(tx, workbenchFolderOwnerQuery, "workbench folder", workbenchID, it.FolderID.Int64); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`INSERT INTO targets
		(text, intent, level, custom_label, period_start, period_end, parent_id,
		 status, priority, ownership, source_type, project_id, status_actor, branch, pr, workbench_folder_id)
		VALUES (?, ?, 'custom', 'project', ?, ?, ?, 'todo', ?, 'mine', 'chat', ?, ?, ?, ?, ?)`,
		title, strings.TrimSpace(it.Intent), day, day, parent, priority, workbenchID, actor,
		strings.TrimSpace(it.Branch), strings.TrimSpace(it.PR), it.FolderID)
	if err != nil {
		return 0, fmt.Errorf("inserting workbench target: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if parent.Valid {
		if err := recomputeParentProgressOn(tx, parent.Int64); err != nil {
			return 0, err
		}
	}
	if err := markGoalsDueOnParents(tx, parent); err != nil {
		return 0, err
	}
	return id, nil
}

func resolveWorkbenchParent(q targetsQuerier, workbenchID int64, it WorkbenchTargetInput, created []int64) (sql.NullInt64, error) {
	switch {
	case it.ParentID.Valid && it.BatchParent != 0:
		return sql.NullInt64{}, errors.New("parent_id and a batch parent are mutually exclusive")
	case it.BatchParent < 0 || it.BatchParent > len(created):
		return sql.NullInt64{}, fmt.Errorf("batch parent %d is not an earlier item of this batch", it.BatchParent)
	case it.BatchParent > 0:
		return sql.NullInt64{Int64: created[it.BatchParent-1], Valid: true}, nil
	case it.ParentID.Valid:
		return it.ParentID, checkTargetInWorkbench(q, workbenchID, it.ParentID.Int64)
	}
	return sql.NullInt64{}, nil
}
