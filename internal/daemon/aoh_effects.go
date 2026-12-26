package daemon

import (
	"context"
	"errors"

	"watchtower/internal/db"
)

// shipper is the host runner's ship barrier (host.Host.ShipThrough).
type shipper interface {
	ShipThrough(ctx context.Context, rows []db.JournalRow, voidMark int64) error
}

// errNoShipper: a linked host has no runner that can ship the journal, so
// an External effect of a journalled run is refused (fail closed).
var errNoShipper = errors.New("no host runner to ship the journal")

// AutomationsShipThrough is the automations' barrier before an External
// effect (ExecutorOptions.ShipThrough, AOH Task 20): the lease source's
// ShipThrough — the host runner, set by SetWriterLease. Nil when the daemon
// was given no hub dir (never linked: nothing to ship). Unlinked (no
// finished link) it returns at once: no journal is kept. A finished link
// with no runner set, or one that cannot ship, or an unreadable link,
// refuses the effect.
func (d *Daemon) AutomationsShipThrough() func(context.Context, []db.JournalRow, int64) error {
	if d.aoh.hubDir == "" {
		return nil
	}
	return func(ctx context.Context, rows []db.JournalRow, voidMark int64) error {
		d.aoh.mu.Lock()
		read, state := d.aoh.read, d.aoh.link
		d.aoh.mu.Unlock()
		if read && state == linkNone {
			return nil
		}
		h := d.aoh.lease.Load()
		if h == nil {
			return errNoShipper
		}
		s, ok := h.LeaseSource.(shipper)
		if !ok {
			return errNoShipper
		}
		return s.ShipThrough(ctx, rows, voidMark)
	}
}
