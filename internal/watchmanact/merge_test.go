package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/workbenchgit"
)

// --- the merge step (spec 2026-12-01-watchman-autofinish §1) ---------------

// exitCode is a command that exited with code (git merge-base's 1 = "no").
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitCode) ExitCode() int { return int(e) }

// fakeGH scripts gh and git for the merge step: one PR (nil = none) on the
// session's branch, its checks, and what each write does.
type fakeGH struct {
	mu        sync.Mutex
	calls     []string
	def       string
	pr        *prRaw // nil = no PR
	listErr   error
	mergeErr  error
	createErr error
	readyErr  error
	fetchErr  error
	inUmb     bool   // the approved head is in origin/<umbrella>
	merged    string // the tree git merge-tree writes; "" = a conflict
	local     string // refs/heads/<branch>
	tree      string // <head>^{tree}; "" = t1
	remote    string // the branch's head on GitHub; "" = local
	noRemote  bool   // GitHub has no such branch (HTTP 404)
	refErr    error  // reading the branch on GitHub fails
	commitMsg string // the approved head's message on GitHub; "" = prMsg
	noLocal   bool   // the branch is not in the local repository
	// byNumber answers gh pr view <n> (nil entry: pr).
	byNumber map[int]*prRaw
	// queued: a merge GitHub only queues (the PR stays OPEN).
	queued bool
	// mergeThenErr: the merge happens (or the head moves to movedTo) and gh
	// still exits non-zero.
	mergeThenErr error
	movedTo      string
	// listErrAfterMerge: PR reads fail once gh pr merge ran.
	listErrAfterMerge error
	// onList runs on each PR read (a hook for races).
	onList func()
	// onMerge runs on gh pr merge, before it answers (a hook for races).
	onMerge func()
	// worktrees answers git worktree list --porcelain ("" = only the main
	// checkout on main); worktreesErr fails it.
	worktrees    string
	worktreesErr error
	// made are the branches a worktree was made for (branchWorktree);
	// makeErr fails the making.
	made    []string
	makeErr error
	// repos answers a folder's repository (its common git directory); "" =
	// one repository for every folder.
	repos map[string]string
	// repoErr fails that read; repoErrIn only for one folder.
	repoErr   error
	repoErrIn string
}

// repoDirCmd reads a folder's repository (sameRepo).
const repoDirCmd = "git rev-parse --path-format=absolute --git-common-dir"

// branchWorktree is TwinDeps.BranchWorktree: the worktree made for branch
// is /tmp/acme/.claude/worktrees/br-<branch>.
func (f *fakeGH) branchWorktree(_ context.Context, folder, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.makeErr != nil {
		return "", f.makeErr
	}
	f.made = append(f.made, branch)
	return folder + "/.claude/worktrees/br-" + strings.ReplaceAll(branch, "/", "-"), nil
}

func (f *fakeGH) madeFor() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.made...)
}

// prMsg is the approved head's commit message; createCall is the PR Watchman
// opens for task/export from it.
const (
	prMsg      = "Add export\n\nExports the board."
	createCall = "gh pr create --head task/export --base main --title=Add export --body=Exports the board."
)

func green() []rollupEntry {
	return []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "COMPLETED", Conclusion: "SUCCESS",
		DetailsURL: "https://ci.example.com/1", StartedAt: "2026-12-01T10:00:00Z"}}
}

func openPR(head string) *prRaw {
	return &prRaw{Number: 7, State: "OPEN", BaseRef: "main", HeadOID: head, Mergeable: "MERGEABLE",
		URL: "https://github.com/acme/app/pull/7", CreatedAt: "2026-12-01T09:00:00Z", Rollup: green()}
}

func (f *fakeGH) mergeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "gh pr merge") {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeGH) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// fetch is TwinDeps.Fetch: recorded as a git fetch.
func (f *fakeGH) fetch(ctx context.Context, dir, branch string) error {
	_, err := f.run(ctx, dir, "git", "fetch", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	return err
}

func (f *fakeGH) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	// A PR body travels in a file (`--body-file <path>`); the call is recorded
	// with the file's text as `--body=<text>`, so a test reads what was sent.
	for i, a := range args {
		if a == "--body-file" && i+1 < len(args) {
			b, err := os.ReadFile(args[i+1])
			if err != nil {
				return nil, err
			}
			args = append(append([]string{}, args[:i]...), "--body="+string(b))
			break
		}
	}
	f.mu.Lock()
	cmd := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, cmd)
	hook, mergeHook := f.onList, f.onMerge
	f.mu.Unlock()
	if strings.HasPrefix(cmd, "gh pr list") && hook != nil {
		hook()
	}
	if strings.HasPrefix(cmd, "gh pr merge") && mergeHook != nil {
		mergeHook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case cmd == repoDirCmd && f.repoErr != nil && (f.repoErrIn == "" || f.repoErrIn == dir):
		return nil, f.repoErr
	case cmd == repoDirCmd:
		if r := f.repos[dir]; r != "" {
			return []byte(r + "\n"), nil
		}
		return []byte("/tmp/acme/.git\n"), nil
	case strings.HasPrefix(cmd, "gh api repos/{owner}/{repo}/git/ref/heads/"):
		switch {
		case f.refErr != nil:
			return nil, f.refErr
		case f.noRemote:
			return nil, errors.New("gh: Not Found (HTTP 404)")
		case f.remote != "":
			return []byte(f.remote + "\n"), nil
		}
		return []byte(f.local + "\n"), nil
	case strings.HasPrefix(cmd, "gh api repos/{owner}/{repo}/git/commits/"):
		if f.commitMsg != "" {
			return []byte(f.commitMsg + "\n"), nil
		}
		return []byte(prMsg + "\n"), nil
	case strings.HasPrefix(cmd, "gh api repos/{owner}/{repo}"):
		return []byte(f.def + "\n"), nil
	case strings.HasPrefix(cmd, "gh pr list"):
		if f.listErr != nil {
			return nil, f.listErr
		}
		if f.pr == nil || (strings.Contains(cmd, "--state open") && f.pr.State != "OPEN") {
			return []byte("[]"), nil
		}
		b, err := json.Marshal([]prRaw{*f.pr})
		return b, err
	case strings.HasPrefix(cmd, "gh pr merge"):
		if f.mergeErr != nil {
			return nil, f.mergeErr
		}
		if f.listErrAfterMerge != nil {
			f.listErr = f.listErrAfterMerge
		}
		if f.mergeThenErr != nil {
			if f.movedTo != "" {
				f.pr.HeadOID = f.movedTo
			} else {
				f.pr.State = "MERGED"
			}
			return nil, f.mergeThenErr
		}
		if !f.queued {
			f.pr.State = "MERGED"
		}
		return nil, nil
	case strings.HasPrefix(cmd, "gh pr view") && strings.Contains(cmd, "mergeCommit"):
		return []byte("mc1\n"), nil
	case strings.HasPrefix(cmd, "gh pr view"):
		if f.listErr != nil {
			return nil, f.listErr
		}
		pr := f.pr
		if n, err := strconv.Atoi(args[2]); err == nil && f.byNumber[n] != nil {
			pr = f.byNumber[n]
		}
		if pr == nil {
			return nil, errors.New("no pull request found")
		}
		return json.Marshal(pr)
	case strings.HasPrefix(cmd, "gh pr create"):
		if f.createErr != nil {
			return nil, f.createErr
		}
		f.pr = openPR("h1")
		return []byte("https://github.com/acme/app/pull/7\n"), nil
	case strings.HasPrefix(cmd, "gh pr ready"):
		if f.readyErr != nil {
			return nil, f.readyErr
		}
		f.pr.IsDraft = false
		return nil, nil
	}
	return f.git(cmd)
}

// git answers a git command; the caller holds f.mu.
func (f *fakeGH) git(cmd string) ([]byte, error) {
	switch {
	case strings.HasPrefix(cmd, "git fetch"):
		return nil, f.fetchErr
	case cmd == "git worktree list --porcelain":
		switch {
		case f.worktreesErr != nil:
			return nil, f.worktreesErr
		case f.worktrees == "":
			return []byte("worktree /tmp/acme\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n"), nil
		}
		return []byte(f.worktrees), nil
	case strings.HasPrefix(cmd, "git merge-base --is-ancestor"):
		if f.inUmb {
			return nil, nil
		}
		return nil, exitCode(1)
	case strings.HasPrefix(cmd, "git config "): // no merge driver configured
		return nil, exitCode(1)
	case strings.Contains(cmd, " merge-tree --write-tree "):
		if f.merged == "" {
			return nil, exitCode(1)
		}
		return []byte(f.merged + "\n"), nil
	case strings.HasPrefix(cmd, "git rev-parse") && strings.HasSuffix(cmd, "^{tree}"):
		if f.tree == "" {
			return []byte("t1\n"), nil
		}
		return []byte(f.tree + "\n"), nil
	case strings.HasPrefix(cmd, "git rev-parse") && f.noLocal:
		return nil, exitCode(1)
	case strings.HasPrefix(cmd, "git rev-parse"):
		return []byte(f.local + "\n"), nil
	}
	return nil, fmt.Errorf("unexpected command %q", cmd)
}

// mergeEnv is a twinEnv whose session has an approved round on task/export
// at head h1, a merge item for it, and a green PR #7 into main.
type mergeEnv struct {
	*twinEnv
	gh     *fakeGH
	clock  time.Time
	clkMu  sync.Mutex
	round  int64
	itemID int64
}

func newMergeEnv(t *testing.T) *mergeEnv {
	t.Helper()
	e := &mergeEnv{twinEnv: newTwinEnv(t), gh: &fakeGH{def: "main", pr: openPR("h1"), local: "h1"},
		// The lease's deadline is a context deadline: the fake clock starts at
		// the real now (whole seconds, as stored) and only moves forward.
		clock: time.Now().UTC().Truncate(time.Second)}
	e.twin.d.Clock = e.now
	e.twin.d.Run, e.twin.d.Fetch, e.twin.d.BranchWorktree = e.gh.run, e.gh.fetch, e.gh.branchWorktree
	e.round = e.approvedRound(e.session, "h1")
	e.itemID = e.queueMerge(e.session, e.target, e.round, "task/export", "h1")
	return e
}

func (e *mergeEnv) now() time.Time {
	e.clkMu.Lock()
	defer e.clkMu.Unlock()
	return e.clock
}

func (e *mergeEnv) advance(d time.Duration) {
	e.clkMu.Lock()
	defer e.clkMu.Unlock()
	e.clock = e.clock.Add(d)
}

// approvedRound makes an approved (sent) review round of session at head.
func (e *mergeEnv) approvedRound(session int64, head string) int64 {
	e.t.Helper()
	id, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: session, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t1", HeadSHA: head})
	e.must(err)
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		ok, err := e.db.ApproveReviewRoundTx(tx, e.wb, id, false)
		if err == nil && !ok {
			err = errors.New("round not approved")
		}
		return err
	}))
	return id
}

func (e *mergeEnv) queueMerge(session, target, round int64, branch, head string) int64 {
	e.t.Helper()
	var id int64
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: e.wb, SessionID: session, TargetID: target,
			RefKind: "round", RefID: round, ApprovedHead: head, Question: branch, CreatedAt: e.now()})
		return err
	}))
	return id
}

// full reads the whole item.
func (e *mergeEnv) full(id int64) db.WatchmanItem {
	e.t.Helper()
	var refKind string
	var refID int64
	e.must(e.db.QueryRow(`SELECT ref_kind, ref_id FROM watchman_items WHERE id = ?`, id).Scan(&refKind, &refID))
	it, err := e.db.WatchmanItemByRef(refKind, refID, "merge")
	e.must(err)
	return *it
}

func (e *mergeEnv) wantNoMerge() {
	e.t.Helper()
	if c := e.gh.mergeCalls(); len(c) != 0 {
		e.t.Fatalf("gh pr merge called: %q", c)
	}
}

func (e *mergeEnv) wantQueued(id int64, after time.Duration) {
	e.t.Helper()
	it := e.full(id)
	if it.State != "queued" || it.Attempts != 0 || it.NotBefore == nil || !it.NotBefore.Equal(e.now().Add(after)) {
		e.t.Fatalf("item = %s attempts %d not_before %v, want queued, no attempt spent, until +%v (error %q)",
			it.State, it.Attempts, it.NotBefore, after, it.Error)
	}
}

