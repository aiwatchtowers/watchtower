package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/transport"
)

// Removing an always-on host (spec §6.5, UI spec §2.7, Task 35).
//
// `aoh unlink` only asks: RequestUnlink records State.Unlinking in aoh.json
// under the link lock. The steps run in the daemon's host runner, the one
// writer of the lease and the zone (Unlinker.Tick, once per runner tick);
// each step is idempotent and recorded in aoh.json before the next starts,
// so a crash or a restart goes on from the step it reached.
//
// The primary: hand-back (the runner's own request, or the AOH's lease
// running out) → the signed removed/<aoh> record and the AOH demoted to a
// reader → the workspace key rotated without it (the key keeper, Task 34;
// skipped with the hub off, when the keeper does not run) → drop. The AOH,
// on a verified removed/<self> record or a local `aoh unlink`: the hub's
// owner-off (its phones unlinked, what it published wiped) → its sign-ins
// revoked → drop.
//
// drop: the removed entry (aoh-removed.json) first, then the journal left
// (triggers and the link's journal state), the host's own files, aoh.json,
// and last the key ring and the readers file; the entry is marked erased.
// A crash after aoh.json went leaves the entry unerased, and SweepRemoved
// erases the rest. The zone itself goes later (SweepRemoved): when the
// owner says the host is gone for good, or 30 days after the removal; the
// relay cannot tell when the AOH device itself is gone (no such op), so
// nothing waits for that.
//
// Writers of aoh.json: Link/Accept (no unlink runs while they hold the
// lock, and they refuse a host with a link, except a resume), RequestUnlink
// and the Unlinker's step saves, all under the link lock; the Unlinker
// re-reads the file under the lock before each save, so a GoneForGood
// RequestUnlink adds meanwhile is kept.

// Unlink steps (State.Unlinking.Step).
const (
	// The primary.
	StepHandback = "handback" // waiting for the lease
	StepRemoved  = "removed"  // writing removed/<aoh>, demoting the AOH
	StepRotate   = "rotate"   // waiting for the rotation without the AOH
	// The AOH.
	StepHubOff = "hub_off" // the hub's owner-off: phones and published data
	StepGrants = "grants"  // revoking this host's sign-ins
	// Both.
	StepDrop = "drop"
)

// Unlinking is a removal under way.
type Unlinking struct {
	Step        string    `json:"step"`
	RequestedAt time.Time `json:"requested_at"`
	// GoneForGood: the owner said the AOH will never come back; the zone
	// is deleted with the drop instead of 30 days later.
	GoneForGood bool `json:"gone_for_good,omitempty"`
	// RemovedAt is the removal's time: the primary's clock when it wrote
	// the removed/ record, signed in it (zero until written or read).
	RemovedAt time.Time `json:"removed_at,omitzero"`
}

// ErrUnlinkLinking is returned when the link is not finished; `aoh link` resumes or redoes
// it first.
var ErrUnlinkLinking = errors.New("aoh/link: the workspace link is not finished; finish it first")

// RequestUnlink records the owner's `aoh unlink` in aoh.json and returns
// the state; a removal already under way is kept, gone-for-good added.
// ErrNotLinked when there is no link.
func RequestUnlink(ctx context.Context, hubDir string, goneForGood bool, now time.Time) (State, error) {
	unlock, err := lock(ctx, hubDir)
	if err != nil {
		return State{}, err
	}
	defer unlock()
	st, ok, err := Load(hubDir)
	switch {
	case err != nil:
		return State{}, err
	case !ok:
		return State{}, ErrNotLinked
	case st.Linking != "":
		return State{}, ErrUnlinkLinking
	}
	if st.Unlinking == nil {
		first := StepHandback
		if st.Role == RoleAOH {
			first = StepHubOff
		}
		st.Unlinking = &Unlinking{Step: first, RequestedAt: now.UTC()}
	} else if !goneForGood || st.Unlinking.GoneForGood {
		return st, nil
	}
	st.Unlinking.GoneForGood = st.Unlinking.GoneForGood || goneForGood
	return st, save(hubDir, st)
}

