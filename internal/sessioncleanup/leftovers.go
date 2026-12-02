package sessioncleanup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Leftovers (spec 2026-11-28 §1): an entry directly under the main
// checkout's .claude/worktrees that `git worktree list` does not report —
// neither a listed worktree's root nor a parent of one. Only the owner's
// sweep lists them (wantsLeftovers), and only a named, re-checked one is
// ever removed (applier.removeLeftover): never in a session's plan, the
// automatic cleanup or the repository pass.

// Reasons of a leftover item: removable (ReasonLeftover), or kept by one
// of the catches L1, L2, L4, L5 (L3 reuses W1's and W6's codes).
const (
	// ReasonLeftover: git does not know the entry and no catch holds.
	ReasonLeftover = "leftover"
	// ReasonLeftoverSymlink (L1): the entry is a symlink.
	ReasonLeftoverSymlink = "leftover_symlink"
	// ReasonLeftoverGitData (L2): a directory with a .git directory, a .git
	// file whose gitdir exists, or a .git that cannot be read or parsed.
	ReasonLeftoverGitData = "leftover_git_data"
	// ReasonLeftoverRecent (L4): the entry or a direct child changed within
	// leftoverQuiet.
	ReasonLeftoverRecent = "leftover_recent"
	// ReasonLeftoverSpecial (L5): neither a regular file nor a directory.
	ReasonLeftoverSpecial = "leftover_special"
)

// leftoverQuiet is how long a leftover must be unchanged to be offered (L4).
const leftoverQuiet = time.Hour

// A leftover item's Detail: what the entry is, as the row's tag shows it.
const (
	leftoverDir         = "dir"
	leftoverFile        = "file"
	leftoverLink        = "link"
	leftoverFormer      = "former_worktree"
	leftoverInterrupted = "interrupted_removal"
)

// leftoverTrashMarker is the file the apply writes into a leftover
// directory right after moving it to its trash name, with
// leftoverTrashBody: a crash during the delete leaves a trash folder the
// next sweep offers as an interrupted removal. Never the builds'
// trashMarker, so neither recovery takes the other's trash.
const (
	leftoverTrashMarker = ".watchtower-leftover-trash"
	leftoverTrashBody   = "a leftover Watchtower's Clean Up is deleting\n"
)

const leftoverKeyPrefix = "leftover:"

// leftoverEntry is one entry of .claude/worktrees as Lstat saw it.
type leftoverEntry struct {
	path     string // <.claude/worktrees>/<name>
	info     fs.FileInfo
	dev, ino uint64
}

// leftoverScan is the builder's one read of .claude/worktrees: the
// listing and the evaluation share it.
type leftoverScan struct {
	entries []leftoverEntry
	note    string // why the directory could not be read; "" = read or absent
}

// leftoverKey is "leftover:<device>:<inode>:<absolute path>": the identity
// the owner saw travels inside the ticked key to the apply.
func leftoverKey(e leftoverEntry) string {
	return fmt.Sprintf("%s%d:%d:%s", leftoverKeyPrefix, e.dev, e.ino, e.path)
}

// parseLeftoverKey splits a leftover key; ok is false for anything else.
func parseLeftoverKey(key string) (path string, dev, ino uint64, ok bool) {
	rest, found := strings.CutPrefix(key, leftoverKeyPrefix)
	if !found {
		return "", 0, 0, false
	}
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 {
		return "", 0, 0, false
	}
	dev, derr := strconv.ParseUint(parts[0], 10, 64)
	ino, ierr := strconv.ParseUint(parts[1], 10, 64)
	path = parts[2]
	if derr != nil || ierr != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", 0, 0, false
	}
	return path, dev, ino, true
}

// identity is fi's device and inode; ok is false when the platform does
// not say.
func identity(fi fs.FileInfo) (dev, ino uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true //nolint:unconvert // dev/ino widths differ per platform
}

// wantsLeftovers: only the owner's sweep lists leftovers — never a
// session's plan, the repository pass (or its batch) or a re-check.
func (b *builder) wantsLeftovers() bool {
	return b.req.Sweep && !b.req.repoPass && b.req.onlyRoots == nil && !b.req.recheck
}

// noteLeftoversThroughLink is the plan note of a .claude/worktrees reached
// through a symlink: its entries are not listed.
const noteLeftoversThroughLink = ".claude/worktrees is a link; the folders and files in it are not listed"

// leftoverRoot is the repository's .claude/worktrees when it is a real
// directory reached through no symlink (the main checkout's root is
// resolved already); "" otherwise, with linked true when a symlink leads
// to it.
func (b *builder) leftoverRoot() (dir string, linked bool) {
	dir = b.claudeWorktrees()
	if dir == "" {
		return "", false
	}
	if resolved := resolvePath(dir); resolved != dir {
		return "", true
	}
	return dir, false
}