func TestMerge_GreenCIMergesWithMatchHead(t *testing.T) {
	e := newMergeEnv(t)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Choice != "PR #7 into main" || it.Rationale != "mc1" {
		t.Fatalf("item = %+v, want PR #7 into main with its merge commit", it)
	}
	calls := e.gh.mergeCalls()
	if len(calls) != 1 || calls[0] != "gh pr merge 7 --merge --match-head-commit h1" {
		t.Fatalf("merge calls = %q", calls)
	}
}

func TestMerge_PendingCIDefersNoAttempt(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "IN_PROGRESS"}}
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	e.wantNoMerge()
}

func TestMerge_NoChecksParksAfter30m(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Rollup = nil
	for i := 0; i < 5; i++ {
		e.run()
		e.wantQueued(e.itemID, ciDefer)
		e.advance(ciDefer)
	}
	e.advance(ciDefer)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonNoCI {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantNoMerge()
}

func TestMerge_RedCIRequestsFix(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "lint", WorkflowName: "CI", Status: "COMPLETED", Conclusion: "FAILURE",
		DetailsURL: "https://ci.example.com/9", StartedAt: "2026-12-01T10:00:00Z"}}
	e.run()
	it := e.full(e.itemID)
	if it.State != "waiting_fix" || it.FixHead != "h1" || it.FixRequests != 1 || it.FixRequestedAt == nil ||
		!strings.Contains(it.FixReason, "lint (https://ci.example.com/9)") {
		t.Fatalf("item = %+v, want waiting for a fix naming the failed check", it)
	}
	lines := e.lines()
	if len(lines) != 1 || lines[0] != fixLine(it.FixReason, "task/export") {
		t.Fatalf("lines = %q", lines)
	}
	e.wantNoMerge()
}

func TestMerge_ConflictRequestsFix(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	e.run()
	it := e.full(e.itemID)
	if it.State != "waiting_fix" || it.FixReason != conflictLine("main") {
		t.Fatalf("item = %+v", it)
	}
	if l := e.lines(); len(l) != 1 || l[0] != "Watchman: The PR conflicts with main. Merge main into the branch, resolve, push, finish the session; Watchman reviews and merges again. Fix it on branch task/export, push, then finish_session." {
		t.Fatalf("lines = %q", l)
	}
	e.wantNoMerge()
}

func TestMerge_FixWaitSupersededOnNewHead(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	e.run()
	e.advance(mergeDefer - time.Second)
	if n := e.run(); n != 0 {
		t.Fatalf("leased %d items before the fix wait ended", n)
	}
	e.advance(time.Second)
	e.run() // the head has not moved: waits on
	if it := e.full(e.itemID); it.State != "waiting_fix" || it.Attempts != 0 || it.FixRequests != 1 {
		t.Fatalf("item = %+v, want still waiting, no attempt spent, one request", it)
	}
	e.gh.mu.Lock()
	e.gh.pr.HeadOID, e.gh.pr.Mergeable = "h2", "MERGEABLE"
	e.gh.mu.Unlock()
	e.advance(mergeDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	e.wantNoMerge()
}

func TestMerge_FixWaitParksAfter6h(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	e.run()
	e.advance(fixWaitMax)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != fixParkPrefix+conflictLine("main") {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantNoMerge()
}

func TestMerge_FixWaitOwnerMergedIsMerged(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	e.run()
	e.gh.mu.Lock()
	e.gh.pr.State = "MERGED"
	e.gh.mu.Unlock()
	e.advance(mergeDefer)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Rationale != mergedBySomeoneElse {
		t.Fatalf("rationale = %q", it.Rationale)
	}
	e.wantNoMerge()
}

// The third fix request on one item parks instead of asking again.
func TestMerge_ThirdFixRequestParks(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	_, err := e.db.Exec(`UPDATE watchman_items SET fix_requests = 3 WHERE id = ?`, e.itemID)
	e.must(err)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if !strings.HasPrefix(it.ParkReason, fixParkPrefix) || len(e.lines()) != 0 {
		t.Fatalf("park = %q, lines %q", it.ParkReason, e.lines())
	}
}

func TestMerge_HeadMovedSuperseded(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.HeadOID = "h2"
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	e.wantNoMerge()
}

func TestMerge_OwnerMergedFirstIsMergedNoCall(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.State = "MERGED"
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Rationale != mergedBySomeoneElse || it.Choice != "PR #7 into main" {
		t.Fatalf("item = %+v", it)
	}
	e.wantNoMerge()
}

func TestMerge_ClosedParks(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.State = "CLOSED"
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonPRClosed {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantNoMerge()
}

// The daemon died after gh merged the PR, before the item finished: its
// lease ran out, the next pass reads MERGED and merges nothing again.
func TestMerge_RestartAfterMergeFinishesMerged(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.State = "MERGED"
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ?, error = ? WHERE id = ?`,
		e.now().Add(-time.Minute).Format(time.RFC3339), mergeMark(7, e.now()), e.itemID)
	e.must(err)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Rationale != "mc1" || it.Choice != "PR #7 into main" {
		t.Fatalf("item = %+v, want Watchman's own merge with its merge commit", it)
	}
	e.wantNoMerge()
}

// The merge call marks the item before gh runs, so the next pass after a
// crash tells Watchman's merge from the owner's.
func TestMerge_MarksItemBeforeMergeCall(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.queued = true // stays OPEN: the item is put back with its mark
	e.run()
	if it := e.full(e.itemID); it.Error != mergeMark(7, e.now()) {
		t.Fatalf("error = %q, want the merge mark", it.Error)
	}
	// Still queued on the same head: no second merge call.
	e.advance(ciDefer)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	if c := e.gh.mergeCalls(); len(c) != 1 {
		t.Fatalf("merge calls = %q, want the one", c)
	}
	// GitHub's queue merges it: recorded as Watchman's merge.
	e.gh.mu.Lock()
	e.gh.pr.State = "MERGED"
	e.gh.mu.Unlock()
	e.advance(ciDefer)
	e.run()
	if it := e.item(e.itemID); it.Outcome != OutcomeMerged || it.Rationale != "mc1" {
		t.Fatalf("item = %+v", it)
	}
}

// A failure that is not gh's or git's never parks as "GitHub could not be
// reached": it parks with the neutral reason naming the error.
func TestMerge_InternalFailureParksNeutral(t *testing.T) {
	e := newMergeEnv(t)
	var id int64
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session,
			RefKind: "target", RefID: 9999, Question: "feature/x", CreatedAt: e.now()}) // no such target
		return err
	}))
	// Carries its approving round (a final item without one is never owed).
	_, err0 := e.db.Exec(`UPDATE watchman_items SET round_id = ? WHERE id = ?`, e.round, id)
	e.must(err0)
	_, err := e.db.Exec(`DELETE FROM watchman_items WHERE id = ?`, e.itemID)
	e.must(err)
	for i := 0; i < MaxAttempts; i++ {
		e.run()
		e.advance(mergeRetry)
	}
	it := e.item(id)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason == reasonGitHubDown || !strings.HasPrefix(it.ParkReason, "Watchman could not decide this") {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
}

// --- an Approve of a branch with no PR yet (controller ruling) -------------

// noPRReview is a review env whose branch has no PR: PRBase reads no base
// (no error), gh and git are the fake, and the clock is the merge tests'.
func noPRReview(t *testing.T) (*reviewEnv, *fakeGH, func(time.Duration)) {
	e := newReviewEnv(t)
	e.base = ""
	gh := &fakeGH{def: "main", local: "h1"}
	e.twin.d.Run, e.twin.d.Fetch = gh.run, gh.fetch
	var mu sync.Mutex
	now := time.Now().UTC().Truncate(time.Second)
	e.twin.d.Clock = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return e, gh, func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
}

func (e *reviewEnv) mergeItem(itemID int64) *db.WatchmanItem {
	e.t.Helper()
	m, err := e.db.WatchmanItemByRef("round", e.roundOf(itemID), "merge")
	e.must(err)
	if m == nil {
		e.t.Fatal("no merge item queued by the Approve")
	}
	return m
}

func TestReviewApprove_NoPRUnderUmbrellaChecksTheUmbrella(t *testing.T) {
	e, gh, _ := noPRReview(t)
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, branch)
		VALUES ('The umbrella', 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?, 'feature/x')`, e.wb)
	e.must(err)
	root, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE targets SET parent_id = ?, status = 'in_progress' WHERE id = ?`, root, e.target)
	e.must(err)
	gh.inUmb = true
	itemID := e.queueReview()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
	m := e.mergeItem(itemID)
	e.run()
	got := e.item(m.ID)
	wantOutcome(t, got, OutcomeMerged)
	if got.Choice != "task/export into feature/x" || gh.called("git merge-base --is-ancestor h1 origin/feature/x") != 1 ||
		gh.called("gh pr create") != 0 || len(gh.mergeCalls()) != 0 {
		t.Fatalf("item %+v, calls %q", got, gh.calls)
	}
}

func TestReviewApprove_NoPRNoUmbrellaOpensPR(t *testing.T) {
	e, gh, advance := noPRReview(t)
	itemID := e.queueReview()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
	m := e.mergeItem(itemID)
	for i := 0; i < 3; i++ {
		e.run()
		if gh.called("gh pr create") != 0 {
			t.Fatalf("opened the PR on pass %d", i)
		}
		advance(mergeDefer)
	}
	e.run()
	if gh.called(createCall) != 1 {
		t.Fatalf("calls = %q", gh.calls)
	}
	advance(ciDefer)
	e.run()
	wantOutcome(t, e.item(m.ID), OutcomeMerged)
}

func TestMerge_GhFailureParksAfterThreeAttempts(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.listErr = errors.New("could not resolve host")
	for i := 1; i < MaxAttempts; i++ {
		e.run()
		it := e.full(e.itemID)
		if it.State != "queued" || it.Attempts != i || it.NotBefore == nil || !it.NotBefore.Equal(e.now().Add(mergeRetry)) {
			t.Fatalf("attempt %d: item = %s attempts %d not_before %v", i, it.State, it.Attempts, it.NotBefore)
		}
		e.advance(mergeRetry)
	}
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonGitHubDown {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantNoMerge()
}

func TestMerge_MergeRefusedParksWithGitHubMessage(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.mergeErr = errors.New("Pull request is not mergeable: the base branch policy prohibits the merge.\nmore")
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if !strings.HasPrefix(it.ParkReason, mergeRefusedPrefix) || !strings.Contains(it.ParkReason, "base branch policy") ||
		strings.Contains(it.ParkReason, "more") {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
}

// A merge GitHub only queued (the PR still OPEN) is not recorded merged and
// closes no leaf; the item looks again later without spending an attempt.
func TestMerge_MergeQueuedDefersLeavesOpen(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.queued = true
	_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, e.target)
	e.must(err)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	if s := e.targetStatus(e.target); s != "in_progress" {
		t.Fatalf("leaf = %s, want untouched", s)
	}
}

func TestMerge_TwoSessionsOneBranchMergesOnce(t *testing.T) {
	e := newMergeEnv(t)
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'Second', '/tmp/acme', 'uuid2', ?, 'waiting', ?)`, e.wb, e.target, db.AgentStateStamp(time.Now()))
	e.must(err)
	second, _ := res.LastInsertId()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: second, ArmedAt: time.Now(), ArmedBy: "cli"}))
	other := e.queueMerge(second, e.target, e.approvedRound(second, "h1"), "task/export", "h1")
	if n := e.run(); n != 2 {
		t.Fatalf("leased %d, want both merge items", n)
	}
	if c := e.gh.mergeCalls(); len(c) != 1 {
		t.Fatalf("merge calls = %q, want one", c)
	}
	a, b := e.item(e.itemID), e.item(other)
	wantOutcome(t, a, OutcomeMerged)
	wantOutcome(t, b, OutcomeMerged)
	if (a.Rationale == mergedBySomeoneElse) == (b.Rationale == mergedBySomeoneElse) {
		t.Fatalf("rationales %q / %q, want one merge and one found merged", a.Rationale, b.Rationale)
	}
}

