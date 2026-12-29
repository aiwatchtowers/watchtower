package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
)

// The transaction-scoped writes of the personal target tools
// (internal/tools personal_targets.go): an agent's create, update and delete
// of a personal target (project_id NULL), each applied in one transaction.

// GetTargetByIDTx is GetTargetByID read inside tx. A missing target is
// sql.ErrNoRows wrapped.
func (db *DB) GetTargetByIDTx(tx *sql.Tx, id int64) (*Target, error) {
	t, err := scanTarget(tx.QueryRow(`SELECT `+targetSelectCols+` FROM targets WHERE id = ?`, id))
	if err != nil {
		return nil, fmt.Errorf("getting target %d: %w", id, err)
	}
	return t, nil
}

// PersonalItemSourcePrefix starts the source_id (source_type 'chat') of a
// create_personal_targets item. It is outside "action:" on purpose: the hub
// journal remaps "action:<id>" sources and an older build refuses any tail
// it does not know as a malformed batch, while it ships this one as plain
// text.
const PersonalItemSourcePrefix = "personal_targets:"

// PersonalItemSourceID is the source_id of item i of the
// create_personal_targets proposal proposalID (the random UUID its stored
// args carry): "personal_targets:<proposalID>:<i>". The args ship unchanged
// to every host and the UUID is made once at propose, so the source names
// one proposal's item on any host — unlike a row id, which each host gives
// its own. proposalID must be non-empty.
func PersonalItemSourceID(proposalID string, i int) string {
	return PersonalItemSourcePrefix + proposalID + ":" + strconv.Itoa(i)
}

