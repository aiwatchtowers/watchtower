package watchmanact

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
)

// A helper (a session that inherited its target) that works on its parent's
// branch has its approved work merged with the parent's: its Approve queues no
// merge and leaves a mark instead (db.HelperMergeWaits). releaseHelperMerges
// ends that wait on every pass: the merge is queued once the parent went away
// without landing the work.
//
// A merge item of a round has three writers, all QueueWatchmanMergeTx, whose
// insert does nothing when the round has one: the Approve, this release, and
// the drive's final merge (an umbrella target's, never a round's). The mark
// decides between the first two: a round has it or its merge item, never both.

const (
	// helperReadTimeout bounds the git reads of one pass over the waiting
	// merges, helperItemTimeout those of one of them.
	helperReadTimeout = 30 * time.Second
	helperItemTimeout = 10 * time.Second
)

// helperWait is what the twin loop saw of a waiting merge's parent. Kept in
// memory: after a restart the parent gets its time to come back anew.
type helperWait struct {
	next      time.Time // the next look at the parent's run and place
	parent    int64     // the parent goneSince is about: another one gets its own time
	goneSince time.Time // its run was seen gone at every look since; zero = not gone
}

// releaseHelperMerges queues the merges of approved helpers whose parent no
// longer lands them. One that cannot be read waits for the next look. The
// daemon's one loop waits for this pass, so its time is bounded, and each
// item's: the next pass goes on behind the last one looked at.
func (t *Twin) releaseHelperMerges(ctx context.Context) {
	items, err := t.d.DB.WaitingHelperMerges(ctx) // by id
	if err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	for id := range t.helperWaits {
		if !slices.ContainsFunc(items, func(it db.WatchmanItem) bool { return it.ID == id }) {
			delete(t.helperWaits, id)
		}
	}
	first := max(0, slices.IndexFunc(items, func(it db.WatchmanItem) bool { return it.ID > t.helperAfter }))
	ctx, cancel := context.WithTimeout(ctx, helperReadTimeout)
	defer cancel()
	for _, it := range slices.Concat(items[first:], items[:first]) {
		if ctx.Err() != nil {
			return
		}
		t.helperAfter = it.ID
		one, done := context.WithTimeout(ctx, helperItemTimeout)
		err := t.releaseHelperMerge(one, it)
		done()
		if err != nil {
			log.Printf("watchman twin: item %d: the helper's merge still waits: %v", it.ID, err)
		}
	}
}

func (t *Twin) releaseHelperMerge(ctx context.Context, it db.WatchmanItem) error {
	parent, branch, ok := db.ParseHelperMergeWaits(it.Error)
	if !ok {
		return fmt.Errorf("unreadable mark %q", it.Error)
	}
	// Taken back: nothing is done until the work is handed over again.
	armed, err := t.d.DB.WatchmanItemArmed(it.SessionID, it.TargetID)
	if err != nil || !armed {
		return err
	}
	round, err := t.d.DB.ReviewRoundByID(it.RoundID)
	if err != nil {
		return err
	}
	if round == nil {
		return fmt.Errorf("review round %d is gone", it.RoundID)
	}
	works, err := db.WatchmanWorkingSession(ctx, t.d.DB, parent)
	if err == nil && works == 0 {
		works, err = db.HelperLiveParent(ctx, t.d.DB, it.SessionID)
	}
	if err != nil {
		return err
	}
	now, w := t.d.Clock(), t.helperWaits[it.ID]
	if now.Before(w.next) && works != 0 {
		return nil
	}
	w.next = now.Add(mergeDefer)
	if works != 0 {
		var stays bool
		stays, err = t.parentLands(ctx, it, works, branch, round.FolderRoot, &w)
		t.helperWaits[it.ID] = w
		if err != nil || stays {
			return err
		}
	}
	covered, settled, err := t.coveredByOther(ctx, db.WatchmanItem{WorkbenchID: it.WorkbenchID, SessionID: it.SessionID},
		branch, round.FolderRoot, round.HeadSHA)
	switch {
	case err != nil:
		// Queued all the same: the merge step checks again, and says so to the
		// owner when it cannot.
		log.Printf("watchman twin: item %d: whether another approval holds the helper's work: %v", it.ID, err)
	case covered && settled:
		log.Printf("watchman twin: item %d: the helper's work is in another session's approved merge", it.ID)
		_, err = t.d.DB.SetWatchmanItemError(it.ID, it.Error, "")
		return err
	case covered:
		return nil // looked at again while that merge is under way
	}
	target, err := db.HelperTarget(ctx, t.d.DB, it.SessionID, it.TargetID)
	if err != nil {
		return err
	}
	queued, err := t.d.DB.QueueLeftHelperMerge(it, db.WatchmanItem{WorkbenchID: it.WorkbenchID, SessionID: it.SessionID,
		TargetID: target, RefKind: "round", RefID: round.ID, ApprovedHead: round.HeadSHA, Question: branch, CreatedAt: now})
	if queued {
		log.Printf("watchman twin: item %d: session %d no longer merges branch %s; the helper's merge is queued", it.ID, parent, branch)
	}
	return err
}

