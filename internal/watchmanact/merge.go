package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchman"
	"watchtower/internal/workbenchgit"
)

// The merge step (spec 2026-12-01-watchman-autofinish §1, D7): after the
// twin's own Approve of a review round, Go in the daemon merges the
// session's PR once its CI is green on the approved head, or — for a task
// branch under an umbrella — checks the branch is merged into the umbrella.
// The agent never merges (WATCHMAN-01 keeps denying its `gh pr merge`).
//
// Writers and races: the PR is written by the agent (pushes, `gh pr ready`),
// the owner (merges or closes it by hand), GitHub (CI) and this step. Every
// pass reads the PR again before acting: MERGED is recorded without a second
// merge (a daemon restart after the merge lands there too), CLOSED parks, a
// moved head supersedes the item, and `--match-head-commit` makes GitHub
// refuse a merge whose head moved between the read and the merge. The item
// is leased only while its session or target is armed (WATCHMAN-04), and the
// arming is read again right before the merge.

// The merge step's timings.
const (
	// mergeDefer is the wait for something the agent or GitHub has to do (a
	// PR to open, a merge into the umbrella, a draft, a fix).
	mergeDefer = 10 * time.Minute
	// mergeRetry is the backoff of a failed GitHub read or write (an attempt
	// spent).
	mergeRetry = 10 * time.Minute
	// ciDefer is the wait for CI still running (no attempt spent).
	ciDefer = 5 * time.Minute
	// mergeGrace is how long after the Approve the agent has to open its PR,
	// merge into the umbrella, or CI has to report, measured from the item's
	// created_at so a restart does not reset it.
	mergeGrace = 30 * time.Minute
	// fixWaitMax is how long a fix request waits for the head to move.
	fixWaitMax = 6 * time.Hour
	// maxFixRequests is how many fixes are asked for on one branch (across
	// its merge items, since it last merged) before the next one parks.
	maxFixRequests = 3
	// mergeWaitMax bounds every open-ended wait of an item (CI pending, a
	// draft, a merge GitHub queued), from its created_at.
	mergeWaitMax = 24 * time.Hour
)

// Park copy (spec, exact).
const (
	reasonPRClosed     = db.WatchmanParkPRClosed
	reasonNoCI         = "CI never reported on the PR"
	reasonPROpenFailed = "the PR could not be opened"
	reasonGitHubDown   = "GitHub could not be reached"
	// reasonEarlierMergeCall parks an item whose PR carries an earlier
	// item's merge call, released when the PR was retargeted away from the
	// base: never merged by Watchman again (D5).
	reasonEarlierMergeCall = "Watchman already called merge on this PR before it was retargeted; merge it by hand"
	// reasonFolderMoved parks a final item whose target moved to another
	// workbench folder after its merge call (spec 2026-12-02 §6d).
	reasonFolderMoved = "the target moved to another folder after the merge call"
	// rationaleFolderMoved is the rationale of a final item superseded
	// because its target moved to another folder before any merge call.
	rationaleFolderMoved = "the target moved to another folder"
	fixParkPrefix        = "the PR could not be fixed: "
	// mergedBySomeoneElse is the rationale of a PR found merged that this
	// item did not merge.
	mergedBySomeoneElse = db.WatchmanMergedBySomeoneElse
	// mergeRefusedPrefix leads the park of a merge GitHub refused.
	mergeRefusedPrefix = "GitHub refused the merge: "
	// reasonMergeStuck: GitHub took the merge call but the PR stayed open.
	reasonMergeStuck = mergeRefusedPrefix + "the PR is still open a day after the merge call"
	// reasonParentLeftCommits parks the approved work of a helper on its
	// parent's branch, which moved on after the Approve. It names no author of
	// the later commits: they are the parent's or the helper's own.
	reasonParentLeftCommits = "the branch has later commits nobody reviewed, and the parent session no longer works on it"
)

// wrongBaseReason parks an open PR whose base is not the one it should
// merge into.
func wrongBaseReason(base, want string) string {
	return fmt.Sprintf("%s%s, not %s", db.WatchmanParkWrongBasePrefix, base, want)
}

// mergedElsewhereReason parks a PR merged into another base than the one it
// should merge into.
func mergedElsewhereReason(base, want string) string {
	return fmt.Sprintf("%s%s, not %s", db.WatchmanParkMergedWrongBasePrefix, base, want)
}

// The board columns a merged leaf lands in: merged into the umbrella, then
// into main.
const (
	columnComplete = "Complete"
	columnDone     = "Done"
)

// Where a merge landed (afterMerge's into).
const (
	intoUmbrella = "umbrella"
	intoMain     = "main"
)

// conflictLine is the fix request for a PR that conflicts with base.
func conflictLine(base string) string {
	return fmt.Sprintf("The PR conflicts with %s. Merge %s into the branch, resolve, push, finish the session; Watchman reviews and merges again.", base, base)
}

// mergeRequestPrefix leads notInUmbrellaLine, the one fix request that tells
// the agent to merge; a pending one is recognised by it whatever umbrella it
// names.
const mergeRequestPrefix = "The approved branch is not merged into "

// notInUmbrellaLine is the fix request for a task branch not merged into its
// umbrella.
func notInUmbrellaLine(umbrella string) string {
	return fmt.Sprintf(mergeRequestPrefix+"%s yet. Run the gate, merge it into %s locally, push the umbrella, finish the session.", umbrella, umbrella)
}

// isMergeRequest reports whether a fix reason is notInUmbrellaLine's.
func isMergeRequest(reason string) bool { return strings.HasPrefix(reason, mergeRequestPrefix) }

// fixLine is a fix request typed into a live session. The "Watchman: "
// prefix makes the session feed read it as Watchtower's words, so it never
// becomes an owner precedent (WATCHMAN-03) or an owner line in a restart.
func fixLine(reason, branch string) string {
	return "Watchman: " + reason + " " + fixSuffix(branch)
}

// fixSuffix closes every fix request.
func fixSuffix(branch string) string {
	return fmt.Sprintf("Fix it on branch %s, push, then finish_session.", branch)
}

// errPROpen marks a failed `gh pr create` or `gh pr ready`: its last attempt
// parks reasonPROpenFailed instead of reasonGitHubDown.
var errPROpen = errors.New("the PR could not be opened")

// errGitHub marks a failed gh or git command (ghErr): its last attempt parks
// reasonGitHubDown. Any other failure parks with the neutral failedReason.
var errGitHub = errors.New("gh or git failed")

// errSameRepo marks a failed look at whether an ancestor's folder and the
// item's are one repository (umbrellaIn).
var errSameRepo = errors.New("the umbrella task's repository could not be read")

// errRefGone marks a fetch of a branch origin no longer has.
var errRefGone = errors.New("the branch is not on origin")

// mergeMark is the item's error from its gh pr merge call on: the PR and
// the call time (db.WatchmanMergeCallPrefix). finishTx keeps it on the item
// in every state, so the learning source can always tell the merge was
// Watchman's (WATCHMAN-03).
func mergeMark(n int, at time.Time) string {
	return fmt.Sprintf("%s#%d at %s", db.WatchmanMergeCallPrefix, n, at.UTC().Format(time.RFC3339))
}

// isMergeMark reports an item error that is a merge-call mark.
func isMergeMark(s string) bool { return strings.HasPrefix(s, db.WatchmanMergeCallPrefix) }

// mergeMarkPR is the PR number a mark names (false when unreadable).
func mergeMarkPR(s string) (int, bool) {
	var n int
	if !isMergeMark(s) {
		return 0, false
	}
	if _, err := fmt.Sscanf(strings.TrimPrefix(s, db.WatchmanMergeCallPrefix), "#%d", &n); err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// mergeMarkTime is the call time a mark carries (false when unreadable).
func mergeMarkTime(s string) (time.Time, bool) {
	_, at, ok := strings.Cut(s, " at ")
	if !ok || !isMergeMark(s) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, at)
	return t, err == nil
}

// mergeCase is where a session's branch goes.
type mergeCase int

const (
	// caseNoUmbrella: a PR into the default branch.
	caseNoUmbrella mergeCase = iota
	// caseTaskUnderUmbrella: merged into the umbrella locally by the agent.
	caseTaskUnderUmbrella
	// caseUmbrella: the umbrella itself, merged into the default branch once
	// the target has no open leaf.
	caseUmbrella
)

// branchCase sorts a session's branch by the umbrella above it and the
// repository's default branch.
func branchCase(sessionBranch, umbrella, def string) mergeCase {
	switch {
	case umbrella == "" || umbrella == def:
		return caseNoUmbrella
	case sessionBranch == umbrella:
		return caseUmbrella
	}
	return caseTaskUnderUmbrella
}

// mergePlace is what one merge item works on.
type mergePlace struct {
	dir    string // the checkout the gh and git commands run in
	branch string // the branch whose PR is merged
	head   string // the approved head
	def    string // the repository's default branch
	// umbrella is the branch above the session's ("" = none), carried by
	// umbrellaTarget.
	umbrella       string
	umbrellaTarget int64
}

func (p mergePlace) mergeCase() mergeCase { return branchCase(p.branch, p.umbrella, p.def) }

