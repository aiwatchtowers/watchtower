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

// Catch reasons (spec §5, §6, §9). The ownership reasons are in ownership.go.
const (
	ReasonMainFolder         = "main_folder"
	ReasonWorkbenchFolder    = "workbench_folder"
	ReasonLocked             = "locked"
	ReasonUncommittedChanges = "uncommitted_changes"
	// ReasonIgnoredFiles: git-ignored files that are not a cache or
	// Watchtower's integration (a plan ledger, notes); the first one's path
	// is in detail (#1878).
	ReasonIgnoredFiles   = "ignored_files"
	ReasonProcessRunning = "process_running"
	// ReasonProcessUnknown: a process of the current user whose cwd the
	// scan could not see; it may be working inside, so the worktree stays.
	ReasonProcessUnknown      = "process_unknown"
	ReasonSessionInIt         = "session_in_it"
	ReasonYouAreInIt          = "you_are_in_it"
	ReasonUnpushedCommits     = "unpushed_commits"
	ReasonOperationInProgress = "operation_in_progress"
	ReasonDefaultBranch       = "default_branch"
	// ReasonDefaultBranchUnknown: no origin/HEAD, main or master (or git
	// failed reading origin/HEAD); every branch is kept.
	ReasonDefaultBranchUnknown = "default_branch_unknown"
	ReasonCheckedOut           = "checked_out"
	// ReasonClaudeHome: the worktree is under the owner's ~/.claude.
	ReasonClaudeHome    = "claude_home"
	ReasonNotAWorktree  = "not_a_worktree"
	ReasonNotABranch    = "not_a_branch"
	ReasonSessionRecent = "session_recent"
	// ReasonCheckFailed: a catch could not be evaluated (git or a file read
	// failed); the item is kept with the error in detail.
	ReasonCheckFailed = "check_failed"
	// ReasonContainsWorktree: another worktree or repository lies inside;
	// its path is in detail.
	ReasonContainsWorktree = "contains_worktree"
)

// Windows of the in-use catches: another session counts as in a worktree
// when it reported within inUseWindow (W6); the sweep keeps an item whose
// owner session was active within recentOwnerWindow.
const (
	inUseWindow       = 24 * time.Hour
	recentOwnerWindow = 7 * 24 * time.Hour
)

// nestedScanBudget bounds W9's walk of one worktree, and W10's; over it
// the worktree is kept (check_failed).
const nestedScanBudget = 20 * time.Second

// worktreeCatch returns the reason a worktree is kept, "" to let it pass.
type worktreeCatch func(ctx context.Context, b *builder, w worktree) (reason, detail string, err error)

// worktreeCatches is W1–W10 in order (spec §5; W10 #1878); the sweep swaps W2 for the
// recent-owner rule, and a prunable worktree (its directory is gone) meets
// the folder, ownership and unpushed catches: pruning drops its HEAD, which
// may be the only ref to its commits.
func (b *builder) worktreeCatches(w worktree) []worktreeCatch {
	own := catchOwnWorktree
	if b.req.Sweep {
		own = catchRecentOwner
	}
	if w.Prunable {
		return []worktreeCatch{catchClaudeHome, catchFolders, own, catchUnlockPending, catchUnpushed}
	}
	catches := []worktreeCatch{catchClaudeHome, catchFolders, own, catchLocked, catchUncommitted}
	if !b.req.beforeStop {
		catches = append(catches, catchProcesses)
	}
	return append(append(catches, catchSessionInIt), laterCatches()...)
}

// laterCatches are W7–W10, the ones after the in-use catches: what keeps a
// worktree even when nothing holds it (Holder.WorktreeStays).
func laterCatches() []worktreeCatch {
	return []worktreeCatch{catchUnpushed, catchOperation, catchNested, catchIgnoredWork}
}

// catchClaudeHome keeps anything under the owner's ~/.claude, and every
// worktree when the home directory is unknown.
func catchClaudeHome(_ context.Context, b *builder, w worktree) (string, string, error) {
	if b.homeErr != nil {
		return "", "", fmt.Errorf("locating the home directory: %w", b.homeErr)
	}
	for _, dir := range b.claudeHome {
		if pathWithin(w.Root, dir) {
			return ReasonClaudeHome, dir, nil
		}
	}
	return "", "", nil
}

