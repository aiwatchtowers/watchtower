package ownerlines

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
)

// setLimit bounds the read of a whole set; a session not reached by then is a
// failed read. A caller with less time sets its own.
const setLimit = time.Minute

// ErrNotCovered is for a caller to whom a read with Read.NotCovered is a failure:
// Watchman does not have the session, so it was not read.
var ErrNotCovered = errors.New("the session is not handed over")

// Place is a branch and the session whose work on it is reviewed or merged.
type Place struct {
	// SessionID is that session, TargetID its target; 0 = none.
	WorkbenchID, SessionID, TargetID int64
	// UmbrellaTargets are the targets that carry Branch: every session on one or
	// under one belongs to the branch. watchmanact.BranchTargets finds them.
	UmbrellaTargets []int64
	// FolderRoot is the checkout of the branch's review rounds: approvals count
	// by it and Branch.
	FolderRoot, Branch string
	// PR is the pull request that merges Branch, for SinceMergeMoment.
	PR db.GuardPR
}

// LostError is the sessions whose lines nobody can read, as SetRead has them:
// the merge needs the owner's own approval.
type LostError struct{ Gone, NotHanded []string }

func (e *LostError) Error() string {
	return fmt.Sprintf("%d sessions lost a conversation, %d are not handed over", len(e.Gone), len(e.NotHanded))
}

// SinceMergeMoment reports whether the owner wrote, in a session of p's set or
// of that of session runner, which runs the merge of p.PR, since the last of: the
// session's hand-over, the last approval of the branch that read the session,
// the last merge of the branch that landed, his last yes to a merge of it. It
// reads as Unread does, within ctx. An ErrUnread says nothing; with a LostError
// wrote is still right for the sessions that were read.
func (r *Reader) SinceMergeMoment(ctx context.Context, p Place, runner int64) (wrote bool, err error) {
	settled, err := r.db.MergeSettledAt(ctx, p.WorkbenchID, p.PR)
	if err != nil {
		return false, unread(runner, err)
	}
	if p.SessionID == 0 {
		p.SessionID = runner
	}
	read, err := r.unreadBy(ctx, p, runner)
	if err != nil {
		return false, err
	}
	// A line in the second of a moment came after it.
	settled = settled.Truncate(time.Second)
	wrote = slices.ContainsFunc(read.Lines, func(l SetLine) bool { return !l.At.Before(settled) })
	if len(read.Gone)+len(read.NotHanded) > 0 {
		return wrote, &LostError{Gone: read.Gone, NotHanded: read.NotHanded}
	}
	return wrote, nil
}

// MergeSet lists the sessions whose owner's lines count before p's branch is
// merged (db.WatchmanMergeSet), by id.
func (r *Reader) MergeSet(ctx context.Context, p Place) ([]int64, error) {
	return r.mergeSet(ctx, p, 0)
}

// mergeSet is MergeSet with session runner (0 = none), which runs the merge: it
// need not be p's, and what stands around it lands too.
func (r *Reader) mergeSet(ctx context.Context, p Place, runner int64) ([]int64, error) {
	return db.WatchmanMergeSet(ctx, r.db, db.MergeSetOf{WorkbenchID: p.WorkbenchID, SessionID: p.SessionID, RunnerID: runner, //nolint:wrapcheck // names the read
		UmbrellaTargets: p.UmbrellaTargets, Branch: p.Branch})
}

// SetLine is an owner's line with the session he wrote it in.
type SetLine struct {
	SessionID int64
	Title     string
	db.OwnerLine
}

// SetRead is what no approval of a branch has read in its set.
type SetRead struct {
	Lines []SetLine // by time
	// ReadTo is, by session, what an approval made with this read has read
	// (readUpTo), for db.SaveOwnerReadsTx as it is.
	ReadTo map[int64]time.Time
	// Gone are the titles of the sessions that lost a conversation, NotHanded of
	// those Watchman does not cover and that may have a line (unhanded). Only the
	// owner's approval of the branch settles one.
	Gone, NotHanded []string
}

