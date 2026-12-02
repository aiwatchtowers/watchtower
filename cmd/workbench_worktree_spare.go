package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/codex"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionstart"
	"watchtower/internal/workbenchcheck"
	"watchtower/internal/workbenchgit"
)

// The spare worktree (#2544, spec 2026-12-01-instant-session-start): one
// worktree per git workbench made ahead of time, which the next start that
// needs a worktree claims (sessionstart.Prepare) instead of running
// `git worktree add` on the click path. `workbench worktree spare` builds
// it; a start spawns it detached after its launch (sessionStartDeps'
// PrepareSpare).

// spareStartDelay is how long the prep waits before its first git call, so
// the build never competes with the Claude start it follows; a test seam.
var spareStartDelay = 30 * time.Second

// spareBudget bounds one prep: a checkout of a large repository in the
// background band, plus its install.
const spareBudget = 15 * time.Minute

// sparePlacementWait bounds the wait for the placement lock (a start
// placing a session holds it for a few seconds at most).
const sparePlacementWait = 60 * time.Second

// spareLowerPriority puts this process, and every git and claude child it
// starts, in the OS's background band; a test seam (the tests run the
// command in their own process).
var spareLowerPriority = lowerToBackgroundPriority

// spareBeforeMark runs between the build and the final placement-lock
// moment (a test seam for the workbench deleted meanwhile); nil in
// production.
var spareBeforeMark func()

// spareGitRun runs the prep's git (nil = a real process, with the
// repository's filter drivers off); spareLocked is told when the prep takes
// and lets go of the placement lock. Test seams, nil in production.
var (
	spareGitRun workbenchcheck.Runner
	spareLocked func(held bool)
)

func init() {
	spare := &cobra.Command{
		Use:    "spare",
		Short:  "Build the workbench's spare worktree for the next session start (background; always exits 0)",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE:   runWorkbenchWorktreeSpare,
	}
	spare.Flags().Int64Var(&workbenchGitFlagWorkbench, workbenchFlag, 0, "workbench id")
	workbenchWorktreeCmd.AddCommand(spare)
}

// spareLockPath is the workbench's one-builder lock beside the database
// (spec §4): a second prep finds it held and exits at once.
func spareLockPath(dbPath string, workbenchID int64) string {
	return dbPath + ".spare-" + strconv.FormatInt(workbenchID, 10) + ".lock"
}

// runWorkbenchWorktreeSpare makes the workbench's spare ready: one builder
// at a time (a non-blocking flock), after spareStartDelay, in the
// background band. A ready spare is the end; a broken one is repaired
// (RepairSpare) and a new one built (BuildSpare); its install runs under
// the folder lock a workbench delete holds, after the workbench is read
// again. The full-tree check (SpareCleanHead) runs before the placement
// lock, which then is held only for the workbench check and LockSpareAt's
// few small git calls — a start waiting on it never waits behind a checkout
// or a status read. A workbench deleted meanwhile gets its build removed;
// a codex install that failed leaves it unmarked for the next prep. A
// folder outside git, missing or unborn prepares nothing.
//
// Every failure is one stderr line and one line in the workspace's
// watchtower.log (the daemon's log: the spawned prep's stderr is
// /dev/null), and the exit is 0. The one non-zero exit is a missing or
// non-positive --workbench (a usage error: no workbench to prepare).
func runWorkbenchWorktreeSpare(cmd *cobra.Command, _ []string) error {
	id := workbenchGitFlagWorkbench
	if id <= 0 {
		return usageError("--" + workbenchFlag + ": a positive workbench id is required")
	}
	ctx, cancel := context.WithTimeout(cmdContext(cmd), spareBudget)
	defer cancel()
	cfg, err := spareConfig()
	if err == nil {
		err = prepareSpare(ctx, cfg, id)
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "workbench %d: spare worktree: %v\n", id, err)
		if cfg != nil {
			logSpareFailure(cfg, id, err)
		}
	}
	return nil
}

func spareConfig() (*config.Config, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, err //nolint:wrapcheck // config's own sentence
	}
	return cfg, nil
}

// errSpareWorkbenchGone: the workbench was deleted while its spare was
// prepared.
var errSpareWorkbenchGone = errors.New("the workbench was deleted: its build is removed")

