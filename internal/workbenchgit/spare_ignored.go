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
// .worktreeinclude copy identical to the main work tree's (same bytes, or
// the same link target). Anything else — any other file, a special file, an
// unreadable one — is work.
func (r *repo) spareIgnoredWork(ctx context.Context, p paths, path, prefix string, workbenchID int64) (string, error) {
	out, err := r.in(path).git(ctx, "status", "--porcelain", "-z", "--ignored=matching", "--untracked-files=all", "--ignore-submodules=all")
	if err != nil {
		return "", err
	}
	j := spareJudge{root: path, source: p.topLevel, workbenchID: workbenchID, bases: []string{""}}
	if prefix != "" {
		j.bases = append(j.bases, prefix)
	}
	if list := filepath.Join(p.topLevel, includeFile); fileExists(list) {
		if j.include, err = r.in(p.topLevel).lsIgnored(ctx, "--exclude-from="+list); err != nil {
			return "", err
		}
	}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		rel, ok := strings.CutPrefix(string(entry), "!! ")
		if !ok {
			continue
		}
		work := ""
		err := filepath.WalkDir(filepath.Join(path, filepath.FromSlash(strings.TrimSuffix(rel, "/"))), func(fp string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			frel, err := filepath.Rel(path, fp)
			if err != nil {
				return err
			}
			passes, err := j.passes(filepath.ToSlash(frel), d)
			if err != nil {
				return err
			}
			if !passes {
				work = filepath.ToSlash(frel)
				return fs.SkipAll
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if work != "" {
			return work, nil
		}
	}
	return "", nil
}

type spareJudge struct {
	root, source string
	workbenchID  int64
	bases        []string
	include      []string // what .worktreeinclude matches in the source; dirs end in "/"
}

func (j spareJudge) passes(rel string, d fs.DirEntry) (bool, error) {
	if d.Type().IsRegular() && filepath.Base(rel) == ".DS_Store" {
		return true, nil
	}
	if d.Type().IsRegular() {
		ours, err := j.integration(rel)
		if err != nil || ours {
			return ours, err
		}
	}
	return j.includedCopy(rel, d)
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

// includedCopy: .worktreeinclude covers rel and the source holds the same
// regular file (same bytes) or the same symlink (same target) there.
func (j spareJudge) includedCopy(rel string, d fs.DirEntry) (bool, error) {
	covered := false
	for _, m := range j.include {
		if rel == m || strings.HasSuffix(m, "/") && strings.HasPrefix(rel, m) {
			covered = true
			break
		}
	}
	if !covered {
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
	switch {
	case d.Type()&fs.ModeSymlink != 0 && sinfo.Mode()&fs.ModeSymlink != 0:
		a, errA := os.Readlink(j.abs(rel))
		b, errB := os.Readlink(src)
		return errA == nil && errB == nil && a == b, errors.Join(errA, errB)
	case d.Type().IsRegular() && sinfo.Mode().IsRegular():
		return sameBytes(j.abs(rel), src)
	}
	return false, nil
}

func (j spareJudge) abs(rel string) string { return filepath.Join(j.root, filepath.FromSlash(rel)) }

// sameBytes compares two regular files in 64 KiB blocks.
func sameBytes(a, b string) (same bool, err error) {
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

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