// handleMerge runs one pass of a merge item (the order is the plan's, Task
// 3): the arming and the round, a fix wait, the branch case, the PR, CI, the
// task still wanted, then the merge.
func (t *Twin) handleMerge(parent context.Context, it db.WatchmanItem) {
	j := &job{t: t, parent: parent, it: it, lease: *it.LeaseUntil}
	ctx, cancel := context.WithTimeout(parent, j.lease.Sub(j.now()))
	defer cancel()
	t.merging.Lock()
	defer t.merging.Unlock()
	if ctx.Err() != nil {
		// The lease ran out waiting for another merge pass: leased again later.
		j.release()
		return
	}
	if it.Attempts > MaxAttempts {
		// Leased again after its lease ran out on the last attempt.
		j.park(ctx, failedReason(it.Error))
		return
	}
	if !j.retarget(ctx) {
		return
	}
	it = j.it
	owed, park, err := j.mergeOwed(ctx)
	switch {
	case err != nil:
		j.fail(ctx, err)
		return
	case park != "":
		j.park(ctx, park)
		return
	case !owed:
		j.finishMerge(ctx, mergePlace{}, j.supersede(), "")
		return
	}
	p, err := t.mergePlaceOf(ctx, it)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	j.place = &p
	if it.FixHead != "" {
		// A request ends when its line was dropped untyped, a merge asked of
		// the agent also when the merge became the owner's: judged afresh
		// below. With the setting unreadable waitFix still looks for the
		// landing, and a dropped merge request stays to be taken back.
		at, dropped := t.fixDropped.Load(it.ID)
		dropped = dropped && it.FixRequestedAt != nil && it.FixRequestedAt.Equal(at.(time.Time))
		owner := false
		if isMergeRequest(it.FixReason) {
			owner, err = j.leftToOwner()
		}
		if err != nil || (!owner && !dropped) {
			j.waitFix(ctx, p)
			return
		}
		// A fix session started before now is not the next request's.
		now := j.now()
		if !owner {
			if ok, err := t.d.DB.UnnoteFixRequestWatchmanItem(it.ID, j.lease, &now); err != nil || !ok {
				log.Printf("watchman twin: item %d: taking back the dropped fix request (lease held %v): %v", it.ID, ok, err)
				return
			}
			t.fixDropped.Delete(it.ID)
		}
		j.it.FixHead, j.it.FixReason, j.it.FixRequestedAt = "", "", &now
	}
	switch p.mergeCase() {
	case caseTaskUnderUmbrella:
		j.mergeIntoUmbrella(ctx, p)
		return
	case caseUmbrella:
		open, err := j.unfinishedBesidesMine(ctx, p)
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if open > 0 {
			// The umbrella goes into main only once the whole target is
			// done; the drive step queues its final merge then.
			j.finishMerge(ctx, p, j.outcome(OutcomeDeferredToEnd), intoUmbrella)
			return
		}
	case caseNoUmbrella:
	}
	// A merge already called on this branch's PR by another item (an
	// umbrella's rounds and final item, or two Approves of one branch) and
	// not settled: never a second call; that PR is reconciled first.
	calls, err := t.d.DB.WatchmanUnsettledMergeCalls(ctx, j.it.ID)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if len(calls) > 0 {
		j.reconcileOtherCall(ctx, p, calls[0])
		return
	}
	j.mergePR(ctx, p)
}

// unfinishedBesidesMine counts the umbrella target's leaves not done or
// dismissed, other than the ones this item's merge closes itself (the
// session's leaves mergeCloses names): any other leaf — another lane's in
// review, a blocked or held one, one waiting on an ask — keeps the umbrella
// out of main.
func (j *job) unfinishedBesidesMine(ctx context.Context, p mergePlace) (int, error) {
	leaves, err := j.t.d.DB.WatchmanUnfinishedLeaves(p.umbrellaTarget)
	if err != nil {
		return 0, err
	}
	mine := map[int]bool{}
	if j.it.SessionID != 0 {
		own, err := j.t.d.DB.WatchmanSessionLeaves(ctx, j.it.SessionID, p.branch)
		if err != nil {
			return 0, err
		}
		for _, l := range own {
			if mergeCloses(l) {
				mine[l.ID] = true
			}
		}
	}
	n := 0
	for _, l := range leaves {
		if !mine[l.ID] {
			n++
		}
	}
	return n, nil
}

// mergeOwed reports whether the item is still Watchman's to merge: its
// session or target is armed (checked first: an item that is not is
// superseded, never parked — WATCHMAN-04), and its round is still owed
// (roundOwed; a newer round, even one the owner opened and has not sent,
// supersedes it). park is set instead of a supersede (spec 2026-12-02 §6c,
// §6d) for a final item whose merge was called before its target moved to
// another folder (reasonFolderMoved; moved before any call it is superseded
// and the drive queues it again in the new folder), and for a round's item
// whose session is gone or being deleted (reasonSessionDeleted, one card
// where a silent supersede would be). The one exception: an item carrying a
// merge-call mark that is still owed goes on, so that merge is reconciled.
func (j *job) mergeOwed(ctx context.Context) (owed bool, park string, err error) {
	armed, err := j.t.d.DB.WatchmanItemArmed(j.it.SessionID, j.it.TargetID)
	if err != nil || !armed {
		return false, "", err
	}
	// Before the round: a merge already called on a target that moved parks
	// even when its approving round went stale meanwhile.
	if j.it.RefKind == "target" {
		moved, err := j.t.d.DB.WatchmanFinalFolderMoved(ctx, j.it.ID)
		if err != nil || moved {
			j.folderMoved = moved
			return false, parkIf(moved && isMergeMark(j.it.Error), reasonFolderMoved), err
		}
	}
	// A round's session that was purged (its rounds' session emptied) or is
	// being deleted is the owner's to hear about: parked at once — no PR
	// opened, no fix asked for — unless a merge was already called, which is
	// reconciled while the item is still owed.
	gone := false
	if j.it.RefKind == "round" && j.it.SessionID != 0 {
		if gone, err = j.t.sessionGone(ctx, j.it.SessionID); err != nil {
			return false, "", err
		}
	}
	if gone && !isMergeMark(j.it.Error) {
		return false, reasonSessionDeleted, nil
	}
	beforeRoundOwed()
	if owed, err = j.roundOwed(); err != nil || owed {
		return owed, "", err
	}
	if !gone && j.it.RefKind == "round" && j.it.SessionID != 0 {
		// A purge after the first read clears the round's session id, so
		// roundOwed says not owed: read again, or the item would be
		// superseded with no card for the deletion.
		if gone, err = j.t.sessionGone(ctx, j.it.SessionID); err != nil {
			return false, "", err
		}
	}
	return false, parkIf(gone, reasonSessionDeleted), nil
}

// beforeRoundOwed runs between mergeOwed's session read and its round read;
// tests use it to purge the session in between.
var beforeRoundOwed = func() {}

// roundOwed reports whether the round the item rests on — a round's item its
// own, an umbrella's final item the approving round it carries (none: not
// owed) — is still that session's newest round in any state, sent and
// approved.
func (j *job) roundOwed() (bool, error) {
	switch {
	case j.it.RefKind == "round":
		return j.t.roundStillApproved(j.it.WorkbenchID, j.it.SessionID, j.it.RefID)
	case j.it.RoundID == 0:
		// An umbrella's final item with no approving round: fail closed
		// (superseded); the drive step queues it again on a fresh Approve.
		return false, nil
	}
	r, err := j.t.d.DB.ReviewRoundByID(j.it.RoundID)
	if err != nil || r == nil || !r.SessionID.Valid {
		return false, err
	}
	return j.t.roundStillApproved(j.it.WorkbenchID, r.SessionID.Int64, r.ID)
}

// supersede is the outcome of an item mergeOwed says is not owed: a final
// item whose target moved to another folder carries rationaleFolderMoved, so
// the drive queues it again in the new folder (mayResume).
func (j *job) supersede() db.WatchmanOutcome {
	o := j.outcome(OutcomeSuperseded)
	if j.folderMoved {
		o.Rationale = rationaleFolderMoved
	}
	return o
}

// parkIf is reason when cond holds, else "".
func parkIf(cond bool, reason string) string {
	if cond {
		return reason
	}
	return ""
}

// sessionGone reports whether session id's row is gone (purged) or being
// deleted.
func (t *Twin) sessionGone(ctx context.Context, id int64) (bool, error) {
	at, err := t.d.DB.TerminalDeleteRequestedAt(ctx, id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return true, nil
	}
	return at != "", err
}

// roundStillApproved reports whether round is still session's newest round
// in any state, sent and approved.
func (t *Twin) roundStillApproved(workbenchID, sessionID, round int64) (bool, error) {
	last, err := t.d.DB.WatchmanLatestRound(workbenchID, sessionID)
	if err != nil {
		return false, err
	}
	return last != nil && last.ID == round && (last.Status == "sent" || last.Status == "delivered") &&
		last.Outcome == db.ReviewOutcomeApproved, nil
}

// workTarget is the target an item's work is for, whose parents hold its
// umbrella: the item's own, which it keeps when its session is unbound or moved
// meanwhile, else the one its session is on (0 = none). The gate (mergePlaceOf)
// and what the twin is told (watchmanMerges) both read it here.
func workTarget(d *db.DB, sessionID, targetID int64) (int64, error) {
	if targetID != 0 || sessionID == 0 {
		return targetID, nil
	}
	return d.SessionTicket(sessionID)
}

// mergePlaceOf reads where the item merges: the round's folder and the
// branch its Approve was for (the item's question; the round's branch when
// empty), or, for an umbrella's final item (ref target), the folder the item
// was queued for (its pinned workbench_folder_id, the home folder when NULL)
// and the target's branch; then the default branch and the umbrella above.
func (t *Twin) mergePlaceOf(ctx context.Context, it db.WatchmanItem) (mergePlace, error) {
	p := mergePlace{branch: strings.TrimSpace(it.Question), head: it.ApprovedHead}
	var start int64
	switch it.RefKind {
	case "round":
		r, err := t.d.DB.ReviewRoundByID(it.RefID)
		if err != nil {
			return p, err
		}
		if r == nil {
			return p, fmt.Errorf("review round %d is gone", it.RefID)
		}
		p.dir = r.FolderRoot
		if p.branch == "" {
			p.branch = r.Branch
		}
		if start, err = workTarget(t.d.DB, it.SessionID, it.TargetID); err != nil {
			return p, err
		}
	default: // "target": the umbrella's final merge
		tg, err := t.d.DB.GetTargetByID(int(it.RefID))
		if err != nil {
			return p, err
		}
		if p.branch == "" {
			p.branch = strings.TrimSpace(tg.Branch)
		}
		// The folder the item was queued for, never the target's current
		// one: mergeOwed's drift check alone decides a move (#2568 X2).
		if p.dir, err = t.itemFolder(ctx, it); err != nil {
			return p, err
		}
		start = it.RefID
	}
	if p.branch == "" {
		return p, errors.New("the merge item has no branch")
	}
	def, err := DefaultBranch(ctx, t.d.Run, p.dir)
	if err != nil {
		return p, ghErr(err)
	}
	p.def = def
	// Looked up anew for "Settle anyway" too: the owner's word is for the place
	// on his card, and the umbrella's target may have moved since. That pass
	// runs no git for a pair of folders an earlier one found to be one
	// repository; after a restart it does, and waits while git fails (fail).
	known := t.oneRepo
	if it.OwnerMergeAsk.Ask != "settle" {
		known = nil
	}
	p.umbrella, p.umbrellaTarget, err = umbrellaIn(ctx, t, p.dir, known, it.WorkbenchID, start, def)
	return p, err
}