// secondSessionMerge queues an approved merge item of a second armed session
// on the same target and branch (task/export at h1).
func (e *mergeEnv) secondSessionMerge() int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'Second', '/tmp/acme', 'uuid2', ?, 'waiting', ?)`, e.wb, e.target, db.AgentStateStamp(time.Now()))
	e.must(err)
	second, _ := res.LastInsertId()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: second, ArmedAt: time.Now(), ArmedBy: "cli"}))
	return e.queueMerge(second, e.target, e.approvedRound(second, "h1"), "task/export", "h1")
}

// A marked item whose PR was retargeted and merged into another base parks
// "merged into"; a second item on the branch takes that call as settled:
// it neither records the first as merged nor calls a merge, and parks on the
// same merged PR itself.
func TestMerge_MarkedMergedIntoAnotherBaseStaysParked(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.State, e.gh.pr.BaseRef = "MERGED", "release"
	_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), e.itemID)
	e.must(err)
	e.run()
	first := e.item(e.itemID)
	wantOutcome(t, first, OutcomeParked)
	if !strings.HasPrefix(first.ParkReason, "the PR merged into ") || first.ParkReason != mergedElsewhereReason("release", "main") {
		t.Fatalf("park reason = %q", first.ParkReason)
	}
	other := e.secondSessionMerge()
	e.run()
	e.wantNoMerge()
	again := e.item(e.itemID)
	wantOutcome(t, again, OutcomeParked)
	if again.ParkReason != first.ParkReason || !isMergeMark(e.full(e.itemID).Error) {
		t.Fatalf("first item = %+v, want its merged-elsewhere park and mark kept", again)
	}
	o := e.item(other)
	wantOutcome(t, o, OutcomeParked)
	if o.ParkReason != mergedElsewhereReason("release", "main") {
		t.Fatalf("second item park reason = %q", o.ParkReason)
	}
}

// D5: a PR retargeted away from main after Watchman's merge call and then
// pointed back is never merged by Watchman again: the later approved item on
// it parks for the owner to merge by hand.
func TestMerge_RetargetedBackToMainNeverMergedAgain(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.BaseRef = "release"
	_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), e.itemID)
	e.must(err)
	e.run()
	first := e.item(e.itemID)
	wantOutcome(t, first, OutcomeParked)
	if first.ParkReason != wrongBaseReason("release", "main") {
		t.Fatalf("park reason = %q", first.ParkReason)
	}
	e.gh.mu.Lock()
	e.gh.pr.BaseRef = "main" // the owner points #7 back at main
	e.gh.mu.Unlock()
	other := e.secondSessionMerge()
	for range 3 {
		e.run()
		e.advance(ciDefer)
	}
	e.wantNoMerge()
	o := e.item(other)
	wantOutcome(t, o, OutcomeParked)
	if o.ParkReason != reasonEarlierMergeCall {
		t.Fatalf("second item park reason = %q, want %q", o.ParkReason, reasonEarlierMergeCall)
	}
	if again := e.item(e.itemID); again.ParkReason != first.ParkReason {
		t.Fatalf("first item = %+v, want its park kept", again)
	}
}

// D5, the close branch of releasedCallOn: an earlier item's merge call on
// #7 was released when #7 was closed; reopened, green and approved again, #7
// is still never merged by Watchman — the item parks with the closed-PR
// reason.
func TestMerge_ReopenedAfterReleasedCallParksClosed(t *testing.T) {
	e := newMergeEnv(t)
	prev, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "merge",
		RefKind: "round", RefID: e.round + 1000, Question: "task/export"}, e.now())
	e.must(err)
	if !ok {
		t.Fatal("earlier item not queued")
	}
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, error = ?, approved_head = 'h1' WHERE id = ?`,
		reasonPRClosed, mergeMark(7, e.now()), prev)
	e.must(err)
	for range 3 {
		e.run()
		e.advance(ciDefer)
	}
	e.wantNoMerge()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonPRClosed {
		t.Fatalf("park reason = %q, want %q", it.ParkReason, reasonPRClosed)
	}
}

// A PR whose earlier merge call was released on a retarget, pointed back at
// main, parks before any work that could never end in a merge: no fix
// request on red CI (no line typed, no fix session) and no draft readied.
func TestMerge_ReleasedCallParksBeforeFixRequest(t *testing.T) {
	for name, set := range map[string]func(e *mergeEnv){
		"red CI": func(e *mergeEnv) {
			e.gh.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "COMPLETED",
				Conclusion: "FAILURE", StartedAt: "2026-12-01T10:00:00Z"}}
		},
		"conflicting": func(e *mergeEnv) { e.gh.pr.Mergeable = "CONFLICTING" },
		"draft":       func(e *mergeEnv) { e.gh.pr.IsDraft = true },
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			_, _, other := e.umbrellaSession()
			_, prev := e.peerCall(other, "done", true) // marked on #7, other leaf done: the umbrella's final case
			_, err := e.db.Exec(`UPDATE watchman_items SET park_reason = ? WHERE id = ?`, wrongBaseReason("release", "main"), prev)
			e.must(err)
			set(e) // gh.pr is #7 OPEN into main again
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != reasonEarlierMergeCall {
				t.Fatalf("park reason = %q, want %q", it.ParkReason, reasonEarlierMergeCall)
			}
			var starts int
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&starts))
			if l := e.lines(); len(l) != 0 || starts != 0 {
				t.Fatalf("lines %q, %d fix starts, want none", l, starts)
			}
			if e.gh.called("gh pr ready") != 0 {
				t.Fatal("readied a PR that can never merge")
			}
			e.wantNoMerge()
		})
	}
}

// umbrella makes the session's target a leaf under a root target on branch
// feature/x, and returns the root.
func (e *mergeEnv) umbrella() int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, branch)
		VALUES ('The umbrella', 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?, 'feature/x')`, e.wb)
	e.must(err)
	root, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE targets SET parent_id = ?, status = 'in_progress' WHERE id = ?`, root, e.target)
	e.must(err)
	return root
}

func (e *mergeEnv) targetStatus(id int64) string {
	e.t.Helper()
	var s string
	e.must(e.db.QueryRow(`SELECT status FROM targets WHERE id = ?`, id).Scan(&s))
	return s
}

func (e *mergeEnv) targetColumn(id int64) string {
	e.t.Helper()
	var title sql.NullString
	e.must(e.db.QueryRow(`SELECT c.title FROM targets t LEFT JOIN workbench_board_columns c ON c.id = t.board_column_id WHERE t.id = ?`, id).Scan(&title))
	return title.String
}

func (e *mergeEnv) board() {
	e.t.Helper()
	_, err := e.db.ReplaceBoardColumns(e.wb, db.BoardColumns{Columns: []db.BoardColumn{
		{Status: "todo", Title: "Backlog"}, {Status: "in_progress", Title: "Code"}, {Status: "in_review", Title: "Review"},
		{Status: "done", Title: "Complete"}, {Status: "done", Title: "Done"},
	}})
	e.must(err)
}

func TestMerge_TaskBranchMergedIntoUmbrellaIsDone(t *testing.T) {
	e := newMergeEnv(t)
	e.board()
	e.umbrella()
	e.gh.inUmb = true
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Choice != "task/export into feature/x" {
		t.Fatalf("choice = %q", it.Choice)
	}
	if e.gh.called("gh pr") != 0 {
		t.Fatalf("gh pr called for a task branch under an umbrella: %q", e.gh.calls)
	}
	if s, c := e.targetStatus(e.target), e.targetColumn(e.target); s != "done" || c != columnComplete {
		t.Fatalf("leaf = %s/%s, want done/Complete", s, c)
	}
}

// An umbrella in another repository is no place for a leaf's branch: the leaf
// is merged by its own pull request, and the nearest umbrella of its own
// repository counts when there is one. A repository that cannot be read
// merges nothing.
func TestMerge_UmbrellaOfAnotherRepository(t *testing.T) {
	setup := func(t *testing.T) (*mergeEnv, int64) {
		e := newMergeEnv(t)
		root := e.umbrella()
		_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, e.addFolder("/tmp/other"), root)
		e.must(err)
		e.gh.repos = map[string]string{"/tmp/other": "/tmp/other/.git"}
		e.gh.inUmb = true // the check of a wrong umbrella would pass
		return e, root
	}
	t.Run("its own pull request", func(t *testing.T) {
		e, _ := setup(t)
		e.run()
		require.Len(t, e.gh.mergeCalls(), 1)
		require.NotContains(t, e.item(e.itemID).Choice, "feature/x")
	})
	t.Run("a farther umbrella of its repository", func(t *testing.T) {
		e, root := setup(t)
		top := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "top")
		_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/top' WHERE id = ?`, top)
		e.must(err)
		_, err = e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, top, root)
		e.must(err)
		e.run()
		require.Equal(t, "task/export into feature/top", e.item(e.itemID).Choice)
	})
	// The agent worked in a checkout of another repository than the workbench
	// folder the merge was queued for, which is the umbrella's.
	t.Run("the round is of another repository", func(t *testing.T) {
		e := newMergeEnv(t)
		e.umbrella()
		_, err := e.db.Exec(`UPDATE review_rounds SET folder_root = '/tmp/other'`)
		e.must(err)
		e.gh.repos = map[string]string{"/tmp/other": "/tmp/other/.git"}
		e.gh.inUmb = true
		e.run()
		require.NotContains(t, e.item(e.itemID).Choice, "feature/x")
		require.Len(t, e.gh.mergeCalls(), 1)
	})
	t.Run("its folder cannot be read", func(t *testing.T) {
		e, _ := setup(t)
		e.gh.repoErr = errors.New("not a git repository")
		e.run()
		e.wantNoMerge()
		require.NotEqual(t, OutcomeMerged, e.item(e.itemID).Outcome)
	})
}

func TestMerge_TaskBranchNotInUmbrellaFixRequest(t *testing.T) {
	e := newMergeEnv(t)
	e.umbrella()
	for i := 0; i < 3; i++ {
		e.run()
		e.wantQueued(e.itemID, mergeDefer)
		e.advance(mergeDefer)
	}
	e.run()
	it := e.full(e.itemID)
	if it.State != "waiting_fix" || it.FixReason != notInUmbrellaLine("feature/x") || it.FixHead != "h1" {
		t.Fatalf("item = %+v", it)
	}
	if l := e.lines(); len(l) != 1 || !strings.HasPrefix(l[0], "Watchman: The approved branch is not merged into feature/x yet.") {
		t.Fatalf("lines = %q", l)
	}
	// The agent merges it: the next look records the merge.
	e.gh.mu.Lock()
	e.gh.inUmb = true
	e.gh.mu.Unlock()
	e.advance(mergeDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	e.wantNoMerge()
}

// umbrellaSession puts the session on the umbrella itself: bound to the root
// on feature/x, with leaf children.
func (e *mergeEnv) umbrellaSession() (root, mine, other int64) {
	e.t.Helper()
	root = e.target
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, root)
	e.must(err)
	mine = db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: root, Valid: true}, "mine")
	other = db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: root, Valid: true}, "other")
	_, err = e.db.Exec(`UPDATE targets SET status = 'in_progress', branch = 'feature/x' WHERE id = ?`, mine)
	e.must(err)
	_, err = e.db.Exec(`UPDATE watchman_items SET question = 'feature/x' WHERE id = ?`, e.itemID)
	e.must(err)
	return root, mine, other
}

func TestMerge_UmbrellaWaitsForLastLeaf(t *testing.T) {
	e := newMergeEnv(t)
	e.board()
	_, mine, other := e.umbrellaSession() // other is todo
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeDeferredToEnd)
	if e.gh.called("gh pr") != 0 {
		t.Fatalf("gh pr called while a leaf is open: %q", e.gh.calls)
	}
	if s, c := e.targetStatus(mine), e.targetColumn(mine); s != "done" || c != columnComplete {
		t.Fatalf("session leaf = %s/%s, want done/Complete", s, c)
	}
	if s := e.targetStatus(other); s != "todo" {
		t.Fatalf("other leaf = %s, want todo", s)
	}
}

