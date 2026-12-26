package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
	"watchtower/internal/watchman"
)

// Keeping the tasks current (spec 2026-12-01-watchman-autofinish §3): for an
// armed target, Watchman checks whether an open leaf is already done or
// obsolete given what landed on main — git log first, one light-tier call
// when main touched the task's files — and closes it only with commit
// evidence, as one compare-and-set transaction (the owner and the agent
// always win), never fighting a later write.
//
// The work runs only in RelevancePass, on its own goroutine (the daemon's
// relevance tick), one pass at a time. The start path, the handover start,
// the merge step and its "still wanted" gate only enqueue (oweSweep,
// oweLeaves): no fetch, no model call and no lock of theirs is held while a
// check runs.

// RelevancePerPass is how many checks (git log, and the model when the log
// is not empty) one RelevancePass makes in all; what is left stays owed for
// the next pass.
const RelevancePerPass = 10

const (
	relevanceLogLines = 50   // git log lines one check reads
	relevancePlanMax  = 6000 // runes of the plan task text sent
	relevanceTextMax  = 2000 // runes of a title or an intent sent
	relevanceSiblings = 30   // done sibling titles sent
	relevancePlanSize = 1 << 20
	// relevanceBackoff is how long a checkout whose fetch (or default
	// branch read) failed is left alone.
	relevanceBackoff = 5 * time.Minute
	// shownHash is how many hex digits of a commit id the comment and the
	// session line show (the verdict row keeps the full id).
	shownHash = 12
)

// relevanceState is the relevance pass's memory: the owed sweeps (a target
// whose armed root is swept on the next pass, with the generation of its
// latest request), the owed merge-gate checks (a leaf a waiting merge item
// asked for), the leaf starts put off for a retry, the checkouts and leaves
// backed off after a failure, each merge item's first gate wait, and
// whether the owed sweeps were re-derived after a start of the process.
//
// It is in memory: a sweep is idempotent (a leaf already judged at main's
// head is skipped without a call) and the first pass of a process enqueues
// every armed target, so whatever a restart lost is swept again; an owed
// merge-gate check is asked for again by the merge item's next pass, which
// finds the verdict still missing. The leaf starts are read from the status
// history through a persisted cursor; a start put off for a retry and lost
// to a restart leaves its leaf as it is (the merge gate still checks it).
type relevanceState struct {
	pass        sync.Mutex // one pass at a time
	mu          sync.Mutex
	seeded      bool
	gen         int64
	roots       map[int64]int64 // target → generation of its latest request
	leaves      map[int64]owedLeaf
	pending     map[int64]putOffStart // start's history id → its retry
	backoff     map[string]time.Time  // checkout → until
	leafBackoff map[int64]time.Time   // leaf whose check failed → until
	gateSince   map[int64]time.Time   // merge item → its gate's first wait
}

// owedLeaf is a merge gate's request for a verdict on a leaf: where the gate
// reads main, and the merge item that asked (judged only while that item is
// still open and armed, WATCHMAN-04).
type owedLeaf struct {
	place                 mainPlace
	item, session, target int64
}

// putOffStart is a leaf start put off until retryAt: its checkout was
// backed off, its check failed, or its close failed to write (verdict and
// place kept, so the retry writes it without judging again).
type putOffStart struct {
	start   db.LeafStart
	retryAt time.Time
	verdict *watchman.RelevanceVerdict
	place   mainPlace
}

// oweSweep asks the next relevance pass to sweep the armed target covering
// targetID, and wakes it. No read, no fetch, no call.
func (t *Twin) oweSweep(targetID int64) {
	if t.d.Relevance == nil || targetID == 0 {
		return
	}
	t.rel.mu.Lock()
	if t.rel.roots == nil {
		t.rel.roots = map[int64]int64{}
	}
	t.rel.gen++
	t.rel.roots[targetID] = t.rel.gen
	t.rel.mu.Unlock()
	t.wakeRelevance()
}

// oweLeaves asks the next relevance pass, for merge item it, for a verdict
// on leaves at main's head in dir (the merge gate's checkout), and wakes it.
func (t *Twin) oweLeaves(leaves []int64, dir, def string, it db.WatchmanItem) {
	if t.d.Relevance == nil || len(leaves) == 0 {
		return
	}
	t.rel.mu.Lock()
	if t.rel.leaves == nil {
		t.rel.leaves = map[int64]owedLeaf{}
	}
	for _, l := range leaves {
		t.rel.leaves[l] = owedLeaf{place: mainPlace{dir: dir, def: def}, item: it.ID, session: it.SessionID, target: it.TargetID}
	}
	t.rel.mu.Unlock()
	t.wakeRelevance()
}

