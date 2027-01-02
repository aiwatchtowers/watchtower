package daemon

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/freshstart"
)

// FreshStart is the step of a new hold of the writer lease (SetOnLeaseHeld,
// cmd/sync.go): the one-time clearing of the old Inbox after an update
// (freshstart.Run), then the re-match of the open items, which runs whatever
// the clearing did. Only the re-match's error is returned: a failed clearing
// is logged, the Inbox says why, and the next start of the daemon tries
// again, never the next phase.
func (d *Daemon) FreshStart(ctx context.Context) error {
	d.clearOldInbox(ctx)
	return d.RematchInbox(ctx)
}

// clearOldInbox tries once per process. It is no try when this host may not
// clear (the always-on host, or a link that cannot be read) or when the lease
// was lost before anything was written: the next hold asks again.
func (d *Daemon) clearOldInbox(ctx context.Context) {
	d.held.freshLost = false
	if d.held.freshTried || d.db == nil || offOnAOH(d.aoh.hubDir, "this is the always-on host") != "" {
		return
	}
	now := time.Now
	if d.held.freshNow != nil {
		now = d.held.freshNow
	}
	done, err := freshstart.Run(ctx, d.db, freshstart.Options{Now: now, Fence: d.sameHoldFence()})
	if errors.Is(err, freshstart.ErrLeaseLost) {
		d.held.freshLost = true
		d.logger.Printf("fresh start: the writer lease was lost, the Inbox is cleared when it is back")
		return
	}
	d.held.freshTried = true
	switch {
	case err != nil:
		// Never err itself: its text can quote the owner's data.
		d.logger.Printf("fresh start: the old Inbox stays, the next start tries again: %s", freshstart.Reason(err))
		return
	case done:
		d.logger.Printf("fresh start: the old Inbox was cleared")
	}
	d.noteClearedBrief(now())
}

// sameHoldFence refuses unless this process still holds the lease under the
// hold the step began in. It is asked inside the clearing's transaction, so
// it reads no database (leaseSnapshot; AutomationsWriter would wait for the
// step's own mutex). nil for a daemon that was given no hub dir: it is always
// the writer.
func (d *Daemon) sameHoldFence() func() error {
	if d.aoh.hubDir == "" {
		return nil
	}
	began := d.leaseSnapshot(true)
	return func() error {
		if now := d.leaseSnapshot(true); !began.Held || now != began {
			return errors.New(holdChange(began, now))
		}
		return nil
	}
}

func holdChange(began, now automations.HostLease) string {
	if began.Held && now.Held {
		return "another hold began"
	}
	return "it is not held"
}

// noteClearedBrief writes last_briefing.txt when the clearing removed today's
// brief and this host has no note of it (the other host made it): the Mac's
// texts read that file. The gate itself asks briefRemembered.
func (d *Daemon) noteClearedBrief(now time.Time) {
	made, err := d.briefRemembered(now)
	if err != nil {
		d.logger.Printf("briefing: %v", err)
		return
	}
	if !made {
		return
	}
	d.mbMu.Lock()
	defer d.mbMu.Unlock()
	if d.lastBriefing.IsZero() {
		d.loadLastBriefing() // the step of the first hold runs before Run restores it
	}
	if !d.lastBriefing.IsZero() && sameCalendarDay(d.lastBriefing, now) {
		return
	}
	d.lastBriefing = now
	d.saveLastBriefing()
}

// briefRemembered reports whether the brief of now's date was made before the
// Inbox was cleared, on this host or the other.
func (d *Daemon) briefRemembered(now time.Time) (bool, error) {
	if d.db == nil {
		return false, nil
	}
	ctx := context.Background()
	fresh, err := freshstart.Load(ctx, d.db)
	if err != nil {
		return false, err
	}
	return fresh.Seen(ctx, freshstart.Record{Source: freshstart.SourceGoogle, Kind: freshstart.KindBrief, Ref: now.Format(time.DateOnly)})
}
