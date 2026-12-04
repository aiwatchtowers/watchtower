package workbenchcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The verdict cache (#2553, spec 2026-12-04 Part A1) keeps what the merge
// checks learned about a branch tip across runs, one JSON file per bench
// folder under Options.CacheDir (named by sha256(common git dir + "\x00" +
// resolved folder)), so a branch that did not move costs no
// git call. A run with it reports exactly what a run without it reports:
// every entry is a pure function of its key — the ref, its tip, the cache
// version and, per base, the base commit it was brought up to (and for the
// reflog the reflog file's size and mtime) — and is reused only where that
// still decides the same verdict. Merged-by-containment is never cached.

// cacheVersion is the algorithm version: a file of another one is discarded.
const cacheVersion = 1

// cacheMaxIdle: an entry not used, or another file of the directory not
// written, for this long is deleted on the next write.
const cacheMaxIdle = 30 * 24 * time.Hour

// openRefFile opens a loose ref without blocking or following a symlink; a
// variable so a test can swap the path between Lstat and open.
var openRefFile = func(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0) //nolint:wrapcheck // plainRef only needs "no"
}

// renameFile is os.Rename; a variable so a test can make the rename fail.
var renameFile = os.Rename

// cacheNotSaved is the report's note when the cache could not be used.
func cacheNotSaved(err error) string {
	return "drift cache not saved: " + err.Error() + "; every check runs in full"
}

// Cherry and squash answers as stored.
const (
	cherryMerged    = "merged"     // every own commit is in base by patch id
	cherryNotMerged = "not_merged" // some own commit is not
	cherryEmpty     = "empty"      // no own non-merge commit: git cannot tell
	cherrySkipped   = "skipped"    // behind past squashWindow: not run

	squashMatch     = "match"      // the diff's patch id is in the window
	squashNone      = "none"       // it is not
	squashEmptyDiff = "empty_diff" // the branch changes nothing: not merged
	squashSeveral   = "several"    // the diff is several patches: git cannot tell
)

type cacheFile struct {
	Version int                    `json:"version"`
	Refs    map[string]*cacheEntry `json:"refs"`
}

// cacheEntry is one branch ref at one tip.
type cacheEntry struct {
	Tip      string               `json:"tip"`
	LastUsed time.Time            `json:"last_used"`
	Reflog   *reflogMemo          `json:"reflog,omitempty"`
	Bases    map[string]*baseMemo `json:"bases,omitempty"` // by base ref name
}

// reflogMemo is a local branch's reflog verdict and the reflog file it was
// read from.
type reflogMemo struct {
	Key       reflogKey `json:"key"`
	TipHere   bool      `json:"tip_here"`
	OwnCommit bool      `json:"own_commit"`
}

type reflogKey struct {
	Absent bool  `json:"absent,omitempty"`
	Size   int64 `json:"size"`
	MTime  int64 `json:"mtime_ns"`
}

// baseMemo is what the tip's not-contained checks against one base said
// when that base was at Checked and the tip Ahead commits ahead of it.
type baseMemo struct {
	Checked string `json:"checked"`
	Ahead   int    `json:"ahead"`
	Cherry  string `json:"cherry,omitempty"`
	Squash  string `json:"squash,omitempty"`
	Fork    string `json:"fork,omitempty"`
	DiffID  string `json:"diff_patch_id,omitempty"`
	// Window is how many commits the squash window held (squashWindow:
	// full, so the window may have left commits out).
	Window int `json:"window,omitempty"`
}

// driftCache is one bench folder's cache file during one run.
type driftCache struct {
	path      string
	commonDir string
	reftable  bool // reflogs live in reftable files: no file identity to key on
	now       time.Time
	refs      map[string]*cacheEntry
	touched   map[string]bool // refs this run read and stored
	// Per run: whether a stored base commit is an ancestor of the base
	// (known answers only), and the commits a base gained since one.
	ancestor map[string]bool
	gained   map[string][]string
	// readable: a content read passed this folder's filter guard in this
	// run (contentReadable) when the run had seen readableAt refusals; any
	// refusal since, in any folder of the run (Options.refusals), voids it.
	// It only lets stored squash answers be used; every real content read
	// still lists the filter config itself.
	readable   bool
	readableAt int
}