func TestMerge_UmbrellaFinalOpensAndReadiesPR(t *testing.T) {
	e := newMergeEnv(t)
	_, _, other := e.umbrellaSession()
	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
	e.must(err)
	e.gh.pr.IsDraft = true
	e.run()
	// Readied, then CI is read on a fresh pass before any merge.
	e.wantQueued(e.itemID, ciDefer)
	e.wantNoMerge()
	e.advance(ciDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	if e.gh.called("gh pr ready 7") != 1 || len(e.gh.mergeCalls()) != 1 {
		t.Fatalf("calls = %q", e.gh.calls)
	}
}

func TestMerge_DraftDefersOutsideUmbrella(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.IsDraft = true
	e.run()
	e.wantQueued(e.itemID, mergeDefer)
	if e.gh.called("gh pr ready") != 0 {
		t.Fatal("readied a PR that is not the umbrella's")
	}
	e.wantNoMerge()
}

func TestMerge_NoUmbrellaCreatesPRAfterDeferrals(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr = nil
	for i := 0; i < 3; i++ {
		e.run()
		e.wantQueued(e.itemID, mergeDefer)
		e.advance(mergeDefer)
	}
	if e.gh.called("gh pr create") != 0 {
		t.Fatal("opened the PR before the agent's time ran out")
	}
	e.run()
	if e.gh.called(createCall) != 1 {
		t.Fatalf("calls = %q", e.gh.calls)
	}
	e.wantQueued(e.itemID, ciDefer)
	e.advance(ciDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
}

func TestMerge_CreateOrReadyFailsThreeTimesParks(t *testing.T) {
	for name, set := range map[string]func(e *mergeEnv){
		"create": func(e *mergeEnv) {
			e.gh.pr, e.gh.createErr = nil, errors.New("gh: HTTP 422")
			e.advance(mergeGrace) // past the agent's time to open it
		},
		"ready": func(e *mergeEnv) {
			_, _, other := e.umbrellaSession()
			_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
			e.must(err)
			e.gh.pr.IsDraft, e.gh.readyErr = true, errors.New("gh: HTTP 500")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			set(e)
			for i := 1; i < MaxAttempts; i++ {
				e.run()
				if it := e.full(e.itemID); it.State != "queued" || it.Attempts != i {
					t.Fatalf("attempt %d: item %s attempts %d", i, it.State, it.Attempts)
				}
				e.advance(mergeRetry)
			}
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != reasonPROpenFailed {
				t.Fatalf("park reason = %q", it.ParkReason)
			}
			e.wantNoMerge()
		})
	}
}

func TestMerge_LeavesClosedAfterMerge(t *testing.T) {
	t.Run("main", func(t *testing.T) {
		e := newMergeEnv(t)
		e.board()
		_, err := e.db.Exec(`UPDATE targets SET status = 'in_review', branch = 'task/export' WHERE id = ?`, e.target)
		e.must(err)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
		if s, c := e.targetStatus(e.target), e.targetColumn(e.target); s != "done" || c != columnDone {
			t.Fatalf("leaf = %s/%s, want done/Done", s, c)
		}
	})
	t.Run("umbrella final moves Complete to Done", func(t *testing.T) {
		e := newMergeEnv(t)
		e.board()
		_, mine, other := e.umbrellaSession()
		cols, err := e.db.GetBoardColumns(e.wb)
		e.must(err)
		var complete int64
		for _, c := range cols.Columns {
			if c.Title == columnComplete {
				complete = c.ID
			}
		}
		_, err = e.db.Exec(`UPDATE targets SET status = 'done', board_column_id = ? WHERE id = ?`, complete, other)
		e.must(err)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
		for _, id := range []int64{mine, other} {
			if s, c := e.targetStatus(id), e.targetColumn(id); s != "done" || c != columnDone {
				t.Fatalf("leaf %d = %s/%s, want done/Done", id, s, c)
			}
		}
	})
	t.Run("a leaf the owner moved meanwhile is untouched", func(t *testing.T) {
		e := newMergeEnv(t)
		e.board()
		_, err := e.db.Exec(`UPDATE targets SET status = 'todo' WHERE id = ?`, e.target)
		e.must(err)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
		if s := e.targetStatus(e.target); s != "todo" {
			t.Fatalf("leaf = %s, want todo", s)
		}
	})
	t.Run("no board columns", func(t *testing.T) {
		e := newMergeEnv(t)
		_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, e.target)
		e.must(err)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
		if s := e.targetStatus(e.target); s != "done" {
			t.Fatalf("leaf = %s, want done", s)
		}
	})
}

// Merges make no model call: deciding asks do not hold them back, and
// deciding merges do not hold an ask back.
func TestMerge_DoesNotCountAgainstMaxDeciding(t *testing.T) {
	e := newMergeEnv(t)
	for i := 0; i < MaxDeciding; i++ {
		_, itemID := e.question(fmt.Sprintf("Which store %d?", i))
		_, err := e.db.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ? WHERE id = ?`,
			e.now().Add(LeaseFor).Format(time.RFC3339), itemID)
		e.must(err)
	}
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)

	// Two merges deciding: an ask still leases.
	for i := 0; i < MaxDeciding; i++ {
		_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, attempts, lease_until, created_at)
			VALUES (?, ?, ?, 'merge', 'target', ?, 'deciding', 1, ?, ?)`, e.wb, e.session, e.target, 1000+i,
			e.now().Add(LeaseFor).Format(time.RFC3339), e.now().Format(time.RFC3339))
		e.must(err)
	}
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', lease_until = NULL WHERE kind = 'ask'`)
	e.must(err)
	_, ask := e.question("Which cache?")
	e.run()
	wantOutcome(t, e.item(ask), OutcomeAnswered)
}

// A merge runs after its session ended: the session's arming row is kept
// while the merge item is open, and the item is leased through it.
func TestMerge_FinishedSessionStillMerges(t *testing.T) {
	e := newMergeEnv(t)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), e.session)
	e.must(err)
	if _, err := e.db.PruneWatchmanArming(); err != nil {
		t.Fatal(err)
	}
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
}

// Taken back between the lease and the merge: the arming is read again
// right before gh pr merge and nothing merges.
func TestMerge_DisarmBeforeMergeSupersedes(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.onList = func() { e.disarm() }
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	e.wantNoMerge()
}

func TestBranchCase(t *testing.T) {
	for _, c := range []struct {
		branch, umbrella, def string
		want                  mergeCase
	}{
		{"task/a", "", "main", caseNoUmbrella},
		{"task/a", "main", "main", caseNoUmbrella},
		{"feature/x", "feature/x", "main", caseUmbrella},
		{"task/a", "feature/x", "main", caseTaskUnderUmbrella},
	} {
		if got := branchCase(c.branch, c.umbrella, c.def); got != c.want {
			t.Errorf("branchCase(%q, %q, %q) = %d, want %d", c.branch, c.umbrella, c.def, got, c.want)
		}
	}
}

// --- the Approve queues the merge ------------------------------------------

func TestReviewApprove_QueuesMergeInSameTx(t *testing.T) {
	t.Run("approved", func(t *testing.T) {
		e := newReviewEnv(t)
		itemID := e.queueReview()
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		round := e.roundOf(itemID)
		m, err := e.db.WatchmanItemByRef("round", round, "merge")
		e.must(err)
		if m == nil || m.State != "queued" || m.ApprovedHead != "h1" || m.Question != "task/export" ||
			m.SessionID != e.session || m.TargetID != e.target || m.WorkbenchID != e.wb {
			t.Fatalf("merge item = %+v", m)
		}
	})
	t.Run("the approve's transaction rolls back", func(t *testing.T) {
		e := newReviewEnv(t)
		itemID := e.queueReview()
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			// The lease is taken over meanwhile: finishTx fails inside the
			// approve's transaction.
			_, err := e.db.Exec(`UPDATE watchman_items SET lease_until = '2000-01-01T00:00:00Z' WHERE id = ?`, itemID)
			e.must(err)
			return reviewDecision(ReviewApprove), nil
		}
		e.run()
		var n int
		e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge'`).Scan(&n))
		if n != 0 {
			t.Fatalf("%d merge items queued by a rolled-back approve", n)
		}
		for _, r := range e.rounds() {
			if r.Outcome == db.ReviewOutcomeApproved {
				t.Fatalf("round %d approved by a rolled-back approve", r.ID)
			}
		}
	})
}

func TestTwin_ReviewCodeMainBaseApproves(t *testing.T) {
	e := newReviewEnv(t)
	e.base = "main"
	itemID := e.queueReview()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
	m, err := e.db.WatchmanItemByRef("round", e.roundOf(itemID), "merge")
	e.must(err)
	if m == nil || m.ApprovedHead != "h1" {
		t.Fatalf("merge item = %+v, want one at h1", m)
	}
}

func TestTwin_ReviewCodeNoHeadParks(t *testing.T) {
	e := newReviewEnv(t)
	e.place.Round.HeadSHA = ""
	itemID := e.queueReview()
	e.run()
	e.wantParkedReview(itemID, reasonNoHead)
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge'`).Scan(&n))
	if n != 0 {
		t.Fatalf("%d merge items queued by a parked review", n)
	}
}

// --- guard -----------------------------------------------------------------

// WATCHMAN-01 (autofinish amendment): Watchman's merge step merges a PR of
// an armed session only after its own Approve, green CI by job conclusion
// and an unmoved head; never otherwise.
func TestWATCHMAN01_MergeOnlyThroughGate(t *testing.T) {
	red := []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "COMPLETED", Conclusion: "FAILURE", StartedAt: "2026-12-01T10:00:00Z"}}
	pending := []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "QUEUED"}}
	for name, set := range map[string]func(e *mergeEnv){
		"no Approve round": func(e *mergeEnv) {
			_, err := e.db.Exec(`UPDATE review_rounds SET outcome = 'changes' WHERE id = ?`, e.round)
			e.must(err)
		},
		"a newer round": func(e *mergeEnv) { e.approvedRound(e.session, "h1") },
		"red CI":        func(e *mergeEnv) { e.gh.pr.Rollup = red },
		"pending CI":    func(e *mergeEnv) { e.gh.pr.Rollup = pending },
		"no CI":         func(e *mergeEnv) { e.gh.pr.Rollup = nil; e.advance(mergeGrace) },
		"moved head":    func(e *mergeEnv) { e.gh.pr.HeadOID = "h2" },
		"unarmed":       func(e *mergeEnv) { e.disarm() },
		"draft":         func(e *mergeEnv) { e.gh.pr.IsDraft = true },
		"conflicting":   func(e *mergeEnv) { e.gh.pr.Mergeable = "CONFLICTING" },
		"retargeted back after an earlier merge call": func(e *mergeEnv) {
			// An earlier item's merge call on #7 was released when #7 was
			// retargeted away from main; #7 now targets main again.
			prev, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "merge",
				RefKind: "round", RefID: e.round + 1000, Question: "task/export"}, e.now())
			e.must(err)
			if !ok {
				e.t.Fatal("earlier item not queued")
			}
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, error = ?, approved_head = 'h1' WHERE id = ?`,
				wrongBaseReason("release", "main"), mergeMark(7, e.now()), prev)
			e.must(err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			set(e)
			for i := 0; i < 4; i++ {
				e.run()
				e.advance(mergeDefer)
			}
			e.wantNoMerge()
			if got := e.item(e.itemID); got.Outcome == OutcomeMerged {
				t.Fatalf("item finished merged: %+v", got)
			}
		})
	}
	t.Run("uncommitted changes in the reviewed tree", func(t *testing.T) {
		e := newReviewEnv(t)
		gh := &fakeGH{def: "main", pr: openPR("h1"), local: "h1", tree: "t-committed"}
		e.twin.d.Run, e.twin.d.Fetch = gh.run, gh.fetch
		itemID := e.queueReview()
		e.run()
		e.wantParkedReview(itemID, reasonUncommitted)
		e.run()
		var n int
		e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge'`).Scan(&n))
		if n != 0 || len(gh.mergeCalls()) != 0 {
			t.Fatalf("%d merge items, merge calls %q", n, gh.mergeCalls())
		}
	})
}

func (e *mergeEnv) lines() []string {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	var out []string
	for _, l := range e.port.lines {
		out = append(out, l.Text)
	}
	return out
}

// --- fix round 1 --------------------------------------------------------

// An older PR of a reused branch, merged or closed at another head, is not
// this item's: it is treated as no PR (wait, then open one).
func TestMerge_HistoricalPRIsNotThisItems(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		t.Run(state, func(t *testing.T) {
			e := newMergeEnv(t)
			e.board()
			_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, e.target)
			e.must(err)
			e.gh.pr.State, e.gh.pr.HeadOID = state, "h0"
			e.gh.pr.MergedAt, e.gh.pr.ClosedAt = "2020-01-01T00:00:00Z", "2020-01-01T00:00:00Z" // long before the Approve
			e.run()
			e.wantQueued(e.itemID, mergeDefer)
			if s := e.targetStatus(e.target); s != "in_progress" {
				t.Fatalf("leaf = %s, want untouched", s)
			}
			e.wantNoMerge()
		})
	}
}

// The umbrella goes into main only when no other leaf of the target is
// left: one in review in another lane, a blocked one, or one waiting on an
// ask each hold it.
func TestMerge_UmbrellaWaitsForEveryLeaf(t *testing.T) {
	for name, set := range map[string]func(e *mergeEnv, other int64){
		"in review": func(e *mergeEnv, other int64) {
			_, err := e.db.Exec(`UPDATE targets SET status = 'in_review', branch = 'task/other' WHERE id = ?`, other)
			e.must(err)
		},
		"blocked": func(e *mergeEnv, other int64) {
			_, err := e.db.Exec(`UPDATE targets SET status = 'blocked' WHERE id = ?`, other)
			e.must(err)
		},
		"todo with an open ask": func(e *mergeEnv, other int64) {
			e.must(e.db.WithTx(func(tx *sql.Tx) error {
				_, _, err := e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb, TargetID: sql.NullInt64{Int64: other, Valid: true},
					Kind: "question", Title: "Which?", Payload: oneQuestion})
				return err
			}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			_, _, other := e.umbrellaSession()
			set(e, other)
			e.run()
			wantOutcome(t, e.item(e.itemID), OutcomeDeferredToEnd)
			if e.gh.called("gh pr") != 0 {
				t.Fatalf("gh pr called: %q", e.gh.calls)
			}
		})
	}
}

