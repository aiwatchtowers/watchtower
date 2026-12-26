package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
)

// The access stamp (spec §6.1, P12 (a); decisions 45, 46, 53): the 30-day
// purge lease (internal/purge, PURGE-01) counts an account's access_ok_at,
// which only a host's own syncs stamp, and only the lease holder syncs. So
// each host's applied record carries its access_ok_at per account
// (journal.HostAccount.AccessOK), and the runner of the host without the
// lease moves its own clocks forward to the holder's
// (db.ApplyPeerAccessStamp: forward only, capped at now, never over a live
// local revocation). The daemon then schedules and runs the lease rows of
// its live accounts only in a cycle in which those stamps landed after the
// cycle's start (StampsSince), so a Mac back after weeks away never purges
// on its own stale clocks; it asks for them on demand first
// (RefreshStamps), so the answer does not wait for the runner's own tick.
//
// Failure paths: the relay unreachable, the holder's record missing,
// written without lists (a resend request) or by a build without the
// stamps (AppliedRecord.Stamps), or any read or write failing: stampsAt
// stays where it was, and the daemon holds those rows. A crash between
// the apply and the pass: stampsAt is not kept, a restarted runner applies
// them again before it says so. An account the holder lists but this host
// has not mapped: its stamp waits for the mapping, and its source is
// named (UnmappedStampSources) so the daemon holds that source's rows (the
// others still count). The holder lost access itself: its stamp stops
// moving, and both hosts reach the deadline as main would.

// stampWriter is the host the stamps must come from: the lease's holder,
// or, while the lease is free (released, never taken), its last writer.
func stampWriter(r *tickResult) string {
	if !r.recOK {
		return ""
	}
	if r.rec.Holder != "" {
		return r.rec.Holder
	}
	return r.rec.LastWriter
}

// applyStamps applies the peer's access stamps when the peer is the lease
// holder (stampWriter) and its applied record carries its lists with the
// stamps, and then records the time (stampsAt) and the sources of the
// stamped keys this host could not map (stampUnmapped). A holder applies
// none: its own syncs are its clock, and the daemon does not ask it. The
// outcome goes to r.stampErr and on to RefreshStamps' waiters at once
// (signalStampsLocked), before the tick's later steps.
func (h *Host) applyStamps(ctx context.Context, r *tickResult) {
	unmapped, err := h.stampOutcome(ctx, r)
	r.stampErr = err
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		// The later of two: stampsAt never moves back.
		if now := h.now(); now.After(h.stampsAt) {
			h.stampsAt = now
		}
		h.stampUnmapped = unmapped
	} else if !errors.Is(err, errNotStampWriter) && !errors.Is(err, errNoStampList) && !errors.Is(err, errNoStamps) {
		log.Printf("aoh host: access stamps: %v", err)
	}
	h.signalStampsLocked(r)
}

// signalStampsLocked hands the tick's stamp outcome to RefreshStamps'
// waiters, once per tick: from applyStamps, or from finish for a tick that
// returned before it (the relay unreachable: errStampsNotRead). h.mu held.
func (h *Host) signalStampsLocked(r *tickResult) {
	if r.signalled {
		return
	}
	r.signalled = true
	h.ticksDone, h.stampErr, h.stampReasons = r.seq, r.stampErr, slices.Clone(r.reasons)
	close(h.tickDone)
	h.tickDone = make(chan struct{})
}

var (
	errStampsNotRead  = errors.New("the lease and the holder's applied record were not read")
	errNotStampWriter = errors.New("the peer is not the lease holder")
	errNoStampList    = errors.New("the holder's applied record carries no account list")
	errNoStamps       = errors.New("the holder's build publishes no access stamps")
)

func (h *Host) stampOutcome(ctx context.Context, r *tickResult) ([]string, error) {
	if h.cfg.Peer == "" || stampWriter(r) != h.cfg.Peer {
		return nil, errNotStampWriter
	}
	rec := h.peerRec
	if rec == nil || !rec.Grants || rec.Host != h.cfg.Peer {
		return nil, errNoStampList
	}
	if !rec.Stamps {
		// A build before the stamps: an empty AccessOK there is no
		// evidence of "no access yet", so nothing counts as applied.
		return nil, errNoStamps
	}
	return h.applyStampList(ctx, rec.Accounts)
}