// gateFirstWait is when merge item id's gate first waited for a verdict
// (now when this is its first wait).
func (t *Twin) gateFirstWait(id int64, now time.Time) time.Time {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	if t.rel.gateSince == nil {
		t.rel.gateSince = map[int64]time.Time{}
	}
	first, ok := t.rel.gateSince[id]
	if !ok {
		t.rel.gateSince[id], first = now, now
	}
	return first
}

// gateDone forgets merge item id's gate wait.
func (t *Twin) gateDone(id int64) {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	delete(t.rel.gateSince, id)
}

func (t *Twin) wakeRelevance() {
	if t.d.WakeRelevance != nil {
		t.d.WakeRelevance()
	}
}

// relevanceLine is the line a live session gets when Watchman closed the
// leaf it just started.
func relevanceLine(leafID int64, verdict, reason, commits string) string {
	return fmt.Sprintf("Watchman: task #%d is %s: %s (%s). It is closed; take the next one.", leafID, verdictWords(verdict), reason, commits)
}

// shownCommits is the commits as the comment and the line show them.
func shownCommits(c []string) string {
	out := make([]string, len(c))
	for i, h := range c {
		if len(h) > shownHash {
			h = h[:shownHash]
		}
		out[i] = h
	}
	return strings.Join(out, " ")
}

func verdictWords(verdict string) string {
	if verdict == watchman.RelevanceDoneAlready {
		return "done already"
	}
	return "obsolete"
}

// mainPlace is a checkout with origin/<def> at head.
type mainPlace struct {
	dir, def, head string
}

// pass is one relevance pass's working set: a fetch per checkout (a failure
// kept too) and the checks left.
type pass struct {
	places map[string]placeResult
	budget int
}

type placeResult struct {
	p   mainPlace
	err error
}

// RelevancePass runs the owed relevance work, at most RelevancePerPass checks
// in all: the merge gate's owed leaves first (a merge waits for them), then
// the leaf starts since each workbench's cursor, then the owed sweeps. What
// the budget does not reach stays owed. The first pass of a process owes a
// sweep of every armed target. Nothing runs without a Relevance call.
func (t *Twin) RelevancePass(ctx context.Context) {
	if t.d.Relevance == nil || ctx.Err() != nil {
		return
	}
	t.rel.pass.Lock()
	defer t.rel.pass.Unlock()
	t.seedSweeps()
	t.pruneRelevance()
	ps := &pass{places: map[string]placeResult{}, budget: RelevancePerPass}
	t.checkOwedLeaves(ctx, ps)
	t.checkLeafStarts(ctx, ps)
	t.sweepOwed(ctx, ps)
}

// pruneRelevance forgets the gate waits of merge items that ended (or are
// no longer armed) and the backoffs that ran out.
func (t *Twin) pruneRelevance() {
	now := t.d.Clock()
	t.rel.mu.Lock()
	items := make([]int64, 0, len(t.rel.gateSince))
	for id := range t.rel.gateSince {
		items = append(items, id)
	}
	for dir, until := range t.rel.backoff {
		if !now.Before(until) {
			delete(t.rel.backoff, dir)
		}
	}
	for leaf, until := range t.rel.leafBackoff {
		if !now.Before(until) {
			delete(t.rel.leafBackoff, leaf)
		}
	}
	t.rel.mu.Unlock()
	for _, id := range items {
		open, err := t.d.DB.WatchmanItemOpenAndArmed(id)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		if !open {
			t.gateDone(id)
		}
	}
}

// seedSweeps owes a sweep of every armed target once per process.
func (t *Twin) seedSweeps() {
	t.rel.mu.Lock()
	seeded := t.rel.seeded
	t.rel.mu.Unlock()
	if seeded {
		return
	}
	ids, err := t.d.DB.WatchmanArmedTargetIDs()
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	if t.rel.roots == nil {
		t.rel.roots = map[int64]int64{}
	}
	for _, id := range ids {
		t.rel.gen++
		t.rel.roots[id] = t.rel.gen
	}
	t.rel.seeded = true
}

// errCheckout marks a checkout whose main could not be read (a failed
// default-branch read or fetch, or its backoff): the work in it is put off,
// unlike a board read that failed.
var errCheckout = errors.New("main could not be read in the checkout")

