package workbenchgit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/devpack"
)

// spareIgnoredWork is the first git-ignored file in the spare at path that
// counts as work, "" when none does — PROJ-18's ignored-work rule
// (catch W10, docs/inventory/workbench.md) in small, because `worktree
// remove` deletes ignored files with the worktree. What passes: a regular
// .DS_Store; the workbench install's own files at the root or at the
// workbench folder's prefix (a settings.local.json holding only our hooks
// and rules, an un-edited workbench skill copy — devpack's judges); and a
// regular file the include copies (includePaths, the very list includeInto
// copies) with the same bytes as the main work tree's; and includeInto's
// own staging folder at the root (a real folder named exactly as makeStage
// names one, isStageName). Anything else — any
// other file, a symlink, a special file, an unreadable one — is work. A done
// ctx stops the walk with its error: not removable this time.
func (r *repo) spareIgnoredWork(ctx context.Context, p paths, path, prefix string, workbenchID int64) (string, error) {
	out, err := r.in(path).git(ctx, "status", "--porcelain", "-z", "--ignored=matching", "--untracked-files=all", "--ignore-submodules=all")
	if err != nil {
		return "", err
	}
	j := spareJudge{root: path, source: p.topLevel, workbenchID: workbenchID, bases: []string{""}}
	if prefix != "" {
		j.bases = append(j.bases, prefix)
	}
	if j.include, err = r.includePaths(ctx, p.topLevel); err != nil {
		return "", err
	}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		rel, ok := strings.CutPrefix(string(entry), "!! ")
		if !ok {
			continue
		}
		if j.isStage(rel) {
			continue // includeInto's own staging folder, left by a killed copy
		}
		if work, err := j.walk(ctx, rel); err != nil || work != "" {
			return work, err
		}
	}
	return "", nil
}

// walk judges the ignored entry rel (a file, or a folder git listed as one
// entry, walked without following symlinks): the first file that is work,
// or "".
func (j spareJudge) walk(ctx context.Context, rel string) (string, error) {
	work := ""
	err := filepath.WalkDir(j.abs(strings.TrimSuffix(rel, "/")), func(fp string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		frel, err := filepath.Rel(j.root, fp)
		if err != nil {
			return err
		}
		passes, err := j.passes(ctx, filepath.ToSlash(frel), d)
		if err != nil {
			return err
		}
		if !passes {
			work = filepath.ToSlash(frel)
			return fs.SkipAll
		}
		return nil
	})
	return work, err
}

// isStage: rel is a real folder at the root named as makeStage names one.
// A file, a symlink or any other name goes through the ignored-work rule.
func (j spareJudge) isStage(rel string) bool {
	name := strings.TrimSuffix(rel, "/")
	if strings.Contains(name, "/") || !isStageName(name) {
		return false
	}
	info, err := os.Lstat(j.abs(name))
	return err == nil && info.IsDir()
}

type spareJudge struct {
	root, source string
	workbenchID  int64
	bases        []string
	include      []string // what the include copies from the source (includePaths); dirs end in "/"
}

// passes: rel is no work. Only a regular file can pass (W10: a symlink
// always counts).
func (j spareJudge) passes(ctx context.Context, rel string, d fs.DirEntry) (bool, error) {
	if !d.Type().IsRegular() {
		return false, nil
	}
	if filepath.Base(rel) == ".DS_Store" {
		return true, nil
	}
	if ours, err := j.integration(rel); err != nil || ours {
		return ours, err
	}
	return j.includedCopy(ctx, rel)
}

// integration: rel is one of the workbench install's files at a base.
func (j spareJudge) integration(rel string) (bool, error) {
	for _, base := range j.bases {
		r, ok := rel, base == ""
		if !ok {
			r, ok = strings.CutPrefix(rel, base+"/")
		}
		if !ok {
			continue
		}
		if r == ".claude/settings.local.json" {
			if ours, err := devpack.SettingsOnlyOurs(j.abs(rel), j.workbenchID); err != nil || ours {
				return ours, err
			}
			continue
		}
		for _, skills := range []string{".claude/skills/", ".agents/skills/"} {
			name, file, ok := strings.Cut(strings.TrimPrefix(r, skills), "/")
			if !strings.HasPrefix(r, skills) || !ok || strings.Contains(file, "/") || !devpack.IsWorkbenchSkillName(name) {
				continue
			}
			if unedited, err := devpack.WorkbenchSkillCopyUnedited(j.abs(strings.TrimSuffix(rel, "/"+file))); err != nil || unedited {
				return unedited, err
			}
		}
	}
	return false, nil
}

// includedCopy: the include copies rel and the source holds a regular file
// with the same bytes there.
func (j spareJudge) includedCopy(ctx context.Context, rel string) (bool, error) {
	if !IncludeCovers(j.include, rel) {
		return false, nil
	}
	src := filepath.Join(j.source, filepath.FromSlash(rel))
	sinfo, err := os.Lstat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !sinfo.Mode().IsRegular() {
		return false, nil
	}
	return sameBytes(ctx, j.abs(rel), src)
}

func (j spareJudge) abs(rel string) string { return filepath.Join(j.root, filepath.FromSlash(rel)) }

// sameBytes compares two regular files in 64 KiB blocks; a done ctx stops
// it with its error.
func sameBytes(ctx context.Context, a, b string) (same bool, err error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, fa.Close()) }()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, fb.Close()) }()
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		na, errA := io.ReadFull(fa, bufA)
		nb, errB := io.ReadFull(fb, bufB)
		if !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false, nil
		}
		endA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		endB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		switch {
		case errA != nil && !endA:
			return false, errA
		case errB != nil && !endB:
			return false, errB
		case endA || endB:
			return endA && endB, nil
		}
	}
}