// scanLeftovers reads .claude/worktrees once (one ReadDir, an Lstat per
// entry) and keeps the entries git does not list.
func (b *builder) scanLeftovers() *leftoverScan {
	if b.leftovers != nil {
		return b.leftovers
	}
	b.leftovers = &leftoverScan{}
	if !b.wantsLeftovers() {
		return b.leftovers
	}
	dir, linked := b.leftoverRoot()
	if linked {
		b.leftovers.note = noteLeftoversThroughLink
	}
	if dir == "" {
		return b.leftovers
	}
	names, err := readDirNames(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return b.leftovers
	}
	if err != nil {
		b.leftovers.note = "Couldn't read .claude/worktrees: " + err.Error()
		return b.leftovers
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // gone since the read
		}
		if err != nil {
			b.leftovers.note = "Couldn't read .claude/worktrees: " + err.Error()
			continue // not offered: what cannot be looked at is not judged
		}
		dev, ino, ok := identity(fi)
		if !ok || b.gitKnows(path, fi) {
			continue
		}
		b.leftovers.entries = append(b.leftovers.entries, leftoverEntry{path: path, info: fi, dev: dev, ino: ino})
	}
	return b.leftovers
}

// readDirNames is dir's entry names, sorted.
func readDirNames(dir string) ([]string, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err //nolint:wrapcheck // os names the directory
	}
	names := make([]string, 0, len(des))
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names, nil
}

// gitKnows: the entry at path (fi its Lstat) is a listed worktree's root
// (a prunable one included) or a parent of one (knownPaths, built once per
// builder).
func (b *builder) gitKnows(path string, fi fs.FileInfo) bool {
	if b.known == nil {
		b.known = newKnownPaths(b.repo.worktrees, os.Lstat)
	}
	return b.known.has(path, fi)
}

// knownPaths are the listed roots and every ancestor of them, by spelling
// (exact, as listed and resolved) and by filesystem identity (each one
// that exists, Lstat once): an entry is known when its path is one of the
// spellings or its identity is one of theirs. Identity decides what case
// or Unicode normalisation hides — on APFS the listed spelling reaches the
// entry whatever its own spelling, on a case-sensitive volume another
// spelling is another folder — so no folded comparison ever decides.
type knownPaths struct {
	spelled map[string]bool
	ids     map[[2]uint64]bool
}

func newKnownPaths(list []worktree, lstat func(string) (fs.FileInfo, error)) *knownPaths {
	k := &knownPaths{spelled: map[string]bool{}, ids: map[[2]uint64]bool{}}
	for _, w := range list {
		for _, root := range []string{filepath.Clean(w.Root), resolvePath(w.Root)} {
			for p := root; !k.spelled[p] && elements(p) > 0; p = filepath.Dir(p) {
				k.spelled[p] = true
				if fi, err := lstat(p); err == nil {
					if dev, ino, ok := identity(fi); ok {
						k.ids[[2]uint64{dev, ino}] = true
					}
				}
			}
		}
	}
	return k
}

func (k *knownPaths) has(path string, fi fs.FileInfo) bool {
	if k.spelled[filepath.Clean(path)] || k.spelled[resolvePath(path)] {
		return true
	}
	if fi == nil {
		return false
	}
	dev, ino, ok := identity(fi)
	return ok && k.ids[[2]uint64{dev, ino}]
}

// insideByIdentity: p (resolved: resolvePath(p)) is path or inside it —
// by spelling (as given or resolved), or because the ancestor at path's depth of p, or of p
// resolved (a symlinked prefix changes the depth), is the entry fi.
func insideByIdentity(p, resolved, path string, fi fs.FileInfo) bool {
	if p == "" {
		return false
	}
	if pathWithin(p, path) || pathWithin(resolved, path) {
		return true
	}
	if fi == nil {
		return false
	}
	walks := []string{filepath.Clean(p)}
	if resolved != walks[0] {
		walks = append(walks, resolved)
	}
	for _, q := range walks {
		anc := q
		for elements(anc) > elements(path) {
			anc = filepath.Dir(anc)
		}
		if elements(anc) != elements(path) {
			continue
		}
		if afi, err := os.Lstat(anc); err == nil && os.SameFile(afi, fi) {
			return true
		}
	}
	return false
}

// elements is the number of elements of a clean absolute path.
func elements(p string) int {
	p = filepath.Clean(p)
	if p == string(filepath.Separator) {
		return 0
	}
	return strings.Count(p, string(filepath.Separator))
}

// leftoverListing is the Observer's Listed part for the leftovers: each
// with its key, name and tag, no action yet.
func (b *builder) leftoverListing() []Item {
	scan := b.scanLeftovers()
	items := make([]Item, 0, len(scan.entries))
	for _, e := range scan.entries {
		items = append(items, Item{Key: leftoverKey(e), Kind: KindLeftover, Name: filepath.Base(e.path),
			Detail: entryTag(e.info)})
	}
	return items
}