// catchFolders is W1: the main worktree, a workbench folder or a worktree
// holding one.
func catchFolders(_ context.Context, b *builder, w worktree) (string, string, error) {
	if w.Main {
		return ReasonMainFolder, "", nil
	}
	for _, f := range b.folders {
		if pathWithin(f, w.Root) {
			return ReasonWorkbenchFolder, f, nil
		}
	}
	return "", "", nil
}

// catchOwnWorktree is W2: observed by the session and born after it, or
// the placed row's own worktree (owned by record, spec 2026-10-14 §9). In a
// folder that left the bench only a root of the session's own cwd ledger
// can pass (PROJ-18, #2003): the folder is the owner's now.
func catchOwnWorktree(_ context.Context, b *builder, w worktree) (string, string, error) {
	if b.session.FolderRemoved && !b.ledgerRoots[w.Root] {
		return ReasonNotThisSession, detailFolderLeft, nil
	}
	if b.seen.placedRoot != "" && w.Root == b.seen.placedRoot {
		return "", "", nil
	}
	if !b.seen.sawWorktree(w) {
		return ReasonNotThisSession, "", nil
	}
	birth, known := b.worktreeBirth(w.Root)
	return bornReason(birth, known, b.session.CreatedAt), "", nil
}

// worktreeBirth is the birth of root's admin dir through Deps.WorktreeBirth
// (the platform's when nil).
func (b *builder) worktreeBirth(root string) (time.Time, bool) {
	birthOf := birthTime
	if b.deps.WorktreeBirth != nil {
		birthOf = b.deps.WorktreeBirth
	}
	return b.repo.worktreeBirth(root, birthOf)
}

// catchRecentOwner is the sweep's W2: a session that recorded the worktree
// is live or was active within recentOwnerWindow and is not finished.
func catchRecentOwner(_ context.Context, b *builder, w worktree) (string, string, error) {
	for _, id := range b.rootOwners[w.Root] {
		if a, ok := b.activity[id]; ok && b.recentlyActive(a) {
			return ReasonSessionRecent, a.Title, nil
		}
	}
	return "", "", nil
}

func (b *builder) recentlyActive(a SessionActivity) bool {
	if b.live[a.ID] {
		return true
	}
	last := a.ReportedAt
	if a.LastActive.After(last) {
		last = a.LastActive
	}
	return !a.Finished && !last.IsZero() && b.now.Sub(last) <= recentOwnerWindow
}

// catchLocked is W3: a locked worktree is kept unless its branch is merged
// with a commit of its own and it has been idle for idleFor (#2402 §3,
// lockedMayGo); its lock is read afresh from its admin dir. A worktree an
// earlier apply unlocked and could not lock again (its marker is there) is
// kept as check_failed.
func catchLocked(ctx context.Context, b *builder, w worktree) (string, string, error) {
	admin := b.repo.adminDirs[w.Root]
	st, err := readLock(w, admin)
	switch {
	case err != nil:
		return "", "", err
	case st.marked:
		return "", "", errUnlockPending
	case !st.locked:
		return "", "", nil
	case w.Locked && b.sameLockAsListed(admin, st.seen) && b.lockedMayGo(ctx, w, admin):
		// Only the lock the listing showed is judged (fix rounds 2–3,
		// R2-1/R3-1): one taken or replaced since is someone claiming the
		// worktree now, whatever its idleness says.
		b.judge(w.Root, st.seen)
		return "", "", nil
	}
	return ReasonLocked, "", nil
}

// catchUnlockPending is catchLocked's marker check for a prunable worktree,
// which meets no lock check (final review residual Q3): an earlier apply
// unlocked it and could not lock it again, so it is kept as check_failed
// (errUnlockPending) rather than removed with its marker. A marker that
// cannot be read is an error too.
func catchUnlockPending(_ context.Context, b *builder, w worktree) (string, string, error) {
	admin := b.repo.adminDirs[w.Root]
	if admin == "" {
		return "", "", nil
	}
	switch _, err := os.Lstat(filepath.Join(admin, unlockMarker)); {
	case err == nil:
		return "", "", errUnlockPending
	case !errors.Is(err, fs.ErrNotExist):
		return "", "", fmt.Errorf("reading the lock of %s: %w", w.Root, err)
	}
	return "", "", nil
}

// catchUncommitted is W4.
func catchUncommitted(ctx context.Context, b *builder, w worktree) (string, string, error) {
	dirty, err := b.repo.isDirty(ctx, w.Root)
	if err != nil || !dirty {
		return "", "", err
	}
	return ReasonUncommittedChanges, "", nil
}

