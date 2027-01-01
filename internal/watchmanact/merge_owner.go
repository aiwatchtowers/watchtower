package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
)

// The merge gate (spec 2026-12-08-watchman-settings-design.md §3): the
// project's auto_merge, narrowed by the goal's own rule (merge_cap), says
// whether Watchman lands an approved branch or leaves the merge to the owner.
// A merge left to him defers with a card; his merge is found by the pass's own
// landing checks.

// ownerMergeDefer is how long a merge left to the owner waits between looks.
const ownerMergeDefer = 10 * time.Minute

// GitHub computes a PR's mergeability after it is asked: the owner's card
// waits for the answer in steps of unknownRetry, but not past unknownMax.
const (
	unknownRetry = time.Minute
	unknownMax   = 10 * time.Minute
)

// allowedModes are the auto_merge values under which Watchman lands c.
func (c mergeCase) allowedModes() []string {
	if c == caseTaskUnderUmbrella {
		return []string{"umbrella", "all"}
	}
	return []string{"all"}
}

// mergeModeFor is who merges the work of a session on a target (0 = none of
// either): the project's auto_merge, narrowed by the rule of the goal over
// them (db.WatchmanMergeRuleOn, spec 2026-12-29 §5.8).
func mergeModeFor(d *db.DB, workbenchID, sessionID, targetID int64) (string, error) {
	r, err := d.WatchmanMergeRuleFor(context.Background(), workbenchID, sessionID, targetID)
	return r.Mode, err
}

// leftToOwner reads whether this merge is the owner's: by the merge rule, or
// because he wrote after the approval, which no change of the rule takes back.
// Until the merge place was read only "all" says it is not.
func (j *job) leftToOwner() (bool, error) {
	if j.ownerWroteStops() {
		return true, nil
	}
	mode, err := mergeModeFor(j.t.d.DB, j.it.WorkbenchID, j.it.SessionID, j.it.TargetID)
	if err != nil {
		return false, err
	}
	if j.place == nil {
		return mode != "all", nil
	}
	return !slices.Contains(j.place.mergeCase().allowedModes(), mode), nil
}

// ownerMerges reports whether the merge is the owner's. ok is false when the
// rule cannot be read: the item is held for ownerMergeDefer and the caller
// merges nothing. The error is logged once per item until a read succeeds.
func (j *job) ownerMerges() (owner, ok bool) {
	owner, err := j.leftToOwner()
	if err == nil {
		delete(j.t.settingsUnread, j.it.ID)
		return owner, true
	}
	if !j.t.settingsUnread[j.it.ID] {
		j.t.settingsUnread[j.it.ID] = true
		log.Printf("watchman twin: item %d: not merging: %v", j.it.ID, err)
	}
	j.holdFor(ownerMergeDefer)
	return false, false
}

// mergeStillOurs is the check right before a session is started to make the
// merge: the setting may have changed, and the owner may have written, since the
// pass's gate, while the start's place was made. False leaves the item settled:
// a merge that became the owner's, or whose sessions cannot be read, is judged by
// the next pass, an unreadable setting holds it.
func (j *job) mergeStillOurs(ctx context.Context) bool {
	ours := func() bool {
		owner, ok := j.ownerMerges()
		if ok && owner {
			j.release()
		}
		return ok && !owner
	}
	if !ours() {
		return false
	}
	if wrote, err := j.ownerWrote(ctx); err != nil || wrote {
		j.release()
		return false
	}
	return ours() // the read may have taken a while
}

// holdFor puts the item back for d as if the pass never ran: no attempt
// spent, and a card, a gesture and a fix request already there are kept, as
// nothing was judged.
func (j *job) holdFor(d time.Duration) {
	notBefore := j.now().Add(d)
	if _, err := j.t.d.DB.ReleaseWatchmanItem(j.it.ID, j.lease, 0, notBefore, j.it.OwnerMergeAsk, j.now()); err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	j.t.wakeAt(notBefore)
}

// parkUnlessOwner ends a wait past mergeWaitMax: parked for reason, or
// deferred for d again when the merge is the owner's, who may take his time.
func (j *job) parkUnlessOwner(ctx context.Context, reason string, d time.Duration) {
	switch owner, ok := j.ownerMerges(); {
	case !ok:
	case owner:
		j.deferFor(d)
	default:
		j.park(ctx, reason)
	}
}

