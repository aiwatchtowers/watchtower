// Package gitpush sends the approved recipes of In Git folders to their
// repository's main (spec 2026-12-27, sections 1 to 3): `watchtower
// automations push` is its only caller. The daemon never pushes, so it must
// not import this package (TestDaemonNeverImportsGitpush).
package gitpush

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

const (
	lockFile   = "automation-push.lock"
	scratchDir = "automation-push"
	recipeExt  = ".md"

	maxRaces = 3
	// deleteGrace is how long a deletion waits for its file to go: the row is
	// queued before the file is removed.
	deleteGrace = time.Minute
)

// ErrNotRetryable is wrapped when Request.Path names a recipe that only the
// owner's choice or a new save moves on.
var ErrNotRetryable = errors.New("the recipe waits for a new save or the owner's choice")

// Runner sends the queue. One process at a time runs per workspace.
type Runner struct {
	DB           *db.DB
	WorkspaceDir string
	Clock        automations.Clock
	// GitOptions are a folder's git options; nil is the plain ones.
	GitOptions func(folder string) workbenchgit.Options
	// Step brings the folder into step with the recipe that main holds
	// (workbenchgit.StepFolder); false or an error is tried again later. nil
	// means there is nothing to do.
	Step func(ctx context.Context, o workbenchgit.Options, step workbenchgit.RecipeStep) (bool, error)

	// after is a seam for tests: "built", "pushed", "file" (an owner's choice
	// wrote it) or "written". An error ends the run there, as a crash would.
	after func(point string) error
}

// Request chooses the rows of a run; the zero one takes those that are due.
type Request struct {
	RetryNow bool   // ignore the wait, and try the refused folders again
	Path     string // only this recipe, now
}

// RowResult is a row as the run left it.
type RowResult struct {
	Path        string `json:"path"`
	WorkbenchID int64  `json:"workbench_id"`
	Op          string `json:"op"`
	State       string `json:"state"`
	Detail      string `json:"detail"`
	Generation  int64  `json:"generation"`
}

// Report is what a run did. Busy: another process has the queue, and nothing
// was done.
type Report struct {
	Busy    bool        `json:"busy"`
	Results []RowResult `json:"results"`
}

// Run sends the rows req asks for, oldest first, and records what became of
// each. A refused push is a result, not an error; an error ends the run, and
// the rows not reached stay as they are for the next one.
func (r *Runner) Run(ctx context.Context, req Request) (Report, error) {
	rep := Report{Results: []RowResult{}}
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(r.WorkspaceDir, lockFile))
	if err != nil {
		return rep, fmt.Errorf("locking the automation push queue: %w", err)
	}
	if !ok {
		rep.Busy = true
		return rep, nil
	}
	defer unlock()

	rows, err := r.DB.ListAutomationPushes()
	if err != nil {
		return rep, err
	}
	due, err := dueRows(rows, req, r.Clock.Now())
	if err != nil {
		return rep, err
	}
	s := newSession(r, req)
	for _, p := range due {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if err := s.handle(ctx, p); err != nil {
			return rep, err
		}
		now, err := r.current(p.Path)
		if err != nil {
			return rep, err
		}
		if now != nil {
			rep.Results = append(rep.Results, rowResult(*now))
		}
	}
	if req.RetryNow {
		return rep, s.learnMains(ctx)
	}
	return rep, nil
}

func rowResult(p db.AutomationPush) RowResult {
	return RowResult{Path: p.Path, WorkbenchID: p.WorkbenchID, Op: p.Op, State: p.State, Detail: p.Detail, Generation: p.Generation}
}

// current is the stored row of path, nil when it is gone.
func (r *Runner) current(path string) (*db.AutomationPush, error) {
	p, err := r.DB.GetAutomationPush(path)
	if errors.Is(err, db.ErrAutomationPushNotFound) {
		return nil, nil
	}
	return p, err
}

func (r *Runner) reached(point string) error {
	if r.after == nil {
		return nil
	}
	return r.after(point)
}

func (r *Runner) scratch() string { return filepath.Join(r.WorkspaceDir, scratchDir) }

func (r *Runner) options(folder string) workbenchgit.Options {
	var o workbenchgit.Options
	if r.GitOptions != nil {
		o = r.GitOptions(folder)
	}
	o.Folder, o.Scratch = folder, r.scratch()
	// Output that is still open when git ends would count as a failed attempt,
	// and the third one tells the owner.
	run := o.Run
	if run == nil {
		run = workbenchgit.DefaultRunner()
	}
	o.Run = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		return run(gitbin.WithOutputFiles(ctx), dir, stdin, name, args...)
	}
	return o
}

