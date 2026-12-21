package sessioncleanup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/workbenchcheck"
)

// Pending branches (#2414 item 1): the repository pass deletes a branch
// only once its worktree item ended Done in the same apply, so a pass that
// stops between the two (its budget, the daemon quitting) would leave the
// branch for ever. Right before it removes a worktree whose branch is to go
// with it, the pass records that branch in a file in Watchtower's own
// state — never in the repository: <workspace>/cleanup/pending-branches/
// <sha256 of the resolved git common dir>, one entry per line (the branch,
// its tip, the worktree's root, the common dir's device and inode), a temp
// file renamed over it — and drops the entry once its item settled. Every
// repository pass first replays the entries still pending: a branch goes
// only when the common dir is still the directory the entry was recorded in
// (a repository replaced at the same path drops the entry, deleting
// nothing), the worktree it was recorded with is no longer registered, its
// tip is still the recorded one,
// the sweep's branch rules pass, and it is merged into the default branch
// with a commit of its own. Only the repository pass writes the file, under
// the repository's cleanup lock.

// pendingFileMax bounds the file read: a few hundred entries.
const pendingFileMax = 256 << 10

// pendingEntry is one pending branch: its name, the tip it had when its
// worktree was about to go, that worktree's root, and the device and inode
// of the git common dir it was recorded in (addPending sets them).
type pendingEntry struct {
	Branch, Tip, Root string
	Repo              [2]uint64
}

// line is e as the file stores it: "<branch> <tip> <root> <dev>:<ino>",
// the root in unpadded URL-safe base64 (any byte of a path, no space or
// newline). A branch name holds no space or control character (git's
// rules).
func (e pendingEntry) line() string {
	return fmt.Sprintf("%s %s %s %d:%d", e.Branch, e.Tip, base64.RawURLEncoding.EncodeToString([]byte(e.Root)),
		e.Repo[0], e.Repo[1])
}

// parsePendingLine is line's inverse; false for a malformed line — one
// without the repository's identity included.
func parsePendingLine(line string) (pendingEntry, bool) {
	fields := strings.Split(line, " ")
	if len(fields) != 4 || !plausibleBranchName(fields[0]) || !isObjectID(fields[1]) {
		return pendingEntry{}, false
	}
	root, err := base64.RawURLEncoding.DecodeString(fields[2])
	if err != nil || !filepath.IsAbs(string(root)) || strings.ContainsRune(string(root), 0) {
		return pendingEntry{}, false
	}
	devS, inoS, ok := strings.Cut(fields[3], ":")
	dev, derr := strconv.ParseUint(devS, 10, 64)
	ino, ierr := strconv.ParseUint(inoS, 10, 64)
	if !ok || derr != nil || ierr != nil || ino == 0 {
		return pendingEntry{}, false
	}
	return pendingEntry{Branch: fields[0], Tip: fields[1], Root: string(root), Repo: [2]uint64{dev, ino}}, true
}

// errPendingRepoChanged: the common dir at rp.key is not the directory the
// pass checked (rp.id) — replaced since: no entry is written for it.
var errPendingRepoChanged = errors.New("the repository is not the one this pass checked")

// checkedRepoIdentity is the identity the pass checked (rp.id), the one an
// entry records, once a fresh Stat of rp.key confirms it is still that
// directory; none checked, or another one there now, is an error (the
// caller keeps the worktree this pass).
func checkedRepoIdentity(rp passRepo) ([2]uint64, error) {
	if rp.id == nil {
		return [2]uint64{}, fmt.Errorf("%w: no identity was taken", errPendingRepoChanged)
	}
	dev, ino, ok := identity(rp.id)
	if !ok {
		return [2]uint64{}, fmt.Errorf("%s has no device and inode here", rp.key)
	}
	now, err := repoIdentity(rp.key)
	if err != nil {
		return [2]uint64{}, err
	}
	if now != [2]uint64{dev, ino} {
		return [2]uint64{}, fmt.Errorf("%w: %s", errPendingRepoChanged, rp.key)
	}
	return now, nil
}

// repoIdentity is the device and inode of the git common dir commonDir.
func repoIdentity(commonDir string) ([2]uint64, error) {
	fi, err := os.Stat(commonDir)
	if err != nil {
		return [2]uint64{}, fmt.Errorf("reading %s: %w", commonDir, err)
	}
	dev, ino, ok := identity(fi)
	if !ok {
		return [2]uint64{}, fmt.Errorf("%s has no device and inode here", commonDir)
	}
	return [2]uint64{dev, ino}, nil
}