// Three fixes asked across three Approves of one branch (request → push →
// superseded → new review → new item): the fourth parks.
func TestMerge_FixCapAcrossItems(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	item := e.itemID
	for i := 1; i <= maxFixRequests; i++ {
		e.run()
		if it := e.full(item); it.State != "waiting_fix" {
			t.Fatalf("cycle %d: item = %s, want a fix request", i, it.State)
		}
		head := fmt.Sprintf("h%d", i+1)
		e.gh.mu.Lock()
		e.gh.pr.HeadOID = head // the agent pushes a fix that still conflicts
		e.gh.mu.Unlock()
		e.advance(mergeDefer)
		e.run()
		wantOutcome(t, e.item(item), OutcomeSuperseded)
		e.round = e.approvedRound(e.session, head) // the new review approves it
		item = e.queueMerge(e.session, e.target, e.round, "task/export", head)
	}
	e.run()
	it := e.item(item)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != fixParkPrefix+conflictLine("main") || len(e.lines()) != maxFixRequests {
		t.Fatalf("park = %q, %d lines", it.ParkReason, len(e.lines()))
	}
}

func TestMerge_RetargetedPRParks(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.BaseRef = "feature/y"
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != "the PR targets feature/y, not main" {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantNoMerge()
}

// A moved head is checked before anything else: a draft is neither readied
// nor waited on.
func TestMerge_DraftWithMovedHeadSuperseded(t *testing.T) {
	for _, umbrella := range []bool{false, true} {
		e := newMergeEnv(t)
		if umbrella {
			_, _, other := e.umbrellaSession()
			_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
			e.must(err)
		}
		e.gh.pr.IsDraft, e.gh.pr.HeadOID = true, "h2"
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
		if e.gh.called("gh pr ready") != 0 {
			t.Fatalf("umbrella=%v: readied a PR whose head moved", umbrella)
		}
	}
}

// Commits after the Approve on a task branch: a new review, never a request
// to merge unreviewed commits into the umbrella.
func TestMerge_TaskBranchNewerTipSupersedes(t *testing.T) {
	e := newMergeEnv(t)
	e.umbrella()
	e.gh.local = "h2"
	e.advance(mergeGrace)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	if l := e.lines(); len(l) != 0 {
		t.Fatalf("lines = %q", l)
	}
}

// The leaves cannot be read after the merge: nothing is written, the item
// is tried again and the next pass writes the outcome and the moves together.
func TestMerge_LeafReadErrorRetriesWithMoves(t *testing.T) {
	e := newMergeEnv(t)
	_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, e.target)
	e.must(err)
	_, err = e.db.Exec(`ALTER TABLE workbench_board_columns RENAME TO wbc_gone`)
	e.must(err)
	e.run()
	if it := e.full(e.itemID); it.State != "queued" || it.Attempts != 1 {
		t.Fatalf("item = %s attempts %d, want queued for another try", it.State, it.Attempts)
	}
	if s := e.targetStatus(e.target); s != "in_progress" {
		t.Fatalf("leaf = %s", s)
	}
	_, err = e.db.Exec(`ALTER TABLE wbc_gone RENAME TO workbench_board_columns`)
	e.must(err)
	e.advance(mergeRetry)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Rationale != "mc1" || e.targetStatus(e.target) != "done" || len(e.gh.mergeCalls()) != 1 {
		t.Fatalf("item %+v, leaf %s, merges %q", it, e.targetStatus(e.target), e.gh.mergeCalls())
	}
}

// gh pr merge exits non-zero: the PR is read again before parking.
func TestMerge_MergeErrorReadsThePRAgain(t *testing.T) {
	t.Run("merged after all", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.mergeThenErr = errors.New("timeout")
		e.run()
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeMerged)
		if it.Rationale != "mc1" {
			t.Fatalf("rationale = %q", it.Rationale)
		}
	})
	t.Run("head moved", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.mergeThenErr, e.gh.movedTo = errors.New("head branch was modified"), "h2"
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	})
}

func TestMerge_LongWaitsAreCapped(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(e *mergeEnv)
		reason string
	}{
		"pending CI": {func(e *mergeEnv) {
			e.gh.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "IN_PROGRESS"}}
		}, reasonNoCI},
		"draft": {func(e *mergeEnv) { e.gh.pr.IsDraft = true }, reasonPROpenFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			c.set(e)
			e.run()
			e.advance(mergeWaitMax)
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != c.reason {
				t.Fatalf("park reason = %q", it.ParkReason)
			}
			e.wantNoMerge()
		})
	}
}

// A round the owner opened on the session after the Approve, even unsent,
// supersedes the merge.
func TestMerge_OwnerNewerOpenRoundSupersedes(t *testing.T) {
	e := newMergeEnv(t)
	_, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t1", HeadSHA: "h1"})
	e.must(err)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	e.wantNoMerge()
}

// The umbrella's final item (ref target, queued by the drive step) opens the
// umbrella's PR into the default branch and merges it.
func TestMerge_TargetItemOpensPR(t *testing.T) {
	e := newMergeEnv(t)
	_, err := e.db.Exec(`DELETE FROM watchman_items WHERE id = ?`, e.itemID)
	e.must(err)
	_, err = e.db.Exec(`UPDATE targets SET branch = 'feature/x' WHERE id = ?`, e.target)
	e.must(err)
	child := db.SeedTestWorkbenchTarget(e.t, e.db, e.wb, sql.NullInt64{Int64: e.target, Valid: true}, "done one")
	_, err = e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, child)
	e.must(err)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	var id int64
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: e.wb, TargetID: e.target,
			RefKind: "target", RefID: e.target, ApprovedHead: "h1", CreatedAt: e.now()})
		return err
	}))
	_, err = e.db.Exec(`UPDATE watchman_items SET round_id = ? WHERE id = ?`, e.round, id) // its approving round
	e.must(err)
	e.gh.pr = nil
	e.advance(mergeGrace)
	e.run()
	if e.gh.called("gh pr create --head feature/x --base main --title=Add export --body=Exports the board.") != 1 {
		t.Fatalf("calls = %q", e.gh.calls)
	}
	e.advance(ciDefer)
	e.run()
	it := e.item(id)
	wantOutcome(t, it, OutcomeMerged)
	if it.Choice != "PR #7 into main" {
		t.Fatalf("choice = %q", it.Choice)
	}
}

func TestTwin_ReviewCodeUncommittedParks(t *testing.T) {
	e := newReviewEnv(t)
	run := e.twin.d.Run
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && strings.HasSuffix(args[len(args)-1], "^{tree}") {
			return []byte("t-committed\n"), nil // the work tree has more than the head
		}
		return run(ctx, dir, name, args...)
	}
	itemID := e.queueReview()
	e.run()
	e.wantParkedReview(itemID, reasonUncommitted)
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge'`).Scan(&n))
	if n != 0 {
		t.Fatalf("%d merge items queued", n)
	}
}

// --- fix round 2 --------------------------------------------------------

// gh pr merge failed and the PR cannot be read back: unknown whether it
// merged, so a bounded retry with the mark kept, never a park on a guess.
func TestMerge_MergeErrorUnreadableRetries(t *testing.T) {
	e := newMergeEnv(t)
	_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, e.target)
	e.must(err)
	e.gh.mergeThenErr, e.gh.listErrAfterMerge = errors.New("connection reset"), errors.New("could not resolve host")
	e.run()
	it := e.full(e.itemID)
	if it.State != "queued" || it.Attempts != 1 || !isMergeMark(it.Error) {
		t.Fatalf("item = %s attempts %d error %q, want a retry keeping the mark", it.State, it.Attempts, it.Error)
	}
	e.gh.mu.Lock()
	e.gh.listErr, e.gh.listErrAfterMerge, e.gh.mergeThenErr = nil, nil, nil
	e.gh.mu.Unlock()
	e.advance(mergeRetry)
	e.run()
	got := e.item(e.itemID)
	wantOutcome(t, got, OutcomeMerged)
	if got.Rationale != "mc1" || e.targetStatus(e.target) != "done" || len(e.gh.mergeCalls()) != 1 {
		t.Fatalf("item %+v, leaf %s, merges %q", got, e.targetStatus(e.target), e.gh.mergeCalls())
	}
}

// The umbrella is fetched by its exact refspec.
func TestMerge_FetchesTheUmbrellaRef(t *testing.T) {
	e := newMergeEnv(t)
	e.umbrella()
	e.gh.inUmb = true
	e.run()
	if e.gh.called("git fetch origin +refs/heads/feature/x:refs/remotes/origin/feature/x") != 1 {
		t.Fatalf("calls = %q", e.gh.calls)
	}
}

// Watchman opens a PR only for the approved tip.
func TestMerge_CreatesPROnlyForTheApprovedTip(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr, e.gh.local = nil, "h2"
	e.advance(mergeGrace)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	if e.gh.called("gh pr create") != 0 {
		t.Fatalf("calls = %q", e.gh.calls)
	}
}

// A PR the owner merged or closed on another head after the Approve: the
// item is superseded, never re-opened.
func TestMerge_EndedOnAnotherHeadSupersedes(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		t.Run(state, func(t *testing.T) {
			e := newMergeEnv(t)
			e.advance(mergeGrace)
			ended := e.now().Format(time.RFC3339)
			e.gh.pr.State, e.gh.pr.HeadOID, e.gh.pr.MergedAt, e.gh.pr.ClosedAt = state, "h2", ended, ended
			e.run()
			wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
			if e.gh.called("gh pr create") != 0 {
				t.Fatalf("calls = %q", e.gh.calls)
			}
			e.wantNoMerge()
		})
	}
	t.Run("during a fix wait", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.pr.Mergeable = "CONFLICTING"
		e.run()
		e.advance(mergeDefer)
		e.gh.mu.Lock()
		e.gh.pr.State, e.gh.pr.HeadOID, e.gh.pr.MergedAt = "MERGED", "h2", e.now().Format(time.RFC3339)
		e.gh.mu.Unlock()
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	})
}

// The wait on a merge GitHub keeps open runs from the merge call, not from
// the item's creation.
func TestMerge_MergeCallWaitFromTheCall(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "IN_PROGRESS"}}
	e.advance(mergeWaitMax - time.Hour) // CI ran long: the item is a day old
	e.run()
	e.gh.mu.Lock()
	e.gh.pr.Rollup, e.gh.queued = green(), true
	e.gh.mu.Unlock()
	e.advance(ciDefer)
	e.run() // merge called, queued
	if c := e.gh.mergeCalls(); len(c) != 1 {
		t.Fatalf("merge calls = %q", c)
	}
	e.advance(2 * time.Hour)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	e.advance(mergeWaitMax)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonMergeStuck || len(e.gh.mergeCalls()) != 1 {
		t.Fatalf("park %q, merges %q", it.ParkReason, e.gh.mergeCalls())
	}
}

// A commit made while the twin decided moves the head: the review is done
// again on the new head, never parked as uncommitted on the old one.
func TestTwin_ReviewCodeCommitDuringReviewReReviews(t *testing.T) {
	e := newReviewEnv(t)
	trees := map[string]string{"h1": "t0", "h2": "t1"} // h1 lacks the work tree's changes; h2 has them
	e.twin.d.Run = func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		if name == "git" && strings.HasSuffix(args[len(args)-1], "^{tree}") {
			return []byte(trees[strings.TrimSuffix(args[len(args)-1], "^{tree}")] + "\n"), nil
		}
		return nil, fmt.Errorf("no %s %v", name, args)
	}
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.baseMu.Lock()
		e.place.Round.HeadSHA = "h2" // the agent commits its work meanwhile
		e.baseMu.Unlock()
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	e.run()
	e.wantWaiting(itemID)
}

// --- fix round 3 --------------------------------------------------------

