package watchmanact

import (
	"context"
	"fmt"
	"log"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The merge step's "task still wanted" (spec 2026-12-01-watchman-autofinish
// §1 step 3, §3 "Before merge") and the sweep after a merge into main. The
// gate makes no fetch and no model call: it reads the verdicts the relevance
// pass stored and, for a leaf with none at main's current head, enqueues it
// and puts the merge back.

// Park reasons of the "still wanted" check (exact copy).
const (
	reasonOwnerChanged   = "the owner changed the task after the review"
	reasonObsoletePrefix = "the task looks obsolete: "
)

const (
	// relevanceDefer is how long a merge waits for the relevance pass to
	// judge its task (no attempt spent).
	relevanceDefer = time.Minute
	// relevanceWaitMax bounds that wait, from the gate's first wait for the
	// item: past it a task still without a verdict no longer holds the merge
	// (fails open toward the work).
	relevanceWaitMax = 30 * time.Minute
)

// ownerChanged reports whether the owner dismissed, or put back to todo, a
// leaf the round's session worked since the round was made. False for an
// item with no round (an umbrella's final merge has no task of its own).
func (t *Twin) ownerChanged(ctx context.Context, it db.WatchmanItem, p mergePlace) (bool, error) {
	if it.RefKind != "round" || it.SessionID == 0 {
		return false, nil
	}
	r, err := t.d.DB.ReviewRoundByID(it.RefID)
	if err != nil {
		return false, err
	}
	if r == nil {
		return false, fmt.Errorf("review round %d is gone", it.RefID)
	}
	since, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("parsing the created_at %q of review round %d: %w", r.CreatedAt, r.ID, err)
	}
	return t.d.DB.WatchmanOwnerChangedLeaves(ctx, it.SessionID, p.branch, since)
}

// stillWanted is the "task still wanted" check before a round's merge: a
// leaf the session worked that the owner dismissed or put back to todo
// since the round parks; so does a stored obsolete verdict at main's current
// head (origin/<def> fetched in the merge's checkout: a verdict at any other
// head counts as missing). The fetch is the gate's only outside call; no
// model call runs here. Leaves already done
// or dismissed are not judged; a leaf Watchman closed and the agent works
// again is an override (kept, not judged); a leaf the owner keeps passes.
// A leaf Watchman's own relevance close dismissed after the review parks
// the same way. wait is true when a leaf has no verdict at that head yet: it
// is enqueued for the relevance pass and the merge waits, up to
// relevanceWaitMax from the gate's first wait for the item. A fetch that
// fails (or a checkout backed off after one) fails open at once for this
// attempt, the leaves still owed; with no leaf to judge there is no fetch.
// done_already passes (the merge closes the leaf).
func (t *Twin) stillWanted(ctx context.Context, it db.WatchmanItem, p mergePlace, now time.Time) (park string, wait bool, err error) {
	park, wait, err = t.stillWantedOnce(ctx, it, p, now)
	if err == nil && !wait {
		t.gateDone(it.ID)
	}
	return park, wait, err
}