// isObjectID: s is a full SHA-1 or SHA-256 object id in lower-case hex.
func isObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

// pendingFile is the pending-branches file of the repository whose git
// common dir (symlink-resolved, the cleanup lock's key) is commonDir; ""
// when the pass has no state dir (AutoDeps.StateDir unset).
func (ad AutoDeps) pendingFile(commonDir string) string {
	if ad.StateDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(commonDir))
	return filepath.Join(ad.StateDir, "cleanup", "pending-branches", hex.EncodeToString(sum[:]))
}

// readPending reads the entries in path, one per branch (the last line of
// a branch wins): none when it is missing; an error when it is not a small
// regular file or cannot be read. A malformed line is skipped and counted.
func readPending(path string) (entries []pendingEntry, skipped int, err error) {
	body, _, err := readSmallFile(path, pendingFileMax)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("reading %s: %w", path, err)
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		if line == "" {
			continue
		}
		e, ok := parsePendingLine(line)
		if !ok {
			skipped++
			continue
		}
		entries = putPending(entries, e)
	}
	return entries, skipped, nil
}

// errPendingTooLarge: the entries would not fit the file's bound.
var errPendingTooLarge = errors.New("the pending branches would exceed their file's bound")

// putPending is entries with e in place of any entry of its branch.
func putPending(entries []pendingEntry, e pendingEntry) []pendingEntry {
	entries = slices.DeleteFunc(entries, func(o pendingEntry) bool { return o.Branch == e.Branch })
	return append(entries, e)
}

// plausibleBranchName: name is a valid branch name by git's rules
// (`git check-ref-format --branch`, for refs/heads/<name>): not "@", not
// starting with '-' or '/', not ending with '/' or '.', no "..", "@{" or
// "//", no ASCII control character, space or any of ~^:?*[\, and no
// component starting with '.' or ending with ".lock". Other bytes — Unicode
// letters and whitespace included — are allowed, as git allows them.
func plausibleBranchName(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") {
		return false
	}
	for i := range len(name) {
		if c := name[i]; c < 0x20 || c == 0x7f || strings.IndexByte(" ~^:?*[\\", c) >= 0 {
			return false
		}
	}
	for comp := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(comp, ".") || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}

// writePending replaces path with entries (temp file + rename: a reader
// sees the old list or the new one, never half); none removes it.
func writePending(path string, entries []pendingEntry) error {
	if len(entries) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing %s: %w", path, err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.line())
		b.WriteByte('\n')
	}
	if b.Len() > pendingFileMax {
		// It could never be read back (readPending's bound): refused.
		return fmt.Errorf("%w: %d bytes, at most %d", errPendingTooLarge, b.Len(), pendingFileMax)
	}
	return fsutil.WriteFileAtomic(path, []byte(b.String()), 0o600) //nolint:wrapcheck // names the file
}

// addPending records e in the repository's pending file: called right
// before e's worktree is removed (applier.notePending). It fails closed —
// the caller then keeps the worktree this pass — when the file is there
// but cannot be read (it is never overwritten: its entries may still be
// pending) or the write fails or would exceed pendingFileMax. undo puts
// back what the file held for e's branch before (nothing, or an older
// entry) while e is still the entry there; a write that fails is logged
// and leaves e (still guarded: its worktree stays registered).
func (ad AutoDeps) addPending(rp passRepo, e pendingEntry) (undo func(), err error) {
	path := ad.pendingFile(rp.key)
	if path == "" {
		return nil, nil
	}
	if e.Repo, err = checkedRepoIdentity(rp); err != nil {
		return nil, fmt.Errorf("recording the pending branch %s: %w", e.Branch, err)
	}
	entries, _, err := readPending(path)
	if err != nil {
		return nil, fmt.Errorf("recording the pending branch %s: %w", e.Branch, err)
	}
	prev, hadPrev := pendingEntry{}, false
	if i := slices.IndexFunc(entries, func(o pendingEntry) bool { return o.Branch == e.Branch }); i >= 0 {
		prev, hadPrev = entries[i], true
	}
	if err := writePending(path, putPending(entries, e)); err != nil {
		return nil, fmt.Errorf("recording the pending branch %s: %w", e.Branch, err)
	}
	return func() {
		now, _, err := readPending(path)
		if err == nil {
			if !slices.Contains(now, e) {
				return
			}
			now = slices.DeleteFunc(now, func(o pendingEntry) bool { return o == e })
			if hadPrev {
				now = putPending(now, prev)
			}
			err = writePending(path, now)
		}
		if err != nil {
			ad.logf("session cleanup: repository %s: taking back the pending branch %s: %v", rp.key, e.Branch, err)
		}
	}, nil
}

