package actions

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// HeartbeatCopyResult is what one CopyHeartbeat did; the phones are named by
// device id.
type HeartbeatCopyResult struct {
	Written int
	Skipped []string // its epoch is not confirmed
	Failed  []string
	NoHint  bool // the hint could not be read: every phone got the bare stamp
}

// CopyHeartbeat writes the heartbeat's stamp at into the mailbox of every
// linked relay phone (#2771), or of those only names (nil = every one; a name
// no longer linked is passed over): one record "heartbeat" of kind "heartbeat",
// sealed hub → phone in the epoch the phone is known to open
// (Config.HeldEpoch), payload
// wire.HeartbeatStamp with readHint's first-load hint (#3549; a nil readHint or
// hint = none) under that phone's own link nonce, saved as an upsert
// (ExpectNone), one save per phone,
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
// stands alone: a failed one is named in Failed and the loop goes on; err is
// the first failure (nil when none failed). readHint is called once, after the
// phones are listed, so a phone linked after a rotation is never told of the
// zone before it, and only by a copy that goes on; it runs under the pass
// lock, so it must not wait for a pass. When it fails every phone gets the bare
// stamp, NoHint is set and err carries its error too. A save refused with
// ErrEntitlementInactive is reported to the switcher, as a queued mailbox
// write's is (sim rule 16). The copy is never the source of truth — the data
// zone's heartbeat is — and the caller decides when to try again.
func (p *Processor) CopyHeartbeat(ctx context.Context, at time.Time, readHint func() (*wire.FirstLoad, error), only []string) (HeartbeatCopyResult, error) {
	var res HeartbeatCopyResult
	p.run.RLock()
	defer p.run.RUnlock()
	if p.paused.Load() || p.standby() || p.cfg.Transport.Kind() == transport.KindCloudKit {
		return res, nil
	}
	boxes, err := p.mailboxes()
	if err != nil {
		return res, fmt.Errorf("actions: the mailboxes for the heartbeat copy: %w", err)
	}
	var hint *wire.FirstLoad
	var hintErr, first error
	if readHint != nil {
		if hint, hintErr = readHint(); hintErr != nil {
			hint, res.NoHint = nil, true
		}
	}
	for _, b := range boxes {
		if p.paused.Load() {
			break
		}
		id := b.id.String()
		if b.shared || (only != nil && !slices.Contains(only, id)) {
			continue
		}
		wrote, err := p.copyHeartbeatTo(ctx, b, at, hint)
		switch {
		case err != nil:
			if p.cfg.Switch != nil && errors.Is(err, transport.ErrEntitlementInactive) {
				p.cfg.Switch.EntitlementInactive(p.cfg.Transport.Kind(), id)
			}
			res.Failed = append(res.Failed, id)
			if first == nil {
				first = err
			}
		case wrote:
			res.Written++
		default:
			res.Skipped = append(res.Skipped, id)
		}
	}
	return res, errors.Join(hintErr, first)
}

// copyHeartbeatTo seals and saves the heartbeat copy into b; wrote is false
// when b's phone is known to open no epoch to seal in (nothing saved).
func (p *Processor) copyHeartbeatTo(ctx context.Context, b mailbox, at time.Time, hint *wire.FirstLoad) (wrote bool, err error) {
	payload, err := wire.Marshal(copyStamp(b, at, hint))
	if err != nil {
		return false, fmt.Errorf("actions: encoding the heartbeat copy: %w", err)
	}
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

// copyStamp is the copy for b: at, and hint under b's own link nonce. A
// mailbox with no link nonce gets no hint, which the phone could not tell from
// an earlier link's.
func copyStamp(b mailbox, at time.Time, hint *wire.FirstLoad) wire.HeartbeatStamp {
	stamp := wire.HeartbeatStamp{UpdatedAt: wire.Time{Time: at}}
	if hint != nil && b.link != "" {
		own := *hint
		own.Link = b.link
		stamp.FirstLoad = &own
	}
	return stamp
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
