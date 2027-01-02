package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/logredact"
	"watchtower/internal/ownerlines"
	"watchtower/internal/watchman"
)

// What the owner wrote, for an item whose agent stands and waits: a check of a
// command and a permission prompt (spec 2026-12-31-watchman-sub-sessions-view,
// Part 4 "When the agent stands and waits"). Nothing here pauses, holds or parks:
// a failed read is tried again at once, a line that came in starts the decision
// again at once with it, and after the third of either the agent is refused and
// told to try again. Only a conversation that is gone goes to the owner, as no
// new try would help.

const (
	ownerWaitReads  = 3 // failed reads of one item, all its reads together
	ownerWaitStarts = 3 // decisions of one item
	// tryAgain ends the reason the agent gets for a refusal of the moment
	// (db.GuardOwnerUnread, db.GuardOwnerWriting).
	tryAgain = "; try again in a minute"
)

// errItemTakenBack: the session is not handed over any more, so it is not read
// and nothing says what the owner wrote since.
var errItemTakenBack = errors.New("the session was taken back")

// tryAgainError refuses the item for the moment; its text is the item's error.
type tryAgainError struct{ errText string }

func (e tryAgainError) Error() string  { return e.errText }
func (e tryAgainError) reason() string { return e.errText + tryAgain }

// goneError leaves the item to the owner, for reason.
type goneError struct{ reason string }

func (e goneError) Error() string { return e.reason }

// decideWaiting runs decide with the owner's lines, again when he wrote
// meanwhile. decide reports settled when its answer is Go's own, which no line
// changes: the lines are then not read again. What decide did counts only when
// the error is nil; else it is decide's, a tryAgainError, a goneError,
// errItemTakenBack or the end of ctx.
func (j *job) decideWaiting(ctx context.Context, decide func([]watchman.OwnerLine) (settled bool, err error)) error {
	failed := 0
	read, err := j.readWaiting(ctx, &failed)
	if err != nil {
		return err
	}
	for start := 1; ; start++ {
		began := time.Now()
		if settled, err := decide(shownLines(read)); err != nil || settled {
			return err
		}
		again, err := j.readWaiting(ctx, &failed)
		if err != nil {
			return err
		}
		if _, wrote := newLines(read, again); !wrote {
			return nil
		}
		log.Printf("watchman twin: item %d: the owner wrote in session %d meanwhile", j.it.ID, j.it.SessionID)
		// One that would outlast the lease ends nowhere.
		end, limited := ctx.Deadline()
		if start == ownerWaitStarts || (limited && time.Until(end) < time.Since(began)) {
			return tryAgainError{db.GuardOwnerWriting}
		}
		read = again
	}
}

// readWaiting reads the owner's lines of the item's session, at once again after
// a failure; failed counts those of the item.
func (j *job) readWaiting(ctx context.Context, failed *int) (ownerlines.Read, error) {
	if j.t.d.OwnerLines == nil || j.it.SessionID == 0 {
		return ownerlines.Read{}, nil
	}
	for {
		read, err := j.t.d.OwnerLines.Session(ctx, j.it.SessionID)
		if read.NotCovered || (err == nil && len(read.Lines) == 0) {
			if err = j.stillCovered(); err == nil && read.NotCovered {
				err = ownerlines.ErrNotCovered // handed over again since: read anew
			}
		}
		switch {
		case err == nil:
			return read, nil
		case errors.Is(err, ownerlines.ErrGone):
			return ownerlines.Read{}, goneError{goneConversation(read.Title)}
		case errors.Is(err, errItemTakenBack):
			return ownerlines.Read{}, err
		case ctx.Err() != nil:
			return ownerlines.Read{}, fmt.Errorf("reading the owner's lines: %w", ctx.Err())
		}
		log.Printf("watchman twin: item %d: the owner's lines of session %d: %s", j.it.ID, j.it.SessionID, logredact.Class(err))
		if *failed++; *failed >= ownerWaitReads {
			return ownerlines.Read{}, tryAgainError{db.GuardOwnerUnread}
		}
	}
}

// stillCovered is asked when a read has no lines, or was none as the session was
// not covered: that means "he wrote nothing new" only of a covered session.
func (j *job) stillCovered() error {
	covered, err := j.t.d.DB.WatchmanSessionArmed(j.it.SessionID)
	if err != nil || covered {
		return err //nolint:wrapcheck // names the read
	}
	if item, err := j.t.d.DB.WatchmanItemCovered(j.it.SessionID, j.it.TargetID); err != nil || !item {
		return errors.Join(err, errItemTakenBack)
	}
	return ownerlines.ErrNotCovered
}

// addUsage is the cost of two calls of one item.
func addUsage(a, b *digest.Usage) *digest.Usage {
	if a == nil || b == nil {
		if a == nil {
			return b
		}
		return a
	}
	sum := *b
	sum.Add(a.Tokens)
	return &sum
}
