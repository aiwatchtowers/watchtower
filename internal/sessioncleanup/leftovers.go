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
// (a prunable one included) or a parent of one — by its spelling, as given
// or resolved, compared case-insensitively (APFS is), and by filesystem
// identity: the listed root's ancestor at the entry's depth is the very
// same file, so a case-only rename cannot hide a registered worktree.
func (b *builder) gitKnows(path string, fi fs.FileInfo) bool {
	return rootsKnow(b.repo.worktrees, path, fi)
}

func rootsKnow(list []worktree, path string, fi fs.FileInfo) bool {
	resolved := resolvePath(path)
	depth := elements(path)
	for _, w := range list {
		if pathWithinFold(w.Root, path) || pathWithinFold(w.Root, resolved) {
			return true
		}
		if fi == nil {
			continue
		}
		anc := filepath.Clean(w.Root)
		for elements(anc) > depth {
			anc = filepath.Dir(anc)
		}
		if elements(anc) != depth {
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

// pathWithinFold is pathWithin ignoring case.
func pathWithinFold(p, root string) bool {
	return pathWithin(strings.ToLower(p), strings.ToLower(root))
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
// or directory, L2 git data of its own, L3 a process or a session in it,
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
	if reason, detail := b.sessionInLeftover(ctx, e.path); reason != "" {
		v.reason, v.detail = reason, detail
		return v
	}
	if !interrupted && b.now.Sub(v.modified) < leftoverQuiet {
		v.reason, v.detail = ReasonLeftoverRecent, "changed in the last hour"
	}
	return v
}

// sessionInLeftover is L3's session half: W6's rule over the agents' cwd,
// or a live session opened (folder_path) inside path.
func (b *builder) sessionInLeftover(ctx context.Context, path string) (string, string) {
	if reason, detail, _ := catchSessionInIt(ctx, b, worktree{Root: path}); reason != "" {
		return reason, detail
	}
	for id, a := range b.activity {
		if b.live[id] && a.Folder != "" && (pathWithinFold(a.Folder, path) || pathWithinFold(resolvePath(a.Folder), path)) {
			return ReasonSessionInIt, a.Title
		}
	}
	return "", ""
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
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	switch _, err := os.Lstat(target); {
	case err == nil:
		return false, errors.New("its .git file points at git data that exists")
	case !errors.Is(err, fs.ErrNotExist):
		return false, fmt.Errorf("its gitdir cannot be checked: %w", err)
	}
	return true, nil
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
// is moved back and kept); then for a directory the leftover marker and
// deleteLeftoverDir, through handles that never follow a link, for
// anything else an unlink. Nothing is written into the owner's entry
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
	switch listed, err := a.listedNow(ctx, path); {
	case err != nil:
		a.putBack(it, path, trash, "re-listing worktrees: "+err.Error())
		return
	case listed:
		a.putBack(it, path, trash, detailLeftoverListed)
		return
	}
	if !e.info.IsDir() {
		if err := os.Remove(trash); err != nil {
			a.failLeftover(it, "deleting: "+err.Error())
			return
		}
		it.Done = true
		return
	}
	if a.deps.leftoverDeleting != nil {
		a.deps.leftoverDeleting(trash)
	}
	if markErr, err := deleteLeftoverDir(trash, dev, ino); err != nil {
		msg := "deleting: " + err.Error()
		if markErr != nil {
			msg += "; marking it failed too: " + markErr.Error()
		}
		a.failLeftover(it, msg)
		return
	}
	it.Done = true
}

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

// listedNow reads `git worktree list --porcelain` afresh (the re-check's
// read): true when path, compared case-insensitively, is a listed root or
// a parent of one.
func (a *applier) listedNow(ctx context.Context, path string) (bool, error) {
	out, err := a.git.output(ctx, a.folder, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	list := parseWorktrees(out)
	for i := range list {
		list[i].Root = resolvePath(list[i].Root)
	}
	return rootsKnow(list, path, nil), nil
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

// deleteLeftoverDir deletes the trash folder through handles: it opens
// trash without following a link and checks the handle is the moved
// entry (dev, ino), writes the leftover marker into it (markErr; an
// existing file of that name is never overwritten), deletes every child
// but the marker relative to that handle (removeAllAt), then the marker,
// then — by its parent's handle, its identity checked again — the folder.
// A delete that stops part-way leaves the marker, so the next sweep offers
// the trash as an interrupted removal.
func deleteLeftoverDir(trash string, dev, ino uint64) (markErr, err error) {
	fd, err := unix.Open(trash, dirOpenFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", trash, err)
	}
	defer unix.Close(fd) //nolint:errcheck // a read-only directory handle
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, fmt.Errorf("reading %s: %w", trash, err)
	}
	if !sameStat(st, dev, ino) {
		return nil, fmt.Errorf("%s is not the folder moved there", trash)
	}
	markErr = markAt(fd)
	if err := removeAllAt(fd, filepath.Base(trash), true); err != nil {
		return markErr, err
	}
	if err := unix.Unlinkat(fd, leftoverTrashMarker, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return markErr, fmt.Errorf("deleting %s: %w", filepath.Join(filepath.Base(trash), leftoverTrashMarker), err)
	}
	pfd, err := unix.Open(filepath.Dir(trash), dirOpenFlags, 0)
	if err != nil {
		return markErr, fmt.Errorf("opening %s: %w", filepath.Dir(trash), err)
	}
	defer unix.Close(pfd) //nolint:errcheck // a read-only directory handle
	name := filepath.Base(trash)
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil || !sameStat(st, dev, ino) {
		return markErr, fmt.Errorf("%s is not the folder moved there", trash)
	}
	if err := unix.Unlinkat(pfd, name, unix.AT_REMOVEDIR); err != nil {
		return markErr, fmt.Errorf("deleting %s: %w", trash, err)
	}
	return markErr, nil
}

func sameStat(st unix.Stat_t, dev, ino uint64) bool {
	return uint64(st.Dev) == dev && uint64(st.Ino) == ino //nolint:unconvert // dev/ino widths differ per platform
}

// markAt writes the leftover marker into the directory fd, never
// following or overwriting an entry of that name.
func markAt(fd int) error {
	mfd, err := unix.Openat(fd, leftoverTrashMarker, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("writing %s: %w", leftoverTrashMarker, err)
	}
	f := os.NewFile(uintptr(mfd), leftoverTrashMarker)
	if _, err := f.WriteString(leftoverTrashBody); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing %s: %w", leftoverTrashMarker, err)
	}
	return f.Close() //nolint:wrapcheck // os names the file
}

// removeAllAt deletes every entry of the directory fd (rel names it in
// errors), the marker aside when keepMarker: a directory is opened
// relative to fd without following a link, checked to be the entry just
// looked at, emptied the same way and removed; anything else (a symlink
// included) is unlinked. Nothing is ever reached by a path.
func removeAllAt(fd int, rel string, keepMarker bool) error {
	names, err := namesAt(fd)
	if err != nil {
		return fmt.Errorf("reading %s: %w", rel, err)
	}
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
		if err := removeDirAt(fd, name, child, st); err != nil {
			return err
		}
	}
	return nil
}

// removeDirAt empties and removes the directory name of fd, which Fstatat
// saw as st.
func removeDirAt(fd int, name, rel string, st unix.Stat_t) error {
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
		err = removeAllAt(cfd, rel, false)
	}
	_ = unix.Close(cfd)
	if err != nil {
		return err
	}
	if err := unix.Unlinkat(fd, name, unix.AT_REMOVEDIR); err != nil {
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