// leftoverItems evaluates every leftover (catches L1–L5) and notes an
// unreadable .claude/worktrees.
func (b *builder) leftoverItems(ctx context.Context) []Item {
	scan := b.scanLeftovers()
	if scan.note != "" {
		b.notes = append(b.notes, scan.note)
	}
	items := make([]Item, 0, len(scan.entries))
	for _, e := range scan.entries {
		v := b.judgeLeftover(ctx, e)
		it := Item{Key: leftoverKey(e), Kind: KindLeftover, Name: filepath.Base(e.path), Detail: v.tag,
			Action: ActionRemove, Reason: ReasonLeftover}
		if !v.modified.IsZero() {
			it.ModifiedAt = v.modified.UTC().Format(time.RFC3339)
		}
		if v.reason != "" {
			it.Action, it.Reason = ActionKeep, v.reason
		}
		markFailure(ctx, &it)
		items = append(items, it)
	}
	b.report.checked(items...)
	return items
}

// entryTag is a leftover's plain tag: a folder, a file or a link (a
// special file reads as a file; L5 keeps it).
func entryTag(fi fs.FileInfo) string {
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return leftoverLink
	case fi.IsDir():
		return leftoverDir
	}
	return leftoverFile
}

// leftoverVerdict is judgeLeftover's answer: the row's tag, the newest
// mtime, and the catch that keeps it ("" = removable) with its words.
type leftoverVerdict struct {
	tag            string
	modified       time.Time
	reason, detail string
}

// judgeLeftover runs the catches on e: L1 a symlink, L5 not a regular file
// or directory, then W1's and claude_home's rules (homeOrFolderInLeftover),
// L2 git data of its own, L3 a process or a session in it,
// L4 changed within leftoverQuiet — an interrupted removal (a trash name
// carrying the leftover marker, Watchtower's own write) is exempt from L4.
// A directory whose children cannot be read is kept as check_failed.
func (b *builder) judgeLeftover(ctx context.Context, e leftoverEntry) leftoverVerdict {
	v := leftoverVerdict{tag: entryTag(e.info), modified: e.info.ModTime()}
	mode := e.info.Mode()
	switch {
	case mode&fs.ModeSymlink != 0:
		v.reason, v.detail = ReasonLeftoverSymlink, "a link, not a folder"
		return v
	case !mode.IsRegular() && !mode.IsDir():
		v.reason, v.detail = ReasonLeftoverSpecial, "not a regular file or folder"
		return v
	}
	if reason, detail := b.homeOrFolderInLeftover(e); reason != "" {
		v.reason, v.detail = reason, detail
		return v
	}
	interrupted := false
	if mode.IsDir() {
		newest, err := newestChild(e.path)
		if err != nil {
			v.reason, v.detail = ReasonCheckFailed, err.Error()
			return v
		}
		if newest.After(v.modified) {
			v.modified = newest
		}
		if interruptedRemoval(e.path) {
			v.tag, interrupted = leftoverInterrupted, true
		}
		switch former, err := formerWorktree(e.path); {
		case err != nil:
			v.reason, v.detail = ReasonLeftoverGitData, err.Error()
			return v
		case former && !interrupted:
			v.tag = leftoverFormer
		}
	}
	w := worktree{Root: e.path}
	if reason, detail, _ := catchProcesses(ctx, b, w); reason != "" {
		v.reason, v.detail = reason, detail
		return v
	}
	if reason, detail := b.sessionInLeftover(ctx, e.path, e.info); reason != "" {
		v.reason, v.detail = reason, detail
		return v
	}
	if !interrupted && b.now.Sub(v.modified) < leftoverQuiet {
		v.reason, v.detail = ReasonLeftoverRecent, "changed in the last hour"
	}
	return v
}

// homeOrFolderInLeftover keeps e as a worktree is kept (catchClaudeHome,
// W1): it lies under the owner's ~/.claude, ~/.claude or a workbench folder
// is it or inside it (heldInside: by identity, or by a spelling equal but
// for case and Unicode normalisation), or the home directory is unknown
// (check_failed). Run by the plan and by the apply's re-check alike.
func (b *builder) homeOrFolderInLeftover(e leftoverEntry) (string, string) {
	if b.homeErr != nil {
		return ReasonCheckFailed, "locating the home directory: " + b.homeErr.Error()
	}
	for _, dir := range b.claudeHome {
		if underByIdentity(e.path, dir) || heldInside(dir, resolvePath(dir), e.path, e.info) {
			return ReasonClaudeHome, dir
		}
	}
	for i, f := range b.folders {
		if heldInside(b.folderSpellings[i], f, e.path, e.info) {
			return ReasonWorkbenchFolder, f
		}
	}
	return "", ""
}

// underByIdentity: path is dir or inside it — by spelling, by a spelling
// equal but for case and Unicode normalisation (foldName), or because one
// of path's ancestors (path itself included) is dir's directory by
// identity (Stat: dir reached through a symlink counts). What cannot be
// read is simply not that directory; the spellings still decide.
func underByIdentity(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	if pathWithin(path, dir) || pathWithin(foldName(path), foldName(dir)) {
		return true
	}
	dfi, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for p := filepath.Clean(path); elements(p) > 0; p = filepath.Dir(p) {
		if fi, err := os.Stat(p); err == nil && os.SameFile(fi, dfi) {
			return true
		}
	}
	return false
}