// folderPair is an ancestor's folder and the checkout asked about.
type folderPair struct{ target, dir string }

// itemFolder is the checkout a merge item was queued for: its pinned
// workbench folder, else the workbench's home folder (the drift check's
// COALESCE rule, watchmanMergeFolderSQL).
func (t *Twin) itemFolder(ctx context.Context, it db.WatchmanItem) (string, error) {
	return t.folderPath(ctx, it.WorkbenchID, sql.NullInt64{Int64: it.WorkbenchFolderID, Valid: it.WorkbenchFolderID != 0})
}

// targetFolder is the checkout a target's work lives in: its folder, else
// the workbench's home folder.
func (t *Twin) targetFolder(ctx context.Context, workbenchID int64, tg *db.Target) (string, error) {
	return t.folderPath(ctx, workbenchID, tg.WorkbenchFolderID)
}

// folderPath is workbench folder id's path, the workbench's home folder's
// when id is NULL.
func (t *Twin) folderPath(ctx context.Context, workbenchID int64, id sql.NullInt64) (string, error) {
	if id.Valid {
		f, err := t.d.DB.WorkbenchFolderByID(ctx, id.Int64)
		if err != nil {
			return "", err
		}
		return f.FolderPath, nil
	}
	wb, err := t.d.DB.GetWorkbench(workbenchID)
	if err != nil {
		return "", err
	}
	return wb.FolderPath, nil
}

// UmbrellaIn walks up from target start, for work in checkout dir: the
// umbrella is the nearest ancestor's branch that is set and not a default
// branch (def); with none above, start's own such branch (a session on the
// umbrella's own target). It returns the branch and the target carrying it
// ("", 0 = none). An ancestor whose folder is another repository is passed
// over: this work cannot be merged into its branch (it then goes to a farther
// umbrella in its own repository, or by a pull request). read runs git, only
// for an ancestor whose folder is not dir itself.
func UmbrellaIn(ctx context.Context, d *db.DB, read RunFunc, dir string, workbenchID, start int64, def ...string) (string, int64, error) {
	return umbrellaIn(ctx, &Twin{d: TwinDeps{DB: d, ReadRun: read}}, dir, nil, workbenchID, start, def...)
}

// umbrellaIn is UmbrellaIn on t; pairs in known (nil = none) are one repository
// without asking git. What it finds goes into t.oneRepo.
func umbrellaIn(ctx context.Context, t *Twin, dir string, known map[folderPair]bool, workbenchID, start int64, def ...string) (string, int64, error) {
	d := t.d.DB
	takes := func(tg *db.Target) (bool, error) {
		folder, err := t.targetFolder(ctx, workbenchID, tg)
		if err != nil {
			return false, err
		}
		pair := folderPair{folder, dir}
		if known[pair] {
			return true, nil
		}
		same, err := t.sameRepo(ctx, folder, dir)
		if err != nil {
			return false, fmt.Errorf("%w: %w", errSameRepo, err)
		}
		if t.oneRepo != nil {
			t.oneRepo[pair] = same
		}
		return same, nil
	}
	var own string
	var ownID int64
	id := start
	for depth := 0; id != 0 && depth < maxUmbrellaDepth; depth++ {
		tg, err := d.GetTargetByID(int(id))
		if err != nil {
			return "", 0, err
		}
		if b := strings.TrimSpace(tg.Branch); b != "" && !slices.Contains(def, b) {
			if depth == 0 {
				own, ownID = b, id
			} else if ok, err := takes(tg); err != nil {
				return "", 0, err
			} else if ok {
				return b, id, nil
			}
		}
		id = tg.ParentID.Int64
	}
	return own, ownID, nil
}

// maxUmbrellaDepth bounds the walk up a target's parents.
const maxUmbrellaDepth = 64

// mergeIntoUmbrella checks a task branch is merged into its umbrella (the
// house flow merges it locally, with no PR): merged → done; not yet → wait
// up to mergeGrace after the Approve, then ask the agent to do it, or leave
// it to the owner when merging is his on this project. His "Settle anyway"
// closes the item on his word, with no check.
func (j *job) mergeIntoUmbrella(ctx context.Context, p mergePlace) {
	o := j.outcome(OutcomeMerged)
	o.Choice = fmt.Sprintf("%s into %s", p.branch, p.umbrella)
	if j.settlesUnchecked(p) {
		o.Rationale = db.WatchmanSettledByOwner
		j.finishMerge(ctx, p, o, intoUmbrella)
		return
	}
	in, err := j.inUmbrella(ctx, p)
	if err != nil {
		j.umbrellaFailed(ctx, p, err)
		return
	}
	if in {
		if j.it.OwnerMergeSince != nil {
			o.Rationale = db.WatchmanMergedByOwner
		}
		j.finishMerge(ctx, p, o, intoUmbrella)
		return
	}
	head, here, err := optionalRef(ctx, j.t.read, p.dir, "refs/heads/"+p.branch)
	if err != nil {
		j.fail(ctx, ghErr(err))
		return
	}
	if here && head != p.head {
		// Commits after the Approve: they go through a new review first,
		// never into the umbrella on this item's say-so.
		j.branchMoved(ctx, p)
		return
	}
	if here && j.now().Sub(j.it.CreatedAt) < mergeGrace {
		j.deferFor(mergeDefer)
		return
	}
	switch owner, ok := j.ownerMerges(); {
	case !ok:
	case owner:
		// A branch gone from here has not moved: the owner may delete it once
		// he merged it.
		j.stopForOwner(ctx, p, nil, "")
	case j.stopsForOwnerWrote(ctx, p, nil):
	case !here:
		j.fail(ctx, fmt.Errorf("reading the head of %s: no such local branch", p.branch))
	default:
		j.t.requestFix(ctx, j, p, notInUmbrellaLine(p.umbrella), head)
	}
}

// umbrellaFailed settles a failed umbrella check: an umbrella gone from
// origin parks (nothing will bring it back by waiting), anything else is a
// failed attempt.
func (j *job) umbrellaFailed(ctx context.Context, p mergePlace, err error) {
	if errors.Is(err, errRefGone) {
		j.park(ctx, fmt.Sprintf("the umbrella branch %s is gone from origin", p.umbrella))
		return
	}
	j.fail(ctx, err)
}

// inUmbrella fetches the umbrella and reports whether the approved head is in
// it: an ancestor, or its content is there (a squash, a rebase). A content
// check that cannot run (an older git) is logged and reads as not there.
func (j *job) inUmbrella(ctx context.Context, p mergePlace) (bool, error) {
	if err := j.t.d.Fetch(ctx, p.dir, p.umbrella); err != nil {
		return false, ghErr(err)
	}
	ref := "origin/" + p.umbrella
	in, err := IsAncestor(ctx, j.t.read, p.dir, p.head, ref)
	if err != nil || in {
		return in, ghErr(err)
	}
	in, err = landedByContent(ctx, j.t.read, p.dir, ref, p.head)
	if err != nil && ctx.Err() == nil {
		log.Printf("watchman twin: item %d: checking %s by content: %v", j.it.ID, p.branch, err)
		return false, nil
	}
	return in, ghErr(err)
}

// tipIsApproved reports whether the branch on GitHub (read through gh's
// authentication, in the repository the PR is opened against — no fetch,
// whose unattended form has no credentials for a private repository) is the
// approved head and, when the branch exists locally, its local tip too. A
// branch GitHub does not have cannot be opened: that error counts as a
// failed open; a read that did not reach GitHub is a GitHub failure.
func (j *job) tipIsApproved(ctx context.Context, p mergePlace) (bool, error) {
	run := j.t.d.Run
	remote, ok, err := RemoteBranchHead(ctx, run, p.dir, p.branch)
	if err != nil {
		return false, ghErr(err)
	}
	if !ok {
		return false, fmt.Errorf("%w: %s is not on GitHub", errPROpen, p.branch)
	}
	if remote != p.head {
		return false, nil
	}
	local, ok, err := optionalRef(ctx, j.t.read, p.dir, "refs/heads/"+p.branch)
	if err != nil {
		return false, ghErr(err)
	}
	return !ok || local == p.head, nil
}

// optionalRef reads ref in dir; ok false when it does not exist.
func optionalRef(ctx context.Context, run RunFunc, dir, ref string) (sha string, ok bool, err error) {
	out, err := run(ctx, dir, "git", "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		var ec interface{ ExitCode() int }
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("reading %s: %w", ref, err)
	}
	return strings.TrimSpace(string(out)), true, nil
}

