// Package seed is Task 17's seed and reseed on the host runner
// (host.Seeder): the always-on host's first seed at link, and the reseed
// either host asks for once its peer can no longer resend a seq it needs.
//
// The exchange travels in the two applied records (journal.AppliedRecord):
// the asker publishes SeedAsk (its request id), the producer answers with
// Seed (journal.SeedOffer: its baseline, the seq to skip to, the last seq
// with a seed row, the vault copy version). The snapshot itself is
// ordinary journal seqs of the producer's own baseline (journal.SeedLog),
// so Pack, Ship, Pull and Apply carry it like any change.
//
// Producer (seed.go): on a new request it maps its own accounts (the
// primary: accounts.VerifyOwn, without which Pack would hold every
// account's rows), waits for its config record in the zone (the primary:
// config goes first, and nothing ships before it), plans a full vault copy
// (memory.Shipper.ShipAll) and logs the snapshot, then publishes the
// offer and, once every seed row packed, its End.
//
// Asker (reseed.go): it sets its unshipped rows aside and asks; on the
// offer it skips the seqs before the seed; once the snapshot applied to
// End, the config record applied and the vault copy moved in, it replays
// the set-aside and is seeded. No gated phase runs before (Ready).
//
// Writers: this seeder is the only writer of the '#' markers in
// handback_applied and of handback_log.payload, and runs on the host
// runner's goroutine only (Tick, Publish, HoldShip); Ready reads a copy
// under the seeder's own lock. Each step is one transaction, so a crash
// resumes from the step before it.
package seed

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/memory"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// Vault plans a full copy of the memory vault (memory.Shipper.ShipAll).
type Vault interface {
	ShipAll(ctx context.Context, t transport.Transport) (uint64, error)
}

// Config is one host's seeder.
type Config struct {
	DB   *sql.DB
	Role journal.Role
	// Self is this host's id: a producer's writer name in the peer's
	// applied record. Peer is the peer's: the writer an asker skips and
	// applies, and the host #seeded names.
	Self, Peer string
	// BaselineID is this host's own baseline: a producer's seed seqs.
	BaselineID string

	// Producer parts (the primary). Vault, when set, ships the full vault
	// copy before the snapshot. ConfigFirst holds every ship and the seed
	// until the config record is in the zone.
	Vault       Vault
	ConfigFirst bool

	// Asker parts (the always-on host). ConfigApplied, when set, says the
	// config record applied (config.Applied); Mem, when set, is the vault
	// copy moved in (memory.Applier). The AOH asks its first seed itself
	// (FirstSeed).
	ConfigApplied func() (bool, error)
	Mem           host.MemAck
	FirstSeed     bool

	Now   func() time.Time // time.Now when nil
	NewID func() string    // tests; a random id when nil
}

// Seeder is host.Seeder.
type Seeder struct {
	c Config

	mu    sync.Mutex // guards the fields below (Ready reads them from any goroutine)
	ready bool
	why   string
	hold  bool
	ask   string             // the open request published (asker)
	offer *journal.SeedOffer // the answer published (producer)
	yield bool               // the asker's producer waits for the lease
}

// New reads the stored state once, so the gate is right before the first
// tick: an always-on host never seeded, or any host with a reseed open,
// starts shut.
func New(ctx context.Context, c Config) (*Seeder, error) {
	s := &Seeder{c: c, hold: c.ConfigFirst}
	st, err := journal.ReadAsker(ctx, c.DB)
	if err != nil {
		return nil, err
	}
	s.setAsker(st, false)
	return s, nil
}

// Ready implements host.Seeder.
func (s *Seeder) Ready() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready, s.why
}

// HoldShip implements host.Seeder.
func (s *Seeder) HoldShip() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hold
}

// Publish implements host.Seeder.
func (s *Seeder) Publish(rec *journal.AppliedRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.SeedAsk = s.ask
	if s.offer != nil {
		o := *s.offer
		rec.Seed = &o
	}
}

// Yield implements host.Seeder.
func (s *Seeder) Yield() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.yield
}

// Tick implements host.Seeder: the producer's side, then the asker's.
// Both run whatever the other did, each in its own transactions.
func (s *Seeder) Tick(ctx context.Context, v host.SeedTick) error {
	perr := s.produce(ctx, v)
	aerr := s.askTick(ctx, v)
	return errors.Join(perr, aerr)
}

func (s *Seeder) now() time.Time {
	if s.c.Now != nil {
		return s.c.Now()
	}
	return time.Now()
}