// heldInside: p (resolved: resolvePath(p)) is path or inside it by
// insideByIdentity, or by a spelling equal to one inside path but for case
// and Unicode normalisation (foldName) — an answer that can only keep more:
// on a case-sensitive volume such a spelling may be another folder.
func heldInside(p, resolved, path string, fi fs.FileInfo) bool {
	if p == "" {
		return false
	}
	if insideByIdentity(p, resolved, path, fi) {
		return true
	}
	folded := foldName(path)
	return pathWithin(foldName(filepath.Clean(p)), folded) || pathWithin(foldName(resolved), folded)
}

// sessionInLeftover is L3's session half: W6's rule over the agents' cwd
// (sessionWorkingIn: the cwd as reported and resolved), or a live session
// opened (folder_path) inside path — both by heldInside, never by spelling
// alone.
func (b *builder) sessionInLeftover(_ context.Context, path string, fi fs.FileInfo) (string, string) {
	if reason, detail := b.sessionWorkingIn(func(a SessionActivity) bool {
		spelled := b.agentCwdSpellings[a.ID]
		if spelled == "" {
			spelled = a.AgentCwd
		}
		return heldInside(spelled, a.AgentCwd, path, fi) || heldInside(a.AgentCwd, resolvePath(a.AgentCwd), path, fi)
	}); reason != "" {
		return reason, detail
	}
	for id, a := range b.activity {
		if b.live[id] && a.Folder != "" && heldInside(a.Folder, b.resolvedFolder(id, a.Folder), path, fi) {
			return ReasonSessionInIt, a.Title
		}
	}
	return "", ""
}

// resolvedFolder is a session's folder_path resolved, once per builder.
func (b *builder) resolvedFolder(id int64, folder string) string {
	if b.resolvedFolders == nil {
		b.resolvedFolders = map[int64]string{}
	}
	r, ok := b.resolvedFolders[id]
	if !ok {
		r = resolvePath(folder)
		b.resolvedFolders[id] = r
	}
	return r
}

// newestChild is the newest mtime among dir's direct children (Lstat, no
// walk); zero for an empty dir.
func newestChild(dir string) (time.Time, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading %s: %w", filepath.Base(dir), err)
	}
	var newest time.Time
	for _, de := range des {
		fi, err := de.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("reading %s: %w", filepath.Join(filepath.Base(dir), de.Name()), err)
		}
		if fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
	}
	return newest, nil
}

// gitFileMax bounds the .git file a leftover check reads.
const gitFileMax = 4096

// formerWorktree reads dir's top-level .git: none, or a file whose gitdir
// is gone (a former worktree, true), is no git data; a .git directory, a
// .git file whose gitdir exists, or one that cannot be read or parsed is
// (an error naming why — L2).
func formerWorktree(dir string) (bool, error) {
	gitPath := filepath.Join(dir, ".git")
	fi, err := os.Lstat(gitPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("its .git cannot be read: %w", err)
	case fi.IsDir():
		return false, errors.New("has a .git folder")
	}
	body, _, err := readSmallFile(gitPath, gitFileMax)
	if err != nil {
		return false, fmt.Errorf("its .git file cannot be read: %w", err)
	}
	// As git reads it: exactly "gitdir: ", then the path up to the line's
	// end; only the line terminator is dropped, never a space of the path.
	line := strings.TrimSuffix(strings.TrimSuffix(string(body), "\n"), "\r")
	target, found := strings.CutPrefix(line, "gitdir: ")
	if !found || target == "" || strings.ContainsAny(target, "\r\n\x00") {
		return false, errors.New("its .git file cannot be parsed")
	}
	targets, err := gitdirCandidates(dir, target)
	if err != nil {
		return false, err
	}
	for _, t := range targets {
		switch _, err := os.Lstat(t); {
		case err == nil:
			return false, errors.New("its .git file points at git data that exists")
		case !errors.Is(err, fs.ErrNotExist):
			return false, fmt.Errorf("its gitdir cannot be checked: %w", err)
		}
	}
	return true, nil
}

// gitdirCandidates are the paths a .git file's gitdir target may name. Git
// itself resolves it physically — each ".." after the symlink before it —
// as the kernel does with the unclean string, while filepath.Join or Clean
// would cut a symlinked component away lexically. So: the target as
// written (absolute) or appended to dir unclean (relative), the same
// cleaned, and for a relative one joined to dir with dir's symlinks
// resolved first. The gitdir is gone only when every candidate is; a dir
// that cannot be resolved is an error (L2: what cannot be established is
// kept).
func gitdirCandidates(dir, target string) ([]string, error) {
	if filepath.IsAbs(target) {
		return []string{target, filepath.Clean(target)}, nil
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("its gitdir cannot be checked: %w", err)
	}
	return []string{filepath.Join(resolvedDir, target), filepath.Join(dir, target),
		dir + string(filepath.Separator) + target}, nil
}

// interruptedRemoval: dir is a trash folder an interrupted leftover
// removal left — named <name><trashInfix>…, carrying leftoverTrashMarker
// as a regular file with exactly leftoverTrashBody. The builds' trash
// (trashMarker) is not one.
func interruptedRemoval(dir string) bool {
	if !strings.Contains(filepath.Base(dir), trashInfix) {
		return false
	}
	body, _, err := readSmallFile(filepath.Join(dir, leftoverTrashMarker), int64(len(leftoverTrashBody)))
	return err == nil && bytes.Equal(body, []byte(leftoverTrashBody))
}

