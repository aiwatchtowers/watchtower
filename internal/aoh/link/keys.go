package link

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
)

// EpochRetention is how long an epoch stays in a ring after a later one
// became current (§6.5); it also needs no long-lived record to name it.
const EpochRetention = 30 * 24 * time.Hour

// keeperPages bounds the zone pages one tick reads; the rest follows on the
// next tick.
const keeperPages = 64

// hubEpochPrefix names a hub key epoch in the ring's rotated_for list.
const hubEpochPrefix = "hub/"

// Members is the running hub as the key keeper needs it: its identity, its
// linked phones, and its identity's current key epoch (0: unknown).
// Identity is the caller's own copy with Signing and Agreement only: the
// keeper zeroes it after the tick, and the hub may zero its own when it
// stops meanwhile.
type Members struct {
	Identity identity.Identity
	Phones   []Phone
	HubEpoch uint32
}

// HubMembers reads the running hub; ok false while the hub is off.
type HubMembers interface {
	Members() (m Members, ok bool, err error)
}

// Keeper is Task 34's workspace key keeper (§6.5), a host runner Ticker on
// both hosts. Every tick, with the relay reached:
//
//   - the AOH opens the keyboxes the primary wrote it for epochs newer than
//     its current one and adds them to its ring;
//   - each host makes its newly linked phones readers of the zone (the
//     readers file, ReadersFileName) and, for a phone unlinked since,
//     writes rotate/<phone>, removes the reader, deletes the phone's
//     keyboxes and only then forgets it;
//   - the primary rotates for every rotate/ record, purge/ record and hub
//     key epoch it has not rotated for (the ring's rotated_for list, so a
//     restart never rotates twice), then deletes the rotate/ records;
//   - each host writes the keyboxes it owes and lacks — every epoch of its
//     ring for each of its readers, and on the primary for the AOH — and
//     deletes its own keyboxes of epochs no longer in its ring;
//   - an epoch past EpochRetention that no lease, config or applied/ record
//     names leaves the ring.
//
// The zone view is read from cursor 0 at start, so a start-up re-writes
// any keybox a crash left out. Every step is idempotent: a keybox for one
// (member, epoch) always carries the same key, a reader add or remove
// repeats harmlessly, a deletion is conditional on the seq read.
//
// Writers: kb/<phone>/… the host the phone is paired to; kb/<aoh>/… and the
// epochs the primary; rotate/<phone> the host that unlinked the phone,
// deleted by the primary; the readers file this keeper and Accept, under
// its lock. The long-lived records are re-encrypted by their own writers
// (the lease by its holder, config by the publisher, applied/ by the host
// runner), each of which seals under the current epoch.
type Keeper struct {
	HubDir string
	State  State
	Keys   KeyRing
	Hub    HubMembers
	Now    func() time.Time
	Logf   func(format string, args ...any)

	since uint64
	recs  map[string]keptRec
	noted map[string]bool // reader refusals and unopened keyboxes, logged once
	// granted is when the relay last confirmed a phone's grant (device +
	// "/" + relay id), in memory: a start confirms every grant again.
	granted map[string]time.Time
	// refusedAt is when the relay last refused a grant (device + relay id).
	refusedAt map[string]time.Time
	// revokeFrom is where RevokeReaders starts in its sorted list: one
	// further each call, so a phone that hangs is not first every tick.
	revokeFrom int
}

// regrantEvery is how often a confirmed reader grant is made again. A
// phone paired with both hosts is one reader of the zone: the host it is
// unlinked from takes the grant away, and the other gives it back within
// this time (its keyboxes, deleted too, are written on the next tick).
const regrantEvery = time.Hour

// refusedRetryEvery is how often a grant the relay refused (a device it
// does not know, or no phone) is asked again: each try rewrites the readers
// file (pending, then refused) with two fsyncs.
const refusedRetryEvery = 10 * time.Minute

// KeyRing is the keeper's view of the workspace key ring: *peer.KeyStore
// (an interface so a test can fail one write).
type KeyRing interface {
	Confirm(ctx context.Context) error
	Current() (peer.WorkspaceKey, bool)
	Key(epoch uint32) (peer.WorkspaceKey, bool)
	Epochs() []peer.EpochInfo
	Add(ctx context.Context, k peer.WorkspaceKey) error
	Drop(ctx context.Context, epoch uint32) error
	RotateFor(ctx context.Context, names []string) (peer.WorkspaceKey, bool, error)
	NoteRotated(ctx context.Context, names []string) error
	ForgetRotated(ctx context.Context, keep func(name string) bool) error
	RotatedFor() []string
}

