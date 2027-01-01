package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The drive step (spec 2026-12-01-watchman-autofinish §4, D8): after a merge
// or a session that finished without one, Watchman looks at each armed
// target (the outermost of nested ones). While leaves are open and fewer than
// parallel_sessions sessions live in its subtree, it starts one session a
// pass, bound to the first leaf nobody has (through the start path: that
// count, the daily cap, the retry rule). When every leaf is done, an umbrella
// target goes into the default branch: through its final merge item when the
// twin approved the umbrella at the head origin has, else through an umbrella
// session whose own finish, review and Approve produce that approval. Once the
// umbrella — or, with no umbrella, the last leaf's merge — landed in the
// default branch, the target is journalled "Target #N finished: <PRs>", once.
//
// Writers and races: the owner (board, arming, PRs), agents (leaf statuses,
// pushes), the merge step and this step. Every write here re-reads the
// target's arming in its own transaction (the start's claim, the final
// merge's queue, the finished entry, the park card), so a Take back between
// the reads and the write leaves nothing written (WATCHMAN-04). The claim
// also reads the leaf again there, so two daemons never start one leaf twice
// and the second takes the next leaf on its next pass. Nothing the
// owner parked is overridden: a parked handover, a parked final merge whose
// cause no push remedies. A daemon restart loses only the look throttle.

// Drive's own timings and copy.
const (
	// driveLookEvery spaces the looks that read GitHub for a target whose
	// leaves are all done (the umbrella head, the default branch, its PR),
	// after a look that wrote nothing.
	driveLookEvery = mergeDefer
	// driveMaxFailures is how many failed GitHub reads, or failed umbrella
	// session places, in a row park the drive of a target (once per target).
	driveMaxFailures = MaxAttempts
)

// umbrellaBrief is the first prompt of a session that brings umbrella to an
// approved head (spec ruling: never merge a tip the twin did not approve);
// the session starts with umbrella checked out; def is the repository's
// default branch. A change of the text goes into instructions.appStartPrompts
// too, by which it is known not to be the owner's.
func umbrellaBrief(target int64, umbrella, def string) string {
	return fmt.Sprintf("Bring the umbrella of #%d to %s. You are on its branch %s: pull it from origin, merge %s in if needed, run the gate, push %s, finish the session.",
		target, def, umbrella, def, umbrella)
}

// prNumberRE reads the PR and base a merge item merged from its choice
// ("PR #N into <base>").
var prNumberRE = regexp.MustCompile(`^PR #(\d+) into (\S+)$`)

// driveMemo is what the drive step remembers of a target between passes in
// this process.
type driveMemo struct {
	looked     time.Time // the last look that read GitHub and wrote nothing
	fails      int       // GitHub reads that failed in a row
	placeFails int       // umbrella session places (branchCheckout) that failed in a row
	def        string    // the repository's default branch as last read ("" = not read yet)
}

// Drive runs the drive step over every armed target. checked is what
// HoldPlanTasks of this pass returned: a leaf that names a plan task and is not
// in it with the same intent waits for the next pass. Failures are logged per
// target; the next pass tries again.
func (t *Twin) Drive(ctx context.Context, checked map[int64]string) {
	targets, err := t.d.DB.WatchmanArmedTargets()
	if err != nil {
		log.Printf("watchman twin: drive: reading the armed targets: %v", err)
		return
	}
	for _, a := range targets {
		if ctx.Err() != nil {
			return
		}
		if err := t.driveTarget(ctx, a, checked); err != nil {
			log.Printf("watchman twin: drive: target %d: %v", a.TargetID, err)
		}
	}
}

