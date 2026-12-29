package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// hookAgentFlag selects the agent a workbench hook runs for. `--agent codex`
// replaces `--workbench N` on every Codex hook command: the Codex hook lines
// are the same in every folder (one trust key per event), so the workbench
// comes from the terminal row at hook time (spec 2026-10-12 §4.2, §6.1).
const hookAgentFlag = "agent"

// errAgentWithWorkbench is the usage error for a hook given both an id flag
// and --agent.
var errAgentWithWorkbench = errors.New("--agent codex replaces --" + workbenchFlag + ": give one of them")

// addHookAgentFlag registers --agent on a workbench hook command.
func addHookAgentFlag(cmd *cobra.Command, v *string) {
	cmd.Flags().StringVar(v, hookAgentFlag, "",
		"run as a Codex hook (codex; the workbench comes from "+terminalSessionEnv+", instead of --"+workbenchFlag+")")
}

// resolveCodexHookRow is the terminal_sessions row of kind a launch hook
// (Codex's) runs in, named by the terminal env var (read through env); the row gives its
// own workbench. ok is false, with a nil error, when the hook has no row to
// act on: no or an unparsable variable, a deleted row, a row of another kind
// or without a workbench. err is a database read failure.
func resolveCodexHookRow(d *db.DB, env func(string) string, kind agentkind.Kind) (db.TerminalSession, bool, error) {
	raw := strings.TrimSpace(env(terminalSessionEnv))
	if raw == "" {
		return db.TerminalSession{}, false, nil
	}
	rowID, ok := positiveRowID(raw)
	if !ok { // not a row id of ours: no row to act on
		return db.TerminalSession{}, false, nil
	}
	row, err := sessionagent.LoadSession(d, rowID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return db.TerminalSession{}, false, nil
	}
	if err != nil {
		return db.TerminalSession{}, false, err
	}
	if row.Kind != string(kind) || !row.WorkbenchID.Valid || row.WorkbenchID.Int64 <= 0 {
		return db.TerminalSession{}, false, nil
	}
	return *row, true, nil
}

// positiveRowID is raw as a terminal row id; false when it is not a
// positive integer.
func positiveRowID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

// noteForeignCodexSession writes one stderr line when a Codex hook on row
// is dropped because the row stores another session id (spec I6: a stale or
// foreign start, a nested codex): which row, both ids, and what was dropped.
// Silent when the row has no id yet, the payload carries none, or the ids
// match.
func noteForeignCodexSession(w io.Writer, row db.TerminalSession, incoming, what string) {
	stored := row.AgentSessionID.String
	if !row.AgentSessionID.Valid || stored == "" || incoming == "" || incoming == stored {
		return
	}
	fmt.Fprintf(w, "watchtower: %s %s ignored: terminal session %d stores session %s, the hook came from session %s\n",
		row.Kind, what, row.ID, stored, briefClip(incoming, 40))
}

// codexHookRow opens the database with open and resolves the Codex row the
// hook runs in. Without the terminal env var nothing is opened. ok is false
// when there is no row to act on, the database stays closed then; a failure
// is one stderr line prefixed with what, and the hook still exits 0 (spec
// I3: a Codex hook never fails a turn).
func codexHookRow(h harness.Harness, stderr io.Writer, what string, open func() (*db.DB, error)) (database *db.DB, row db.TerminalSession, ok bool) {
	database, row, ok, _ = lookUpHookRow(h, stderr, what, open)
	return database, row, ok
}

// lookUpHookRow is codexHookRow that also says why there is no row: unread,
// the database could not be read, after its line; else the hook has none.
func lookUpHookRow(h harness.Harness, stderr io.Writer, what string, open func() (*db.DB, error)) (database *db.DB, row db.TerminalSession, ok, unread bool) {
	if strings.TrimSpace(os.Getenv(terminalSessionEnv)) == "" {
		return nil, db.TerminalSession{}, false, false
	}
	database, err := open()
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: %s: %s\n", what, hookErrorText(err))
		return nil, db.TerminalSession{}, false, true
	}
	row, ok, err = resolveCodexHookRow(database, os.Getenv, agentkind.Kind(h.ID()))
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: %s: %v\n", what, err)
	}
	if !ok {
		_ = database.Close()
		return nil, db.TerminalSession{}, false, err != nil
	}
	return database, row, true, false
}

// openHookDB opens the database the way the state hooks do (migrating it
// when needed).
func openHookDB() (*db.DB, error) {
	_, database, err := openJiraCmdDB()
	return database, err
}

// readLaunchHook resolves the Codex row a state, Stop or ask-guard hook runs
// in, then reads its event (at most limit bytes, waiting at most wait). It
// records nothing: the Codex event mapping (spec §6.3, §6.4) consumes the
// row and event it returns. ok is false when there is no row or no event; a
// real failure is one stderr line prefixed with what.
func readLaunchHook(h harness.Harness, stdin io.Reader, stderr io.Writer, what string, wait time.Duration, limit int64,
	open func() (*db.DB, error)) (row db.TerminalSession, ev hookEvent, ok bool) {
	return readLaunchHookLook(h, stdin, stderr, what, wait, limit, open, nil, nil)
}

// readLaunchHookLook is readLaunchHook with one more read (look) on the
// database it opened for the row, so the caller opens none of its own for it.
// With the row unread, unrecorded, when the agent has one, gets the event: what it says of the tool
// calls must not be lost (keepToolChange).
func readLaunchHookLook(h harness.Harness, stdin io.Reader, stderr io.Writer, what string, wait time.Duration, limit int64,
	open func() (*db.DB, error), look func(*db.DB, db.TerminalSession), unrecorded func(hookEvent)) (row db.TerminalSession, ev hookEvent, ok bool) {
	database, row, ok, unread := lookUpHookRow(h, stderr, what, open)
	if !ok && (!unread || unrecorded == nil) {
		return db.TerminalSession{}, hookEvent{}, false
	}
	if ok {
		if look != nil {
			look(database, row)
		}
		_ = database.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	ev, err := readHookEvent(ctx, stdin, limit, h)
	cancel()
	if err != nil {
		if !errors.Is(err, io.EOF) {
			fmt.Fprintf(stderr, "watchtower: %s: reading the hook input: %v\n", what, err)
		}
		return db.TerminalSession{}, hookEvent{}, false
	}
	if !ok {
		unrecorded(ev)
	}
	return row, ev, ok
}