// mergePR runs the PR steps: open it when the agent did not, wait for CI,
// ask for a fix on a conflict or red CI, then merge on the approved head, or
// leave the merge to the owner when it is his on this project.
func (j *job) mergePR(ctx context.Context, p mergePlace) {
	run := j.t.d.Run
	if n, ok := mergeMarkPR(j.it.Error); ok {
		j.reconcileCalled(ctx, p, n)
		return
	}
	pr, err := ReadPR(ctx, run, p.dir, p.branch)
	if err != nil {
		j.fail(ctx, ghErr(err))
		return
	}
	pr, moved := prFate(pr, p.head, j.it.CreatedAt)
	if moved {
		// Merged or closed on another head after the Approve: not this
		// item's to merge or reopen.
		j.branchMoved(ctx, p)
		return
	}
	age := j.now().Sub(j.it.CreatedAt)
	if pr == nil {
		j.openApprovedPR(ctx, p, age)
		return
	}
	switch pr.State {
	case "MERGED":
		j.finishMerged(ctx, p, pr, j.foundMergedRationale(ctx, p, pr))
		return
	case "CLOSED":
		j.park(ctx, reasonPRClosed)
		return
	}
	if pr.HeadOID != p.head {
		// New commits after the Approve go through a new review.
		j.branchMoved(ctx, p)
		return
	}
	if pr.BaseRef != p.def {
		j.park(ctx, wrongBaseReason(pr.BaseRef, p.def))
		return
	}
	// A PR whose earlier merge call was released on its close or on its
	// retarget is never merged (reopened or pointed back, it keeps its
	// number): only another PR of the branch may be. Checked before the
	// draft, conflict and CI handling, so no PR is readied and no fix is
	// asked for on a PR that can never end in a merge.
	if park, err := j.releasedCallOn(ctx, pr.Number); err != nil {
		j.fail(ctx, err)
		return
	} else if park != "" {
		j.park(ctx, park)
		return
	}
	if pr.IsDraft {
		j.waitOutDraft(ctx, p, pr, age)
		return
	}
	if isMergeMark(j.it.Error) {
		// A mark that names no PR: never call the merge again.
		j.park(ctx, reasonMergeStuck)
		return
	}
	if pr.Mergeable != "UNKNOWN" {
		delete(j.t.unknownSince, j.it.ID)
	}
	if pr.Mergeable == "CONFLICTING" {
		j.t.requestFix(ctx, j, p, conflictLine(pr.BaseRef), pr.HeadOID)
		return
	}
	state, failed := ClassifyChecks(pr.Checks)
	switch state {
	case CIPending:
		if age >= mergeWaitMax {
			j.parkUnlessOwner(ctx, reasonNoCI, ciDefer)
			return
		}
		j.deferFor(ciDefer)
		return
	case CINone:
		if age < mergeGrace {
			j.deferFor(ciDefer)
			return
		}
		// Watchman never merges without CI; the owner may.
		owner, ok := j.ownerMerges()
		if !ok {
			return
		}
		if !owner {
			j.park(ctx, reasonNoCI)
			return
		}
	case CIRed:
		j.t.requestFix(ctx, j, p, ciFailedReason(pr.Number, failed), pr.HeadOID)
		return
	case CIGreen:
	}
	park, wait, err := j.t.stillWanted(ctx, j.it, p, j.now())
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if park != "" {
		j.park(ctx, park)
		return
	}
	if wait {
		j.deferFor(relevanceDefer) // the relevance pass judges the task first
		return
	}
	if !j.stillToMerge(ctx, p) {
		return
	}
	owner, ok := j.ownerMerges()
	switch {
	case !ok:
		return
	case owner:
		j.stopPRForOwner(ctx, p, pr, "")
		return
	case state == CINone: // the setting changed since the CI check
		j.park(ctx, reasonNoCI)
		return
	}
	// What the owner wrote since the approval, in any session of the work. The
	// read may take a while, so all of the above is asked once more behind it; the
	// setting and the arming also as the call is marked.
	if j.stopsForOwnerWrote(ctx, p, pr) || !j.stillToMerge(ctx, p) {
		return
	}
	j.callMerge(ctx, p, pr)
}

// stillToMerge is asked right before the merge: the GitHub reads, the wait for
// the relevance pass and the read of the owner's lines take time. False: the item
// was settled.
func (j *job) stillToMerge(ctx context.Context, p mergePlace) bool {
	// The arming once more (WATCHMAN-04).
	owed, park, err := j.mergeOwed(ctx)
	switch {
	case err != nil:
		j.fail(ctx, err)
		return false
	case park != "":
		j.park(ctx, park)
		return false
	case !owed:
		j.finishMerge(ctx, p, j.supersede(), "")
		return false
	}
	// The session's target too: bound to another meanwhile, the work may go
	// into another branch. The next pass reads the place anew.
	if now, err := db.HelperTarget(ctx, j.t.d.DB, j.it.SessionID, j.it.TargetID); err != nil {
		j.fail(ctx, err)
		return false
	} else if now != j.it.TargetID {
		j.release()
		return false
	}
	// And the owner's word on the task.
	if park, err := j.t.ownerWord(ctx, j.it, p); err != nil {
		j.fail(ctx, err)
		return false
	} else if park != "" {
		j.park(ctx, park)
		return false
	}
	// The umbrella's leaves: one reopened meanwhile keeps the umbrella out of
	// main.
	if p.mergeCase() == caseUmbrella {
		open, err := j.unfinishedBesidesMine(ctx, p)
		if err != nil {
			j.fail(ctx, err)
			return false
		}
		if open > 0 {
			j.finishMerge(ctx, p, j.outcome(OutcomeDeferredToEnd), intoUmbrella)
			return false
		}
	}
	return true
}

// callMerge marks the item and merges pr on the approved head, the last step
// of mergePR once every gate has passed, then settles what GitHub answered.
func (j *job) callMerge(ctx context.Context, p mergePlace, pr *PRInfo) {
	run := j.t.d.Run
	beforeMergeCall()
	// Marked first, so a pass after a restart knows this merge was Watchman's.
	// The mark reads the arming and the setting again in its transaction.
	mark := mergeMark(pr.Number, j.now())
	marked, err := j.t.d.DB.NoteWatchmanMergeCall(j.it.ID, j.lease, mark, p.mergeCase().allowedModes())
	if err == nil && marked == db.MergeCallRefused {
		j.stopPRForOwner(ctx, p, pr, "")
		return
	}
	if err == nil && marked == db.MergeCallTakenBack {
		j.finishMerge(ctx, p, j.supersede(), "")
		return
	}
	if err == nil && marked == db.MergeCallLeaseLost {
		err = errLeaseLost
	}
	if err != nil {
		log.Printf("watchman twin: item %d: marking the merge: %v", j.it.ID, err)
		return
	}
	j.it.Error, j.it.OwnerMergeSince = mark, nil // as the mark's write left them
	if err := MergePR(ctx, run, p.dir, pr.Number, p.head); err != nil {
		if j.parent.Err() != nil {
			j.release()
			return
		}
		j.mergeFailed(ctx, p, pr.Number, err)
		return
	}
	after, err := ReadPRNumber(ctx, run, p.dir, pr.Number)
	if err != nil || after.State != "MERGED" {
		// Merged but not read back, or queued by GitHub (a merge queue): the
		// next pass reads it; leaves stay as they are until it is MERGED.
		if err != nil {
			log.Printf("watchman twin: item %d: reading PR #%d after the merge: %v", j.it.ID, pr.Number, err)
		}
		j.deferFor(ciDefer)
		return
	}
	j.finishMerged(ctx, p, after, mergeCommit(ctx, run, p.dir, after.Number))
}

// openApprovedPR opens the PR the agent did not, once its time to do so is
// over.
func (j *job) openApprovedPR(ctx context.Context, p mergePlace, age time.Duration) {
	run := j.t.d.Run
	if age < mergeGrace && j.it.RefKind != "target" {
		// The agent's time to open it; nobody else opens the umbrella's
		// final PR, so the drive step's final item opens it at once.
		j.deferFor(mergeDefer)
		return
	}
	// A helper's work may have landed with its parent's, the branch gone.
	switch work, err := j.leftByParent(ctx, p); {
	case work == workUnread:
		// Not known is not landed: the approved tip, read through gh, decides.
		log.Printf("watchman twin: item %d: whether the helper's work landed: %s", j.it.ID, loggedFailure(err))
	case err != nil:
		j.fail(ctx, err)
		return
	case work == workLanding:
		j.deferFor(mergeDefer)
		return
	case work == workLanded:
		j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
		return
	}
	// Open only the approved head: never a tip the review did not see,
	// on origin (what gh opens) nor locally (when the branch is here).
	same, err := j.tipIsApproved(ctx, p)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if !same {
		j.branchMoved(ctx, p)
		return
	}
	msg, err := CommitMessage(ctx, run, p.dir, p.head)
	if err != nil {
		j.fail(ctx, ghErr(err))
		return
	}
	title, body := PRText(msg, p.branch)
	n, err := CreatePR(ctx, run, p.dir, p.branch, p.def, title, body)
	if err != nil {
		j.fail(ctx, fmt.Errorf("%w: %w", errPROpen, err))
		return
	}
	log.Printf("watchman twin: item %d: opened PR #%d of %s", j.it.ID, n, p.branch)
	j.deferFor(ciDefer) // CI starts on the new PR
}

// waitOutDraft readies the umbrella's own draft PR; another draft is the
// agent's to ready.
func (j *job) waitOutDraft(ctx context.Context, p mergePlace, pr *PRInfo, age time.Duration) {
	switch {
	case p.mergeCase() == caseUmbrella:
		if err := ReadyPR(ctx, j.t.d.Run, p.dir, pr.Number); err != nil {
			j.fail(ctx, fmt.Errorf("%w: %w", errPROpen, err))
			return
		}
		// CI is read again on a fresh pass, never from the draft's rollup.
		j.deferFor(ciDefer)
	case age >= mergeWaitMax:
		j.parkUnlessOwner(ctx, reasonPROpenFailed, mergeDefer)
	default:
		j.deferFor(mergeDefer)
	}
}