// recheckLeftover is the apply's re-check of a ticked leftover on fresh
// facts b, right before the removal: the parent is still exactly the
// repository's resolved .claude/worktrees, the entry still has the ticked
// device and inode, git does not list it now, and no catch holds. The
// entry comes back with "" — else the keep reason and its words.
func (b *builder) recheckLeftover(ctx context.Context, path string, dev, ino uint64) (leftoverEntry, string, string) {
	dir := b.claudeWorktrees()
	if dir == "" || filepath.Dir(path) != dir {
		return leftoverEntry{}, ReasonCheckFailed, "not under this repository's .claude/worktrees"
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || resolvePath(dir) != dir {
		return leftoverEntry{}, ReasonCheckFailed, ".claude/worktrees moved or became a link since the check"
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return leftoverEntry{}, ReasonCheckFailed, "gone since the check"
	case err != nil:
		return leftoverEntry{}, ReasonCheckFailed, err.Error()
	}
	e := leftoverEntry{path: path, info: fi}
	var ok bool
	if e.dev, e.ino, ok = identity(fi); !ok || e.dev != dev || e.ino != ino {
		return leftoverEntry{}, ReasonCheckFailed, detailLeftoverReplaced
	}
	if b.gitKnows(path, fi) {
		return leftoverEntry{}, ReasonCheckFailed, detailLeftoverListed
	}
	if v := b.judgeLeftover(ctx, e); v.reason != "" {
		return leftoverEntry{}, v.reason, v.detail
	}
	return e, "", ""
}

// detailLeftoverListed: git lists a worktree at the entry, or inside it.
const detailLeftoverListed = "git lists a worktree there now"

// detailLeftoverReplaced: the entry at the ticked path is not the one the
// owner saw (another device or inode).
const detailLeftoverReplaced = "replaced since the check"

// removeLeftover re-checks a ticked leftover on fresh facts (the
// repository's cleanup lock is held by Apply) and removes it: one
// exclusive rename to its trash name beside it (trashName); the moved
// entry's identity checked again and `git worktree list` read once more
// (a swap right before the rename, or a `git worktree add` at the path,
// is moved back and kept); then for a directory its handle, the leftover
// marker and the delete relative to that handle (openMovedDir, markAt,
// deleteMovedDir — never following a link), for anything else an unlink
// by the parent's handle. Nothing is written into the owner's entry
// before the rename; a failed rename leaves it untouched. A failure after
// the re-check fails the item and stops the apply, as a failed worktree
// removal does (applier.fail).
func (a *applier) removeLeftover(ctx context.Context, it *Item) {
	path, dev, ino, ok := parseLeftoverKey(it.Key)
	if !ok {
		keepItem(it, ReasonCheckFailed, "not a leftover key")
		return
	}
	b, err := a.fresh(ctx)
	if err != nil {
		a.fail(it, err)
		return
	}
	e, reason, detail := b.recheckLeftover(ctx, path, dev, ino)
	if reason != "" {
		keepItem(it, reason, detail)
		return
	}
	// Other spellings of the name that are entries of their own (only a
	// case-sensitive volume has them), recorded before the move: the re-list
	// after it may dismiss only these (listedAt).
	alternates, err := distinctSpellings(path, dev, ino)
	if err != nil {
		keepItem(it, ReasonCheckFailed, err.Error())
		return
	}
	if a.deps.leftoverRenaming != nil {
		a.deps.leftoverRenaming(path)
	}
	trash := trashName(path)
	if err := renameNoReplace(path, trash); err != nil {
		a.failLeftover(it, "moving it aside: "+err.Error())
		return
	}
	moved, err := os.Lstat(trash)
	if mdev, mino, ok := identityOf(moved, err); !ok || mdev != dev || mino != ino {
		// Something else took the entry's place right before the rename.
		a.putBack(it, path, trash, "replaced right before the removal; left as it was")
		return
	}
	// A `git worktree add` at the path between the re-check and the rename
	// registered it: what it wrote is in the trash now.
	switch listed, err := a.listedNow(ctx, path, alternates); {
	case err != nil:
		a.putBack(it, path, trash, "re-listing worktrees: "+err.Error())
		return
	case listed:
		a.putBack(it, path, trash, detailLeftoverListed)
		return
	}
	if !e.info.IsDir() {
		// The identity once more, right before the unlink, by the parent's
		// handle: the re-list above can take long.
		if err := unlinkMovedFile(trash, dev, ino); err != nil {
			a.failLeftover(it, "deleting: "+err.Error())
			return
		}
		it.Done = true
		return
	}
	if a.deps.leftoverDeleting != nil {
		a.deps.leftoverDeleting(trash)
	}
	fd, err := openMovedDir(trash, dev, ino)
	if err != nil {
		a.failLeftover(it, "deleting: "+err.Error())
		return
	}
	defer unix.Close(fd) //nolint:errcheck // a read-only directory handle
	// Nothing is deleted from an unmarked trash: a delete that stopped
	// part-way there would leave a folder no sweep recognises. Nothing
	// deleted yet, so the owner's entry goes back as it was.
	switch markErr := markAt(fd, nil); {
	case errors.Is(markErr, errMarkerTaken):
		a.putBack(it, path, trash, detailMarkerTaken)
		return
	case markErr != nil:
		a.putBack(it, path, trash, "marking it for removal: "+markErr.Error())
		return
	}
	d := newAtDeleter()
	if a.deps.leftoverMounted != nil {
		d.mounted = a.deps.leftoverMounted
	}
	if err := deleteMovedDir(d, fd, trash, dev, ino); err != nil {
		a.failLeftover(it, "deleting: "+err.Error())
		return
	}
	it.Done = true
}

// detailMarkerTaken: the leftover holds an entry of the marker's name that
// is not Watchtower's marker, so its trash could not be marked.
const detailMarkerTaken = "it holds an entry named " + leftoverTrashMarker +
	" that is not Watchtower's; left as it was"

// errMarkerTaken: the trash folder already holds an entry of the marker's
// name that is not the leftover marker.
var errMarkerTaken = errors.New(leftoverTrashMarker + " exists and is not Watchtower's marker")

// failLeftover records a leftover's failed removal as its error and stops
// the apply: the rest is not_attempted, as after a failed worktree removal.
func (a *applier) failLeftover(it *Item, msg string) {
	it.Error = msg
	a.halt = fmt.Errorf("%s: %s", it.Name, msg)
}

// putBack moves a trash entry back to its path (exclusively: never over
// something new there) and keeps the item check_failed with detail; when
// it cannot, the item fails and the apply stops.
func (a *applier) putBack(it *Item, path, trash, detail string) {
	if err := renameNoReplace(trash, path); err != nil {
		a.failLeftover(it, fmt.Sprintf("%s, and it could not be put back from %s: %v", detail, trash, err))
		return
	}
	keepItem(it, ReasonCheckFailed, detail)
}

// listedNow reads `git worktree list --porcelain -z` afresh (the re-check's
// read) after the entry moved away from path (listedAt); a list that cannot
// be read whole is an error (the caller puts the entry back).
func (a *applier) listedNow(ctx context.Context, path string, alternates map[string][2]uint64) (bool, error) {
	out, err := a.git.output(ctx, a.folder, worktreeListArgs...)
	if err != nil {
		return false, err
	}
	list, err := parseWorktrees(out)
	if err != nil {
		return false, err
	}
	return listedAt(list, path, alternates, volumeCaseSensitive(filepath.Dir(path)), os.Lstat)
}

// listedAt: a listed root, or an ancestor of one, is path — its name equal
// to path's ignoring case and Unicode normalisation (what APFS ignores), in
// a directory that is path's parent by identity (Stat: a root listed
// through a symlinked path counts). The entry is gone from path, so its own
// identity cannot be used, and the answer stays "listed" (the caller puts
// the entry back) with one exception: on a case-sensitive volume, a root
// spelled otherwise whose spelling was recorded before the move as an
// entry of its own (alternates: name → identity) and still is that very
// entry is another folder, not path. A name recreated after the move was
// never recorded, so it never dismisses.
func listedAt(list []worktree, path string, alternates map[string][2]uint64, caseSensitive bool,
	lstat func(string) (fs.FileInfo, error)) (bool, error) {
	parent := filepath.Dir(path)
	pfi, err := os.Stat(parent)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", parent, err)
	}
	name := foldName(filepath.Base(path))
	isParent := map[string]bool{}
	sameDir := func(dir string) bool {
		if v, ok := isParent[dir]; ok {
			return v
		}
		fi, err := os.Stat(dir)
		isParent[dir] = dir == parent || err == nil && os.SameFile(fi, pfi)
		return isParent[dir]
	}
	for _, w := range list {
		for p := filepath.Clean(w.Root); elements(p) > 0; p = filepath.Dir(p) {
			if foldName(filepath.Base(p)) != name || !sameDir(filepath.Dir(p)) {
				continue
			}
			if caseSensitive && isRecordedAlternate(p, alternates, lstat) {
				continue
			}
			return true, nil
		}
	}
	return false, nil
}

