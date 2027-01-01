package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Watchman goals (00224, watchman mode spec §1). internal/watchmangoal owns
// the goal and its criteria; here are the Undo copy of a Take back, the
// goal board's read (it shares the arming rule) and the upkeep's prunes.

// WatchmanTakebackKeep is how long a Take back can be undone: the toast's
// 8 s and a 30 s grace.
const WatchmanTakebackKeep = 38 * time.Second

// WatchmanTakeback is what a Take back of a session deleted: its own arming
// row and the rows of the sessions it replaced.
type WatchmanTakeback struct {
	Scope   string
	RefID   int64
	ArmedBy string // "" = the session had no own row, only Replaced went
	TakenAt time.Time
	// ReplacedBy is the own row's link to the session that replaced it.
	ReplacedBy int64
	// Replaced are the rows ReleaseReplacedSessionsTx deleted with it.
	Replaced []WatchmanReplaced
}

// SaveWatchmanTakebackTx stores sessionID's Undo copy; a second one replaces
// the first. The own row's link is an entry of the replaced column that names
// the session itself.
func SaveWatchmanTakebackTx(tx *sql.Tx, sessionID int64, b WatchmanTakeback) error {
	replaced := []byte("[]")
	var err error
	rows := slices.Clone(b.Replaced)
	if b.ReplacedBy != 0 {
		rows = append(rows, WatchmanReplaced{SessionID: sessionID, ArmedBy: b.ArmedBy, ReplacedBy: b.ReplacedBy})
	}
	if len(rows) > 0 {
		replaced, err = json.Marshal(rows)
	}
	if err == nil {
		_, err = tx.Exec(`INSERT INTO watchman_takebacks (session_id, scope, ref_id, armed_by, taken_at, replaced) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id) DO UPDATE SET scope = excluded.scope, ref_id = excluded.ref_id,
				armed_by = excluded.armed_by, taken_at = excluded.taken_at, replaced = excluded.replaced`,
			sessionID, b.Scope, b.RefID, b.ArmedBy, wmNanoTime(b.TakenAt), string(replaced))
	}
	if err != nil {
		return fmt.Errorf("keeping the take back of session %d: %w", sessionID, err)
	}
	return nil
}

// TakeWatchmanTakebackTx deletes sessionID's Undo copy and returns it; nil
// when there is none.
func TakeWatchmanTakebackTx(tx *sql.Tx, sessionID int64) (*WatchmanTakeback, error) {
	var b WatchmanTakeback
	var at, replaced string
	err := tx.QueryRow(`DELETE FROM watchman_takebacks WHERE session_id = ? RETURNING scope, ref_id, armed_by, taken_at, replaced`,
		sessionID).Scan(&b.Scope, &b.RefID, &b.ArmedBy, &at, &replaced)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(replaced), &b.Replaced)
	}
	if err == nil {
		b.TakenAt, err = time.Parse(time.RFC3339Nano, at)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the take back of session %d: %w", sessionID, err)
	}
	if i := slices.IndexFunc(b.Replaced, func(r WatchmanReplaced) bool { return r.SessionID == sessionID }); i >= 0 {
		b.ReplacedBy = b.Replaced[i].ReplacedBy
		b.Replaced = slices.Delete(b.Replaced, i, i+1)
	}
	return &b, nil
}

// PruneWatchmanTakebacks removes the Undo copies past WatchmanTakebackKeep
// at now; n is how many went.
func (db *DB) PruneWatchmanTakebacks(now time.Time) (n int64, err error) {
	res, err := db.Exec(`DELETE FROM watchman_takebacks WHERE taken_at < ?`, wmNanoTime(now.Add(-WatchmanTakebackKeep)))
	if err != nil {
		return 0, fmt.Errorf("pruning watchman take backs: %w", err)
	}
	return res.RowsAffected()
}

// PruneWatchmanCriterionEvents removes the events of goals that are gone
// (their target was deleted); n is how many went.
func (db *DB) PruneWatchmanCriterionEvents() (n int64, err error) {
	res, err := db.Exec(`DELETE FROM watchman_criterion_events
		WHERE NOT EXISTS (SELECT 1 FROM watchman_goals g WHERE g.target_id = watchman_criterion_events.target_id)`)
	if err != nil {
		return 0, fmt.Errorf("pruning watchman criterion events: %w", err)
	}
	return res.RowsAffected()
}

// WatchmanGoalContextType is chat_conversations.context_type of a target's
// Watchman chat; context_id is the target id. The chat goes with its target
// (trigger targets_watchman_chat_ad).
const WatchmanGoalContextType = "watchman_goal"

// WatchmanGoalSession is one live session Watchman acts for under a goal.
type WatchmanGoalSession struct {
	ID, WorkbenchID int64
	Title           string
	// Through is the session it is covered through (the nearest above it that
	// is covered in its own right); 0 = covered in its own right. Watchman may
	// message and answer a session with Through set, never restart, stop or
	// close it, and it counts in no total of the goal.
	Through int64
}

