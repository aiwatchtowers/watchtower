package actions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// heartbeatCopy is the plain name and the kind of the heartbeat copy in a
// relay phone's mailbox (#2771).
const heartbeatCopy = "heartbeat"

// HeartbeatCopyWriteTimeout bounds one phone's heartbeat copy save, as
// LateEchoWriteTimeout bounds a late echo's: the copy holds the pass lock,
// and so PauseFor, while it runs; the hub's context carries no deadline.
const HeartbeatCopyWriteTimeout = LateEchoWriteTimeout

// CopyHeartbeat writes the heartbeat's stamp at into the mailbox of every
// linked relay phone (#2771): one record "heartbeat" of kind "heartbeat",
// sealed hub → phone in the epoch the phone is known to open
// (Config.HeldEpoch), payload
// wire.HeartbeatStamp, saved as an upsert (ExpectNone), one save per phone,
// each bounded by HeartbeatCopyWriteTimeout. The phone reads its mailbox's
// tail long before the data zone's, so it learns the Mac is alive while it
// still catches a long data tail up.
//
// Only on the hosted relay, and only while this processor is the active one
// (checked under the pass lock, as a pass does, so a switch to iCloud that
// completes after the runtime's own check writes nothing here): a CloudKit
// transport and CloudKit's shared RelayZone get none (one zone for every
// phone has no place for a per-phone copy). A paused processor writes
// nothing, and a pause asked for during the batch (PauseFor waits on the
// pass lock) stops it before the next phone. A phone known to open no epoch
// is skipped, and so is one whose approved epoch leaves retention before
// the seal: a record it cannot open yet would hold its relay feed. Each phone's save
// stands alone: a failed one counts in failed and the loop goes on; err is
// the first failure (nil when every phone was written). A save refused with
// ErrEntitlementInactive is reported to the switcher, as a queued mailbox
// write's is (sim rule 16). The copy is never the source of truth — the data
// zone's heartbeat is — so a failed copy waits for the next restamp.
func (p *Processor) CopyHeartbeat(ctx context.Context, at time.Time) (written, failed int, err error) {
	p.run.RLock()
	defer p.run.RUnlock()
	if p.paused.Load() || p.standby() || p.cfg.Transport.Kind() == transport.KindCloudKit {
		return 0, 0, nil
	}
	boxes, err := p.mailboxes()
	if err != nil {
		return 0, 0, fmt.Errorf("actions: the mailboxes for the heartbeat copy: %w", err)
	}
	payload, err := wire.Marshal(wire.HeartbeatStamp{UpdatedAt: wire.Time{Time: at}})
	if err != nil {
		return 0, 0, fmt.Errorf("actions: encoding the heartbeat copy: %w", err)
	}
	var first error
	for _, b := range boxes {
		if p.paused.Load() {
			break
		}
		if b.shared {
			continue
		}
		wrote, err := p.copyHeartbeatTo(ctx, b, payload)
		if err != nil {
			if p.cfg.Switch != nil && errors.Is(err, transport.ErrEntitlementInactive) {
				p.cfg.Switch.EntitlementInactive(p.cfg.Transport.Kind(), b.id.String())
			}
			failed++
			if first == nil {
				first = err
			}
			continue
		}
		if wrote {
			written++
		}
	}
	return written, failed, first
}

// copyHeartbeatTo seals and saves the heartbeat copy into b; wrote is false
// when b's phone is known to open no epoch to seal in (nothing saved).
func (p *Processor) copyHeartbeatTo(ctx context.Context, b mailbox, payload []byte) (wrote bool, err error) {
	sealer, ok, err := p.heartbeatSealer(b)
	if err != nil || !ok {
		return false, err
	}
	name, err := sealer.WireName(secure.ZoneRelay, heartbeatCopy)
	if err != nil {
		return false, fmt.Errorf("actions: the heartbeat copy's name: %w", err)
	}
	rec, err := sealer.ToPhone(b.zone, b.id, name, heartbeatCopy, heartbeatCopy, payload)
	if errors.Is(err, secure.ErrEpochNotAccepted) {
		return false, nil // the approved epoch left retention since: skip, never another epoch
	}
	if err != nil {
		return false, fmt.Errorf("actions: sealing the heartbeat copy: %w", err)
	}
	wctx, cancel := context.WithTimeout(ctx, HeartbeatCopyWriteTimeout)
	defer cancel()
	out, err := p.cfg.Transport.Save(wctx, []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectNone}}})
	switch {
	case err != nil:
		return false, fmt.Errorf("actions: saving the heartbeat copy: %w", err)
	case len(out) != 1:
		return false, fmt.Errorf("actions: the heartbeat copy's save answered %d outcomes", len(out))
	case out[0].Refused != nil:
		return false, fmt.Errorf("actions: the heartbeat copy refused: %w", out[0].Refused)
	case !out[0].Saved:
		return false, errors.New("actions: the heartbeat copy was not saved")
	}
	return true, nil
}

// heartbeatSealer is the Sealer for b's heartbeat copy: pinned to the epoch
// Config.HeldEpoch approved (ok false when it approves none), or, with no
// HeldEpoch, phoneSealer's.
func (p *Processor) heartbeatSealer(b mailbox) (sealer *secure.Sealer, ok bool, err error) {
	if p.cfg.HeldEpoch == nil {
		sealer, err = p.phoneSealer(b)
		return sealer, err == nil, err
	}
	epoch, ok, err := p.cfg.HeldEpoch(b.id.String())
	if err != nil {
		return nil, false, fmt.Errorf("actions: the heartbeat copy's epoch: %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	return p.cfg.Sealer.InEpoch(epoch), true, nil
}