// leafPlace fetches the default branch in leaf's checkout (its folder, else
// the workbench's home folder) and reads origin/<def>'s head; a checkout
// whose fetch failed is backed off for relevanceBackoff. Checkout failures
// wrap errCheckout; a board read that failed does not.
func (t *Twin) leafPlace(ctx context.Context, ps *pass, leaf *db.Target) (mainPlace, error) {
	dir, err := t.targetFolder(ctx, leaf.WorkbenchID.Int64, leaf)
	if err != nil {
		return mainPlace{}, err
	}
	if r, ok := ps.places[dir]; ok {
		return r.p, r.err
	}
	var p mainPlace
	if t.backedOff(dir) {
		err = fmt.Errorf("%w: backed off after a failed fetch", errCheckout)
	} else {
		var def string
		if def, err = DefaultBranch(ctx, t.d.Run, dir); err == nil {
			p, err = t.fetchMain(ctx, dir, def)
		}
		if err != nil {
			if ctx.Err() != nil {
				return mainPlace{}, ctx.Err() // cancelled: not the checkout's fault
			}
			t.backOff(dir)
			err = fmt.Errorf("%w: %w", errCheckout, err)
		}
	}
	ps.places[dir] = placeResult{p, err}
	return p, err
}

func (t *Twin) backedOff(dir string) bool {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	until, ok := t.rel.backoff[dir]
	return ok && t.d.Clock().Before(until)
}

func (t *Twin) backOff(dir string) {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	if t.rel.backoff == nil {
		t.rel.backoff = map[string]time.Time{}
	}
	t.rel.backoff[dir] = t.d.Clock().Add(relevanceBackoff)
}

// leafBackedOff reports whether leaf's last check failed less than
// relevanceBackoff ago: it waits, so other leaves get the pass's checks.
func (t *Twin) leafBackedOff(leaf int64) bool {
	_, ok := t.leafBackoffUntil(leaf)
	return ok
}

// leafBackoffUntil is when leaf's backoff ends, when it is backed off.
func (t *Twin) leafBackoffUntil(leaf int64) (time.Time, bool) {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	until, ok := t.rel.leafBackoff[leaf]
	return until, ok && t.d.Clock().Before(until)
}

// backOffLeaf puts leaf's checks off for relevanceBackoff, returning until when.
func (t *Twin) backOffLeaf(leaf int64) time.Time {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	if t.rel.leafBackoff == nil {
		t.rel.leafBackoff = map[int64]time.Time{}
	}
	until := t.d.Clock().Add(relevanceBackoff)
	t.rel.leafBackoff[leaf] = until
	return until
}

// fetchMain fetches origin/<def> in dir (unattended, TwinDeps.Fetch) and
// reads its head. A failed fetch is an error: the check is skipped.
func (t *Twin) fetchMain(ctx context.Context, dir, def string) (mainPlace, error) {
	if err := t.d.Fetch(ctx, dir, def); err != nil {
		return mainPlace{}, fmt.Errorf("fetching %s: %w", def, err)
	}
	return t.localMain(ctx, dir, def)
}

// localMain reads origin/<def>'s head in dir as it is, without a fetch.
func (t *Twin) localMain(ctx context.Context, dir, def string) (mainPlace, error) {
	out, err := t.read(ctx, dir, "git", "rev-parse", "--verify", "refs/remotes/origin/"+def+"^{commit}")
	if err != nil {
		return mainPlace{}, fmt.Errorf("reading origin/%s: %w", def, err)
	}
	head := strings.TrimSpace(string(out))
	if head == "" {
		return mainPlace{}, fmt.Errorf("reading origin/%s: no commit", def)
	}
	return mainPlace{dir: dir, def: def, head: head}, nil
}

// judge runs the check on one leaf at p: the plan task and its paths, main's
// log at p.head since the leaf was created, and — only when that log is not
// empty — the model. A verdict that rests on no commit of the log is
// current. An error (git or the model) means no verdict.
func (t *Twin) judge(ctx context.Context, p mainPlace, leaf *db.Target) (watchman.RelevanceVerdict, error) {
	current := watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
	var planTask string
	var paths []string
	if path, n, ok := planRef(leaf.Intent); ok {
		if text, err := readPlan(p.dir, path); err != nil {
			log.Printf("watchman relevance: target %d: reading its plan: %v", leaf.ID, err)
		} else {
			planTask = planTaskBlock(text, n)
			paths = planTaskPaths(text, n)
		}
	}
	if len(paths) == 0 {
		paths = backtickedPaths(leaf.Intent)
	}
	logText, hashes, err := t.mainLog(ctx, p, leaf.CreatedAt, paths)
	if err != nil {
		return current, err
	}
	if len(hashes) == 0 {
		return current, nil // main did not touch the task: no model call
	}
	siblings, err := t.d.DB.WatchmanDoneSiblings(int64(leaf.ID), relevanceSiblings)
	if err != nil {
		return current, err
	}
	for i, s := range siblings {
		siblings[i] = watchman.Clip(watchman.Redact(s), relevanceTextMax)
	}
	v, err := t.d.Relevance(ctx, watchman.RelevanceInput{
		Title:        watchman.Clip(watchman.Redact(leaf.Text), relevanceTextMax),
		Intent:       watchman.Clip(watchman.Redact(leaf.Intent), relevanceTextMax),
		PlanTask:     watchman.Clip(watchman.Redact(planTask), relevancePlanMax),
		Log:          watchman.Redact(logText),
		DoneSiblings: siblings,
	})
	if err != nil {
		return current, fmt.Errorf("the relevance call: %w", err)
	}
	return evidenced(v, hashes), nil
}