// UnlinkFacts is what the host runner tells the Unlinker each tick.
type UnlinkFacts struct {
	// T is the relay transport (the hub's, or a stopped hub's own
	// connection while an unlink runs); nil: none this tick.
	T transport.Transport
	// Held: this host holds the lease with the takeover gate open.
	Held bool
	// DropHost removes the host runner's own files (lease, runner state,
	// held file, workspace binding); idempotent.
	DropHost func() error
	// WaitUntil is when the lease the hand-back waits for runs out (zero:
	// unknown), for the progress line.
	WaitUntil time.Time
}

// ProgressFileName is the Unlinker's progress, for `aoh unlink --stream` in
// another process: written when it changes, removed with the drop. Its one
// writer is the Unlinker.
const ProgressFileName = "aoh-unlink-progress.json"

// Progress is the Unlinker's last tick, for `aoh unlink --stream` and the
// status block.
type Progress struct {
	Step string `json:"step"`
	// WaitingRelay: the step needs the relay and it was not reached.
	WaitingRelay bool `json:"waiting_relay,omitempty"`
	// WaitUntil (the hand-back): the lease runs out then.
	WaitUntil time.Time `json:"wait_until,omitzero"`
	// Err is the step's last failure (""), a sentence for the owner.
	Err  string `json:"error,omitempty"`
	Done bool   `json:"-"`
}

// LoadProgress reads the progress file (none: false).
func LoadProgress(hubDir string) (Progress, bool, error) {
	buf, err := os.ReadFile(filepath.Join(hubDir, ProgressFileName))
	if errors.Is(err, os.ErrNotExist) {
		return Progress{}, false, nil
	}
	if err != nil {
		return Progress{}, false, fmt.Errorf("aoh/link: reading %s: %w", ProgressFileName, err)
	}
	var p Progress
	if err := json.Unmarshal(buf, &p); err != nil {
		return Progress{}, false, fmt.Errorf("aoh/link: %s does not parse", ProgressFileName)
	}
	return p, true, nil
}

// Unlinker runs the removal's steps on the host runner's goroutine.
type Unlinker struct {
	HubDir string
	// Keeper is the runner's key keeper: its zone view brings the removal
	// record (the AOH) and its rotation (the primary).
	Keeper *Keeper
	// Signer signs the removal record (the primary).
	Signer Signer
	// HubOff is the AOH's hub owner-off; done once the hub is stopped and
	// no phone is linked or waiting. nil: done.
	HubOff func() (done bool, err error)
	// Revoke revokes this host's sign-ins (the AOH); idempotent. nil: none.
	Revoke func(ctx context.Context) error
	// Leave drops the journal (journal.Leave over the runner's database).
	Leave func(ctx context.Context) error
	// Drop removes other files of this link (the status block, the DPoP
	// key on the AOH); idempotent. nil: none.
	Drop func() error
	// Name is the peer's display name for the removed entry ("": none).
	Name func() string
	Now  func() time.Time
	Logf func(format string, args ...any)

	mu       sync.Mutex
	progress Progress
	wrote    bool
	badSeq   uint64 // the removal record seq logged as not trusted
}

func (u *Unlinker) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

func (u *Unlinker) logf(format string, args ...any) {
	if u.Logf != nil {
		u.Logf(format, args...)
	}
}

// ReaderRevokeGrace is how long the AOH's removal retries taking its phones
// out as readers of the zone before it goes on without.
const ReaderRevokeGrace = 10 * time.Minute

// Fenced says this host must seal nothing more under the zone's key: on the
// primary once the removal is written (rotate, drop: the AOH can still
// read the zone until the rotation), on the AOH as soon as its wipe starts
// (its writes are refused, or the owner is removing it). A file that
// cannot be read fences nothing: the tick's own steps fail on it anyway.
func (u *Unlinker) Fenced() bool {
	st, ok, err := Load(u.HubDir)
	if err != nil || !ok || st.Unlinking == nil {
		return false
	}
	if st.Role == RoleAOH {
		return true
	}
	return st.Unlinking.Step == StepRotate || st.Unlinking.Step == StepDrop
}

// Progress is the last tick's progress.
func (u *Unlinker) Progress() Progress {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.progress
}