func (s *Seeder) newID() string {
	if s.c.NewID != nil {
		return s.c.NewID()
	}
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// produce answers the peer's request. The stored seed (#seed*) is the
// answer: a restart publishes it again and goes on with its End.
//
// Failure: VerifyOwn, ShipAll and SeedLog are each safe alone; a crash
// after ShipAll and before SeedLog plans another full copy on the next
// tick (the first one's records are dropped as a version in flight). A
// request whose id is stored is never logged twice.
func (s *Seeder) produce(ctx context.Context, v host.SeedTick) error {
	_, inZone := v.Records[peer.ConfigName]
	hold := s.c.ConfigFirst && !inZone
	s.mu.Lock()
	s.hold = hold
	s.mu.Unlock()

	ask := ""
	if v.PeerApplied != nil {
		ask = v.PeerApplied.SeedAsk
	}
	cur, ok, err := journal.ReadSeed(ctx, s.c.DB)
	if err != nil {
		return err
	}
	switch {
	case ok && ask == cur.ID:
		return s.finish(ctx, cur, v)
	case ask == "":
		if ok && s.peerDone(v.PeerApplied, cur) {
			if err := journal.ClearSeed(ctx, s.c.DB); err != nil {
				return err
			}
			s.setOffer(nil)
		}
		return nil
	}
	// A new request (or one replacing the stored seed).
	s.setOffer(nil)
	if hold {
		return nil // config first: the seed waits for it in the zone
	}
	if s.c.Role == journal.RoleAOH && v.Fenced {
		// The always-on host without the lease voids every row it logs
		// (Pack, spec §6.1): the seed waits until it holds again, and
		// says so, so an asker holding the lease hands it over (Yield).
		// Rows logged before a loss are not void; they wait, and so does
		// End.
		s.setOffer(&journal.SeedOffer{ID: ask, Wait: true})
		return nil
	}
	if s.c.Role == journal.RolePrimary {
		if _, err := accounts.VerifyOwn(ctx, s.c.DB); err != nil {
			return fmt.Errorf("aoh seed: mapping own accounts: %w", err)
		}
	}
	var mem uint64
	if s.c.Vault != nil {
		if v.T == nil {
			return nil
		}
		mem, err = s.c.Vault.ShipAll(ctx, v.T)
		if errors.Is(err, memory.ErrVaultBusy) {
			return nil // a memory run holds the vault: next tick
		}
		if err != nil {
			return fmt.Errorf("aoh seed: the vault copy: %w", err)
		}
	}
	ps, err := journal.SeedLog(ctx, s.c.DB, s.c.Role, s.c.BaselineID, ask, mem, s.now())
	if err != nil {
		return err
	}
	// This tick's Drained is of a ship before the seed was logged.
	v.Drained = false
	return s.finish(ctx, ps, v)
}

// finish publishes the stored seed, with its End once every seed row
// that can pack is packed: none is left unpacked (SeedPending), or the
// last ship, after the seed was logged (a later tick's v.Drained),
// packed all it could while this host held the lease — the rest wait for a sign-in or an
// account key Pack needs (a referenced account's too) and ship in later
// seqs once they can. Without the lease the offer says Wait, and the
// always-on host's End waits for the lease (a fence void may have taken
// seed rows); the primary, which never voids, still ends a seed with
// nothing left unpacked.
func (s *Seeder) finish(ctx context.Context, cur journal.ProducerSeed, v host.SeedTick) error {
	if !cur.Done {
		n, err := journal.SeedPending(ctx, s.c.DB, cur.Last)
		if err != nil {
			return err
		}
		// Not on SeedPending alone while the always-on host is fenced: a
		// fence void may have taken seed rows (SeedPending then counts 0),
		// and the rewind owed under the regained lease logs their keys
		// again only while the seed is stored (#3136). The primary never
		// voids; its fenced rows only wait.
		voids := v.Fenced && s.c.Role == journal.RoleAOH
		if (n == 0 && !voids) || (v.Drained && !v.Fenced) {
			end, ok, err := journal.FinishSeed(ctx, s.c.DB, s.c.BaselineID, cur.ID)
			if err != nil {
				return err
			}
			cur.End, cur.Done = end, ok
		}
	}
	o := cur.SeedOffer
	o.Baseline = s.c.BaselineID
	o.Wait = v.Fenced && !o.Done
	s.setOffer(&o)
	return nil
}

// peerDone says the asker no longer needs the stored seed: it applied
// this host's baseline to the seed's End. A record without SeedAsk but
// short of End is a foreign overwrite (journal.RequestResend's) of a
// request still open, and keeps the seed.
func (s *Seeder) peerDone(rec *journal.AppliedRecord, cur journal.ProducerSeed) bool {
	if rec == nil || !cur.Done {
		return false
	}
	if cur.End == 0 {
		return true // the seed shipped no seq: nothing to wait for
	}
	for _, a := range rec.Applied {
		if a.Writer == s.c.Self && a.BaselineID == s.c.BaselineID && a.Seq >= cur.End {
			return true
		}
	}
	return false
}

func (s *Seeder) setOffer(o *journal.SeedOffer) {
	s.mu.Lock()
	s.offer = o
	s.mu.Unlock()
}
