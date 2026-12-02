package watchmanact

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The drive step (spec 2026-12-01-watchman-autofinish §4, D8): after a merge
// or a session that finished without one, Watchman looks at each armed
// target (the outermost of nested ones). While it has open leaves and no live
// session, it starts the next one (through the start path: one live session
// per target subtree, the daily cap, the retry rule; claims against the
// armed target). When every leaf is done, an umbrella target goes into the
// default branch: through its final merge item when the twin approved the
// umbrella at the head origin has, else through an umbrella session whose
// own finish, review and Approve produce that approval. Once the umbrella —
// or, with no umbrella, the last leaf's merge — landed in the default
// branch, the target is journalled "Target #N finished: <PRs>", once.
//
// Writers and races: the owner (board, arming, PRs), agents (leaf statuses,
// pushes), the merge step and this step. Every write here re-reads the
// target's arming in its own transaction (the start's claim, the final
// merge's queue, the finished entry, the park card), so a Take back between
// the reads and the write leaves nothing written (WATCHMAN-04). Nothing the
// owner parked is overridden: a parked handover, a parked final merge whose
// cause no push remedies. A daemon restart loses only the look throttle.

// Drive's own timings and copy.
const (
	// driveLookEvery spaces the looks that read GitHub for a target whose
	// leaves are all done (the umbrella head, the default branch, its PR),
	// after a look that wrote nothing.
	driveLookEvery = mergeDefer
	// driveMaxFailures is how many failed GitHub reads in a row park the
	// drive of a target (once per target).
	driveMaxFailures = MaxAttempts
)

// umbrellaBrief is the first prompt of a session that brings an umbrella to
// an approved head (spec ruling: never merge a tip the twin did not approve).
func umbrellaBrief(target int64) string {
	return fmt.Sprintf("Bring the umbrella of #%d to main: merge main in if needed, run the gate, finish the session.", target)
}

// prNumberRE reads the PR and base a merge item merged from its choice
// ("PR #N into <base>").
var prNumberRE = regexp.MustCompile(`^PR #(\d+) into (\S+)$`)

// driveMemo is what the drive step remembers of a target between passes in
// this process.
type driveMemo struct {
	looked time.Time // the last look that read GitHub and wrote nothing
	fails  int       // GitHub reads that failed in a row
}

// Drive runs the drive step over every armed target. Failures are logged per
// target; the next pass tries again.
func (t *Twin) Drive(ctx context.Context) {
	targets, err := t.d.DB.WatchmanArmedTargets()
	if err != nil {
		log.Printf("watchman twin: drive: reading the armed targets: %v", err)
		return
	}
	for _, a := range targets {
		if ctx.Err() != nil {
			return
		}
		if err := t.driveTarget(ctx, a); err != nil {
			log.Printf("watchman twin: drive: target %d: %v", a.TargetID, err)
		}
	}
}

// driveTarget is one target's drive: wait while its merge or handover work
// is in flight or parked for the owner; start the next session while open
// leaves are left; finish once nothing is left.
func (t *Twin) driveTarget(ctx context.Context, a db.WatchmanArmedTarget) error {
	busy, err := t.d.DB.WatchmanTargetBusy(a.TargetID)
	if err != nil || busy {
		return err
	}
	open, err := t.d.DB.WatchmanOpenLeaves(a.TargetID)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		// The start path refuses while any session of the subtree is live.
		_, err = t.startForTarget(ctx, StartReq{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID, Cause: db.WatchmanStartDrive,
			Brief: fmt.Sprintf("Work on group #%d", a.TargetID), CapCause: fmt.Sprintf("next task #%d", open[0].ID)})
		return err
	}
	// A leaf in progress, in review, blocked, snoozed or waiting on an ask is
	// the agent's or the owner's: the target is not done yet.
	unfinished, err := t.d.DB.WatchmanUnfinishedLeaves(a.TargetID)
	if err != nil || len(unfinished) > 0 {
		return err
	}
	finished, err := t.d.DB.WatchmanItemByRef("target", a.TargetID, "drive")
	if err != nil || finished != nil {
		return err
	}
	return t.finishTarget(ctx, a)
}

// TargetLive is the start path's live check (TwinDeps.LiveForTarget in the
// daemon): a session bound to targetID or anywhere in its subtree, armed or
// not, other than except, whose run the session host holds and has not seen
// exit. nil live = none is live.
func TargetLive(ctx context.Context, database *db.DB, live func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error),
	targetID, except int64) (int64, bool, error) {
	if live == nil {
		return 0, false, nil
	}
	ids, err := database.WatchmanTargetSessions(targetID)
	if err != nil {
		return 0, false, err
	}
	for _, id := range ids {
		if id == except {
			continue
		}
		run, ok, err := live(ctx, id)
		if err != nil {
			return 0, false, fmt.Errorf("reading the live run of session %d: %w", id, err)
		}
		if ok && !run.Exited {
			return id, true, nil
		}
	}
	return 0, false, nil
}

