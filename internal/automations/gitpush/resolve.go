package gitpush

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// The owner's three choices about a recipe that main refuses or changed (spec
// 2026-12-27 §6). None waits for a push that runs: the row's next generation
// stops it, unless it was sent already. The order is file, row, folder step,
// so that a press after a crash finishes what the first one began.

// KeepMine sends the text the queue holds over the version of main the owner
// compared it with, mainBlob ("" for no file).
func (r *Runner) KeepMine(ctx context.Context, path, mainBlob string) error {
	p, err := r.choiceRow(path, db.PushConflict)
	if err != nil {
		return err
	}
	seen, err := newSession(r, Request{}).look(ctx, *p)
	if err != nil {
		return err
	}
	if seen.blob != mainBlob {
		return fmt.Errorf("%s changed again: compare once more", seen.main.Branch)
	}
	next := unsettled(*p)
	next.State, next.QueuedAt = db.PushPending, r.Clock.Now()
	next.PushedBlob, next.PushedCommit = seen.blob, seen.main.Commit
	// The owner chose this text for main, committed on a branch or not.
	next.SavedHere = true
	return r.DB.ResolveAutomationPush(*p, next, r.Clock.Now())
}

// TakeMain puts main's version into the folder in place of the owner's, or
// removes the file when main has none.
func (r *Runner) TakeMain(ctx context.Context, path string) error {
	p, err := r.choiceRow(path, db.PushConflict)
	if err != nil {
		return err
	}
	s := newSession(r, Request{})
	seen, err := s.look(ctx, *p)
	if err != nil {
		return err
	}
	if err := r.unchanged(*p); err != nil {
		return err
	}
	if err := r.putRecipe(ctx, *p, seen.text); err != nil {
		return err
	}
	if err := r.reached("file"); err != nil {
		return err
	}
	// recipe_text stays the owner's: nobody approved main's text here.
	next := unsettled(*p)
	next.State, next.SavedHere = db.PushPushed, false
	next.PushedBlob, next.PushedCommit = seen.blob, seen.main.Commit
	if seen.text != nil {
		next.Op = db.PushOpWrite
	}
	if err := r.resolve(p, &next); err != nil {
		return err
	}
	return s.step(ctx, next, seen.main)
}

// Restore brings a deleted recipe back, turned off and unconfirmed. When main
// got a text the owner does not know, the row becomes a conflict and the
// folder is left alone: a folder built on main's text would let the next save
// overwrite it.
func (r *Runner) Restore(ctx context.Context, path string) error {
	p, rc, main, err := r.fetchForRestore(ctx, path)
	if err != nil {
		return err
	}
	versions, err := workbenchgit.ReadRecipeVersions(ctx, rc.o, rc.rel, main)
	if err != nil {
		return err
	}
	known, err := ownerKnows(ctx, rc, *p, versions.Main)
	if err != nil {
		return err
	}
	if err := errors.Join(r.unchanged(*p), noOtherFile(*p)); err != nil {
		return err
	}
	if err := r.putRecipe(ctx, *p, &p.RecipeText); err != nil {
		return err
	}
	if err := r.reached("file"); err != nil {
		return err
	}
	next := unsettled(*p)
	next.Op, next.State, next.SavedHere = db.PushOpWrite, db.PushIdle, false
	if !known {
		now := r.Clock.Now()
		next.State, next.NotifiedAt = db.PushConflict, &now // the owner is looking at it
	}
	if err := r.resolve(p, &next); err != nil || !known {
		return err
	}
	return newSession(r, Request{}).step(ctx, next, main)
}

// fetchForRestore fetches main and reads the row after it, which may take a
// while.
func (r *Runner) fetchForRestore(ctx context.Context, path string) (*db.AutomationPush, recipe, workbenchgit.MainRef, error) {
	fail := func(err error) (*db.AutomationPush, recipe, workbenchgit.MainRef, error) {
		return nil, recipe{}, workbenchgit.MainRef{}, err
	}
	first, err := r.restorable(path)
	if err != nil {
		return fail(err)
	}
	rc, err := newSession(r, Request{}).inGit(ctx, *first)
	if err != nil {
		return fail(err)
	}
	// The name of main is not remembered: only the push writes that file,
	// under its lock.
	main, err := workbenchgit.FetchMain(ctx, rc.o)
	switch {
	case workbenchgit.IsNetworkError(err):
		return fail(fmt.Errorf("nothing was changed: restoring needs the network: %w", err))
	case errors.Is(err, workbenchgit.ErrForkPushURL):
		return fail(errors.New("nothing was changed: " + strings.TrimSuffix(forkPushText, ".")))
	case err != nil:
		return fail(fmt.Errorf("nothing was changed: asking origin for main: %w", err))
	}
	now, err := r.restorable(path)
	if err != nil {
		return fail(err)
	}
	if now.Generation != first.Generation {
		return fail(fmt.Errorf("%s: %w", path, db.ErrAutomationPushChanged))
	}
	return now, rc, main, nil
}