// oneMoment is how long a read of a set may take and still count as made at one
// moment; setTries is how often it is made for that.
const (
	oneMoment = time.Second
	setTries  = 3
)

// errNotOneMoment comes with ErrUnread for a set that took longer than oneMoment
// each time.
var errNotOneMoment = errors.New("the sessions could not be read at one moment")

// Unread reads every session of p's set and returns what no approval of the
// branch has read, within a minute or ctx's own shorter time. Any failed read is
// an ErrUnread for the whole set. A lost conversation is no error here, settled
// for other decisions or not.
//
// The owner may write into a session already read while the others are. So a
// read that took longer than oneMoment is made again, from where the last one
// ended, and one that never gets under it is a failed read.
func (r *Reader) Unread(ctx context.Context, p Place) (SetRead, error) {
	return r.unreadBy(ctx, p, p.SessionID)
}

// unreadBy is Unread of p's set and of that of session runner (mergeSet).
func (r *Reader) unreadBy(ctx context.Context, p Place, runner int64) (SetRead, error) {
	ctx, cancel := context.WithTimeout(ctx, setLimit)
	defer cancel()
	for range setTries {
		start := r.now()
		read, err := r.readSet(ctx, p, runner)
		if err != nil {
			return SetRead{}, err
		}
		if r.now().Sub(start) <= oneMoment {
			return read, nil
		}
	}
	return SetRead{}, unread(p.SessionID, errNotOneMoment)
}

// readSet is one try of unreadBy. What is the same for all its sessions, the live
// ones and a folder's worktrees, is asked once.
func (r *Reader) readSet(ctx context.Context, p Place, runner int64) (SetRead, error) {
	ctx = agentfiles.WithOneWorktreeList(withOneLiveAnswer(ctx))
	ids, err := r.mergeSet(ctx, p, runner)
	if err != nil {
		return SetRead{}, unread(p.SessionID, err)
	}
	if runner != p.SessionID && !slices.Contains(ids, runner) {
		ids = append(ids, runner)
	}
	approved, owner, err := r.db.OwnerApprovals(ctx, p.WorkbenchID, p.FolderRoot, p.Branch)
	if err != nil {
		return SetRead{}, unread(p.SessionID, err)
	}
	s := setPass{Reader: r, owner: owner}
	if p.SessionID != 0 {
		own, err := r.db.OwnerSessionNow(ctx, p.SessionID)
		if err != nil {
			return SetRead{}, unread(p.SessionID, err)
		}
		if own != nil {
			s.since = own.Since
		}
	}
	out := SetRead{ReadTo: map[int64]time.Time{}}
	for _, id := range ids {
		to := owner
		if approved[id].After(to) {
			to = approved[id]
		}
		read, notHanded, err := s.session(ctx, id, to)
		if err != nil {
			return SetRead{}, err
		}
		for _, l := range linesAfter(read.Lines, to) {
			out.Lines = append(out.Lines, SetLine{SessionID: id, Title: read.Title, OwnerLine: l})
		}
		switch {
		case !read.GoneAt.IsZero() && !read.GoneAt.Before(owner):
			out.Gone = append(out.Gone, read.Title)
		case notHanded:
			out.NotHanded = append(out.NotHanded, read.Title)
		}
		if upTo := readUpTo(read); upTo.After(to) {
			to = upTo
		}
		if !to.IsZero() {
			out.ReadTo[id] = to
		}
	}
	slices.SortStableFunc(out.Lines, func(a, b SetLine) int { return a.At.Compare(b.At) })
	return out, nil
}

// setPass is one read of a set.
type setPass struct {
	*Reader
	since time.Time // the hand-over of the branch's own session; zero = not known
	owner time.Time // the owner's own approvals cover every session up to it
}

