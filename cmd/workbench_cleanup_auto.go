package cmd

import (
	"context"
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
// one for the daemon process (#2414 items 1, 2).
func sessionCleanupPass(cfg *config.Config, database *db.DB, port *sessionstart.Port, logger *log.Logger) func(context.Context) {
	rotation := &sessioncleanup.PassRotation{}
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
	}
}

// sessionCloseTimeout bounds a phone close's cleanup (a slow git or a
// stuck worktree removal): the Desktop's limit on its background apply.
const sessionCloseTimeout = 10 * time.Minute

// daemonSessionClose is the hub's cleanup for a phone close (session_close,
// phone session close spec §4.1): the auto cleanup's apply of one session
// (sessioncleanup.ApplyClose), its live list the host's, and the
// repository lock waited for as the CLI does (another cleanup of the same
// repository ends first, at most cleanupLockWait). What it keeps comes
// back by reason; a clean result is no kept item. dbPath keys the lock.
func daemonSessionClose(database *db.DB, dbPath string) func(context.Context, handlers.CloseRequest) (handlers.CloseResult, error) {
	return func(ctx context.Context, r handlers.CloseRequest) (handlers.CloseResult, error) {
		ctx, cancel := context.WithTimeout(ctx, sessionCloseTimeout)
		defer cancel()
		d := cleanupDeps(database)
		d.Lock = func(ctx context.Context, repo string) (func(), error) {
			return waitCleanupLock(ctx, sessioncleanup.LockPath(dbPath, repo), io.Discard, cleanupLockWait)
		}
		req := sessioncleanup.Request{WorkbenchID: r.WorkbenchID, SessionID: r.SessionID, LiveSessions: r.Live}
		res, err := sessioncleanup.ApplyClose(ctx, d, req, r.LiveNow)
		if err != nil {
			return handlers.CloseResult{}, fmt.Errorf("cleaning up session %d: %w", r.SessionID, err)
		}
		_, kept := sessioncleanup.CloseOutcome(res)
		out := handlers.CloseResult{Summary: res.Summary, Kept: make([]handlers.CloseItem, 0, len(kept))}
		for _, k := range kept {
			out.Kept = append(out.Kept, handlers.CloseItem(k))
		}
		return out, nil
	}
}
