package watchmanact

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/watchman"
)

// What the owner wrote in every session a review's approval lets through to a
// merge (spec 2026-12-31-watchman-sub-sessions-view, Part 4 "The merge"): read
// whole before the decision, and again right before its answer is written; the
// Approve's transaction saves what was read. The times and attempts of a failed
// read and of a new line are those of every item (owner_lines.go).

const (
	// reviewLinesLimit is how many characters of the owner's lines a review
	// reads; with more, a word to wait could drown in them.
	reviewLinesLimit     = 40_000
	reasonOwnerWroteMuch = "you wrote more in these sessions than Watchman can read before a merge"
	// reasonTitles is how many sessions a park reason names.
	reasonTitles = 5
)

// quotedTitles lists titles for a park reason.
func quotedTitles(titles []string) string {
	var out []string
	for _, t := range titles[:min(len(titles), reasonTitles)] {
		out = append(out, "“"+watchman.OneLine(t, goneTitleLimit)+"”")
	}
	if more := len(titles) - len(out); more > 0 {
		out = append(out, fmt.Sprintf("%d more", more))
	}
	if last := len(out) - 1; last > 0 {
		return strings.Join(out[:last], ", ") + " and " + out[last]
	}
	return strings.Join(out, "")
}

// askedToWait is what a park over a session nobody can read asks of the owner.
const askedToWait = "check that you did not ask to wait"

// OwnersApprovalSettles reports whether reason parks a review or a merge for a lost
// conversation or a session not handed over (ownerSetLost): his own approval of
// the branch then lets it go on (db.ApproveReviewRoundOn).
func OwnersApprovalSettles(reason string) bool {
	return strings.HasSuffix(reason, "; "+askedToWait) || strings.HasSuffix(reason, "; "+askedToWait+" there")
}

// goneConversations is goneConversation for one session or several.
func goneConversations(titles []string) string {
	if len(titles) == 1 {
		return goneConversation(titles[0])
	}
	return "the conversations of " + quotedTitles(titles) + " are gone; " + askedToWait
}

// notHandedOver is the park reason of a review whose work has sessions Watchman
// does not cover.
func notHandedOver(titles []string) string {
	verb := " is"
	if len(titles) > 1 {
		verb = " are"
	}
	return quotedTitles(titles) + verb + " not handed to Watchman; " + askedToWait + " there"
}

// ownerSetLost is the reason for which read needs the owner's own approval:
// sessions whose lines nobody can read; "" = none.
func ownerSetLost(read ownerlines.SetRead) string {
	var reasons []string
	if len(read.Gone) > 0 {
		reasons = append(reasons, goneConversations(read.Gone))
	}
	if len(read.NotHanded) > 0 {
		reasons = append(reasons, notHandedOver(read.NotHanded))
	}
	return strings.Join(reasons, "; ")
}

// ownerSetPark is the reason for which read leaves the review to the owner; ""
// = none.
func ownerSetPark(read ownerlines.SetRead) string {
	if reason := ownerSetLost(read); reason != "" {
		return reason
	}
	size := 0
	for _, l := range read.Lines {
		size += utf8.RuneCountInString(l.Text)
	}
	if size > reviewLinesLimit {
		return reasonOwnerWroteMuch
	}
	return ""
}

// BranchTargets lists the targets that carry branch of the repository in dir
// (ownerlines.Place.UmbrellaTargets), for every step before a merge. None for
// the default branch: it is no umbrella (umbrellaIn), and all work lands in it.
// def is the host's default branch, from a caller that knows it. Without it the
// local git alone is asked, and only when a target has the branch: a stale
// origin/HEAD then names the wrong one, and with no answer main and master count
// as the default.
func BranchTargets(ctx context.Context, d *db.DB, read RunFunc, dir, branch string, def ...string) ([]int64, error) {
	ids, err := d.TargetsCarrying(ctx, branch)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	branch = strings.TrimSpace(branch)
	if len(def) > 0 {
		if slices.Contains(def, branch) {
			return nil, nil
		}
		return ids, nil
	}
	isDefault := branch == "main" || branch == "master"
	if out, err := read(ctx, dir, "git", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if def := strings.TrimPrefix(strings.TrimSpace(string(out)), "origin/"); def != "" {
			isDefault = branch == def
		}
	}
	if isDefault {
		return nil, nil
	}
	return ids, nil
}