// evidenced is v when it is done_already or obsolete with a reason and
// commits that each name exactly one commit of the log (its full id, or an
// abbreviation of at least 7 hex digits no other logged commit shares),
// normalised to the full ids; else current: Go never closes a task without
// a commit to point at.
func evidenced(v watchman.RelevanceVerdict, hashes []string) watchman.RelevanceVerdict {
	current := watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent, Reason: v.Reason}
	if v.Verdict != watchman.RelevanceDoneAlready && v.Verdict != watchman.RelevanceObsolete {
		return current
	}
	reason := strings.Join(strings.Fields(v.Reason), " ")
	if reason == "" || len(v.Commits) == 0 {
		return current
	}
	var commits []string
	seen := map[string]bool{}
	for _, c := range v.Commits {
		h, ok := inLog(strings.ToLower(strings.TrimSpace(c)), hashes)
		if !ok {
			return current
		}
		if !seen[h] {
			seen[h] = true
			commits = append(commits, h)
		}
	}
	return watchman.RelevanceVerdict{Verdict: v.Verdict, Reason: watchman.Clip(reason, errorTextLimit), Commits: commits}
}

var hexRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// inLog is the logged full id c names: c itself, or the one id c is the
// prefix of (none when two share it).
func inLog(c string, hashes []string) (string, bool) {
	if !hexRe.MatchString(c) {
		return "", false
	}
	found := ""
	for _, h := range hashes {
		if h == c {
			return h, true
		}
		if strings.HasPrefix(h, c) {
			if found != "" && found != h {
				return "", false // ambiguous
			}
			found = h
		}
	}
	return found, found != ""
}

// mainLog is `git log` at p.head (the fetched commit the verdict is stored
// against) since the leaf was created, over the task's paths (none: the
// whole log), at most relevanceLogLines lines with full commit ids, and the
// ids it lists.
func (t *Twin) mainLog(ctx context.Context, p mainPlace, since string, paths []string) (string, []string, error) {
	args := []string{"log", "--no-color", "--format=%H %s", "-n", fmt.Sprint(relevanceLogLines)}
	if s := strings.TrimSpace(since); s != "" {
		args = append(args, "--since="+s)
	}
	args = append(args, p.head)
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	out, err := t.read(ctx, p.dir, "git", args...)
	if err != nil {
		return "", nil, fmt.Errorf("reading the log of origin/%s: %w", p.def, err)
	}
	var lines, hashes []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		h, _, _ := strings.Cut(l, " ")
		if h == "" || !hexRe.MatchString(strings.ToLower(h)) {
			continue
		}
		lines = append(lines, l)
		hashes = append(hashes, strings.ToLower(h))
	}
	return strings.Join(lines, "\n"), hashes, nil
}

// errNotRegularPlan refuses a plan path that is not a regular file.
var errNotRegularPlan = errors.New("the plan is not a regular file")

// readPlan reads the plan file path inside dir: opened through an os.Root
// (no "..", absolute path or symlink leaves the checkout), a regular file
// only — checked before a non-blocking open and again on the open file —,
// at most relevancePlanSize bytes.
func readPlan(dir, path string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	name := filepath.FromSlash(path)
	// The type is checked before the open, and the open never blocks: a FIFO
	// (or a device) named as the plan would hold the relevance pass on open.
	if st, err := root.Stat(name); err != nil {
		return "", err
	} else if !st.Mode().IsRegular() {
		return "", errNotRegularPlan
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errNotRegularPlan // swapped after the check
	}
	b, err := io.ReadAll(io.LimitReader(f, relevancePlanSize))
	return string(b), err
}

// putVerdict stores a verdict that closes nothing; a recorded close is never
// overwritten (db.PutWatchmanRelevanceVerdict).
func (t *Twin) putVerdict(leaf int64, head string, v watchman.RelevanceVerdict) error {
	_, err := t.d.DB.PutWatchmanRelevanceVerdict(db.WatchmanRelevance{TargetID: leaf, MainHead: head,
		Verdict: v.Verdict, Reason: watchman.Clip(v.Reason, errorTextLimit), Commits: strings.Join(v.Commits, " "), CheckedAt: t.d.Clock()})
	return err
}

