package cmd

// The two forms of `workbench cleanup` over the processes that hold a
// session's worktrees (#2999): the read-only listing (--processes) and the
// stop of the listed ones the owner confirmed (--stop-process).

import (
	"context"
	"fmt"
	"io"
	"strings"

	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionhost"
)

// cleanupSessionReads is systemSessionReads; a var for the tests.
var cleanupSessionReads = systemSessionReads

// systemSessionReads are the sources that say whose a process is: the live
// runs of the session hosts and a process's environment, scoped to the
// database that was opened (dbPath), so another workspace's session is never
// taken for this one's.
func systemSessionReads(dbPath string) *sessioncleanup.SessionReads {
	return &sessioncleanup.SessionReads{
		Scope: sessionhost.Scope(dbPath),
		Env:   sessioncleanup.ProcessEnvSession,
		Runs: func(ctx context.Context) ([]sessionhost.HostRun, error) {
			primary, err := sessionhost.DefaultSocket()
			if err != nil {
				return nil, fmt.Errorf("finding the session host: %w", err)
			}
			return sessionhost.LiveRuns(ctx, primary)
		},
	}
}

// checkProcessFlags: the listing and the stop are of one session, never an
// automatic cleanup's (checkSweepFlags refuses a sweep), and a stop applies
// no named items. A key that is not one is refused before anything is read
// or signalled. That they are refused inside a terminal session is
// checkCallerScope's.
func checkProcessFlags(f cleanupFlags, sessionGiven bool) error {
	stops := len(f.stopProcesses) > 0
	switch {
	case !f.processes && !stops:
		return nil
	case f.processes && stops:
		return usageError("--processes only lists and --stop-process stops: they do not go together")
	case f.sweep:
		return usageError("--processes and --stop-process are of one session: drop --sweep")
	case f.automatic:
		return usageError("only the owner lists or stops processes: drop --automatic")
	case stops && !f.apply:
		return usageError("--stop-process needs --apply")
	case stops && len(f.items) > 0:
		return usageError("--stop-process goes with an apply of the whole session: drop --item")
	case !f.processes:
		return checkProcessKeys(f.stopProcesses)
	case f.apply:
		return usageError("--processes only lists: drop --apply")
	case f.stream:
		return usageError("--processes prints one JSON object: drop --stream")
	case !f.json:
		return usageError("--processes needs --json")
	case !sessionGiven:
		return usageError("--processes needs --session")
	}
	return nil
}

func checkProcessKeys(keys []string) error {
	for _, key := range keys {
		if _, _, err := sessioncleanup.ParseProcessKey(key); err != nil {
			// The flag names the source, not the package.
			return usageError("--stop-process: %s", strings.TrimPrefix(err.Error(), "session cleanup: "))
		}
	}
	return nil
}

// writeCleanupHolders prints the listing as JSON, all of it or nothing.
func writeCleanupHolders(ctx context.Context, w io.Writer, deps sessioncleanup.Deps, req sessioncleanup.Request) error {
	list, err := sessioncleanup.Holders(ctx, deps, req)
	if err != nil {
		return cleanupFailure(err)
	}
	return writeJSON(w, list)
}

// printStoppedProcesses prints one line per confirmed process:
// "survived process zsh (pid 5410)".
func printStoppedProcesses(w io.Writer, stopped []sessioncleanup.StoppedProcess) {
	for _, s := range stopped {
		name := "process"
		if s.Name != "" { // "" = it was gone before the stop
			name += " " + s.Name
		}
		line := fmt.Sprintf("  %-8s %s (pid %d)", s.Outcome, name, s.PID)
		if s.Error != "" {
			line += " (error: " + s.Error + ")"
		}
		fmt.Fprintln(w, line)
	}
}
