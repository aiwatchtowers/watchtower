package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/codex"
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

// spareBackground puts this process, and every git child it starts
// meanwhile, in the OS's background band (on) or takes it out (off); a test
// seam (the tests run the command in their own process).
var spareBackground = setBackgroundPriority

// inBackground runs fn in the background band. Only work that holds no lock
// runs there — the home's status read, the spare's checks, the writing of
// its files — so a start or a delete never waits on a lock the prep holds
// at the lowest priority (the repository's worktree lock above all).
func inBackground(fn func()) {
	spareBackground(true)
	defer spareBackground(false)
	fn()
}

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
	// sparePlacementWaiting runs just before the prep waits for the
	// placement lock; spareAfterMark right after the mark, before the home is
	// read again.
	sparePlacementWaiting func()
	spareAfterMark        func()
	// spareRoundDone runs at the end of a round's work, while the round
	// still holds the flock (a test seam for a start asking then);
	// spareHomeRead once the round read the home, before it takes the
	// flock; spareRoundStarted once it holds the flock, before its delay.
	spareRoundDone    func()
	spareHomeRead     func()
	spareRoundStarted func()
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
// background band. A ready spare is the end. One an install left unmarked
// (unlocked, clean, on wt/spare-<id>) gets the install again in place; any
// other broken one is repaired (RepairSpare) and a new one built
// (BuildSpare). The install runs under the folder lock a workbench delete
// holds, after the workbench and its home folder are read again. The
// full-tree check (SpareCleanHead) runs before the placement lock, which
// then is held only briefly: the workbench check and LockSpareAt's few
// small git calls, which never wait for the repository's worktree lock
// (busy: the placement lock is let go, the prep waits for the worktree lock
// and tries again, at most spareMarkAttempts times). So a start never waits
// on the placement lock behind a checkout, a status read or a removal — it
// can still wait on the repository's worktree lock behind a prep's
// `worktree add` or `remove`, as it waits behind any other's. A workbench
// deleted or re-homed meanwhile gets its build removed; a codex install that
// failed leaves the spare unmarked for the next prep. A folder outside git,
// missing or unborn prepares nothing.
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
	var handOff error
	if err == nil {
		err, handOff = prepareSpare(ctx, cfg, id)
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "workbench %d: spare worktree: %v\n", id, err)
		if cfg != nil {
			logSpareFailure(cfg, id, err)
		}
	}
	if handOff != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "workbench %d: spare worktree: %v\n", id, spareHandOffLine(handOff))
		logSpareHandOff(cfg, id, handOff)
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

// spareMarkAttempts bounds the tries to mark the spare while the
// repository's worktrees stay busy; past it the spare stays unmarked and the
// next prep marks it.
const spareMarkAttempts = 3

var (
	// errSpareWorkbenchGone: the workbench was deleted while its spare was
	// prepared.
	errSpareWorkbenchGone = errors.New("the workbench was deleted: its build is removed")
	// errSpareHomeMoved: the workbench's home folder is no longer the one
	// the spare was built for (a folder remove promoted another).
	errSpareHomeMoved = errors.New("the workbench's home folder changed: its build is removed")
	// errSpareReadyInstallFailed: the spare is ready, but the Claude install
	// in it failed; the claim installs the files again.
	errSpareReadyInstallFailed = errors.New("ready, but its install failed (the claim installs the files again)")
	// errSpareStatusFailed: the home folder is in a repository whose status
	// git could not read.
	errSpareStatusFailed = errors.New("the home folder's git status could not be read")
	// errSpareRetireFailed: retiring the spare of a home the round began
	// with, no longer home, failed (not: left on purpose).
	errSpareRetireFailed = errors.New("retiring the old home's spare failed")
)

func prepareSpare(ctx context.Context, cfg *config.Config, id int64) (outcome, handOff error) {
	dbPath := cfg.DBPath()
	for round := 1; ; round++ {
		r := prepareRound(ctx, cfg, dbPath, id)
		// The run reports the outcome of its last round that did something:
		// a round that found the spare ready (or another prep holding the
		// flock) leaves an earlier round's outcome standing. An error is
		// always the outcome.
		if !r.noop || r.err != nil {
			outcome = r.err
		}
		if !r.again {
			return outcome, nil
		}
		if round == spareRounds || ctx.Err() != nil {
			// Still asked for at the cap, or past this run's budget: a
			// fresh prep takes the request. Its failure is reported apart
			// from the outcome.
			return outcome, workbenchSpareSpawn(id, cfg.ActiveWorkspace)
		}
	}
}