// driveTarget is one target's drive: nothing while its final merge is in
// flight; one session on the first leaf free for it, unless its starts are
// held (db.WatchmanDriveHeld, asked again by the claim); once no leaf is left
// and no merge or hand-over waits, finish.
func (t *Twin) driveTarget(ctx context.Context, a db.WatchmanArmedTarget, checked map[int64]string) error {
	if landing, err := t.d.DB.WatchmanTargetBusy(a.TargetID); err != nil || landing {
		return err
	}
	leaves, err := t.d.DB.WatchmanEligibleLeaves(ctx, a.TargetID, t.d.Clock())
	if err != nil {
		return err
	}
	if len(leaves) > 0 {
		return t.driveLeaves(ctx, a, leaves, checked)
	}
	// A leaf somebody works on, in review, blocked, snoozed or waiting on an
	// ask is the agent's or the owner's: the target is not done yet.
	unfinished, err := t.d.DB.WatchmanUnfinishedLeaves(a.TargetID)
	if err != nil || len(unfinished) > 0 {
		return err
	}
	if busy, err := t.d.DB.WatchmanLeafBusy(ctx, a.TargetID); err != nil || busy {
		return err
	}
	finished, err := t.d.DB.WatchmanItemByRef("target", a.TargetID, "drive")
	if err != nil || finished != nil {
		return err
	}
	return t.finishTarget(ctx, a)
}

// driveLeaves starts a session on the first of leaves (the eligible ones of a,
// in board order) that nothing holds (leafHeld) and whose tries are not spent;
// at most one start a pass. A leaf passed over, or
// one whose start fails, holds only itself: its claim keeps it off the next
// pass's list, which then takes the next leaf. A leaf whose own armed target,
// nested under a, is at its daily cap is passed over too (errNestedCap), and so
// is a task of a plan that checked does not have with the intent it has now;
// the claim compares that intent again. The start path refuses the rest at a's
// parallel_sessions and daily cap.
func (t *Twin) driveLeaves(ctx context.Context, a db.WatchmanArmedTarget, leaves []db.Target, checked map[int64]string) error {
	if held, err := t.d.DB.WatchmanDriveHeld(ctx, a.TargetID); err != nil || held {
		return err
	}
	for _, l := range leaves {
		leaf := int64(l.ID)
		if intent, ok := checked[leaf]; !ok || intent != l.Intent {
			if _, planned := planOf(l.Intent); planned {
				continue
			}
		}
		if held, err := t.leafHeld(ctx, a.TargetID, leaf); err != nil {
			return err
		} else if held {
			continue
		}
		r := StartReq{WorkbenchID: a.WorkbenchID, TargetID: leaf, Cause: db.WatchmanStartDrive, Brief: fmt.Sprintf("Work on target #%d", leaf),
			CapCause: fmt.Sprintf("next task #%d", leaf), FolderID: l.WorkbenchFolderID.Int64, NextTask: true, Intent: &l.Intent, DriveRoot: a.TargetID}
		now := t.d.Clock()
		failed, _, lastID, err := t.d.DB.WatchmanFailedStarts(leaf, r.Cause, 0, now.Add(-startWindow))
		if err != nil {
			return err
		}
		if failed >= MaxAttempts {
			// Its card may be missing: the daemon died between the last failed
			// claim and the card. Written once.
			if _, err := t.giveUp(ctx, r, lastID, unconfirmedStart, now); err != nil {
				return err
			}
			continue
		}
		if r.FolderID == 0 { // the leaf names no folder: the armed target's
			if r.FolderID, err = t.targetFolderID(a.TargetID); err != nil {
				return err
			}
		}
		if _, _, err = t.startForTarget(ctx, r); errors.Is(err, errNestedCap) {
			continue
		}
		return noStaleErr(err)
	}
	return nil
}

