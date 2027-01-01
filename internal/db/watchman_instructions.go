package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Watchman instructions (00211, tuning spec §2): the owner's own words for a
// handed session or target, and since 00221 the project goal of a
// workbench (scope 'workbench', ref_id = projects.id). Kept apart from
// watchman_arming so Take back keeps them (D7). Written by `watchman
// arm --instructions-file` and `watchman instruct` (the last write wins),
// a workbench goal also by a workbench merge (workbenchfolders) and the
// Desktop's Goal Save (a compare-and-set on the text it loaded). The twin reads them only for an
// armed scope (WATCHMAN-04), and they never lift a hard limit (WATCHMAN-01).

// WatchmanInstructionMaxRunes caps a stored instruction (after the trim).
const WatchmanInstructionMaxRunes = 2000

// WatchmanInstructionMaxBytes bounds the text the owner gives
// (ValidWatchmanInstruction); within it the stored text is clipped to
// WatchmanInstructionMaxRunes.
const WatchmanInstructionMaxBytes = 64 << 10

// WatchmanInstruction is one stored instruction.
type WatchmanInstruction struct {
	Scope     string // session | target | workbench
	RefID     int64
	Text      string
	UpdatedAt string // RFC 3339 UTC
}

// ValidWatchmanInstruction refuses a text as the owner gave it, before the
// trim and the clip. One over the bound is refused, not cut: a cut could leave
// only blanks, which would clear. A NUL is refused because the Desktop reads
// text up to its first one, so it would show (and re-save) a cut text. The
// Desktop Goal Save refuses the same input
// (`WatchmanInstructionQueries.saveWorkbenchText`, #2727).
func ValidWatchmanInstruction(text string) error {
	if len(text) > WatchmanInstructionMaxBytes {
		return fmt.Errorf("the instruction is over %d KiB; Watchman keeps at most %d characters", WatchmanInstructionMaxBytes>>10, WatchmanInstructionMaxRunes)
	}
	if strings.ContainsRune(text, 0) {
		return errors.New("the instruction contains a NUL character")
	}
	return nil
}

// ClipWatchmanInstruction trims text and clips it to
// WatchmanInstructionMaxRunes runes (trimmed again after the clip).
func ClipWatchmanInstruction(text string) string {
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > WatchmanInstructionMaxRunes {
		text = strings.TrimSpace(string(r[:WatchmanInstructionMaxRunes]))
	}
	return text
}

// SetWatchmanInstruction stores the scope's text, trimmed and clipped; an
// empty text deletes the row.
func (db *DB) SetWatchmanInstruction(scope string, refID int64, text string) error {
	return db.WithTx(func(tx *sql.Tx) error { return SetWatchmanInstructionTx(tx, scope, refID, text) })
}

