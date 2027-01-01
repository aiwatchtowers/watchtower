package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/ownerlines"
)

// What the owner wrote after the review that approved a branch (spec
// 2026-12-31-watchman-sub-sessions-view, Part 4 "The merge"). A merge has no
// model decision, so Go does not judge what a line says: one that no approval of
// the branch has read makes the merge the owner's (stopForOwner), for as long as
// that approval stands. It can only stop a merge. The lines are read where
// Watchman lands a branch or has it landed: right before the merge call (mergePR),
// before the agent is asked to merge and again before that line is typed
// (mergeIntoUmbrella, fixStillOurs), before a session is started to do it
// (mergeStillOurs), and on each pass that waits for it (waitFix). A request to
// fix a conflict or CI merges nothing and does not ask.

// errOwnerUnread is a session of the work that could not be read: a failed
// attempt of the merge (fail), whose last one parks with these words.
var errOwnerUnread = errors.New(reasonOwnerUnread)

// ownerApprovalNeeded is the error of a merge that only an approval by the owner
// lets go on; its text is the park reason.
type ownerApprovalNeeded struct{ reason string }

func (e *ownerApprovalNeeded) Error() string { return e.reason }

// ownerWrote reports whether the owner wrote, in any session whose work lands
// with the item's branch, a line that no approval of the branch has read. The
// error is errOwnerUnread, or an ownerApprovalNeeded for a session that lost a
// conversation or that Watchman does not cover. It reads transcripts, for up to
// the set's own minute: never call it inside a transaction, and look again after
// it at what may have changed meanwhile.
func (j *job) ownerWrote(ctx context.Context) (wrote bool, err error) {
	if j.t.d.OwnerLines == nil {
		return false, nil
	}
	of, owners, err := j.approvedPlace(ctx)
	var read ownerlines.SetRead
	if err == nil {
		read, err = j.t.d.OwnerLines.Unread(ctx, of)
	}
	if err != nil {
		log.Printf("watchman twin: item %d: the owner's lines before the merge: %s", j.it.ID, logredact.Class(err))
		return false, errOwnerUnread
	}
	// His own approval of this very round settles these, whatever is known of
	// the time of their last turn.
	if reason := ownerSetLost(read); reason != "" && !owners {
		return false, &ownerApprovalNeeded{reason}
	}
	return len(read.Lines) > 0, nil
}

// approvedPlace is the item's branch for the reader of the owner's lines, as
// approved by the round the item rests on: in that round's folder, not the one
// the item was queued for. owners: the owner approved that round himself.
func (j *job) approvedPlace(ctx context.Context) (of ownerlines.Place, owners bool, err error) {
	id := j.it.RoundID
	if j.it.RefKind == "round" {
		id = j.it.RefID
	}
	round, err := j.t.d.DB.ReviewRoundByID(id)
	if err != nil {
		return of, false, err
	}
	if round == nil {
		return of, false, fmt.Errorf("review round %d is gone", id)
	}
	if owners, err = j.t.d.DB.OwnersApproval(ctx, id); err != nil {
		return of, false, err
	}
	of = ownerlines.Place{WorkbenchID: j.it.WorkbenchID, SessionID: j.it.SessionID, TargetID: j.it.TargetID,
		FolderRoot: round.FolderRoot, Branch: j.place.branch}
	if of.SessionID == 0 { // an umbrella's final merge
		of.SessionID = round.SessionID.Int64
	}
	of.UmbrellaTargets, err = BranchTargets(ctx, j.t.d.DB, j.t.read, round.FolderRoot, j.place.branch, j.place.def)
	return of, owners, err
}

// stopsForOwnerWrote settles the item when the owner wrote after the approval, or
// when that is not known, and reports that it did. pr nil = a task into its
// umbrella.
func (j *job) stopsForOwnerWrote(ctx context.Context, p mergePlace, pr *PRInfo) bool {
	wrote, err := j.ownerWrote(ctx)
	var needed *ownerApprovalNeeded
	switch {
	case errors.As(err, &needed):
		j.park(ctx, needed.reason)
	case err != nil:
		j.fail(ctx, err)
	case !wrote:
		return false
	case pr != nil:
		j.stopPRForOwner(ctx, p, pr, db.OwnerMergeWrote)
	default:
		j.stopForOwner(ctx, p, nil, db.OwnerMergeWrote)
	}
	return true
}

// ownerWroteStops reports whether the owner stopped this merge with a line, for
// as long as its approval stands.
func (j *job) ownerWroteStops() bool {
	return j.it.OwnerMergeCard != nil && j.it.OwnerMergeCard.Reason == db.OwnerMergeWrote
}