// WatchmanGoalSessionsTx lists the live sessions Watchman covers for the goal
// of targetID, by id: those on targetID or a target under it, and the covered
// sub-sessions of those at any depth, whatever their own target.
func WatchmanGoalSessionsTx(tx *sql.Tx, targetID int64) ([]WatchmanGoalSession, error) {
	rows, err := tx.Query(armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+`, tree(id) AS (
			SELECT ?
			UNION
			SELECT t.id FROM targets t JOIN tree ON t.parent_id = tree.id
		), goal(id, project_id) AS (
			SELECT covered.id, covered.project_id FROM covered JOIN terminal_sessions g ON g.id = covered.id
			WHERE g.target_id IN (SELECT id FROM tree)
			UNION
			SELECT c.id, c.project_id FROM goal JOIN terminal_sessions c ON c.parent_session_id = goal.id AND c.project_id = goal.project_id
			WHERE c.id IN (SELECT id FROM covered)
		)
		SELECT ts.id, ts.project_id, ts.title, CASE WHEN covered.via = covered.id THEN 0 ELSE covered.via END
		FROM goal JOIN covered ON covered.id = goal.id JOIN terminal_sessions ts ON ts.id = goal.id
		WHERE ts.finished_at IS NULL AND ts.`+NotDeletingSQL+`
		ORDER BY ts.id`, targetID)
	if err != nil {
		return nil, fmt.Errorf("listing the armed sessions of target %d: %w", targetID, err)
	}
	defer rows.Close()
	var out []WatchmanGoalSession
	for rows.Next() {
		var s WatchmanGoalSession
		if err := rows.Scan(&s.ID, &s.WorkbenchID, &s.Title, &s.Through); err != nil {
			return nil, fmt.Errorf("listing the armed sessions of target %d: %w", targetID, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the armed sessions of target %d: %w", targetID, err)
	}
	return out, nil
}

// WatchmanGoalFacts is one goal of a workbench with what its board state is
// made of.
type WatchmanGoalFacts struct {
	TargetID             int64
	Goal                 string
	Revision, Met, Total int
	JudgeFailures        int
	Reached              bool
	Blocked              bool    // the target or one under it is held (TargetHeldSQL)
	Learning             bool    // Watchman is still learning the workbench (as WatchmanStillLearning)
	Sessions             []int64 // the sessions Watchman has in their own right on the target or one under it, by id
}

// WatchmanGoalBoard lists workbenchID's goals by target id, in one query.
func (db *DB) WatchmanGoalBoard(ctx context.Context, workbenchID int64) ([]WatchmanGoalFacts, error) {
	rows, err := db.QueryContext(ctx, `
		WITH RECURSIVE tree(root, id) AS (
			SELECT g.target_id, g.target_id FROM watchman_goals g JOIN targets t ON t.id = g.target_id WHERE t.project_id = ?1
			UNION
			SELECT tree.root, t.id FROM targets t JOIN tree ON t.parent_id = tree.id
		),
		armed AS MATERIALIZED (SELECT id, target_id FROM (`+ownArmedSessionsFrom()+`))
		SELECT g.target_id, g.goal, g.revision,
			(SELECT COUNT(*) FROM watchman_criteria c WHERE c.target_id = g.target_id AND c.verdict = 'met'),
			(SELECT COUNT(*) FROM watchman_criteria c WHERE c.target_id = g.target_id),
			g.judge_failures, g.reached_at IS NOT NULL,
			EXISTS (SELECT 1 FROM tree JOIN targets t ON t.id = tree.id WHERE tree.root = g.target_id AND `+TargetHeldSQL("t")+`),
			NOT EXISTS (SELECT 1 FROM watchman_workbenches w WHERE w.workbench_id = ?1 AND NOT `+WatchmanLearningSQL("w")+`),
			(SELECT json_group_array(id) FROM (SELECT armed.id AS id FROM armed JOIN tree ON tree.id = armed.target_id
				WHERE tree.root = g.target_id ORDER BY armed.id))
		FROM watchman_goals g JOIN targets gt ON gt.id = g.target_id
		WHERE gt.project_id = ?1 ORDER BY g.target_id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading the watchman goals of workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	var out []WatchmanGoalFacts
	for rows.Next() {
		var g WatchmanGoalFacts
		var sessions string
		err := rows.Scan(&g.TargetID, &g.Goal, &g.Revision, &g.Met, &g.Total, &g.JudgeFailures, &g.Reached, &g.Blocked, &g.Learning, &sessions)
		if err == nil {
			err = json.Unmarshal([]byte(sessions), &g.Sessions)
		}
		if err != nil {
			return nil, fmt.Errorf("reading the watchman goals of workbench %d: %w", workbenchID, err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the watchman goals of workbench %d: %w", workbenchID, err)
	}
	return out, nil
}