// openCache keys the cache by the repository's common git directory and the
// folder (a diff read from a subdirectory can differ: diff.relative), and
// loads it; a cache that cannot be opened leaves g.cacheNote.
func (g *gitState) openCache(ctx context.Context) {
	out, _, err := g.git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		if ctx.Err() == nil {
			g.cacheNote = cacheNotSaved(errors.New("the repository's git directory could not be read"))
		}
		return
	}
	// Exactly one absolute path that resolves: an old git that does not know
	// --path-format echoes the option and prints a relative path, exit 0.
	common := strings.TrimSuffix(out, "\n")
	if common == "" || strings.Contains(common, "\n") || !filepath.IsAbs(common) {
		g.cacheNote = cacheNotSaved(errors.New("the repository's git directory could not be read"))
		return
	}
	common, err = filepath.EvalSymlinks(common)
	if err != nil {
		g.cacheNote = cacheNotSaved(errors.New("the repository's git directory could not be resolved"))
		return
	}
	folder, err := folderIdentity(g.o.Folder)
	if err != nil {
		g.cacheNote = cacheNotSaved(err)
		return
	}
	sum := sha256.Sum256([]byte(filepath.Clean(common) + "\x00" + filepath.Clean(folder)))
	now := g.o.Now
	if now.IsZero() {
		now = time.Now()
	}
	c := &driftCache{
		path:      filepath.Join(g.o.CacheDir, hex.EncodeToString(sum[:])[:16]+".json"),
		commonDir: common,
		now:       now,
		touched:   map[string]bool{},
		ancestor:  map[string]bool{},
		gained:    map[string][]string{},
	}
	if st, err := os.Stat(filepath.Join(common, "reftable")); err == nil && st.IsDir() {
		c.reftable = true
	}
	c.refs = c.read()
	g.cache = c
}

// folderIdentity is folder's physical absolute path: its symlinks resolved
// before any ".." is applied (link/.. is the link target's parent, as for
// git running there), which filepath.Abs would clean away first.
func folderIdentity(folder string) (string, error) {
	if !filepath.IsAbs(folder) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		folder = wd + string(filepath.Separator) + folder
	}
	// No lexical fallback: cleaning link/.. could name another folder.
	return filepath.EvalSymlinks(folder)
}

// read is the file's entries; none when it is missing, unreadable, corrupt
// or of another version.
func (c *driftCache) read() map[string]*cacheEntry {
	var f cacheFile
	b, err := os.ReadFile(c.path)
	if err != nil || json.Unmarshal(b, &f) != nil || f.Version != cacheVersion || f.Refs == nil {
		return map[string]*cacheEntry{}
	}
	for ref, e := range f.Refs {
		if e == nil || e.Tip == "" {
			delete(f.Refs, ref)
		}
	}
	return f.Refs
}

// branchMemo is one branch read's cache work: prev is the stored entry when
// its tip is the one read now, next what this read learns (put stores it).
type branchMemo struct {
	ref  string
	prev *cacheEntry
	next *cacheEntry
}

// begin starts ref's read at tip; nil with the cache off.
func (c *driftCache) begin(ref, tip string) *branchMemo {
	if c == nil {
		return nil
	}
	m := &branchMemo{ref: ref, next: &cacheEntry{Tip: tip}}
	if e := c.refs[ref]; e != nil && e.Tip == tip {
		m.prev = e
	}
	return m
}

// put stores a finished read's entry.
func (c *driftCache) put(m *branchMemo) {
	if c == nil || m == nil {
		return
	}
	m.next.LastUsed = c.now
	c.refs[m.ref] = m.next
	c.touched[m.ref] = true
}

func (m *branchMemo) prevBase(baseRef string) *baseMemo {
	if m == nil || m.prev == nil {
		return nil
	}
	return m.prev.Bases[baseRef]
}

// nextBase is where this read records base's answers; a throwaway with the
// cache off.
func (m *branchMemo) nextBase(baseRef, base string, ahead int) *baseMemo {
	b := &baseMemo{Checked: base, Ahead: ahead}
	if m != nil {
		if m.next.Bases == nil {
			m.next.Bases = map[string]*baseMemo{}
		}
		m.next.Bases[baseRef] = b
	}
	return b
}