// settle acts on a verdict for leaf, read at status want (and, when not 0,
// newest history row wantHist): current is stored with main's head; done
// already or obsolete closes the leaf (CloseWatchmanLeafForRelevance, one
// transaction). closed reports a close.
func (t *Twin) settle(ctx context.Context, leaf *db.Target, want string, wantHist int64, p mainPlace, v watchman.RelevanceVerdict) (closed bool, err error) {
	if v.Verdict != watchman.RelevanceDoneAlready && v.Verdict != watchman.RelevanceObsolete {
		return false, t.putVerdict(int64(leaf.ID), p.head, watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent, Reason: v.Reason})
	}
	status, choice := "done", "done"
	if v.Verdict == watchman.RelevanceObsolete {
		status, choice = "dismissed", "obsolete"
	}
	shown := shownCommits(v.Commits)
	return t.d.DB.CloseWatchmanLeafForRelevance(ctx, db.WatchmanRelevanceClose{
		WorkbenchID: leaf.WorkbenchID.Int64, LeafID: int64(leaf.ID), WantStatus: want, WantHistoryID: wantHist,
		NewStatus: status, Choice: choice, Verdict: v.Verdict, MainHead: p.head, Reason: v.Reason, Commits: strings.Join(v.Commits, " "),
		Title: leaf.Text, Comment: "Watchman: " + v.Reason + " (" + shown + ")", Rationale: v.Reason + " (" + shown + ")", At: t.d.Clock(),
	})
}

// settleOverrides marks every close under root the agent or the owner moved
// since overridden and kept: Watchman never closes those leaves again.
func (t *Twin) settleOverrides(root int64) {
	over, err := t.d.DB.WatchmanRelevanceOverrides(root)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	for _, o := range over {
		t.keepOverridden(o.LeafID, o.ItemID)
	}
}

// overriddenLeaf is keepOverridden for a leaf whose journal item is looked
// up by its ref.
func (t *Twin) overriddenLeaf(leaf int64) error {
	item, err := t.d.DB.WatchmanItemByRef("target", leaf, "relevance")
	if err != nil {
		return err
	}
	var id int64
	if item != nil {
		id = item.ID
	}
	t.keepOverridden(leaf, id)
	return nil
}

// keepOverridden marks the close of leaf overridden (its item, when known)
// and the leaf the owner's to keep. The item first: a crash in between is
// found again by the next pass (owner_kept still 0).
func (t *Twin) keepOverridden(leaf, item int64) {
	if item != 0 {
		if _, err := t.d.DB.MarkWatchmanItemOverridden(item); err != nil {
			log.Printf("watchman relevance: %v", err)
			return
		}
	}
	if _, err := t.d.DB.SetWatchmanRelevanceOwnerKept(leaf); err != nil {
		log.Printf("watchman relevance: %v", err)
	}
}

// sweepOwed sweeps the owed targets' armed roots, each root once per pass.
// A request is cleared only when its root was swept through and no newer
// request for it came in meanwhile; a root the budget cut short, or with a
// leaf put off, stays owed.
func (t *Twin) sweepOwed(ctx context.Context, ps *pass) {
	t.rel.mu.Lock()
	owed := make(map[int64]int64, len(t.rel.roots))
	for id, gen := range t.rel.roots {
		owed[id] = gen
	}
	t.rel.mu.Unlock()
	ids := make([]int64, 0, len(owed))
	for id := range owed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	done := map[int64]bool{}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		root, err := t.d.DB.WatchmanArmedAncestor(id)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		complete := true // no armed root: nothing to sweep
		if root != 0 {
			var seen bool
			if complete, seen = done[root]; !seen {
				complete = t.sweepRoot(ctx, ps, root)
				done[root] = complete
			}
		}
		if complete {
			t.rel.mu.Lock()
			if t.rel.roots[id] == owed[id] {
				delete(t.rel.roots, id)
			}
			t.rel.mu.Unlock()
		}
	}
}

// evidencedVerdict is a stored verdict that would close its leaf: done
// already or obsolete with commits, not closed yet.
func evidencedVerdict(r *db.WatchmanRelevance) (watchman.RelevanceVerdict, bool) {
	if r == nil || r.ClosedStatus != "" || strings.TrimSpace(r.Commits) == "" ||
		(r.Verdict != watchman.RelevanceDoneAlready && r.Verdict != watchman.RelevanceObsolete) {
		return watchman.RelevanceVerdict{}, false
	}
	return watchman.RelevanceVerdict{Verdict: r.Verdict, Reason: r.Reason, Commits: strings.Fields(r.Commits)}, true
}