// SetWatchmanInstructionTx is SetWatchmanInstruction inside tx (`watchman
// arm` writes it with the arming row). A workbench goal of a bench that is
// not there (merged or deleted) is refused with ErrWorkbenchNotFound and
// nothing written: the check runs in tx, so a merge that committed before
// it is seen (spec #2727 §2). The last write wins.
func SetWatchmanInstructionTx(tx *sql.Tx, scope string, refID int64, text string) error {
	text = ClipWatchmanInstruction(text)
	var err error
	if scope == "workbench" {
		var exists bool
		if err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)`, refID).Scan(&exists); err != nil {
			return fmt.Errorf("reading workbench %d: %w", refID, err)
		}
		if !exists {
			return fmt.Errorf("workbench %d: %w", refID, ErrWorkbenchNotFound)
		}
	}
	if text == "" {
		_, err = tx.Exec(`DELETE FROM watchman_instructions WHERE scope = ? AND ref_id = ?`, scope, refID)
	} else {
		_, err = tx.Exec(`INSERT INTO watchman_instructions (scope, ref_id, text, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(scope, ref_id) DO UPDATE SET text = excluded.text, updated_at = excluded.updated_at`,
			scope, refID, text, time.Now().UTC().Format(time.RFC3339))
	}
	if err != nil {
		return fmt.Errorf("setting watchman instruction of %s %d: %w", scope, refID, err)
	}
	return nil
}

// WatchmanInstruction is the scope's stored text; "" when there is none.
func (db *DB) WatchmanInstruction(scope string, refID int64) (string, error) {
	return WatchmanInstructionText(db, scope, refID)
}

// WatchmanInstructionText is WatchmanInstruction through q (a *DB or a
// caller's transaction).
func WatchmanInstructionText(q Querier, scope string, refID int64) (string, error) {
	var text string
	err := q.QueryRowContext(context.Background(), `SELECT text FROM watchman_instructions WHERE scope = ? AND ref_id = ?`, scope, refID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading watchman instruction of %s %d: %w", scope, refID, err)
	}
	return text, nil
}

// WatchmanSessionInstructionTexts maps every session with a stored
// instruction to its text, in one read (`watchman status`).
func (db *DB) WatchmanSessionInstructionTexts() (map[int64]string, error) {
	rows, err := db.Query(`SELECT ref_id, text FROM watchman_instructions WHERE scope = 'session'`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman session instructions: %w", err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, fmt.Errorf("scanning watchman session instruction: %w", err)
		}
		out[id] = text
	}
	return out, rows.Err()
}

// WatchmanSessionInstructions is the text of the armed target covering
// sessionID (the oldest-armed one whose subtree holds the session's ticket,
// as WatchmanSessionsUnderArmedTargets picks; "" when none covers it or it
// has no text) and the session's own text. A session being deleted reads
// no target text (PROJ-17). For a session covered through its parent both
// come from its covering session, and its own text is added after them.
func (db *DB) WatchmanSessionInstructions(sessionID int64) (target, session string, err error) {
	var own string
	err = db.QueryRow(`
		WITH RECURSIVE sub(root, id) AS (
			SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT sub.root, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		), `+coveredCTE(watchmanArmingTable)+`,
		at(id) AS (SELECT COALESCE((SELECT via FROM covered WHERE id = ?1), ?1)),
		cover AS (
			SELECT sub.root AS root FROM terminal_sessions ts
			JOIN sub ON ts.target_id = sub.id
			JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
			WHERE ts.id = (SELECT id FROM at) AND ts.`+NotDeletingSQL+`
			ORDER BY a.armed_at, sub.root LIMIT 1
		)
		SELECT
			COALESCE((SELECT i.text FROM watchman_instructions i JOIN cover ON i.scope = 'target' AND i.ref_id = cover.root), ''),
			COALESCE((SELECT text FROM watchman_instructions WHERE scope = 'session' AND ref_id = (SELECT id FROM at) AND ref_id <> ?1), ''),
			COALESCE((SELECT text FROM watchman_instructions WHERE scope = 'session' AND ref_id = ?1), '')`,
		sessionID).Scan(&target, &session, &own)
	if err != nil {
		return "", "", fmt.Errorf("reading watchman instructions of session %d: %w", sessionID, err)
	}
	if session != "" && own != "" {
		return target, session + "\n" + own, nil
	}
	return target, session + own, nil
}

// WatchmanProjectInstruction is the project goal of sessionID: the
// workbench text of the workbench its folder belongs to, else (a session
// with no folder) of the session row's project; "" when there is none, and
// for a session being deleted (PROJ-17). A read apart from
// WatchmanSessionInstructions, so its failure never loses the target and
// session texts.
func (db *DB) WatchmanProjectInstruction(sessionID int64) (string, error) {
	var text string
	err := db.QueryRow(`
		SELECT i.text FROM terminal_sessions ts
		LEFT JOIN workbench_folders wf ON wf.id = ts.workbench_folder_id
		JOIN watchman_instructions i ON i.scope = 'workbench' AND i.ref_id = COALESCE(wf.workbench_id, ts.project_id)
		WHERE ts.id = ? AND ts.`+NotDeletingSQL, sessionID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the watchman project goal of session %d: %w", sessionID, err)
	}
	return text, nil
}

// PruneWatchmanInstructions removes the instructions whose session, target
// or workbench is gone (a session being deleted counts as gone); n is how
// many went. A finished session keeps its text until its row goes.
func (db *DB) PruneWatchmanInstructions() (n int64, err error) {
	res, err := db.Exec(`DELETE FROM watchman_instructions WHERE
		(scope = 'session' AND NOT EXISTS (SELECT 1 FROM terminal_sessions ts
			WHERE ts.id = watchman_instructions.ref_id AND ts.` + NotDeletingSQL + `))
		OR (scope = 'target' AND NOT EXISTS (SELECT 1 FROM targets t WHERE t.id = watchman_instructions.ref_id))
		OR (scope = 'workbench' AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = watchman_instructions.ref_id))`)
	if err != nil {
		return 0, fmt.Errorf("pruning watchman instructions: %w", err)
	}
	return res.RowsAffected()
}

// ArmWatchmanSet arms every row (ArmWatchman each: a row already there keeps
// its armed_at) and, when text is not nil, sets each row's instruction to
// it — all in one transaction, so a failure on any row arms nothing and
// changes no text. A nil text keeps the stored instructions. Every session
// this newly arms (directly or under a target) loses its stall row, so a
// Take back and a re-arm before the daemon's prune starts its stall count
// afresh. inserted reports whether any row was new.
func (db *DB) ArmWatchmanSet(rows []WatchmanArming, text *string) (inserted bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) (err error) {
		inserted, err = ArmWatchmanSetTx(tx, rows, text)
		return err
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

// ArmWatchmanSetTx is ArmWatchmanSet inside tx. A session armed by it, by
// its own row or through a target, loses the Undo copy of an earlier Take
// back.
func ArmWatchmanSetTx(tx *sql.Tx, rows []WatchmanArming, text *string) (inserted bool, err error) {
	before, err := armedSessionIDs(tx)
	if err != nil {
		return false, err
	}
	for _, a := range rows {
		ins, err := armWatchman(tx, a)
		if err != nil {
			return false, err
		}
		inserted = inserted || ins
		// Its own row: the session may be armed through a target already.
		if a.Scope == "session" {
			if _, err := TakeWatchmanTakebackTx(tx, a.RefID); err != nil {
				return false, err
			}
		}
		if text != nil {
			if err := SetWatchmanInstructionTx(tx, a.Scope, a.RefID, *text); err != nil {
				return false, err
			}
		}
	}
	if !inserted {
		return false, nil
	}
	after, err := armedSessionIDs(tx)
	if err != nil {
		return false, err
	}
	for id := range after {
		if before[id] {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM watchman_stalls WHERE session_id = ?`, id); err != nil {
			return false, fmt.Errorf("clearing the watchman stall of session %d: %w", id, err)
		}
		if _, err := TakeWatchmanTakebackTx(tx, id); err != nil {
			return false, err
		}
	}
	return true, nil
}

// WatchmanArmedSessionIDsTx is the set of sessions the twin acts for now,
// read inside tx.
func WatchmanArmedSessionIDsTx(tx *sql.Tx) (map[int64]bool, error) { return armedSessionIDs(tx) }

// armedSessionIDs is the set of sessions the twin acts for now (the arming
// rule of armedSessionsFrom), read inside tx.
func armedSessionIDs(tx *sql.Tx) (map[int64]bool, error) {
	//nolint:gosec // G202: armedSessionsFrom is a constant query over constant names and the agent kinds; every value is a bound arg.
	rows, err := tx.Query(`SELECT id FROM (` + armedSessionsFrom() + `)`)
	if err != nil {
		return nil, fmt.Errorf("listing the armed sessions: %w", err)
	}
	defer rows.Close()
	ids := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("listing the armed sessions: %w", err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the armed sessions: %w", err)
	}
	return ids, nil
}
