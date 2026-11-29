package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// nestedClockEvery is how many entries the nested walk visits between two
// looks at the clock and the context.
const nestedClockEvery = 1024

// regenerableCaches names the dependency and build caches W9's walk skips
// at any depth: a `.git` inside them is a package manager's checkout
// (`.build/checkouts/<pkg>/.git`, `node_modules/**/.git`), rebuilt on
// demand, not someone's work. A `.build` is one only when SwiftPM made it
// (swiftPMBuildAt); any other `.build` is walked (#2414 item 5). A
// DerivedData folder of another name,
// recognised by its content near the root (derivedDataByContent), is one
// too. A listed worktree placed inside one is still found by catchNested's
// listing check, which does not walk.
var regenerableCaches = map[string]bool{
	".build":       true,
	"node_modules": true,
	"DerivedData":  true,
	"Pods":         true,
	".swiftpm":     true,
}

// errNestedFound ends the walk at the first nested repository.
var errNestedFound = errors.New("nested repository found")

// findNestedRepository walks root, not following symlinks, for a `.git`
// file or directory other than root's own, outside the regenerable caches,
// and returns its parent ("" for none). An unreadable entry, a cancelled context or a walk over budget is
// an error: the caller keeps the worktree (fail closed).
func findNestedRepository(ctx context.Context, root string, budget time.Duration) (string, error) {
	deadline := time.Now().Add(budget)
	own := filepath.Join(root, ".git")
	found, seen := "", 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && path != own {
			found = filepath.Dir(path)
			return errNestedFound
		}
		if d.IsDir() && path != root && (path == own || regenerableCaches[d.Name()]) &&
			(d.Name() != ".build" || swiftPMBuildAt(path)) {
			return filepath.SkipDir
		}
		if d.IsDir() && path != root && withinDerivedDataDepth(root, path) && derivedDataAt(path) {
			// Skipped only when nothing but its own package clones holds a
			// .git (fix round 1, F3): an independent clone inside is walked
			// to, and keeps the worktree.
			foreign, err := holdsForeignGit(ctx, foundBuild{path: path, name: d.Name(), kind: derivedDataKind},
				time.Until(deadline))
			if err != nil {
				return err
			}
			if foreign == "" {
				return filepath.SkipDir
			}
			// The clone the check found is the one reported (fix round 2,
			// R2-4): the walk on would skip by other rules.
			found = filepath.Dir(foreign)
			return errNestedFound
		}
		seen++
		if seen%nestedClockEvery == 0 {
			return nestedWalkLimit(ctx, deadline, budget)
		}
		return nil
	})
	if errors.Is(err, errNestedFound) {
		return found, nil
	}
	if err != nil {
		return "", fmt.Errorf("looking for a repository nested in %s: %w", root, err)
	}
	return "", nil
}

// swiftPMBuildMarkers are what SwiftPM writes into its .build: the
// workspace-state.json file, or the checkouts and repositories folders of
// its package clones and mirrors.
var swiftPMBuildMarkers = []struct {
	name string
	dir  bool
}{{"workspace-state.json", false}, {"checkouts", true}, {"repositories", true}}

// swiftPMBuildAt: the `.build` at dir is SwiftPM's, holding one of
// swiftPMBuildMarkers as a regular file or a real directory (no symlink).
// A marker that cannot be read is not one, so the folder is walked and an
// unreadable entry in it keeps the worktree (fail closed).
func swiftPMBuildAt(dir string) bool {
	for _, m := range swiftPMBuildMarkers {
		fi, err := os.Lstat(filepath.Join(dir, m.name))
		if err == nil && (m.dir && fi.IsDir() || !m.dir && fi.Mode().IsRegular()) {
			return true
		}
	}
	return false
}

func nestedWalkLimit(ctx context.Context, deadline time.Time, budget time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if time.Now().After(deadline) {
		return fmt.Errorf("over the %s budget", budget)
	}
	return nil
}