// sweepRoot checks the open leaves (todo, no open ask) of armed root, each
// leaf only once per head of main, after marking every close moved since
// overridden. A leaf whose check failed is backed off (the next passes spend
// their checks on the others) and stays as it is. complete is false when a
// leaf is left for later (the budget, a backed-off checkout or leaf, a read
// or a write that failed).
func (t *Twin) sweepRoot(ctx context.Context, ps *pass, root int64) (complete bool) {
	t.settleOverrides(root)
	leaves, err := t.d.DB.WatchmanOpenLeaves(root)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return false
	}
	complete = true
	for i := range leaves {
		if ctx.Err() != nil {
			return false
		}
		leaf := &leaves[i]
		rel, err := t.d.DB.WatchmanRelevanceFor(int64(leaf.ID))
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			complete = false
			continue
		}
		if rel != nil && rel.OwnerKept {
			continue
		}
		if t.leafBackedOff(int64(leaf.ID)) {
			complete = false
			continue
		}
		p, err := t.leafPlace(ctx, ps, leaf)
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", leaf.ID, err)
			complete = false
			continue
		}
		if rel != nil && rel.MainHead == p.head {
			continue
		}
		if ps.budget <= 0 {
			return false
		}
		hist, err := t.d.DB.LatestTargetStatusHistoryID(int64(leaf.ID))
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			complete = false
			continue
		}
		ps.budget--
		v, err := t.judge(ctx, p, leaf)
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", leaf.ID, err)
			t.backOffLeaf(int64(leaf.ID))
			complete = false
			continue // the leaf stays open, nothing stored
		}
		if _, err := t.settle(ctx, leaf, "todo", hist, p, v); err != nil {
			log.Printf("watchman relevance: target %d: %v", leaf.ID, err)
			t.backOffLeaf(int64(leaf.ID))
			complete = false
		}
	}
	return complete
}

// startOutcome is how a leaf start's check ended.
type startOutcome int

const (
	startSettled startOutcome = iota // checked, or nothing to check: the cursor moves past it
	startPutOff                      // kept in memory for a retry: the cursor moves past it
	startAgain                       // a read failed or the pass ran out: the cursor stays
)

// checkLeafStarts first retries the starts put off and come due, then
// checks each leaf moved to in_progress since the workbench's cursor while
// an arming covering it stood (a workbench without a cursor starts at its
// first standing arming, so a leaf started while the daemon was down is
// still checked). The cursor moves past a start that is settled or put off
// (its checkout or leaf backed off, or its check failed: retried in memory
// after the backoff, only while an arming still covers the leaf), and stays
// on one whose board read failed or whose close failed to write (retried
// after the backoff, from its verdict while main has not moved; a restart
// judges it again), on a cancelled pass or when the pass's checks run out.
func (t *Twin) checkLeafStarts(ctx context.Context, ps *pass) {
	t.retryPutOff(ctx, ps)
	wbs, err := t.d.DB.WatchmanArmedTargetWorkbenches()
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	for _, wb := range wbs {
		cursor, err := t.d.DB.WatchmanLeafStartCursor(wb.WorkbenchID)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		// Nothing before the workbench's earliest standing arming is a start
		// under an armed target: a workbench with no cursor starts there.
		base, err := t.d.DB.WatchmanHistoryIDBefore(wb.ArmedAt)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		starts, err := t.d.DB.WatchmanCoveredLeafStarts(max(cursor, base))
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		for _, s := range starts {
			if s.WorkbenchID != wb.WorkbenchID {
				continue
			}
			if ctx.Err() != nil || t.checkStart(ctx, ps, s, nil) == startAgain {
				break // tried again next pass, from this start
			}
			if err := t.d.DB.SetWatchmanLeafStartCursor(wb.WorkbenchID, s.HistoryID); err != nil {
				log.Printf("watchman relevance: %v", err)
				break
			}
		}
	}
}

// retryPutOff checks again the starts put off whose time came, oldest first.
func (t *Twin) retryPutOff(ctx context.Context, ps *pass) {
	now := t.d.Clock()
	t.rel.mu.Lock()
	var due []putOffStart
	for _, p := range t.rel.pending {
		if !now.Before(p.retryAt) {
			due = append(due, p)
		}
	}
	t.rel.mu.Unlock()
	slices.SortFunc(due, func(a, b putOffStart) int { return int(a.start.HistoryID - b.start.HistoryID) })
	for i := range due {
		if ctx.Err() != nil {
			return
		}
		// Only while an arming that covers the leaf and is no newer than the
		// start stands (WATCHMAN-04, as the starts are listed): a start whose
		// target was taken back, even if armed again since, is dropped before
		// any fetch or call.
		covered, err := t.d.DB.WatchmanLeafStartCovered(due[i].start.HistoryID)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		if !covered {
			t.settledStart(due[i].start)
			continue
		}
		t.checkStart(ctx, ps, due[i].start, &due[i])
	}
}

// failedClose reports whether start s waits to rewrite a close that failed.
func (t *Twin) failedClose(s db.LeafStart) bool {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	p, ok := t.rel.pending[s.HistoryID]
	return ok && p.verdict != nil
}

