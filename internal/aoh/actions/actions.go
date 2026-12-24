// Package actions carries the always-on hub's owner actions (Phase 1 plan
// Task 18, spec P4 (a)) between its two hosts.
//
// An owner action is an insert a host without the writer lease must not
// make itself: a journalled row keyed by a host-local id (an idea), whose
// next id both hosts would hand out. The non-holder queues it in its
// handback_action_outbox (db.SubmitIdeaCreateTx, db.SubmitChatIdeaTx, in
// the caller's write); the Runner then
//
//   - sends it (Tick, any role): each outbox row not saved yet becomes the
//     sealed peer record act/<self>/<n>, then is marked saved (saved_at);
//     one still unanswered is put again a week later, inside the relay's
//     30-day retention;
//   - applies it on the holder (Apply, a host.Applier: only on ticks that
//     hold, inside the takeover gate): for each act/ record whose
//     (sender, n) has no owner_actions row, one write transaction re-asks
//     the lease, inserts the row it asks for and records the owner_actions
//     row; both are journalled and ship in the same tick;
//   - finishes it on the sender (Clean): once owner_actions(self, n) has
//     arrived, one write runs the sender's own part (a chat idea's chat
//     mention, which never ships, P7) and marks the outbox row done with
//     the answer, then the act/ record is deleted; done rows go after a
//     month.
//
// Writers. owner_actions: only the holder's Apply inserts (never updated;
// a row from the peer arrives through the journal apply). The outbox: the
// submitting caller inserts, Tick marks saved, Clean marks done and prunes;
// all three run on the sender, Tick and Clean on the runner's goroutine.
// act/<self>/<n>: written by its sender's Tick (an overwrite of the same
// bytes is harmless) and deleted by its sender's Clean; the peer only
// reads it.
//
// Failures. A crash after the Put and before saved=1: the next Tick puts
// the same record again. The lease lost before Apply's commit: held is
// asked inside the transaction, nothing is written and the next holder
// applies it. A holder that crashes after the commit and before the ship:
// it ships on its next tick, or — if it never comes back and the peer takes
// the lease over by expiry — the act is applied a second time by the new
// holder (the same risk as any journalled insert near a lease's end). The
// result row not here yet when the ledger row is (written in one
// transaction, they may still ship in two adjacent batches at a batch's
// size boundary): Clean waits for it.
package actions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
)

// keepDone is how long an outbox row stays after it is done (GetOwnerAction
// answers for it).
const keepDone = 30 * 24 * time.Hour

// resaveAfter: an act record the holder has not answered is put again this
// long after its last put, well inside the relay's 30-day retention, so an
// action waiting out a long absence of the holder is never dropped. The
// holder's ledger makes the second put harmless.
const resaveAfter = 7 * 24 * time.Hour

// record is an act/ record's sealed body.
type record struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// Runner is one host's owner actions: host.Ticker, host.Applier and
// host.Cleaner of its runner. Not safe for more than one goroutine (the
// runner's).
type Runner struct {
	DB   *sql.DB
	Self string     // this host's id (the runner's Config.Self)
	Zone string     // the peer zone
	Keys oauth.Keys // the workspace key ring
	Now  func() time.Time

	t transport.Transport
	z *oauth.TransportZone
}

var (
	_ host.Ticker  = (*Runner)(nil)
	_ host.Applier = (*Runner)(nil)
	_ host.Cleaner = (*Runner)(nil)
)

