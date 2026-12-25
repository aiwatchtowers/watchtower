package db

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/agentkind"
)

// The heartbeat of a session whose hooks a plugin of ours runs
// (agentkind.Descriptor.HookPlugin): agent_cwd_at. A run clears it when it
// starts and marks itself (`workbench run-started`, StartHookPluginRun); the
// first state hook of that run whose plugin has its pre-tool guard (its hello,
// or the state that overtook it) sets it again.
// NULL is a plugin that did not load, did not get the guard registered, or
// did not report yet: nothing would check the session's tool calls,
// so Watchman does not take it (SilentHookPlugin).

// StartHookPluginRun marks a new run of row id, at the time at. Its one
// caller is the run itself, before its agent starts: the session host keeps
// one live run per row, so a launch it refused never gets here and the live
// run's state stays, and the mark is before every hook of the run. The previous
// run's heartbeat and state go, and a late hook of that run brings neither
// back (the run mark, agent_turns' since). The state goes, stamp included
// (MarkTerminalAgentRun's stamp would vouch for one nobody reports), so the
// run's first state is a change with its own time, not a repeat of the last
// run's. The folder path stays. An error when no row was marked: it is gone or
// being deleted, runs another conversation than sessionID now (Start fresh
// replaced it), or its kind has no plugin of ours.
func (db *DB) StartHookPluginRun(id int64, sessionID string, at time.Time) error {
	res, err := db.Exec(`UPDATE terminal_sessions SET agent_turns = json_object('since', ?), agent_cwd_at = NULL,
		agent_state = NULL, agent_state_at = NULL, agent_failed_at = NULL, agent_error = '',
		agent_turn_end = NULL, agent_tool_run = 0,
		agent_background = NULL, agent_background_at = NULL, agent_background_shells = NULL,
		chat_question = NULL, chat_question_at = NULL,
		agent_watch_issue = NULL, agent_watch_issue_at = NULL
		WHERE id = ? AND agent_session_id = ? AND `+NotDeletingSQL+` AND kind IN `+agentkind.SQLHookPlugins(),
		at.UTC().Format(agentStateAtLayout), id, sessionID)
	if err != nil {
		return fmt.Errorf("marking the launch of terminal session %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("marking the launch of terminal session %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("terminal session %d is gone or no longer runs this conversation", id)
	}
	return nil
}

// RecordHookPluginHeartbeat records the first hook of the run: the plugin of
// workbench workbenchID's row id, running conversation sessionID, reported
// itself. cwd is its folder ("" keeps the stored one). It writes no state, and
// nothing for a hook of an earlier run or when the heartbeat is there.
func (db *DB) RecordHookPluginHeartbeat(id, workbenchID int64, sessionID string, at time.Time, cwd string) error {
	stamp := at.UTC().Format(agentStateAtLayout)
	if _, err := db.Exec(`UPDATE terminal_sessions SET agent_cwd = COALESCE(NULLIF(?, ''), agent_cwd), agent_cwd_at = ?
		WHERE id = ? AND project_id = ? AND kind IN `+agentkind.SQLHookPlugins()+` AND agent_session_id = ?
		  AND agent_cwd_at IS NULL AND COALESCE(`+runStartExpr+` <= ?, 1)`,
		cwd, stamp, id, workbenchID, sessionID, stamp); err != nil {
		return fmt.Errorf("recording the plugin heartbeat of terminal session %d: %w", id, err)
	}
	return nil
}

// MarkHookPluginLost records that the plugin of row id's run lost its events
// for good at the time at: whether the agent is idle or waits at a dialog is
// not known any more. The mark (EventsLost), not the state beside it, holds
// every line of Watchtower's and tells the owner why; the row reads `working`
// so that what reads the state alone takes it for no turn's end. A hook still
// under way may write its state over that one, never clear the mark: only the
// next run does (StartHookPluginRun). Nothing for a report of an earlier run or
// of another conversation: that run is over.
func (db *DB) MarkHookPluginLost(id, workbenchID int64, sessionID string, at time.Time) error {
	stamp := at.UTC().Format(agentStateAtLayout)
	if _, err := db.Exec(`UPDATE terminal_sessions SET agent_state = 'working', agent_tool_run = 0,
		agent_state_at = CASE WHEN agent_state_at GLOB '`+agentStateAtGlob+`' AND agent_state_at > ? THEN agent_state_at ELSE ? END,
		agent_failed_at = NULL, agent_error = '', agent_watch_issue = ?, agent_watch_issue_at = ?
		WHERE id = ? AND project_id = ? AND agent_session_id = ? AND `+NotDeletingSQL+` AND kind IN `+agentkind.SQLHookPlugins()+`
		  AND COALESCE(`+runStartExpr+` <= ?, 1)`,
		stamp, stamp, WatchIssueUnreadable, stamp, id, workbenchID, sessionID, stamp); err != nil {
		return fmt.Errorf("recording the lost events of terminal session %d: %w", id, err)
	}
	return nil
}

// SilentHookPlugin reports whether session id's hooks come from a plugin of
// ours that has not reported since the session's last launch, with its kind.
// False for a session that is gone or being deleted (no arming path takes
// one), and for any other agent.
func SilentHookPlugin(ctx context.Context, q Querier, id int64) (kind agentkind.Kind, silent bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT kind FROM terminal_sessions
		WHERE id = ? AND agent_cwd_at IS NULL AND `+NotDeletingSQL+` AND kind IN `+agentkind.SQLHookPlugins(), id)
	if err != nil {
		return "", false, fmt.Errorf("reading the plugin heartbeat of session %d: %w", id, err)
	}
	defer rows.Close()
	if rows.Next() {
		silent = true
		if err := rows.Scan(&kind); err != nil {
			return "", false, fmt.Errorf("reading the plugin heartbeat of session %d: %w", id, err)
		}
	}
	return kind, silent, rows.Err()
}
