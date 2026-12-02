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
// background band. Under the placement lock it looks for the spare: ready
// is the end, broken is repaired (RepairSpare). The build and its install
// run without the lock (a build must not block starts); the spare is marked
// ready under it, or removed when the workbench was deleted meanwhile. A
// folder outside git, missing or unborn prepares nothing. Every failure is
// one stderr line; the exit is 0.
func runWorkbenchWorktreeSpare(cmd *cobra.Command, _ []string) error {
	id := workbenchGitFlagWorkbench
	if id <= 0 {
		return usageError("--" + workbenchFlag + ": a positive workbench id is required")
	}
	ctx, cancel := context.WithTimeout(cmdContext(cmd), spareBudget)
	defer cancel()
	if err := prepareSpare(ctx, id); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "workbench %d: spare worktree: %v\n", id, err)
	}
	return nil
}

func prepareSpare(ctx context.Context, id int64) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return err //nolint:wrapcheck // config's own sentence
	}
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
	o := workbenchgit.Options{Folder: wb.FolderPath}
	if st := workbenchgit.ReadStatus(ctx, o); !st.GitAvailable || !st.Git || !st.StatusOK || st.Unborn {
		return nil
	}
	held, err := database.HeldWorktreeBranches(ctx)
	if err != nil {
		return fmt.Errorf("reading the held branches: %w", err)
	}
	var ready bool
	if err := underPlacementLock(ctx, dbPath, id, func() error {
		_, state, err := workbenchgit.FindSpare(ctx, o, id)
		switch {
		case err != nil:
			return err //nolint:wrapcheck // workbenchgit's message
		case state == workbenchgit.SpareReady:
			ready = true
		case state == workbenchgit.SpareBroken:
			return workbenchgit.RepairSpare(ctx, o, id, held) //nolint:wrapcheck // workbenchgit's message
		}
		return nil
	}); err != nil || ready {
		return err
	}
	res, err := workbenchgit.BuildSpare(ctx, o, id, held)
	if err != nil {
		return err //nolint:wrapcheck // workbenchgit's message
	}
	// The registration and codex's hook trust go in here, off the click
	// path; the claim then installs the files alone (installWorktreeFiles).
	installErr := installIntegration(ctx, id, res.Cwd, "", true)
	if spareBeforeMark != nil {
		spareBeforeMark()
	}
	return underPlacementLock(ctx, dbPath, id, func() error {
		if _, err := database.GetWorkbench(id); errors.Is(err, db.ErrWorkbenchNotFound) {
			return errors.Join(errors.New("the workbench was deleted: its build is removed"),
				workbenchgit.RepairSpare(ctx, o, id, held))
		} else if err != nil {
			return err //nolint:wrapcheck // db names the workbench
		}
		if err := workbenchgit.MarkSpareReady(ctx, o, id); err != nil {
			return errors.Join(err, installErr) //nolint:wrapcheck // workbenchgit's message
		}
		if installErr != nil {
			return fmt.Errorf("ready, but its install failed (the claim installs the files again): %w", installErr)
		}
		return nil
	})
}

// underPlacementLock runs fn holding the workbench's placement lock, which
// every start holds while it decides and claims (sessionstart): the prep
// never repairs or marks a spare a claim is handling.
func underPlacementLock(ctx context.Context, dbPath string, id int64, fn func() error) error {
	lctx, cancel := context.WithTimeout(ctx, sparePlacementWait)
	defer cancel()
	unlock, err := fsutil.LockFile(lctx, sessionstart.PlacementLockPath(dbPath, id))
	if err != nil {
		return err //nolint:wrapcheck // fsutil names the lock file
	}
	defer unlock()
	return fn()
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

// workbenchSpareSpawn starts `workbench worktree spare` detached (its own
// session, stdio to /dev/null), reaped in the background, never waited
// for; a failure to start is logged. A test seam: TestMain stubs it.
var workbenchSpareSpawn = func(workbenchID int64) {
	bin, err := workbenchExecutable()
	if err != nil {
		log.Printf("workbench %d: the spare worktree prep did not start: %v", workbenchID, err)
		return
	}
	args := []string{"workbench", "worktree", "spare", "--workbench", strconv.FormatInt(workbenchID, 10), "--config", flagConfig}
	if flagWorkspace != "" {
		args = append(args, "--workspace", flagWorkspace)
	}
	c := exec.Command(bin, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // stdio stays nil: /dev/null
	if err := c.Start(); err != nil {
		log.Printf("workbench %d: the spare worktree prep did not start: %v", workbenchID, err)
		return
	}
	// Reaped when it ends: the hub's daemon outlives many starts.
	go func() { _ = c.Wait() }()
}