// keptRec is a record of the zone view the keeper needs.
type keptRec struct {
	seq uint64
	// epoch is the workspace epoch a lease, config or applied/ record is
	// sealed under; 0 for others or a record that does not parse.
	epoch uint32
	// env is kept for the AOH's own keyboxes and the removal record.
	env []byte
}

func (k *Keeper) zone() string { return transport.PeerZone(k.State.WorkspaceLinkID) }

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *Keeper) logf(format string, args ...any) {
	if k.Logf != nil {
		k.Logf("aoh keys: "+format, args...)
		return
	}
	log.Printf("aoh keys: "+format, args...)
}

// once logs format the first time key is seen.
func (k *Keeper) once(key, format string, args ...any) {
	if k.noted == nil {
		k.noted = map[string]bool{}
	}
	if k.noted[key] {
		return
	}
	k.noted[key] = true
	k.logf(format, args...)
}

// Tick is the keeper's work for one runner tick (host.Ticker).
func (k *Keeper) Tick(ctx context.Context, t transport.Transport) error {
	// An epoch a past write left unconfirmed (peer.ErrNotDurable) is held,
	// so no retried Add or rotation would confirm it: nothing is sealed or
	// published under it until the ring is durable. First, so no other
	// failure lets the host seal under it.
	if err := k.Keys.Confirm(ctx); err != nil {
		return fmt.Errorf("aoh keys: confirming the key ring: %w", err)
	}
	m, ok, err := k.Hub.Members()
	if err != nil {
		return fmt.Errorf("aoh keys: reading the hub's phones: %w", err)
	}
	defer m.Identity.Zero()
	if !ok {
		return nil
	}
	complete, err := k.sync(ctx, t)
	if err != nil {
		return fmt.Errorf("aoh keys: reading the zone: %w", err)
	}
	var errs []error
	if k.State.Role == RoleAOH {
		errs = append(errs, k.openOwn(ctx, m))
	}
	errs = append(errs, k.readers(ctx, t, m, complete))
	if complete {
		if k.State.Role == RolePrimary {
			err := k.rotate(ctx, t, m)
			errs = append(errs, err)
			if errors.Is(err, peer.ErrNotDurable) {
				// A power loss may still take the new epoch back: no keybox
				// for it this tick (peer.KeyStore.Rotate); the next tick's
				// RotateFor syncs the file again.
				return errors.Join(errs...)
			}
		}
		errs = append(errs, k.keyboxes(ctx, t, m), k.drop(ctx))
	}
	return errors.Join(errs...)
}

// sync brings the keeper's view of the zone up to date; complete says the
// whole live set is known (no page left).
func (k *Keeper) sync(ctx context.Context, t transport.Transport) (complete bool, err error) {
	if k.recs == nil {
		k.recs, k.since = map[string]keptRec{}, 0
	}
	for range keeperPages {
		b, err := t.Changes(ctx, k.zone(), k.since)
		if errors.Is(err, transport.ErrTokenExpired) && k.since != 0 {
			k.since = 0
			continue
		}
		if err != nil {
			return false, err
		}
		if b.Reset {
			clear(k.recs)
		}
		for _, s := range b.Changed {
			k.keep(s)
		}
		for _, n := range b.Deleted {
			delete(k.recs, n)
		}
		k.since = b.NewSeq
		if !b.More {
			return true, nil
		}
	}
	return false, nil
}