// mergeFailed settles a gh pr merge that failed: the PR is read again — it
// merged after all (MERGED on the approved head) → merged; its head moved →
// superseded (a new review); still OPEN after GitHub's explicit refusal →
// parked with GitHub's message, the mark cleared; still OPEN after any other
// failure → the mark kept and the PR reconciled by its number on later
// passes; CLOSED → parked, the mark kept.
func (j *job) mergeFailed(ctx context.Context, p mergePlace, n int, mergeErr error) {
	again, err := ReadPRNumber(ctx, j.t.d.Run, p.dir, n)
	if err != nil {
		// Unknown whether GitHub merged it: a bounded retry (the mark kept),
		// and the next pass reads the PR by its number.
		j.fail(ctx, ghErr(gitErrorf("reading the PR after a failed merge (%s): %w", logredact.Text(ghMessage(mergeErr)), err)))
		return
	}
	switch {
	case again.State == "MERGED" && again.HeadOID == p.head:
		j.finishMerged(ctx, p, again, mergeCommit(ctx, j.t.d.Run, p.dir, again.Number))
		return
	case again.HeadOID != p.head:
		j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
		return
	case again.State == "OPEN" && !mergeRefused(mergeErr):
		// Not an explicit refusal (a transport error, a cut call): GitHub
		// may still merge it. The mark stays and PR n is reconciled by its
		// number, never merged again.
		log.Printf("watchman twin: item %d: gh pr merge %d failed: %s (%s)", j.it.ID, n,
			logredact.Class(mergeErr), logredact.Body([]byte(ghMessage(mergeErr))))
		j.deferFor(ciDefer)
		return
	case again.State == "OPEN":
		// GitHub refused and nothing merged: the mark goes, so a later hand
		// merge by the owner stays his decision (WATCHMAN-03).
		j.it.Error = ""
	}
	j.park(ctx, mergeRefusedPrefix+ghMessage(mergeErr))
}

// refusalMarks are what gh pr merge prints when GitHub explicitly refuses a
// merge (lower case): the PR is not mergeable, a rule or protection forbids
// it, checks or reviews are missing, the head moved under
// --match-head-commit, or the caller is not allowed to merge.
var refusalMarks = []string{
	"not mergeable",
	"merge conflict",
	"required status check",
	"approving review",
	"review required",
	"changes requested",
	"protected branch",
	"branch protection",
	"repository rule",
	"base branch policy",
	"merge commits are not allowed",
	"head branch was modified",
	// The caller may not merge: an authorization denial is GitHub's answer
	// too, never a transport failure.
	"resource not accessible",
	"http 403",
	"admin rights",
	"not authorized",
	"permission",
}

// mergeRefused reports a gh pr merge failure that is GitHub's explicit
// refusal; anything else (a network error, a timeout, an unknown message)
// leaves open whether the merge happened.
func mergeRefused(err error) bool {
	out := strings.ToLower(commandOutput(err))
	for _, m := range refusalMarks {
		if strings.Contains(out, m) {
			return true
		}
	}
	return false
}

// reconcileCalled settles an item whose merge was already called on PR n:
// that PR is read by its number (a replacement PR on the branch is never
// taken for it). MERGED on the approved head → merged, Watchman's; another
// head → superseded; CLOSED → parked; OPEN on the head but into another
// base → parked at once; still OPEN on the head into its base → waits (a
// merge queue, or a call cut short) up to mergeWaitMax after the call, never
// calling the merge again.
func (j *job) reconcileCalled(ctx context.Context, p mergePlace, n int) {
	pr, err := ReadPRNumber(ctx, j.t.d.Run, p.dir, n)
	if err != nil {
		j.fail(ctx, ghErr(err))
		return
	}
	switch {
	case pr.HeadOID != p.head:
		j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
	case pr.State == "MERGED":
		j.finishMerged(ctx, p, pr, mergeCommit(ctx, j.t.d.Run, p.dir, pr.Number))
	case pr.State == "CLOSED":
		j.park(ctx, reasonPRClosed)
	case pr.BaseRef != p.def:
		// Retargeted after the call: never waited on into another base.
		j.park(ctx, wrongBaseReason(pr.BaseRef, p.def))
	default:
		called, ok := mergeMarkTime(j.it.Error)
		if !ok || j.now().Sub(called) >= mergeWaitMax {
			j.park(ctx, reasonMergeStuck)
			return
		}
		j.deferFor(ciDefer)
	}
}

// reconcileOtherCall settles the umbrella's merge call made by another item
// (other, its mark naming the PR) before this item may call one. other
// still open and armed → it reconciles itself, this one waits; other taken
// back (never leased again) or done → its PR is read by number, never merged
// here: MERGED → other settled merged with its own board moves (Watchman's
// merge when it landed other's approved head) and this item goes on next
// pass; CLOSED → other settled parked on the close (that PR is never merged;
// a new PR of the branch may be) and this item goes on next pass, where a PR
// closed on its own head parks it; still OPEN → waits up to mergeWaitMax
// after that call, then parks (one card).
func (j *job) reconcileOtherCall(ctx context.Context, p mergePlace, other db.WatchmanItem) {
	if other.State != "done" {
		armed, err := j.t.d.DB.WatchmanItemArmed(other.SessionID, other.TargetID)
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if armed {
			j.deferFor(ciDefer)
			return
		}
	}
	n, ok := mergeMarkPR(other.Error)
	if !ok {
		j.park(ctx, reasonMergeStuck)
		return
	}
	pr, err := ReadPRNumber(ctx, j.t.d.Run, p.dir, n)
	if err != nil {
		j.fail(ctx, ghErr(err))
		return
	}
	switch pr.State {
	case "MERGED":
		if err := j.t.settleOtherMerged(ctx, p, other, pr, j.now()); err != nil {
			j.fail(ctx, err)
			return
		}
		j.deferFor(ciDefer)
	case "CLOSED":
		if err := j.t.d.DB.WithTx(func(tx *sql.Tx) error {
			_, err := db.SettleWatchmanMergeClosedTx(ctx, tx, other.ID, j.now())
			return err
		}); err != nil {
			j.fail(ctx, err)
			return
		}
		j.deferFor(ciDefer)
	default:
		called, ok := mergeMarkTime(other.Error)
		if !ok || j.now().Sub(called) >= mergeWaitMax {
			j.park(ctx, reasonMergeStuck)
			return
		}
		j.deferFor(ciDefer)
	}
}

// releasedCallOn reads whether a merge call on PR n of this item's branch
// was released on that PR (db.WatchmanReleasedMergeCalls), as the reason
// this item parks for: reasonPRClosed when that call settled on the PR's
// close, reasonEarlierMergeCall when on its retarget; "" when none was.
func (j *job) releasedCallOn(ctx context.Context, n int) (string, error) {
	released, err := j.t.d.DB.WatchmanReleasedMergeCalls(ctx, j.it.ID)
	if err != nil {
		return "", err
	}
	for _, c := range released {
		if m, ok := mergeMarkPR(c.Error); ok && m == n {
			if c.ParkReason == reasonPRClosed {
				return reasonPRClosed, nil
			}
			return reasonEarlierMergeCall, nil
		}
	}
	return "", nil
}

// settleOtherMerged records merge item other merged by PR pr (read MERGED by
// the number its merge call named) together with the board moves of the
// leaves that PR covers — other's session's own leaves on the branch, to the
// column of the base it landed in (p is this item's place: the same branch
// and folder, read from the checkout that read the PR) — in one
// transaction. The umbrella's Complete leaves are not swept here: whether
// that PR covered them is not known; the umbrella's own landing moves them.
// The moves are written only while other's session or target is still armed
// (re-read in the transaction); a Take back leaves the board alone and
// records the merge only. A settle that matches no row (it reads merged
// already, or a live pass holds it) writes nothing.
func (t *Twin) settleOtherMerged(ctx context.Context, p mergePlace, other db.WatchmanItem, pr *PRInfo, now time.Time) error {
	rationale := mergedBySomeoneElse
	if pr.HeadOID == other.ApprovedHead {
		rationale = mergeCommit(ctx, t.d.Run, p.dir, pr.Number)
	}
	armed, err := t.d.DB.WatchmanItemArmed(other.SessionID, other.TargetID)
	if err != nil {
		return err
	}
	var moves []leafMove
	if armed {
		into := intoMain
		if pr.BaseRef != p.def {
			into = intoUmbrella
		}
		if moves, err = t.sessionLeafMoves(ctx, other, p.branch, into); err != nil {
			return fmt.Errorf("reading the leaves merge item %d closes: %w", other.ID, err)
		}
	}
	err = t.d.DB.WithTx(func(tx *sql.Tx) error {
		ok, err := db.SettleWatchmanMergedTx(ctx, tx, other.ID, fmt.Sprintf("PR #%d into %s", pr.Number, pr.BaseRef), rationale, now)
		if err != nil || !ok || len(moves) == 0 {
			return err
		}
		if armed, err := db.WatchmanItemArmedTx(tx, other.SessionID, other.TargetID); err != nil || !armed {
			return err
		}
		for _, m := range moves {
			if _, err := db.CloseTargetIfTx(tx, m.id, m.from, 0, "done", m.column); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		t.wake()
	}
	return err
}

// prFate sorts the PR read for an item approved at head and created at
// since: an open PR, or one merged or closed on head, is the item's (cur);
// one merged or closed on another head is history when that happened
// before since (an older PR of a reused branch: cur nil, as with no PR), and
// moved when it happened after (someone ended it on newer commits: the item
// is superseded).
func prFate(pr *PRInfo, head string, since time.Time) (cur *PRInfo, moved bool) {
	if pr == nil || pr.State == "OPEN" || pr.HeadOID == head {
		return pr, false
	}
	ended, err := time.Parse(time.RFC3339, pr.EndedAt)
	if err == nil && !ended.Before(since) {
		return nil, true
	}
	return nil, false
}

// finishMerged finishes the item merged with the PR it reads as MERGED;
// rationale is foundMergedRationale's or the merge commit. Only the PR cases
// (no umbrella, the umbrella's final PR) come here, and both merge into the
// default branch: a PR merged into another base (retargeted, then merged by
// the owner) parks the item — a terminal cause, never requeued on the same
// head, so the drive step does not read the same MERGED PR again and again.
func (j *job) finishMerged(ctx context.Context, p mergePlace, pr *PRInfo, rationale string) {
	if pr.BaseRef != p.def {
		j.park(ctx, mergedElsewhereReason(pr.BaseRef, p.def))
		return
	}
	o := j.outcome(OutcomeMerged)
	o.Choice = fmt.Sprintf("PR #%d into %s", pr.Number, pr.BaseRef)
	o.Rationale = rationale
	j.finishMerge(ctx, p, o, intoMain)
}

// foundMergedRationale is the rationale of a PR found MERGED: the merge
// commit when this item's own merge call ran (its mark survives a restart)
// and the PR merged the approved head; the owner's when the item was waiting
// for his merge, or only he could make it since he wrote (its card is down while
// CI runs again); else mergedBySomeoneElse.
func (j *job) foundMergedRationale(ctx context.Context, p mergePlace, pr *PRInfo) string {
	if n, ok := mergeMarkPR(j.it.Error); ok && n == pr.Number && pr.HeadOID == p.head {
		return mergeCommit(ctx, j.t.d.Run, p.dir, pr.Number)
	}
	if j.it.OwnerMergeSince != nil || j.ownerWroteStops() {
		return db.WatchmanMergedByOwner
	}
	return mergedBySomeoneElse
}

// ghErr marks err as a failure of gh or git (GitHub or the network): its
// last attempt parks reasonGitHubDown. nil stays nil.
func ghErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errGitHub, err)
}