func (t *Twin) stillWantedOnce(ctx context.Context, it db.WatchmanItem, p mergePlace, now time.Time) (park string, wait bool, err error) {
	changed, err := t.ownerChanged(ctx, it, p)
	if err != nil || changed {
		if changed {
			return reasonOwnerChanged, false, nil
		}
		return "", false, err
	}
	if it.RefKind != "round" || it.SessionID == 0 {
		return "", false, nil
	}
	// A leaf Watchman itself dismissed as obsolete after the review (the
	// leaf-start check may have acted on the verdict this gate asked for)
	// keeps the PR out, as its verdict would.
	r, err := t.d.DB.ReviewRoundByID(it.RefID)
	if err != nil || r == nil {
		return "", false, err // ownerChanged read the round just now; gone since is a retry
	}
	since, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		return "", false, fmt.Errorf("parsing the created_at %q of review round %d: %w", r.CreatedAt, r.ID, err)
	}
	if reason, err := t.d.DB.WatchmanSessionObsoleteLeaf(ctx, it.SessionID, p.branch, since); err != nil || reason != "" {
		if reason != "" {
			return reasonObsoletePrefix + reason, false, nil
		}
		return "", false, err
	}
	if t.d.Relevance == nil {
		return "", false, nil
	}
	leaves, err := t.d.DB.WatchmanSessionLeaves(ctx, it.SessionID, p.branch)
	if err != nil {
		return "", false, err
	}
	var want []*db.Target
	rels := map[int64]*db.WatchmanRelevance{}
	for i := range leaves {
		leaf := &leaves[i]
		if leaf.Status == "done" || leaf.Status == "dismissed" {
			continue
		}
		rel, err := t.d.DB.WatchmanRelevanceFor(int64(leaf.ID))
		if err != nil {
			return "", false, err
		}
		switch {
		case rel != nil && rel.OwnerKept:
			continue // the owner keeps it: never obsolete for Watchman
		case rel != nil && rel.ClosedStatus != "" && leaf.Status != rel.ClosedStatus:
			// A leaf Watchman closed is being worked again: the agent's move
			// wins (an override no sweep has seen yet).
			if err := t.overriddenLeaf(int64(leaf.ID)); err != nil {
				return "", false, err
			}
			continue
		}
		want = append(want, leaf)
		rels[int64(leaf.ID)] = rel
	}
	if len(want) == 0 {
		return "", false, nil // nothing to judge: no fetch
	}
	ids := make([]int64, len(want))
	for i, l := range want {
		ids[i] = int64(l.ID)
	}
	// Main's head, fetched under the checkout's shared backoff. A checkout
	// whose fetch fails (a private repository the unattended fetch cannot
	// read, say) does not hold the merge: this attempt fails open at once,
	// the leaves stay owed.
	if t.backedOff(p.dir) {
		t.oweLeaves(ids, p.dir, p.def, it)
		log.Printf("watchman relevance: item %d: main cannot be fetched in its checkout (backed off), merging", it.ID)
		return "", false, nil
	}
	mp, err := t.fetchMain(ctx, p.dir, p.def)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		t.backOff(p.dir)
		t.oweLeaves(ids, p.dir, p.def, it)
		log.Printf("watchman relevance: item %d: %v; merging", it.ID, err)
		return "", false, nil
	}
	var missing []int64
	for _, leaf := range want {
		rel := rels[int64(leaf.ID)]
		switch {
		case rel == nil || rel.MainHead != mp.head:
			missing = append(missing, int64(leaf.ID))
		case rel.Verdict == watchman.RelevanceObsolete:
			return reasonObsoletePrefix + rel.Reason, false, nil
		}
	}
	if len(missing) == 0 {
		return "", false, nil
	}
	t.oweLeaves(missing, p.dir, p.def, it) // owed even when the gate stops waiting
	if first := t.gateFirstWait(it.ID, now); now.Sub(first) >= relevanceWaitMax {
		log.Printf("watchman relevance: item %d: %d tasks still unjudged after %v of waiting, merging", it.ID, len(missing), relevanceWaitMax)
		return "", false, nil
	}
	return "", true, nil
}

// sweepAfterMerge owes a sweep of the armed target of a merge item that
// landed in main: its target, else its session's ticket.
func (t *Twin) sweepAfterMerge(_ context.Context, it db.WatchmanItem) {
	target := it.TargetID
	if it.RefKind == "target" {
		target = it.RefID
	}
	if target == 0 && it.SessionID != 0 {
		var err error
		if target, err = t.d.DB.SessionTicket(it.SessionID); err != nil {
			log.Printf("watchman relevance: item %d: %v", it.ID, err)
			return
		}
	}
	t.oweSweep(target)
}