// leafHeld reports whether an eligible leaf of the goal root is not the
// drive's now: a merge or a hand-over on it is in flight, a session works a
// group it is in, or a session whose launch got no answer (the daemon died in
// it) turns out to run, or the session host cannot tell. The claim reads the
// first two again; the last is the host's, asked before the transaction.
func (t *Twin) leafHeld(ctx context.Context, root, leaf int64) (bool, error) {
	if busy, err := t.d.DB.WatchmanLeafBusy(ctx, leaf); err != nil || busy {
		return busy, err
	}
	now := t.d.Clock()
	if taken, err := t.d.DB.WatchmanGroupTaken(ctx, root, leaf, now); err != nil || taken {
		return taken, err
	}
	if t.d.Live == nil {
		return false, nil
	}
	lost, err := t.d.DB.WatchmanLostLaunches(ctx, root, leaf, now)
	if err != nil {
		return false, err
	}
	for _, id := range lost {
		run, ok, err := t.d.Live(ctx, id)
		if err != nil {
			log.Printf("watchman twin: drive: leaf %d: reading the live run of session %d: %v", leaf, id, err)
			return true, nil
		}
		if ok && !run.Exited {
			return true, nil
		}
	}
	return false, nil
}

// TargetLive is the start path's live check (TwinDeps.LiveForTarget in the
// daemon): the unfinished sessions bound to targetID or anywhere in its
// subtree (db.WatchmanTargetSessions: armed or not, sub-sessions left out),
// other than except, whose run the session host holds and has not seen exit.
// nil live = none is live.
func TargetLive(ctx context.Context, database *db.DB, live func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error),
	targetID, except int64) ([]int64, error) {
	if live == nil {
		return nil, nil
	}
	ids, err := database.WatchmanTargetSessions(targetID)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		if id == except {
			continue
		}
		run, ok, err := live(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("reading the live run of session %d: %w", id, err)
		}
		if ok && !run.Exited {
			out = append(out, id)
		}
	}
	return out, nil
}

// finishTarget runs once every leaf is done or dismissed. A final merge
// that landed last in the default branch is journalled — at once when this
// process already read that branch; anything that reads GitHub runs at most
// once per driveLookEvery while it writes nothing. A final merge into any
// other base never finishes the target.
func (t *Twin) finishTarget(ctx context.Context, a db.WatchmanArmedTarget) error {
	merges, err := t.d.DB.WatchmanTargetMerges(ctx, a.TargetID)
	if err != nil {
		return err
	}
	last := lastMerge(merges)
	finalMerged := last != nil && last.RefKind == "target" && last.RefID == a.TargetID && last.Outcome == OutcomeMerged
	if finalMerged && landedIn(*last, t.knownDefault(a.TargetID)) {
		return t.journalFinished(ctx, a, merges, 0)
	}
	tg, err := t.d.DB.GetTargetByID(int(a.TargetID))
	if err != nil {
		return err
	}
	branch := strings.TrimSpace(tg.Branch)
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
	t.noteDefault(a.TargetID, def)
	if finalMerged && landedIn(*last, def) {
		t.readOK(a.TargetID)
		return t.journalFinished(ctx, a, merges, 0)
	}
	if branch == "" || branch == def {
		// No umbrella: done once the last merge landed in the default branch.
		t.readOK(a.TargetID)
		if last != nil && landedIn(*last, def) {
			return t.journalFinished(ctx, a, merges, 0)
		}
		return nil
	}
	return t.finishUmbrella(ctx, a, dir, tg.WorkbenchFolderID.Int64, branch, def, merges)
}

