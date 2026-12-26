package seed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
)

// askTick runs the asker's side. A request opens when the always-on host
// was never seeded (FirstSeed) or the peer served this host's resend ask
// with seqs it no longer stores (v.Gone); it then moves through the
// stored phases:
//
//  1. SetAside (one transaction with the request's marker): this host's
//     unpacked rows are saved, and Pack leaves their keys alone;
//  2. on the peer's offer for it, SkipTo: the seqs before the seed are
//     skipped (the snapshot carries their rows), and the snapshot applies
//     through the ordinary pull;
//  3. once the snapshot applied to End, the config record applied and the
//     vault copy moved in, Replay writes the set-aside back and marks the
//     host seeded; the saved keys ship from the next tick.
//
// Failure: a crash after any step resumes at the next one from the stored
// phase (ReadAsker): during the snapshot's apply from applied_seq, between
// the snapshot and Replay with the replay, after Replay with the ship.
func (s *Seeder) askTick(ctx context.Context, v host.SeedTick) error {
	st, err := journal.ReadAsker(ctx, s.c.DB)
	if err != nil {
		return err
	}
	yield := false
	defer func() { s.setAsker(st, yield) }()
	if st.ID == "" && ((s.c.FirstSeed && st.Seeded == "") || v.Gone) {
		id := s.newID()
		if err := journal.SetAside(ctx, s.c.DB, s.c.Role, id); err != nil {
			return err
		}
		st.ID, st.Phase = id, journal.PhaseAsked
	}
	if st.ID == "" {
		return nil
	}
	var off *journal.SeedOffer
	if v.PeerApplied != nil && v.PeerApplied.Seed != nil && v.PeerApplied.Seed.ID == st.ID {
		off = v.PeerApplied.Seed
	}
	if off == nil {
		return nil
	}
	yield = off.Wait
	if off.Baseline == "" {
		return nil // nothing logged yet: the producer waits for the lease
	}
	if st.Phase == journal.PhaseAsked {
		if err := journal.SkipTo(ctx, s.c.DB, st.ID, s.c.Peer, off.Baseline, off.Skip); err != nil {
			return err
		}
		st.Phase = journal.PhaseSkipped
	}
	if st.Phase != journal.PhaseSkipped || !off.Done {
		return nil
	}
	done, err := s.partsApplied(ctx, *off)
	if err != nil || !done {
		return err
	}
	if err := journal.Replay(ctx, s.c.DB, st.ID, s.c.Peer); err != nil {
		return err
	}
	st = journal.AskerState{Seeded: s.c.Peer}
	return nil
}

// partsApplied says the seed's three parts are here: the snapshot applied
// to its End, the config record applied (when this host takes one), the
// vault copy at or past the offer's version moved in (when it ships one).
func (s *Seeder) partsApplied(ctx context.Context, off journal.SeedOffer) (bool, error) {
	if off.End > 0 {
		ok, err := s.appliedTo(ctx, off)
		if err != nil || !ok {
			return false, err
		}
	}
	if s.c.ConfigApplied != nil {
		ok, err := s.c.ConfigApplied()
		if err != nil || !ok {
			return false, err
		}
	}
	if s.c.Mem != nil && off.Mem > 0 && s.c.Mem.MemApplied() < off.Mem {
		return false, nil
	}
	return true, nil
}

// appliedTo says the peer's baseline applied here to the offer's End.
func (s *Seeder) appliedTo(ctx context.Context, off journal.SeedOffer) (bool, error) {
	var applied int64
	err := s.c.DB.QueryRowContext(ctx, `SELECT applied_seq FROM handback_applied WHERE writer_host = ? AND baseline_id = ?`, s.c.Peer, off.Baseline).Scan(&applied)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("aoh seed: reading the applied seq: %w", err)
	}
	return uint64(applied) >= off.End, nil
}

// setAsker sets the gate and the published request from the stored state:
// shut while a request is open, and on the always-on host until its first
// seed is done.
// yield: the open request's producer answered that it waits for the
// lease (Yield).
func (s *Seeder) setAsker(st journal.AskerState, yield bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ask = st.ID
	s.yield = yield && st.ID != ""
	switch {
	case s.c.FirstSeed && st.Seeded == "":
		s.ready, s.why = false, host.ReasonSeeding
	case st.ID != "":
		s.ready, s.why = false, host.ReasonReseeding
	default:
		s.ready, s.why = true, ""
	}
}