// ciFailedReason names the failed checks of PR n and their URLs.
func ciFailedReason(n int, failed []Check) string {
	names := make([]string, 0, len(failed))
	for _, c := range failed {
		s := c.Name
		if c.URL != "" {
			s += " (" + c.URL + ")"
		}
		names = append(names, s)
	}
	return watchman.Clip(fmt.Sprintf("CI failed on PR #%d: %s.", n, strings.Join(names, ", ")), errorTextLimit)
}

// waitFix is a pass over an item waiting for the agent's fix: the head moved
// → superseded (the fix goes through a new review); the work landed
// meanwhile → merged; past fixWaitMax → parked; else it waits on. (The fix
// request cap is checked when a fix is asked for, across the branch's items.)
func (j *job) waitFix(ctx context.Context, p mergePlace) {
	run := j.t.d.Run
	if p.mergeCase() == caseTaskUnderUmbrella {
		in, err := j.inUmbrella(ctx, p)
		if err != nil {
			j.umbrellaFailed(ctx, p, err)
			return
		}
		if in {
			o := j.outcome(OutcomeMerged)
			o.Choice = fmt.Sprintf("%s into %s", p.branch, p.umbrella)
			j.finishMerge(ctx, p, o, intoUmbrella)
			return
		}
		head, err := localHead(ctx, j.t.read, p.dir, p.branch)
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if head != j.it.FixHead {
			j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
			return
		}
	} else {
		pr, err := ReadPR(ctx, run, p.dir, p.branch)
		if err != nil {
			j.fail(ctx, ghErr(err))
			return
		}
		pr, moved := prFate(pr, j.it.FixHead, j.it.CreatedAt)
		switch {
		case moved:
			j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
			return
		case pr == nil:
		case pr.State == "MERGED":
			j.finishMerged(ctx, p, pr, j.foundMergedRationale(ctx, p, pr))
			return
		case pr.State == "CLOSED":
			j.park(ctx, reasonPRClosed)
			return
		case pr.HeadOID != j.it.FixHead:
			j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
			return
		}
	}
	if isMergeRequest(j.it.FixReason) {
		// Neither parked nor asked again while the setting cannot be read; one
		// that became the owner's by it during this pass is judged by the next.
		switch owner, ok := j.ownerMerges(); {
		case !ok:
			return
		case owner:
			j.release()
			return
		}
		if j.stopsForOwnerWrote(ctx, p, nil) {
			return
		}
	}
	awaits := j.fixAwaitsAgent(ctx)
	asked := j.it.CreatedAt
	if j.it.FixRequestedAt != nil {
		asked = *j.it.FixRequestedAt
	}
	// A fix session a retry started since then has its own wait.
	if j.it.TargetID != 0 {
		made, at, err := j.t.d.DB.WatchmanFixStartMade(j.it.TargetID, j.it.ID, asked)
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if made {
			asked = at
		}
	}
	if j.now().Sub(asked) >= fixWaitMax && !awaits {
		reason := j.it.FixReason
		if isFixWait(j.it.Error) {
			reason = j.it.Error // the latest retry had no place, or a session held it
		}
		j.park(ctx, fixParkPrefix+reason)
		return
	}
	// A fix session whose start failed is tried again (the start path spaces
	// the tries and ends them on the third failure). The latest retry's
	// place error, or the session that held its checkout, is kept in the
	// item's error for the park above (fix_reason stays the prompt,
	// fix_requested_at the deadline); a retry that got past its place drops it.
	errText := j.it.Error
	if j.it.TargetID != 0 {
		n, _, _, err := j.t.d.DB.WatchmanFailedStarts(j.it.TargetID, db.WatchmanStartFix, j.it.ID, j.now().Add(-startWindow))
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if n > 0 {
			_, err := j.t.startFixSession(ctx, j, p, j.it.FixReason)
			if errors.Is(err, errStartUnwanted) {
				return
			}
			if err != nil {
				log.Printf("watchman twin: item %d: %v", j.it.ID, err)
			}
			if wait := fixWaitText(p.branch, err); !isMergeMark(errText) && (wait != "" || isFixWait(errText)) {
				errText = wait
			}
		}
	}
	j.rewaitFix(errText)
}

// rewaitFix puts the item back to wait for the fix it already recorded, for
// mergeDefer, its error set to errText. A failed write leaves the item deciding; the next lease finds
// its fix_head and waits again, typing nothing.
func (j *job) rewaitFix(errText string) {
	notBefore := j.now().Add(mergeDefer)
	ok, err := j.t.d.DB.RewaitFixWatchmanItem(j.it.ID, j.lease, notBefore, errText, j.it.OwnerMergeAsk, j.now())
	switch {
	case err != nil:
		log.Printf("watchman twin: %v", err)
	case !ok:
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
	default:
		j.t.wakeAt(notBefore)
	}
}

// requestFix asks the agent to fix the PR (or the umbrella merge) at head and
// then waits for the head to move. The line goes into the session when it is
// live, at most once per head (deliverFix); when no session can take it
// (none live, or one this host cannot type into) a fix session is started on
// the item's target through the capped start path, its first prompt the
// reason and the fix suffix. With
// maxFixRequests already asked on the branch since it last merged (counted
// across its merge items), or no target to start on, it parks "the PR could
// not be fixed: <reason>". A start that is refused at the daily cap or fails
// its third try is settled by the start path itself (card, superseded or
// parked item); a request it leaves open waits as usual, and waitFix retries
// a failed start.
func (t *Twin) requestFix(ctx context.Context, j *job, p mergePlace, reason, head string) {
	asked, err := t.d.DB.WatchmanBranchFixRequests(ctx, j.it.ID)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if asked >= maxFixRequests {
		j.park(ctx, fixParkPrefix+reason)
		return
	}
	// A merge item is one request cycle (a pushed head supersedes it and the
	// new review queues a new item; a requeued final item is stamped with a
	// new created_at), so its own refusals and starts since this cycle
	// began are this request's — never an earlier cycle's fix start, nor one
	// from before a dropped request was taken back (fix_requested_at).
	awaits := j.fixAwaitsAgent(ctx)
	since := j.it.CreatedAt
	if j.it.FixRequestedAt != nil {
		since = *j.it.FixRequestedAt
	}
	// Nor one from before the merge was left to the owner: he gave it back, so
	// this is a new request.
	if s := j.it.OwnerMergeSince; s != nil && s.After(since) {
		since = *s
	}
	requestedAt := j.now()
	delivered := false
	if j.it.TargetID != 0 {
		// A fix session already started for this request takes the place of
		// any delivery and of the refusal deadline (the crash fell between the
		// start and the wait); the wait counts from that start.
		made, at, err := t.d.DB.WatchmanFixStartMade(j.it.TargetID, j.it.ID, since)
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if made {
			delivered, requestedAt = true, at
		}
	}
	// Without a start, a refusal on earlier passes ends like a wait that never
	// saw a push — naming the place error, or the session in the fix's
	// checkout, when the last refusal was one.
	if !delivered && j.it.FixRequestedAt != nil && j.now().Sub(since) >= fixWaitMax && !awaits {
		if isFixWait(j.it.FixReason) {
			reason = j.it.FixReason
		}
		j.park(ctx, fixParkPrefix+reason)
		return
	}
	if !delivered {
		to := []int64{j.it.SessionID}
		if isMergeRequest(reason) {
			// Asked again after the owner gave the merge back: the session
			// started for the first request may be the live one, and while it
			// is no other is started.
			started, err := t.d.DB.WatchmanFixSession(j.it.ID)
			if err != nil {
				j.fail(ctx, err)
				return
			}
			if started != 0 && j.sessionArmed(started) {
				to = append(to, started)
			}
		}
		for _, session := range to {
			if session == 0 {
				continue
			}
			if typed := t.deliverFix(ctx, j, p, session, reason, head); typed != fixNotTyped {
				if typed == fixTyped {
					j.rewaitFix(j.it.Error) // the note counted the request and holds its head
				}
				return
			}
		}
	}
	if !delivered && !t.fixStartReady(ctx, j, p, reason) {
		return
	}
	notBefore := j.now().Add(mergeDefer)
	ok, err := t.d.DB.WaitFixWatchmanItem(j.it.ID, j.lease, notBefore, reason, head, requestedAt, j.it.OwnerMergeAsk, j.now())
	switch {
	case err != nil:
		log.Printf("watchman twin: %v", err)
	case !ok:
		// Stale lease: the start path may have settled the item already (cap
		// card, third failed start), or the lease was lost; nothing to do.
		log.Printf("watchman twin: item %d: lease lost or already finished, nothing written", j.it.ID)
	default:
		t.wakeAt(notBefore)
	}
}