// Before Watchman opens the PR, the branch on origin (what gh opens) must be
// the approved head, and so must the local branch when there is one; a
// branch only on origin can still be opened.
func TestMerge_CreateChecksTheRemoteTip(t *testing.T) {
	t.Run("origin moved", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.pr, e.gh.remote = nil, "h2"
		e.advance(mergeGrace)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
		if e.gh.called("gh pr create") != 0 || e.gh.called("gh api repos/{owner}/{repo}/git/ref/heads/task/export --jq .object.sha") != 1 ||
			e.gh.called("git fetch") != 0 {
			t.Fatalf("calls = %q", e.gh.calls)
		}
	})
	t.Run("origin only", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.pr, e.gh.noLocal = nil, true
		e.advance(mergeGrace)
		e.run()
		if e.gh.called(createCall) != 1 {
			t.Fatalf("calls = %q", e.gh.calls)
		}
	})
}

// A called merge is reconciled through the PR it named: an owner's
// replacement PR merged from the same commit is not Watchman's merge.
func TestMerge_MarkReadsItsPRByNumber(t *testing.T) {
	e := newMergeEnv(t)
	mine := openPR("h1")
	mine.State, mine.ClosedAt = "CLOSED", e.now().Format(time.RFC3339)
	replacement := openPR("h1")
	replacement.Number, replacement.State, replacement.MergedAt = 8, "MERGED", e.now().Format(time.RFC3339)
	e.gh.pr, e.gh.byNumber = replacement, map[int]*prRaw{7: mine}
	_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), e.itemID)
	e.must(err)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonPRClosed || e.gh.called("gh pr view 7 --json") != 1 {
		t.Fatalf("item %+v, calls %q", it, e.gh.calls)
	}
	e.wantNoMerge()
}

// GitHub refused the merge and the PR is still open: the mark goes with the
// park, so the owner's later hand merge stays his (WATCHMAN-03).
func TestMerge_RefusedMergeClearsTheMark(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.mergeErr = errors.New("Pull request is not mergeable")
	e.run()
	it := e.full(e.itemID)
	if it.State != "done" || it.Outcome != OutcomeParked || it.Error != "" {
		t.Fatalf("item %s/%s error %q, want parked without the mark", it.State, it.Outcome, it.Error)
	}
	home, err := e.db.HomeFolderID(context.Background(), e.wb)
	e.must(err)
	got, err := e.db.WatchmanMergedPRNumbers(context.Background(), e.wb, home)
	e.must(err)
	if got[7] {
		t.Fatal("a refused merge still hides PR #7 from the learning source")
	}
}

func TestMerge_UmbrellaGoneFromOriginParks(t *testing.T) {
	e := newMergeEnv(t)
	e.umbrella()
	e.gh.fetchErr = fmt.Errorf("%w: fatal: couldn't find remote ref refs/heads/feature/x", errRefGone)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != "the umbrella branch feature/x is gone from origin" {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
}

func TestFetchError(t *testing.T) {
	if err := fetchError(workbenchgit.FetchResult{Fetched: true}); err != nil {
		t.Fatal(err)
	}
	err := fetchError(workbenchgit.FetchResult{Error: "fatal: couldn't find remote ref refs/heads/feature/x"})
	if !errors.Is(err, errRefGone) {
		t.Fatalf("err = %v, want errRefGone", err)
	}
	if err := fetchError(workbenchgit.FetchResult{Error: "could not resolve host"}); err == nil || errors.Is(err, errRefGone) {
		t.Fatalf("err = %v", err)
	}
}

// --- fix round 4 --------------------------------------------------------

// Before Watchman opens the PR it reads the branch on GitHub through gh (no
// fetch, which has no credentials for a private repository): the local tip
// must match too; a branch GitHub does not have is a failed open; a read
// that does not reach GitHub is GitHub being down.
func TestMerge_CreateReadsTheBranchOnGitHub(t *testing.T) {
	t.Run("local branch differs", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.pr, e.gh.remote, e.gh.local = nil, "h1", "h2"
		e.advance(mergeGrace)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
		if e.gh.called("gh pr create") != 0 {
			t.Fatalf("calls = %q", e.gh.calls)
		}
	})
	for name, c := range map[string]struct {
		set  func(*fakeGH)
		park string
	}{
		"not on GitHub":      {func(f *fakeGH) { f.noRemote = true }, reasonPROpenFailed},
		"GitHub unreachable": {func(f *fakeGH) { f.refErr = errors.New("error connecting to api.github.com") }, reasonGitHubDown},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			e.gh.pr = nil
			c.set(e.gh)
			e.advance(mergeGrace)
			for i := 1; i < MaxAttempts; i++ {
				e.run()
				if it := e.full(e.itemID); it.State != "queued" || it.Attempts != i {
					t.Fatalf("attempt %d: item %s attempts %d", i, it.State, it.Attempts)
				}
				e.advance(mergeRetry)
			}
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != c.park || e.gh.called("gh pr create") != 0 || e.gh.called("git fetch") != 0 {
				t.Fatalf("park %q, calls %q", it.ParkReason, e.gh.calls)
			}
		})
	}
	t.Run("title from the commit", func(t *testing.T) {
		e := newMergeEnv(t)
		e.gh.pr, e.gh.noLocal, e.gh.commitMsg = nil, true, "--fill"
		e.advance(mergeGrace)
		e.run()
		if e.gh.called("gh pr create --head task/export --base main --title=--fill --body=") != 1 ||
			e.gh.called("gh api repos/{owner}/{repo}/git/commits/h1 --jq .message") != 1 {
			t.Fatalf("calls = %q", e.gh.calls)
		}
	})
}

// A merge call that failed without GitHub's explicit refusal (a transport
// error) keeps the mark: the PR is reconciled by its number and never
// merged again, and its merge stays Watchman's (WATCHMAN-03).
func TestMerge_UnknownMergeFailureKeepsTheMark(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.mergeErr = errors.New("HTTP 502: Bad Gateway")
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	if it := e.full(e.itemID); !isMergeMark(it.Error) {
		t.Fatalf("error = %q, want the mark kept", it.Error)
	}
	home, err := e.db.HomeFolderID(context.Background(), e.wb)
	e.must(err)
	got, err := e.db.WatchmanMergedPRNumbers(context.Background(), e.wb, home)
	e.must(err)
	if !got[7] {
		t.Fatal("PR #7, whose merge may still land, is not hidden from the learning source")
	}
	e.advance(ciDefer)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	e.gh.mu.Lock()
	e.gh.pr.State = "MERGED"
	e.gh.mu.Unlock()
	e.advance(ciDefer)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	if it.Rationale != "mc1" || len(e.gh.mergeCalls()) != 1 {
		t.Fatalf("item %+v, merges %q", it, e.gh.mergeCalls())
	}
}

// An item whose merge was called is settled by its PR's number alone.
func TestMerge_ReconcileCalled(t *testing.T) {
	marked := func(t *testing.T, set func(*prRaw)) *mergeEnv {
		t.Helper()
		e := newMergeEnv(t)
		set(e.gh.pr)
		_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), e.itemID)
		e.must(err)
		e.run()
		e.wantNoMerge()
		return e
	}
	t.Run("merged on the head", func(t *testing.T) {
		e := marked(t, func(pr *prRaw) { pr.State = "MERGED" })
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeMerged)
		if it.Rationale != "mc1" {
			t.Fatalf("rationale = %q, want Watchman's merge commit", it.Rationale)
		}
	})
	t.Run("open within a day", func(t *testing.T) {
		e := marked(t, func(*prRaw) {})
		e.wantQueued(e.itemID, ciDefer)
	})
	t.Run("another head", func(t *testing.T) {
		e := marked(t, func(pr *prRaw) { pr.HeadOID = "h2" })
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
	})
	t.Run("open into another base", func(t *testing.T) {
		e := marked(t, func(pr *prRaw) { pr.BaseRef = "develop" })
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != wrongBaseReason("develop", "main") {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
	})
}

// --- fix round 5 --------------------------------------------------------

// GitHub denying the merge to the caller is an explicit refusal: parked at
// once with GitHub's message, the mark cleared (WATCHMAN-03); a transport
// failure keeps the mark (TestMerge_UnknownMergeFailureKeepsTheMark).
func TestMerge_AuthorizationDenialIsARefusal(t *testing.T) {
	const denial = "GraphQL: Resource not accessible by integration (mergePullRequest)"
	e := newMergeEnv(t)
	e.gh.mergeErr = &exec.ExitError{Stderr: []byte(denial + "\n")}
	e.run()
	it := e.full(e.itemID)
	if it.State != "done" || it.Outcome != OutcomeParked || it.Error != "" {
		t.Fatalf("item %s/%s error %q, want parked without the mark", it.State, it.Outcome, it.Error)
	}
	if got := e.item(e.itemID).ParkReason; got != mergeRefusedPrefix+denial {
		t.Fatalf("park reason = %q", got)
	}
	if len(e.gh.mergeCalls()) != 1 {
		t.Fatalf("merges %q", e.gh.mergeCalls())
	}
}

// relevantMerge wires the merge env's relevance: main's log at h1 lists one
// commit, the call answers v; calls counts the calls, wakes the wakes.
type relevantMerge struct {
	*mergeEnv
	calls, wakes int
	onHead       func() // runs on each read of origin/main's head
}

func newRelevantMerge(t *testing.T, v watchman.RelevanceVerdict, callErr error) *relevantMerge {
	m := &relevantMerge{mergeEnv: newMergeEnv(t)}
	m.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "log" {
			return []byte(fullA + " Remove the export\n"), nil
		}
		if name == "git" && len(args) == 3 && args[2] == "refs/remotes/origin/main^{commit}" && m.onHead != nil {
			m.onHead()
		}
		return m.gh.run(ctx, dir, name, args...)
	}
	m.twin.d.Relevance = func(context.Context, watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		m.calls++
		return v, callErr
	}
	m.twin.d.WakeRelevance = func() { m.wakes++ }
	return m
}

// judged runs the merge pass that finds no verdict (it waits, no attempt
// spent, and asks the relevance pass), the relevance pass, and the merge
// pass after the wait.
func (m *relevantMerge) judged(t *testing.T) {
	t.Helper()
	m.run()
	m.wantQueued(m.itemID, relevanceDefer)
	m.wantNoMerge()
	if m.calls != 0 || m.wakes == 0 {
		t.Fatalf("%d calls, %d wakes; want no model call inside the merge pass and the relevance pass woken", m.calls, m.wakes)
	}
	m.twin.RelevancePass(context.Background())
	m.advance(relevanceDefer)
	m.run()
}