// stopPRForOwner is stopForOwner for an open PR. While GitHub has not said
// whether it merges cleanly the card waits, up to unknownMax from the first
// such read (a restart counts anew); a pending gesture is answered at once. A
// card of another PR, which this one replaced, is dropped and the wait starts
// anew.
func (j *job) stopPRForOwner(ctx context.Context, p mergePlace, pr *PRInfo, reason string) {
	if pr.Mergeable == "UNKNOWN" && j.it.OwnerMergeAsk.Ask == "" {
		wait := j.holdFor
		if card := j.it.OwnerMergeCard; card != nil && j.it.OwnerMergeSince != nil && card.PR != pr.Number {
			delete(j.t.unknownSince, j.it.ID)
			wait = j.deferFor
		}
		since, seen := j.t.unknownSince[j.it.ID]
		if !seen {
			since = j.now()
			j.t.unknownSince[j.it.ID] = since
		}
		if j.now().Sub(since) < unknownMax {
			wait(unknownRetry)
			return
		}
	}
	j.stopForOwner(ctx, p, pr, reason)
}

// stopForOwner leaves the merge to the owner: the item waits with its card
// (pr nil = a task into its umbrella), and the agent of a task is told once,
// when the item reaches the gate, not to merge it — in the item's session and
// in the one started to make that merge, if any, which is told on a later
// pass while it is not up yet. A "check" that got here found nothing landed.
// reason goes on the card (db.OwnerMergeWrote; "" = the setting) and stays on it
// for this approval.
func (j *job) stopForOwner(ctx context.Context, p mergePlace, pr *PRInfo, reason string) {
	if j.ownerWroteStops() {
		reason = db.OwnerMergeWrote
	}
	card := db.OwnerMergeCard{Base: p.umbrella, Branch: p.branch, Reason: reason}
	if pr != nil {
		card.PR, card.PRURL, card.Base, card.Title, card.HasCI = pr.Number, pr.URL, pr.BaseRef, pr.Title, len(pr.Checks) > 0
	} else {
		card.Title = j.taskTitle(p)
	}
	d, served, now := j.t.d.DB, j.it.OwnerMergeAsk, j.now()
	if served.Ask == "check" {
		if _, err := d.NoteWatchmanOwnerMergeNotLanded(j.it.ID, j.lease, now, served); err != nil {
			log.Printf("watchman twin: %v", err)
			return
		}
		// Also when the card's place changed: the look was at the new one.
		card.NotLandedAt = now.UTC().Format(time.RFC3339)
	}
	notBefore := now.Add(ownerMergeDefer)
	first, ok, err := d.NoteWatchmanOwnerMerge(j.it.ID, j.lease, card, served, notBefore, now)
	if err == nil && !ok {
		err = errLeaseLost
	}
	if err != nil {
		log.Printf("watchman twin: item %d: leaving the merge to the owner: %v", j.it.ID, err)
		return
	}
	j.t.wakeAt(notBefore)
	j.it.OwnerMergeCard = &card
	if pr != nil {
		return
	}
	if first {
		started, err := d.WatchmanFixSession(j.it.ID)
		if err != nil {
			log.Printf("watchman twin: item %d: %v", j.it.ID, err)
		}
		j.t.stopOwed[j.it.ID] = started
		if j.it.SessionID != 0 {
			j.tellOwnerMerges(ctx, j.it.SessionID, p)
		}
	}
	if id := j.t.stopOwed[j.it.ID]; id != 0 && (j.tellOwnerMerges(ctx, id, p) || j.sessionEnded(id)) {
		delete(j.t.stopOwed, j.it.ID)
	}
}

// tellOwnerMerges tells the agent of session not to merge p's branch; false
// when the line reached nobody. Right before typing, also a held line, the
// session must still be handed to Watchman (WATCHMAN-04) and the merge must
// not be Watchman's again; a setting that cannot be read leaves it the
// owner's. A line about what he wrote goes no more once the item ended: a later
// approval may have the agent merge.
func (j *job) tellOwnerMerges(ctx context.Context, session int64, p mergePlace) bool {
	// "Watchman: " as in fixLine: never read as the owner's words.
	where := "on this project"
	switch r, err := j.t.d.DB.WatchmanMergeRuleFor(ctx, j.it.WorkbenchID, j.it.SessionID, j.it.TargetID); {
	case err != nil:
	case r.Above:
		where = "by the rule of another goal over this work"
	case r.ByGoal():
		where = "for this goal"
	}
	line := fmt.Sprintf("Watchman: Merging into %s is the owner's %s: do not merge it; the owner will.", p.umbrella, where)
	if j.ownerWroteStops() {
		line = fmt.Sprintf("Watchman: The owner wrote after the review: do not merge %s into %s unless the owner tells you to.", p.branch, p.umbrella)
	}
	res, unsure := j.t.d.Answerer.DeliverLineUnsure(ctx, session, line, func() bool {
		if j.ownerWroteStops() {
			if it, err := j.t.d.DB.WatchmanItemByRef(j.it.RefKind, j.it.RefID, j.it.Kind); err == nil && (it == nil || it.State == "done") {
				return false
			}
		}
		if owner, err := j.leftToOwner(); err == nil && !owner {
			return false
		}
		return j.sessionArmed(session)
	})
	log.Printf("watchman twin: item %d: telling session %d the owner merges: %s", j.it.ID, session, res)
	return unsure || (res != askanswer.DeliveryNoSession && res != askanswer.DeliveryDropped)
}