// reusable is prev when it still describes the tip against base: the same
// ahead count — with the tip fixed, the fork moves only when base gained
// some of the branch's own commits, which lowers ahead — and base grown from
// the commit prev was brought up to, not rewritten. nil otherwise: the
// checks then run in full.
func (g *gitState) reusable(ctx context.Context, prev *baseMemo, base string, ahead int) *baseMemo {
	if prev == nil || prev.Ahead != ahead || (prev.Checked != base && !g.grownFrom(ctx, prev.Checked, base)) {
		return nil
	}
	return prev
}

// grownFrom: checked is an ancestor of base — on base's first-parent line
// when that is already read, else `merge-base --is-ancestor`, once per pair
// and run. A failed answer is "no" (the full checks run).
func (g *gitState) grownFrom(ctx context.Context, checked, base string) bool {
	if line := g.firstParent[base]; line[checked] {
		return true
	}
	key := checked + ".." + base
	if is, ok := g.cache.ancestor[key]; ok {
		return is
	}
	_, code, err := g.git(ctx, "merge-base", "--is-ancestor", checked, base)
	switch {
	case err == nil:
		g.cache.ancestor[key] = true
	case code == 1 && ctx.Err() == nil:
		g.cache.ancestor[key] = false
	}
	return err == nil
}

// squashGained decides the squash test from prev's answer and the commits
// base gained since prev.Checked, when that is exact: prev's window held
// every commit since the fork (fewer than squashWindow), so today's window
// is among those and the gained ones. No match among either is "none"; a
// match is "match" only while both still fit in one window. ok false: the
// window is read again.
func (g *gitState) squashGained(ctx context.Context, prev *baseMemo, base string, next *baseMemo) (verdict, bool) {
	if prev.Window >= squashWindow {
		return unknown, false
	}
	gained, ok := g.gainedSince(ctx, prev.Checked, base)
	if !ok || len(gained) >= squashWindow {
		return unknown, false
	}
	match := prev.Squash == squashMatch ||
		slices.ContainsFunc(gained, func(c string) bool { return g.commitPatch[c] == prev.DiffID })
	total := prev.Window + len(gained)
	switch {
	case !match:
		next.Squash, next.Window = squashNone, min(total, squashWindow)
		return notMerged, true
	case total <= squashWindow:
		next.Squash, next.Window = squashMatch, total
		return merged, true
	}
	return unknown, false
}

// gainedSince is the non-merge commits of checked..base (at most
// squashWindow), their patch ids read into commitPatch; once per pair and
// run, every branch sharing it. ok false when git failed.
func (g *gitState) gainedSince(ctx context.Context, checked, base string) ([]string, bool) {
	key := checked + ".." + base
	if commits, ok := g.cache.gained[key]; ok {
		return commits, true
	}
	out, _, err := g.git(ctx, "rev-list", "--no-merges", "--max-count="+strconv.Itoa(squashWindow), key)
	if err != nil {
		return nil, false
	}
	commits := strings.Fields(out)
	if len(commits) < squashWindow && !g.readPatches(ctx, commits) {
		return nil, false
	}
	g.cache.gained[key] = commits
	return commits, true
}

// reflogCached is reflogOf, reused while the reflog file's size and mtime
// are the ones the stored answer was read with. The file is looked at before
// the reflog is read, so a write in between makes the next run read again.
func (g *gitState) reflogCached(ctx context.Context, branch, sha string) branchReflog {
	m := g.pending
	key, keyed := g.cache.reflogKeyOf("refs/heads/" + branch)
	if keyed && m.prev != nil && m.prev.Reflog != nil && m.prev.Reflog.Key == key {
		r := m.prev.Reflog
		m.next.Reflog = r
		return branchReflog{read: true, ok: true, tipHere: r.TipHere, ownCommit: r.OwnCommit}
	}
	r := g.reflogOf(ctx, branch, sha)
	if keyed && r.ok {
		m.next.Reflog = &reflogMemo{Key: key, TipHere: r.tipHere, OwnCommit: r.ownCommit}
	}
	return r
}