// parentLands reports whether session parent still works on branch of dir's
// repository, so the helper's work lands with its own. A run gone for
// mergeGrace, read at each look, means it does not: it exited without
// finish_session. A host that does not answer says nothing about the run.
func (t *Twin) parentLands(ctx context.Context, it db.WatchmanItem, parent int64, branch, dir string, w *helperWait) (bool, error) {
	if t.d.Live != nil {
		run, ok, err := t.d.Live(ctx, parent)
		if err != nil {
			return true, fmt.Errorf("reading the run of parent session %d: %w", parent, err)
		}
		if !ok || run.Exited {
			now := t.d.Clock()
			if w.goneSince.IsZero() || w.parent != parent {
				w.parent, w.goneSince = parent, now
			}
			return now.Sub(w.goneSince) < mergeGrace, nil
		}
		w.goneSince = time.Time{}
	}
	if t.d.ReviewPlace == nil {
		return true, nil
	}
	above, err := t.d.ReviewPlace(ctx, it.WorkbenchID, parent)
	if err != nil {
		return true, fmt.Errorf("reading the place of parent session %d: %w", parent, err)
	}
	same, err := t.sameBranch(ctx, above, branch, dir)
	return same || err != nil, err
}

// sameBranch reports whether place holds changes on branch of dir's repository.
func (t *Twin) sameBranch(ctx context.Context, place ReviewPlace, branch, dir string) (bool, error) {
	if place.Empty || place.Branch != branch {
		return false, nil
	}
	if branch == "" { // no branch checked out: only the same checkout is shared
		return place.Round.FolderRoot == dir, nil
	}
	return t.sameRepo(ctx, place.Round.FolderRoot, dir)
}

// sameRepo reports whether folders a and b are checkouts of one repository:
// the same folder, or worktrees with one common git directory. Two clones are
// two repositories, whatever branch and commit they stand on.
func (t *Twin) sameRepo(ctx context.Context, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	var dirs [2]string
	for i, dir := range []string{a, b} {
		out, err := t.read(ctx, dir, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return false, fmt.Errorf("reading the repository of %s: %w", dir, err)
		}
		dirs[i] = strings.TrimSpace(string(out))
	}
	return dirs[0] == dirs[1], nil
}

// coveredByOther reports whether another session's approved round on branch of
// dir's repository holds head, so its merge lands head too; settled = that
// merge ended (merged, or a card of the owner's). own is the merge that asks
// (ID 0 = not queued yet). An open merge counts only while it is worked.
func (t *Twin) coveredByOther(ctx context.Context, own db.WatchmanItem, branch, dir, head string) (covered, settled bool, err error) {
	others, err := t.d.DB.OtherRoundMerges(ctx, own.WorkbenchID, own.SessionID, branch)
	if err != nil {
		return false, false, err
	}
	// A settled one is the last word, whatever else is under way.
	slices.SortStableFunc(others, func(a, b db.WatchmanItem) int {
		return cmp.Compare(openRank(a), openRank(b))
	})
	for _, o := range others {
		if o.State != "done" {
			works, err := t.worksFor(ctx, own, o, head)
			if err != nil {
				return false, false, err
			}
			if !works {
				continue
			}
		}
		round, err := t.d.DB.ReviewRoundByID(o.RefID)
		if err != nil {
			return false, false, err
		}
		if round == nil {
			continue
		}
		same, err := t.sameRepo(ctx, round.FolderRoot, dir)
		if err != nil {
			return false, false, err
		}
		if !same {
			continue
		}
		holds := o.ApprovedHead == head
		if !holds {
			if holds, err = IsAncestor(ctx, t.read, dir, head, o.ApprovedHead); err != nil {
				return false, false, err
			}
		}
		if holds {
			return true, o.State == "done", nil
		}
	}
	return false, false, nil
}

