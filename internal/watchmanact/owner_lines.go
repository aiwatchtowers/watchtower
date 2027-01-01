package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/ownerlines"
	"watchtower/internal/watchman"
)

// What the owner wrote in an item's session (spec
// 2026-12-31-watchman-sub-sessions-view, Part 4 "The twin"): read right before
// the item is decided, for the model, and again right before the decision is
// applied, outside its transaction. A line that came in between drops the
// decision. A failed read is a failed attempt, never "no lines"; a conversation
// that is gone leaves the item to the owner at once. These rules are for the
// items no agent stands and waits for: a check of a command, a permission
// prompt and a merge do not use them. A review of code reads more than its own
// session, by the same times and attempts (review_owner_lines.go).

const (
	reasonOwnerUnread = "could not read what you wrote in this session"
	// ownerUnreadRetry is how long an item waits after a failed read,
	// ownerUnreadAgain after one that follows another.
	ownerUnreadRetry = 30 * time.Second
	ownerUnreadAgain = 5 * time.Minute
	// ownerQuiet is how long after the owner's newest line an item is decided
	// anew.
	ownerQuiet = time.Minute
	// goneTitleLimit caps the session's title in a park reason, in runes.
	goneTitleLimit = 200
)

// goneConversation is the park reason of an item whose session lost a
// conversation.
func goneConversation(title string) string {
	return fmt.Sprintf("the conversation of “%s” is gone; check that you did not ask to wait", watchman.OneLine(title, goneTitleLimit))
}

// ownerLines reads the owner's lines of the item's session for the model and
// keeps the read for ownerQuietSince; false: the item was settled.
func (j *job) ownerLines(ctx context.Context) ([]watchman.OwnerLine, bool) {
	read, ok := j.readOwner(ctx)
	if !ok {
		return nil, false
	}
	j.ownerRead = read
	title := watchman.Redact(read.Title) // the lines were redacted when they were saved
	var out []watchman.OwnerLine
	for _, l := range ownerlines.Newest(read.Lines) {
		out = append(out, watchman.OwnerLine{At: l.At.UTC(), Session: title, Text: l.Text})
	}
	return out, true
}

// readOwner reads the owner's lines of the item's session; false: they could
// not be read, or a conversation is gone, and the item was settled.
func (j *job) readOwner(ctx context.Context) (ownerlines.Read, bool) {
	if j.t.d.OwnerLines == nil || j.it.SessionID == 0 {
		return ownerlines.Read{}, true
	}
	read, err := j.t.d.OwnerLines.Session(ctx, j.it.SessionID)
	switch {
	case err == nil:
		return read, true
	case errors.Is(err, ownerlines.ErrGone):
		j.forgetDecision()
		j.parkAs(ctx, goneConversation(read.Title), db.OwnerLinesGone)
	default:
		j.ownerUnread(ctx, err)
	}
	return ownerlines.Read{}, false
}

// ownerUnread is an attempt that failed on the read: queued again after a wait,
// or parked once it was the MaxAttempts-th.
func (j *job) ownerUnread(ctx context.Context, err error) {
	if j.parent.Err() != nil {
		j.release()
		return
	}
	log.Printf("watchman twin: item %d: the owner's lines of session %d: %s", j.it.ID, j.it.SessionID, logredact.Class(err))
	if j.it.Attempts >= MaxAttempts {
		j.forgetDecision()
		j.park(ctx, reasonOwnerUnread)
		return
	}
	wait := ownerUnreadRetry
	if j.it.Error == reasonOwnerUnread {
		wait = ownerUnreadAgain
	}
	j.requeue(j.now().Add(wait), reasonOwnerUnread)
}

// forgetDecision drops a decision that is not applied; only its cost counts.
func (j *job) forgetDecision() {
	if j.dec != nil {
		j.dec = &watchman.Decision{Usage: j.dec.Usage}
	}
}

// ownerWroteSince reads the lines again and reports whether there is one that
// read did not have, and the time of the newest of those; ok is false when the
// item was settled.
func (j *job) ownerWroteSince(ctx context.Context, read ownerlines.Read) (newest time.Time, wrote, ok bool) {
	again, ok := j.readOwner(ctx)
	if !ok {
		return time.Time{}, false, false
	}
	for _, l := range again.Lines {
		if slices.ContainsFunc(read.Lines, func(o db.OwnerLine) bool { return o.At.Equal(l.At) && o.Text == l.Text }) {
			continue
		}
		wrote = true
		if l.At.After(newest) {
			newest = l.At
		}
	}
	return newest, wrote, true
}

// ownerQuietSince is asked right before a decision is applied: the owner wrote
// nothing since the lines it was made with were read. Otherwise the item was
// put back or settled.
func (j *job) ownerQuietSince(ctx context.Context) bool {
	newest, wrote, ok := j.ownerWroteSince(ctx, j.ownerRead)
	if ok && wrote {
		j.holdForOwner(newest)
	}
	return ok && !wrote
}

// holdForOwner puts the item back until ownerQuiet after the owner's newest
// line, its attempt unspent: it is decided anew, with that line.
func (j *job) holdForOwner(newest time.Time) {
	if now := j.now(); newest.After(now) { // another clock wrote it
		newest = now
	}
	log.Printf("watchman twin: item %d: the owner wrote in session %d meanwhile, decided again", j.it.ID, j.it.SessionID)
	j.releaseUntil(newest.Add(ownerQuiet))
}
