package watchmanact

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/db"
)

// The drive step (spec 2026-12-01-watchman-autofinish §4, D8): after a merge
// or a session that finished without one, Watchman looks at each armed
// target. While it has open leaves and no live session, it starts the next
// one (through the start path: one live session per target, the daily cap,
// the retry rule). When every leaf is done, an umbrella target gets its final
// merge into the default branch queued; once that merge — or, with no
// umbrella, the last leaf's merge — landed, the target is journalled
// "Target #N finished: <PRs>", once.
//
// Writers and races: the owner (board, arming), agents (leaf statuses), the
// merge step (closing leaves) and this step. Every write here re-reads the
// target's arming in its own transaction (the start's claim, the final
// merge's queue, the finished entry), so a Take back between the reads and
// the write leaves nothing written (WATCHMAN-04). Drive holds no state of
// its own between passes: a daemon restart between a merge and the next
// pass loses nothing, and the next pass decides from the board alone.

// parkedLookEvery spaces the looks at an umbrella whose finished final merge
// was kept on the last look (parked on the same head, or past its merge
// call): each look fetches the umbrella to see whether its head moved.
const parkedLookEvery = mergeDefer

// prNumberRE reads the PR a merge item merged from its choice ("PR #N into
// <base>").
var prNumberRE = regexp.MustCompile(`^PR #(\d+) into `)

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
// is in flight; start the next session while open leaves are left; finish
// once nothing is left.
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
		live, err := t.liveInTarget(ctx, a.TargetID)
		if err != nil || live {
			return err
		}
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

// liveInTarget reports whether a session bound anywhere in target's subtree
// has a live run (the start path's own check, LiveForTarget, sees only the
// sessions bound to the target itself). With no Live reader, the start
// path's check is the only one.
func (t *Twin) liveInTarget(ctx context.Context, target int64) (bool, error) {
	if t.d.Live == nil {
		return false, nil
	}
	ids, err := t.d.DB.WatchmanTargetSessions(target)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		run, ok, err := t.d.Live(ctx, id)
		if err != nil {
			return false, fmt.Errorf("reading the live run of session %d: %w", id, err)
		}
		if ok && !run.Exited {
			return true, nil
		}
	}
	return false, nil
}

// finishTarget runs once every leaf is done or dismissed: an umbrella target
// (its own branch set and not the default branch) goes into the default
// branch through its final merge item; with no umbrella the target is done
// once the last merge on it landed.
func (t *Twin) finishTarget(ctx context.Context, a db.WatchmanArmedTarget) error {
	merges, err := t.d.DB.WatchmanTargetMerges(a.TargetID)
	if err != nil {
		return err
	}
	final, err := t.d.DB.WatchmanItemByRef("target", a.TargetID, "merge")
	if err != nil {
		return err
	}
	if final != nil && final.State == "done" && final.Outcome == OutcomeMerged {
		return t.journalFinished(ctx, a, merges)
	}
	if final != nil && final.State == "done" && !t.parkedLookDue(a.TargetID) {
		return nil // kept on the last look: the umbrella is fetched again later
	}
	tg, err := t.d.DB.GetTargetByID(int(a.TargetID))
	if err != nil {
		return err
	}
	branch := strings.TrimSpace(tg.Branch)
	if branch == "" {
		return t.finishWithoutUmbrella(ctx, a, merges)
	}
	dir, err := t.targetFolder(ctx, a.WorkbenchID, tg)
	if err != nil {
		return err
	}
	def, err := DefaultBranch(ctx, t.d.Run, dir)
	if err != nil {
		return err
	}
	if branch == def {
		return t.finishWithoutUmbrella(ctx, a, merges)
	}
	if n := len(merges); n > 0 && umbrellaLanded(merges[n-1], branch, def) {
		// The umbrella's own session merged it into the default branch.
		return t.journalFinished(ctx, a, merges)
	}
	return t.queueFinalMerge(ctx, a, dir, branch)
}

// finishWithoutUmbrella journals the target finished when its last merge
// landed; a target whose last merge parked or was superseded is left to the
// owner, and one Watchman merged nothing for is not journalled.
func (t *Twin) finishWithoutUmbrella(ctx context.Context, a db.WatchmanArmedTarget, merges []db.WatchmanItem) error {
	if n := len(merges); n == 0 || merges[n-1].Outcome != OutcomeMerged {
		return nil
	}
	return t.journalFinished(ctx, a, merges)
}

// umbrellaLanded reports whether merge item it merged the umbrella branch
// into the default branch.
func umbrellaLanded(it db.WatchmanItem, umbrella, def string) bool {
	return it.Outcome == OutcomeMerged && strings.TrimSpace(it.Question) == umbrella && prNumberRE.MatchString(it.Choice) &&
		strings.HasSuffix(it.Choice, " into "+def)
}

// queueFinalMerge queues (or puts back) the umbrella's final merge item on
// the umbrella's head on origin, fetched first.
func (t *Twin) queueFinalMerge(ctx context.Context, a db.WatchmanArmedTarget, dir, umbrella string) error {
	if err := t.d.Fetch(ctx, dir, umbrella); err != nil {
		return fmt.Errorf("fetching the umbrella %s: %w", umbrella, err)
	}
	head, ok, err := optionalRef(ctx, t.d.Run, dir, "refs/remotes/origin/"+umbrella)
	if err != nil {
		return err
	}
	if !ok || head == "" {
		return fmt.Errorf("the umbrella %s is not on origin", umbrella)
	}
	id, res, err := t.d.DB.QueueWatchmanFinalMerge(ctx, db.WatchmanItem{WorkbenchID: a.WorkbenchID, TargetID: a.TargetID,
		Question: umbrella, ApprovedHead: head}, t.d.Clock())
	if err != nil {
		return err
	}
	switch res {
	case db.WatchmanFinalQueued:
		log.Printf("watchman twin: drive: target %d: final merge of %s queued (item %d)", a.TargetID, umbrella, id)
		t.forgetParkedLook(a.TargetID)
		t.wake()
	case db.WatchmanFinalKept:
		t.noteParkedLook(a.TargetID)
	case db.WatchmanFinalDisarmed:
	}
	return nil
}

// parkedLookDue reports whether target's kept final merge may be looked at
// again (at most once per parkedLookEvery in this process; a restart looks
// at once).
func (t *Twin) parkedLookDue(target int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	last, ok := t.parkedLooks[target]
	return !ok || t.d.Clock().Sub(last) >= parkedLookEvery
}

func (t *Twin) forgetParkedLook(target int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.parkedLooks, target)
}

func (t *Twin) noteParkedLook(target int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.parkedLooks == nil {
		t.parkedLooks = map[int64]time.Time{}
	}
	t.parkedLooks[target] = t.d.Clock()
}

// journalFinished writes "Target #N finished: <PRs>" once, the PRs being
// those the target's merges merged.
func (t *Twin) journalFinished(ctx context.Context, a db.WatchmanArmedTarget, merges []db.WatchmanItem) error {
	var prs []string
	seen := map[string]bool{}
	for _, m := range merges {
		if m.Outcome != OutcomeMerged {
			continue
		}
		if sm := prNumberRE.FindStringSubmatch(m.Choice); sm != nil && !seen[sm[1]] {
			seen[sm[1]] = true
			prs = append(prs, "PR #"+sm[1])
		}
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