// openRank sorts settled merges before open ones.
func openRank(it db.WatchmanItem) int {
	if it.State == "done" {
		return 0
	}
	return 1
}

// worksFor reports whether the merge own may wait for the open merge o: o's
// work is still handed to Watchman (one taken back is leased by nobody), and o
// does not wait for own in turn — of two left behind on the same head the
// older goes on.
func (t *Twin) worksFor(ctx context.Context, own, o db.WatchmanItem, head string) (bool, error) {
	armed, err := t.d.DB.WatchmanItemArmed(o.SessionID, o.TargetID)
	if err != nil || !armed {
		return false, err
	}
	if own.ID == 0 || o.ID < own.ID || o.ApprovedHead != head {
		return true, nil
	}
	left, err := db.HelperMergeWasLeft(ctx, t.d.DB, o.RefID)
	return !left, err
}

// retarget moves the item to the target its session has now, when that is one
// it inherited: BindArmedChildren may have moved the session since the item
// was queued, and the target decides where the work merges. A merge already
// called stays on the target it was called for, to be reconciled there. false
// = the pass is over: the read failed, or the lease is lost.
func (j *job) retarget(ctx context.Context) bool {
	if isMergeMark(j.it.Error) {
		return true
	}
	target, err := db.HelperTarget(ctx, j.t.d.DB, j.it.SessionID, j.it.TargetID)
	if err != nil {
		j.fail(ctx, err)
		return false
	}
	if target == j.it.TargetID {
		return true
	}
	ok, err := j.t.d.DB.RetargetWatchmanItem(j.it.ID, j.lease, target)
	if err != nil {
		j.fail(ctx, err)
		return false
	}
	if !ok {
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
		return false
	}
	log.Printf("watchman twin: item %d: its session moved from target %d to %d", j.it.ID, j.it.TargetID, target)
	j.it.TargetID = target
	return true
}

// leftWork is what became of the approved work of a helper whose parent left
// it behind (job.leftByParent).
type leftWork int

const (
	workNotLeft leftWork = iota // no such item: a session of its own, or no round
	workOpen                    // nobody lands it but this item
	workLanding                 // another session's merge that holds it is under way
	workLanded                  // it landed, or a settled merge holds it
	workUnread                  // whether it landed cannot be read (the error says why)
)

// leftByParent reports what became of the item's work, when that is a
// helper's round its parent left behind. workUnread comes with the failed
// landing check: Watchman's own fetch has no credentials for a private
// repository, so it may fail every time. Any other error leaves nothing known.
func (j *job) leftByParent(ctx context.Context, p mergePlace) (leftWork, error) {
	if j.it.RefKind != "round" {
		return workNotLeft, nil
	}
	left, err := db.HelperMergeWasLeft(ctx, j.t.d.DB, j.it.RefID)
	if err != nil || !left {
		return workNotLeft, err
	}
	covered, settled, err := j.t.coveredByOther(ctx, j.it, p.branch, p.dir, p.head)
	switch {
	case err != nil:
		return workOpen, err
	case covered && settled:
		return workLanded, nil
	case covered:
		return workLanding, nil
	}
	if p.mergeCase() != caseTaskUnderUmbrella {
		p.umbrella = p.def
	}
	switch in, err := j.inUmbrella(ctx, p); {
	case err != nil:
		return workUnread, err
	case in:
		return workLanded, nil
	}
	return workOpen, nil
}

// branchMoved finishes an item whose branch or PR no longer stands on the
// approved head. Superseded: the session that moved it is reviewed again. Not
// so for a helper's work its parent left behind: nobody reviews the later
// commits, whoever made them, so the owner gets a card, unless the approved
// work landed. While another merge that holds it is under way the item waits
// for that one's end; a landing that cannot be read is a failed attempt, in
// the end a card.
func (j *job) branchMoved(ctx context.Context, p mergePlace) {
	switch work, err := j.leftByParent(ctx, p); {
	case err != nil:
		j.fail(ctx, err)
	case work == workOpen:
		j.park(ctx, reasonParentLeftCommits)
	case work == workLanding:
		j.deferFor(mergeDefer)
	default:
		j.finishMerge(ctx, p, j.outcome(OutcomeSuperseded), "")
	}
}