// isRecordedAlternate: p's name was recorded before the move as an entry
// of its own, and p is still that entry.
func isRecordedAlternate(p string, alternates map[string][2]uint64, lstat func(string) (fs.FileInfo, error)) bool {
	want, ok := alternates[filepath.Base(p)]
	if !ok {
		return false
	}
	fi, err := lstat(p)
	if err != nil {
		return false
	}
	dev, ino, ok := identity(fi)
	return ok && [2]uint64{dev, ino} == want
}

// distinctSpellings are the entries of path's directory whose names fold
// to path's name but differ from it, and that are not the entry (dev,
// ino) itself, each with its identity — on a case-insensitive volume there
// are none.
func distinctSpellings(path string, dev, ino uint64) (map[string][2]uint64, error) {
	names, err := readDirNames(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("reading .claude/worktrees: %w", err)
	}
	out := map[string][2]uint64{}
	base, folded := filepath.Base(path), foldName(filepath.Base(path))
	for _, n := range names {
		if n == base || foldName(n) != folded {
			continue
		}
		fi, err := os.Lstat(filepath.Join(filepath.Dir(path), n))
		if err != nil {
			continue // gone: never recorded, so never dismisses
		}
		if d, i, ok := identity(fi); ok && (d != dev || i != ino) {
			out[n] = [2]uint64{d, i}
		}
	}
	return out, nil
}

