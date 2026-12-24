package db

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/agentkind"
)

// The heartbeat of a session whose hooks a plugin of ours runs
// (agentkind.Descriptor.HookPlugin): agent_cwd_at. A launch clears it and
// marks the run; the plugin's first state hook of that run (its hello, or
// the state that overtook it) sets it again. NULL is a plugin that did not
// load, or did not report yet: nothing would check the session's tool calls,
// so Watchman does not take it (SilentHookPlugin).

// StartHookPluginRun marks a launch of row id, at the time at: the previous run's
// heartbeat goes, and a late hook of that run brings none back (the run mark,
// agent_turns' since). Nothing for a kind without the plugin. The state
// stays: it is older than the run, so no reader trusts it.
func (db *DB) StartHookPluginRun(id int64, at time.Time) error {
	if _, err := db.Exec(`UPDATE terminal_sessions SET agent_turns = json_object('since', ?), agent_cwd_at = NULL
		WHERE id = ? AND kind IN `+agentkind.SQLHookPlugins(),
		at.UTC().Format(agentStateAtLayout), id); err != nil {
		return fmt.Errorf("marking the launch of terminal session %d: %w", id, err)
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