// catchIgnoredWork is W10: git-ignored files that are not regenerable
// (ignored.go, #1878). It runs after W9 so a nested worktree or repository
// keeps its own reason; the sweep runs it too.
func catchIgnoredWork(ctx context.Context, b *builder, w worktree) (string, string, error) {
	first, err := b.ignoredWork(ctx, w, nestedScanBudget)
	if err != nil || first == "" {
		return "", "", err
	}
	return ReasonIgnoredFiles, "ignored file: " + first, nil
}

// catchProcesses is W5: a process inside that is not an orphan of this
// session, or an orphan the stop left behind (Request.orphansIn). The sweep
// never terminates, so an orphan blocks it too.
func catchProcesses(_ context.Context, b *builder, w worktree) (string, string, error) {
	orphans, blockers := b.req.orphansIn(b.procs, w.Root, b.self)
	if b.req.Sweep {
		blockers = append(blockers, orphans...)
	}
	if len(blockers) == 0 {
		return "", "", nil
	}
	p := blockers[0]
	detail := fmt.Sprintf("process in use: %s pid %d", procLabel(p), p.PID)
	if ProcUnknown(p) {
		return ReasonProcessUnknown, detail, nil
	}
	return ReasonProcessRunning, detail, nil
}

// procLabel names p for a message: its executable's base name, else ps's
// comm, else "unknown".
func procLabel(p Proc) string {
	for _, name := range []string{p.Exe, p.Name} {
		if name != "" {
			return filepath.Base(name)
		}
	}
	return "unknown"
}

// catchSessionInIt is W6: the caller works inside, or another session whose
// agent works inside is live or reported within inUseWindow and is not
// finished. A session being deleted (delete_requested_at set) whose
// terminal is not live never counts — the planned row or any other (spec
// 2026-11-10 §3, ask #1389): a delete never sets finished_at, so its last
// report stays fresh, yet its terminal is closed and it works there no
// more; two deleted rows of one worktree would otherwise keep each other.
// A live terminal still counts, deleting or not, and a row not being
// deleted — the planned one included, in a Clean Up screen plan or a
// headless --session N — keeps W6 as before.
func catchSessionInIt(_ context.Context, b *builder, w worktree) (string, string, error) {
	reason, detail := b.sessionWorkingIn(func(a SessionActivity) bool { return pathWithin(a.AgentCwd, w.Root) })
	return reason, detail, nil
}

// sessionWorkingIn is W6's rule over the sessions with an agent cwd that
// inside says is in the place judged: catchSessionInIt's for a worktree,
// sessionInLeftover's (by identity) for a leftover.
func (b *builder) sessionWorkingIn(inside func(a SessionActivity) bool) (string, string) {
	reason, detail := "", ""
	for _, a := range b.activity {
		if a.AgentCwd == "" || !inside(a) {
			continue
		}
		if b.req.beforeStop && a.ID == b.req.SessionID {
			continue // the agent the close is about to stop
		}
		if b.req.CallerSessionID != 0 && a.ID == b.req.CallerSessionID {
			return ReasonYouAreInIt, ""
		}
		if a.DeleteRequested && !b.live[a.ID] {
			continue
		}
		if b.live[a.ID] || (!a.Finished && !a.ReportedAt.IsZero() && b.now.Sub(a.ReportedAt) <= inUseWindow) {
			reason, detail = ReasonSessionInIt, a.Title
		}
	}
	return reason, detail
}

// catchUnpushed is W7: HEAD in neither the default branch nor a remote ref.
func catchUnpushed(ctx context.Context, b *builder, w worktree) (string, string, error) {
	head, err := b.repo.recordedHead(w)
	if err != nil {
		return "", "", err
	}
	in, err := b.repo.isContained(ctx, head)
	if err != nil || in {
		return "", "", err
	}
	return ReasonUnpushedCommits, "", nil
}

// catchOperation is W8.
func catchOperation(_ context.Context, b *builder, w worktree) (string, string, error) {
	marker, err := b.repo.operationIn(w.Root)
	if err != nil || marker == "" {
		return "", "", err
	}
	return ReasonOperationInProgress, marker, nil
}

// catchNested is W9: another listed worktree, or any `.git` file or
// directory but the worktree's own, inside it. `git worktree remove`
// deletes the whole directory, ignored files included, so a worktree or
// repository nested under an ignored directory would go with its own
// uncommitted work.
func catchNested(ctx context.Context, b *builder, w worktree) (string, string, error) {
	for _, o := range b.repo.worktrees {
		if o.Root != w.Root && pathWithin(o.Root, w.Root) {
			return ReasonContainsWorktree, o.Root, nil
		}
	}
	nested, err := b.nestedIn(ctx, w.Root)
	if err != nil || nested == "" {
		return "", "", err
	}
	return ReasonContainsWorktree, nested, nil
}