// sessionArmed reports whether session itself is handed to Watchman; a failed
// read is logged and says no.
func (j *job) sessionArmed(session int64) bool {
	armed, err := j.t.d.DB.WatchmanItemArmed(session, 0)
	if err != nil {
		log.Printf("watchman twin: item %d: nothing typed into session %d: %v", j.it.ID, session, err)
	}
	return err == nil && armed
}

// sessionEnded reports whether session is finished or deleted.
func (j *job) sessionEnded(session int64) bool {
	s, err := j.t.d.DB.GetTerminalSession(session)
	if err != nil {
		return errors.Is(err, db.ErrTerminalSessionNotFound)
	}
	return s.Finished
}

// fixStillOurs is the check of the fix line typed into session for the request
// noted at at, asked right before typing, also for a held line: it still is
// the item's current request, the work is still handed to Watchman
// (WATCHMAN-04) and a merge request is Watchman's to make by a setting that can
// be read, with no line of the owner's after the approval (ownerWrote). An older
// request's line is only dropped; a refusal of the current one is noted in
// fixDropped, so the request does not count as made.
func (j *job) fixStillOurs(session int64, reason, head string, at time.Time) func() bool {
	// ours is every check but the owner's lines; current is false for an older
	// request.
	ours := func() (ok, current bool) {
		it, err := j.t.d.DB.WatchmanItemByRef(j.it.RefKind, j.it.RefID, j.it.Kind)
		if err == nil && (it == nil || it.State == "done" || it.FixHead != head ||
			it.FixRequestedAt == nil || !it.FixRequestedAt.Equal(at)) {
			return false, false
		}
		// The item's own session is judged as the pass judges the item, one
		// started for the fix by itself.
		target := int64(0)
		if session == j.it.SessionID {
			target = j.it.TargetID
		}
		armed, owner := false, false
		if err == nil {
			armed, err = j.t.d.DB.WatchmanItemArmed(session, target)
		}
		if err == nil && isMergeRequest(reason) {
			owner, err = j.leftToOwner()
		}
		if err == nil && armed && !owner {
			return true, true
		}
		log.Printf("watchman twin: item %d: fix line not typed into session %d (armed %v, the owner merges %v): %v", j.it.ID, session, armed, owner, err)
		return false, true
	}
	return func() bool {
		ok, current := ours()
		if ok && isMergeRequest(reason) {
			// A held line outlives its pass, so the pass's context is not used.
			wrote, err := j.ownerWrote(j.parent)
			if err != nil || wrote {
				log.Printf("watchman twin: item %d: merge request not typed into session %d (the owner wrote %v, his lines unread %v)", j.it.ID, session, wrote, err != nil)
				ok = false
			} else {
				ok, current = ours() // the read may have taken a while
			}
		}
		if !ok && current {
			j.t.fixDropped.Store(j.it.ID, at)
		}
		return ok
	}
}

// taskTitle is the text of the target a task branch closes, the branch when
// there is none to read.
func (j *job) taskTitle(p mergePlace) string {
	id := j.it.TargetID
	var err error
	if id == 0 && j.it.SessionID != 0 {
		id, err = j.t.d.DB.SessionTicket(j.it.SessionID)
	}
	if err == nil && id != 0 {
		var tg *db.Target
		if tg, err = j.t.d.DB.GetTargetByID(int(id)); err == nil {
			return tg.Text
		}
	}
	if err != nil {
		log.Printf("watchman twin: item %d: the owner-merge card goes without its target: %v", j.it.ID, err)
	}
	return p.branch
}

