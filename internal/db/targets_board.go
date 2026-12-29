package db

import (
	"database/sql"
	"errors"
	"fmt"
)

// ErrParentOtherBoard is returned when a parent and its child would live on
// different boards — the personal board (project_id NULL) or a workbench's.
var ErrParentOtherBoard = errors.New("a parent and its child must be on the same board")

// ErrParentCycle is returned when a new parent is the target itself or one of
// its descendants (board #186).
var ErrParentCycle = errors.New("a target cannot be nested under itself or its own sub-target")

// ErrNotPersonalTarget is returned when a personal-board operation meets a
// target that lives on a workbench board (project_id set).
var ErrNotPersonalTarget = errors.New("not a personal target")

func boardName(workbenchID sql.NullInt64) string {
	if !workbenchID.Valid {
		return "the personal board"
	}
	return fmt.Sprintf("workbench %d's board", workbenchID.Int64)
}

func sameBoard(a, b sql.NullInt64) bool {
	return a.Valid == b.Valid && (!a.Valid || a.Int64 == b.Int64)
}

// checkParentBoard refuses parentID when it is on a different board than a
// child on workbenchID. A missing parent is left to the foreign key.
func checkParentBoard(q targetsQuerier, parentID, workbenchID sql.NullInt64) error {
	if !parentID.Valid {
		return nil
	}
	var parentWorkbench sql.NullInt64
	err := q.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, parentID.Int64).Scan(&parentWorkbench)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking parent target #%d: %w", parentID.Int64, err)
	}
	if !sameBoard(parentWorkbench, workbenchID) {
		return fmt.Errorf("parent target #%d is on %s, the child on %s: %w",
			parentID.Int64, boardName(parentWorkbench), boardName(workbenchID), ErrParentOtherBoard)
	}
	return nil
}

// checkChildrenBoard refuses moving target id to workbenchID while any of its
// children stays on another board.
func checkChildrenBoard(q targetsQuerier, id int64, workbenchID sql.NullInt64) error {
	var child int64
	err := q.QueryRow(`SELECT id FROM targets WHERE parent_id = ? AND project_id IS NOT ? LIMIT 1`,
		id, workbenchID).Scan(&child)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking children of target #%d: %w", id, err)
	}
	return fmt.Errorf("target #%d would move to %s but its child #%d stays behind: %w",
		id, boardName(workbenchID), child, ErrParentOtherBoard)
}

// CheckParentCycle is checkParentCycle on the pool, for a caller that
// validates a move before its write transaction (update_target's Scope).
func (db *DB) CheckParentCycle(id int64, parentID sql.NullInt64) error {
	return checkParentCycle(db, id, parentID)
}

// checkParentCycle refuses parentID when it is id itself or one of id's
// descendants: it walks up from parentID by id, and UNION drops an id already
// seen, so the walk ends at the root or, on a row already in a cycle, once
// round the cycle.
//
// Dual path: Swift TargetQueries.checkParentCycle (WatchtowerCore).
func checkParentCycle(q targetsQuerier, id int64, parentID sql.NullInt64) error {
	if !parentID.Valid {
		return nil
	}
	var cycle bool
	err := q.QueryRow(`WITH RECURSIVE up(id) AS (
			SELECT ?1
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT EXISTS (SELECT 1 FROM up WHERE id = ?2)`, parentID.Int64, id).Scan(&cycle)
	if err != nil {
		return fmt.Errorf("checking the ancestors of target #%d: %w", parentID.Int64, err)
	}
	if cycle {
		return fmt.Errorf("target #%d under #%d: %w", id, parentID.Int64, ErrParentCycle)
	}
	return nil
}

// checkPersonalTarget refuses id when it is missing (sql.ErrNoRows) or lives
// on a workbench board (ErrNotPersonalTarget).
func checkPersonalTarget(q targetsQuerier, id int64) error {
	var workbenchID sql.NullInt64
	err := q.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, id).Scan(&workbenchID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("target #%d does not exist: %w", id, err)
	case err != nil:
		return fmt.Errorf("checking target #%d: %w", id, err)
	case workbenchID.Valid:
		return fmt.Errorf("target #%d is on a workbench board: %w", id, ErrNotPersonalTarget)
	}
	return nil
}

// reparentTargetOn sets id's parent_id to parent and recomputes the old and
// the new parent's progress on q; an unchanged parent writes nothing. The
// caller has already validated the board and the cycle rules.
func reparentTargetOn(q targetsQuerier, id int64, parent sql.NullInt64) error {
	var oldParent sql.NullInt64
	if err := q.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, id).Scan(&oldParent); err != nil {
		return fmt.Errorf("loading target %d's parent: %w", id, err)
	}
	if parent == oldParent {
		return nil
	}
	if _, err := q.Exec(`UPDATE targets SET parent_id = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, parent, id); err != nil {
		return fmt.Errorf("moving target %d: %w", id, err)
	}
	if err := markGoalsDueOnParents(q, oldParent, parent); err != nil {
		return err
	}
	for _, p := range []sql.NullInt64{oldParent, parent} {
		if p.Valid {
			if err := recomputeParentProgressOn(q, p.Int64); err != nil {
				return err
			}
		}
	}
	return nil
}