func (k *Keeper) keep(s transport.Stored) {
	n := s.Name
	switch {
	case strings.HasPrefix(n, peer.KeyboxPrefix):
		r := keptRec{seq: s.RecordSeq}
		if m, _, ok := peer.ParseKeyboxName(n); ok && k.State.Role == RoleAOH && m == k.State.AOH.HubID {
			r.env = bytes.Clone(s.Envelope)
		}
		k.recs[n] = r
	case n == peer.LeaseName || n == peer.ConfigName || strings.HasPrefix(n, peer.AppliedPrefix):
		e, err := peer.SealedEpoch(s.Envelope)
		if err != nil {
			e = 0
		}
		k.recs[n] = keptRec{seq: s.RecordSeq, epoch: e}
	case strings.HasPrefix(n, peer.RotatePrefix), strings.HasPrefix(n, peer.PurgePrefix):
		k.recs[n] = keptRec{seq: s.RecordSeq}
	case n == RemovalName(k.State.AOH.HubID):
		// Task 35: the primary rotates for it and owes the AOH no keybox
		// more; the AOH keeps the envelope for its Unlinker to verify. The
		// primary keeps only its own (signed with its key): one the AOH
		// wrote stops nothing (writeRemoval overwrites it).
		if k.State.Role == RolePrimary {
			if _, err := OpenRemoval(k.Keys, k.State, s.Envelope); err != nil {
				k.once("removal/"+strconv.FormatUint(s.RecordSeq, 10), "aoh keys: a removal record that is not this host's was ignored")
				delete(k.recs, n)
				return
			}
		}
		k.recs[n] = keptRec{seq: s.RecordSeq, env: bytes.Clone(s.Envelope)}
	default:
		delete(k.recs, n) // a name this keeper does not track
	}
}

// openOwn (the AOH) adds the epochs the primary's keyboxes bring that it
// does not hold and that are newer than its oldest held one: a late keybox
// of an epoch below current is taken too. An epoch dropped from the middle
// of the ring (unreferenced while an older one still is) can come back
// while the primary still holds its keybox; it then stays another 30 days
// (a late epoch counts as superseded when it arrives) and is dropped under
// the usual rule.
func (k *Keeper) openOwn(ctx context.Context, m Members) error {
	// An epoch below the oldest held one was dropped (or predates the
	// link): never taken back. Any other missing epoch is, also one older
	// than current whose keybox came late (relay down mid-write, a failed
	// Add last tick).
	held := k.Keys.Epochs() // oldest first
	if len(held) == 0 {
		return nil
	}
	oldest := held[0].Epoch
	prim, err := secure.ParseID(k.State.Primary.HubID)
	if err != nil {
		return fmt.Errorf("aoh keys: the primary's id: %w", err)
	}
	me, err := secure.ParseID(k.State.AOH.HubID)
	if err != nil {
		return fmt.Errorf("aoh keys: this host's id: %w", err)
	}
	type box struct {
		name  string
		epoch uint32
	}
	var boxes []box
	for name := range k.recs {
		if mem, e, ok := peer.ParseKeyboxName(name); ok && mem == k.State.AOH.HubID && e > oldest {
			boxes = append(boxes, box{name, e})
		}
	}
	slices.SortFunc(boxes, func(a, b box) int { return int(int64(a.epoch) - int64(b.epoch)) })
	var errs []error
	for _, b := range boxes {
		if _, held := k.Keys.Key(b.epoch); held {
			continue
		}
		r := k.recs[b.name]
		key, err := peer.OpenKeybox(b.name, r.env, m.Identity.Agreement, prim, me, k.State.Primary.SigningKey)
		if err != nil {
			k.once("kb/"+b.name+"/"+strconv.FormatUint(r.seq, 10), "this host's keybox for epoch %d does not open; skipped: %v", b.epoch, err)
			continue
		}
		if err := k.Keys.Add(ctx, key); err != nil {
			// The next tick tries it again, also once a newer epoch is in.
			errs = append(errs, fmt.Errorf("aoh keys: adding epoch %d: %w", b.epoch, err))
			continue
		}
		k.logf("workspace key epoch %d received from the primary", b.epoch)
	}
	return errors.Join(errs...)
}

