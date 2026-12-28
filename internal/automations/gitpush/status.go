package gitpush

import (
	"cmp"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// RecipeStatus is what the app shows about one recipe and its repository's
// main (spec 2026-12-27 §6). The texts are ready to show.
type RecipeStatus struct {
	Path         string `json:"path"`
	WorkbenchID  int64  `json:"workbench_id"`
	FolderID     int64  `json:"folder_id"`
	FolderName   string `json:"folder_name"`
	AutomationID int64  `json:"automation_id"` // 0 = deleted here
	Name         string `json:"name"`
	Op           string `json:"op"`
	State        string `json:"state"` // the queue's, "" = nothing was queued
	Generation   int64  `json:"generation"`
	// Synced: the folder was brought into step after the push. Until then a
	// pushed recipe may still be untracked there.
	Synced     bool    `json:"synced"`
	MainBranch string  `json:"main_branch"`
	Line       string  `json:"line"`
	Banner     *Banner `json:"banner"`
	RowLine    string  `json:"row_line"`
	// ConfirmPushes: confirming the recipe sends it to main.
	ConfirmPushes bool `json:"confirm_pushes"`
	Deleted       bool `json:"deleted"`
	// NeedsNotice: the owner was not told about this refusal yet.
	NeedsNotice bool `json:"needs_notice"`
}

// Comparison is a recipe on main beside this Mac's approved text; nil is no
// file.
type Comparison struct {
	MainText *string `json:"main_text"`
	MineText *string `json:"mine_text"`
	MainBlob string  `json:"main_blob"` // "" for no file
	// Generation is the row's; KeepMine and TakeMain take it and MainBlob.
	Generation int64 `json:"generation"`
}

// fallbackMain names main for a folder whose server was never asked.
const fallbackMain = "main"

// Status is what the app shows about the recipes of the In Git folders, by
// path. It writes nothing and asks no server. A folder git cannot read keeps
// what its queue says and hides nothing of the others.
func Status(ctx context.Context, r *Runner) ([]RecipeStatus, error) {
	folders, err := r.statusFolders()
	if err != nil {
		return nil, err
	}
	ctx = workbenchgit.WithoutLazyFetch(ctx)
	s := newSession(r, Request{})
	out := []RecipeStatus{}
	for _, entries := range folders {
		view, err := s.view(ctx, entries)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			log.Printf("automations git-status: %s: %v", recipeFolder(entries[0].path), err)
		}
		if view == nil {
			continue
		}
		for _, e := range entries {
			if st := view.status(e); st != nil {
				out = append(out, *st)
			}
		}
	}
	slices.SortFunc(out, func(a, b RecipeStatus) int { return cmp.Compare(a.Path, b.Path) })
	return out, nil
}

// entry is one recipe path of a workbench.
type entry struct {
	path string
	live *db.Automation     // nil: not in the app's list
	row  *db.AutomationPush // nil: nothing was queued
}

type folderKey struct {
	dir       string
	workbench int64
}

// statusFolders are the workbench recipes, listed or queued, by folder.
func (r *Runner) statusFolders() (map[folderKey][]entry, error) {
	all, err := r.DB.ListAutomations(db.AutomationFilter{Scope: string(automations.ScopeWorkbench)})
	if err != nil {
		return nil, err
	}
	rows, err := r.DB.ListAutomationPushes()
	if err != nil {
		return nil, err
	}
	folders := map[folderKey][]entry{}
	for i, a := range all {
		key := folderKey{recipeFolder(a.Path), a.ProjectID}
		folders[key] = append(folders[key], entry{path: a.Path, live: &all[i]})
	}
	for i, p := range rows {
		key := folderKey{recipeFolder(p.Path), p.WorkbenchID}
		known := slices.IndexFunc(folders[key], func(e entry) bool { return e.path == p.Path })
		if known >= 0 {
			folders[key][known].row = &rows[i]
			continue
		}
		folders[key] = append(folders[key], entry{path: p.Path, row: &rows[i]})
	}
	return folders, nil
}

// folderView is what git says about a folder's recipes.
type folderView struct {
	folder  db.WorkbenchFolder
	branch  string // main's name
	known   bool   // this Mac has a main to compare with
	recipes workbenchgit.FolderRecipes
}

// view reads the folder of entries; nil when its recipes are not kept in
// git. With an error it is what is known without git.
func (s *session) view(ctx context.Context, entries []entry) (*folderView, error) {
	p := db.AutomationPush{Path: entries[0].path, WorkbenchID: entries[0].workbench()}
	remembered := RememberedMain(s.WorkspaceDir, recipeFolder(p.Path))
	v := &folderView{branch: mainName(workbenchgit.MainRef{}, remembered)}
	rc, reason, err := s.locate(ctx, p)
	if reason != "" {
		return nil, nil
	}
	if v.folder = rc.folder; v.folder.Name == "" {
		v.folder.Name = filepath.Base(recipeFolder(p.Path))
	}
	if err != nil {
		return v, err
	}
	main, found, err := s.mains.local(ctx, rc.key, rc.o)
	if err != nil || !found {
		return v, err
	}
	v.branch = mainName(main, remembered)
	v.recipes, err = workbenchgit.ReadFolderRecipes(ctx, rc.o, readableFiles(entries), main)
	if errors.Is(err, workbenchgit.ErrNotOnThisMac) {
		// A partial clone, or a damaged one: main is not known here.
		log.Printf("automations git-status: %s: %v", recipeFolder(p.Path), err)
		return v, nil
	}
	if err != nil {
		return v, err
	}
	v.known = true
	return v, nil
}