// nestedIn is W9's walk of root, served from b.walked when it has root; a
// failed walk is not cached.
func (b *builder) nestedIn(ctx context.Context, root string) (string, error) {
	b.walkMu.Lock()
	nested, ok := b.walked[root]
	b.walkMu.Unlock()
	if ok {
		return nested, nil
	}
	nested, err := findNestedRepository(ctx, root, nestedScanBudget)
	if err == nil && b.walked != nil {
		b.walkMu.Lock()
		b.walked[root] = nested
		b.walkMu.Unlock()
	}
	return nested, err
}

// branchCatch returns the reason a branch is kept, "" to let it pass.
type branchCatch func(ctx context.Context, b *builder, br branchRef) (reason, detail string, err error)

// branchCatches is B1–B4 in order; the sweep swaps B3 for the
// recent-owner rule.
func (b *builder) branchCatches() []branchCatch {
	own := catchOwnBranch
	if b.req.Sweep {
		own = catchBranchRecentOwner
	}
	if b.req.Sweep && len(b.req.pendingBranches) > 0 {
		// The pending phase (pending.go): the entry's identity first, the
		// merge evidence last.
		return []branchCatch{catchPendingIdentity, catchDefaultBranch, catchCheckedOut, own, catchBranchUnpushed,
			catchPendingEvidence}
	}
	return []branchCatch{catchDefaultBranch, catchCheckedOut, own, catchBranchUnpushed}
}

// catchDefaultBranch is B1; an unknown default branch keeps every branch.
func catchDefaultBranch(_ context.Context, b *builder, br branchRef) (string, string, error) {
	if b.repo.defaultBranch == "" {
		// The lookup error is reported as the keep detail, not returned:
		// an unknown default branch keeps the branch rather than failing.
		detail := ""
		if b.repo.defaultErr != nil {
			detail = b.repo.defaultErr.Error()
		}
		return ReasonDefaultBranchUnknown, detail, nil
	}
	if br.Name == b.repo.defaultBranch {
		return ReasonDefaultBranch, "", nil
	}
	return "", "", nil
}

// catchCheckedOut is B2: checked out in a worktree that stays.
func catchCheckedOut(_ context.Context, b *builder, br branchRef) (string, string, error) {
	if root, ok := b.checkedOutStaying[br.Name]; ok {
		return ReasonCheckedOut, root, nil
	}
	return "", "", nil
}

// catchOwnBranch is B3: observed by the session and born after it, or the
// placed row's own worktree_branch (owned by record, spec 2026-10-14 §9). A
// §2c candidate another worktree's unreadable HEAD log left undecided is
// created_unknown (auto cleanup spec 2026-11-10 §2c).
func catchOwnBranch(_ context.Context, b *builder, br branchRef) (string, string, error) {
	if b.session.FolderRemoved { // every branch of a folder that left the bench is the owner's (#2003)
		return ReasonNotThisSession, detailFolderLeft, nil
	}
	if b.seen.placedBranch != "" && br.Name == b.seen.placedBranch { // observePlacement set it only when born no later than the row
		return "", "", nil
	}
	if !b.seen.branches[br.Name] {
		if b.seen.unknown[br.Name] {
			return ReasonCreatedUnknown, "", nil
		}
		return ReasonNotThisSession, "", nil
	}
	birth, known := b.repo.branchBirth(br.Name)
	return bornReason(birth, known, b.session.CreatedAt), "", nil
}

// catchBranchRecentOwner is the sweep's B3: the owner of the worktree the
// branch is checked out in is recent.
func catchBranchRecentOwner(ctx context.Context, b *builder, br branchRef) (string, string, error) {
	if root, ok := b.checkedOutIn[br.Name]; ok {
		return catchRecentOwner(ctx, b, worktree{Root: root})
	}
	return "", "", nil
}

// catchBranchUnpushed is B4.
func catchBranchUnpushed(ctx context.Context, b *builder, br branchRef) (string, string, error) {
	in, err := b.repo.isContained(ctx, br.Sha)
	if err != nil || in {
		return "", "", err
	}
	return ReasonUnpushedCommits, "", nil
}