// PersonalItemsForProposalTx reads, inside tx, the targets proposal
// proposalID already created among its first n items (PersonalItemSourceID),
// by item index; empty when it created none — a reclaimed apply whose first
// run committed finds them all, as that run wrote them in one transaction.
// The caller's write transaction (BEGIN IMMEDIATE) and Apply's executing
// claim keep two applies from both missing them.
func (db *DB) PersonalItemsForProposalTx(tx *sql.Tx, proposalID string, n int) (map[int]int64, error) {
	out := map[int]int64{}
	if proposalID == "" || n <= 0 {
		return out, nil
	}
	sources := make([]string, n)
	index := make(map[string]int, n)
	for i := range n {
		src := PersonalItemSourceID(proposalID, i)
		sources[i], index[src] = src, i
	}
	list, err := json.Marshal(sources)
	if err != nil {
		return nil, fmt.Errorf("reading the targets of proposal %s: %w", proposalID, err)
	}
	rows, err := tx.Query(`SELECT id, source_id FROM targets WHERE source_type = 'chat'
		AND source_id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return nil, fmt.Errorf("reading the targets of proposal %s: %w", proposalID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var src string
		if err := rows.Scan(&id, &src); err != nil {
			return nil, fmt.Errorf("reading the targets of proposal %s: %w", proposalID, err)
		}
		out[index[src]] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the targets of proposal %s: %w", proposalID, err)
	}
	return out, nil
}

// CreatePersonalTargetTx inserts t as a personal target (its WorkbenchID is
// ignored: the row is written with project_id NULL) inside tx. A parent must
// exist (sql.ErrNoRows wrapped) and be a personal target
// (ErrNotPersonalTarget); a closed parent is allowed. The parent's progress
// is recomputed in tx, as CreateTarget does.
func (db *DB) CreatePersonalTargetTx(tx *sql.Tx, t Target) (int64, error) {
	t = withTargetDefaults(t)
	t.WorkbenchID = sql.NullInt64{}
	if t.ParentID.Valid {
		if err := checkPersonalTarget(tx, t.ParentID.Int64); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`INSERT INTO targets
		(text, intent, level, custom_label, period_start, period_end, parent_id,
		 status, priority, ownership, ball_on, due_date, snooze_until, blocking,
		 tags, sub_items, notes, progress, source_type, source_id, ai_level_confidence, project_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
		t.Text, t.Intent, t.Level, t.CustomLabel, t.PeriodStart, t.PeriodEnd, t.ParentID,
		t.Status, t.Priority, t.Ownership, t.BallOn, t.DueDate, t.SnoozeUntil, t.Blocking,
		t.Tags, t.SubItems, t.Notes, statusToProgress(t.Status), t.SourceType, t.SourceID, t.AILevelConfidence,
	)
	if err != nil {
		return 0, fmt.Errorf("inserting personal target: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("reading the new personal target's id: %w", err)
	}
	if t.ParentID.Valid {
		if err := recomputeParentProgressOn(tx, t.ParentID.Int64); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// SetTargetDueTx sets only a target's due date ("" clears it) inside tx.
func (db *DB) SetTargetDueTx(tx *sql.Tx, id int64, due string) error {
	if _, err := tx.Exec(`UPDATE targets SET due_date = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, due, id); err != nil {
		return fmt.Errorf("updating target %d due date: %w", id, err)
	}
	return nil
}

// SetTargetTagsTx sets only a target's tags (a JSON array of strings) inside
// tx.
func (db *DB) SetTargetTagsTx(tx *sql.Tx, id int64, tagsJSON string) error {
	if _, err := tx.Exec(`UPDATE targets SET tags = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, tagsJSON, id); err != nil {
		return fmt.Errorf("updating target %d tags: %w", id, err)
	}
	return nil
}

// TargetChildIDsTx is the ids of id's direct sub-targets, ascending, read in
// tx — the set a delete moves to the top level.
func (db *DB) TargetChildIDsTx(tx *sql.Tx, id int64) ([]int64, error) {
	return targetChildIDs(tx, id)
}

// TargetChildIDs is TargetChildIDsTx on the pool.
func (db *DB) TargetChildIDs(id int64) ([]int64, error) {
	return targetChildIDs(db, id)
}

func targetChildIDs(q interface {
	Query(query string, args ...any) (*sql.Rows, error)
}, id int64) ([]int64, error) {
	rows, err := q.Query(`SELECT id FROM targets WHERE parent_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("reading target %d's sub-targets: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("reading target %d's sub-targets: %w", id, err)
		}
		ids = append(ids, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading target %d's sub-targets: %w", id, err)
	}
	return ids, nil
}

// TargetWatchmanChatCount is the number of Watchman chats of target id —
// the chats a delete of the target takes with it (trigger
// targets_watchman_chat_ad).
func (db *DB) TargetWatchmanChatCount(id int64) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)`,
		WatchmanGoalContextType, id).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting target %d's Watchman chats: %w", id, err)
	}
	return n, nil
}

// DeleteTargetTx is DeleteTargetChats inside the caller's transaction: it
// deletes target id (its sub-targets move to the top level, ON DELETE SET
// NULL), recomputes its parent's progress, and answers the Watchman chats
// the delete took (trigger targets_watchman_chat_ad). A missing target is
// sql.ErrNoRows wrapped, so the caller never commits a delete that removed
// nothing.
func (db *DB) DeleteTargetTx(tx *sql.Tx, id int64) (chats []int64, err error) {
	var parentID sql.NullInt64
	if err := tx.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, id).Scan(&parentID); err != nil {
		return nil, fmt.Errorf("deleting target %d: %w", id, err)
	}
	chats, err = deleteTargetOn(tx, id, parentID)
	if err != nil {
		return nil, err
	}
	if parentID.Valid {
		if err := recomputeParentProgressOn(tx, parentID.Int64); err != nil {
			return nil, fmt.Errorf("deleting target %d: recomputing its parent's progress: %w", id, err)
		}
	}
	return chats, nil
}

// deleteTargetOn reads target id's Watchman chats, deletes the target in tx
// and makes the judge due for the goals over parent, its parent: the target
// and, by ON DELETE SET NULL, its sub-targets left them. The parent's rollup
// is the caller's.
func deleteTargetOn(tx *sql.Tx, id int64, parent sql.NullInt64) (chats []int64, err error) {
	rows, err := tx.Query(`SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)`,
		WatchmanGoalContextType, id)
	if err != nil {
		return nil, fmt.Errorf("deleting target %d: reading its chats: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("deleting target %d: reading its chats: %w", id, err)
		}
		chats = append(chats, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deleting target %d: reading its chats: %w", id, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("deleting target %d: reading its chats: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM targets WHERE id = ?`, id); err != nil {
		return nil, fmt.Errorf("deleting target %d: %w", id, err)
	}
	if err := markGoalsDueOnParents(tx, parent); err != nil {
		return nil, fmt.Errorf("deleting target %d: %w", id, err)
	}
	return chats, nil
}
