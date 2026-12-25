package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionstart"
)

// sessionCleanupPass is the daemon's automatic session-cleanup pass (board
// #2131): sessioncleanup.AutoRun over the daemon's database, with the
// session host's live runs of this workspace and each repository's cleanup
// lock only tried — the session applies, then the repository pass over the
// repositories of every workbench's folders (#2402). It logs a line only
// when a session's apply or a repository's pass removed something or
// failed, or the pass failed. The repository pass keeps its pending
// branches in the workspace's data directory and its rotation in memory,
// one for the daemon process (#2414 items 1, 2). Last, it removes the
// launch files of sessions no row names any more (launchFilesPass).
func sessionCleanupPass(cfg *config.Config, database *db.DB, port *sessionstart.Port, logger *log.Logger) func(context.Context) {
	rotation := &sessioncleanup.PassRotation{}
	dbPath := cfg.DBPath() // database's own, whatever the config says later
	return func(ctx context.Context) {
		res, err := sessioncleanup.AutoRun(ctx, sessioncleanup.AutoDeps{
			Deps:       cleanupDeps(database),
			Candidates: sessioncleanup.DBCandidates(database, time.Now),
			Live: func(ctx context.Context) (map[int64]bool, error) {
				return sessioncleanup.LiveRows(port.Runs(ctx))
			},
			TryLock: func(repo string) (func(), bool, error) {
				return fsutil.TryLockFile(sessioncleanup.LockPath(cfg.DBPath(), repo)) //nolint:wrapcheck // names the lock file
			},
			Logf:        logger.Printf,
			Workbenches: sessioncleanup.DBWorkbenches(database),
			StateDir:    cfg.WorkspaceDir(),
			Rotation:    rotation,
		}, time.Now())
		if err != nil {
			logger.Printf("session cleanup: %v", err)
		}
		if res.Changed+res.Failed+res.RepoChanged+res.RepoFailed > 0 {
			logger.Printf("session cleanup: %d session(s) cleaned up, %d failed; %d repositories cleaned up, %d failed",
				res.Changed, res.Failed, res.RepoChanged, res.RepoFailed)
		}
		launchFilesPass(dbPath, database, logger)
	}
}

// sessionCloseTimeout bounds a phone close's cleanup (a slow git or a
// stuck worktree removal): the Desktop's limit on its background apply.
const sessionCloseTimeout = 10 * time.Minute

// daemonSessionClose is the hub's cleanup for a phone close (session_close,
// phone session close spec §4.1): the auto cleanup's apply of one session
// (sessioncleanup.ApplyClose), its live list the host's, and the
// repository lock taken through lock (the daemon's closeCleanupLock waits
// for another cleanup of the same repository, at most cleanupLockWait, as
// the CLI does). What it keeps comes back by reason; a clean result is no
// kept item. A failure is logged here by its class only (closeErrorClass,
// FILES-01) and goes back unwrapped for the handler to class; a lock that
// never came free is handlers.ErrCloseRepositoryBusy.
func daemonSessionClose(database *db.DB, logger *log.Logger, lock func(context.Context, string) (func(), error)) func(context.Context, handlers.CloseRequest) (handlers.CloseResult, error) {
	return func(ctx context.Context, r handlers.CloseRequest) (handlers.CloseResult, error) {
		ctx, cancel := context.WithTimeout(ctx, sessionCloseTimeout)
		defer cancel()
		d := cleanupDeps(database)
		d.Lock = lock
		req := sessioncleanup.Request{WorkbenchID: r.WorkbenchID, SessionID: r.SessionID, LiveSessions: r.Live}
		res, err := sessioncleanup.ApplyClose(ctx, d, req, r.LiveNow)
		if err != nil {
			logger.Printf("session close: cleaning up session %d failed (%s)", r.SessionID, closeErrorClass(err))
			if errors.Is(err, errCleanupBusy) {
				return handlers.CloseResult{}, fmt.Errorf("%w: %w", handlers.ErrCloseRepositoryBusy, err)
			}
			return handlers.CloseResult{}, err
		}
		_, kept := sessioncleanup.CloseOutcome(res)
		out := handlers.CloseResult{Summary: res.Summary, Kept: make([]handlers.CloseItem, 0, len(kept))}
		for _, k := range kept {
			out.Kept = append(out.Kept, handlers.CloseItem(k))
		}
		return out, nil
	}
}

// closeErrorClass is a failed phone close's class for the daemon log
// (FILES-01: the error's text carries git's stderr and absolute paths, so
// it never reaches the log).
func closeErrorClass(err error) string {
	switch {
	case errors.Is(err, errCleanupBusy):
		return "repository busy"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return fmt.Sprintf("error %T", err)
}

// closeCleanupLock is a phone close's repository lock: the CLI's wait for
// another cleanup of the same repository (at most wait), keyed by dbPath,
// with no notice line (nobody reads the daemon's stderr).
func closeCleanupLock(dbPath string, wait time.Duration) func(context.Context, string) (func(), error) {
	return func(ctx context.Context, repo string) (func(), error) {
		return waitCleanupLock(ctx, sessioncleanup.LockPath(dbPath, repo), closeLockNotice, wait)
	}
}

// closeLockNotice receives waitCleanupLock's notice when a phone close has
// to wait: nobody reads it in the daemon; a test watches it to see the
// wait begin.
var closeLockNotice io.Writer = io.Discard