// contentReadable: a content read passes the folder's filter guard now —
// one probe diff (empty: a commit against itself) through the Runner, the
// first time in a run a stored squash answer would stand in for one. A
// refusal fails the branch (and leaves the guard note) as the read itself
// would have; it is asked again next time.
func (g *gitState) contentReadable(ctx context.Context) bool {
	if g.cache.readable && g.cache.readableAt == *g.o.refusals {
		return true
	}
	base := g.bases[0]
	_, _, err := g.git(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--quiet", base, base)
	g.cache.readable, g.cache.readableAt = err == nil, *g.o.refusals
	return err == nil
}

// reflogKeyOf is the identity of ref's reflog file, <common dir>/logs/<ref>
// (one stat, no git); ok false with the cache off, under reftable, for a
// name that is no plain path below logs/, for a symbolic ref (git may read
// its target's reflog), or when stat fails other than "does not exist".
func (c *driftCache) reflogKeyOf(ref string) (reflogKey, bool) {
	if c == nil || c.reftable || !plainRefPath(ref) || !c.plainRef(ref) {
		return reflogKey{}, false
	}
	st, err := os.Stat(filepath.Join(c.commonDir, "logs", filepath.FromSlash(ref)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return reflogKey{Absent: true}, true
	case err != nil:
		return reflogKey{}, false
	}
	return reflogKey{Size: st.Size(), MTime: st.ModTime().UnixNano()}, true
}

// plainRef: ref is no symbolic ref — its loose file, if any, is a regular
// file (core.preferSymlinkRefs writes a symbolic ref as a symlink) that does
// not start with "ref:" (a packed ref cannot be symbolic). A read error is
// "no".
func (c *driftCache) plainRef(ref string) bool {
	path := filepath.Join(c.commonDir, filepath.FromSlash(ref))
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true
	case err != nil || !st.Mode().IsRegular():
		return false
	}
	// Non-blocking and no-follow, then the descriptor must be the regular
	// file Lstat saw: a path swapped for a FIFO in between must not block.
	f, err := openRefFile(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || !os.SameFile(st, fi) {
		return false
	}
	head := make([]byte, 4)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false
	}
	return string(head[:n]) != "ref:"
}

// plainRefPath: every /-separated part of ref is a plain file name.
func plainRefPath(ref string) bool {
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\\x00") {
			return false
		}
	}
	return true
}

// saveCache writes g's cache and returns the report's note, "" when saved
// or off.
func (g *gitState) saveCache() string {
	if g.cacheNote != "" {
		return g.cacheNote
	}
	if g.cache == nil {
		return ""
	}
	if err := g.cache.save(g.refGone); err != nil {
		return cacheNotSaved(err)
	}
	return ""
}

// refGone: this run's ref read asked for ref (in any case) and did not
// return it. A ref the run did not ask about — a closed target's branch
// under OpenOnly — is never gone.
func (g *gitState) refGone(ref string) bool {
	if g.asked == nil || g.refs == nil || hasFoldedKey(g.refs, ref) {
		return false
	}
	for a := range g.asked {
		if strings.EqualFold(a, ref) {
			return true
		}
	}
	return false
}

// save merges the entries this run stored over the file as it is now
// (another run may have written or pruned it since the load: everything
// else comes from that fresh read), prunes, and writes a temp file renamed over the old
// one, so a reader never sees half a file. Two writers racing lose at most
// one's entries, which cost a recompute. Other files of the directory not
// written for cacheMaxIdle are deleted.
func (c *driftCache) save(gone func(ref string) bool) error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	refs := c.read()
	for ref := range c.touched {
		refs[ref] = c.refs[ref]
	}
	for ref, e := range refs {
		if !c.touched[ref] && (c.now.Sub(e.LastUsed) > cacheMaxIdle || gone(ref)) {
			delete(refs, ref)
		}
	}
	data, err := json.Marshal(cacheFile{Version: cacheVersion, Refs: refs})
	if err != nil {
		return err
	}
	if err := writeAtomic(c.path, data); err != nil {
		return err
	}
	c.pruneDir(dir)
	return nil
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := renameFile(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("replacing %s: %w", filepath.Base(path), err)
	}
	return nil
}

// pruneDir deletes the directory's other cache and temp files not written
// for cacheMaxIdle: a deleted repository's file, a killed writer's temp.
func (c *driftCache) pruneDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || name == filepath.Base(c.path) ||
			(!strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".tmp")) {
			continue
		}
		if info, err := e.Info(); err == nil && c.now.Sub(info.ModTime()) > cacheMaxIdle {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}