func prepareSpare(ctx context.Context, cfg *config.Config, id int64) error {
	dbPath := cfg.DBPath()
	unlock, ok, err := fsutil.TryLockFile(spareLockPath(dbPath, id))
	if err != nil {
		return err //nolint:wrapcheck // fsutil names the lock file
	}
	if !ok {
		return nil // another prep builds it
	}
	defer unlock()
	if spareStartDelay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // the budget's own error
		case <-time.After(spareStartDelay):
		}
	}
	spareLowerPriority()
	database, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	wb, err := database.GetWorkbench(id)
	if err != nil {
		return err //nolint:wrapcheck // db names the workbench
	}
	if info, err := os.Stat(wb.FolderPath); err != nil || !info.IsDir() {
		return nil // the folder is gone: nothing to prepare
	}
	o := workbenchgit.Options{Folder: wb.FolderPath, Run: spareGitRun}
	if st := workbenchgit.ReadStatus(ctx, o); !st.GitAvailable || !st.Git || !st.StatusOK || st.Unborn {
		return nil
	}
	// No lock for the look: only this prep (one builder, the flock) makes a
	// spare ready, and a claim only takes a ready one.
	_, state, err := workbenchgit.FindSpare(ctx, o, id)
	switch {
	case err != nil:
		return err //nolint:wrapcheck // workbenchgit's message
	case state == workbenchgit.SpareReady:
		return nil
	case state == workbenchgit.SpareBroken:
		// Outside the placement lock: a claim takes only a ready spare, and
		// its git steps and RepairSpare's both run under the repository's
		// worktree lock, so neither sees the other half done.
		if err := repairSpare(ctx, database, o, id); err != nil {
			return err
		}
	}
	held, err := database.HeldWorktreeBranches(ctx)
	if err != nil {
		return fmt.Errorf("reading the held branches: %w", err)
	}
	res, err := workbenchgit.BuildSpare(ctx, o, id, held)
	if err != nil {
		return err //nolint:wrapcheck // workbenchgit's message
	}
	claudeErr, codexErr, err := spareInstall(ctx, cfg, database, id, res.Cwd)
	if errors.Is(err, errSpareWorkbenchGone) {
		return errors.Join(err, repairSpare(ctx, database, o, id))
	}
	if err != nil {
		return err
	}
	if spareBeforeMark != nil {
		spareBeforeMark()
	}
	head, cleanErr := workbenchgit.SpareCleanHead(ctx, o, id)
	gone := false
	err = underPlacementLock(ctx, dbPath, id, func() error {
		if _, err := database.GetWorkbench(id); errors.Is(err, db.ErrWorkbenchNotFound) {
			gone = true
			return nil
		} else if err != nil {
			return err //nolint:wrapcheck // db names the workbench
		}
		if cleanErr != nil || codexErr != nil {
			return nil //nolint:nilerr // left unmarked, reported after the lock: the next prep repairs and builds again
		}
		return workbenchgit.LockSpareAt(ctx, o, id, head) //nolint:wrapcheck // workbenchgit's message
	})
	switch {
	case gone:
		return errors.Join(errSpareWorkbenchGone, repairSpare(ctx, database, o, id))
	case err != nil:
		return err
	case cleanErr != nil:
		return fmt.Errorf("not marked ready: %w", cleanErr)
	case codexErr != nil:
		return fmt.Errorf("not marked ready, the next prep tries again: codex's install failed: %w", codexErr)
	case claudeErr != nil:
		return fmt.Errorf("ready, but its install failed (the claim installs the files again): %w", claudeErr)
	}
	return nil
}

// repairSpare is RepairSpare with the held branches read just before it.
func repairSpare(ctx context.Context, database *db.DB, o workbenchgit.Options, id int64) error {
	held, err := database.HeldWorktreeBranches(ctx)
	if err != nil {
		return fmt.Errorf("reading the held branches: %w", err)
	}
	return workbenchgit.RepairSpare(ctx, o, id, held) //nolint:wrapcheck // workbenchgit's message
}