// readers makes this host's newly linked phones readers of the zone, takes
// back the relay ids a linked phone no longer uses and the unlinked phones'
// grants (see Keeper and ReadersFileName).
func (k *Keeper) readers(ctx context.Context, t transport.Transport, m Members, complete bool) error {
	pz, ok := t.(transport.PeerZones)
	if !ok {
		return nil
	}
	file, err := loadReaders(k.HubDir)
	if err != nil {
		return err
	}
	linked := map[string]Phone{}
	for _, p := range m.Phones {
		linked[p.DeviceID] = p
	}
	var errs []error
	for _, p := range sortedPhones(m.Phones) {
		if !k.phoneMember(p) {
			continue
		}
		if err := k.grant(ctx, pz, p, file[p.DeviceID][p.RelayID]); err != nil {
			errs = append(errs, err)
			continue
		}
		// A relay id the phone no longer uses (it re-registered with the
		// relay): its grant goes, kept in the file until it has.
		for _, old := range slices.Sorted(maps.Keys(file[p.DeviceID])) {
			if old == p.RelayID {
				continue
			}
			if err := k.revoke(ctx, pz, p.DeviceID, old); err != nil {
				errs = append(errs, err)
			}
		}
	}
	for _, dev := range slices.Sorted(maps.Keys(file)) {
		if _, ok := linked[dev]; ok {
			continue
		}
		if err := k.removeReader(ctx, t, pz, dev, file[dev], complete); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// grant makes p a reader unless the relay confirmed it before: recorded
// first (pending), confirmed after the call. A confirmed grant is made
// again after a start and every regrantEvery (idempotent on the relay).
func (k *Keeper) grant(ctx context.Context, pz transport.PeerZones, p Phone, confirmed bool) error {
	key := p.DeviceID + "/" + p.RelayID
	if at, ok := k.granted[key]; confirmed && ok && k.now().Sub(at) < regrantEvery {
		return nil
	}
	if at, ok := k.refusedAt[key]; ok && k.now().Sub(at) < refusedRetryEvery {
		return nil
	}
	if !confirmed {
		if err := changeReaders(ctx, k.HubDir, func(r readerGrants) { r.pending(p.DeviceID, p.RelayID) }); err != nil {
			return err
		}
	}
	err := pz.AddPeerReader(ctx, k.zone(), p.RelayID)
	switch {
	case errors.Is(err, transport.ErrZoneForbidden), errors.Is(err, transport.ErrNotFound):
		// A registered device that is no phone, or one the relay does
		// not know yet: tried again every refusedRetryEvery, logged once.
		k.once("reader/"+p.RelayID, "a linked phone is not a reader of the link's zone yet: %v", err)
		if k.refusedAt == nil {
			k.refusedAt = map[string]time.Time{}
		}
		k.refusedAt[key] = k.now()
		if confirmed {
			return nil
		}
		return changeReaders(ctx, k.HubDir, func(r readerGrants) { r.refused(p.DeviceID, p.RelayID) })
	case err != nil:
		return fmt.Errorf("aoh keys: adding a phone reader: %w", err)
	}
	if k.granted == nil {
		k.granted = map[string]time.Time{}
	}
	k.granted[key] = k.now()
	delete(k.refusedAt, key)
	if confirmed {
		return nil
	}
	if err := changeReaders(ctx, k.HubDir, func(r readerGrants) { r.added(p.DeviceID, p.RelayID) }); err != nil {
		return err
	}
	k.logf("a linked phone was made a reader of the link's zone")
	return nil
}

// revoke takes one relay id of dev out as a reader and forgets it.
func (k *Keeper) revoke(ctx context.Context, pz transport.PeerZones, dev, relayID string) error {
	switch err := pz.RemovePeerReader(ctx, k.zone(), relayID); {
	case err == nil, errors.Is(err, transport.ErrNotFound):
	case errors.Is(err, transport.ErrZoneForbidden):
		// The id is a host member of the zone, or this host may no longer
		// remove readers (it was made a reader itself by its removal).
		k.once("unreader/"+relayID, "a phone's former reader id could not be removed (a host member, or this host is no longer one): %v", err)
	default:
		return fmt.Errorf("aoh keys: removing a phone reader: %w", err)
	}
	return changeReaders(ctx, k.HubDir, func(r readerGrants) { r.revoked(dev, relayID) })
}

// RevokeReaders takes every relay id the readers file lists out as a
// reader of the zone (Task 35, the AOH's removal, after its hub is off:
// Members then says the hub is off and Tick grants and revokes nothing).
// No rotation is asked for: the host is leaving the link. A refusal
// (ErrZoneForbidden: this AOH is already a reader itself) or a missing id
// counts as done, so a removed AOH does not wait for what it may not do;
// any other error is returned and the next tick tries again.
func (k *Keeper) RevokeReaders(ctx context.Context, t transport.Transport) error {
	pz, ok := t.(transport.PeerZones)
	if !ok {
		return nil
	}
	g, err := loadReaders(k.HubDir)
	if err != nil {
		return err
	}
	// The readers share one budget, half of what is left of the tick, so
	// the step after this one still has time. They go one by one, each
	// with what is left of the budget, so a slow but working relay gets
	// through as many as fit; the ones not reached, or failed, stay in
	// the file for the next tick, which starts one phone further, so one
	// that hangs is not first every time.
	type reader struct{ dev, id string }
	var all []reader
	for _, dev := range slices.Sorted(maps.Keys(g)) {
		for _, id := range slices.Sorted(maps.Keys(g[dev])) {
			all = append(all, reader{dev, id})
		}
	}
	if len(all) == 0 {
		return nil
	}
	budget := revokeBudget
	if dl, ok := ctx.Deadline(); ok {
		budget = time.Until(dl) / 2
	}
	bctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	from := k.revokeFrom % len(all)
	k.revokeFrom = from + 1
	var errs []error
	for i := range all {
		if err := bctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("aoh/link: %d reader(s) left for the next tick: %w", len(all)-i, err))
			break
		}
		r := all[(from+i)%len(all)]
		errs = append(errs, k.revoke(bctx, pz, r.dev, r.id))
	}
	return errors.Join(errs...)
}

