package cmd

import (
	"errors"
	"fmt"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
)

// codexWatchBusy is how long a watch's statement waits for another
// process's write lock: the watch ticks every 2 s, so a busy tick is
// simply the next one's work.
const codexWatchBusy = 2 * time.Second

// openCodexWatchStore opens the database a hosted codex launch names for
// its rollout watch (spec 2026-11-05 §3.5, decision C): the existing file
// only, no migration (the app migrated it before the launch; a host binary
// older or newer than the schema must never migrate it), and refused when
// the file has no watch columns yet. The host logs its error, so the error
// carries no path (FILES-01): the open's own, which names the file, is a
// fingerprint.
func openCodexWatchStore(dbPath string) (sessionhost.CodexWatchStore, error) {
	d, err := openWatchDB(dbPath, "agent_watch_issue", "agent_watch_issue_at")
	if err != nil {
		return nil, err
	}
	return &sessionhost.DBWatchStore{DB: d, Record: recordCodexPull}, nil
}

// openPluginWatchStore opens the database a launch names for its plugin watch
// (sessionhost/pluginwatch.go), under openCodexWatchStore's rules.
func openPluginWatchStore(dbPath string) (sessionhost.PluginWatchStore, error) {
	d, err := openWatchDB(dbPath, "hook_plugin_at", "held_prompt")
	if err != nil {
		return nil, err
	}
	return d, nil
}

// openWatchDB opens dbPath for a watch that needs these columns of
// terminal_sessions.
func openWatchDB(dbPath string, columns ...string) (*db.DB, error) {
	d, err := db.OpenExistingRW(dbPath, codexWatchBusy)
	if err != nil {
		return nil, logredact.Errorf("opening the database: %s", logredact.Text(err.Error()))
	}
	ok, err := d.HasColumns("terminal_sessions", columns...)
	if err != nil {
		_ = d.Close()
		return nil, logredact.Errorf("reading the watch columns: %s", logredact.Text(err.Error()))
	}
	if !ok {
		_ = d.Close()
		return nil, errors.New("the database has no watch columns yet")
	}
	return d, nil
}

// recordCodexPull writes a turn the rollout pull read, through the pull
// reader of the row's kind (an error for a kind with none: every caller
// checked it), (board #959,
// ask #499 option A) through the hooks' own path: a failed turn is the
// StopFailure's write (`waiting` with agent_failed_at and the
// codex_error_info), an aborted one the Interrupt's plain `waiting`.
// Both replace working and take the rollout line's time. Only the host's
// corroborated failure of the pending approval turn may replace approval.
// A concurrent new turn wins; the bridge still writes only over working.
// No hook closes the tool calls of an aborted turn either, so that is done
// here, whatever the state write decides, and before it: a close that failed
// leaves the row `working`, so the next tick reads the turn again and tries
// both; done twice it closes nothing more.
func recordCodexPull(database *db.DB, row db.CodexWatchRow, turn sessionfeed.Turn) error {
	if turn.At.IsZero() {
		return nil
	}
	if turn.Aborted {
		if err := closeAbortedTools(database, row.ID, row.SessionID, turn.At); err != nil {
			return err
		}
	}
	puller, ok := sessionagent.PullerOf(row.Kind)
	if !ok {
		return fmt.Errorf("terminal session %d: kind %q has no pulled turn ends", row.ID, row.Kind)
	}
	ev, ok := puller.Event(row.SessionID, turn)
	if !ok {
		return nil
	}
	write := agentStateWrite{state: agentStateWaiting, onlyFrom: agentStateWorking, at: turn.At}
	if turn.Aborted && sessionagent.CapsOf(row.Kind).PullEndsApproval() {
		// Esc, in the agent's permission dialog too: the abort is the only
		// signal, so it ends a stored `working` or `approval` — whatever
		// the watch's snapshot said (a hook may have moved working →
		// approval since), in one guarded UPDATE. recordAgentState's time
		// guard keeps the order: a hook newer than the abort wins.
		write.turn.orFromApproval = true
		return recordAgentEvent(database, row.ID, row.WorkbenchID, ev, write)
	}
	if row.State == agentStateApproval {
		if !turn.Failed || row.ApprovalTurnID == "" || row.ApprovalTurnID != turn.TurnID {
			return nil
		}
		write.onlyFrom, write.turn.failedApproval = agentStateApproval, &row
	}
	return recordAgentEvent(database, row.ID, row.WorkbenchID, ev, write)
}

// closeAbortedTools closes the calls row id's conversation opened before
// at; a file without the column has none.
func closeAbortedTools(database *db.DB, id int64, conversation string, at time.Time) error {
	ok, err := database.HasColumns("terminal_sessions", "agent_open_tools")
	if err != nil || !ok {
		return err
	}
	return database.ApplyToolChange(id, db.ToolChange{Op: db.ToolCloseConversation, Conversation: conversation}, at)
}