func (r *Runner) zone(t transport.Transport) *oauth.TransportZone {
	if r.z == nil || t != r.t {
		r.t = t
		r.z = &oauth.TransportZone{T: t, Zone: r.Zone, Keys: r.Keys, Prefix: peer.ActionPrefix}
	}
	return r.z
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Name is act/<sender>/<n>.
func Name(sender string, n int64) string {
	return peer.ActionPrefix + sender + "/" + strconv.FormatInt(n, 10)
}

// parseName splits act/<sender>/<n>; ok false for another shape.
func parseName(name string) (sender string, n int64, ok bool) {
	rest, ok := strings.CutPrefix(name, peer.ActionPrefix)
	if !ok {
		return "", 0, false
	}
	i := strings.LastIndexByte(rest, '/')
	if i <= 0 {
		return "", 0, false
	}
	n, err := strconv.ParseInt(rest[i+1:], 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return rest[:i], n, true
}

// Tick sends the outbox rows not saved yet, and puts again the ones saved
// resaveAfter ago and still unanswered, oldest first. A row the relay or
// the seal refuses is reported and left to the next tick; the rows after
// it still go (each act record stands alone: the holder applies by sender
// and number, whatever came first). Any other failure (the relay down, the
// database) ends the tick.
func (r *Runner) Tick(ctx context.Context, t transport.Transport) error {
	now := r.now()
	rows, err := db.OwnerActionsToSend(ctx, r.DB, now.Add(-resaveAfter))
	if err != nil || len(rows) == 0 {
		return err
	}
	z := r.zone(t)
	var errs []error
	for _, a := range rows {
		if err := r.send(ctx, z, a, now); err != nil {
			errs = append(errs, err)
			if !errors.Is(err, oauth.ErrRecordRefused) {
				break
			}
		}
	}
	return errors.Join(errs...)
}

func (r *Runner) send(ctx context.Context, z *oauth.TransportZone, a db.OwnerAction, now time.Time) error {
	plain, err := json.Marshal(record{Kind: a.Kind, Payload: json.RawMessage(a.Payload)})
	if err != nil {
		// This row's own fault: the rows after it still go.
		return fmt.Errorf("aoh actions: %d: %w: %w", a.N, oauth.ErrRecordRefused, err)
	}
	if err := z.Put(ctx, Name(r.Self, a.N), plain); err != nil {
		return fmt.Errorf("aoh actions: sending %d: %w", a.N, err)
	}
	return db.MarkOwnerActionSaved(ctx, r.DB, a.N, now)
}

type pending struct {
	sender string
	n      int64
	rec    record
}

// Apply applies, on the holder, every act/ record not in owner_actions
// yet, by sender and number. held is asked before each action and again
// inside its write; false stops the pass with nothing more written. An
// action whose write fails is logged and left to the next pass; the pass
// goes on with the others.
func (r *Runner) Apply(ctx context.Context, t transport.Transport, held func() bool) error {
	entries, _, err := r.zone(t).Records(ctx)
	if err != nil {
		return err
	}
	var todo []pending
	for _, e := range entries {
		sender, n, ok := parseName(e.Name)
		if !ok {
			continue
		}
		var rec record
		if err := json.Unmarshal(e.Plain, &rec); err != nil {
			log.Printf("aoh actions: %s: unreadable, skipped: %v", e.Name, err)
			continue
		}
		todo = append(todo, pending{sender: sender, n: n, rec: rec})
	}
	sort.Slice(todo, func(i, j int) bool {
		if todo[i].sender != todo[j].sender {
			return todo[i].sender < todo[j].sender
		}
		return todo[i].n < todo[j].n
	})
	var errs []error
	for _, p := range todo {
		if _, done, err := db.OwnerActionAppliedTx(ctx, r.DB, p.sender, p.n); err != nil {
			errs = append(errs, err)
			continue
		} else if done {
			continue
		}
		if !held() {
			return errors.Join(errs...)
		}
		if err := r.applyOne(ctx, p, held); err != nil {
			if errors.Is(err, errLost) {
				return errors.Join(errs...)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var errLost = errors.New("aoh actions: the writer lease went during the write")

func (r *Runner) applyOne(ctx context.Context, p pending, held func() bool) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh actions: %s: %w", Name(p.sender, p.n), err)
	}
	defer func() { _ = tx.Rollback() }()
	if !held() {
		return errLost
	}
	if err := db.ApplyOwnerActionTx(ctx, tx, r.Self, p.sender, p.n, p.rec.Kind, p.rec.Payload, r.now()); err != nil {
		return fmt.Errorf("aoh actions: %s: %w", Name(p.sender, p.n), err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh actions: %s: %w", Name(p.sender, p.n), err)
	}
	return nil
}

// Clean finishes this host's actions whose answer is here, deletes its
// act/ records no longer needed (the outbox row done, or gone) and prunes
// done rows a month old.
func (r *Runner) Clean(ctx context.Context, v host.View) error {
	open, err := db.OwnerActionsOpen(ctx, r.DB)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range open {
		if err := r.finish(ctx, a); err != nil {
			errs = append(errs, err)
		}
	}
	var stale []string
	for name := range v.Records {
		sender, n, ok := parseName(name)
		if !ok || sender != r.Self {
			continue
		}
		a, err := db.GetOwnerAction(ctx, r.DB, n)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if a == nil || a.Done {
			stale = append(stale, name)
		}
	}
	if len(stale) > 0 && v.T != nil {
		sort.Strings(stale)
		z := &oauth.TransportZone{T: v.T, Zone: v.Zone, Keys: r.Keys, Prefix: peer.ActionPrefix}
		if err := z.Delete(ctx, stale...); err != nil {
			errs = append(errs, err)
		}
	}
	if err := db.PruneOwnerActions(ctx, r.DB, r.now().Add(-keepDone)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (r *Runner) finish(ctx context.Context, a db.OwnerAction) error {
	ans, ok, err := db.OwnerActionAppliedTx(ctx, r.DB, r.Self, a.N)
	if err != nil || !ok {
		return err
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh actions: finishing %d: %w", a.N, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := db.FinishOwnerActionTx(ctx, tx, a, ans, r.now()); err != nil {
		return err
	}
	return tx.Commit()
}