// finishTarget runs once every leaf is done or dismissed. A final merge
// that landed is journalled at once; anything that reads GitHub runs at
// most once per driveLookEvery while it writes nothing.
func (t *Twin) finishTarget(ctx context.Context, a db.WatchmanArmedTarget) error {
	merges, err := t.d.DB.WatchmanTargetMerges(ctx, a.TargetID)
	if err != nil {
		return err
	}
	final, err := t.d.DB.WatchmanItemByRef("target", a.TargetID, "merge")
	if err != nil {
		return err
	}
	if final != nil && final.State == "done" && final.Outcome == OutcomeMerged {
		return t.journalFinished(ctx, a, merges, 0)
	}
	if final != nil && final.State == "done" && final.Outcome == OutcomeParked && final.ParkReason == reasonPRClosed {
		return nil // the owner closed the umbrella's PR: his stop, never undone here
	}
	tg, err := t.d.DB.GetTargetByID(int(a.TargetID))
	if err != nil {
		return err
	}
	branch := strings.TrimSpace(tg.Branch)
	last := lastMerge(merges)
	if branch == "" && (last == nil || last.Outcome != OutcomeMerged) {
		return nil // nothing landed to read the base of (the owner's, or not done)
	}
	if !t.lookDue(a.TargetID) {
		return nil
	}
	t.noteLook(a.TargetID)
	dir, err := t.targetFolder(ctx, a.WorkbenchID, tg)
	if err != nil {
		return err
	}
	def, err := DefaultBranch(ctx, t.d.Run, dir)
	if err != nil {
		return t.readFailed(ctx, a, "the default branch", err)
	}
	if branch == "" || branch == def {
		// No umbrella: done once the last merge landed in the default branch.
		t.readOK(a.TargetID)
		if last != nil && landedIn(*last, def) {
			return t.journalFinished(ctx, a, merges, 0)
		}
		return nil
	}
	return t.finishUmbrella(ctx, a, dir, branch, def, merges, final)
}

// finishUmbrella brings umbrella into def: journalled when it landed there
// (the owner may have merged the final PR by hand), else the final merge on
// the twin's approved umbrella head when origin is still there, else an
// umbrella session to reach an approved head.
func (t *Twin) finishUmbrella(ctx context.Context, a db.WatchmanArmedTarget, dir, umbrella, def string, merges []db.WatchmanItem,
	final *db.WatchmanItem) error {
	if last := lastMerge(merges); last != nil && last.Outcome == OutcomeMerged &&
		strings.TrimSpace(last.Question) == umbrella && landedIn(*last, def) {
		return t.journalFinished(ctx, a, merges, 0)
	}
	if final != nil && final.State == "done" {
		// Read by branch, whatever its state (a deleted branch's PR too).
		pr, err := ReadPR(ctx, t.d.Run, dir, umbrella)
		if err != nil {
			return t.readFailed(ctx, a, "the umbrella's PR", err)
		}
		if pr != nil && pr.State == "MERGED" && pr.BaseRef == def && endedSince(pr, final.CreatedAt) {
			return t.journalFinished(ctx, a, merges, pr.Number)
		}
	}
	approved := approvedUmbrellaHead(merges, umbrella)
	head, ok, err := RemoteBranchHead(ctx, t.d.Run, dir, umbrella)
	if err != nil {
		return t.readFailed(ctx, a, "the umbrella "+umbrella, err)
	}
	if !ok {
		return t.readFailed(ctx, a, "the umbrella "+umbrella, fmt.Errorf("%s is not on GitHub", umbrella))
	}
	t.readOK(a.TargetID)
	if approved == "" || head != approved {
		// Never a tip the twin did not approve: a session brings the
		// umbrella to a head its review approves.
		_, err := t.startForTarget(ctx, StartReq{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID, Cause: db.WatchmanStartDrive,
			Brief: umbrellaBrief(a.TargetID), CapCause: fmt.Sprintf("bring the umbrella of #%d to main", a.TargetID)})
		return err
	}
	id, res, err := t.d.DB.QueueWatchmanFinalMerge(ctx, db.WatchmanItem{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID,
		Question: umbrella, ApprovedHead: approved}, t.d.Clock(), requeueAfterPush)
	if err != nil {
		return err
	}
	if res == db.WatchmanFinalQueued {
		log.Printf("watchman twin: drive: target %d: final merge of %s queued (item %d)", a.TargetID, umbrella, id)
		t.forgetLook(a.TargetID)
		t.wake()
	}
	return nil
}