// foldName is a name as APFS compares it: NFC, Unicode case folded.
func foldName(name string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(name)))
}

func identityOf(fi fs.FileInfo, err error) (dev, ino uint64, ok bool) {
	if err != nil {
		return 0, 0, false
	}
	return identity(fi)
}

// nameMax is the longest file name the filesystems hold, in bytes.
const nameMax = 255

// trashName is <path's name><trashInfix><16 hex digits> in path's
// directory, the name cut (on a character boundary) so the whole stays
// within nameMax; the suffix stays whole, so the leftover read still
// recognises it.
func trashName(path string) string {
	suffix := trashInfix + randomSuffix()
	name := filepath.Base(path)
	if limit := nameMax - len(suffix); len(name) > limit {
		for limit > 0 && !utf8.RuneStart(name[limit]) {
			limit--
		}
		name = name[:limit]
	}
	return filepath.Join(filepath.Dir(path), name+suffix)
}

// dirOpenFlags open a directory handle that is never a symlink's target.
const dirOpenFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// openMovedDir opens the trash folder without following a link and checks
// the handle is the moved entry (dev, ino).
func openMovedDir(trash string, dev, ino uint64) (int, error) {
	fd, err := unix.Open(trash, dirOpenFlags, 0)
	if err != nil {
		return -1, fmt.Errorf("opening %s: %w", trash, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || !sameStat(st, dev, ino) {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("%s is not the folder moved there", trash)
	}
	return fd, nil
}

// unlinkMovedFile unlinks the moved entry by its parent's handle, after
// checking the name still holds that very entry (dev, ino).
func unlinkMovedFile(trash string, dev, ino uint64) error {
	return atParent(trash, dev, ino, 0)
}

// atParent opens trash's parent without following a link, checks the
// entry named trash's base is (dev, ino) and unlinks it with flags.
func atParent(trash string, dev, ino uint64, flags int) error {
	pfd, err := unix.Open(filepath.Dir(trash), dirOpenFlags, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", filepath.Dir(trash), err)
	}
	defer unix.Close(pfd) //nolint:errcheck // a read-only directory handle
	name := filepath.Base(trash)
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil || !sameStat(st, dev, ino) {
		return fmt.Errorf("%s is not the entry moved there", trash)
	}
	if err := unix.Unlinkat(pfd, name, flags); err != nil {
		return fmt.Errorf("deleting %s: %w", trash, err)
	}
	return nil
}

// deleteMovedDir deletes the trash folder fd (openMovedDir, marked):
// every child but the marker relative to the handle (removeAllAt), then
// the marker, then — by its parent's handle, its identity checked again —
// the folder. A delete that stops part-way leaves the marker, so the next
// sweep offers the trash as an interrupted removal.
func deleteMovedDir(d atDeleter, fd int, trash string, dev, ino uint64) error {
	if err := d.removeAllAt(fd, filepath.Base(trash), true, dev); err != nil {
		return err
	}
	if err := unix.Unlinkat(fd, leftoverTrashMarker, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("deleting %s: %w", filepath.Join(filepath.Base(trash), leftoverTrashMarker), err)
	}
	return atParent(trash, dev, ino, unix.AT_REMOVEDIR)
}

func sameStat(st unix.Stat_t, dev, ino uint64) bool {
	d, i := statID(st)
	return d == dev && i == ino
}

// statID is st's device and inode as the keys carry them.
func statID(st unix.Stat_t) (dev, ino uint64) {
	return uint64(st.Dev), uint64(st.Ino) //nolint:unconvert // dev/ino widths differ per platform
}

// markAt writes the leftover marker into the directory fd: the body to a
// fresh temporary name first, then one exclusive rename into place, so a
// crash never leaves a partial marker (a temporary file left is an
// ordinary entry the delete removes). Nothing is followed or overwritten.
// An existing marker of Watchtower's (an interrupted removal) is kept; any
// other entry of that name is errMarkerTaken. written, when set (tests),
// runs between the write and the rename.
func markAt(fd int, written func()) error {
	var st unix.Stat_t
	if err := unix.Fstatat(fd, leftoverTrashMarker, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return oursOrTaken(fd)
	}
	tmp := leftoverTrashMarker + ".tmp-" + randomSuffix()
	mfd, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("writing %s: %w", leftoverTrashMarker, err)
	}
	f := os.NewFile(uintptr(mfd), tmp)
	_, err = f.WriteString(leftoverTrashBody)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && written != nil {
		written()
	}
	if err == nil {
		err = renameAtNoReplace(fd, tmp, leftoverTrashMarker)
	}
	if err == nil {
		return nil
	}
	_ = unix.Unlinkat(fd, tmp, 0) // our own temporary file
	if errors.Is(err, unix.EEXIST) {
		return oursOrTaken(fd)
	}
	return fmt.Errorf("writing %s: %w", leftoverTrashMarker, err)
}

// oursOrTaken: fd's marker entry exists; nil when it is Watchtower's.
func oursOrTaken(fd int) error {
	if ours, err := markerIsOurs(fd); err != nil || !ours {
		return errMarkerTaken
	}
	return nil
}

// markerIsOurs: fd's marker entry is a regular file holding exactly
// leftoverTrashBody.
func markerIsOurs(fd int) (bool, error) {
	mfd, err := unix.Openat(fd, leftoverTrashMarker, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err //nolint:wrapcheck // the caller names the marker
	}
	f := os.NewFile(uintptr(mfd), leftoverTrashMarker)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != int64(len(leftoverTrashBody)) {
		return false, err //nolint:wrapcheck // the caller names the marker
	}
	body := make([]byte, len(leftoverTrashBody)+1)
	n, _ := f.Read(body)
	return string(body[:n]) == leftoverTrashBody, nil
}

// errMountInside: a directory on another device (a mounted volume) is in
// the leftover: it is left, and the removal fails.
var errMountInside = errors.New("a mounted volume is inside")

// atDeleter deletes a trash folder's content relative to directory
// handles (removeAllAt). rmdir removes an empty directory of a handle
// (Unlinkat AT_REMOVEDIR); mounted says a child directory is a mounted
// volume (on another device than its parent). Both are seams for tests.
type atDeleter struct {
	rmdir   func(fd int, name string) error
	mounted func(rel string, st unix.Stat_t, parentDev uint64) bool
}

func newAtDeleter() atDeleter {
	return atDeleter{
		rmdir: func(fd int, name string) error { return unix.Unlinkat(fd, name, unix.AT_REMOVEDIR) },
		mounted: func(_ string, st unix.Stat_t, parentDev uint64) bool {
			dev, _ := statID(st)
			return dev != parentDev
		},
	}
}

// removeAllAt deletes every entry of the directory fd (rel names it in
// errors, dev is its device), the marker aside when keepMarker: a child
// directory that is a mounted volume is left alone (errMountInside at the
// end); an empty one is removed directly (one without permissions
// included); a non-empty one is opened relative to fd without following a
// link, checked to be the entry just looked at, emptied the same way and
// removed; anything else (a symlink included) is unlinked. Nothing is
// ever reached by a path.
func (d atDeleter) removeAllAt(fd int, rel string, keepMarker bool, dev uint64) error {
	names, err := namesAt(fd)
	if err != nil {
		return fmt.Errorf("reading %s: %w", rel, err)
	}
	var mounted error
	for _, name := range names {
		if keepMarker && name == leftoverTrashMarker {
			continue
		}
		child := filepath.Join(rel, name)
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return fmt.Errorf("reading %s: %w", child, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				return fmt.Errorf("deleting %s: %w", child, err)
			}
			continue
		}
		if d.mounted(child, st, dev) {
			mounted = fmt.Errorf("%w: %s", errMountInside, child)
			continue
		}
		if err := d.removeDirAt(fd, name, child, st); err != nil {
			return err
		}
	}
	return mounted
}

