package daemon

import (
	"context"
	"slices"

	"watchtower/internal/calendar"
	"watchtower/internal/gmail"
)

// GoogleWirer builds the syncers of the given google_accounts rows. left are
// the ids whose sign-in still cannot be read; an account that is gone or
// stopped by the policy is in neither.
type GoogleWirer func(ctx context.Context, ids []int64) (cal []*calendar.Syncer, gm []*gmail.Syncer, left []int64)

// SetGoogleRetry names the Google accounts daemon start could not wire
// because the sign-in store was not available (a locked Keychain), and how
// to wire them: a syncer needs its token at wiring, so each cycle tries them
// again until none is left. Set it before Run.
func (d *Daemon) SetGoogleRetry(ids []int64, wire GoogleWirer) {
	d.googleSkipped, d.googleWire = ids, wire
}

// wireSkippedGoogle adds the syncers of the accounts SetGoogleRetry named
// that can be wired by now. googleSkipped belongs to the cycle's goroutine;
// googleMu covers only the lists, which the history backfill reads too, so
// no store or network call runs under it.
func (d *Daemon) wireSkippedGoogle(ctx context.Context) {
	if len(d.googleSkipped) == 0 || ctx.Err() != nil || !d.sourceAllowed("google") {
		return
	}
	cal, gm, left := d.googleWire(ctx, d.googleSkipped)
	d.googleSkipped = left
	d.googleMu.Lock()
	defer d.googleMu.Unlock()
	d.calendarSyncers = append(d.calendarSyncers, cal...)
	for _, s := range gm {
		d.gmailSyncers = append(d.gmailSyncers, s)
	}
}

// wiredCalendarSyncers is the Google Calendar syncers as they are now.
func (d *Daemon) wiredCalendarSyncers() []*calendar.Syncer {
	d.googleMu.Lock()
	defer d.googleMu.Unlock()
	return slices.Clone(d.calendarSyncers)
}

// wiredGmailSyncers is the Gmail syncers as they are now.
func (d *Daemon) wiredGmailSyncers() []mailSyncer {
	d.googleMu.Lock()
	defer d.googleMu.Unlock()
	return slices.Clone(d.gmailSyncers)
}