// restorable is the row of a deletion that main did not take, its file still
// free.
func (r *Runner) restorable(path string) (*db.AutomationPush, error) {
	p, err := r.choiceRow(path, db.PushRefusedHook, db.PushIdle)
	if err != nil {
		return nil, err
	}
	if p.Op != db.PushOpDelete {
		return nil, fmt.Errorf("%s was not deleted here: %w", path, db.ErrAutomationPushChanged)
	}
	return p, noOtherFile(*p)
}

// noOtherFile refuses when a file with another text is at the recipe's path.
func noOtherFile(p db.AutomationPush) error {
	info, err := os.Lstat(p.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		text, err := os.ReadFile(p.Path)
		if err != nil {
			return err
		}
		if string(text) == p.RecipeText {
			return nil
		}
	}
	return fmt.Errorf("another file is already at %s", p.Path)
}

// ownerKnows reports whether mainBlob, the recipe on main, is the row's text
// or the version main had when the app last saw it.
func ownerKnows(ctx context.Context, rc recipe, p db.AutomationPush, mainBlob string) (bool, error) {
	if p.PushedCommit != "" && mainBlob == p.PushedBlob {
		return true, nil
	}
	if mainBlob == "" {
		return false, nil
	}
	own, err := workbenchgit.RecipeBlobID(ctx, rc.o, []byte(p.RecipeText))
	return own == mainBlob, err
}

// choiceRow is the row of path when it is in one of states.
func (r *Runner) choiceRow(path string, states ...string) (*db.AutomationPush, error) {
	p, err := r.DB.GetAutomationPush(path)
	if err != nil {
		return nil, err
	}
	for _, state := range states {
		if p.State == state {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%s is %s now, there is nothing to choose: %w", path, p.State, db.ErrAutomationPushChanged)
}

// unchanged fails when the row is no longer the one that was read.
func (r *Runner) unchanged(read db.AutomationPush) error {
	now, err := r.DB.GetAutomationPush(read.Path)
	if err != nil {
		return err
	}
	if now.Generation != read.Generation || now.State != read.State || now.WorkbenchID != read.WorkbenchID {
		return fmt.Errorf("%s: %w", read.Path, db.ErrAutomationPushChanged)
	}
	return nil
}

// unsettled is p with nothing left of its last attempt.
func unsettled(p db.AutomationPush) db.AutomationPush {
	p.Synced, p.Detail, p.Attempts, p.NextAttemptAt, p.NotifiedAt = false, "", 0, nil, nil
	return p
}

// resolve writes next over read and makes next the stored row.
func (r *Runner) resolve(read, next *db.AutomationPush) error {
	if err := r.DB.ResolveAutomationPush(*read, *next, r.Clock.Now()); err != nil {
		return err
	}
	next.Generation++
	return r.reached("written")
}

// putRecipe writes text as the recipe's file, or removes it for nil, and scans
// the folder.
func (r *Runner) putRecipe(ctx context.Context, p db.AutomationPush, text *string) error {
	dir := filepath.Dir(p.Path)
	if err := automations.RefuseLinkedRecipeDir(dir); err != nil {
		return err
	}
	ix := automations.NewIndexer(r.DB, r.WorkspaceDir, r.Clock)
	scope := automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: p.WorkbenchID}
	if text != nil {
		_, err := ix.WriteRecipe(ctx, scope, dir, p.Path, []byte(*text))
		return err
	}
	if err := os.Remove(p.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := ix.RescanFolder(ctx, scope, dir)
	return err
}

// onMainNow is a recipe on main as this Mac knows it.
type onMainNow struct {
	main workbenchgit.MainRef
	blob string
	text *string // nil: main has no such file
}

// look reads the recipe on main without the network.
func (s *session) look(ctx context.Context, p db.AutomationPush) (seen onMainNow, err error) {
	rc, err := s.inGit(ctx, p)
	if err != nil {
		return seen, err
	}
	main, found, err := s.mains.local(ctx, rc.key, rc.o)
	if err != nil {
		return seen, err
	}
	if !found {
		return seen, errNoLocalMain
	}
	seen.main = main
	versions, err := workbenchgit.ReadRecipeVersions(ctx, rc.o, rc.rel, main)
	if err != nil || versions.Main == "" {
		return seen, err
	}
	text, err := workbenchgit.RecipeText(ctx, rc.o, versions.Main)
	if err != nil {
		return seen, err
	}
	seen.blob, seen.text = versions.Main, new(string)
	*seen.text = string(text)
	return seen, nil
}

// inGit is locate for a choice: a folder that is not pushed from has none.
func (s *session) inGit(ctx context.Context, p db.AutomationPush) (recipe, error) {
	rc, reason, err := s.locate(ctx, p)
	if err == nil && reason != "" {
		err = errors.New(reason)
	}
	return rc, err
}
