package watchmanact

import (
	"context"
	"database/sql"
	"errors"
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
// an approved head (spec ruling: never merge a tip the twin did not
// approve); def is the repository's default branch.
func umbrellaBrief(target int64, def string) string {
	return fmt.Sprintf("Bring the umbrella of #%d to %s: merge %s in if needed, run the gate, finish the session.", target, def, def)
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
// that landed last is journalled at once; anything that reads GitHub runs
// at most once per driveLookEvery while it writes nothing.
func (t *Twin) finishTarget(ctx context.Context, a db.WatchmanArmedTarget) error {
	merges, err := t.d.DB.WatchmanTargetMerges(ctx, a.TargetID)
	if err != nil {
		return err
	}
	last := lastMerge(merges)
	if last != nil && last.RefKind == "target" && last.Outcome == OutcomeMerged {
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
	if branch == "" || branch == def {
		// No umbrella: done once the last merge landed in the default branch.
		t.readOK(a.TargetID)
		if last != nil && landedIn(*last, def) {
			return t.journalFinished(ctx, a, merges, 0)
		}
		return nil
	}
	return t.finishUmbrella(ctx, a, dir, branch, def, merges)
}

// finishUmbrella brings umbrella into def. The subtree's merges are read in
// the order they finished, the umbrella's own merge items (its rounds' and
// the final one) as one history:
//   - the last merge of the subtree is the umbrella landing in def → done;
//   - the umbrella's PR merged into def since its newest item, covering the
//     umbrella's current head (or the branch is gone and nothing landed on
//     it after) → that item settled merged (Watchman's when its own call
//     made it), the board moved, done;
//   - a merge call made on any umbrella item and not settled → nothing more
//     (never merged twice);
//   - the newest item parked for a cause no push remedies → the owner's;
//   - the newest Approve voided by a newer round → wait for the twin's
//     decision on it, start an umbrella session to address its changes, or
//     tell the owner once that it waits for his review;
//   - else the final merge on the still-valid Approve of the head GitHub
//     has, when the newest item may resume; an umbrella session when there
//     is no such Approve.
func (t *Twin) finishUmbrella(ctx context.Context, a db.WatchmanArmedTarget, dir, umbrella, def string, merges []db.WatchmanItem) error {
	var items []db.WatchmanItem
	for _, m := range merges {
		if strings.TrimSpace(m.Question) == umbrella {
			items = append(items, m)
		}
	}
	if last := lastMerge(merges); last != nil && strings.TrimSpace(last.Question) == umbrella && landedIn(*last, def) {
		return t.journalFinished(ctx, a, merges, 0)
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
	if settle, ok := ownerLanded(items, merges, pr, def, head, onGitHub); ok {
		t.readOK(a.TargetID)
		done, err := t.settleLanded(ctx, a, dir, settle, pr, umbrella, def)
		if err != nil || !done {
			return err
		}
		return t.journalFinished(ctx, a, merges, pr.Number)
	}
	if !onGitHub {
		return t.readFailed(ctx, a, "the umbrella "+umbrella, fmt.Errorf("%s is not on GitHub", umbrella))
	}
	t.readOK(a.TargetID)
	for _, m := range items {
		if strings.HasPrefix(m.Error, db.WatchmanMergeCallPrefix) && m.Outcome != OutcomeMerged {
			return nil // a merge was called on it: never a second call
		}
	}
	if newest != nil && newest.Outcome == OutcomeParked && !requeueAfterPush(newest.ParkReason) {
		return nil // the owner's park (the PR closed, a refusal): never undone here
	}
	ap, err := t.umbrellaApproval(items)
	if err != nil {
		return err
	}
	if ap.voidedBy != nil {
		return t.waitVoidedApproval(ctx, a, def, ap.voidedBy)
	}
	if newest != nil && !mayResume(*newest, head, a.ArmedAt) {
		return nil
	}
	if ap.head == "" || head != ap.head {
		return t.startUmbrellaSession(ctx, a, def)
	}
	id, res, err := t.d.DB.QueueWatchmanFinalMerge(ctx, db.WatchmanItem{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID,
		Question: umbrella, ApprovedHead: ap.head, RoundID: ap.round}, t.d.Clock(),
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

// startUmbrellaSession starts a session that brings the umbrella to a head
// the twin approves (never a tip it did not approve).
func (t *Twin) startUmbrellaSession(ctx context.Context, a db.WatchmanArmedTarget, def string) error {
	_, err := t.startForTarget(ctx, StartReq{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID, Cause: db.WatchmanStartDrive,
		Brief: umbrellaBrief(a.TargetID, def), CapCause: fmt.Sprintf("bring the umbrella of #%d to %s", a.TargetID, def)})
	return err
}

// ownerLanded reports the umbrella item to settle when the umbrella's PR pr
// merged into def after the newest umbrella item (items oldest first) was
// created and the merge covers the umbrella's work: its head is the
// umbrella's head on GitHub, or — the branch gone — no merge of the subtree
// finished after it. The item settled is the one whose merge call named the
// PR, else the final item, else the newest.
func ownerLanded(items, merges []db.WatchmanItem, pr *PRInfo, def, head string, onGitHub bool) (db.WatchmanItem, bool) {
	newest := lastMerge(items)
	if newest == nil || pr == nil || pr.State != "MERGED" || pr.BaseRef != def || !endedSince(pr, newest.CreatedAt) {
		return db.WatchmanItem{}, false
	}
	if onGitHub && pr.HeadOID != head {
		return db.WatchmanItem{}, false // work landed on the umbrella after that merge
	}
	if !onGitHub {
		ended, _ := time.Parse(time.RFC3339, pr.EndedAt)
		for _, m := range merges {
			if m.Outcome == OutcomeMerged && m.DecidedAt != nil && m.DecidedAt.After(ended) {
				return db.WatchmanItem{}, false
			}
		}
	}
	settle := *newest
	for _, m := range items {
		if m.RefKind == "target" {
			settle = m
		}
	}
	for _, m := range items {
		if n, ok := mergeMarkPR(m.Error); ok && n == pr.Number && m.Outcome != OutcomeMerged {
			settle = m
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
// Approve: the twin still deciding it → wait; changes asked on it (by the
// twin or the owner) → an umbrella session addresses them; else the owner
// reviews it himself (or approved it: Watchman merges only on its own
// Approve) → one card per round, so the target never idles silently.
func (t *Twin) waitVoidedApproval(ctx context.Context, a db.WatchmanArmedTarget, def string, r *db.ReviewRound) error {
	twin, err := t.d.DB.WatchmanItemByRef("round", r.ID, "review_code")
	if err != nil {
		return err
	}
	if twin == nil && r.SessionID.Valid {
		if twin, err = t.d.DB.WatchmanItemByRef("session", r.SessionID.Int64, "review_code"); err != nil {
			return err
		}
	}
	sent := r.Status == "sent" || r.Status == "delivered"
	switch {
	case twin != nil && twin.State != "done":
		return nil // the twin decides it
	case (twin != nil && twin.Outcome == OutcomeChanges) || (sent && r.Outcome == db.ReviewOutcomeChanges):
		return t.startUmbrellaSession(ctx, a, def)
	}
	reason := fmt.Sprintf("the umbrella of #%d waits for the owner's review of round #%d before it goes into %s", a.TargetID, r.ID, def)
	_, err = t.d.DB.ParkWatchmanRoundWaitCard(ctx, a.WorkbenchID, a.TargetID, r.ID, reason, t.d.Clock())
	return err
}

// mayResume reports whether the umbrella's merge may go on past umbrella
// merge item it (finished without being the last landing), the umbrella now
// at head: deferred to the end → yes; merged but work landed after it →
// yes; superseded → when the head moved since, or the target was armed again
// after it ended (a Take back superseded it, not new commits); parked → only
// for a cause a push remedies and once the head moved; anything else → no.
func mayResume(it db.WatchmanItem, head string, armedAt time.Time) bool {
	switch it.Outcome {
	case OutcomeDeferredToEnd, OutcomeMerged:
		return true
	case OutcomeSuperseded:
		return it.ApprovedHead != head || (it.DecidedAt != nil && armedAt.After(*it.DecidedAt))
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

// errNotSettled rolls back a settle whose item was already merged.
var errNotSettled = errors.New("the merge item was settled meanwhile")

// settleLanded settles umbrella merge item it as merged by PR pr — Watchman's
// merge when its own call named pr and pr merged its approved head, else the
// owner's — with the board moves the merge step makes for an umbrella that
// lands (its Complete leaves to Done), in one transaction that re-reads the
// target's arming. done is false, with nothing written, when the target was
// taken back or the item was already merged.
func (t *Twin) settleLanded(ctx context.Context, a db.WatchmanArmedTarget, dir string, it db.WatchmanItem, pr *PRInfo, umbrella, def string) (done bool, err error) {
	moves, err := t.mergeLeafMoves(ctx, it, mergePlace{branch: umbrella, def: def, umbrella: umbrella, umbrellaTarget: a.TargetID}, intoMain)
	if err != nil {
		return false, err
	}
	rationale := mergedBySomeoneElse
	if n, ok := mergeMarkPR(it.Error); ok && n == pr.Number && pr.HeadOID == it.ApprovedHead {
		rationale = mergeCommit(ctx, t.d.Run, dir, pr.Number)
	}
	err = t.d.DB.WithTx(func(tx *sql.Tx) error {
		armed, err := db.WatchmanTargetArmedTx(ctx, tx, a.TargetID)
		if err != nil {
			return err
		}
		if !armed {
			return errNotSettled
		}
		ok, err := db.SettleWatchmanMergedTx(ctx, tx, it.ID, fmt.Sprintf("PR #%d into %s", pr.Number, pr.BaseRef), rationale, t.d.Clock())
		if err != nil {
			return err
		}
		if !ok {
			return errNotSettled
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