// putOff keeps start s for a retry at retryAt (with the verdict whose close
// failed to write, if any).
func (t *Twin) putOff(s db.LeafStart, retryAt time.Time, v *watchman.RelevanceVerdict, p mainPlace) startOutcome {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	if t.rel.pending == nil {
		t.rel.pending = map[int64]putOffStart{}
	}
	t.rel.pending[s.HistoryID] = putOffStart{start: s, retryAt: retryAt, verdict: v, place: p}
	return startPutOff
}

// settledStart forgets a put-off start once it is settled.
func (t *Twin) settledStart(s db.LeafStart) startOutcome {
	t.rel.mu.Lock()
	defer t.rel.mu.Unlock()
	delete(t.rel.pending, s.HistoryID)
	return startSettled
}

// checkStart checks one leaf start (carried: a retry of a put-off one).
func (t *Twin) checkStart(ctx context.Context, ps *pass, s db.LeafStart, carried *putOffStart) startOutcome {
	leaf, err := t.d.DB.GetTargetByID(int(s.LeafID))
	if err != nil {
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		return startAgain
	}
	hist, err := t.d.DB.LatestTargetStatusHistoryID(s.LeafID)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return startAgain
	}
	if leaf.Status != "in_progress" || leaf.Held || hist != s.HistoryID {
		return t.settledStart(s) // moved on since, or blocked: nothing to check
	}
	rel, err := t.d.DB.WatchmanRelevanceFor(s.LeafID)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return startAgain
	}
	if rel != nil && rel.ClosedStatus != "" && !rel.OwnerKept {
		// The agent started a leaf Watchman closed: its move wins.
		if err := t.overriddenLeaf(s.LeafID); err != nil {
			log.Printf("watchman relevance: %v", err)
			return startAgain
		}
		return t.settledStart(s)
	}
	if rel != nil && rel.OwnerKept {
		return t.settledStart(s)
	}
	if carried == nil && t.failedClose(s) {
		// Its close is rewritten by the retry, from the verdict it keeps: the
		// cursor scan leaves it alone and waits on it.
		return startAgain
	}
	if until, off := t.leafBackoffUntil(s.LeafID); off {
		if carried != nil && carried.verdict != nil {
			t.putOff(s, until, carried.verdict, carried.place)
			return startAgain
		}
		// Backed off by another check's failure: this start is retried then.
		return t.putOff(s, until, nil, mainPlace{})
	}
	var v watchman.RelevanceVerdict
	p, err := t.leafPlace(ctx, ps, leaf)
	if err != nil {
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		switch {
		case !errors.Is(err, errCheckout):
			return startAgain
		case carried != nil && carried.verdict != nil:
			t.putOff(s, t.d.Clock().Add(relevanceBackoff), carried.verdict, carried.place)
			return startAgain
		}
		return t.putOff(s, t.d.Clock().Add(relevanceBackoff), nil, mainPlace{})
	}
	switch {
	case carried != nil && carried.verdict != nil && carried.place.head == p.head:
		v = *carried.verdict // its close failed to write: main has not moved, write it now
	default:
		if rel != nil && rel.MainHead == p.head {
			stored, ok := evidencedVerdict(rel)
			if !ok {
				return t.settledStart(s) // already checked against this head of main
			}
			v = stored // judged at this head already (the merge gate's check): act on it
			break
		}
		if ps.budget <= 0 {
			return startAgain
		}
		ps.budget--
		if v, err = t.judge(ctx, p, leaf); err != nil {
			log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
			return t.putOff(s, t.backOffLeaf(s.LeafID), nil, mainPlace{})
		}
	}
	closed, err := t.settle(ctx, leaf, "in_progress", s.HistoryID, p, v)
	if err != nil {
		// The cursor waits on it (a restart judges it again); the backoff
		// keeps it from spinning, and the verdict is rewritten after it.
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		t.putOff(s, t.backOffLeaf(s.LeafID), &v, p)
		return startAgain
	}
	if closed {
		t.tellSession(ctx, leaf, s.ArmedTargetID, relevanceLine(s.LeafID, v.Verdict, v.Reason, shownCommits(v.Commits)))
	}
	return t.settledStart(s)
}

