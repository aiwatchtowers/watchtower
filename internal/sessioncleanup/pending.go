package sessioncleanup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"watchtower/internal/fsutil"
)

// Pending branches (#2414 item 1): the repository pass deletes a branch
// only once its worktree item ended Done in the same apply, so a pass that
// stops between the two (its budget, the daemon quitting) would leave the
// branch for ever. Right before it removes worktrees, the pass writes their
// branches' names to a file in Watchtower's own state — never in the
// repository: <workspace>/cleanup/pending-branches/<sha256 of the resolved
// git common dir>, one name per line, a temp file renamed over it — and
// drops each name once its item settled. Every repository pass first
// plans the names still pending as branch items under the sweep's branch
// rules plus two of its own (not checked out anywhere, merged into the
// default branch with a commit of its own: mergedWithOwnWork) and deletes
// the ones that may go. Only the repository pass writes the file, under
// the repository's cleanup lock.

// pendingFileMax bounds the file read: a few thousand names.
const pendingFileMax = 64 << 10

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

// readPending reads the names in path: none when it is missing; an error
// when it is not a small regular file, cannot be read, or holds a line
// that is no branch name (garbage).
func readPending(path string) ([]string, error) {
	body, _, err := readSmallFile(path, pendingFileMax)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var names []string
	for line := range strings.SplitSeq(string(body), "\n") {
		if line == "" {
			continue
		}
		if !plausibleBranchName(line) {
			return nil, fmt.Errorf("%s: %q is not a branch name", path, line)
		}
		if !slices.Contains(names, line) {
			names = append(names, line)
		}
	}
	return names, nil
}

// plausibleBranchName: name passes git's check-ref-format rules for a
// branch that matter here, without running git: valid UTF-8, no control or
// space character, none of ~^:?*[\, no "..", "@{" or "//", not starting
// with '-' or '/' or ending with '/', '.' or ".lock".
func plausibleBranchName(name string) bool {
	if !utf8.ValidString(name) || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune(`~^:?*[\`, r)
	})
}

// writePending replaces path with names (temp file + rename: a reader
// sees the old list or the new one, never half); no names removes it.
func writePending(path string, names []string) error {
	if len(names) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing %s: %w", path, err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	return fsutil.WriteFileAtomic(path, []byte(strings.Join(names, "\n")+"\n"), 0o600) //nolint:wrapcheck // names the file
}

// addPending records the branches of only (the batch's selection) in the
// repository's pending file before any worktree of the batch is removed.
// A file that cannot be read is replaced (the pending phase already said
// so). A write that fails is logged and the batch goes on as before the
// file existed: the branch still goes with its worktree in this apply.
func (ad AutoDeps) addPending(rp passRepo, items []Item, only []string) {
	path := ad.pendingFile(rp.key)
	if path == "" {
		return
	}
	var add []string
	for _, it := range items {
		if it.Kind == KindBranch && slices.Contains(only, it.Key) {
			add = append(add, it.Name)
		}
	}
	if len(add) == 0 {
		return
	}
	names, _ := readPending(path)
	n := len(names)
	for _, name := range add {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == n {
		return
	}
	if err := writePending(path, names); err != nil {
		ad.logf("session cleanup: repository %s: recording the pending branches: %v", rp.key, err)
	}
}

// settlePending drops from the repository's pending file every name whose
// item settled in items (pendingSettled) and keeps the rest.
func (ad AutoDeps) settlePending(rp passRepo, items []Item) {
	path := ad.pendingFile(rp.key)
	if path == "" {
		return
	}
	names, err := readPending(path)
	if err != nil || len(names) == 0 {
		return // unreadable: the pending phase said so, and the next batch's write replaces it
	}
	left := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return pendingSettled(name, items) })
	if len(left) == len(names) {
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
// item stopped or never attempted, a check that could not be made, and a
// branch still checked out — its worktree exists and settles it later.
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
	case ReasonNotAttempted, ReasonNotSelected, ReasonNotInPlan, ReasonCheckFailed:
		return false
	}
	return true
}

// finishPending is the pending phase of a repository's pass, under the
// lock's first hold (passBatch): the names still pending are planned as
// branch items of their own (Request.pendingBranches) and the ones that may
// go are deleted, each re-checked right before as every delete is; the
// settled names leave the file. A file that cannot be read or holds
// garbage is logged once and ignored: its branches stay, as before the
// file existed.
func (ad AutoDeps) finishPending(ctx context.Context, d Deps, r Request, rp passRepo) ([]Item, error) {
	path := ad.pendingFile(rp.key)
	if path == "" {
		return nil, nil
	}
	names, err := readPending(path)
	if err != nil {
		ad.logf("session cleanup: repository %s: the pending branches are ignored: %v", rp.key, err)
		return nil, nil
	}
	if len(names) == 0 {
		return nil, nil
	}
	r.onlyRoots, r.pendingBranches = map[string]bool{}, names
	b, err := newBuilder(ctx, d, r)
	if err != nil {
		return nil, err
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

// catchPendingEvidence is the pending phase's own branch rule: a pending
// branch goes only when it is merged into the default branch with a commit
// of its own (mergedWithOwnWork, the reflog first). The name alone is no
// proof the branch is still the one whose worktree the pass removed: one
// cut again under that name from the default branch, with no commit, or
// one carrying new work, stays.
func catchPendingEvidence(ctx context.Context, b *builder, br branchRef) (string, string, error) {
	if b.mergedWithOwnWork(ctx, br.Name) {
		return "", "", nil
	}
	return ReasonCreatedUnknown, "a pending branch goes only when merged with a commit of its own", nil
}