// branchPlace is place's branch for the reader of the owner's lines.
func (j *job) branchPlace(ctx context.Context, round *db.ReviewRound, place ReviewPlace) (ownerlines.Place, error) {
	target, err := workTarget(j.t.d.DB, j.it.SessionID, j.it.TargetID)
	if err != nil {
		return ownerlines.Place{}, err
	}
	umbrellas, err := BranchTargets(ctx, j.t.d.DB, j.t.read, round.FolderRoot, place.Branch)
	if err != nil {
		return ownerlines.Place{}, err
	}
	return ownerlines.Place{WorkbenchID: j.it.WorkbenchID, SessionID: j.it.SessionID, TargetID: target, UmbrellaTargets: umbrellas,
		FolderRoot: round.FolderRoot, Branch: strings.TrimSpace(place.Branch)}, nil
}

// readOwnerSet reads what no approval of the branch has read; false: it could
// not be read, or leaves the review to the owner, and the item was settled.
func (j *job) readOwnerSet(ctx context.Context, round *db.ReviewRound, place ReviewPlace) (ownerlines.SetRead, bool) {
	if j.t.d.OwnerLines == nil {
		return ownerlines.SetRead{}, true
	}
	of, err := j.branchPlace(ctx, round, place)
	var read ownerlines.SetRead
	if err == nil {
		read, err = j.t.d.OwnerLines.Unread(ctx, of)
	}
	if err != nil {
		j.ownerUnread(ctx, err)
		return ownerlines.SetRead{}, false
	}
	if reason := ownerSetPark(read); reason != "" {
		j.forgetDecision()
		j.parkReview(ctx, round, place, reason)
		return ownerlines.SetRead{}, false
	}
	return read, true
}

// ownerSetLines is readOwnerSet for the model; the read is kept for
// ownerSetQuiet.
func (j *job) ownerSetLines(ctx context.Context, round *db.ReviewRound, place ReviewPlace) ([]watchman.OwnerLine, bool) {
	read, ok := j.readOwnerSet(ctx, round, place)
	if !ok {
		return nil, false
	}
	j.ownerSet = read
	var out []watchman.OwnerLine
	for _, l := range read.Lines {
		out = append(out, watchman.OwnerLine{At: l.At.UTC(), Session: watchman.Redact(l.Title), Text: l.Text})
	}
	return out, true
}

// ownerSetQuiet is asked right before the Approve, or before the changes are
// sent: the owner wrote nothing in any session of the work since the decision's
// read. j.ownerSet is then the new read, for saveOwnerSetTx. Otherwise the item
// was put back or settled.
func (j *job) ownerSetQuiet(ctx context.Context, round *db.ReviewRound, place ReviewPlace) bool {
	again, ok := j.readOwnerSet(ctx, round, place)
	if !ok {
		return false
	}
	var newest time.Time
	wrote := false
	for _, l := range again.Lines {
		if slices.ContainsFunc(j.ownerSet.Lines, func(o ownerlines.SetLine) bool {
			return o.SessionID == l.SessionID && ownerlines.Same(o.OwnerLine, l.OwnerLine)
		}) {
			continue
		}
		wrote = true
		if l.At.After(newest) {
			newest = l.At
		}
	}
	if wrote {
		j.holdForOwner(newest)
		return false
	}
	j.ownerSet = again
	return true
}

// saveOwnerSetTx records in the Approve's transaction what the review read.
func (j *job) saveOwnerSetTx(tx *sql.Tx, round *db.ReviewRound, place ReviewPlace) error {
	branch := strings.TrimSpace(place.Branch)
	if branch == "" { // no branch: no later review can tell it is the same work
		return nil
	}
	return db.SaveOwnerReadsTx(tx, round.ID, j.it.WorkbenchID, round.FolderRoot, branch, j.ownerSet.ReadTo)
}