// TestMerge_ObsoleteOrDismissedTaskParks: before the merge, the task must
// still be wanted (spec 2026-12-01-watchman-autofinish §1 step 3, §3): the
// owner dismissing the session's leaf, or putting it back to todo, after the
// review parks; so does an obsolete verdict on main. The merge pass makes no
// model call: it waits for the relevance pass's verdict at main's head.
func TestMerge_ObsoleteOrDismissedTaskParks(t *testing.T) {
	ownerMoves := func(e *mergeEnv, to string, actor string) {
		e.must(e.db.WithTx(func(tx *sql.Tx) error {
			if err := e.db.UpdateTargetStatusAsTx(tx, int(e.target), "in_review", db.ActorAgent); err != nil {
				return err
			}
			return e.db.UpdateTargetStatusAsTx(tx, int(e.target), to, actor)
		}))
	}
	for _, to := range []string{"dismissed", "todo"} {
		t.Run("owner moved the leaf to "+to, func(t *testing.T) {
			e := newMergeEnv(t)
			ownerMoves(e, to, db.ActorOwner)
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != "the owner changed the task after the review" {
				t.Fatalf("park reason = %q", it.ParkReason)
			}
			e.wantNoMerge()
		})
	}
	t.Run("an agent's move is not the owner's", func(t *testing.T) {
		e := newMergeEnv(t)
		ownerMoves(e, "todo", db.ActorAgent)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	})
	t.Run("the owner moves it right before the merge", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}, nil)
		m.run()
		m.twin.RelevancePass(context.Background())
		m.advance(relevanceDefer)
		// The gate reads its verdicts; the owner dismisses the task just then.
		m.onHead = func() { m.onHead = nil; ownerMoves(m.mergeEnv, "dismissed", db.ActorOwner) }
		m.run()
		it := m.item(m.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != "the owner changed the task after the review" {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
		m.wantNoMerge()
	})
	t.Run("obsolete", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}, nil)
		m.judged(t)
		it := m.item(m.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != "the task looks obsolete: the export was removed" || m.calls != 1 {
			t.Fatalf("park reason = %q, %d calls", it.ParkReason, m.calls)
		}
		m.wantNoMerge()
	})
	for _, c := range []struct {
		name    string
		v       watchman.RelevanceVerdict
		callErr error
	}{
		{"obsolete with no commit evidence merges", watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"deadbee"}}, nil},
		{"done already merges", watchman.RelevanceVerdict{Verdict: watchman.RelevanceDoneAlready, Reason: "landed", Commits: []string{"abc1234"}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newRelevantMerge(t, c.v, c.callErr)
			m.judged(t)
			wantOutcome(t, m.item(m.itemID), OutcomeMerged)
		})
	}
	t.Run("a failed call is not cached: the gate waits its bound, then merges", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{}, errors.New("timeout"))
		m.judged(t)
		m.wantQueued(m.itemID, relevanceDefer)
		if r, err := m.db.WatchmanRelevanceFor(m.target); err != nil || r != nil {
			t.Fatalf("verdict = %+v (%v), want none stored", r, err)
		}
		m.advance(relevanceWaitMax)
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
	})
	t.Run("the wait counts from the gate's first wait, not the item's age", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{}, errors.New("timeout"))
		m.advance(40 * time.Minute) // a slow CI: the item is old when the gate first runs
		m.run()
		m.wantQueued(m.itemID, relevanceDefer)
		m.advance(relevanceWaitMax - time.Minute)
		m.run()
		m.wantQueued(m.itemID, relevanceDefer)
		m.advance(time.Minute)
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
	})
	t.Run("a verdict at an older head of main counts as missing", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
		_, err := m.db.PutWatchmanRelevanceVerdict(db.WatchmanRelevance{TargetID: m.target, MainHead: "h0", Verdict: "current", CheckedAt: m.now()})
		m.must(err)
		m.judged(t) // main is at h1 now: judged again there
		it := m.item(m.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != "the task looks obsolete: gone" {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
	})
	t.Run("the owner keeps the leaf", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
		m.must(m.db.PutWatchmanRelevance(db.WatchmanRelevance{TargetID: m.target, MainHead: "old", Verdict: "current", CheckedAt: m.now()}))
		_, err := m.db.SetWatchmanRelevanceOwnerKept(m.target)
		m.must(err)
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
		if m.calls != 0 {
			t.Fatalf("%d relevance calls on a kept leaf", m.calls)
		}
	})
	t.Run("a done leaf is not judged", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
		m.must(m.db.WithTx(func(tx *sql.Tx) error { return m.db.UpdateTargetStatusAsTx(tx, int(m.target), "done", db.ActorAgent) }))
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
		m.twin.rel.mu.Lock()
		owed := len(m.twin.rel.leaves)
		m.twin.rel.mu.Unlock()
		if owed != 0 || m.calls != 0 || m.gh.called("git fetch") != 0 {
			t.Fatalf("%d owed leaves, %d calls, %d fetches for a done leaf; want none (merged without waiting or fetching)", owed, m.calls, m.gh.called("git fetch"))
		}
	})
	t.Run("a leaf Watchman closed and still closed is no override", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}, nil)
		m.must(m.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: m.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
		ok, err := m.db.CloseWatchmanLeafForRelevance(context.Background(), db.WatchmanRelevanceClose{WorkbenchID: m.wb, LeafID: m.target,
			WantStatus: "todo", NewStatus: "done", Choice: "done", Verdict: "done_already", MainHead: "h0", Reason: "landed",
			Commits: fullA, Comment: "Watchman: landed", Rationale: "landed", At: time.Now()})
		m.must(err)
		if !ok {
			t.Fatal("the close was refused")
		}
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
		it, err := m.db.WatchmanItemByRef("target", m.target, "relevance")
		m.must(err)
		if it.Outcome != OutcomeAnswered {
			t.Fatalf("relevance item = %s, want it left answered", it.Outcome)
		}
	})
	t.Run("the wait is bounded", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
		m.run()
		m.wantQueued(m.itemID, relevanceDefer)
		m.advance(relevanceWaitMax) // no relevance pass ran meanwhile
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
	})
}

// TestMerge_AfterMergeIntoMainOwesASweep: a merge into main only enqueues
// the armed target's sweep and wakes the relevance pass — nothing runs under
// the merge lock.
func TestMerge_AfterMergeIntoMainOwesASweep(t *testing.T) {
	m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}, nil)
	m.must(m.db.PutWatchmanRelevance(db.WatchmanRelevance{TargetID: m.target, MainHead: "h1", Verdict: "current", CheckedAt: m.now()}))
	m.run()
	wantOutcome(t, m.item(m.itemID), OutcomeMerged)
	if m.calls != 0 {
		t.Fatalf("%d relevance calls in the merge pass", m.calls)
	}
	m.twin.rel.mu.Lock()
	owed := m.twin.rel.roots[m.target] != 0
	m.twin.rel.mu.Unlock()
	if !owed || m.wakes == 0 {
		t.Fatalf("owed = %v, wakes = %d; want the target's sweep owed and the pass woken", owed, m.wakes)
	}
}

// TestMerge_GateRequestDroppedOnceItsItemEnds: an owed gate check whose
// merge item finished is dropped, not judged.
func TestMerge_GateRequestDroppedOnceItsItemEnds(t *testing.T) {
	m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}, nil)
	m.run()
	m.wantQueued(m.itemID, relevanceDefer)
	_, err := m.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE id = ?`, m.itemID)
	m.must(err)
	m.twin.RelevancePass(context.Background())
	m.twin.rel.mu.Lock()
	owed := len(m.twin.rel.leaves)
	m.twin.rel.mu.Unlock()
	if m.calls != 0 || owed != 0 {
		t.Fatalf("%d calls, %d owed; want the request dropped unjudged", m.calls, owed)
	}
}

// TestMerge_GateFetchFailureFailsOpenAtOnce: a checkout whose fetch never
// succeeds (a private repository the unattended fetch cannot read) does not
// hold a merge: the first gate call proceeds, the leaf stays owed, and the
// checkout's backoff spares the next attempts a fetch.
func TestMerge_GateFetchFailureFailsOpenAtOnce(t *testing.T) {
	m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
	m.gh.fetchErr = errors.New("could not read Username")
	m.run()
	wantOutcome(t, m.item(m.itemID), OutcomeMerged)
	if m.calls != 0 || m.gh.called("git fetch") != 1 {
		t.Fatalf("%d calls, %d fetches; want none and one", m.calls, m.gh.called("git fetch"))
	}
	m.twin.rel.mu.Lock()
	owed := len(m.twin.rel.leaves)
	m.twin.rel.mu.Unlock()
	if owed != 1 {
		t.Fatalf("%d owed leaves, want the leaf still owed", owed)
	}
	// A second merge on the same checkout within the backoff: no fetch.
	round := m.approvedRound(m.session, "h1")
	id := m.queueMerge(m.session, m.target, round, "task/export", "h1")
	m.gh.pr.State = "OPEN"
	m.run()
	if m.gh.called("git fetch") != 1 {
		t.Fatalf("%d fetches, want the backed-off checkout left alone", m.gh.called("git fetch"))
	}
	wantOutcome(t, m.item(id), OutcomeMerged)
}

// TestMerge_GateRereadsAfterTheFetch: a verdict or a close the relevance
// pass writes while the gate fetches main counts — the gate reads the
// leaves and their verdicts again after the fetch, in one snapshot.
func TestMerge_GateRereadsAfterTheFetch(t *testing.T) {
	obsolete := watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}
	wantParked := func(t *testing.T, m *relevantMerge) {
		t.Helper()
		it := m.item(m.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != "the task looks obsolete: the export was removed" || m.calls != 0 {
			t.Fatalf("park reason %q, %d calls", it.ParkReason, m.calls)
		}
		m.wantNoMerge()
	}
	t.Run("a verdict stored during the fetch", func(t *testing.T) {
		m := newRelevantMerge(t, obsolete, nil)
		m.onHead = func() {
			m.onHead = nil
			_, err := m.db.PutWatchmanRelevanceVerdict(db.WatchmanRelevance{TargetID: m.target, MainHead: "h1",
				Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: fullA, CheckedAt: m.now()})
			m.must(err)
		}
		m.run()
		wantParked(t, m)
	})
	t.Run("a close written during the fetch", func(t *testing.T) {
		m := newRelevantMerge(t, obsolete, nil)
		m.must(m.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: m.target, ArmedAt: time.Now().Add(-time.Hour), ArmedBy: "cli"}))
		tg, err := m.db.GetTargetByID(int(m.target))
		m.must(err)
		m.onHead = func() {
			m.onHead = nil
			hist, err := m.db.LatestTargetStatusHistoryID(m.target)
			m.must(err)
			ok, err := m.db.CloseWatchmanLeafForRelevance(context.Background(), db.WatchmanRelevanceClose{WorkbenchID: m.wb, LeafID: m.target,
				WantStatus: tg.Status, WantHistoryID: hist, NewStatus: "dismissed", Choice: "obsolete", Verdict: watchman.RelevanceObsolete,
				MainHead: "h1", Reason: "the export was removed", Commits: fullA, Comment: "Watchman: the export was removed",
				Rationale: "the export was removed", At: m.now()})
			m.must(err)
			if !ok {
				t.Fatal("the close was refused")
			}
		}
		m.run()
		wantParked(t, m)
	})
}

// TestMerge_DeletedSessionNeverMerges: the owner dismisses the task and
// deletes its session while CI runs — the merge parks for the owner instead
// of going through on the target's own arming; so does a deletion right
// before the merge.
func TestMerge_DeletedSessionNeverMerges(t *testing.T) {
	deleteSession := func(e *mergeEnv) {
		_, err := e.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T12:00:00Z' WHERE id = ?`, e.session)
		e.must(err)
	}
	wantParked := func(t *testing.T, e *mergeEnv) {
		t.Helper()
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != "the task's session was deleted" {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
		e.wantNoMerge()
	}
	t.Run("dismissed and deleted while CI runs", func(t *testing.T) {
		e := newMergeEnv(t)
		green := e.gh.pr.Rollup
		e.gh.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", WorkflowName: "CI", Status: "IN_PROGRESS"}}
		e.run()
		e.wantQueued(e.itemID, ciDefer)
		e.must(e.db.WithTx(func(tx *sql.Tx) error {
			return e.db.UpdateTargetStatusAsTx(tx, int(e.target), "dismissed", db.ActorOwner)
		}))
		deleteSession(e)
		e.gh.pr.Rollup = green
		e.advance(ciDefer)
		e.run()
		wantParked(t, e)
	})
	t.Run("deleted right before the merge", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}, nil)
		m.run()
		m.twin.RelevancePass(context.Background())
		m.advance(relevanceDefer)
		m.onHead = func() { m.onHead = nil; deleteSession(m.mergeEnv) }
		m.run()
		wantParked(t, m.mergeEnv)
	})
}

// TestMerge_GateWithoutRelevanceSkipsOverrides: with no relevance check
// wired, Watchman's own dismissal still parks the merge, and a leaf it
// closed that the agent works again is not marked overridden by the gate.
func TestMerge_GateWithoutRelevanceSkipsOverrides(t *testing.T) {
	closeLeaf := func(t *testing.T, m *relevantMerge, status, verdict string) {
		t.Helper()
		m.must(m.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: m.target, ArmedAt: time.Now().Add(-time.Hour), ArmedBy: "cli"}))
		tg, err := m.db.GetTargetByID(int(m.target))
		m.must(err)
		hist, err := m.db.LatestTargetStatusHistoryID(m.target)
		m.must(err)
		ok, err := m.db.CloseWatchmanLeafForRelevance(context.Background(), db.WatchmanRelevanceClose{WorkbenchID: m.wb, LeafID: m.target,
			WantStatus: tg.Status, WantHistoryID: hist, NewStatus: status, Choice: "obsolete", Verdict: verdict,
			MainHead: "h1", Reason: "the export was removed", Commits: fullA, Comment: "Watchman: the export was removed",
			Rationale: "the export was removed", At: m.now()})
		m.must(err)
		if !ok {
			t.Fatal("the close was refused")
		}
	}
	t.Run("Watchman's own dismissal parks", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{}, nil)
		m.twin.d.Relevance = nil
		closeLeaf(t, m, "dismissed", watchman.RelevanceObsolete)
		m.run()
		it := m.item(m.itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != "the task looks obsolete: the export was removed" {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
	})
	t.Run("an override is left alone", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{}, nil)
		m.twin.d.Relevance = nil
		closeLeaf(t, m, "done", watchman.RelevanceDoneAlready)
		m.must(m.db.WithTx(func(tx *sql.Tx) error {
			return m.db.UpdateTargetStatusAsTx(tx, int(m.target), "in_review", db.ActorAgent)
		}))
		m.run()
		wantOutcome(t, m.item(m.itemID), OutcomeMerged)
		r, err := m.db.WatchmanRelevanceFor(m.target)
		m.must(err)
		it, err := m.db.WatchmanItemByRef("target", m.target, "relevance")
		m.must(err)
		if r.OwnerKept || it.Outcome != OutcomeAnswered {
			t.Fatalf("owner_kept %v, relevance item %s; want both untouched", r.OwnerKept, it.Outcome)
		}
	})
}