func (e entry) workbench() int64 {
	if e.live != nil {
		return e.live.ProjectID
	}
	return e.row.WorkbenchID
}

// readableFiles are the names of the recipes that are there to compare. git
// reads them in one call, which one unreadable file would fail for all.
func readableFiles(entries []entry) []string {
	var names []string
	for _, e := range entries {
		if info, err := os.Lstat(e.path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(e.path)
		if err != nil {
			continue
		}
		_ = f.Close()
		names = append(names, filepath.Base(e.path))
	}
	return names
}

// status is what is shown for e, nil for nothing.
func (v *folderView) status(e entry) *RecipeStatus {
	st := &RecipeStatus{Path: e.path, WorkbenchID: e.workbench(), FolderID: v.folder.ID, FolderName: v.folder.Name,
		MainBranch: v.branch}
	if e.live == nil {
		return v.deleted(st, e)
	}
	st.AutomationID, st.Name = e.live.ID, e.live.Name
	// The file of a deletion came back: the queue says nothing about it.
	if e.row != nil && e.row.Op == db.PushOpWrite {
		st.Op, st.State, st.Generation, st.Synced = e.row.Op, e.row.State, e.row.Generation, e.row.Synced
		if v.queued(st, *e.row) {
			return st
		}
	}
	if !v.byFile(st, e) {
		return nil
	}
	return st
}

// queued fills st from a row that still has something to send.
func (v *folderView) queued(st *RecipeStatus, p db.AutomationPush) bool {
	words, ok := v.words(p)
	if !ok {
		return false
	}
	st.Line, st.RowLine, st.Banner = words.line, words.rowLine, words.banner
	st.NeedsNotice = words.banner != nil && p.NotifiedAt == nil
	return true
}

// byFile fills st from the file itself, so an edit made after a push is
// noticed; false when there is nothing to compare.
func (v *folderView) byFile(st *RecipeStatus, e entry) bool {
	name := filepath.Base(e.path)
	file := v.recipes.Files[name]
	if !v.known || file == "" {
		return false
	}
	pushed := e.row != nil && e.row.PushedCommit != "" && e.row.PushedBlob == file
	switch {
	case file == v.recipes.Main[name]:
		st.Line = "In Git · on " + v.branch
	case pushed || file == v.recipes.MergeBase[name]:
		st.Line = "In Git · " + v.branch + " has a newer version"
		// Restore came too late to stop the deletion: main has no version.
		if e.row != nil && e.row.State == db.PushIdle && v.recipes.Main[name] == "" {
			st.Line = v.notOnMain()
		}
	case file == v.recipes.Head[name]:
		st.Line = "In Git · committed here, not on " + v.branch + " yet"
	default:
		st.Line, st.Banner, st.ConfirmPushes = v.notOnMain(), v.notConfirmed(), true
	}
	return true
}

// deleted fills st for a recipe that was deleted here while main keeps it.
func (v *folderView) deleted(st *RecipeStatus, e entry) *RecipeStatus {
	p := *e.row
	if present, err := filePresent(p.Path); p.Op != db.PushOpDelete || present || err != nil {
		return nil // a file that is back is listed by the next scan
	}
	st.Op, st.State, st.Generation, st.Synced, st.Deleted = p.Op, p.State, p.Generation, p.Synced, true
	st.Name = deletedName(p)
	switch {
	case p.State == db.PushIdle:
		if !v.known || v.recipes.Main[filepath.Base(p.Path)] == "" {
			return nil
		}
		why := "The deletion was not sent."
		if p.Detail == notInGit {
			why = "This folder was Only on This Mac when you deleted it."
		}
		st.Line, st.Banner = v.notOnMain(), v.deletionKept(why, "")
	case !v.queued(st, p) || st.Banner == nil:
		return nil // simply gone
	}
	st.RowLine = "Deleted here, still on " + v.branch
	return st
}

// deletedName is the name in the deleted text, else its file's.
func deletedName(p db.AutomationPush) string {
	slug := automations.RecipeSlugOf(p.Path)
	recipe, err := automations.ParseRecipe(slug, []byte(p.RecipeText),
		automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: p.WorkbenchID})
	if err != nil || recipe.Name == "" {
		return slug
	}
	return recipe.Name
}

// Compare is the recipe at path on main, as this Mac knows it, beside the
// text the queue holds.
func Compare(ctx context.Context, r *Runner, path string) (Comparison, error) {
	var c Comparison
	p, err := r.DB.GetAutomationPush(path)
	if err != nil {
		return c, err
	}
	seen, err := newSession(r, Request{}).look(ctx, *p)
	if err != nil {
		return c, err
	}
	c.MainText, c.MainBlob, c.Generation = seen.text, seen.blob, p.Generation
	if p.Op == db.PushOpWrite {
		c.MineText = &p.RecipeText
	}
	return c, nil
}
