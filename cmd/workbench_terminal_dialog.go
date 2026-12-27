package cmd

import (
	"errors"
	"time"

	"watchtower/internal/db"
)

// Terminal dialogs (#3700): Claude Code draws the computer-use tools' own
// dialogs with no PermissionRequest hook, so the call's tool hooks are what
// says one may be open. internal/db/terminal_dialogs.go names every writer of
// the request row and who wins.

// terminalDialogDelay is how long such a call runs before the session shows
// Needs approval: it can return with no dialog at all (already granted,
// another session holds computer use, no such app), measured 0.4 to 3 s. The
// request itself is stored before that wait, after the event's state write and
// the ledger, and holds lines. The Mac card waits the
// same time (SessionControl.terminalDialogDelay). It must stay well under
// stateHookBudget: the approval's write has what is left of it.
const terminalDialogDelay = 3 * time.Second

// terminalDialogPause waits the delay out; a var for tests.
var terminalDialogPause = time.Sleep

// terminalDialogOf is the dialog in's call may draw.
func terminalDialogOf(rowID, workbenchID int64, in hookEvent, at time.Time) db.TerminalDialog {
	summary, clipped := permissionSummary(in.ToolName, in.ToolInput)
	return db.TerminalDialog{SessionRowID: rowID, WorkbenchID: workbenchID, SessionID: in.SessionID,
		CallID: in.ToolUseID, AgentID: in.AgentID, ToolName: in.ToolName, Summary: summary, SummaryClipped: clipped,
		At: at.Truncate(time.Millisecond)}
}

// openTerminalDialog records the start of a call that may draw a terminal
// dialog, after the event's own state write and the ledger: the request
// pending, then — terminalDialogDelay after the call's start, holding no lock —
// `approval` stamped with that start, which
// lands only while the request is still pending (db.AgentOrder.Dialog). A
// call the transcript places before the session's stored turn end opens
// nothing. A hook killed in the pause leaves the request pending with the
// state unchanged: lines are held, and the call's result or the turn's end
// closes it.
func openTerminalDialog(database *db.DB, rowID, workbenchID int64, in hookEvent, at time.Time, lock hookLockWait) error {
	row, err := hookSessionRow(database, rowID, workbenchID, in.SessionID)
	if row == nil || err != nil {
		return err
	}
	if in.AgentID == "" && callOfEndedTurn(row, in.TranscriptPath, in.ToolUseID) {
		return nil
	}
	d := terminalDialogOf(rowID, workbenchID, in, at)
	var id int64
	if err := lock.write(database, func() error {
		id, err = database.OpenTerminalDialog(d)
		return err
	}); err != nil || id == 0 {
		return err
	}
	if left := at.Add(terminalDialogDelay).Sub(hookNow()); left > 0 {
		terminalDialogPause(left)
	}
	return lock.write(database, func() error {
		_, err := setTerminalAgentState(database, rowID, workbenchID, in.SessionID, agentStateApproval, d.At, "", nil,
			false, db.AgentOrder{Dialog: id})
		return err
	})
}

// endTerminalDialog ends the dialog of in's call: it returned, whatever the
// answer was. It runs before the event's state write, which an open dialog
// holds back.
func endTerminalDialog(database *db.DB, rowID, workbenchID int64, in hookEvent, at time.Time, lock hookLockWait) error {
	d := terminalDialogOf(rowID, workbenchID, in, at)
	return lock.write(database, func() error { return database.EndTerminalDialog(d) })
}

// closeTerminalDialogs closes row's dialogs opened up to at: the turn they
// belong to is over. The dialogs of the subagents runs names (nil = none) stay
// and are returned; so does any opened since the read, a running subagent's
// among them. Read first, so the common case never waits for the write lock.
func closeTerminalDialogs(database *db.DB, row *db.TerminalSession, at time.Time, runs func(agentID string) bool,
	lock hookLockWait) (kept []db.OpenDialog, err error) {
	open, err := database.OpenTerminalDialogs(row.ID)
	if err != nil {
		return nil, err
	}
	var over []db.OpenDialog
	for _, d := range open {
		if runs != nil && d.AgentID != "" && runs(d.AgentID) {
			kept = append(kept, d)
		} else {
			over = append(over, d)
		}
	}
	if len(over) == 0 {
		return kept, nil
	}
	return kept, lock.write(database, func() error { return database.CloseTerminalDialogs(row.ID, over, at) })
}

// overTerminalDialogs runs a turn end's state write between two closes of the
// session's dialogs: the first keeps a delayed `approval` from landing over
// the state, the second closes a request whose hook ran in between. A Stop
// or a StopFailure (runs: runningSubagents, subagentsPastAFailure) keeps the
// dialogs of the background subagents that work on: they are still on the
// screen, so Needs approval comes back over the `waiting`, stamped at.
func overTerminalDialogs(database *db.DB, row *db.TerminalSession, at time.Time, runs func(agentID string) bool,
	lock hookLockWait, write func() error) error {
	_, before := closeTerminalDialogs(database, row, at, runs, lock)
	stateErr := write()
	kept, after := closeTerminalDialogs(database, row, at, runs, lock)
	return errors.Join(before, stateErr, after, showKeptDialog(database, row, kept, at, lock))
}

// showKeptDialog writes `approval` for the first of kept that is past
// terminalDialogDelay and still open. A younger one's own hook has not written
// yet and lands over the `waiting` by itself.
func showKeptDialog(database *db.DB, row *db.TerminalSession, kept []db.OpenDialog, at time.Time, lock hookLockWait) error {
	for _, d := range kept {
		if hookNow().Sub(d.At) < terminalDialogDelay {
			continue
		}
		var shown bool
		if err := lock.write(database, func() (err error) {
			shown, err = setTerminalAgentState(database, row.ID, row.WorkbenchID.Int64, row.ClaudeSessionID.String,
				agentStateApproval, at, "", nil, false, db.AgentOrder{Dialog: d.ID})
			return err
		}); err != nil || shown {
			return err
		}
	}
	return nil
}

// runningSubagents says which subagents a Stop's task list has at work: one it
// lists, or one launched under such, whose turn has not ended. The dialog of
// any other (a foreground one the owner stopped with Esc) is over.
func runningSubagents(tasks backgroundTasks, turns db.AgentTurns, parents agentParents) func(agentID string) bool {
	listed := map[string]bool{}
	for _, task := range tasks.List {
		if task.Type == "subagent" {
			listed[task.ID] = true
		}
	}
	return func(id string) bool {
		return !turns.Closed(id) && (listed[id] || launchedUnder(id, listed, parents))
	}
}

// subagentsPastAFailure says which subagents a StopFailure leaves at work: any
// whose turn has not ended, since its input lists no background tasks. A
// foreground subagent cannot be one: the main agent waits for it and makes no
// request that could fail. When the turns cannot be read every subagent's
// dialog stays: its own result or the next turn end closes it.
func subagentsPastAFailure(database *db.DB, rowID int64) (func(agentID string) bool, error) {
	turns, err := readTerminalAgentTurns(database, rowID)
	return func(id string) bool { return !turns.Closed(id) }, err
}