// fixAwaitsAgent reports whether the item's fix waits for the owner to set
// another default agent (its refusal card, not closed by him): the 6 h
// deadline does not end that wait. Once the check lets the default agent
// start, the wait is over whatever else blocks the fix: the card is closed
// and the deadline counts from now. What cannot be read or written counts as
// still waiting: the next pass asks again.
func (j *job) fixAwaitsAgent(ctx context.Context) bool {
	open, err := j.t.d.DB.WatchmanFixRefusalOpen(ctx, j.it.ID)
	if err == nil && open && j.t.d.CheckAgent != nil && j.t.d.CheckAgent(ctx, "") == nil {
		now := j.now()
		var ok bool
		if ok, err = j.t.d.DB.RestartWatchmanFixDeadline(ctx, j.it.ID, j.it.TargetID, j.lease, now); ok {
			j.it.FixRequestedAt = &now
		}
		open = false // else the owner closed the card since the read, or the lease is gone
	}
	if err != nil {
		log.Printf("watchman twin: %v", err)
	}
	return open || err != nil
}

// What deliverFix did with the fix line.
type fixDelivery int

const (
	// fixNotTyped: no live session took it; the caller starts a fix session.
	fixNotTyped fixDelivery = iota
	// fixTyped: typed, submitted or held for the session; the caller waits.
	fixTyped
	// fixSettled: nothing more for the caller (parked, released, or the note could not
	// be written or taken back: logged, the item left deciding until its
	// lease runs out).
	fixSettled
)

// deliverFix types the fix line into session, at most once per
// head (spec 2026-12-02 §6a): the request is noted under the lease first
// (NoteFixRequestWatchmanItem), so a pass that leases the item again — the
// wait's write failed, or the daemon died after the note — finds fix_head
// set and goes to the wait instead of typing the line again; a line lost in
// such a crash ends in the wait's 6 h park. A note that cannot be written,
// or a stale lease, types nothing. When nothing was typed the note is taken
// back (UnnoteFixRequestWatchmanItem), so the request is decided afresh: a
// fix session started, or, for a live session this host cannot type into
// (a second session could work in its checkout), parked. A
// delivery whose host failed mid-way may have typed it: the note stays. So it
// does when the last check before typing refused the line (fixStillOurs): the
// next pass takes it back.
func (t *Twin) deliverFix(ctx context.Context, j *job, p mergePlace, session int64, reason, head string) fixDelivery {
	at := j.now().Truncate(time.Second) // as stored
	if ok, err := t.d.DB.NoteFixRequestWatchmanItem(j.it.ID, j.lease, reason, head, at); err != nil || !ok {
		if err == nil {
			err = errLeaseLost
		}
		log.Printf("watchman twin: item %d: noting the fix request, nothing typed: %v", j.it.ID, err)
		return fixSettled
	}
	res, unsure := t.d.Answerer.DeliverLineUnsure(ctx, session, fixLine(reason, p.branch), j.fixStillOurs(session, reason, head, at))
	switch {
	case res == askanswer.DeliverySubmitted, res == askanswer.DeliveryTyped, res == askanswer.DeliveryHeld:
		return fixTyped
	case unsure:
		// The host failed mid-delivery: the line may be in the session. The
		// note stays, so it is never typed again; the wait parks after 6 h.
		log.Printf("watchman twin: item %d: the fix line may have been typed; waiting on it", j.it.ID)
		return fixTyped
	case res == askanswer.DeliveryDropped:
		if j.parent.Err() != nil {
			// The worker stops, which may have cut the read of the owner's lines:
			// fixDropped ends with it, and the note would read as a typed line.
			if _, err := t.d.DB.UnnoteFixRequestWatchmanItem(j.it.ID, j.lease, &at); err != nil {
				log.Printf("watchman twin: item %d: taking back the fix request: %v", j.it.ID, err)
			}
		}
		j.release()
		return fixSettled
	}
	prev := j.it.FixRequestedAt
	if j.it.OwnerMergeSince != nil {
		prev = &at // the note dropped the marker that kept older starts out
	}
	if ok, err := t.d.DB.UnnoteFixRequestWatchmanItem(j.it.ID, j.lease, prev); err != nil || !ok {
		if err == nil {
			err = errLeaseLost
		}
		// Left noted: the next lease waits on it and parks after fixWaitMax.
		log.Printf("watchman twin: item %d: taking back the fix request: %v", j.it.ID, err)
		return fixSettled
	}
	if res == askanswer.DeliveryCannotType {
		j.park(ctx, fixParkPrefix+reason)
		return fixSettled
	}
	return fixNotTyped
}

// fixStartReady starts a fix session for the item and reports whether the
// caller records the wait: a fix session started now, or a start that failed
// with tries left (waitFix tries again). False when the item was settled
// here: parked (no target to start on, target not armed at its own scope),
// settled by the start path (cap card, third failed start), deferred (a start
// that is refused for now), failed, or left to the owner meanwhile.
func (t *Twin) fixStartReady(ctx context.Context, j *job, p mergePlace, reason string) bool {
	if j.it.TargetID == 0 {
		j.park(ctx, fixParkPrefix+reason)
		return false
	}
	armed, err := t.d.DB.WatchmanStartArmed(0, j.it.TargetID)
	if err != nil {
		j.fail(ctx, err)
		return false
	}
	if !armed {
		// Automatic starts need the target armed (a session armed alone gets
		// none); a target taken back meanwhile is dropped by the next lease.
		itemArmed, err := t.d.DB.WatchmanItemArmed(j.it.SessionID, j.it.TargetID)
		switch {
		case err != nil:
			j.fail(ctx, err)
		case itemArmed:
			j.park(ctx, fixParkPrefix+reason)
		default:
			j.deferFor(StartRetryAfter)
		}
		return false
	}
	started, err := t.startFixSession(ctx, j, p, reason)
	deferReason := reason
	switch {
	case started:
		if err != nil {
			log.Printf("watchman twin: item %d: %v", j.it.ID, err)
		}
		return true
	case errors.Is(err, errStartUnwanted):
		return false
	case fixWaitText(p.branch, err) != "":
		// No place on the branch now (the worktree list, the fetch or the
		// worktree failed), or another session holds the checkout: asked again
		// like a refused start, nothing spent; the refusal's reason is that
		// error, which the 6 h park shows.
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
		deferReason = fixWaitText(p.branch, err)
	case err != nil:
		// A failed start with tries left is retried by waitFix; an error before
		// any start was claimed is the item's own failure.
		n, _, _, qerr := t.d.DB.WatchmanFailedStarts(j.it.TargetID, db.WatchmanStartFix, j.it.ID, j.now().Add(-startWindow))
		if qerr != nil || n == 0 {
			j.fail(ctx, errors.Join(err, qerr))
			return false
		}
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
		return true
	}
	// Nothing started and nothing failed: the start path settled the item
	// (cap card, disarm) or refused for now (the goal's live sessions at the
	// limit, a session in the fix's checkout, a start under way, a default
	// agent nothing guards: that one has its card). A settled item has no
	// lease left, so the defer writes nothing; a refused one is asked again,
	// its 6 h counting from the first refusal.
	now := j.now()
	notBefore := now.Add(StartRetryAfter)
	switch ok, err := t.d.DB.DeferFixStartWatchmanItem(j.it.ID, j.lease, notBefore, deferReason, now, j.it.OwnerMergeAsk, now); {
	case err != nil:
		log.Printf("watchman twin: %v", err)
	case ok:
		t.wakeAt(notBefore)
	}
	return false
}

// startFixSession starts a fix session on the item's target for reason, in
// the item's place, of the item's agent (fixAgent). Its first prompt is fixLine,
// as in a live session: without that prefix it would read as the owner's words in
// a session of the work, and stop this very merge. A session that is to make
// the merge is started only while the merge is still Watchman's
// (mergeStillOurs).
func (t *Twin) startFixSession(ctx context.Context, j *job, p mergePlace, reason string) (bool, error) {
	r := StartReq{WorkbenchID: j.it.WorkbenchID, TargetID: j.it.TargetID, ItemID: j.it.ID,
		Cause: db.WatchmanStartFix, Brief: fixLine(reason, p.branch), CapCause: reason, FailPark: fixParkPrefix + reason}
	if isMergeRequest(reason) {
		r.Wanted = func() bool { return j.mergeStillOurs(ctx) }
	}
	// The agent comes first: canStart asks whether it may be started at all.
	if err := t.fixAgent(j.it, &r); err != nil {
		return false, err
	}
	// A start the start path would refuse anyway makes no worktree.
	if ok, err := t.canStart(ctx, r); err != nil || !ok {
		return false, err
	}
	// On the item's branch itself: in the checkout that has it checked out,
	// else in a worktree made for it; a failure is errPlaceDeferred.
	dir, err := t.branchCheckout(ctx, p.dir, p.branch)
	if err != nil {
		return false, err
	}
	r.Dir = dir
	started, _, err := t.startForTarget(ctx, r)
	return started, noStaleErr(err)
}

// fixAgent sets whose fix session r starts: of the agent kind and for the
// workbench folder of the item's session; with no session row (none, or
// deleted), of the default agent for the target's folder — an umbrella's
// final item (ref target) for the folder it was queued for, as its place.
func (t *Twin) fixAgent(it db.WatchmanItem, r *StartReq) error {
	if it.SessionID != 0 {
		s, err := t.d.DB.GetTerminalSession(it.SessionID)
		switch {
		case err == nil:
			r.Agent = knownAgent(s.Kind)
			if s.WorkbenchFolderID.Valid {
				r.FolderID = s.WorkbenchFolderID.Int64
			}
			return nil
		case !errors.Is(err, db.ErrTerminalSessionNotFound):
			return fmt.Errorf("reading the fixed session %d: %w", it.SessionID, err)
		}
	}
	if it.RefKind == "target" {
		// A final item: the folder it was queued for, the one p.dir is
		// (mergePlaceOf's itemFolder; 0 = the home folder), never the
		// target's current one.
		r.FolderID = it.WorkbenchFolderID
		return nil
	}
	if it.TargetID == 0 {
		return nil
	}
	tg, err := t.d.DB.GetTargetByID(int(it.TargetID))
	if err != nil {
		return fmt.Errorf("reading the fixed target %d: %w", it.TargetID, err)
	}
	if tg.WorkbenchFolderID.Valid {
		r.FolderID = tg.WorkbenchFolderID.Int64
	}
	return nil
}

