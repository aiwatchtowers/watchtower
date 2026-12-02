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
// §1 step 3, §3 "Before merge") and the sweep after a merge into main.

// Park reasons of the "still wanted" check (exact copy).
const (
	reasonOwnerChanged   = "the owner changed the task after the review"
	reasonObsoletePrefix = "the task looks obsolete: "
)

// stillWanted is the "task still wanted" check before a round's merge: a
// leaf the session worked that the owner dismissed or put back to todo
// since the round was made parks; so does a leaf the relevance check finds
// obsolete on main. A done_already verdict passes (the merge closes it), and
// so does a failed fetch or call (fails open toward the work). A target
// item (an umbrella's final merge) has no task of its own: it passes. The
// error is a board read that failed.
func (t *Twin) stillWanted(ctx context.Context, it db.WatchmanItem, p mergePlace) (string, error) {
	if it.RefKind != "round" || it.SessionID == 0 {
		return "", nil
	}
	r, err := t.d.DB.ReviewRoundByID(it.RefID)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", fmt.Errorf("review round %d is gone", it.RefID)
	}
	since, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		return "", fmt.Errorf("parsing the created_at %q of review round %d: %w", r.CreatedAt, r.ID, err)
	}
	changed, err := t.d.DB.WatchmanOwnerChangedLeaves(ctx, it.SessionID, p.branch, since)
	if err != nil {
		return "", err
	}
	if changed {
		return reasonOwnerChanged, nil
	}
	if t.d.Relevance == nil {
		return "", nil
	}
	leaves, err := t.d.DB.WatchmanSessionLeaves(ctx, it.SessionID, p.branch)
	if err != nil {
		return "", err
	}
	var place *mainPlace
	for i := range leaves {
		leaf := &leaves[i]
		if i >= RelevancePerPass {
			break
		}
		rel, err := t.d.DB.WatchmanRelevanceFor(int64(leaf.ID))
		if err != nil {
			return "", err
		}
		if rel != nil && rel.ClosedStatus != "" && !rel.OwnerKept {
			// A leaf Watchman closed is being worked again: the agent's move
			// wins (an override no sweep has seen yet).
			if err := t.overriddenLeaf(int64(leaf.ID)); err != nil {
				return "", err
			}
			continue
		}
		if rel != nil && rel.OwnerKept {
			continue // the owner keeps it: never obsolete for Watchman
		}
		if place == nil {
			mp, err := t.fetchMain(ctx, p.dir, p.def)
			if err != nil {
				log.Printf("watchman relevance: item %d: %v", it.ID, err)
				return "", nil
			}
			place = &mp
		}
		v, err := t.judge(ctx, *place, leaf)
		if err != nil {
			log.Printf("watchman relevance: item %d, target %d: %v", it.ID, leaf.ID, err)
			continue
		}
		if err := t.d.DB.PutWatchmanRelevance(db.WatchmanRelevance{TargetID: int64(leaf.ID), MainHead: place.head,
			Verdict: v.Verdict, Reason: v.Reason, Commits: joinCommits(v.Commits), CheckedAt: t.d.Clock()}); err != nil {
			log.Printf("watchman relevance: %v", err)
		}
		if v.Verdict == watchman.RelevanceObsolete {
			return reasonObsoletePrefix + v.Reason, nil
		}
	}
	return "", nil
}

// sweepAfterMerge sweeps the armed target of a merge item that landed in
// main: its target, else its session's ticket.
func (t *Twin) sweepAfterMerge(ctx context.Context, it db.WatchmanItem) {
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
	t.SweepRelevance(ctx, target)
}