func (u *Unlinker) setProgress(p Progress) {
	u.mu.Lock()
	same := u.progress == p && u.wrote
	u.progress = p
	u.wrote = true
	u.mu.Unlock()
	if same || p.Done {
		return
	}
	// Best effort: a lost line only delays what the stream shows.
	buf, _ := json.Marshal(p)
	if err := fsutil.WriteFileAtomic(filepath.Join(u.HubDir, ProgressFileName), buf, 0o600); err != nil {
		u.logf("aoh unlink: writing the progress: %v", err)
	}
}

// Tick runs the removal as far as it goes this tick; done: the link is
// gone (aoh.json removed) and the runner stops.
func (u *Unlinker) Tick(ctx context.Context, f UnlinkFacts) (done bool, err error) {
	st, ok, err := Load(u.HubDir)
	if err != nil || !ok {
		// Gone (an earlier tick finished, or someone removed the file):
		// the runner has nothing left to run on.
		return !ok && err == nil, err
	}
	if st.Unlinking == nil && st.Role == RoleAOH {
		if err := u.watchRemoval(ctx, st); err != nil {
			return false, err
		}
		if st, _, err = Load(u.HubDir); err != nil {
			return false, err
		}
	}
	if st.Unlinking == nil {
		return false, nil
	}
	for range 6 { // each pass runs one step; a step that waits returns
		step := st.Unlinking.Step
		next, err := u.step(ctx, st, f)
		p := Progress{Step: step}
		switch {
		case errors.Is(err, errWaitRelay):
			p.WaitingRelay = true
			u.setProgress(p)
			return false, nil
		case err != nil:
			p.Err = err.Error()
			u.setProgress(p)
			return false, err
		}
		if next == step {
			if step == StepHandback {
				p.WaitUntil = f.WaitUntil
			}
			u.setProgress(p)
			return false, nil
		}
		if next == "" {
			u.setProgress(Progress{Step: StepDrop, Done: true})
			return true, nil
		}
		if st, err = u.advance(ctx, step, next); err != nil {
			return false, err
		}
		if st.Unlinking == nil {
			return false, nil
		}
	}
	return false, nil
}

// errWaitRelay: the step needs the relay this tick did not have.
var errWaitRelay = errors.New("aoh/link: waiting for the relay")

// advance records step → next under the link lock (re-read, so another
// writer's change in between is kept).
func (u *Unlinker) advance(ctx context.Context, step, next string, set ...func(*Unlinking)) (State, error) {
	unlock, err := lock(ctx, u.HubDir)
	if err != nil {
		return State{}, err
	}
	defer unlock()
	st, ok, err := Load(u.HubDir)
	if err != nil || !ok || st.Unlinking == nil || st.Unlinking.Step != step {
		return st, err
	}
	st.Unlinking.Step = next
	for _, fn := range set {
		fn(st.Unlinking)
	}
	return st, save(u.HubDir, st)
}

// step runs st's step once and returns the step to go on with (the same:
// wait; "": dropped).
func (u *Unlinker) step(ctx context.Context, st State, f UnlinkFacts) (string, error) {
	switch st.Unlinking.Step {
	case StepHandback:
		if f.T == nil {
			return "", errWaitRelay
		}
		if !f.Held {
			return StepHandback, nil
		}
		return StepRemoved, nil
	case StepRemoved:
		if f.T == nil {
			return "", errWaitRelay
		}
		if !f.Held {
			// A restart at this step after the lease lapsed: the AOH may
			// hold it again, so back to the hand-back (nothing is written
			// or demoted before the lease is the primary's).
			return StepHandback, nil
		}
		at, err := u.writeRemoval(ctx, st, f.T)
		if err != nil {
			return "", err
		}
		if _, err := u.advance(ctx, StepRemoved, StepRotate, func(un *Unlinking) { un.RemovedAt = at }); err != nil {
			return "", err
		}
		return StepRotate, nil
	case StepRotate:
		if !u.rotated(st) {
			return StepRotate, nil
		}
		return StepDrop, nil
	case StepHubOff:
		if u.HubOff != nil {
			done, err := u.HubOff()
			if err != nil {
				return "", fmt.Errorf("turning the hub off: %w", err)
			}
			if !done {
				return StepHubOff, nil
			}
		}
		// With the hub off no phone is linked and the keeper grants no
		// more: the phones it made readers of the zone are taken out now,
		// so none keeps reading the link after the host is gone. A relay
		// error is retried every tick for ReaderRevokeGrace from the
		// request, then the step goes on with a log line: the owner's wipe
		// never waits on the relay for good (none configured is T nil).
		// After a removal by the primary this host, a reader itself, may
		// not remove readers (revoke counts that as done); such a phone
		// gets no later epoch and loses the zone when it is deleted.
		if u.Keeper != nil && f.T != nil {
			if err := u.Keeper.RevokeReaders(ctx, f.T); err != nil {
				if u.now().Sub(st.Unlinking.RequestedAt) < ReaderRevokeGrace {
					return "", relayWait(fmt.Errorf("taking the phones out as readers: %w", err))
				}
				u.logf("aoh unlink: the phones could not be taken out as readers; going on without: %v", err)
			}
		}
		return StepGrants, nil
	case StepGrants:
		if u.Revoke != nil {
			if err := u.Revoke(ctx); err != nil {
				return "", fmt.Errorf("revoking this host's sign-ins: %w", err)
			}
		}
		return StepDrop, nil
	case StepDrop:
		if err := u.drop(ctx, st, f); err != nil {
			return "", err
		}
		return "", nil
	}
	return "", fmt.Errorf("aoh/link: unknown unlink step %q", st.Unlinking.Step)
}