// revokeBudget is RevokeReaders' budget when the caller gave no deadline.
const revokeBudget = 30 * time.Second

// removeReader takes an unlinked phone out: its reader grants first, then
// the rotation request, its keyboxes, then the readers file. A step that
// fails leaves the phone in the file; the next tick repeats from the first
// step not done. The rotation is asked for only once no grant is left, so
// the new epoch never reaches a phone that can still read, and only on a
// complete view. A crash after the request and before the file is
// written, with the primary done with the request in between, asks once
// more on the next start: one extra rotation, nothing lost.
func (k *Keeper) removeReader(ctx context.Context, t transport.Transport, pz transport.PeerZones, dev string, relayIDs map[string]bool, complete bool) error {
	// A phone paired again after this unlink is granted at once, not after
	// a past refusal's pause.
	maps.DeleteFunc(k.refusedAt, func(key string, _ time.Time) bool { return strings.HasPrefix(key, dev+"/") })
	maps.DeleteFunc(k.granted, func(key string, _ time.Time) bool { return strings.HasPrefix(key, dev+"/") })
	for _, id := range slices.Sorted(maps.Keys(relayIDs)) {
		if err := k.revoke(ctx, pz, dev, id); err != nil {
			return err
		}
	}
	if !complete {
		// An incomplete view may miss the phone's pending request: one
		// written over it would cost a second rotation.
		return nil
	}
	name := peer.RotateName(dev)
	if _, ok := k.recs[name]; !ok {
		cur, ok := k.Keys.Current()
		if !ok {
			k.once("rotate/nokey", "an unlinked phone's rotation request waits: no workspace key held")
			return nil
		}
		rec, err := peer.SealRecord(cur, k.zone(), name, []byte("{}"))
		if err != nil {
			return err
		}
		outs, err := t.Save(ctx, []transport.SaveItem{{Record: rec}})
		if err != nil {
			return fmt.Errorf("aoh keys: writing a rotation request: %w", err)
		}
		if len(outs) != 1 || outs[0].Refused != nil {
			return fmt.Errorf("aoh keys: the relay refused a rotation request: %w", refusal(outs))
		}
		k.recs[name] = keptRec{seq: outs[0].RecordSeq}
	}
	if err := k.deleteBoxes(ctx, t, func(member string, _ uint32) bool { return member == dev }); err != nil {
		return err
	}
	if err := changeReaders(ctx, k.HubDir, func(r readerGrants) { r.dropDevice(dev) }); err != nil {
		return err
	}
	k.logf("an unlinked phone lost its reader role on the link's zone")
	return nil
}

// phoneMember says whether p can be a reader and get keyboxes: valid keys,
// a relay id, and not one of the link's hosts.
func (k *Keeper) phoneMember(p Phone) bool {
	if p.RelayID == "" || p.DeviceID == k.State.AOH.HubID || p.DeviceID == k.State.Primary.HubID {
		return false
	}
	if _, err := secure.ParseID(p.DeviceID); err != nil {
		return false
	}
	_, err := ecdh.X25519().NewPublicKey(p.AgreementKey)
	return err == nil
}