// settlePending drops from the repository's pending file every entry whose
// item settled in items (pendingSettled) and keeps the rest.
func (ad AutoDeps) settlePending(rp passRepo, items []Item) {
	path := ad.pendingFile(rp.key)
	if path == "" {
		return
	}
	entries, skipped, err := readPending(path)
	if err != nil || len(entries) == 0 && skipped == 0 {
		return // unreadable: the pending phase said so, and the next record replaces it
	}
	left := slices.DeleteFunc(slices.Clone(entries), func(e pendingEntry) bool { return pendingSettled(e.Branch, items) })
	if len(left) == len(entries) && skipped == 0 {
		return
	}
	if err := writePending(path, left); err != nil {
		ad.logf("session cleanup: repository %s: updating the pending branches: %v", rp.key, err)
	}
}

// pendingSettled: the apply reached a verdict on branch name. A worktree
// of it that was not removed decides: kept for a reason of its own (in use,
// unpushed…), the branch stays with it and is no longer pending. Otherwise
// the branch item decides: deleted, or kept for a reason of its own. Not
// settled: no item of it here (its worktree is not a candidate yet), an
// item stopped or never attempted, a check that could not be made (the
// default branch unknown included), and a branch still checked out or
// whose recorded worktree is still registered — that worktree settles it
// later.
func pendingSettled(name string, items []Item) bool {
	var branch *Item
	for i := range items {
		it := &items[i]
		switch {
		case it.Kind == KindWorktree && it.Branch == name && !it.Done:
			return verdict(*it)
		case it.Kind == KindBranch && it.Name == name:
			branch = it
		}
	}
	if branch == nil {
		return false
	}
	return branch.Done || verdict(*branch) && branch.Reason != ReasonCheckedOut
}

// verdict: it was kept for a reason of its own, not because the apply
// stopped, did not get to it or could not check it.
func verdict(it Item) bool {
	if it.Action != ActionKeep || it.stopped {
		return false
	}
	switch it.Reason {
	case ReasonNotAttempted, ReasonNotSelected, ReasonNotInPlan, ReasonCheckFailed, ReasonDefaultBranchUnknown,
		ReasonCleanupSetting: // the mode may change back: the entry stays
		return false
	}
	return true
}

// finishPending is the pending phase of a repository's pass, under the
// lock's first hold (passBatch): the entries still pending are planned as
// branch items of their own (Request.pendingBranches) and the ones that may
// go are deleted, each re-checked right before as every delete is; the
// settled entries leave the file. A file that cannot be read is logged
// once and ignored (its branches stay, as before the file existed); a
// malformed line is logged once and dropped.
func (ad AutoDeps) finishPending(ctx context.Context, d Deps, r Request, rp passRepo) ([]Item, error) {
	path := ad.pendingFile(rp.key)
	if path == "" {
		return nil, nil
	}
	entries, skipped, err := readPending(path)
	if err != nil {
		ad.logf("session cleanup: repository %s: the pending branches are ignored: %v", rp.key, err)
		return nil, nil
	}
	if skipped > 0 {
		ad.logf("session cleanup: repository %s: %d malformed line(s) of %s skipped", rp.key, skipped, path)
	}
	if len(entries) == 0 {
		if skipped > 0 {
			ad.settlePending(rp, nil) // nothing left but the malformed lines
		}
		return nil, nil
	}
	r.onlyRoots, r.pendingBranches = map[string]bool{}, map[string]pendingEntry{}
	for _, e := range entries {
		r.pendingBranches[e.Branch] = e
	}
	b, err := newBuilder(ctx, d, r)
	if err != nil {
		return nil, err
	}
	// Pending branches go only while every workbench of the repository is
	// remove_merged (#2987 §3.1); otherwise they stay recorded for a pass
	// after the mode returns.
	if mode, _ := b.settingsOf(worktree{}); mode != db.CleanupRemoveMerged {
		return nil, nil
	}
	p := b.evaluate(ctx)
	var only []string
	for _, it := range p.Items {
		if it.Kind == KindBranch && it.Action == ActionRemove {
			only = append(only, it.Key)
		}
	}
	a := newApplier(b, p, only)
	if len(only) > 0 {
		a.run(ctx)
	}
	ad.settlePending(rp, a.items)
	if a.halt != nil {
		return a.items, fmt.Errorf("stopped: %w", a.halt)
	}
	return a.items, ctx.Err()
}