// session is one run under the lock.
type session struct {
	*Runner
	byPath bool // the owner asked for this very recipe
	mains  *mains
}

func newSession(r *Runner, req Request) *session {
	return &session{Runner: r, byPath: req.Path != "", mains: newMains(filepath.Join(r.scratch(), mainBranchesFile))}
}

// handle does what one row needs.
func (s *session) handle(ctx context.Context, p db.AutomationPush) error {
	stepOnly := p.State == db.PushPushed || p.State == db.PushIdle && !p.Synced
	if stepOnly {
		return s.step(ctx, p, workbenchgit.MainRef{})
	}
	for range maxRaces {
		rc, ready, err := s.ready(ctx, p, s.locate)
		if err != nil || !ready {
			return err
		}
		raced, err := s.send(ctx, p, rc)
		if !raced || err != nil {
			return err
		}
	}
	return s.fail(p, failMoment, "Main or the folder kept changing during the push.")
}

// finder is locate or place.
type finder func(context.Context, db.AutomationPush) (recipe, string, error)

// ready checks that p may be sent from its folder now (spec §1 rules 1 and
// 4). When it may not, the row holds the reason already.
func (s *session) ready(ctx context.Context, p db.AutomationPush, find finder) (rc recipe, ok bool, err error) {
	rc, reason, err := find(ctx, p)
	if err != nil {
		return rc, false, s.failed(ctx, p, err)
	}
	if reason != "" {
		return rc, false, s.setAside(p, reason)
	}
	if p.Op == db.PushOpDelete {
		present, err := filePresent(p.Path)
		if err != nil {
			return rc, false, s.failed(ctx, p, err)
		}
		if present {
			return rc, false, s.awaitRemoval(p)
		}
	}
	return rc, true, nil
}

// recipe is where a row's recipe lives.
type recipe struct {
	folder    db.WorkbenchFolder
	o         workbenchgit.Options
	rel, slug string
	key       string // the repository, as mains knows it
}

// recipeFolder is the folder whose automations directory holds path.
func recipeFolder(path string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(path)))
}

const notInGit = "The folder's automations are not kept in git."

// locate finds the row's folder; reason says why the recipe stays on this
// Mac.
func (s *session) locate(ctx context.Context, p db.AutomationPush) (rc recipe, reason string, err error) {
	rc, reason, err = s.place(ctx, p)
	if err != nil || reason != "" {
		return rc, reason, err
	}
	fa, err := workbenchgit.ReadFolderAutomations(ctx, rc.o)
	if err != nil {
		return rc, "", err
	}
	if fa.State != workbenchgit.AutomationsGit {
		return rc, notInGit, nil
	}
	rc.key, err = repositoryKey(rc.folder.FolderPath)
	return rc, "", err
}

// place is the part of locate that runs no git: the folder is on the bench,
// at its path, and not switched to Only on This Mac. It leaves rc.key empty.
func (s *session) place(ctx context.Context, p db.AutomationPush) (rc recipe, reason string, err error) {
	dir := recipeFolder(p.Path)
	slug, isRecipe := strings.CutSuffix(filepath.Base(p.Path), recipeExt)
	if !isRecipe || automations.WorkbenchDir(dir) != filepath.Dir(p.Path) {
		return rc, "The file is not a workbench recipe.", nil
	}
	folder, err := s.DB.LiveFolderByPath(ctx, s.DB, dir)
	if errors.Is(err, db.ErrWorkbenchNotFound) || err == nil && folder.WorkbenchID != p.WorkbenchID {
		return rc, "The folder left the workbench.", nil
	}
	if err != nil {
		return rc, "", err
	}
	moved, err := folderMoved(folder.FolderPath)
	if err != nil {
		return rc, "", err
	}
	if moved {
		return rc, "The folder is no longer at its path.", nil
	}
	rc = recipe{folder: *folder, o: s.options(folder.FolderPath), slug: slug}
	local, err := devpack.HasOwnGitExclude(folder.FolderPath, devpack.AutomationsExcludeLine)
	if err != nil {
		return rc, "", err
	}
	if local {
		return rc, notInGit, nil
	}
	rc.rel, err = filepath.Rel(dir, p.Path)
	return rc, "", err
}