// rotate (the primary) mints an epoch for the requests it has not rotated
// for and deletes the rotate/ records it rotated for.
func (k *Keeper) rotate(ctx context.Context, t transport.Transport, m Members) error {
	var pending, rotates []string
	for name, r := range k.recs {
		switch {
		case strings.HasPrefix(name, peer.RotatePrefix):
			pending = append(pending, rotateKey(name, r.seq))
			rotates = append(rotates, name)
		case strings.HasPrefix(name, peer.PurgePrefix), strings.HasPrefix(name, peer.RemovedPrefix):
			pending = append(pending, name)
		}
	}
	hubName := ""
	if m.HubEpoch != 0 {
		hubName = hubEpochPrefix + strconv.FormatUint(uint64(m.HubEpoch), 10)
		seen := slices.ContainsFunc(k.Keys.RotatedFor(), func(n string) bool { return strings.HasPrefix(n, hubEpochPrefix) })
		if !seen {
			// The first hub epoch the keeper sees: the link's epoch covers it.
			if err := k.Keys.NoteRotated(ctx, []string{hubName}); err != nil {
				return fmt.Errorf("aoh keys: recording the hub key epoch: %w", err)
			}
		}
		pending = append(pending, hubName)
	}
	slices.Sort(pending)
	if _, _, err := k.Keys.RotateFor(ctx, pending); err != nil {
		return fmt.Errorf("aoh keys: rotating the workspace key: %w", err)
	}
	slices.Sort(rotates)
	var errs []error
	for _, name := range rotates {
		r := k.recs[name]
		outs, err := t.Delete(ctx, k.zone(), []transport.DeleteItem{{Name: name, Expect: transport.Expect{Mode: transport.ExpectSeq, Seq: r.seq}}})
		if err != nil {
			errs = append(errs, fmt.Errorf("aoh keys: deleting a rotation request: %w", err))
			continue
		}
		if len(outs) == 1 && outs[0].Refused == nil && outs[0].Conflict == nil {
			delete(k.recs, name)
		}
	}
	err := k.Keys.ForgetRotated(ctx, func(n string) bool {
		switch {
		case strings.HasPrefix(n, hubEpochPrefix):
			return hubName == "" || n == hubName
		case strings.HasPrefix(n, peer.RotatePrefix):
			name, seq, _ := strings.Cut(n, "@")
			r, ok := k.recs[name]
			return ok && strconv.FormatUint(r.seq, 10) == seq
		case strings.HasPrefix(n, peer.PurgePrefix), strings.HasPrefix(n, peer.RemovedPrefix):
			_, ok := k.recs[n]
			return ok
		}
		return true
	})
	if err != nil {
		errs = append(errs, fmt.Errorf("aoh keys: pruning the rotation requests: %w", err))
	}
	return errors.Join(errs...)
}

// removal is the removal record of this link's AOH in the view: its
// envelope and seq.
func (k *Keeper) removal() (env []byte, seq uint64, ok bool) {
	r, ok := k.recs[RemovalName(k.State.AOH.HubID)]
	return r.env, r.seq, ok
}

// rotateKey is a rotate/ record's entry in rotated_for: its name and seq,
// so a phone unlinked again later (a new record) rotates again.
func rotateKey(name string, seq uint64) string {
	return name + "@" + strconv.FormatUint(seq, 10)
}

// keyboxes writes the keyboxes this host owes and lacks and deletes its own
// keyboxes of epochs that left its ring.
func (k *Keeper) keyboxes(ctx context.Context, t transport.Transport, m Members) error {
	file, err := loadReaders(k.HubDir)
	if err != nil {
		return err
	}
	type member struct {
		id secure.ID
		kx *ecdh.PublicKey
	}
	owed := map[string]member{}
	for _, p := range m.Phones {
		if !file[p.DeviceID][p.RelayID] || !k.phoneMember(p) {
			continue
		}
		id, _ := secure.ParseID(p.DeviceID)
		kx, _ := ecdh.X25519().NewPublicKey(p.AgreementKey)
		owed[p.DeviceID] = member{id, kx}
	}
	if _, removed := k.recs[RemovalName(k.State.AOH.HubID)]; k.State.Role == RolePrimary && !removed {
		id, err := secure.ParseID(k.State.AOH.HubID)
		if err != nil {
			return fmt.Errorf("aoh keys: the always-on host's id: %w", err)
		}
		kx, err := ecdh.X25519().NewPublicKey(k.State.AOH.AgreementKey)
		if err != nil {
			return fmt.Errorf("aoh keys: the always-on host's key: %w", err)
		}
		owed[k.State.AOH.HubID] = member{id, kx}
	}
	me := secure.DeviceID(m.Identity.Signing.Public().(ed25519.PublicKey))
	var items []transport.SaveItem
	var names []string
	for _, dev := range slices.Sorted(maps.Keys(owed)) {
		mb := owed[dev]
		for _, e := range k.Keys.Epochs() {
			name := peer.KeyboxName(mb.id.String(), e.Epoch)
			if _, ok := k.recs[name]; ok {
				continue
			}
			key, ok := k.Keys.Key(e.Epoch)
			if !ok {
				continue
			}
			rec, err := peer.SealKeybox(k.zone(), mb.kx, me, mb.id, key, m.Identity.Signing)
			if err != nil {
				return err
			}
			items, names = append(items, transport.SaveItem{Record: rec}), append(names, name)
		}
	}
	var errs []error
	if len(items) > 0 {
		outs, err := t.Save(ctx, items)
		if err != nil {
			return fmt.Errorf("aoh keys: writing keyboxes: %w", err)
		}
		saved := 0
		for i, o := range outs {
			if i >= len(names) || o.Refused != nil || !o.Saved {
				continue
			}
			k.recs[names[i]] = keptRec{seq: o.RecordSeq}
			saved++
		}
		if saved < len(items) {
			errs = append(errs, fmt.Errorf("aoh keys: the relay refused %d keybox(es): %w", len(items)-saved, refusal(outs)))
		}
		if saved > 0 {
			k.logf("%d keybox(es) written", saved)
		}
	}
	cur, ok := k.Keys.Current()
	if !ok {
		return errors.Join(errs...)
	}
	errs = append(errs, k.deleteBoxes(ctx, t, func(mem string, e uint32) bool {
		if _, mine := owed[mem]; !mine || e >= cur.Epoch {
			return false
		}
		_, held := k.Keys.Key(e)
		return !held
	}))
	return errors.Join(errs...)
}