// writeRemoval demotes the AOH to a reader of the zone and saves
// removed/<aoh> under the current workspace key; returns the removal's time.
// Both are idempotent. The save is absent-only: a crash after it, and a
// rotation meanwhile, finds the first record and keeps it with its time,
// so the record stays under the epoch the AOH holds (a reseal would use the
// new one, which the AOH never gets). A record in its place the primary
// cannot verify (only the AOH can write one) is overwritten. The time is
// this host's clock, signed in; the relay's own time is not known before
// the save.
func (u *Unlinker) writeRemoval(ctx context.Context, st State, t transport.Transport) (time.Time, error) {
	pz, ok := t.(transport.PeerZones)
	if !ok {
		return time.Time{}, errors.New("aoh/link: the transport has no peer zones")
	}
	cur, ok := u.Keeper.Keys.Current()
	if !ok {
		return time.Time{}, errors.New("aoh/link: the key ring holds no workspace key")
	}
	at := u.now().UTC()
	rec, err := SealRemoval(cur, st, at, u.Signer)
	if err != nil {
		return time.Time{}, err
	}
	// Demoted first: from here on the AOH can only read, so a record it
	// put in the way cannot be written again between our attempts.
	err = pz.DemotePeerHost(ctx, transport.PeerZone(st.WorkspaceLinkID), st.AOH.RelayID)
	if err != nil && !errors.Is(err, transport.ErrNotFound) {
		return time.Time{}, relayWait(err)
	}
	expect := transport.Expect{Mode: transport.ExpectAbsent}
	saved := false
	for range 2 {
		outs, err := t.Save(ctx, []transport.SaveItem{{Record: rec, Expect: expect}})
		if err != nil {
			return time.Time{}, relayWait(err)
		}
		if len(outs) == 1 && outs[0].Saved {
			saved = true
			break
		}
		if len(outs) != 1 || outs[0].Refused != nil || outs[0].Conflict == nil {
			return time.Time{}, fmt.Errorf("the relay refused the removal record: %w", refusal(outs))
		}
		c := outs[0].Conflict
		if r, err := OpenRemoval(u.Keeper.Keys, st, c.Envelope); err == nil {
			at, saved = r.At, true // an earlier attempt's: kept
			break
		}
		expect = transport.Expect{Mode: transport.ExpectSeq, Seq: c.RecordSeq}
		if expect.Seq == 0 {
			return time.Time{}, errors.New("aoh/link: a removal record that is not this host's is in the way")
		}
	}
	if !saved {
		// Never advance without our record on the relay: the rotation
		// waits on it. The next tick tries again.
		return time.Time{}, errors.New("aoh/link: the removal record kept changing on the relay; trying again")
	}
	u.logf("aoh unlink: the always-on host was told it is removed and can only read now")
	return at, nil
}

// relayWait maps an unreachable relay to errWaitRelay.
func relayWait(err error) error {
	if errors.Is(err, transport.ErrUnavailable) {
		return errWaitRelay
	}
	return err
}