// folderMoved: stored paths are resolved when a folder is added, so a link at
// dir or above it leads to another place.
func folderMoved(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || err == nil && !info.IsDir() {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	return resolved != dir, err
}

func filePresent(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// awaitRemoval waits for a deleted recipe's file to go. One that stays is
// indexed again by the next scan, so main keeps it too.
func (s *session) awaitRemoval(p db.AutomationPush) error {
	due := p.QueuedAt.Add(deleteGrace)
	if !s.Clock.Now().Before(due) {
		return s.setAside(p, "The recipe's file is still in the folder.")
	}
	return s.finish(p, db.AutomationPushResult{State: db.PushPending, Attempts: p.Attempts, NextAttemptAt: &due})
}

// send compares the row's text with a fresh main and pushes it when it has
// to. raced: main moved meanwhile, and nothing was written.
func (s *session) send(ctx context.Context, p db.AutomationPush, rc recipe) (raced bool, err error) {
	reused := s.mains.has(rc.key)
	main, err := s.mains.fetch(ctx, rc.key, rc.o)
	if noOrigin(err) {
		return false, s.setAside(p, "The repository has no origin.")
	}
	if err != nil {
		return false, s.fetchFailed(ctx, p, err)
	}
	c, err := compare(ctx, rc, p, main)
	if err != nil {
		return false, s.failed(ctx, p, err)
	}
	switch c.verdict {
	case verdictAlreadyThere:
		return false, s.onMain(ctx, p, c.approved, main)
	case verdictIdle:
		return false, s.setAside(p, "The text is committed on the folder's branch.")
	case verdictConflict:
		if reused { // main may have moved since; nothing tries a conflict again
			s.mains.moved(rc.key)
			return s.send(ctx, p, rc)
		}
		if err := s.settle(p, db.PushConflict, ""); err != nil {
			return false, err
		}
		bringMain(ctx, rc, main)
		return false, nil
	case verdictPush:
	}
	return s.push(ctx, p, rc, main)
}

// comparison is what the row needs against main.
type comparison struct {
	verdict  verdict
	approved string // the approved text's blob
	head     string // the commit HEAD named
}

func compare(ctx context.Context, rc recipe, p db.AutomationPush, main workbenchgit.MainRef) (c comparison, err error) {
	versions, err := workbenchgit.ReadRecipeVersions(ctx, rc.o, rc.rel, main)
	if err != nil {
		return c, err
	}
	if p.Op == db.PushOpWrite {
		if c.approved, err = workbenchgit.RecipeBlobID(ctx, rc.o, []byte(p.RecipeText)); err != nil {
			return c, err
		}
	}
	base, err := workbenchgit.ReadRecipeBase(ctx, rc.o, rc.rel, string(p.BaseCommit), main)
	if err != nil {
		return c, err
	}
	behind, err := workbenchgit.IsAncestor(ctx, rc.o, p.PushedCommit, base.MergeCommit)
	if err != nil {
		return c, err
	}
	c.verdict, c.head = decide(p, versions, base, c.approved, behind), versions.HeadCommit
	return c, nil
}

// push makes the commit and pushes it, unless the row or its folder changed
// meanwhile.
func (s *session) push(ctx context.Context, p db.AutomationPush, rc recipe, main workbenchgit.MainRef) (raced bool, err error) {
	commit, blob, err := workbenchgit.BuildRecipeCommit(ctx, rc.o, workbenchgit.RecipeCommit{
		Rel: rc.rel, Slug: rc.slug, Delete: p.Op == db.PushOpDelete, Text: []byte(p.RecipeText), Main: main,
	})
	if err != nil {
		return false, s.failed(ctx, p, err)
	}
	if err := s.reached("built"); err != nil {
		return false, err
	}
	last, lastErr := lastCheckPush, error(nil)
	o := rc.o
	o.BeforePush = func(ctx context.Context) error {
		if last, lastErr = s.lastCheck(ctx, p, rc, main); last == lastCheckPush && lastErr == nil {
			return nil
		}
		return errStopped
	}
	outcome, err := workbenchgit.PushRecipeCommit(ctx, o, commit, main)
	if errors.Is(err, errStopped) {
		if last == lastCheckAgain {
			s.mains.moved(rc.key)
		}
		return last == lastCheckAgain, lastErr
	}
	if err != nil {
		return false, s.failed(ctx, p, err)
	}
	if err := s.reached("pushed"); err != nil {
		return false, err
	}
	switch outcome.Verdict {
	case workbenchgit.PushOK:
		s.mains.moved(rc.key)
		return false, s.onMain(ctx, p, blob, workbenchgit.MainRef{Branch: main.Branch, Commit: commit})
	case workbenchgit.PushRaced:
		s.mains.moved(rc.key)
		return true, nil
	case workbenchgit.PushRemoteRefused:
		return false, s.settle(p, db.PushRefusedRemote, outcome.Detail)
	case workbenchgit.PushHookRefused:
		return false, s.settle(p, db.PushRefusedHook, outcome.Detail)
	case workbenchgit.PushTimedOut:
		return false, s.fail(p, failPushTime, "The repository's pre-push hook did not finish in 5 minutes.")
	case workbenchgit.PushUnreachable:
		return false, s.fail(p, failNetwork, outcome.Detail)
	default:
		// The words are the server's or the hook's: they say nothing about
		// this Mac (isLocalTrouble).
		return false, s.fail(p, failSetup, outcome.Detail)
	}
}

var errStopped = errors.New("the recipe is not to be pushed any more")

// lastResult is what the check before git push found.
type lastResult int

const (
	lastCheckPush  lastResult = iota
	lastCheckStop             // the row says why, or is not this one any more
	lastCheckAgain            // the comparison came out differently: start again from step 1
)

// lastCheck repeats, directly before git push, what the push was decided on:
// the owner's choices, saves and commits do not take the lock. The longest
// reads go first. A commit made during them shows in HEAD, git's last answer;
// the choices kept without git and the row are read after it. A change made
// after its own read here, or while git push and its pre-push hook run, is
// not seen: nothing can be asked between the hook and the sending.
func (s *session) lastCheck(ctx context.Context, p db.AutomationPush, rc recipe, main workbenchgit.MainRef) (lastResult, error) {
	c, err := compare(ctx, rc, p, main)
	if err != nil {
		return lastCheckStop, s.failed(ctx, p, err)
	}
	if c.verdict != verdictPush {
		return lastCheckAgain, nil
	}
	if _, ok, err := s.ready(ctx, p, s.locate); !ok || err != nil {
		return lastCheckStop, err
	}
	head, err := workbenchgit.HeadCommit(ctx, rc.o)
	if err != nil {
		return lastCheckStop, s.failed(ctx, p, err)
	}
	if head != c.head {
		return lastCheckAgain, nil
	}
	if _, ok, err := s.ready(ctx, p, s.place); !ok || err != nil {
		return lastCheckStop, err
	}
	now, err := s.current(p.Path)
	if err != nil || now == nil || now.Generation != p.Generation || now.WorkbenchID != p.WorkbenchID {
		return lastCheckStop, err
	}
	return lastCheckPush, nil
}

// onMain records that main holds the row's text as blob, seen in main.Commit,
// and brings the folder into step.
func (s *session) onMain(ctx context.Context, p db.AutomationPush, blob string, main workbenchgit.MainRef) error {
	res := db.AutomationPushResult{State: db.PushPushed, PushedBlob: blob, PushedCommit: main.Commit}
	written, err := s.DB.FinishAutomationPush(p, res, s.Clock.Now())
	if err != nil {
		return err
	}
	if !written {
		if err := s.recordPushed(p, blob, main.Commit); err != nil || p.Op != db.PushOpDelete {
			return err
		}
		return s.restoredTooLate(p.Path)
	}
	if err := s.reached("written"); err != nil {
		return err
	}
	p.State, p.PushedBlob, p.PushedCommit, p.Synced, p.Attempts = res.State, blob, main.Commit, false, 0
	return s.step(ctx, p, main)
}

// recordPushed keeps what main took on a row that changed during the push: a
// newer save, or a merge that gave it to another workbench. Without it the
// next run would read the app's own push as somebody else's change.
func (s *session) recordPushed(p db.AutomationPush, blob, commit string) error {
	err := s.DB.RecordPushedBlob(p, blob, commit)
	if !errors.Is(err, db.ErrAutomationPushNotFound) {
		return err
	}
	now, err := s.current(p.Path)
	if err != nil || now == nil {
		return err
	}
	return s.DB.RecordPushedBlob(*now, blob, commit)
}

// restoredTooLate settles a recipe that Restore brought back while git push
// sent its deletion. Restore still saw the recipe on main and left the row
// idle, which nothing takes up again, but main has lost it: a conflict, as for
// a Restore that comes after the deletion. The owner is not told yet. A row in
// any other state has a newer choice or save and keeps it.
func (s *session) restoredTooLate(path string) error {
	now, err := s.current(path)
	if err != nil || now == nil || now.Op != db.PushOpWrite || now.State != db.PushIdle {
		return err
	}
	next := unsettled(*now)
	next.State = db.PushConflict
	err = s.DB.ResolveAutomationPush(*now, next, s.Clock.Now())
	if errors.Is(err, db.ErrAutomationPushChanged) {
		return nil
	}
	return err
}

// step brings the folder of a row into step: one that is pushed, or one that
// Restore left idle with its file still to be put in step. main is zero on a
// later try; it is then read without the network. A folder that is no longer
// pushed from, which it can become during the push too, has nothing to bring
// into step.
func (s *session) step(ctx context.Context, p db.AutomationPush, main workbenchgit.MainRef) error {
	if s.Step == nil {
		return s.stepDone(p)
	}
	rc, reason, err := s.locate(ctx, p)
	if err != nil {
		return s.stepFailed(ctx, p, err)
	}
	if reason != "" {
		return s.stepDone(p)
	}
	if main == (workbenchgit.MainRef{}) {
		if main, err = s.stepTarget(ctx, p, rc); err != nil {
			return s.stepFailed(ctx, p, err)
		}
		if main.Commit == "" {
			return s.stepDone(p)
		}
	}
	done, err := s.Step(ctx, rc.o, workbenchgit.RecipeStep{Rel: rc.rel, Main: main})
	if err != nil || !done {
		return s.stepFailed(ctx, p, err)
	}
	return s.stepDone(p)
}

var errNoLocalMain = errors.New("the folder has no origin/main yet")

// stepTarget is the commit a later try of the step goes to: the pushed one,
// not what main got since, or the main this Mac knows for a row that Restore
// left idle. No commit: as far as this Mac knows, main no longer has the
// pushed one, or it got a text the owner has not seen since Restore, and the
// step must not bring either into the folder.
func (s *session) stepTarget(ctx context.Context, p db.AutomationPush, rc recipe) (workbenchgit.MainRef, error) {
	main, found, err := s.mains.local(ctx, rc.key, rc.o)
	if err != nil {
		return main, err
	}
	if p.State != db.PushPushed {
		if !found {
			return main, errNoLocalMain
		}
		return s.restoredTarget(ctx, p, rc, main)
	}
	// Without a ref main.Commit is "", which has no ancestor. A clone whose
	// refspec leaves main out does not move origin/main when it pushes, so
	// main may have the commit all the same; the two look alike from here.
	has, err := workbenchgit.IsAncestor(ctx, rc.o, p.PushedCommit, main.Commit)
	if err != nil || !has {
		return workbenchgit.MainRef{}, err
	}
	main.Commit = p.PushedCommit
	return main, nil
}

// restoredTarget is main while it holds what Restore found there.
func (s *session) restoredTarget(ctx context.Context, p db.AutomationPush, rc recipe, main workbenchgit.MainRef) (workbenchgit.MainRef, error) {
	versions, err := workbenchgit.ReadRecipeVersions(ctx, rc.o, rc.rel, main)
	if err != nil {
		return main, err
	}
	known, err := ownerKnows(ctx, rc, p, versions.Main)
	if err != nil || !known {
		return workbenchgit.MainRef{}, err
	}
	return main, nil
}

func (s *session) stepDone(p db.AutomationPush) error {
	return s.finish(p, db.AutomationPushResult{State: p.State, Synced: true, KeepNotified: true})
}

// stepFailed plans the step's next try; err may be nil.
func (s *session) stepFailed(ctx context.Context, p db.AutomationPush, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	res := db.AutomationPushResult{State: p.State, Attempts: p.Attempts + 1, KeepNotified: true}
	if err != nil {
		res.Detail = cutDetail(err.Error())
	}
	res.NextAttemptAt = s.in(stepWait(res.Attempts))
	return s.finish(p, res)
}

func (s *session) setAside(p db.AutomationPush, reason string) error {
	return s.finish(p, db.AutomationPushResult{State: db.PushIdle, Detail: reason, Synced: true})
}

// settle ends the row in a state that no timer moves on. The owner was told
// once when it was in the same state before.
func (s *session) settle(p db.AutomationPush, state, detail string) error {
	return s.finish(p, db.AutomationPushResult{State: state, Detail: cutDetail(detail), KeepNotified: state == p.State})
}

// finish writes res over p and keeps what is known about main. A row that
// changed meanwhile keeps its newer state.
func (s *session) finish(p db.AutomationPush, res db.AutomationPushResult) error {
	res.PushedBlob, res.PushedCommit = p.PushedBlob, p.PushedCommit
	_, err := s.DB.FinishAutomationPush(p, res, s.Clock.Now())
	return err
}

func (s *session) in(wait time.Duration) *time.Time {
	at := s.Clock.Now().Add(wait)
	return &at
}