// TestMerge_GateRoundGoneIsAnError: a round item whose review round is gone
// is an error (the item is retried), never a merge past the gate.
func TestMerge_GateRoundGoneIsAnError(t *testing.T) {
	m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}, nil)
	_, err := m.db.Exec(`DELETE FROM review_rounds WHERE id = ?`, m.round)
	m.must(err)
	park, wait, err := m.twin.stillWanted(context.Background(), m.full(m.itemID), mergePlace{dir: "/tmp/acme", branch: "task/export", def: "main"}, m.now())
	if err == nil || park != "" || wait {
		t.Fatalf("park %q wait %v err %v; want an error", park, wait, err)
	}
	if m.calls != 0 || m.gh.called("git fetch") != 0 {
		t.Fatalf("%d calls, %d fetches; want none", m.calls, m.gh.called("git fetch"))
	}
}

// TestMerge_GateHonoursWatchmansOwnDismissal: the gate asks for the leaf's
// verdict; in one relevance pass the gate check stores obsolete and the
// leaf-start check acts on it, dismissing the leaf; the gate's next attempt
// parks on that dismissal instead of merging past it.
func TestMerge_GateHonoursWatchmansOwnDismissal(t *testing.T) {
	m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}, nil)
	m.must(m.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: m.target, ArmedAt: time.Now().Add(-time.Hour), ArmedBy: "cli"}))
	m.must(m.db.WithTx(func(tx *sql.Tx) error {
		return m.db.UpdateTargetStatusAsTx(tx, int(m.target), "in_progress", db.ActorAgent)
	}))
	m.judged(t)
	tg, err := m.db.GetTargetByID(int(m.target))
	m.must(err)
	it := m.item(m.itemID)
	wantOutcome(t, it, OutcomeParked)
	if tg.Status != "dismissed" || it.ParkReason != "the task looks obsolete: the export was removed" || m.calls != 1 {
		t.Fatalf("leaf %s, park reason %q, %d calls", tg.Status, it.ParkReason, m.calls)
	}
	m.wantNoMerge()
}

// Without an umbrella too, a merge call another item made on the branch's PR
// and that is not settled blocks a second call: the PR is reconciled first
// (F7).
func TestMerge_NoUmbrellaWaitsForAnotherItemsMergeCall(t *testing.T) {
	e := newMergeEnv(t)
	peer, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "merge",
		RefKind: "round", RefID: 4242, Question: "task/export"}, e.now())
	e.must(err)
	require.True(t, ok)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, error = ?, approved_head = 'h1' WHERE id = ?`,
		reasonMergeStuck, mergeMark(7, e.now()), peer)
	e.must(err)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	e.wantNoMerge()
	assert.Equal(t, 1, e.gh.called("gh pr view 7"), "the peer's PR is read by its number")
}

// A leaf of the umbrella reopened while the merge pass read GitHub keeps the
// umbrella out of main: the leaves are read again right before the merge
// call is marked (P1-4).
func TestMerge_UmbrellaLeafReopenedDuringThePassDefers(t *testing.T) {
	e := newMergeEnv(t)
	e.board()
	_, _, other := e.umbrellaSession()
	_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
	e.must(err)
	e.gh.onList = func() {
		_, err := e.db.Exec(`UPDATE targets SET status = 'todo' WHERE id = ?`, other)
		e.must(err)
	}
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeDeferredToEnd)
	e.wantNoMerge()
	assert.NotContains(t, e.full(e.itemID).Error, db.WatchmanMergeCallPrefix, "no merge-call mark")
}

// --- silent spots (spec 2026-12-02-watchman-autofinish-tails §6) --------

// leaseExpired moves the fake clock past the lease of a pass that left its
// item deciding, so the next pass leases it again.
func (e *mergeEnv) leaseExpired() { e.advance(LeaseFor + time.Second) }

// The wait's write fails after the fix line was typed: the item stays
// deciding with its note, and the pass that leases it again waits without
// typing the line a second time (§6a).
func TestMerge_WaitFixFailureTypesLineOnce(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	_, err := e.db.Exec(`CREATE TRIGGER wait_fails BEFORE UPDATE ON watchman_items
		WHEN NEW.state = 'waiting_fix' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	e.must(err)
	e.run()
	require.Len(t, e.lines(), 1)
	it := e.full(e.itemID)
	require.Equal(t, "deciding", it.State, "the wait was not written")
	assert.Equal(t, "h1", it.FixHead, "the note holds the head")
	assert.Equal(t, 1, it.FixRequests)

	_, err = e.db.Exec(`DROP TRIGGER wait_fails`)
	e.must(err)
	e.leaseExpired()
	e.run()
	assert.Len(t, e.lines(), 1, "no second fix line for the same head")
	it = e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, 1, it.FixRequests, "one request counted")
	e.wantNoMerge()
}

// A note that cannot be written types nothing; the item stays deciding and
// the next lease asks again (§6a).
func TestMerge_FixNoteFailureDeliversNothing(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	_, err := e.db.Exec(`CREATE TRIGGER note_fails BEFORE UPDATE ON watchman_items
		WHEN NEW.fix_head <> OLD.fix_head AND NEW.state = 'deciding' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	e.must(err)
	e.run()
	assert.Empty(t, e.lines())
	it := e.full(e.itemID)
	assert.Equal(t, "deciding", it.State)
	assert.Empty(t, it.FixHead)
	assert.Zero(t, it.FixRequests)

	_, err = e.db.Exec(`DROP TRIGGER note_fails`)
	e.must(err)
	e.leaseExpired()
	e.run()
	assert.Len(t, e.lines(), 1, "asked on the next lease")
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

// A stale lease at the note (another holder owns the item) types nothing.
func TestMerge_FixNoteStaleLeaseDeliversNothing(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	// RAISE(IGNORE) skips the note's row: the update matches nothing, as a
	// lease another holder took over would.
	_, err := e.db.Exec(`CREATE TRIGGER note_stale BEFORE UPDATE ON watchman_items
		WHEN NEW.fix_head <> OLD.fix_head AND NEW.state = 'deciding' BEGIN SELECT RAISE(IGNORE); END`)
	e.must(err)
	e.run()
	assert.Empty(t, e.lines())
	it := e.full(e.itemID)
	assert.Equal(t, "deciding", it.State)
	assert.Empty(t, it.FixHead)
	e.wantNoMerge()
}

// The daemon died after the note and before the line was typed: the next
// passes wait on the noted head, type nothing, and the 6 h park tells the
// owner (§6a).
func TestMerge_FixNotedNotDeliveredParksWithoutTyping(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	lease := e.now().Add(LeaseFor)
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ? WHERE id = ?`,
		lease.UTC().Format(time.RFC3339), e.itemID)
	e.must(err)
	ok, err := e.db.NoteFixRequestWatchmanItem(e.itemID, lease, conflictLine("main"), "h1", e.now())
	require.NoError(t, err)
	require.True(t, ok)
	// The crash: no delivery, the lease runs out.
	e.leaseExpired()
	e.run()
	assert.Empty(t, e.lines(), "the noted request is not typed again")
	require.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.advance(fixWaitMax)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	assert.Equal(t, fixParkPrefix+conflictLine("main"), it.ParkReason)
	assert.Empty(t, e.lines())
	e.wantNoMerge()
}

// purgeSession arms the item's target alone and then deletes the item's
// session (purge: the row gone, its rounds' session_id set NULL) or marks
// it being deleted.
func (e *mergeEnv) purgeSession(purge bool) {
	e.t.Helper()
	e.disarm()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: e.now(), ArmedBy: "cli"}))
	q := `DELETE FROM terminal_sessions WHERE id = ?`
	if !purge {
		q = `UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T10:00:00Z' WHERE id = ?`
	}
	_, err := e.db.Exec(q, e.session)
	e.must(err)
}

// A purged or deleting session whose merge item is still queued on an armed
// target parks with the "session deleted" card instead of a silent
// supersede (§6c, D6).
func TestMerge_PurgedSessionParksWithCard(t *testing.T) {
	for name, purge := range map[string]bool{"purged": true, "being deleted": false} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			e.purgeSession(purge)
			e.run()
			it := e.item(e.itemID)
			wantOutcome(t, it, OutcomeParked)
			assert.Equal(t, reasonSessionDeleted, it.ParkReason)
			e.wantNoMerge()
			assert.Zero(t, e.gh.called("gh"), "decided before any GitHub read")
		})
	}
}

// The same with the target taken back after the item was leased: the
// arming check comes first, so the item is superseded and no card is
// written (WATCHMAN-04).
func TestMerge_PurgedSessionDisarmedSupersedes(t *testing.T) {
	e := newMergeEnv(t)
	lease := e.now().Add(LeaseFor)
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = 1, lease_until = ? WHERE id = ?`,
		lease.UTC().Format(time.RFC3339), e.itemID)
	e.must(err)
	e.purgeSession(true)
	_, err = e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.twin.handleMerge(context.Background(), e.full(e.itemID))
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeSuperseded)
	assert.Empty(t, it.ParkReason)
	e.wantNoMerge()
}

// The session is purged between mergeOwed's session read and its round
// read: the purge clears the round's session id, so the round is no longer
// owed, and the item still parks with the deletion card instead of a
// silent supersede.
func TestMerge_PurgedBetweenOwedReadsParks(t *testing.T) {
	e := newMergeEnv(t)
	purged := false
	beforeRoundOwed = func() {
		if !purged {
			purged = true
			e.purgeSession(true)
		}
	}
	t.Cleanup(func() { beforeRoundOwed = func() {} })
	e.run()
	require.True(t, purged, "the hook ran")
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeParked)
	assert.Equal(t, reasonSessionDeleted, it.ParkReason)
	e.wantNoMerge()
}

// --- fix round 1 (task 6) ------------------------------------------------

// An owed item whose session is being deleted goes on: a merge Watchman
// already called is reconciled and recorded merged, not parked (§6c
// applies only when the item is not owed).
func TestMerge_DeletingSessionMarkedItemReconciles(t *testing.T) {
	e := newMergeEnv(t)
	e.board()
	_, err := e.db.Exec(`UPDATE targets SET status = 'in_review' WHERE id = ?`, e.target)
	e.must(err)
	e.gh.pr.State = "MERGED"
	_, err = e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, mergeMark(7, e.now()), e.itemID)
	e.must(err)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-01T10:00:00Z' WHERE id = ?`, e.session)
	e.must(err)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	assert.Equal(t, "PR #7 into main", it.Choice)
	// A session being deleted has no leaves of its own to close
	// (WatchmanSessionLeaves skips it, as every session read does).
	assert.Equal(t, "in_review", e.targetStatus(e.target))
	e.wantNoMerge()
}

// The host failed mid-delivery, or the PTY refused the Return after the
// paste went in (no_session with return_lost): the line may be in the
// session, so the note stays and the line is never typed again; the wait
// parks after 6 h.
func TestMerge_FixDeliveryErrorKeepsNote(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*twinSessions)
	}{
		{name: "host failed", set: func(p *twinSessions) { p.deliverErr = errors.New("host closed") }},
		{name: "return refused", set: func(p *twinSessions) {
			p.outcome, p.reason = askanswer.DeliverNoSession, askanswer.DeliverReturnLost
		}},
	} {
		t.Run(c.name, func(t *testing.T) { fixDeliveryKeepsNote(t, c.set) })
	}
}

func fixDeliveryKeepsNote(t *testing.T, set func(*twinSessions)) {
	e := newMergeEnv(t)
	e.gh.pr.Mergeable = "CONFLICTING"
	e.port.mu.Lock()
	set(e.port)
	e.port.mu.Unlock()
	e.run()
	require.Len(t, e.lines(), 1)
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, "h1", it.FixHead)
	assert.Equal(t, 1, it.FixRequests)
	e.advance(mergeDefer)
	e.run()
	assert.Len(t, e.lines(), 1, "never typed twice")
	e.advance(fixWaitMax)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeParked)
	assert.Equal(t, fixParkPrefix+conflictLine("main"), e.item(e.itemID).ParkReason)
}
