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
	// StartedForHim: an agent, an automation or Watchman started the session, so
	// its first prompt may not be the owner's.
	StartedForHim bool
	// StartPromptHash is sessionfeed.PromptHash of the prompt it was started with
	// when somebody else wrote that; "" = the owner did, or it was not recorded.
	StartPromptHash string
	// Current is the agent's own id of the session's current conversation.
	Current string
	// StateAt is the agent's last report; zero = none.
	StateAt time.Time
}

// ownerTurnRunning reports whether agent_state state is a running turn.
func ownerTurnRunning(state string) bool { return state == "working" || state == "approval" }

// ownerSinceCTE opens a query with since(session_id, handed_over): the earliest
// hand-over of each covered session, of it or a covered one above it, or of a
// target at or above theirs. only narrows it to some of the covered sessions.
func ownerSinceCTE(only string) string {
	return armedTargetsCTE(watchmanArmingTable) + `, ` + coveredCTE(watchmanArmingTable) + `,
	chain(session_id, id, project_id) AS (
		SELECT id AS session_id, id, project_id FROM covered ` + only + `
		UNION
		SELECT chain.session_id, covered.id, covered.project_id FROM chain JOIN terminal_sessions c ON c.id = chain.id AND c.` + NotDeletingSQL + `
		JOIN covered ON covered.id = c.parent_session_id AND covered.project_id = chain.project_id
	), above(session_id, id) AS (
		SELECT chain.session_id, ts.target_id FROM chain JOIN terminal_sessions ts ON ts.id = chain.id AND ts.` + NotDeletingSQL + ` WHERE ts.target_id IS NOT NULL
		UNION
		SELECT above.session_id, t.parent_id FROM above JOIN targets t ON t.id = above.id WHERE t.parent_id IS NOT NULL
	), since(session_id, handed_over) AS (
		SELECT over.session_id, MIN(arming.armed_at)
		FROM (SELECT session_id, id, 'session' AS scope FROM chain UNION ALL SELECT session_id, id, 'target' FROM above) over
		JOIN ` + watchmanArmingTable + ` arming ON arming.scope = over.scope AND arming.ref_id = over.id
		GROUP BY over.session_id
	)`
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
	if err := db.QueryRowContext(ctx, `SELECT parent_session_id IS NOT NULL OR automation_run_id IS NOT NULL OR start_prompt_sha256 IS NOT NULL
			OR EXISTS (SELECT 1 FROM watchman_starts s WHERE s.session_id = ts.id), COALESCE(start_prompt_sha256, '')
		FROM terminal_sessions ts WHERE ts.id = ?`, id).Scan(&n.StartedForHim, &n.StartPromptHash); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if n.GoalTargets, err = goalsOver(ctx, db, ts.TargetID); err != nil {
		return nil, err
	}
	var since sql.NullString
	if err := db.QueryRowContext(ctx, ownerSinceCTE(`WHERE id = ?1`)+` SELECT MIN(handed_over) FROM since`, id).Scan(&since); err != nil {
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
	// HandedOver is the hand-over as it is now (OwnerSessionNow.Since), Since
	// the one its lines were read with; zero = not saved yet.
	HandedOver, Since time.Time
}

// OwnerSaveStates lists every session Watchman covers, finished ones too, by
// id.
func (db *DB) OwnerSaveStates(ctx context.Context) ([]OwnerSaveState, error) {
	rows, err := db.QueryContext(ctx, ownerSinceCTE("")+`
		SELECT ts.id, COALESCE(ts.agent_state, ''), COALESCE(ts.agent_state_at, ''), COALESCE(ts.finished_at, ''), COALESCE(ts.agent_session_id, ''),
			COALESCE(s.saved_at, ''), COALESCE(s.conversations, '{}'), COALESCE(since.handed_over, ''), COALESCE(s.since, '')
		FROM (SELECT DISTINCT id FROM covered) c JOIN terminal_sessions ts ON ts.id = c.id AND ts.`+NotDeletingSQL+`
		LEFT JOIN since ON since.session_id = ts.id
		LEFT JOIN watchman_owner_sessions s ON s.session_id = ts.id ORDER BY ts.id`)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions whose owner's lines are kept: %w", err)
	}
	defer rows.Close()
	var out []OwnerSaveState
	for rows.Next() {
		var s OwnerSaveState
		var state, stateAt, finishedAt, savedAt, conversations, handedOver, since string
		if err := rows.Scan(&s.SessionID, &state, &stateAt, &finishedAt, &s.Current, &savedAt, &conversations, &handedOver, &since); err != nil {
			return nil, fmt.Errorf("listing the sessions whose owner's lines are kept: %w", err)
		}
		s.Working = ownerTurnRunning(state)
		// A time or a list that does not parse reads as "never": the session is
		// saved again, and its own read tells what is wrong with it.
		s.StateAt, _ = wmParseOptTime(stateAt)
		s.FinishedAt, _ = wmParseOptTime(finishedAt)
		s.SavedAt, _ = wmParseOptTime(savedAt)
		s.HandedOver, _ = wmParseOptTime(handedOver)
		s.Since, _ = wmParseOptTime(since)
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