// spareRound is one round's result: again — a request is pending; noop —
// the round changed nothing (the spare was ready, or another prep holds
// the flock); err — what went wrong.
type spareRound struct {
	again, noop bool
	err         error
}

// spareRounds bounds the rounds of one prep process; a request still
// pending past it is handed to a freshly spawned prep.
const spareRounds = 3

// prepareRound is one round of the one-builder pattern with a pending
// request (spec §4 "one builder"): a start touches the pending file and then
// spawns a prep (requestSpare). A prep that finds the flock held exits —
// the holder sees the pending file once it lets the flock go and goes round
// again (again); one that gets the flock takes the request (removes the
// file), prepares the spare, and lets the flock go. A spare removed or
// claimed with no start asking is not rebuilt until a start asks.
func prepareRound(ctx context.Context, cfg *config.Config, dbPath string, id int64) spareRound {
	database, err := db.Open(dbPath)
	if err != nil {
		return spareRound{err: fmt.Errorf("opening database: %w", err)}
	}
	defer database.Close()
	// The home as the round begins, read before the flock is taken: a
	// folder remove or a delete that finds the flock held leaves a spare
	// still marked "building" to this round, and it moved the home before
	// it looked at the flock — so this read names the home whose spare it
	// left, whatever home the round reads after its delay (unless that move
	// lands between this read and the flock: a window of a few calls). A
	// staler read is harmless: retireLeftHome compares it with the home
	// then current.
	startHome, homeErr := spareRoundHome(database, id)
	if spareHomeRead != nil {
		spareHomeRead()
	}
	unlock, ok, err := fsutil.TryLockFile(spareLockPath(dbPath, id))
	if err != nil {
		return spareRound{err: err}
	}
	if !ok {
		return spareRound{noop: true} // the holder takes the request
	}
	if ctx.Err() != nil {
		// Past the budget: the request stays for the prep handed it.
		unlock()
		again, reqErr := spareRequested(dbPath, id)
		return spareRound{again: again, err: errors.Join(ctx.Err(), reqErr)}
	}
	if err := os.Remove(sparePendingPath(dbPath, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		unlock()
		return spareRound{err: fmt.Errorf("taking the spare request: %w", err)}
	}
	noop := false
	err = func() error {
		released := false
		release := func() {
			if !released {
				released = true
				unlock()
			}
		}
		defer release()
		if spareRoundStarted != nil {
			spareRoundStarted()
		}
		if err := spareDelay(ctx); err != nil {
			return errors.Join(err, homeErr)
		}
		err = prepareOnce(ctx, cfg, database, id, &noop)
		if spareRoundDone != nil {
			spareRoundDone()
		}
		return errors.Join(err, homeErr, retireLeftHome(ctx, cfg, database, id, startHome, release))
	}()
	// A failed round still looks for a request: a start that asked meanwhile
	// gets another round.
	again, reqErr := spareRequested(dbPath, id)
	return spareRound{again: again, noop: noop, err: errors.Join(err, reqErr)}
}

// spareRoundHome is the workbench's home folder, "" when the workbench is
// gone already (whoever deleted it saw no round running). A row that cannot
// be read is the error, and the round retires nothing at its end.
func spareRoundHome(database *db.DB, id int64) (string, error) {
	wb, err := database.GetWorkbench(id)
	switch {
	case errors.Is(err, db.ErrWorkbenchNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("reading the home as the round began: %w", err)
	}
	return wb.FolderPath, nil
}

// retireLeftHome ends a round: under the folder lock (a folder remove and a
// delete take it before they look at the builder flock) it reads whether
// startHome, the home as the round began, is still the workbench's home,
// and lets the builder flock go (release) before the folder lock. A delete
// or remove that ran while the round held the flock left a "building"
// spare at startHome to this round (SpareRetireOptions.BuildRunning); it is
// retired here, under the placement lock (lock order folder → placement →
// the repository's worktree lock), with the folder remove's rules
// (OwnedBranchOnly). One that runs after it finds the flock free and
// retires the spare itself. A new home in the same checkout shares the
// spare's path, and this round worked on it already: nothing is retired.
func retireLeftHome(ctx context.Context, cfg *config.Config, database *db.DB, id int64, startHome string, release func()) error {
	if startHome == "" {
		return nil
	}
	unlockFolders, err := lockFolders(ctx, cfg)
	if err != nil {
		return err
	}
	defer unlockFolders()
	defer release() // before the folder lock goes
	gone := spareOwnerGone(database, id, startHome)
	if !ownerGone(gone) {
		return gone // nil while it is home; a read failure is the round's
	}
	o := workbenchgit.Options{Folder: startHome, Run: spareGitRun}
	if errors.Is(gone, errSpareHomeMoved) && sameCheckout(ctx, o, database, id) {
		return nil
	}
	held, err := database.HeldWorktreeBranches(ctx)
	if err != nil {
		return fmt.Errorf("retiring the old home's spare: reading the held branches: %w", err)
	}
	// What stayed on purpose (a spare with changes, a held branch) is
	// RetireSpare's ordinary outcome, as a folder remove's notes are, not a
	// failure: it is not reported. A removal that failed, or an outcome
	// that could not be verified, is (errSpareRetireFailed).
	var out workbenchgit.SpareRemoval
	err = underPlacementLock(ctx, cfg.DBPath(), id, func() error {
		out = workbenchgit.RetireSpare(ctx, o, id, held, workbenchgit.SpareRetireOptions{OwnedBranchOnly: true})
		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errSpareRetireFailed, err)
	}
	if out.Err != nil {
		return fmt.Errorf("%w: %w", errSpareRetireFailed, out.Err)
	}
	return nil
}

// sameCheckout: the workbench's current home is in the same checkout as
// o.Folder, so both have one spare path.
func sameCheckout(ctx context.Context, o workbenchgit.Options, database *db.DB, id int64) bool {
	wb, err := database.GetWorkbench(id)
	return err == nil && sameTop(ctx, o, wb.FolderPath)
}

// sameTop: folder is in the checkout o.Folder is in (the top levels
// match); a folder either cannot be read in is not.
func sameTop(ctx context.Context, o workbenchgit.Options, folder string) bool {
	oldTop, err := workbenchgit.IncludeSource(ctx, o)
	if err != nil {
		return false
	}
	newTop, err := workbenchgit.IncludeSource(ctx, workbenchgit.Options{Folder: folder, Run: o.Run})
	return err == nil && oldTop == newTop
}

// spareRequested reports a pending request; only "does not exist" means
// none, any other failure to read it is an error.
func spareRequested(dbPath string, id int64) (bool, error) {
	switch _, err := os.Stat(sparePendingPath(dbPath, id)); {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("reading the spare request: %w", err)
	}
}

// sparePendingPath is the workbench's pending spare request beside its
// one-builder lock: a start touches it before it spawns a prep.
func sparePendingPath(dbPath string, workbenchID int64) string {
	return dbPath + ".spare-" + strconv.FormatInt(workbenchID, 10) + ".pending"
}

// requestSpare is sessionstart's PrepareSpare: it touches the pending
// request, then spawns the prep.
func requestSpare(dbPath string, workbenchID int64, workspace string) {
	if f, err := os.OpenFile(sparePendingPath(dbPath, workbenchID), os.O_CREATE|os.O_WRONLY, 0o600); err != nil {
		log.Printf("workbench %d: the spare worktree request was not recorded (%s)", workbenchID, spareErrClass(err))
	} else {
		_ = f.Close()
	}
	if err := workbenchSpareSpawn(workbenchID, workspace); err != nil {
		log.Printf("workbench %d: the spare worktree prep did not start (%s)", workbenchID, spareErrClass(err))
	}
}

// spareErrClass names a filesystem or process failure without its path
// (FILES-01: an *os.PathError or *exec.Error names the file or binary): the
// operation and the cause alone.
func spareErrClass(err error) string {
	var pe *os.PathError
	var ee *exec.Error
	switch {
	case errors.As(err, &pe):
		return pe.Op + ": " + pe.Err.Error()
	case errors.As(err, &ee):
		return "exec: " + ee.Err.Error()
	}
	return "failed"
}

// spareDelay waits spareStartDelay (0 in tests), so a build never competes
// with the Claude start it follows.
func spareDelay(ctx context.Context) error {
	if spareStartDelay <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // the budget's own error
	case <-time.After(spareStartDelay):
		return nil
	}
}

// prepareOnce makes the spare ready once (the run's description is
// runWorkbenchWorktreeSpare's); *noop: it found the spare ready already.
func prepareOnce(ctx context.Context, cfg *config.Config, database *db.DB, id int64, noop *bool) error {
	dbPath := cfg.DBPath()
	wb, err := database.GetWorkbench(id)
	if err != nil {
		return err //nolint:wrapcheck // db names the workbench
	}
	if info, err := os.Stat(wb.FolderPath); err != nil || !info.IsDir() {
		return nil //nolint:nilerr // the folder is gone: nothing to prepare
	}
	home := wb.FolderPath
	o := workbenchgit.Options{Folder: home, Run: spareGitRun}
	var st workbenchgit.Status
	inBackground(func() { st = workbenchgit.ReadStatus(ctx, o) })
	switch {
	case st.GitAvailable && st.Git && !st.StatusOK:
		// A repository whose status cannot be read: reported, not taken
		// for a folder outside git.
		return fmt.Errorf("%w: %s", errSpareStatusFailed, st.StatusError)
	case !st.GitAvailable || !st.Git || st.Unborn:
		return nil
	}
	cwd, err := spareToInstall(ctx, dbPath, database, o, id)
	if err != nil {
		return err
	}
	if cwd == "" {
		*noop = true // ready already
		return nil
	}
	claudeErr, codexErr, err := spareInstall(ctx, cfg, database, id, home, cwd)
	if ownerGone(err) {
		return errors.Join(err, repairSpare(ctx, database, o, id))
	}
	if err != nil {
		return err
	}
	if spareBeforeMark != nil {
		spareBeforeMark()
	}
	var head string
	var cleanErr error
	inBackground(func() { head, cleanErr = workbenchgit.SpareCleanHead(ctx, o, id) })
	var gone error
	for attempt := 1; ; attempt++ {
		err = underPlacementLock(ctx, dbPath, id, func() error {
			if err := spareOwnerGone(database, id, home); err != nil {
				if !ownerGone(err) {
					return err
				}
				gone = err
				return nil // the build is removed after the lock
			}
			if cleanErr != nil || codexErr != nil {
				return nil //nolint:nilerr // left unmarked, reported after the lock: the next prep installs again
			}
			return workbenchgit.LockSpareAt(ctx, o, id, head) //nolint:wrapcheck // workbenchgit's message
		})
		if !errors.Is(err, workbenchgit.ErrWorktreesBusy) || attempt == spareMarkAttempts {
			break
		}
		// Busy: wait for the repository's worktree lock without the
		// placement lock, then try again.
		if err = workbenchgit.WaitWorktrees(ctx, o); err != nil {
			break
		}
	}
	if gone == nil && err == nil && cleanErr == nil && codexErr == nil {
		if spareAfterMark != nil {
			spareAfterMark()
		}
		// A folder remove that made another folder home takes the folder
		// lock, not the placement lock: the home is read again under the
		// folder lock (never taken while the placement lock is held), and a
		// spare marked for a folder no longer home is removed.
		gone, err = spareHomeAfterMark(ctx, cfg, database, id, home)
	}
	switch {
	case gone != nil:
		return errors.Join(gone, repairSpare(ctx, database, o, id))
	case errors.Is(err, workbenchgit.ErrWorktreesBusy):
		return fmt.Errorf("not marked ready, the next prep marks it: %w", err)
	case err != nil:
		return err
	case cleanErr != nil:
		return fmt.Errorf("not marked ready: %w", cleanErr)
	case codexErr != nil:
		return fmt.Errorf("not marked ready, the next prep tries again: codex's install failed: %w", codexErr)
	case claudeErr != nil:
		return fmt.Errorf("%w: %w", errSpareReadyInstallFailed, claudeErr)
	}
	return nil
}

// spareToInstall is the folder the prep installs in: an unmarked spare (an
// install that failed left it unlocked on its own branch) that
// SpareReusable allows is reused as it is; any other broken one is
// repaired; then a new one is built. "" with no error: a ready spare is
// there, nothing to do.
func spareToInstall(ctx context.Context, dbPath string, database *db.DB, o workbenchgit.Options, id int64) (string, error) {
	// No lock for the look: only this prep (one builder, the flock) makes a
	// spare ready, and a claim only takes a ready one.
	_, state, err := workbenchgit.FindSpare(ctx, o, id)
	switch {
	case err != nil:
		return "", err //nolint:wrapcheck // workbenchgit's message
	case state == workbenchgit.SpareReady:
		return "", nil
	case state == workbenchgit.SpareBroken:
		// Unlocked can also be a claim between its unlock and its move: a
		// claim holds the placement lock for all of it, so whether the spare
		// is unmarked is read under that lock (small git calls only). Once
		// read, nobody claims it (it is not ready) while the slow checks and
		// the install run without the lock.
		unmarked := false
		if err := underPlacementLock(ctx, dbPath, id, func() error {
			_, unmarked, err = workbenchgit.SpareUnmarked(ctx, o, id)
			return err //nolint:wrapcheck // workbenchgit's message
		}); err != nil {
			return "", err
		}
		if unmarked {
			held, err := database.HeldWorktreeBranches(ctx)
			if err != nil {
				return "", fmt.Errorf("reading the held branches: %w", err)
			}
			var cwd string
			var ok bool
			inBackground(func() { cwd, ok, err = workbenchgit.SpareReusable(ctx, o, id, held) })
			if err == nil && ok {
				return cwd, nil
			}
		}
		// Outside the placement lock: a claim takes only a ready spare, and
		// its git steps and RepairSpare's both run under the repository's
		// worktree lock, so neither sees the other half done. A held or
		// dirty spare is refused and reported here.
		if err := repairSpare(ctx, database, o, id); err != nil {
			return "", err
		}
	}
	held, err := database.HeldWorktreeBranches(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the held branches: %w", err)
	}
	// The registration holds the repository's worktree lock (a few small
	// git calls, at this process's own priority); the files are written
	// outside it, in the background band. A populate cut short leaves the
	// spare marked "building", which the next prep's repair removes.
	build, _, err := workbenchgit.RegisterSpare(ctx, o, id, held)
	if err != nil {
		return "", err //nolint:wrapcheck // workbenchgit's message
	}
	var res workbenchgit.WorktreeResult
	inBackground(func() { res, err = build.Populate(ctx) })
	if err != nil {
		return "", err //nolint:wrapcheck // workbenchgit's message
	}
	return res.Cwd, nil
}

// spareHomeAfterMark is spareOwnerGone read under the folder lock once the
// spare is ready: gone is the reason to remove it.
func spareHomeAfterMark(ctx context.Context, cfg *config.Config, database *db.DB, id int64, home string) (gone, err error) {
	unlock, err := lockFolders(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := spareOwnerGone(database, id, home); err != nil {
		if ownerGone(err) {
			return err, nil
		}
		return nil, err
	}
	return nil, nil
}

// spareOwnerGone is errSpareWorkbenchGone or errSpareHomeMoved when the
// workbench no longer exists or its home folder is no longer home (the
// folder the spare was built from), the read's error when the row cannot be
// read, nil while both hold.
func spareOwnerGone(database *db.DB, id int64, home string) error {
	wb, err := database.GetWorkbench(id)
	switch {
	case errors.Is(err, db.ErrWorkbenchNotFound):
		return errSpareWorkbenchGone
	case err != nil:
		return err //nolint:wrapcheck // db names the workbench
	case !strings.EqualFold(filepath.Clean(wb.FolderPath), filepath.Clean(home)):
		return errSpareHomeMoved
	}
	return nil
}

// ownerGone: err says the spare's workbench or home is gone.
func ownerGone(err error) bool {
	return errors.Is(err, errSpareWorkbenchGone) || errors.Is(err, errSpareHomeMoved)
}

// repairSpare is RepairSpare with the held branches read just before it.
func repairSpare(ctx context.Context, database *db.DB, o workbenchgit.Options, id int64) error {
	held, err := database.HeldWorktreeBranches(ctx)
	if err != nil {
		return fmt.Errorf("reading the held branches: %w", err)
	}
	return workbenchgit.RepairSpare(ctx, o, id, held) //nolint:wrapcheck // workbenchgit's message
}

// spareInstall installs the workbench integration in the spare (folder)
// under the folder lock a workbench delete and a folder remove hold
// (PROJ-02), after reading the workbench again: the install registers the
// main checkout's MCP server, which a delete that ran first would leave
// registered to a gone id (errSpareWorkbenchGone), or a remove that made
// another folder home would leave for a folder no longer home
// (errSpareHomeMoved) — nothing is installed then. A delete or remove that
// waits for the lock undoes that install with the rest.
func spareInstall(ctx context.Context, cfg *config.Config, database *db.DB, id int64, home, folder string) (claudeErr, codexErr, err error) {
	unlock, err := lockFolders(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	if err := spareOwnerGone(database, id, home); err != nil {
		return nil, nil, err
	}
	// The spare must still be its own checkout right before the installer
	// writes into it (Populate checked it last before handing it over): a
	// folder put in its place gets nothing. Left unmarked for the repair.
	if err := workbenchgit.CheckSpareCheckout(ctx, workbenchgit.Options{Folder: home, Run: spareGitRun}, id, folder); err != nil {
		return nil, nil, fmt.Errorf("not installed: %w", err)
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
	if sparePlacementWaiting != nil {
		sparePlacementWaiting()
	}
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
// the failure's class, no path (FILES-01), and the command (with its
// workspace) that prints the whole error.
func logSpareFailure(cfg *config.Config, id int64, err error) {
	f, ferr := os.OpenFile(syncLogFilePath(cfg), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return
	}
	defer f.Close()
	what := "was not prepared (" + spareFailureClass(err) + ")"
	if errors.Is(err, errSpareReadyInstallFailed) {
		what = "is ready, but its install failed (the claim installs it again)"
	}
	fmt.Fprintf(f, "%s workbench %d: the spare worktree %s; run `watchtower workbench worktree spare --workbench %d --workspace %s` to see why\n",
		time.Now().Format("2006/01/02 15:04:05"), id, what, id, cfg.ActiveWorkspace)
}

// spareHandOffLine is a failed hand-off, apart from the build's outcome.
func spareHandOffLine(err error) string {
	return "a request is still pending and the next prep could not be started: " + err.Error()
}

// logSpareHandOff puts the failed hand-off in watchtower.log on its own
// line (no path: the spawn's error by its operation and cause alone).
func logSpareHandOff(cfg *config.Config, id int64, err error) {
	f, ferr := os.OpenFile(syncLogFilePath(cfg), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s workbench %d: a spare worktree request is still pending and the next prep could not be started (%s); the next session start asks again\n",
		time.Now().Format("2006/01/02 15:04:05"), id, spareErrClass(err))
}

func spareFailureClass(err error) string {
	switch {
	case errors.Is(err, workbenchgit.ErrSpareDirty):
		return "the spare has changes"
	case errors.Is(err, workbenchgit.ErrSpareHeld):
		return "a session holds the spare's branch"
	case errors.Is(err, errSpareWorkbenchGone):
		return "the workbench was deleted"
	case errors.Is(err, errSpareHomeMoved):
		return "the workbench's home folder changed"
	case errors.Is(err, workbenchgit.ErrWorktreesBusy):
		return "the repository's worktrees stayed busy"
	case errors.Is(err, errSpareStatusFailed):
		return "the home folder's git status could not be read"
	case errors.Is(err, errSpareRetireFailed):
		return "retiring the old home's spare failed"
	case errors.Is(err, workbenchgit.ErrSpareForeign):
		return "another worktree is at the spare's path"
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
	if a, known := sessionagent.For(agent); !known || (a.Caps().LaunchHooks && !agent.HookPlugin()) {
		noServer := func() (codex.AppServer, error) { return nil, devpack.ErrCodexNotFound }
		_, codexErr := codex.InstallCodex(ctx, o, noServer)
		err = errors.Join(err, codexErr)
	}
	return err //nolint:wrapcheck // devpack's own errors
}

// workbenchSpareSpawn starts `workbench worktree spare` for the workbench
// of workspace (the start's resolved one; "" = --workspace, if any)
// detached (its own session, stdio to /dev/null), reaped in the background,
// never waited for; a failure to start is its error. A test seam: TestMain
// stubs it.
var workbenchSpareSpawn = func(workbenchID int64, workspace string) error {
	bin, err := workbenchExecutable()
	if err != nil {
		return fmt.Errorf("the spare worktree prep did not start: %w", err)
	}
	c := exec.Command(bin, spareSpawnArgs(workbenchID, workspace)...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // stdio stays nil: /dev/null
	if err := c.Start(); err != nil {
		return fmt.Errorf("the spare worktree prep did not start: %w", err)
	}
	// Reaped when it ends: the hub's daemon outlives many starts.
	go func() { _ = c.Wait() }()
	return nil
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