// rotated says the workspace key left the AOH behind: the keeper rotated
// for its removal record. With the hub off the keeper does not run and
// nothing is sealed under the zone again after the drop, so it is not
// waited for.
func (u *Unlinker) rotated(st State) bool {
	m, on, err := u.Keeper.Hub.Members()
	m.Identity.Zero()
	if err != nil || !on {
		return err == nil
	}
	return slices.Contains(u.Keeper.Keys.RotatedFor(), RemovalName(st.AOH.HubID))
}

// watchRemoval (the AOH) starts the wipe once the keeper's view holds a
// removal record of this host that checks out; any other is logged once
// and ignored.
func (u *Unlinker) watchRemoval(ctx context.Context, st State) error {
	env, seq, ok := u.Keeper.removal()
	if !ok {
		return nil
	}
	r, err := OpenRemoval(u.Keeper.Keys, st, env)
	if err != nil {
		if seq != u.badSeq {
			u.badSeq = seq
			u.logf("aoh unlink: a removal record that is not the primary's was ignored")
		}
		return nil
	}
	unlock, err := lock(ctx, u.HubDir)
	if err != nil {
		return err
	}
	defer unlock()
	cur, ok, err := Load(u.HubDir)
	if err != nil || !ok || cur.Unlinking != nil {
		return err
	}
	cur.Unlinking = &Unlinking{Step: StepHubOff, RequestedAt: u.now().UTC(), RemovedAt: r.At}
	u.logf("aoh unlink: the primary removed this host from the workspace; erasing it")
	return save(u.HubDir, cur)
}

// drop ends the link on this host (see the top of the file for the order).
func (u *Unlinker) drop(ctx context.Context, st State, f UnlinkFacts) error {
	e := RemovedEntry{
		WorkspaceLinkID: st.WorkspaceLinkID, Role: st.Role, AOH: st.AOH.HubID, AOHRelayID: st.AOH.RelayID,
		RemovedAt: st.Unlinking.RemovedAt, GoneForGood: st.Unlinking.GoneForGood,
		ZonePending: st.Role == RolePrimary,
	}
	if e.RemovedAt.IsZero() {
		e.RemovedAt = u.now().UTC()
	}
	if u.Name != nil {
		e.Name = u.Name()
	}
	// Under the link lock: SweepRemoved and MarkGoneForGood rewrite the
	// same file from other goroutines and processes.
	if err := func() error {
		unlock, err := lock(ctx, u.HubDir)
		if err != nil {
			return err
		}
		defer unlock()
		return addRemoved(u.HubDir, e)
	}(); err != nil {
		return err
	}
	if u.Leave != nil {
		if err := u.Leave(ctx); err != nil {
			return fmt.Errorf("leaving the journal: %w", err)
		}
	}
	for _, fn := range []func() error{f.DropHost, u.Drop} {
		if fn == nil {
			continue
		}
		if err := fn(); err != nil {
			return fmt.Errorf("removing the link's files: %w", err)
		}
	}
	unlock, err := lock(ctx, u.HubDir)
	if err != nil {
		return err
	}
	defer unlock()
	if err := removeSynced(u.HubDir, StateFileName); err != nil {
		return err
	}
	return eraseKeys(u.HubDir, st.WorkspaceLinkID)
}

// eraseKeys removes the key ring, the readers file and the unlink progress
// of a dropped link
// (aoh.json already gone) and marks its entry erased. Call under the link
// lock.
func eraseKeys(hubDir, linkID string) error {
	for _, name := range []string{peer.KeyRingFileName, ReadersFileName, ProgressFileName} {
		if err := removeSynced(hubDir, name); err != nil {
			return err
		}
	}
	return updateRemoved(hubDir, func(es []RemovedEntry) []RemovedEntry {
		for i := range es {
			if es[i].WorkspaceLinkID == linkID {
				es[i].Erased = true
			}
		}
		return es
	})
}

// removeSynced removes hubDir/name (none: fine) and syncs the dir.
func removeSynced(hubDir, name string) error {
	if err := os.Remove(filepath.Join(hubDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("aoh/link: removing %s: %w", name, err)
	}
	if err := syncDir(hubDir); err != nil {
		return fmt.Errorf("aoh/link: syncing the hub dir: %w", err)
	}
	return nil
}