// catchPendingIdentity is the pending phase's first branch rule: the entry
// still names this branch, in the repository it was recorded in. A common
// dir of another device or inode than the entry's — a repository replaced
// at the same path, whatever its branches — keeps the branch and drops the
// entry (moved); one that cannot be read keeps both. While the worktree it was recorded with is
// registered (a pass that stopped before removing it), the branch stays
// and so does the entry (checked_out: not settled). A tip other than the
// recorded one — new work, or a branch cut again under that name — is not
// the branch whose worktree the pass removed: it stays and the entry goes
// (moved).
func catchPendingIdentity(ctx context.Context, b *builder, br branchRef) (string, string, error) {
	e, ok := b.req.pendingBranches[br.Name]
	if !ok {
		return ReasonCheckFailed, "no pending entry", nil
	}
	repo, err := repoIdentity(b.repo.commonDir)
	switch {
	case err != nil:
		return "", "", err
	case repo != e.Repo:
		return ReasonMoved, detailPendingOtherRepository, nil
	}
	for _, w := range b.repo.worktrees {
		if w.Root == e.Root || w.Root == resolvePath(e.Root) {
			return ReasonCheckedOut, "the worktree it was recorded with is still registered: " + w.Root, nil
		}
	}
	// The tip read by its full ref name, byte for byte: no listing's
	// parsing stands between the entry and the branch (#2414 fix round 2).
	tip, found, err := b.repo.exactTip(ctx, br.Name)
	switch {
	case err != nil:
		return "", "", err
	case !found:
		return ReasonNotABranch, "gone since it was recorded", nil
	case tip != e.Tip:
		return ReasonMoved, fmt.Sprintf("recorded at %s, now %s", short(e.Tip), short(tip)), nil
	case br.Sha != e.Tip:
		return ReasonMoved, fmt.Sprintf("recorded at %s, listed at %s", short(e.Tip), short(br.Sha)), nil
	}
	return "", "", nil
}

// detailPendingOtherRepository: the pending entry was recorded in another
// repository than the one at its common dir's path now.
const detailPendingOtherRepository = "recorded in another repository at this path"

// exactTip is the commit refs/heads/<name> points at (repository-wide
// reads: pinned in the repository pass). found false only when the ref is
// not there by two accounts of git's and by the loose refs: `show-ref
// --verify` exits 1, `for-each-ref` lists no ref of exactly that name, and
// no loose ref file of it is in the common dir (refAbsent). Anything else —
// git failing (exit 128 included, as for a packed-refs it cannot read), the
// accounts disagreeing, a ref that is there but whose commit cannot be read
// — is an error: no verdict, the entry stays.
func (r *repoState) exactTip(ctx context.Context, name string) (string, bool, error) {
	ref := "refs/heads/" + name
	_, code, err := r.git.exitCode(ctx, r.folder, "show-ref", "--verify", "--quiet", ref)
	switch {
	case err != nil:
		return "", false, fmt.Errorf("reading the branch %s: %w", name, err)
	case code != 0:
		absent, err := r.refAbsent(ctx, ref)
		if err == nil && !absent {
			err = errors.New("git does not read it, yet the ref is there")
		}
		if err != nil {
			return "", false, fmt.Errorf("reading the branch %s: %w", name, err)
		}
		return "", false, nil
	}
	out, code, err := r.git.exitCode(ctx, r.folder, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err == nil && code != 0 {
		err = errors.New("its tip is no commit git can read")
	}
	if err != nil {
		return "", false, fmt.Errorf("reading the branch %s: %w", name, err)
	}
	return strings.TrimRight(string(out), "\n"), true, nil
}

// refAbsent: git lists no ref named exactly ref (`for-each-ref`, a
// repository-wide read: pinned in the repository pass), so any ref backend
// answers and a branch and a ref under it (topic, topic/next) are told
// apart. A non-zero exit cannot say: an error. git ignores a loose ref it
// cannot read or parse (permission denied, a file another tool half wrote)
// and lists nothing, so its absence is confirmed by the loose refs too
// (noLooseRef, #2484).
func (r *repoState) refAbsent(ctx context.Context, ref string) (bool, error) {
	out, code, err := r.git.exitCode(ctx, r.folder, "for-each-ref", "--format=%(refname)", ref)
	if err == nil && code != 0 {
		err = fmt.Errorf("git for-each-ref exited %d", code)
	}
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(out)) {
		if strings.TrimSuffix(line, "\n") == ref {
			return false, nil
		}
	}
	return true, r.noLooseRef(ctx, ref)
}