// deleteBoxes deletes the keyboxes of the view that match, conditional on
// the seq read.
func (k *Keeper) deleteBoxes(ctx context.Context, t transport.Transport, match func(member string, epoch uint32) bool) error {
	var items []transport.DeleteItem
	for _, name := range slices.Sorted(maps.Keys(k.recs)) {
		if mem, e, ok := peer.ParseKeyboxName(name); ok && match(mem, e) {
			items = append(items, transport.DeleteItem{Name: name, Expect: transport.Expect{Mode: transport.ExpectSeq, Seq: k.recs[name].seq}})
		}
	}
	if len(items) == 0 {
		return nil
	}
	outs, err := t.Delete(ctx, k.zone(), items)
	if err != nil {
		return fmt.Errorf("aoh keys: deleting keyboxes: %w", err)
	}
	for i, o := range outs {
		if i < len(items) && o.Refused == nil && o.Conflict == nil {
			delete(k.recs, items[i].Name)
		}
	}
	if len(outs) != len(items) {
		return errors.New("aoh keys: the relay answered a keybox delete short")
	}
	for _, o := range outs {
		if o.Refused != nil || o.Conflict != nil {
			return fmt.Errorf("aoh keys: a keybox delete did not go through: %w", refusal(outs))
		}
	}
	return nil
}

// drop removes the epochs past EpochRetention that no long-lived record
// names.
func (k *Keeper) drop(ctx context.Context) error {
	cur, ok := k.Keys.Current()
	if !ok {
		return nil
	}
	named := map[uint32]bool{}
	for name, r := range k.recs {
		if name == peer.LeaseName || name == peer.ConfigName || strings.HasPrefix(name, peer.AppliedPrefix) {
			named[r.epoch] = true
		}
	}
	now := k.now()
	var errs []error
	for _, e := range k.Keys.Epochs() {
		if e.Epoch == cur.Epoch || e.SupersededAt.IsZero() || now.Sub(e.SupersededAt) < EpochRetention || named[e.Epoch] {
			continue
		}
		if err := k.Keys.Drop(ctx, e.Epoch); err != nil {
			errs = append(errs, fmt.Errorf("aoh keys: dropping epoch %d: %w", e.Epoch, err))
		}
	}
	return errors.Join(errs...)
}

// refusal is the first refusal or conflict of outs.
func refusal(outs []transport.Outcome) error {
	for _, o := range outs {
		switch {
		case o.Refused != nil:
			return o.Refused
		case o.Conflict != nil:
			return errors.New("the record changed meanwhile")
		}
	}
	return errors.New("no answer")
}

func sortedPhones(ps []Phone) []Phone {
	out := slices.Clone(ps)
	slices.SortFunc(out, func(a, b Phone) int { return strings.Compare(a.DeviceID, b.DeviceID) })
	return out
}
