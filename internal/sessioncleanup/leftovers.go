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

// leftoverRoot is the repository's .claude/worktrees when it is a real
// directory reached through no symlink (the main checkout's root is
// resolved already); "" otherwise.
func (b *builder) leftoverRoot() string {
	dir := b.claudeWorktrees()
	if dir == "" || resolvePath(dir) != dir {
		return ""
	}
	return dir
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
	dir := b.leftoverRoot()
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
		if !ok || b.gitKnows(path) {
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

// gitKnows: path, as given or resolved, is a listed worktree's root (a
// prunable one included) or a parent of one.
func (b *builder) gitKnows(path string) bool {
	resolved := resolvePath(path)
	for _, w := range b.repo.worktrees {
		if pathWithin(w.Root, path) || pathWithin(w.Root, resolved) {
			return true
		}
	}
	return false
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
	if reason, detail := b.sessionInLeftover(e.path); reason != "" {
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
func (b *builder) sessionInLeftover(path string) (string, string) {
	if reason, detail, _ := catchSessionInIt(context.Background(), b, worktree{Root: path}); reason != "" {
		return reason, detail
	}
	for id, a := range b.activity {
		if b.live[id] && a.Folder != "" && (pathWithin(a.Folder, path) || pathWithin(resolvePath(a.Folder), path)) {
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
	target, found := strings.CutPrefix(strings.TrimSpace(string(body)), "gitdir:")
	target = strings.TrimSpace(target)
	if !found || target == "" || strings.ContainsRune(target, '\n') {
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
	if b.gitKnows(path) {
		return leftoverEntry{}, ReasonCheckFailed, "git lists a worktree there now"
	}
	if v := b.judgeLeftover(ctx, e); v.reason != "" {
		return leftoverEntry{}, v.reason, v.detail
	}
	return e, "", ""
}

// detailLeftoverReplaced: the entry at the ticked path is not the one the
// owner saw (another device or inode).
const detailLeftoverReplaced = "replaced since the check"

// removeLeftover re-checks a ticked leftover on fresh facts (the
// repository's cleanup lock is held by Apply) and removes it: one rename
// to <name><trashInfix><random> beside it, the moved entry's identity
// checked again (a swap right before the rename is moved back), then for a
// directory the leftover marker and removeLeftoverTrash, for anything
// else an unlink. Nothing is written into the owner's entry before the rename; a
// failed rename leaves it untouched.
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
	trash := path + trashInfix + randomSuffix()
	if err := renameNoReplace(path, trash); err != nil {
		it.Error = "moving it aside: " + err.Error()
		return
	}
	moved, err := os.Lstat(trash)
	if mdev, mino, ok := identityOf(moved, err); !ok || mdev != dev || mino != ino {
		// Something else took the entry's place right before the rename:
		// put it back where it was.
		if err := renameNoReplace(trash, path); err != nil {
			it.Error = fmt.Sprintf("it was replaced right before the removal and could not be put back from %s: %v", trash, err)
			return
		}
		keepItem(it, ReasonCheckFailed, "replaced right before the removal; left as it was")
		return
	}
	if !e.info.IsDir() {
		if err := os.Remove(trash); err != nil {
			it.Error = "deleting: " + err.Error()
			return
		}
		it.Done = true
		return
	}
	markErr := markLeftoverTrash(trash)
	if err := removeLeftoverTrash(trash); err != nil {
		it.Error = "deleting: " + err.Error()
		if markErr != nil {
			it.Error += "; marking it failed too: " + markErr.Error()
		}
		return
	}
	it.Done = true
}

func identityOf(fi fs.FileInfo, err error) (dev, ino uint64, ok bool) {
	if err != nil {
		return 0, 0, false
	}
	return identity(fi)
}

// markLeftoverTrash writes the leftover marker into a trash folder the
// apply just moved there; an existing file of that name is never
// overwritten.
func markLeftoverTrash(trash string) error {
	f, err := os.OpenFile(filepath.Join(trash, leftoverTrashMarker),
		os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err //nolint:wrapcheck // os names the file
	}
	if _, err := f.WriteString(leftoverTrashBody); err != nil {
		_ = f.Close()
		return err //nolint:wrapcheck // os names the file
	}
	return f.Close() //nolint:wrapcheck // os names the file
}

// removeLeftoverTrash deletes a trash folder in an order that keeps it
// recognisable until its content is gone: every child but the marker
// (os.RemoveAll, no symlink followed), then the marker, then the folder.
// A delete that stops part-way leaves the marker, so the next sweep offers
// the trash as an interrupted removal.
func removeLeftoverTrash(trash string) error {
	names, err := readDirNames(trash)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == leftoverTrashMarker {
			continue
		}
		if err := os.RemoveAll(filepath.Join(trash, name)); err != nil {
			return err //nolint:wrapcheck // os names the path
		}
	}
	if err := os.Remove(filepath.Join(trash, leftoverTrashMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err //nolint:wrapcheck // os names the file
	}
	return os.Remove(trash) //nolint:wrapcheck // os names the folder
}

// randomSuffix is 16 hex digits for a trash name.
func randomSuffix() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:]) // never fails (crypto/rand)
	return hex.EncodeToString(buf[:])
}
