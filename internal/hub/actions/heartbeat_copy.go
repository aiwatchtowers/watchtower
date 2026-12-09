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

// CopyHeartbeat writes the heartbeat's stamp at into the mailbox of every
// linked relay phone (#2771): one record "heartbeat" of kind "heartbeat",
// sealed hub → phone in the epoch phoneSealer picks, payload
// wire.HeartbeatStamp, saved as an upsert (ExpectNone), one save per phone.
// The phone reads its mailbox's tail long before the data zone's, so it
// learns the Mac is alive while it still catches a long data tail up.
//
// Only on the hosted relay: a CloudKit transport and CloudKit's shared
// RelayZone get none (one zone for every phone has no place for a per-phone
// copy). A paused processor writes nothing. Each phone's save stands alone:
// a failed one counts in failed and the loop goes on; err is the first
// failure (nil when every phone was written). The copy is never the source of
// truth — the data zone's heartbeat is — so a failed copy waits for the next
// restamp.
func (p *Processor) CopyHeartbeat(ctx context.Context, at time.Time) (written, failed int, err error) {
	p.run.RLock()
	defer p.run.RUnlock()
	if p.paused.Load() || p.cfg.Transport.Kind() == transport.KindCloudKit {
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
		if b.shared {
			continue
		}
		if err := p.copyHeartbeatTo(ctx, b, payload); err != nil {
			failed++
			if first == nil {
				first = err
			}
			continue
		}
		written++
	}
	return written, failed, first
}

// copyHeartbeatTo seals and saves the heartbeat copy into b.
func (p *Processor) copyHeartbeatTo(ctx context.Context, b mailbox, payload []byte) error {
	sealer, err := p.phoneSealer(b)
	if err != nil {
		return err
	}
	name, err := sealer.WireName(secure.ZoneRelay, heartbeatCopy)
	if err != nil {
		return fmt.Errorf("actions: the heartbeat copy's name: %w", err)
	}
	rec, err := sealer.ToPhone(b.zone, b.id, name, heartbeatCopy, heartbeatCopy, payload)
	if err != nil {
		return fmt.Errorf("actions: sealing the heartbeat copy: %w", err)
	}
	out, err := p.cfg.Transport.Save(ctx, []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectNone}}})
	switch {
	case err != nil:
		return fmt.Errorf("actions: saving the heartbeat copy: %w", err)
	case len(out) != 1:
		return fmt.Errorf("actions: the heartbeat copy's save answered %d outcomes", len(out))
	case out[0].Refused != nil:
		return fmt.Errorf("actions: the heartbeat copy refused: %w", out[0].Refused)
	case !out[0].Saved:
		return errors.New("actions: the heartbeat copy was not saved")
	}
	return nil
}