// spareInstall installs the workbench integration in the new spare under
// the folder lock a workbench delete holds (PROJ-02), after reading the
// workbench again: the install registers the main checkout's MCP server,
// which a delete that ran first would otherwise leave registered to a gone
// id (errSpareWorkbenchGone, nothing installed). A delete that waits for the
// lock removes that install with the rest.
func spareInstall(ctx context.Context, cfg *config.Config, database *db.DB, id int64, folder string) (claudeErr, codexErr, err error) {
	unlock, err := lockFolders(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	if _, err := database.GetWorkbench(id); errors.Is(err, db.ErrWorkbenchNotFound) {
		return nil, nil, errSpareWorkbenchGone
	} else if err != nil {
		return nil, nil, err //nolint:wrapcheck // db names the workbench
	}
	// The registration and codex's hook trust go in here, off the click
	// path; the claim then installs the files alone (installWorktreeFiles).
	claudeErr, codexErr = installIntegrationParts(ctx, id, folder, "", true)
	return claudeErr, codexErr, nil
}

// underPlacementLock runs fn holding the workbench's placement lock, which
// every start holds while it decides and claims (sessionstart), and a
// workbench delete around its spare removal; spareLocked tells the tests.
func underPlacementLock(ctx context.Context, dbPath string, id int64, fn func() error) error {
	lctx, cancel := context.WithTimeout(ctx, sparePlacementWait)
	defer cancel()
	unlock, err := fsutil.LockFile(lctx, sessionstart.PlacementLockPath(dbPath, id))
	if err != nil {
		return err //nolint:wrapcheck // fsutil names the lock file
	}
	defer unlock()
	if spareLocked != nil {
		spareLocked(true)
		defer spareLocked(false)
	}
	return fn()
}

// logSpareFailure puts one line in the workspace's watchtower.log, the
// daemon's log, which the owner and diagnostics read: the workbench id and
// the failure's class, no path (FILES-01); the command run by hand prints
// the whole error.
func logSpareFailure(cfg *config.Config, id int64, err error) {
	f, ferr := os.OpenFile(syncLogFilePath(cfg), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s workbench %d: the spare worktree was not prepared (%s); run `watchtower workbench worktree spare --workbench %d` to see why\n",
		time.Now().Format("2006/01/02 15:04:05"), id, spareFailureClass(err), id)
}

func spareFailureClass(err error) string {
	switch {
	case errors.Is(err, workbenchgit.ErrSpareDirty):
		return "the spare has changes"
	case errors.Is(err, workbenchgit.ErrSpareHeld):
		return "a session holds the spare's branch"
	case errors.Is(err, errSpareWorkbenchGone):
		return "the workbench was deleted"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	return "failed"
}

// installWorktreeFiles is sessionstart's InstallFiles: the workbench
// install in a claimed spare, with no claude or codex process. The MCP
// registration is the main checkout's, which the spare's prep made (devpack
// runs no claude when it is there already); codex's skill copy goes in
// without its hook trust (made in the prep: one trust serves every folder).
func installWorktreeFiles(ctx context.Context, id int64, folder string, agent agentkind.Kind) error {
	o, err := workbenchSetupOptions(&db.Workbench{ID: id, FolderPath: folder})
	if err != nil {
		return err
	}
	o.NewFolder = true
	_, err = devpack.InstallWorkbench(ctx, o)
	if a, known := sessionagent.For(agent); !known || a.Caps().LaunchHooks {
		noServer := func() (codex.AppServer, error) { return nil, devpack.ErrCodexNotFound }
		_, codexErr := devpack.InstallCodex(ctx, o, noServer)
		err = errors.Join(err, codexErr)
	}
	return err //nolint:wrapcheck // devpack's own errors
}

// workbenchSpareSpawn starts `workbench worktree spare` for the workbench
// of workspace (the start's resolved one; "" = --workspace, if any)
// detached (its own session, stdio to /dev/null), reaped in the background,
// never waited for; a failure to start is logged. A test seam: TestMain
// stubs it.
var workbenchSpareSpawn = func(workbenchID int64, workspace string) {
	bin, err := workbenchExecutable()
	if err != nil {
		log.Printf("workbench %d: the spare worktree prep did not start: %v", workbenchID, err)
		return
	}
	c := exec.Command(bin, spareSpawnArgs(workbenchID, workspace)...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // stdio stays nil: /dev/null
	if err := c.Start(); err != nil {
		log.Printf("workbench %d: the spare worktree prep did not start: %v", workbenchID, err)
		return
	}
	// Reaped when it ends: the hub's daemon outlives many starts.
	go func() { _ = c.Wait() }()
}

// spareSpawnArgs is the prep's argv: the config and the workspace the start
// ran in, so the prep opens the same database.
func spareSpawnArgs(workbenchID int64, workspace string) []string {
	args := []string{"workbench", "worktree", "spare", "--workbench", strconv.FormatInt(workbenchID, 10), "--config", flagConfig}
	if workspace == "" {
		workspace = flagWorkspace
	}
	if workspace != "" {
		args = append(args, "--workspace", workspace)
	}
	return args
}