// applyStampList applies each mapped account's stamp and returns the
// sources (sorted, once each) of the stamped keys it could not map: their
// local account may be one the holder still reaches, so the daemon holds
// those sources' lease rows. An error stops it: the stamps already applied
// stay (each is forward-only on its own).
func (h *Host) applyStampList(ctx context.Context, accts []journal.HostAccount) ([]string, error) {
	var unmapped []string
	for _, a := range accts {
		if a.AccessOK == "" {
			continue // no access yet on the holder: nothing to count
		}
		at, err := time.Parse(time.RFC3339, a.AccessOK)
		if err != nil {
			// Unreadable: no evidence, and no "applied" either, so the
			// lease pass never runs past it on this host's own clock.
			return nil, fmt.Errorf("%s stamp %q: %w", a.Source, a.AccessOK, err)
		}
		id, st, err := h.cfg.Accounts.Resolve(ctx, h.cfg.DB, a.Source, a.Key)
		if err != nil {
			return nil, err
		}
		switch st {
		case journal.AccountMapped:
		case journal.AccountUnmapped:
			// Waits for the mapping; meanwhile its source's lease rows
			// wait too (UnmappedStampSources).
			if !slices.Contains(unmapped, a.Source) {
				unmapped = append(unmapped, a.Source)
			}
			continue
		default:
			continue // gone: nothing to stamp
		}
		if _, err := db.ApplyPeerAccessStamp(ctx, h.cfg.DB, a.Source, id, at); err != nil {
			if errors.Is(err, db.ErrUnknownAccountSource) {
				continue // a source without access facts (imap, calendar)
			}
			return nil, err
		}
	}
	slices.Sort(unmapped)
	return unmapped, nil
}

// refreshBudget bounds RefreshStamps: the tick it waits for up to its
// stamp apply — the lease, the host-local steps (localStepBudget each),
// the pull and the zone view. The daemon holds no transaction while it
// waits (its purge steps call it between their own short ones).
const refreshBudget = 60 * time.Second

// RefreshStamps brings the lease holder's access stamps in now, for the
// daemon's purge gate (StampsSince of its cycle's start): it kicks the
// runner loop (Run) and waits, within refreshBudget, for the stamp
// outcome of a tick that started after the call — the tick's own lease
// read, zone view and applyStamps, so Run stays the only owner of the
// relay I/O and the runner's state; the waiter is released right after
// the apply, not at the tick's end. nil: that tick applied the stamps
// (stampsAt set). An error: it did not (the relay unreachable, the
// holder's record without lists or without stamps, this host the
// holder, an apply failure), or no outcome came in the budget (Run not
// running, a tick stuck); stampsAt is then left as it was. Callable from
// any goroutine; concurrent calls share the tick.
func (h *Host) RefreshStamps(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	h.mu.Lock()
	want := h.ticksStarted + 1
	h.mu.Unlock()
	h.Kick()
	for {
		h.mu.Lock()
		done, ch, err, reasons := h.ticksDone, h.tickDone, h.stampErr, h.stampReasons
		h.mu.Unlock()
		if done >= want {
			if err == nil {
				return nil
			}
			if len(reasons) > 0 {
				return fmt.Errorf("access stamps not refreshed: %w (%s)", err, strings.Join(reasons, ", "))
			}
			return fmt.Errorf("access stamps not refreshed: %w", err)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return fmt.Errorf("access stamps not refreshed: no runner tick ended: %w", ctx.Err())
		}
	}
}

// StampsSince reports whether the runner applied the lease holder's access
// stamps after t (the daemon's cycle sync start): the gate of a host
// without the lease on its purge lease pass (daemon.phaseAccountPurgeLeases).
// The time is this host's wall clock, as the daemon's sync start is; it is
// not kept across a restart.
func (h *Host) StampsSince(t time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.stampsAt.IsZero() && h.stampsAt.After(t)
}

// UnmappedStampSources is the sources of the stamped keys the last
// applied stamps (StampsSince) could not map here (sorted; nil: none): an
// account of such a source may be one the holder still reaches, so the
// daemon holds its source's live lease rows, as leaseDeadlines counts a
// live account's clock per source.
func (h *Host) UnmappedStampSources() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.stampUnmapped)
}