// noLooseRef: no loose ref file of ref is in the common dir (one Lstat, no
// symlink followed). Nothing there, a path through a file (topic/next
// while topic is a loose ref) or a directory (topic while topic/next is
// one) is no loose ref; anything else at the path, or a stat that fails
// otherwise, is an error. A repository whose own config says reftable
// (refStorageIsReftable) keeps no loose refs: for-each-ref alone answers
// there.
func (r *repoState) noLooseRef(ctx context.Context, ref string) error {
	if r.commonDir == "" {
		return errors.New("the repository's common dir is unknown")
	}
	switch reftable, err := r.refStorageIsReftable(ctx); {
	case err != nil:
		return fmt.Errorf("reading the repository's ref storage: %w", err)
	case reftable:
		return nil
	}
	fi, err := os.Lstat(filepath.Join(r.commonDir, filepath.FromSlash(ref)))
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR), err == nil && fi.IsDir():
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("git lists no %s, yet its loose ref file is there (unreadable or broken)", ref)
}

// refStorageIsReftable: the common dir's own config names the reftable
// backend in a repository of format 1 (`extensions.refStorage` and
// `core.repositoryformatversion`, read by git from that file, so a git
// without --show-ref-format answers too); git honours an extension only
// from format 1, so a format-0 repository naming reftable keeps files.
// Unset — or a config git cannot read, which exits the same — is the files
// backend, whose probe is the stricter one (a reftable repository's
// refs/heads is a file, so the probe finds no loose ref there either); a
// value git has no meaning for, or git failing, is an error. A reftable/
// directory alone says nothing.
func (r *repoState) refStorageIsReftable(ctx context.Context) (bool, error) {
	storage, set, err := r.configValue(ctx, "extensions.refStorage")
	switch {
	case err != nil:
		return false, err
	case !set || storage == "files":
		return false, nil
	case storage != "reftable":
		return false, fmt.Errorf("unknown extensions.refStorage %q", storage)
	}
	// As an integer, as git reads it ("01", "+1" are 1); a value git
	// cannot read as one fails git: an error.
	format, set, err := r.configValue(ctx, "core.repositoryformatversion", "--type=int")
	switch {
	case err != nil:
		return false, err
	case !set || format == "0":
		return false, nil
	case format != "1":
		return false, fmt.Errorf("unknown core.repositoryformatversion %q", format)
	}
	return true, nil
}

// configValue is key's value in the common dir's own config file (`git
// config --file`, no other scope, typed by flags); set false when git
// finds none (exit 1).
func (r *repoState) configValue(ctx context.Context, key string, flags ...string) (string, bool, error) {
	args := append([]string{"config", "--file", filepath.Join(r.commonDir, "config")}, flags...)
	out, code, err := r.git.exitCode(ctx, r.folder, append(args, "--get", key)...)
	if err != nil || code == 1 {
		return "", false, err
	}
	return strings.TrimSuffix(string(out), "\n"), true, nil
}

// errMergeUnknown: whether a pending branch is merged with a commit of its
// own could not be told (a git call failed, the budget or ctx ran out):
// the branch stays and its entry with it.
var errMergeUnknown = errors.New("could not tell whether it is merged with a commit of its own")

// catchPendingEvidence is the pending phase's last branch rule: a pending
// branch goes only when it is merged into the default branch with a commit
// of its own (the reflog first, hasOwnCommit). Not merged, or no commit of
// its own: kept, a verdict. Could not tell: an error (check_failed), so
// the entry stays.
func catchPendingEvidence(ctx context.Context, b *builder, br branchRef) (string, string, error) {
	if b.repo.defaultBranch == "" {
		return "", "", errMergeUnknown
	}
	switch b.branchMerge(ctx, br.Name) {
	case workbenchcheck.BranchMerged:
	case workbenchcheck.BranchNotMerged:
		return ReasonCreatedUnknown, "a pending branch goes only when merged with a commit of its own", nil
	default:
		// Missing included: catchPendingIdentity just read the branch by its
		// exact ref, so "missing" here is git disagreeing with itself (the
		// branch deleted in between), not a verdict. The merge check reads
		// a name with Unicode whitespace byte for byte (#2484).
		return "", "", errMergeUnknown
	}
	own, known := b.ownCommitInReflog(ctx, br.Name)
	if !known {
		var err error
		if own, err = b.ownCommitByReachErr(ctx, br.Name); err != nil {
			return "", "", fmt.Errorf("%w: %w", errMergeUnknown, err)
		}
	}
	if ctx.Err() != nil {
		return "", "", fmt.Errorf("%w: %w", errMergeUnknown, ctx.Err())
	}
	if !own {
		return ReasonCreatedUnknown, "a pending branch goes only when merged with a commit of its own", nil
	}
	return "", "", nil
}
