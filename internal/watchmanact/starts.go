package watchmanact

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The start path's limits: at most MaxStartsPerDay automatic starts per target
// in any 24 hours (drive, fix and restart together), and a start that failed
// is retried no sooner than StartRetryAfter after the previous failure, at
// most MaxAttempts times in all.
const (
	MaxStartsPerDay = 10
	StartRetryAfter = 10 * time.Minute
	startWindow     = 24 * time.Hour
)

// StartReq asks for one automatic start of an agent on a target.
type StartReq struct {
	WorkbenchID, TargetID int64
	// ItemID is the journal item that asked (0 = none): finished by the start
	// path itself when a cap or a spent retry ends the request.
	ItemID int64
	Cause  string // db.WatchmanStartDrive | WatchmanStartFix | WatchmanStartRestart
	Brief  string
	// CapCause is the cause the cap card names: "the target keeps restarting
	// — last cause: <CapCause>".
	CapCause string
	// FailPark, when set with ItemID, is the park reason prefix of the
	// requesting item on the third failed start (instead of a drive card).
	FailPark string
	// Replacing is the session a restart replaces: it does not count as the
	// target's live session.
	Replacing int64
}

// canStart reports whether a start for r may be made now, without making it:
// the target is still armed, no other live armed session is on it, the daily
// cap is not reached and the retry rule allows another try. A target at the
// cap gets its cap card here (once a day), so a caller that stops short on a
// false answer leaves the owner one card.
func (t *Twin) canStart(ctx context.Context, r StartReq) (ok bool, err error) {
	switch r.Cause {
	case db.WatchmanStartDrive, db.WatchmanStartFix, db.WatchmanStartRestart:
	default:
		return false, fmt.Errorf("watchman start on target %d: unknown cause %q", r.TargetID, r.Cause)
	}
	armed, err := t.d.DB.WatchmanStartArmed(0, r.TargetID)
	if err != nil || !armed {
		return false, err
	}
	if t.d.LiveForTarget != nil {
		id, live, err := t.d.LiveForTarget(ctx, r.TargetID)
		if err != nil {
			return false, fmt.Errorf("watchman start on target %d: reading its live session: %w", r.TargetID, err)
		}
		if live && id != r.Replacing {
			return false, nil
		}
	}
	now := t.d.Clock()
	since := now.Add(-startWindow)
	n, err := t.d.DB.CountWatchmanStarts(r.TargetID, since)
	if err != nil {
		return false, err
	}
	if n >= MaxStartsPerDay {
		return false, t.parkCap(ctx, r, now)
	}
	failed, last, err := t.d.DB.WatchmanFailedStarts(r.TargetID, r.Cause, r.ItemID, since)
	if err != nil {
		return false, err
	}
	if failed >= MaxAttempts || (failed > 0 && now.Before(last.Add(StartRetryAfter))) {
		return false, nil
	}
	return true, nil
}

// parkCap writes the target's cap card unless one was written in the last
// day, and finishes the requesting item superseded in the same transaction.
// The card's ref is ('start', -<newest start id>): the negative keeps it off
// the start-failure card, which holds the failing start's own id.
func (t *Twin) parkCap(ctx context.Context, r StartReq, now time.Time) error {
	card := db.WatchmanStartCard{WorkbenchID: r.WorkbenchID, TargetID: r.TargetID, Category: db.WatchmanCardCap,
		ParkReason: "the target keeps restarting — last cause: " + r.CapCause, ItemID: r.ItemID}
	already, err := t.d.DB.WatchmanCapParkSince(r.TargetID, now.Add(-startWindow))
	if err != nil {
		return err
	}
	if already {
		if r.ItemID == 0 {
			return nil
		}
		_, err := t.d.DB.ParkWatchmanItemSuperseded(ctx, r.ItemID, now)
		return err
	}
	latest, err := t.d.DB.LatestWatchmanStartID(r.TargetID)
	if err != nil {
		return err
	}
	card.RefID = -latest
	return t.d.DB.ParkWatchmanStartCard(ctx, card, now)
}

// startForTarget makes one automatic start on r.TargetID through StartSession
// when canStart allows it. The start is claimed first (atomically against the
// daily cap), so a crash between the claim and the start still counts; a
// failed start stays counted and, on the MaxAttempts-th failure for the same
// (target, cause, item), ends in one card — or, with r.FailPark, in the
// requesting item parked. started is false when nothing was started; err only
// for a start that failed short of that final card or for a read that failed.
func (t *Twin) startForTarget(ctx context.Context, r StartReq) (started bool, err error) {
	if _, busy := t.targetStarts.LoadOrStore(r.TargetID, true); busy {
		return false, nil // a start for this target is under way in this process
	}
	defer t.targetStarts.Delete(r.TargetID)
	if ok, err := t.canStart(ctx, r); err != nil || !ok {
		return false, err
	}
	now := t.d.Clock()
	id, ok, err := t.d.DB.ClaimWatchmanStart(ctx, db.WatchmanStart{TargetID: r.TargetID, Cause: r.Cause, ItemID: r.ItemID, StartedAt: now},
		MaxStartsPerDay, now.Add(-startWindow))
	if err != nil {
		return false, err
	}
	if !ok { // another writer took the last slot since canStart
		return false, t.parkCap(ctx, r, now)
	}
	if err := t.d.StartSession(ctx, r.WorkbenchID, r.TargetID, r.Brief); err != nil {
		return false, t.startFailed(ctx, r, id, err)
	}
	// StartSession reports no session id: the row is marked made, session 0.
	if err := t.d.DB.MarkWatchmanStartOK(id, 0); err != nil {
		return true, fmt.Errorf("watchman start on target %d made, marking it: %w", r.TargetID, err)
	}
	return true, nil
}

// startFailed settles a failed start id: an error for the caller while tries
// remain, the final card (or the item's park) on the MaxAttempts-th.
func (t *Twin) startFailed(ctx context.Context, r StartReq, id int64, startErr error) error {
	now := t.d.Clock()
	failed, _, err := t.d.DB.WatchmanFailedStarts(r.TargetID, r.Cause, r.ItemID, now.Add(-startWindow))
	if err != nil {
		return fmt.Errorf("watchman start on target %d failed (%v): %w", r.TargetID, startErr, err)
	}
	if failed < MaxAttempts {
		return fmt.Errorf("watchman start on target %d failed (try %d of %d): %w", r.TargetID, failed, MaxAttempts, startErr)
	}
	text := watchman.Clip(startErr.Error(), errorTextLimit)
	if r.FailPark != "" && r.ItemID != 0 {
		_, err := t.d.DB.ParkWatchmanItemOpen(ctx, r.ItemID, r.FailPark+" (the session did not start: "+text+")", now)
		return err
	}
	return t.d.DB.ParkWatchmanStartCard(ctx, db.WatchmanStartCard{WorkbenchID: r.WorkbenchID, TargetID: r.TargetID, RefID: id,
		Category: db.WatchmanCardStartFailed, ParkReason: startFailedPrefix + text, ItemID: r.ItemID}, now)
}
