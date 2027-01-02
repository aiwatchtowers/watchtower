package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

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

// OwnerApprovalNeeded is the error of a merge that only an approval by the owner
// lets go on; its text is the park reason.
type OwnerApprovalNeeded struct{ Reason string }

func (e *OwnerApprovalNeeded) Error() string { return e.Reason }

// ownerWrote reports whether the owner wrote, in any session whose work lands
// with the item's branch, a line that no approval of the branch has read. The
// error is errOwnerUnread, or an OwnerApprovalNeeded for a session that lost a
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
		return false, &OwnerApprovalNeeded{reason}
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

// OwnerWroteBeforeMerge is ownerWrote for the merge of pr that session runner
// runs itself, which may have no approval to count from
// (ownerlines.Reader.SinceMergeMoment). Its sessions are those of pr's branch and
// runner. The daemon asks before it gives a pass, the guard hook before the pass
// is taken. It runs no git but the reader's own. Without pr's branch the other
// sessions of the work cannot be found, so that is a failed read.
func OwnerWroteBeforeMerge(ctx context.Context, d *db.DB, lines *ownerlines.Reader, runner int64, pr db.GuardPR) (bool, error) {
	if strings.TrimSpace(pr.Branch) == "" {
		return false, errors.New("the branch of the pull request is not known")
	}
	session, err := d.GetTerminalSession(runner)
	if err != nil {
		return false, fmt.Errorf("reading session %d: %w", runner, err)
	}
	of := ownerlines.Place{WorkbenchID: session.WorkbenchID.Int64, Branch: strings.TrimSpace(pr.Branch), PR: pr}
	round, err := d.NewestApproval(ctx, of.WorkbenchID, of.Branch, pr.Folder)
	if err != nil {
		return false, err
	}
	owners := false
	if round != nil {
		of.FolderRoot, of.SessionID = round.FolderRoot, round.SessionID.Int64
		// The pull request still is what he approved.
		if round.HeadSHA != "" && round.HeadSHA == pr.Head {
			if owners, err = d.OwnersApproval(ctx, round.ID); err != nil {
				return false, err
			}
		}
	}
	// The default branch is known, so no git is asked for it.
	if of.UmbrellaTargets, err = BranchTargets(ctx, d, nil, "", of.Branch, pr.Default); err != nil {
		return false, err
	}
	wrote, err := lines.SinceMergeMoment(ctx, of, runner)
	var lost *ownerlines.LostError
	if errors.As(err, &lost) {
		if owners {
			return wrote, nil
		}
		return false, &OwnerApprovalNeeded{ownerSetLost(ownerlines.SetRead{Gone: lost.Gone, NotHanded: lost.NotHanded})}
	}
	return wrote, err
}

// MergeLeftToOwner is why an answer of OwnerWroteBeforeMerge leaves the merge to
// the owner, "" when it does not; failed: it could not be told.
func MergeLeftToOwner(wrote bool, err error) (why string, failed error) {
	var needed *OwnerApprovalNeeded
	switch {
	case errors.As(err, &needed):
		return needed.Reason, nil
	case err != nil:
		return "", err
	case wrote:
		return "the owner wrote in this session after the last review", nil
	}
	return "", nil
}

// stopsForOwnerWrote settles the item when the owner wrote after the approval, or
// when that is not known, and reports that it did. pr nil = a task into its
// umbrella.
func (j *job) stopsForOwnerWrote(ctx context.Context, p mergePlace, pr *PRInfo) bool {
	wrote, err := j.ownerWrote(ctx)
	var needed *OwnerApprovalNeeded
	switch {
	case errors.As(err, &needed):
		j.park(ctx, needed.Reason)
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