// session reads session id, of which approvals have read up to approved.
// Read.ReadTo is zero when nothing says how far it was read.
func (s setPass) session(ctx context.Context, id int64, approved time.Time) (read Read, notHanded bool, err error) {
	if err := ctx.Err(); err != nil {
		return Read{}, false, unread(id, err)
	}
	start := s.now()
	saved, lines, err := s.db.OwnerSessionSaved(id)
	if err != nil {
		return Read{}, false, unread(id, err)
	}
	now, err := s.db.OwnerSessionNow(ctx, id)
	if err != nil {
		return Read{}, false, unread(id, err)
	}
	if saved != nil {
		read = result(*saved, lines, start)
	}
	switch {
	case now == nil && saved == nil: // deleted since the set was made
		return Read{}, false, unread(id, errNoSession)
	case now == nil:
		return read, false, nil
	}
	read.SessionID, read.Title = id, now.Title
	if now.Since.IsZero() {
		return read, s.unhanded(ctx, now, saved), nil
	}
	if !now.Working && !now.StateAt.IsZero() && !s.owner.IsZero() && !reportedAfter(now.StateAt, s.owner) {
		read.GoneAt = time.Time{} // the owner approved after its last turn
		return read, false, nil
	}
	if !approved.IsZero() && savedToEnd(now, saved) &&
		!s.grew(ctx, db.OwnerSaveState{SessionID: id, Current: now.Current}, 1) {
		return read, false, nil
	}
	read, err = s.Session(ctx, id)
	if err != nil && !errors.Is(err, ErrGone) {
		return Read{}, false, err
	}
	if read.NotCovered { // taken back meanwhile: that it has no new line says nothing
		return Read{}, false, unread(id, ErrNotCovered)
	}
	return read, false, nil
}

// unhanded decides about a session of the set that Watchman does not cover, now
// with what is saved of it. Its transcript is not read (WATCHMAN-04); it is
// "not handed over" when he may have written there what nobody saw: it had a
// turn, perhaps, since the branch's own session was handed over, that is
// neither saved nor older than an approval of the owner's. A turn that runs, or
// may run, is newer than any approval; one whose agent was killed in it is as
// old as its report. With no time of a turn no approval is known to cover
// it, so each round's review names the session again.
func (s setPass) unhanded(ctx context.Context, session *db.OwnerSessionNow, saved *db.OwnerSession) bool {
	now := *session
	now.Working = now.Working && s.mayRun(ctx, now.SessionID, now.StateAt)
	switch {
	case !now.Ran, savedToEnd(&now, saved):
		return false
	case now.Working, now.StateAt.IsZero():
		return true
	}
	return reportedAfter(now.StateAt, s.since) && (s.owner.IsZero() || reportedAfter(now.StateAt, s.owner))
}

// savedToEnd reports whether what is saved of a session has its last turn.
func savedToEnd(now *db.OwnerSessionNow, saved *db.OwnerSession) bool {
	return saved != nil && !now.Working && !now.StateAt.IsZero() && !reportedAfter(now.StateAt, saved.SavedAt) &&
		(now.Current == "" || saved.Conversations[now.Current].Complete)
}

// readUpTo is what an approval made with read has read: every line before its
// second, and as many lines of that second as its nanoseconds say. A line's
// time may be a whole second, so one written right after the read looks as old
// as the last one in it; by the count it is still a new one.
func readUpTo(read Read) time.Time {
	to := read.ReadTo
	for _, l := range read.Lines {
		if l.At.After(to) {
			to = l.At
		}
	}
	to = to.Truncate(time.Second)
	n := 0
	for _, l := range read.Lines {
		if !l.At.Before(to) {
			n++
		}
	}
	return to.Add(time.Duration(n))
}

// linesAfter is the lines, sorted by time, that an approval did not have; to is
// up to when it read (readUpTo). One of the owner's own counts no line of its second:
// what he wrote in it came after.
func linesAfter(lines []db.OwnerLine, to time.Time) []db.OwnerLine {
	second := to.Truncate(time.Second)
	from := 0
	for from < len(lines) && lines[from].At.Before(second) {
		from++
	}
	for n := to.Sub(second); n > 0 && from < len(lines) && lines[from].At.Before(second.Add(time.Second)); n-- {
		from++
	}
	return lines[from:]
}
