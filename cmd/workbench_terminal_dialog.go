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
// request itself is stored at once and holds lines. The Mac card waits the
// same time (SessionControl.terminalDialogDelay). It must stay well under
// stateHookBudget: the approval's write has what is left of it.
const terminalDialogDelay = 3 * time.Second

// terminalDialogPause waits the delay out; a var for tests.
var terminalDialogPause = time.Sleep

// terminalDialogOf is the dialog in's call may draw.
func terminalDialogOf(rowID, workbenchID int64, in hookEvent, at time.Time) db.TerminalDialog {
	summary, clipped := permissionSummary(in.ToolName, in.ToolInput)
	return db.TerminalDialog{SessionRowID: rowID, WorkbenchID: workbenchID, SessionID: in.SessionID,
		CallID: in.ToolUseID, ToolName: in.ToolName, Summary: summary, SummaryClipped: clipped,
		At: at.Truncate(time.Millisecond)}
}

// openTerminalDialog records the start of a call that may draw a terminal
// dialog: the request pending at once, then — terminalDialogDelay after the
// call's start, holding no lock — `approval` stamped with that start, which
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
	if in.AgentID == "" && row.TurnEnd.Valid &&
		toolCallTurn(in.TranscriptPath, in.ToolUseID, row.TurnEnd.Int64) == toolCallBeforeStop {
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
// belong to is over. Read first, so the common case never waits for the
// write lock.
func closeTerminalDialogs(database *db.DB, row *db.TerminalSession, at time.Time, lock hookLockWait) error {
	open, err := database.HasTerminalDialog(row.ID)
	if err != nil || !open {
		return err
	}
	return lock.write(database, func() error { return database.CloseTerminalDialogs(row.ID, at) })
}

// overTerminalDialogs runs a turn end's state write between two closes of the
// session's dialogs: the first keeps a delayed `approval` from landing over
// the state, the second closes a request whose hook ran in between.
func overTerminalDialogs(database *db.DB, row *db.TerminalSession, at time.Time, lock hookLockWait, write func() error) error {
	return errors.Join(closeTerminalDialogs(database, row, at, lock), write(), closeTerminalDialogs(database, row, at, lock))
}
