package daemon

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
)

// watchmanCheckinTick is how often due check-ins are looked for (spec
// 2026-12-14-watchman-checkin-design §2): a slot fires at most a minute late.
const watchmanCheckinTick = 60 * time.Second

// CheckinOutcome is how one check-in run ended; each maps to the write that
// ends its claim (db.FinishWatchmanCheckin and its siblings).
type CheckinOutcome int

const (
	// CheckinDone: the slot's reply landed (CheckinResult.ReplyAt, ReplyID).
	CheckinDone CheckinOutcome = iota + 1
	// CheckinBusy: an owner turn held the goal chat; the slot is put off,
	// the failure not counted.
	CheckinBusy
	// CheckinFailed: the run failed; counted, the slot fires again when its
	// lease ends and is skipped on the last allowed failure.
	CheckinFailed
	// CheckinGone: the goal was reached or taken back while in flight; the
	// slot is dropped without a report.
	CheckinGone
	// CheckinStale: the slot went stale (the owner chatted past its failed
	// run); it is skipped to the next interval, the failure not counted.
	CheckinStale
	// CheckinQuiet: nothing changed since the last report; no turn ran, and
	// the next slot is scheduled; no chat, message or digest is written.
	CheckinQuiet
)

// CheckinResult is one run's end.
type CheckinResult struct {
	Outcome  CheckinOutcome
	ReplyAt  time.Time // CheckinDone: when the reply landed
	DigestAt time.Time // CheckinDone: no later than when its digest was read
	ReplyID  int64     // CheckinDone: the reply's chat message
	// CheckinDone: the write of the slot's digest failed, so the stored one is
	// an older report's and goes with the slot's end.
	DigestLost bool
}

// CheckinDeps is the check-in's runner. Run runs one claimed slot's turn: a
// non-nil error counts as CheckinFailed, except db.ErrWatchmanCheckinLeaseLost
// (another run owns the slot now: no write) and a CheckinDone result with
// its ReplyID (the reply landed: finished). Now is the clock, time.Now when
// nil; a CheckinDone with a zero ReplyAt finishes at Now, and one with a zero
// DigestAt takes ReplyAt as its digest time. Feed writes the lines the goal
// chats lack (#3907) and returns how many; nil writes none.
type CheckinDeps struct {
	Run  func(ctx context.Context, c db.WatchmanCheckinClaim) (CheckinResult, error)
	Feed func(ctx context.Context, now time.Time) (int, error)
	Now  func() time.Time
}

