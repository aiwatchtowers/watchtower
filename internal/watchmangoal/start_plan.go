package watchmangoal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/plantask"
	"watchtower/internal/watchman"
)

const (
	// maxPlanFiles, maxPlanTasks and maxPlanTitle bound what the start turn
	// reads of the goal's plans: files, tasks of all of them together, and
	// runes of one title. What is left out is counted in the data.
	maxPlanFiles = 3
	maxPlanTasks = 100
	maxPlanTitle = 160
	// maxPlanFileBytes is how much of one plan file is read.
	maxPlanFileBytes = 512 << 10
)

// The notes of planData and planFileData.
const (
	planNone       = "No target of this goal names a plan file. The goal may still have one: it is not known here."
	planUnread     = "The plans of this goal could not be read."
	planFileAbsent = "This file is not in the folders of the goal's sessions or of its workbench."
	planFileUnread = "This file could not be read."
	planFileEmpty  = "No task heading (### Task N: title) was found in this file."
	planFileCut    = "This file is too long: only its start was read, and later tasks are missing here and in the count."
)

// startData is what only the start turn's data holds; owner is every
// check-in's.
type startData struct {
	owner  *CheckinOwnerLines
	reply  string
	unread []int64 // the asked sessions whose text was not read, or only in part
	plan   *planData
}

// planData is the plans that the targets of a goal name. Note says why there is none.
type planData struct {
	Files         []planFileData `json:"files"`
	FilesNotShown int            `json:"files_not_shown,omitempty"`
	Note          string         `json:"note,omitempty"`
}

type planFileData struct {
	Path          string   `json:"path"`
	Tasks         []string `json:"tasks"` // "Task N: title", in file order
	TasksNotShown int      `json:"tasks_not_shown,omitempty"`
	Note          string   `json:"note,omitempty"`
}

// goalPlan reads the tasks of the plan files goal and the targets under it
// name ("<path>.md — Task N" in an intent; a dismissed target's does not
// count). What cannot be read is said in the data and logged by id and error
// class, and the turn goes on; only a cancelled ctx is an error. It reads
// files, so never call it in a transaction.
func goalPlan(ctx context.Context, d *db.DB, goal int64, logf func(string, ...any)) (*planData, error) {
	skipped := func(err error) {
		if logf != nil {
			// Id and class only, never the error's text (FILES-01).
			logf("watchman start turn of goal %d: a plan was not read (%s)", goal, logredact.Class(err))
		}
	}
	out := &planData{Files: []planFileData{}}
	paths, folders, err := goalPlanFiles(ctx, d, goal)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		skipped(err)
		out.Note = planUnread
		return out, nil
	}
	if len(paths) == 0 {
		out.Note = planNone
		return out, nil
	}
	if len(paths) > maxPlanFiles {
		out.FilesNotShown = len(paths) - maxPlanFiles
		paths = paths[:maxPlanFiles]
	}
	room := maxPlanTasks
	for _, path := range paths {
		f := planFileData{Path: watchman.Clip(oneLine(watchman.Redact(path)), maxPlanTitle), Tasks: []string{}}
		text, err := readGoalPlan(folders, path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			f.Note = planFileAbsent
		case err != nil:
			f.Note = planFileUnread
		case len(text) > maxPlanFileBytes:
			f.Note, text = planFileCut, text[:maxPlanFileBytes]
		}
		if err != nil {
			skipped(err)
		}
		for _, t := range plantask.Tasks(text) {
			if room == 0 {
				f.TasksNotShown++
				continue
			}
			room--
			f.Tasks = append(f.Tasks, watchman.Clip(fmt.Sprintf("Task %d: %s", t.N, oneLine(watchman.Redact(t.Title))), maxPlanTitle))
		}
		if f.Note == "" && len(f.Tasks)+f.TasksNotShown == 0 {
			f.Note = planFileEmpty
		}
		out.Files = append(out.Files, f)
	}
	return out, nil
}

// goalPlanFiles are the plan files goal's targets name, each once in the order
// of the targets, and the folders to look for them in: those of the sessions on
// the goal itself, then those under it, then the workbench's own.
func goalPlanFiles(ctx context.Context, d *db.DB, goal int64) (paths []string, folders []db.PlanFolder, err error) {
	targets, err := d.PlanTargets(ctx, goal)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range targets {
		if path, _, ok := plantask.Ref(t.Intent); ok && t.Status != "dismissed" && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil, nil, nil
	}
	if folders, err = d.PlanFolders(ctx, goal); err != nil {
		return nil, nil, err
	}
	rank := func(f db.PlanFolder) int {
		switch f.Target {
		case goal:
			return 0
		case 0:
			return 2
		}
		return 1
	}
	slices.SortStableFunc(folders, func(a, b db.PlanFolder) int { return cmp.Compare(rank(a), rank(b)) })
	return paths, folders, nil
}

// readGoalPlan is the plan file path in the first of folders that has a
// readable copy, one byte over maxPlanFileBytes when it is longer. Without
// one: fs.ErrNotExist when no folder has the file, else why a copy could not
// be read.
func readGoalPlan(folders []db.PlanFolder, path string) (string, error) {
	failed := fs.ErrNotExist
	for _, f := range folders {
		text, err := plantask.ReadLimit(f.Path, path, maxPlanFileBytes+1)
		if err == nil {
			return text, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			failed = err
		}
	}
	return "", failed
}
