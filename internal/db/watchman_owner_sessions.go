package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// OwnerSessionNow is what the reader of the owner's lines needs to know of a
// session as it is now.
type OwnerSessionNow struct {
	// OwnerSession has the session's place only: its id, workbench, title,
	// target, parent and the goals over it.
	OwnerSession
	// Since is the hand-over that covers the session, the earliest one when
	// several do; zero = Watchman does not cover it.
	Since time.Time
	// Ran: an agent was launched in it more than once, or reported.
	Ran bool
	// Reported: the agent reported a turn since its process or conversation last
	// started; that start alone sets StateAt and no state.
	Reported bool
	// Working: a turn is running, one that waits for an approval included.
	Working bool
	// Current is the agent's own id of the session's current conversation.
	Current string
	// StateAt is the agent's last report; zero = none.
	StateAt time.Time
}

// ownerTurnRunning reports whether agent_state state is a running turn.
func ownerTurnRunning(state string) bool { return state == "working" || state == "approval" }

// ownerSinceSQL is the earliest hand-over of session ?1: of the session or a
// covered one above it, or of a target at or above theirs. NULL = not covered.
func ownerSinceSQL() string {
	return armedTargetsCTE(watchmanArmingTable) + `, ` + coveredCTE(watchmanArmingTable) + `,
	chain(id, project_id) AS (
		SELECT id, project_id FROM covered WHERE id = ?1
		UNION
		SELECT covered.id, covered.project_id FROM chain JOIN terminal_sessions c ON c.id = chain.id AND c.` + NotDeletingSQL + `
		JOIN covered ON covered.id = c.parent_session_id AND covered.project_id = chain.project_id
	), above(id) AS (
		SELECT ts.target_id FROM chain JOIN terminal_sessions ts ON ts.id = chain.id AND ts.` + NotDeletingSQL + ` WHERE ts.target_id IS NOT NULL
		UNION
		SELECT t.parent_id FROM above JOIN targets t ON t.id = above.id WHERE t.parent_id IS NOT NULL
	)
	SELECT MIN(armed_at) FROM ` + watchmanArmingTable + `
	WHERE (scope = 'session' AND ref_id IN (SELECT id FROM chain)) OR (scope = 'target' AND ref_id IN (SELECT id FROM above))`
}

// OwnerSessionNow reads session id; nil when its row is gone. A session that
// is being deleted is read too, as one that is not covered.
func (db *DB) OwnerSessionNow(ctx context.Context, id int64) (*OwnerSessionNow, error) {
	n, err := db.ownerSessionNow(ctx, id)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading session %d for its owner's lines: %w", id, err)
	}
	return n, nil
}

func (db *DB) ownerSessionNow(ctx context.Context, id int64) (*OwnerSessionNow, error) {
	ts, err := db.GetTerminalSession(id)
	if err != nil {
		return nil, err
	}
	n := &OwnerSessionNow{
		OwnerSession: OwnerSession{SessionID: id, WorkbenchID: ts.WorkbenchID.Int64, Title: ts.Title, TargetID: ts.TargetID, ParentSessionID: ts.ParentSessionID.Int64},
		Reported:     ts.AgentState.Valid,
		Working:      ownerTurnRunning(ts.AgentState.String), Current: ts.AgentSessionID.String, StateAt: ts.AgentStateAt,
	}
	// The first launch of a row Go started has generation 0. What counts as
	// "ran" here may be more than did: a transcript missing then is a failure,
	// never "no lines".
	n.Ran = ts.AgentState.Valid || ts.TurnEnd.Valid || ts.Finished
	if !n.Ran {
		err := db.QueryRowContext(ctx, `SELECT launch_gen > 0 OR finish_summary <> '' FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, id).Scan(&n.Ran)
		if errors.Is(err, sql.ErrNoRows) { // being deleted
			n.Ran = true
		} else if err != nil {
			return nil, err
		}
	}
	if n.GoalTargets, err = goalsOver(ctx, db, ts.TargetID); err != nil {
		return nil, err
	}
	var since sql.NullString
	if err := db.QueryRowContext(ctx, ownerSinceSQL(), id).Scan(&since); err != nil {
		return nil, err
	}
	if n.Since, err = wmParseOptTime(since.String); err != nil {
		return nil, err
	}
	return n, nil
}

// goalsOver lists the targets with a goal at or above target, nearest first.
func goalsOver(ctx context.Context, q Querier, target int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, watchmanUpCTE+` SELECT up.id FROM up JOIN watchman_goals g ON g.target_id = up.id ORDER BY up.depth`, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// OwnerSaveState is what tells whether a covered session's lines are to be
// saved again.
type OwnerSaveState struct {
	SessionID           int64
	Current             string // the agent's own id of the current conversation
	Working             bool
	StateAt, FinishedAt time.Time // zero = never
	SavedAt             time.Time // zero = not saved yet
	// Unfinished: the current conversation was read while a turn ran in it.
	Unfinished bool
}

// OwnerSaveStates lists every session Watchman covers, finished ones too, by
// id.
func (db *DB) OwnerSaveStates(ctx context.Context) ([]OwnerSaveState, error) {
	rows, err := db.QueryContext(ctx, armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+`
		SELECT ts.id, COALESCE(ts.agent_state, ''), COALESCE(ts.agent_state_at, ''), COALESCE(ts.finished_at, ''), COALESCE(ts.agent_session_id, ''),
			COALESCE(s.saved_at, ''), COALESCE(s.conversations, '{}')
		FROM (SELECT DISTINCT id FROM covered) c JOIN terminal_sessions ts ON ts.id = c.id AND ts.`+NotDeletingSQL+`
		LEFT JOIN watchman_owner_sessions s ON s.session_id = ts.id ORDER BY ts.id`)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions whose owner's lines are kept: %w", err)
	}
	defer rows.Close()
	var out []OwnerSaveState
	for rows.Next() {
		var s OwnerSaveState
		var state, stateAt, finishedAt, savedAt, conversations string
		if err := rows.Scan(&s.SessionID, &state, &stateAt, &finishedAt, &s.Current, &savedAt, &conversations); err != nil {
			return nil, fmt.Errorf("listing the sessions whose owner's lines are kept: %w", err)
		}
		s.Working = ownerTurnRunning(state)
		// A time or a list that does not parse reads as "never": the session is
		// saved again, and its own read tells what is wrong with it.
		s.StateAt, _ = wmParseOptTime(stateAt)
		s.FinishedAt, _ = wmParseOptTime(finishedAt)
		s.SavedAt, _ = wmParseOptTime(savedAt)
		var convs map[string]OwnerConversation
		if json.Unmarshal([]byte(conversations), &convs) != nil {
			s.SavedAt = time.Time{}
		}
		c, known := convs[s.Current]
		s.Unfinished = known && !c.Complete && c.GoneAt.IsZero()
		out = append(out, s)
	}
	return out, rows.Err()
}