// SetWatchmanCheckin wires the goal check-in (#3048) over deps; a nil Run
// leaves it unwired. Call it after SetDB.
func (d *Daemon) SetWatchmanCheckin(deps CheckinDeps) {
	if deps.Run == nil {
		return
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	d.watchmanCheckin = &deps
}

// startWatchmanCheckin runs the check-ins on their own goroutine, beside the
// judge (a turn takes minutes): once at start, then every
// watchmanCheckinTick, one pass at a time. The returned stop cancels it and
// waits; a run in hand writes nothing, and its slot fires again when the
// lease ends.
func (d *Daemon) startWatchmanCheckin(ctx context.Context) (stop func()) {
	if d.watchmanCheckin == nil || d.db == nil {
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(watchmanCheckinTick)
		defer tick.Stop()
		for {
			d.phaseWatchmanCheckin(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// watchmanCheckinAllowed is the check-in's background-AI gate: the judge's
// (BGAI-01), named for its own phase.
func (d *Daemon) watchmanCheckinAllowed() bool { return d.watchmanJudgeAllowed() }

// phaseWatchmanCheckin is one pass: the goal chats' lines first, then the
// reports under the current routing. The reports run only while background AI
// is allowed (BGAI-01): paused, nothing is claimed and the due times stand,
// so a resume fires one report per goal. The lines take no model turn, so
// they are written while it is paused too.
func (d *Daemon) phaseWatchmanCheckin(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if d.watchmanCheckin.Feed != nil {
		if _, err := d.watchmanCheckin.Feed(ctx, d.watchmanCheckin.Now()); err != nil {
			d.logger.Printf("watchman feed: %v", err)
		}
	}
	if d.routingJob != nil {
		ctx, _ = d.routingJob(ctx, ctx)
	}
	if !d.watchmanCheckinAllowed() {
		return
	}
	ctx = aiconsent.WithAdmitted(ctx, "phase:watchman-checkin")
	claims, err := d.db.ClaimWatchmanCheckins(ctx, d.watchmanCheckin.Now())
	if err != nil {
		d.logger.Printf("watchman check-in: %v", err)
		return
	}
	for _, c := range claims {
		// Read again between goals: a run takes minutes. A claim not run
		// keeps its lease and fires again when it ends.
		if ctx.Err() != nil || !d.watchmanCheckinAllowed() {
			return
		}
		// The claims of a pass share one lease but run one after another:
		// a claim whose lease ran out while it waited is no longer ours.
		if !d.watchmanCheckin.Now().Before(c.Lease) {
			d.logger.Printf("watchman check-in of goal %d: the lease ended before its turn; the slot is claimed again", c.TargetID)
			continue
		}
		d.runWatchmanCheckin(ctx, c)
	}
}

// runWatchmanCheckin runs claim c and ends it by its outcome. A stop never
// counts a failure (the lease holds the slot, which fires again); a reply
// that landed finishes the slot even when the run reports an error after it.
func (d *Daemon) runWatchmanCheckin(ctx context.Context, c db.WatchmanCheckinClaim) {
	deps := d.watchmanCheckin
	res, err := deps.Run(ctx, c)
	stopping := ctx.Err() != nil
	switch {
	case errors.Is(err, db.ErrWatchmanCheckinLeaseLost):
		d.logger.Printf("watchman check-in of goal %d: the slot was taken over by another run", c.TargetID)
		return
	case err != nil && res.Outcome == CheckinDone && res.ReplyID > 0:
		d.logger.Printf("watchman check-in of goal %d: the reply landed, finishing despite: %v", c.TargetID, err)
	case err != nil:
		if !stopping {
			d.logger.Printf("watchman check-in of goal %d: %v", c.TargetID, err)
		}
		res.Outcome = CheckinFailed
	}
	// The end is one short write; it lands even if the daemon is stopping.
	ctx = context.WithoutCancel(ctx)
	now := deps.Now()
	switch res.Outcome {
	case CheckinDone:
		replyAt := res.ReplyAt
		if replyAt.IsZero() {
			replyAt = now
		}
		digestAt := res.DigestAt
		if digestAt.IsZero() {
			digestAt = replyAt
		}
		finish := d.db.FinishWatchmanCheckin
		if res.DigestLost {
			finish = d.db.FinishWatchmanCheckinDigestLost
		}
		err = finish(ctx, c, replyAt, digestAt, res.ReplyID)
	case CheckinBusy:
		err = d.db.DeferWatchmanCheckin(ctx, c, now)
	case CheckinGone:
		err = d.db.DropWatchmanCheckin(ctx, c)
	case CheckinStale:
		err = d.db.SkipWatchmanCheckin(ctx, c, now)
	case CheckinQuiet:
		err = d.db.SkipWatchmanCheckinQuiet(ctx, c, now)
	default: // CheckinFailed, and an outcome the runner left unset
		if stopping {
			return
		}
		var skipped bool
		skipped, err = d.db.FailWatchmanCheckin(ctx, c, now)
		if skipped {
			d.logger.Printf("watchman check-in of goal %d: slot %s skipped after %d failed runs",
				c.TargetID, c.Slot.UTC().Format(time.RFC3339), db.WatchmanCheckinMaxFailures)
		}
	}
	if err != nil {
		d.logger.Printf("watchman check-in: %v", err)
	}
}