// finishUmbrella brings umbrella into def. The subtree's merges are read in
// the order they finished, the umbrella's own merge items (its rounds' and
// the final one) as one history:
//   - an umbrella item landed in def and nothing merged into the umbrella
//     after it (or the umbrella's head on GitHub is still the head it
//     landed) → done: the Complete leaves moved to Done, journalled;
//   - the umbrella's PR merged into def since its newest item, covering the
//     umbrella's current head (or the branch is gone and nothing else landed
//     after it) → the item it settles (Watchman's merge when its own call
//     made it) recorded merged, the board moved, done;
//   - a merge call made on any umbrella item and not settled → nothing more
//     (never merged twice);
//   - the newest item parked for a cause no push remedies → the owner's
//     (also when he deleted the branch: no read-failure card);
//   - the newest Approve voided by a newer round → wait for the twin's
//     decision on it, start an umbrella session to address its changes, or
//     tell the owner once that it waits for his decision;
//   - else the final merge on the still-valid Approve of the head GitHub
//     has, when the newest item may resume (queued for folderID, the
//     target's folder these reads were made for: a target moved since gets
//     nothing queued); an umbrella session when there is no such Approve.
func (t *Twin) finishUmbrella(ctx context.Context, a db.WatchmanArmedTarget, dir string, folderID int64, umbrella, def string,
	merges []db.WatchmanItem) error {
	var items []db.WatchmanItem
	for _, m := range merges {
		if strings.TrimSpace(m.Question) == umbrella {
			items = append(items, m)
		}
	}
	landed, workAfter := umbrellaLanding(items, merges, umbrella, def)
	if landed != nil && !workAfter {
		t.readOK(a.TargetID)
		return t.finishLanded(ctx, a, *landed, umbrella, def, merges)
	}
	newest := lastMerge(items)
	var pr *PRInfo
	if newest != nil {
		var err error
		// Read by branch, whatever its state: a deleted branch's PR too.
		if pr, err = ReadPR(ctx, t.d.Run, dir, umbrella); err != nil {
			return t.readFailed(ctx, a, "the umbrella's PR", err)
		}
	}
	head, onGitHub, err := RemoteBranchHead(ctx, t.d.Run, dir, umbrella)
	if err != nil {
		return t.readFailed(ctx, a, "the umbrella "+umbrella, err)
	}
	if landed != nil && onGitHub {
		// The work after the landing is in def only when the umbrella's head
		// is still the head that PR merged (read again by its number).
		n, _ := mergedPRNumber(*landed)
		lpr, err := ReadPRNumber(ctx, t.d.Run, dir, n)
		if err != nil {
			return t.readFailed(ctx, a, fmt.Sprintf("the umbrella's PR #%d", n), err)
		}
		if lpr.State == "MERGED" && lpr.HeadOID == head {
			t.readOK(a.TargetID)
			return t.finishLanded(ctx, a, *landed, umbrella, def, merges)
		}
	}
	if settle, ok := ownerLanded(items, merges, pr, umbrella, def, head, onGitHub); ok {
		t.readOK(a.TargetID)
		done, err := t.settleLanded(ctx, a, dir, settle, pr, umbrella, def)
		if err != nil || !done {
			return err
		}
		return t.journalFinished(ctx, a, merges, pr.Number)
	}
	if ownersStop(items) {
		t.readOK(a.TargetID)
		return nil
	}
	if !onGitHub {
		return t.readFailed(ctx, a, "the umbrella "+umbrella, fmt.Errorf("%s is not on GitHub", umbrella))
	}
	t.readOK(a.TargetID)
	ap, err := t.umbrellaApproval(items)
	if err != nil {
		return err
	}
	if ap.voidedBy != nil {
		return t.waitVoidedApproval(ctx, a, dir, umbrella, def, ap.voidedBy)
	}
	if newest != nil && !mayResume(*newest, head, a.ArmedAt) {
		return nil
	}
	if ap.head == "" || head != ap.head {
		return t.startUmbrellaSession(ctx, a, dir, umbrella, def)
	}
	id, res, err := t.d.DB.QueueWatchmanFinalMerge(ctx, db.WatchmanItem{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID,
		Question: umbrella, ApprovedHead: ap.head, RoundID: ap.round, WorkbenchFolderID: folderID}, t.d.Clock(),
		func(cur db.WatchmanItem) bool { return mayResume(cur, ap.head, a.ArmedAt) })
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

// ownersStop reports whether the umbrella's merge is no longer Watchman's to
// go on with (items oldest first): a merge call on one of them is not
// settled (never a second call), or the newest is parked for a cause no
// push remedies (the PR closed, a refusal: the owner's).
func ownersStop(items []db.WatchmanItem) bool {
	for _, m := range items {
		if unsettledCall(m) {
			return true
		}
	}
	newest := lastMerge(items)
	return newest != nil && newest.Outcome == OutcomeParked && !requeueAfterPush(newest.ParkReason)
}

// unsettledCall reports a merge item whose merge call's fate is not recorded:
// marked, not merged, not parked on the PR's close, on an open retarget or
// on a merge into another base (db.WatchmanUnsettledMergeCalls' rule).
func unsettledCall(m db.WatchmanItem) bool {
	return isMergeMark(m.Error) && m.Outcome != OutcomeMerged && (m.Outcome != OutcomeParked ||
		(m.ParkReason != reasonPRClosed && !strings.HasPrefix(m.ParkReason, db.WatchmanParkWrongBasePrefix) &&
			!strings.HasPrefix(m.ParkReason, db.WatchmanParkMergedWrongBasePrefix)))
}

// umbrellaLanding reads the umbrella's newest landing in def among its items
// (nil = none) and whether work may have come after it (merges oldest
// first): a merge of the subtree into another base (the umbrella), or any
// later item of the umbrella branch itself that did not land in def (a newer
// round of it, approved on a newer head or not). Later leaf items that did
// not merge, or merged into def, leave the landing standing. With work after
// it, the landing stands only when the umbrella's head is still the head its
// PR merged.
func umbrellaLanding(items, merges []db.WatchmanItem, umbrella, def string) (landed *db.WatchmanItem, workAfter bool) {
	for i := len(items) - 1; i >= 0; i-- {
		if landedIn(items[i], def) {
			landed = &items[i]
			break
		}
	}
	if landed == nil {
		return nil, false
	}
	after := false
	for _, m := range merges {
		if m.ID == landed.ID {
			after = true
			continue
		}
		if !after || landedIn(m, def) {
			continue
		}
		if strings.TrimSpace(m.Question) == umbrella || m.Outcome == OutcomeMerged {
			return landed, true
		}
	}
	return landed, false
}

// finishLanded finishes a target whose umbrella item it already landed in
// def: the Complete leaves are moved to Done (compare-and-set, so again is a
// no-op), then the target is journalled.
func (t *Twin) finishLanded(ctx context.Context, a db.WatchmanArmedTarget, it db.WatchmanItem, umbrella, def string, merges []db.WatchmanItem) error {
	done, err := t.landUmbrella(ctx, a, it, nil, umbrella, def)
	if err != nil || !done {
		return err
	}
	return t.journalFinished(ctx, a, merges, 0)
}

// startUmbrellaSession starts a session that brings the umbrella to a head
// the twin approves (never a tip it did not approve): for the target's
// folder, on the umbrella branch itself — in the checkout of dir's
// repository that has it checked out, else in a worktree made for it
// (branchCheckout). Never on a fresh branch: its review would not be the
// umbrella's. A place that cannot be made defers the start to the next
// look, and the driveMaxFailures-th such failure in a row parks the drive
// for the owner (placeFailed); one the start path would refuse anyway is
// not made. While another session works in that checkout the start waits
// (checkoutBusyError, logged) and is tried again at the next look. The hold
// after a plugin stop is not asked: this session finishes done work, it takes
// no next task.
func (t *Twin) startUmbrellaSession(ctx context.Context, a db.WatchmanArmedTarget, dir, umbrella, def string) error {
	folderID, err := t.targetFolderID(a.TargetID)
	if err != nil {
		return err
	}
	r := StartReq{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID, Cause: db.WatchmanStartDrive,
		Brief: umbrellaBrief(a.TargetID, umbrella, def), CapCause: fmt.Sprintf("bring the umbrella of #%d to %s", a.TargetID, def),
		FolderID: folderID, Alone: true}
	if ok, err := t.canStart(ctx, r); err != nil || !ok {
		return err
	}
	if r.Dir, err = t.branchCheckout(ctx, dir, umbrella); err != nil {
		return t.placeFailed(ctx, a, umbrella, err)
	}
	t.placeOK(a.TargetID)
	_, _, err = t.startForTarget(ctx, r)
	return noStaleErr(err)
}

// placeFailed settles an umbrella session place that could not be made
// (spec 2026-12-02 §6b), as readFailed settles a failed read: logged, and on
// the driveMaxFailures-th failure in a row the drive parks once for the
// owner with placeCard. The card is written only while the target is armed
// and once per target, apart from the read-failure card
// (ParkWatchmanPlaceCard).
func (t *Twin) placeFailed(ctx context.Context, a db.WatchmanArmedTarget, branch string, placeErr error) error {
	t.mu.Lock()
	m := t.driveMemoOf(a.TargetID)
	m.placeFails++
	fails := m.placeFails
	t.mu.Unlock()
	if fails < driveMaxFailures {
		return fmt.Errorf("placing the umbrella session (try %d of %d): %w", fails, driveMaxFailures, placeErr)
	}
	if _, err := t.d.DB.ParkWatchmanPlaceCard(ctx, a.WorkbenchID, a.TargetID, placeCard(branch, placeErr), t.d.Clock()); err != nil {
		return err
	}
	return fmt.Errorf("placing the umbrella session: %w", placeErr)
}

func (t *Twin) placeOK(target int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.driveMemoOf(target).placeFails = 0
}

// targetFolderID is the workbench folder a drive start on target is made
// for: the target's (0 = the home folder).
func (t *Twin) targetFolderID(target int64) (int64, error) {
	tg, err := t.d.DB.GetTargetByID(int(target))
	if err != nil {
		return 0, fmt.Errorf("reading target %d: %w", target, err)
	}
	return tg.WorkbenchFolderID.Int64, nil
}

// ownerLanded reports the umbrella item to settle when the umbrella's PR pr
// merged into def after the newest umbrella item (items oldest first) was
// created and the merge covers the umbrella's work: its head is the
// umbrella's head on GitHub, or — the branch gone — no other merge of the
// subtree finished after it. The item settled is the one whose merge call
// named the PR, else the final item, else the newest — never one that reads
// merged already (settle nil: only the board moves and the journal are left).
func ownerLanded(items, merges []db.WatchmanItem, pr *PRInfo, umbrella, def, head string, onGitHub bool) (*db.WatchmanItem, bool) {
	newest := lastMerge(items)
	if newest == nil || pr == nil || pr.State != "MERGED" || pr.BaseRef != def || !endedSince(pr, newest.CreatedAt) {
		return nil, false
	}
	if onGitHub && pr.HeadOID != head {
		return nil, false // work landed on the umbrella after that merge
	}
	if !onGitHub {
		ended, _ := time.Parse(time.RFC3339, pr.EndedAt)
		for _, m := range merges {
			if strings.TrimSpace(m.Question) != umbrella && m.Outcome == OutcomeMerged && m.DecidedAt != nil && m.DecidedAt.After(ended) {
				return nil, false
			}
		}
	}
	var settle *db.WatchmanItem
	pick := func(m *db.WatchmanItem) {
		if m.Outcome != OutcomeMerged {
			settle = m
		}
	}
	pick(newest)
	for i := range items {
		if items[i].RefKind == "target" {
			pick(&items[i])
		}
	}
	for i := range items {
		if n, ok := mergeMarkPR(items[i].Error); ok && n == pr.Number {
			pick(&items[i])
		}
	}
	return settle, true
}

// umbrellaApproval is the twin's newest Approve of the umbrella branch.
type umbrellaApproval struct {
	head  string // its approved head ("" = none that holds)
	round int64  // its round
	// voidedBy is the newer round of the same session that voids it (even
	// one the owner opened on the same head); nil when it holds or there is
	// none.
	voidedBy *db.ReviewRound
}

// umbrellaApproval reads the newest umbrella round item's Approve and
// whether its round is still its session's newest round, sent and approved.
func (t *Twin) umbrellaApproval(items []db.WatchmanItem) (umbrellaApproval, error) {
	var newest *db.WatchmanItem
	for i := range items {
		if m := &items[i]; m.RefKind == "round" && m.ApprovedHead != "" && (newest == nil || m.RefID > newest.RefID) {
			newest = m
		}
	}
	if newest == nil {
		return umbrellaApproval{}, nil
	}
	last, err := t.d.DB.WatchmanLatestRound(newest.WorkbenchID, newest.SessionID)
	if err != nil {
		return umbrellaApproval{}, err
	}
	switch {
	case last == nil:
		return umbrellaApproval{}, nil
	case last.ID != newest.RefID:
		return umbrellaApproval{voidedBy: last}, nil
	case (last.Status == "sent" || last.Status == "delivered") && last.Outcome == db.ReviewOutcomeApproved:
		return umbrellaApproval{head: newest.ApprovedHead, round: newest.RefID}, nil
	}
	return umbrellaApproval{}, nil
}

// waitVoidedApproval is the drive while a newer round r voids the umbrella's
// Approve. The twin's review that decides r is keyed as the finish gate keys
// it — on the session's last sent round (before any, the session): while
// that item is open → wait. Changes asked on r (its recorded outcome: the
// twin's request is sent on r, the owner's too) → an umbrella session
// addresses them. Else the owner reviews r himself, or approved it with no
// parked merge that waited for that (db.ApproveReviewRoundOn) → one card per
// round that it waits for his decision, so the target never idles silently.
func (t *Twin) waitVoidedApproval(ctx context.Context, a db.WatchmanArmedTarget, dir, umbrella, def string, r *db.ReviewRound) error {
	if r.SessionID.Valid {
		gate, err := t.d.DB.LastSentReviewRound(r.ProjectID, r.SessionID.Int64)
		if err != nil {
			return err
		}
		refKind, refID := "session", r.SessionID.Int64
		if gate != nil {
			refKind, refID = "round", gate.ID
		}
		twin, err := t.d.DB.WatchmanItemByRef(refKind, refID, "review_code")
		if err != nil {
			return err
		}
		if twin != nil && twin.State != "done" {
			return nil // the twin decides it
		}
	}
	if (r.Status == "sent" || r.Status == "delivered") && r.Outcome == db.ReviewOutcomeChanges {
		return t.startUmbrellaSession(ctx, a, dir, umbrella, def)
	}
	reason := fmt.Sprintf("the umbrella of #%d waits for the owner's decision on round #%d before it goes into %s", a.TargetID, r.ID, def)
	_, err := t.d.DB.ParkWatchmanRoundWaitCard(ctx, a.WorkbenchID, a.TargetID, r.ID, reason, t.d.Clock())
	return err
}

// mayResume reports whether the umbrella's merge may go on past umbrella
// merge item it (finished without being the last landing), the umbrella now
// at head: deferred to the end → yes; merged but work landed after it →
// yes; superseded → when the head moved since, the target was armed again
// after it ended (a Take back superseded it, not new commits), it is a
// final item that failed closed for want of a round, or its target moved to
// another folder before its merge call; parked → only
// for a cause a push remedies and once the head moved; anything else → no.
func mayResume(it db.WatchmanItem, head string, armedAt time.Time) bool {
	switch it.Outcome {
	case OutcomeDeferredToEnd, OutcomeMerged:
		return true
	case OutcomeSuperseded:
		// A final item with no approving round failed closed: it goes on
		// once a valid Approve of the head is there (the requeue records
		// its round; the merge step checks that round again).
		// One superseded because its target moved to another folder goes on
		// in the new folder (the requeue reads the folder again).
		return it.ApprovedHead != head || (it.RefKind == "target" && it.RoundID == 0) ||
			(it.DecidedAt != nil && armedAt.After(*it.DecidedAt)) || it.Rationale == rationaleFolderMoved
	case OutcomeParked:
		return requeueAfterPush(it.ParkReason) && it.ApprovedHead != head
	}
	return false
}

// requeueAfterPush reports whether a parked umbrella merge may run again on
// a new approved head: only for causes a push remedies — never the owner's
// closing the PR.
func requeueAfterPush(reason string) bool {
	return strings.HasPrefix(reason, fixParkPrefix) || reason == reasonNoCI
}

// errNotSettled rolls back a landing whose target was taken back or whose
// item was already settled.
var errNotSettled = errors.New("the merge item was settled meanwhile")

// settleLanded records the umbrella's landing by PR pr: settle (nil = none
// left to settle) finished merged — Watchman's merge when its own call named
// pr and pr merged its approved head, else the owner's — with the board
// moves, through landUmbrella.
func (t *Twin) settleLanded(ctx context.Context, a db.WatchmanArmedTarget, dir string, settle *db.WatchmanItem, pr *PRInfo, umbrella, def string) (bool, error) {
	if settle == nil {
		return t.landUmbrella(ctx, a, db.WatchmanItem{WorkbenchID: a.WorkbenchID}, nil, umbrella, def)
	}
	l := &landing{choice: fmt.Sprintf("PR #%d into %s", pr.Number, pr.BaseRef), rationale: mergedBySomeoneElse}
	if n, ok := mergeMarkPR(settle.Error); ok && n == pr.Number && pr.HeadOID == settle.ApprovedHead {
		l.rationale = mergeCommit(ctx, t.d.Run, dir, pr.Number)
	}
	return t.landUmbrella(ctx, a, *settle, l, umbrella, def)
}

// landing is how landUmbrella settles its item merged.
type landing struct{ choice, rationale string }

// landUmbrella writes the umbrella's landing in def: with l, item it
// finished merged; the board moves the merge step makes for an umbrella that
// lands (its session's leaves and the Complete leaves to Done; each a
// compare-and-set, so a second landing moves nothing) — in one transaction
// that re-reads the target's arming. done is false, with nothing written,
// when the target was taken back or it was settled meanwhile.
func (t *Twin) landUmbrella(ctx context.Context, a db.WatchmanArmedTarget, it db.WatchmanItem, l *landing, umbrella, def string) (done bool, err error) {
	moves, err := t.mergeLeafMoves(ctx, it, mergePlace{branch: umbrella, def: def, umbrella: umbrella, umbrellaTarget: a.TargetID}, intoMain)
	if err != nil {
		return false, err
	}
	err = t.d.DB.WithTx(func(tx *sql.Tx) error {
		armed, err := db.WatchmanTargetArmedTx(ctx, tx, a.TargetID)
		if err != nil {
			return err
		}
		if !armed {
			return errNotSettled
		}
		if l != nil {
			ok, err := db.SettleWatchmanMergedTx(ctx, tx, it.ID, l.choice, l.rationale, t.d.Clock())
			if err != nil {
				return err
			}
			if !ok {
				return errNotSettled
			}
		}
		for _, m := range moves {
			if _, err := db.CloseTargetIfTx(tx, m.id, m.from, 0, "done", m.column); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errNotSettled) {
		return false, nil
	}
	return err == nil, err
}

// lastMerge is the newest finished merge (merges oldest first), nil = none.
func lastMerge(merges []db.WatchmanItem) *db.WatchmanItem {
	if len(merges) == 0 {
		return nil
	}
	return &merges[len(merges)-1]
}

// mergedPRNumber is the PR a merged item's choice names ("PR #N into <base>").
func mergedPRNumber(it db.WatchmanItem) (int, bool) {
	sm := prNumberRE.FindStringSubmatch(it.Choice)
	if sm == nil {
		return 0, false
	}
	n, err := strconv.Atoi(sm[1])
	return n, err == nil
}

// landedIn reports whether merge item it merged a PR into base.
func landedIn(it db.WatchmanItem, base string) bool {
	sm := prNumberRE.FindStringSubmatch(it.Choice)
	return it.Outcome == OutcomeMerged && sm != nil && sm[2] == base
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

// knownDefault is the default branch this process last read for target's
// repository ("" = none read yet).
func (t *Twin) knownDefault(target int64) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.driveMemoOf(target).def
}

func (t *Twin) noteDefault(target int64, def string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.driveMemoOf(target).def = def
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