// removeDirAt removes the directory name of fd, which Fstatat saw as st:
// directly when it is empty; only when it is not empty (ENOTEMPTY,
// EEXIST) is it opened, checked, emptied and removed — any other refusal
// (EBUSY: a mount point, a same-device bind mount included) is an error
// and nothing in it is touched.
func (d atDeleter) removeDirAt(fd int, name, rel string, st unix.Stat_t) error {
	switch err := d.rmdir(fd, name); {
	case err == nil:
		return nil
	case !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST):
		return fmt.Errorf("deleting %s: %w", rel, err)
	}
	cfd, err := unix.Openat(fd, name, dirOpenFlags, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", rel, err)
	}
	var cst unix.Stat_t
	err = unix.Fstat(cfd, &cst)
	if err == nil && (cst.Dev != st.Dev || cst.Ino != st.Ino) {
		err = errors.New("replaced while it was deleted")
	}
	if err == nil {
		dev, _ := statID(st)
		err = d.removeAllAt(cfd, rel, false, dev)
	}
	_ = unix.Close(cfd)
	if err != nil {
		return err
	}
	if err := d.rmdir(fd, name); err != nil {
		return fmt.Errorf("deleting %s: %w", rel, err)
	}
	return nil
}

// namesAt is the entry names of the directory fd, read through a
// duplicate of the handle.
func namesAt(fd int) ([]string, error) {
	dup, err := unix.Dup(fd)
	if err != nil {
		return nil, err //nolint:wrapcheck // callers name the directory
	}
	f := os.NewFile(uintptr(dup), "")
	defer f.Close()
	return f.Readdirnames(-1) //nolint:wrapcheck // callers name the directory
}

// randomSuffix is 16 hex digits for a trash name.
func randomSuffix() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:]) // never fails (crypto/rand)
	return hex.EncodeToString(buf[:])
}