// settlesUnchecked reports the owner's "Settle anyway" on a task whose check
// found nothing. Read from the card again here, whatever let the gesture in:
// PR 0 exactly, as -1 is unknown and may be a PR, and the branch and base he
// confirmed are still the ones the item merges.
func (j *job) settlesUnchecked(p mergePlace) bool {
	card := j.it.OwnerMergeCard
	return j.it.OwnerMergeAsk.Ask == "settle" && j.it.OwnerMergeSince != nil &&
		card != nil && card.PR == 0 && card.NotLandedAt != "" && card.Branch == p.branch && card.Base == p.umbrella
}

// landedByContent reports whether merging head into umbrellaRef would change
// nothing: its content is there although head is no ancestor (a squash or a
// rebase). A merge that conflicts has not landed. git merge-tree runs the
// merge drivers the checkout configures, so each is replaced by `false`,
// which makes its file a conflict.
func landedByContent(ctx context.Context, run RunFunc, dir, umbrellaRef, head string) (bool, error) {
	exited1 := func(err error) bool {
		var ec interface{ ExitCode() int }
		return errors.As(err, &ec) && ec.ExitCode() == 1
	}
	drivers, err := run(ctx, dir, "git", "config", "-z", "--name-only", "--get-regexp", `^merge\..*\.driver$`)
	if err != nil && !exited1(err) { // 1 = none configured
		return false, fmt.Errorf("reading the merge drivers: %w", err)
	}
	args := []string{"-c", "merge.renormalize=false"}
	for key := range strings.SplitSeq(strings.Trim(string(drivers), "\x00"), "\x00") {
		if strings.Contains(key, "=") {
			return false, fmt.Errorf("merge driver %q cannot be switched off", key)
		}
		if key != "" {
			args = append(args, "-c", key+"=false")
		}
	}
	merged, err := run(ctx, dir, "git", append(args, "merge-tree", "--write-tree", umbrellaRef, head)...)
	if exited1(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("merging %s into %s in memory: %w", head, umbrellaRef, err)
	}
	tree, err := run(ctx, dir, "git", "rev-parse", umbrellaRef+"^{tree}")
	if err != nil {
		return false, fmt.Errorf("reading the tree of %s: %w", umbrellaRef, err)
	}
	return strings.TrimSpace(string(merged)) == strings.TrimSpace(string(tree)), nil
}

// beforeMergeCall runs between the gate and the merge-call mark; tests use it
// to change the setting in between.
var beforeMergeCall = func() {}

// watchmanMerges reports whether Watchman lands the work of it's session: the
// merge rule over the merge case of its branch, as at the gate
// (leftToOwner). The branch is the one a review of the session would read now
// (tools.ResolveReviewSource), since the gate merges a reviewed branch; while
// that is no work branch (the default branch, a detached HEAD) it is the one
// the work's target (workTarget) records. There is no gh call on a decision: the default
// branch is the one origin/HEAD names locally, and without it the base is not
// known and the owner merges.
func watchmanMerges(ctx context.Context, d *db.DB, it watchman.Item) (bool, error) {
	mode, err := mergeModeFor(d, it.WorkbenchID, it.SessionID, it.TargetID) // the session's own target counts too
	if err != nil || mode != "umbrella" {
		return mode == "all", err
	}
	start, err := workTarget(d, it.SessionID, it.TargetID)
	if err != nil || start == 0 {
		return false, err
	}
	wb, err := d.GetWorkbench(it.WorkbenchID)
	if err != nil {
		return false, err
	}
	src, repo, err := tools.ResolveReviewSource(ctx, d, wb, it.SessionID)
	if err != nil {
		return false, reviewError(err)
	}
	const origin = "refs/remotes/origin/"
	ref, err := GitRead(ctx, src.Folder, "git", "symbolic-ref", "--quiet", origin+"HEAD")
	if err != nil {
		return false, fmt.Errorf("reading the default branch from origin/HEAD: %w", err)
	}
	def := strings.TrimPrefix(strings.TrimSpace(string(ref)), origin)
	umbrella, _, err := UmbrellaIn(ctx, d, GitRead, src.Folder, it.WorkbenchID, start, def)
	if err != nil {
		return false, err
	}
	branch := src.Branch()
	if branch == "" {
		if branch, err = repo.HeadBranch(ctx); err != nil {
			return false, fmt.Errorf("reading the session's branch: %w", reviewError(err))
		}
	}
	if branch == "" || branch == def {
		tg, err := d.GetTargetByID(int(start))
		if err != nil {
			return false, err
		}
		branch = strings.TrimSpace(tg.Branch)
	}
	return slices.Contains(branchCase(branch, umbrella, def).allowedModes(), mode), nil
}