// stillWanted is the "task still wanted" check before a merge (stillwanted.go).

// deferFor puts the item back for d, its attempt unspent: it waits for the
// agent, GitHub or CI. While the merge is the owner's, who may take days, or for the agent's own, a
// pass that got here also clears earlier failures: only failures in a row
// park it (a merge already called keeps its count).
func (j *job) deferFor(d time.Duration) {
	notBefore := j.now().Add(d)
	owner, err := j.leftToOwner()
	fresh := err == nil && (owner || j.it.Kind == "guard") && !isMergeMark(j.it.Error)
	if _, err := j.t.d.DB.DeferWatchmanItem(j.it.ID, j.lease, notBefore, 0, false, fresh, j.it.OwnerMergeAsk, j.now()); err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	j.t.wakeAt(notBefore)
}

// leafMove is one board move a merge makes: target id from status from into
// done, landing in column ("" = the done status's first column).
type leafMove struct {
	id     int64
	from   string
	column string
}

// finishMerge finishes the item with o and, in the same transaction, moves
// the leaves the merge closed (a crash leaves both or neither): into the
// umbrella → the session's in-progress and in-review leaves to Complete;
// into main → them to Done and, for the umbrella's own merge, its Complete
// leaves to Done. Each move is a compare-and-set on the status read, so a
// leaf the owner moved meanwhile is left alone. into "" moves nothing. A
// final item found merged after its target moved to another folder moves
// nothing: parked reasonFolderMoved when Watchman called the merge, else
// superseded (rationaleFolderMoved), in the same transaction.
func (j *job) finishMerge(ctx context.Context, p mergePlace, o db.WatchmanOutcome, into string) {
	var moves []leafMove
	if into != "" {
		var err error
		if moves, err = j.t.mergeLeafMoves(ctx, j.it, p, into); err != nil {
			// Never the outcome without its board moves: the item is tried
			// again, and the next pass (the PR already MERGED) writes both.
			j.fail(ctx, fmt.Errorf("reading the leaves to close: %w", err))
			return
		}
	}
	movedAway := false
	err := j.t.d.DB.WithTx(func(tx *sql.Tx) error {
		if o.Outcome == OutcomeMerged && j.it.RefKind == "target" {
			// The target moved to another folder while the merge was in
			// flight: the leaves now read are the new folder's. Parked, the
			// mark kept, nothing moved (spec 2026-12-02 §6d).
			moved, err := db.WatchmanFinalFolderMovedTx(ctx, tx, j.it.ID)
			if err != nil {
				return err
			}
			if moved {
				// Watchman's own call parks; a PR merged by someone else
				// supersedes, so an Approve in the new folder can queue it
				// again (mergeOwed's rule).
				movedAway = true
				o2 := j.outcome(OutcomeSuperseded)
				o2.Rationale = rationaleFolderMoved
				if isMergeMark(j.it.Error) {
					o2 = j.outcome(OutcomeParked)
					o2.ParkReason = reasonFolderMoved
				}
				return j.finishTx(tx, o2)
			}
		}
		if err := j.finishTx(tx, o); err != nil {
			return err
		}
		for _, m := range moves {
			if _, err := db.CloseTargetIfTx(tx, m.id, m.from, 0, "done", m.column); err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errLeaseLost):
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
	case errors.Is(err, errKindChanged):
		j.release()
	case err != nil:
		j.fail(ctx, err)
	case movedAway:
		log.Printf("watchman twin: item %d: the target moved to another folder before the merge was recorded; nothing moved", j.it.ID)
	case o.Outcome == OutcomeMerged:
		j.t.afterMerge(ctx, j.it, into)
	}
}

// mergeLeafMoves reads the leaves a merge closes (finishMerge); into is where it landed.
func (t *Twin) mergeLeafMoves(ctx context.Context, it db.WatchmanItem, p mergePlace, into string) ([]leafMove, error) {
	moves, err := t.sessionLeafMoves(ctx, it, p.branch, into)
	if err != nil {
		return nil, err
	}
	column, err := t.landingColumn(it.WorkbenchID, into)
	if err != nil {
		return nil, err
	}
	if into == intoMain && p.mergeCase() == caseUmbrella && column != "" {
		done, err := t.d.DB.WatchmanDoneLeavesInColumn(p.umbrellaTarget, columnComplete)
		if err != nil {
			return nil, err
		}
		for _, l := range done {
			moves = append(moves, leafMove{id: int64(l.ID), from: "done", column: column})
		}
	}
	return moves, nil
}

// landingColumn is the board column a merge lands its leaves in, into being
// where it landed ("" = the done status's first column).
func (t *Twin) landingColumn(workbenchID int64, into string) (string, error) {
	cols, err := t.d.DB.GetBoardColumns(workbenchID)
	if err != nil {
		return "", err
	}
	if into == intoMain {
		return doneColumn(cols, columnDone), nil
	}
	return doneColumn(cols, columnComplete), nil
}

// sessionLeafMoves are the moves of the leaves the session of item it worked on
// branch that its merge closes (mergeCloses; none without a session).
func (t *Twin) sessionLeafMoves(ctx context.Context, it db.WatchmanItem, branch, into string) ([]leafMove, error) {
	if it.SessionID == 0 {
		return nil, nil
	}
	column, err := t.landingColumn(it.WorkbenchID, into)
	if err != nil {
		return nil, err
	}
	leaves, err := t.d.DB.WatchmanSessionLeaves(ctx, it.SessionID, branch)
	if err != nil {
		return nil, err
	}
	var moves []leafMove
	for _, l := range leaves {
		if mergeCloses(l) {
			moves = append(moves, leafMove{id: int64(l.ID), from: l.Status, column: column})
		}
	}
	return moves, nil
}

// mergeCloses reports whether the merge of a session's work closes its leaf l:
// one in progress or in review that nothing holds (a blocked task's step is
// still to be taken).
func mergeCloses(l db.Target) bool {
	return !l.Held && (l.Status == "in_progress" || l.Status == "in_review")
}

// doneColumn is name when it resolves to a done column of the board, else ""
// (the done status's first column).
func doneColumn(cols db.BoardColumns, name string) string {
	if status, _, ok := cols.Resolve(name); ok && status == "done" {
		return name
	}
	return ""
}

// afterMerge runs once a merge item finished merged (its leaves already
// closed in the finish's transaction): into is where it landed
// (intoUmbrella or intoMain). The next steps of the target are asked for by
// a wake.
func (t *Twin) afterMerge(ctx context.Context, it db.WatchmanItem, into string) {
	if into == intoMain {
		t.sweepAfterMerge(ctx, it) // main moved: the armed target's open leaves (enqueued)
	}
	t.wake()
}

// UnattendedFetch is TwinDeps.Fetch through workbenchgit.FetchBranch with
// unattended set: origin/<branch> by its exact refspec (a single-branch
// clone too), and the daemon's fetch runs no prompt, credential helper,
// askpass or repository hook. A fetch that did not happen is an error.
func UnattendedFetch(ctx context.Context, folder, branch string) error {
	return fetchError(workbenchgit.FetchBranch(ctx, workbenchgit.Options{Folder: folder}, branch, true))
}

// BranchWorktreeIn is TwinDeps.BranchWorktree in the daemon: a worktree of
// folder's repository with branch checked out (workbenchgit.BranchWorktree),
// its session directory returned. The checkout is unattended: it runs no
// filter driver of the repository's but git-lfs's standard one (spec
// 2026-12-02 §2a).
func BranchWorktreeIn(ctx context.Context, folder, branch string) (string, error) {
	res := workbenchgit.BranchWorktree(workbenchgit.WithUnattendedCheckout(ctx), workbenchgit.Options{Folder: folder}, branch)
	if !res.Created {
		why := res.Error
		if why == "" {
			why = strings.TrimSpace(res.Refused + " " + res.RefusedDetail)
		}
		return "", gitErrorf("making a worktree on %s: %s", branch, logredact.Text(why))
	}
	return res.Cwd, nil
}

// fetchError is a FetchBranch result as an error (nil when fetched): a ref
// origin does not have is errRefGone.
func fetchError(res workbenchgit.FetchResult) error {
	switch {
	case res.Fetched:
		return nil
	case res.NoRemote:
		return errors.New("fetching origin: the repository has no origin remote")
	case res.Refused != "":
		return gitErrorf("fetching origin: refused (%s) %s", res.Refused, logredact.Text(res.RefusedDetail))
	}
	if strings.Contains(res.Error, "couldn't find remote ref") {
		return gitErrorf("%w: %s", errRefGone, logredact.Text(strings.TrimSpace(res.Error)))
	}
	return gitErrorf("fetching origin: %s", logredact.Text(strings.TrimSpace(res.Error)))
}

// localHead is the commit branch points at in dir's repository.
func localHead(ctx context.Context, run RunFunc, dir, branch string) (string, error) {
	out, err := run(ctx, dir, "git", "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return "", ghErr(fmt.Errorf("reading the head of %s: %w", branch, err))
	}
	return strings.TrimSpace(string(out)), nil
}

// mergeCommit reads the merge commit of PR n ("" when it cannot be read: the
// merge is recorded without it).
func mergeCommit(ctx context.Context, run RunFunc, dir string, n int) string {
	out, err := run(ctx, dir, "gh", "pr", "view", strconv.Itoa(n), "--json", "mergeCommit", "--jq", ".mergeCommit.oid")
	if err != nil {
		log.Printf("watchman twin: reading the merge commit of PR #%d: %v", n, err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ghMessage is the first line of what gh said on err: its stderr when it
// exited non-zero, else the error's text.
func ghMessage(err error) string {
	line, _, _ := strings.Cut(strings.TrimSpace(commandOutput(err)), "\n")
	return watchman.Clip(strings.TrimSpace(line), errorTextLimit)
}