// requeueAfterPush reports whether a parked final merge may run again on a
// new approved head: only for causes a push remedies — never the owner's
// closing the PR.
func requeueAfterPush(reason string) bool {
	return strings.HasPrefix(reason, fixParkPrefix) || reason == reasonNoCI
}

// lastMerge is the newest finished merge (merges oldest first), nil = none.
func lastMerge(merges []db.WatchmanItem) *db.WatchmanItem {
	if len(merges) == 0 {
		return nil
	}
	return &merges[len(merges)-1]
}

// landedIn reports whether merge item it merged a PR into base.
func landedIn(it db.WatchmanItem, base string) bool {
	sm := prNumberRE.FindStringSubmatch(it.Choice)
	return it.Outcome == OutcomeMerged && sm != nil && sm[2] == base
}

// approvedUmbrellaHead is the head of the twin's newest Approve of the
// umbrella branch itself: the approved head of the newest round merge item
// on it ("" = none).
func approvedUmbrellaHead(merges []db.WatchmanItem, umbrella string) string {
	var head string
	var round int64
	for _, m := range merges {
		if m.RefKind == "round" && strings.TrimSpace(m.Question) == umbrella && m.ApprovedHead != "" && m.RefID > round {
			head, round = m.ApprovedHead, m.RefID
		}
	}
	return head
}

// endedSince reports whether pr ended at or after since (an older PR of a
// reused branch is history).
func endedSince(pr *PRInfo, since time.Time) bool {
	ended, err := time.Parse(time.RFC3339, pr.EndedAt)
	return err == nil && !ended.Before(since)
}

// readFailed settles a failed GitHub read of what: logged, and on the
// driveMaxFailures-th failure in a row the drive parks once for the owner.
func (t *Twin) readFailed(ctx context.Context, a db.WatchmanArmedTarget, what string, readErr error) error {
	t.mu.Lock()
	m := t.driveMemoOf(a.TargetID)
	m.fails++
	fails := m.fails
	t.mu.Unlock()
	if fails < driveMaxFailures {
		return fmt.Errorf("reading %s (try %d of %d): %w", what, fails, driveMaxFailures, readErr)
	}
	reason := watchman.Clip(fmt.Sprintf("Watchman could not read %s on GitHub to finish target #%d: %s. Check that gh is signed in and the branch is pushed.",
		what, a.TargetID, ghMessage(readErr)), errorTextLimit)
	if _, err := t.d.DB.ParkWatchmanDriveCard(ctx, a.WorkbenchID, a.TargetID, reason, t.d.Clock()); err != nil {
		return err
	}
	return fmt.Errorf("reading %s: %w", what, readErr)
}

func (t *Twin) readOK(target int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.driveMemoOf(target).fails = 0
}

// lookDue reports whether target's GitHub reads may run again (at most once
// per driveLookEvery after a look that wrote nothing; a restart looks at once).
func (t *Twin) lookDue(target int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.driveMemoOf(target)
	return m.looked.IsZero() || t.d.Clock().Sub(m.looked) >= driveLookEvery
}

func (t *Twin) noteLook(target int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.driveMemoOf(target).looked = t.d.Clock()
}

func (t *Twin) forgetLook(target int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.driveMemoOf(target).looked = time.Time{}
}

// driveMemoOf is target's driveMemo; t.mu must be held.
func (t *Twin) driveMemoOf(target int64) *driveMemo {
	if t.drives == nil {
		t.drives = map[int64]*driveMemo{}
	}
	m := t.drives[target]
	if m == nil {
		m = &driveMemo{}
		t.drives[target] = m
	}
	return m
}

// journalFinished writes "Target #N finished: <PRs>" once, the PRs being
// those the target's merges merged, plus extra (0 = none: a PR the owner
// merged by hand).
func (t *Twin) journalFinished(ctx context.Context, a db.WatchmanArmedTarget, merges []db.WatchmanItem, extra int) error {
	var prs []string
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			prs = append(prs, "PR #"+n)
		}
	}
	for _, m := range merges {
		if sm := prNumberRE.FindStringSubmatch(m.Choice); m.Outcome == OutcomeMerged && sm != nil {
			add(sm[1])
		}
	}
	if extra > 0 {
		add(fmt.Sprint(extra))
	}
	list := "no PR"
	if len(prs) > 0 {
		list = strings.Join(prs, ", ")
	}
	choice := fmt.Sprintf("Target #%d finished: %s", a.TargetID, list)
	inserted, err := t.d.DB.InsertWatchmanTargetFinished(ctx, a.WorkbenchID, a.TargetID, choice, t.d.Clock())
	if err == nil && inserted {
		log.Printf("watchman twin: drive: target %d finished", a.TargetID)
	}
	return err
}