// checkOwedLeaves judges the leaves waiting merge items asked for, in the
// checkout each gate reads main in (freshly fetched; a failed fetch backs
// the checkout off and leaves the request owed). Right before a check the
// requesting item is re-read: a request whose item finished, or whose
// session and target are no longer armed, is dropped (WATCHMAN-04). A failed
// check stores nothing (the gate's own wait bound fails open for its item)
// and backs the leaf off.
func (t *Twin) checkOwedLeaves(ctx context.Context, ps *pass) {
	t.rel.mu.Lock()
	owed := make(map[int64]owedLeaf, len(t.rel.leaves))
	for id, o := range t.rel.leaves {
		owed[id] = o
	}
	t.rel.mu.Unlock()
	ids := make([]int64, 0, len(owed))
	for id := range owed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	drop := func(id int64, o owedLeaf) {
		t.rel.mu.Lock()
		if cur, ok := t.rel.leaves[id]; ok && cur == o {
			delete(t.rel.leaves, id)
		}
		t.rel.mu.Unlock()
	}
	for _, id := range ids {
		if ctx.Err() != nil || ps.budget <= 0 {
			return
		}
		o := owed[id]
		if t.leafBackedOff(id) {
			continue
		}
		open, err := t.d.DB.WatchmanItemOpenAndArmed(o.item)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		if !open {
			drop(id, o)
			continue
		}
		p, err := t.gatePlace(ctx, ps, o.place.dir, o.place.def)
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", id, err)
			continue
		}
		leaf, err := t.d.DB.GetTargetByID(int(id))
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", id, err)
			continue
		}
		ps.budget--
		v, err := t.judge(ctx, p, leaf)
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", id, err)
			t.backOffLeaf(id)
			continue
		}
		if err := t.putVerdict(id, p.head, v); err != nil {
			log.Printf("watchman relevance: %v", err)
			t.backOffLeaf(id)
			continue
		}
		drop(id, o)
	}
}

// gatePlace is main freshly fetched in a merge gate's checkout, once per
// pass; a failed fetch backs the checkout off.
func (t *Twin) gatePlace(ctx context.Context, ps *pass, dir, def string) (mainPlace, error) {
	key := "gate\x00" + dir + "\x00" + def
	if r, ok := ps.places[key]; ok {
		return r.p, r.err
	}
	var p mainPlace
	err := fmt.Errorf("%w: backed off after a failed fetch", errCheckout)
	if !t.backedOff(dir) {
		if p, err = t.fetchMain(ctx, dir, def); err != nil {
			t.backOff(dir)
		}
	}
	ps.places[key] = placeResult{p, err}
	return p, err
}

// tellSession types line into the live armed session bound to leaf; with
// none, into the one bound to its nearest ancestor up to the armed target
// (a session working the group). One session at most gets it.
func (t *Twin) tellSession(ctx context.Context, leaf *db.Target, armed int64, line string) {
	if t.d.Answerer == nil {
		return
	}
	sessions, err := t.d.DB.WatchmanArmedSessions()
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	tg := leaf
	for depth := 0; tg != nil && depth < maxUmbrellaDepth; depth++ {
		for _, s := range sessions {
			if s.TargetID != int64(tg.ID) {
				continue
			}
			if res, _ := t.d.Answerer.DeliverLineUnsure(ctx, s.SessionID, line, nil); res != askanswer.DeliveryNoSession {
				return
			}
		}
		if int64(tg.ID) == armed || !tg.ParentID.Valid {
			return
		}
		if tg, err = t.d.DB.GetTargetByID(int(tg.ParentID.Int64)); err != nil {
			log.Printf("watchman relevance: %v", err)
			return
		}
	}
}

// LiveRelevance is TwinDeps.Relevance on the light tier
// (prompts.WatchmanRelevance, source watchman.relevance): the leaf as one
// JSON object fenced as data, the reply a JSON object.
func LiveRelevance(gen digest.Generator, store *prompts.Store) func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
	return func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		siblings := in.DoneSiblings
		if siblings == nil {
			siblings = []string{}
		}
		body, err := json.Marshal(struct {
			Title        string   `json:"title"`
			Intent       string   `json:"intent"`
			PlanTask     string   `json:"plan_task"`
			Log          string   `json:"log"`
			DoneSiblings []string `json:"done_siblings"`
		}{in.Title, in.Intent, in.PlanTask, in.Log, siblings})
		if err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: encoding the task: %w", err)
		}
		// json.Marshal escapes '<' and '>', so no field can close the fence.
		user := "=== DATA ===\n<data>\n" + string(body) + "\n</data>\n"
		tmpl, _, err := prompts.Resolve(store, prompts.WatchmanRelevance, "")
		if err != nil {
			log.Printf("watchman relevance: prompt: %v (built-in template used)", err)
		}
		raw, _, _, err := gen.Generate(digest.WithSource(ctx, prompts.WatchmanRelevance), tmpl, user, "")
		if err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: generating: %w", err)
		}
		obj, err := prompts.ExtractJSONObject(raw)
		if err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: the reply: %w", err)
		}
		var reply struct {
			Verdict string   `json:"verdict"`
			Reason  string   `json:"reason"`
			Commits []string `json:"commits"`
		}
		if err := json.Unmarshal([]byte(obj), &reply); err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: parsing the reply: %w", err)
		}
		return watchman.RelevanceVerdict{Verdict: reply.Verdict, Reason: reply.Reason, Commits: reply.Commits}, nil
	}
}
