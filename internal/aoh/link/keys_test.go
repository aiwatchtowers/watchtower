package link

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// fakeMembers is a hub's phones as the keeper reads them.
type fakeMembers struct {
	mu     sync.Mutex
	id     identity.Identity
	phones []Phone
	epoch  uint32
	off    bool
}

func (m *fakeMembers) Members() (Members, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.off {
		return Members{}, false, nil
	}
	return Members{Identity: copyIdentity(m.id), Phones: slices.Clone(m.phones), HubEpoch: m.epoch}, true, nil
}

// copyIdentity is what the hub's Members gives: a copy of the two keys.
func copyIdentity(id identity.Identity) identity.Identity {
	a, err := ecdh.X25519().NewPrivateKey(id.Agreement.Bytes())
	if err != nil {
		panic(err)
	}
	return identity.Identity{Signing: slices.Clone(id.Signing), Agreement: a}
}

func (m *fakeMembers) pair(p Phone) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.phones = append(m.phones, p)
}

func (m *fakeMembers) unlink(dev string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.phones = slices.DeleteFunc(m.phones, func(p Phone) bool { return p.DeviceID == dev })
}

// flakyRelay fails the next reader add or remove; addLost makes the next
// add take effect and still fail (its answer lost); partial makes every
// change read report more to come (a view never complete).
type flakyRelay struct {
	Relay
	mu                sync.Mutex
	addErr, removeErr error
	addLost           bool
	partial           bool
	adds              int // AddPeerReader calls
}

func (r *flakyRelay) AddPeerReader(ctx context.Context, zone, phone string) error {
	r.mu.Lock()
	r.adds++
	err, lost := r.addErr, r.addLost
	r.addErr, r.addLost = nil, false
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if err := r.Relay.AddPeerReader(ctx, zone, phone); err != nil || !lost {
		return err
	}
	return errors.New("flaky: the answer was lost")
}

func (r *flakyRelay) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	b, err := r.Relay.Changes(ctx, zone, since)
	r.mu.Lock()
	b.More = b.More || r.partial
	r.mu.Unlock()
	return b, err
}

func (r *flakyRelay) RemovePeerReader(ctx context.Context, zone, phone string) error {
	r.mu.Lock()
	err := r.removeErr
	r.removeErr = nil
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.Relay.RemovePeerReader(ctx, zone, phone)
}

// keyFixture is a linked primary and AOH with a keeper each.
type keyFixture struct {
	f            *memfake.Fake
	aoh, prim    testHost
	aohM, primM  *fakeMembers
	aohK, primK  *Keeper
	zone         string
	clock        time.Time
	primR, aohR  *flakyRelay
	primPhones   []testPhone
	linkedAtLink peer.WorkspaceKey
}

func newKeyFixture(t *testing.T, primPhones ...string) *keyFixture {
	t.Helper()
	kf := &keyFixture{f: memfake.New(transport.KindRelay, nil), clock: time.Now()}
	kf.aoh, kf.prim = newHost(t, kf.f), newHost(t, kf.f)
	o := yes()
	for _, id := range primPhones {
		p := newPhone(t, kf.f, id)
		kf.primPhones = append(kf.primPhones, p)
		o.phones = append(o.phones, p.phone)
	}
	r := linkOnce(t, kf.aoh, kf.prim, o)
	kf.linkedAtLink = assertLinked(t, kf.aoh, kf.prim, r)
	kf.zone = transport.PeerZone(r.prState.WorkspaceLinkID)
	kf.primM = &fakeMembers{id: kf.prim.self.Identity, phones: o.phones}
	kf.aohM = &fakeMembers{id: kf.aoh.self.Identity}
	kf.primR, kf.aohR = &flakyRelay{Relay: kf.prim.relay}, &flakyRelay{Relay: kf.aoh.relay}
	kf.primK, kf.aohK = kf.keeper(t, kf.prim, kf.primM), kf.keeper(t, kf.aoh, kf.aohM)
	return kf
}

func (kf *keyFixture) keeper(t *testing.T, h testHost, m *fakeMembers) *Keeper {
	t.Helper()
	st, ks, err := Open(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Keeper{HubDir: h.dir, State: st, Keys: ks, Hub: m, Now: func() time.Time { return kf.clock }, Logf: t.Logf}
}

// restart replaces both keepers with fresh ones over the same hub dirs.
func (kf *keyFixture) restart(t *testing.T) {
	kf.primK, kf.aohK = kf.keeper(t, kf.prim, kf.primM), kf.keeper(t, kf.aoh, kf.aohM)
}

func (kf *keyFixture) tickPrim(t *testing.T) {
	t.Helper()
	if err := kf.primK.Tick(t.Context(), kf.primR); err != nil {
		t.Fatalf("primary keeper tick: %v", err)
	}
}

func (kf *keyFixture) tickAOH(t *testing.T) {
	t.Helper()
	if err := kf.aohK.Tick(t.Context(), kf.aohR); err != nil {
		t.Fatalf("AOH keeper tick: %v", err)
	}
}

// names is the zone's live record names with prefix, read by the primary.
func (kf *keyFixture) names(t *testing.T, prefix string) []string {
	t.Helper()
	var out []string
	for _, s := range readAll(t, kf.prim.view, kf.zone) {
		if strings.HasPrefix(s.Name, prefix) {
			out = append(out, s.Name)
		}
	}
	slices.Sort(out)
	return out
}

func (kf *keyFixture) save(t *testing.T, h testHost, name string, k peer.WorkspaceKey) {
	t.Helper()
	rec, err := peer.SealRecord(k, kf.zone, name, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.relay.Save(t.Context(), []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, v *memfake.Fake, zone string) []transport.Stored {
	t.Helper()
	out, err := tryReadAll(t.Context(), v, zone)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func tryReadAll(ctx context.Context, v *memfake.Fake, zone string) ([]transport.Stored, error) {
	live := map[string]transport.Stored{}
	var since uint64
	for {
		b, err := v.Changes(ctx, zone, since)
		if err != nil {
			return nil, err
		}
		for _, s := range b.Changed {
			live[s.Name] = s
		}
		for _, n := range b.Deleted {
			delete(live, n)
		}
		since = b.NewSeq
		if !b.More {
			break
		}
	}
	out := make([]transport.Stored, 0, len(live))
	for _, s := range live {
		out = append(out, s)
	}
	return out, nil
}

// mapRing is a phone's key ring.
type mapRing map[uint32]peer.WorkspaceKey

func (r mapRing) Key(e uint32) (peer.WorkspaceKey, bool) { k, ok := r[e]; return k, ok }

// phoneRing is what the phone's app holds: every keybox addressed to it
// that opens with one of the writers' keys.
func phoneRing(t *testing.T, p testPhone, zone string, writers ...testHost) mapRing {
	t.Helper()
	ring := mapRing{}
	member, _ := secure.ParseID(p.phone.DeviceID)
	for _, s := range readAll(t, p.view, zone) {
		m, e, ok := peer.ParseKeyboxName(s.Name)
		if !ok || m != p.phone.DeviceID {
			continue
		}
		for _, w := range writers {
			pub := w.self.Identity.Signing.Public().(ed25519.PublicKey)
			k, err := peer.OpenKeybox(s.Name, s.Envelope, p.kx, secure.DeviceID(pub), member, pub)
			if err == nil {
				if k.Epoch != e {
					t.Fatalf("keybox %s carries epoch %d", s.Name, k.Epoch)
				}
				ring[e] = k
				break
			}
		}
	}
	return ring
}

func epochsOf(r mapRing) []uint32 {
	return slices.Sorted(func(yield func(uint32) bool) {
		for e := range r {
			if !yield(e) {
				return
			}
		}
	})
}

func current(t *testing.T, k *Keeper) peer.WorkspaceKey {
	t.Helper()
	c, ok := k.Keys.Current()
	if !ok {
		t.Fatal("no current key")
	}
	return c
}

// rotateByHubEpoch moves the primary's hub key epoch on (its weekly relay
// rotation), the schedule its workspace key follows.
func (kf *keyFixture) rotateByHubEpoch(t *testing.T) {
	t.Helper()
	kf.primM.mu.Lock()
	kf.primM.epoch++
	kf.primM.mu.Unlock()
}

func TestAOHKeyboxForPhonePairedAfterLink(t *testing.T) {
	kf := newKeyFixture(t)
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	if got := current(t, kf.primK).Epoch; got != kf.linkedAtLink.Epoch {
		t.Fatalf("the first hub epoch rotated the key: epoch %d", got)
	}
	// A second epoch, so the phone needs a keybox for each.
	kf.rotateByHubEpoch(t)
	kf.tickPrim(t)
	if got := current(t, kf.primK).Epoch; got != kf.linkedAtLink.Epoch+1 {
		t.Fatalf("epoch %d after the hub epoch moved", got)
	}
	p := newPhone(t, kf.f, "phone-late")
	if _, err := p.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("an unpaired phone reads the zone: %v", err)
	}
	kf.primM.pair(p.phone)
	kf.tickPrim(t)
	ring := phoneRing(t, p, kf.zone, kf.prim)
	if got, want := epochsOf(ring), []uint32{1, 2}; !slices.Equal(got, want) {
		t.Fatalf("the late phone holds epochs %v, want %v", got, want)
	}
	if ring[2].Secret != current(t, kf.primK).Secret {
		t.Fatal("the late phone's key is not the primary's")
	}
}

func TestAOHRotationReachesEveryMember(t *testing.T) {
	kf := newKeyFixture(t, "phone-p")
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	kf.rotateByHubEpoch(t)
	kf.tickPrim(t)
	kf.tickAOH(t)
	want := current(t, kf.primK)
	if want.Epoch != 2 {
		t.Fatalf("epoch %d", want.Epoch)
	}
	if got := current(t, kf.aohK); got.Epoch != 2 || got.Secret != want.Secret {
		t.Fatal("the AOH did not get the new epoch")
	}
	if r := phoneRing(t, kf.primPhones[0], kf.zone, kf.prim); r[2].Secret != want.Secret {
		t.Fatalf("the primary's phone holds %v", epochsOf(r))
	}
	if r := phoneRing(t, pA, kf.zone, kf.aoh); r[2].Secret != want.Secret || r[1].Secret != kf.linkedAtLink.Secret {
		t.Fatalf("the AOH's phone holds %v", epochsOf(r))
	}
}

func TestAOHRotationWhileAOHAsleep(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	kf.rotateByHubEpoch(t)
	kf.tickPrim(t) // the AOH sleeps
	cur := current(t, kf.primK)
	kf.save(t, kf.prim, "probe", cur)
	sealed := findRecord(t, kf.prim.view, kf.zone, "probe")
	ring := phoneRing(t, pA, kf.zone, kf.aoh)
	if _, err := peer.Open(ring, "probe", sealed); !errors.Is(err, peer.ErrUnknownEpoch) {
		t.Fatalf("the AOH's phone opened a record of an epoch it was never sent: %v", err)
	}
	kf.tickAOH(t) // it wakes
	ring = phoneRing(t, pA, kf.zone, kf.aoh)
	if _, err := peer.Open(ring, "probe", sealed); err != nil {
		t.Fatalf("after the AOH woke its phone still cannot open the record: %v", err)
	}
}

func findRecord(t *testing.T, v *memfake.Fake, zone, name string) []byte {
	t.Helper()
	for _, s := range readAll(t, v, zone) {
		if s.Name == name {
			return s.Envelope
		}
	}
	t.Fatalf("no record %s", name)
	return nil
}

func TestAOHRemovedPhoneGetsNoNewEpoch(t *testing.T) {
	kf := newKeyFixture(t, "phone-p", "phone-q")
	kf.primM.epoch = 1
	kf.tickPrim(t)
	p, q := kf.primPhones[0], kf.primPhones[1]
	kf.primM.unlink(p.phone.DeviceID)
	kf.tickPrim(t) // reader out, rotate/ written, then rotated for it
	kf.tickPrim(t)
	cur := current(t, kf.primK)
	if cur.Epoch != 2 {
		t.Fatalf("no rotation on the phone's removal: epoch %d", cur.Epoch)
	}
	if _, err := p.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the removed phone still reads the zone: %v", err)
	}
	for _, n := range kf.names(t, peer.KeyboxPrefix) {
		if strings.HasPrefix(n, peer.KeyboxPrefix+p.phone.DeviceID+"/") {
			t.Fatalf("the removed phone keeps keybox %s", n)
		}
	}
	if got := kf.names(t, peer.RotatePrefix); len(got) != 0 {
		t.Fatalf("rotation requests left: %v", got)
	}
	if r := phoneRing(t, q, kf.zone, kf.prim); r[2].Secret != cur.Secret {
		t.Fatal("the remaining phone did not get the new epoch")
	}
	// A restart does not rotate again for the same request.
	kf.restart(t)
	kf.tickPrim(t)
	if got := current(t, kf.primK).Epoch; got != 2 {
		t.Fatalf("a restart rotated again: epoch %d", got)
	}
}

func TestAOHUnlinkedPhoneLosesReadAtOnce(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.tickAOH(t)
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); err != nil {
		t.Fatalf("the paired phone cannot read: %v", err)
	}
	kf.aohM.unlink(pA.phone.DeviceID)
	kf.tickAOH(t) // the primary has not ticked: no rotation yet
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the unlinked phone still reads the zone before any rotation: %v", err)
	}
	if got := kf.names(t, peer.RotatePrefix); !slices.Equal(got, []string{peer.RotateName(pA.phone.DeviceID)}) {
		t.Fatalf("rotation requests %v", got)
	}
	if got := current(t, kf.primK).Epoch; got != 1 {
		t.Fatalf("epoch %d before the primary ticked", got)
	}
	kf.tickPrim(t)
	if got := current(t, kf.primK).Epoch; got != 2 {
		t.Fatalf("the primary did not rotate on the AOH's request: epoch %d", got)
	}
	if got := kf.names(t, peer.RotatePrefix); len(got) != 0 {
		t.Fatalf("the primary left the request: %v", got)
	}
}

func TestAOHKeyboxRewriteAfterCrash(t *testing.T) {
	kf := newKeyFixture(t, "phone-p")
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	// The crash: the new epoch reached the key file, no keybox went out.
	made, rotated, err := kf.primK.Keys.RotateFor(t.Context(), []string{"rotate/crash@1"})
	if err != nil || !rotated {
		t.Fatalf("rotate: %v %v", rotated, err)
	}
	kf.restart(t)
	kf.tickPrim(t)
	kf.tickAOH(t)
	if got := current(t, kf.aohK); got.Epoch != made.Epoch || got.Secret != made.Secret {
		t.Fatal("the restart did not re-write the AOH's keybox")
	}
	if r := phoneRing(t, kf.primPhones[0], kf.zone, kf.prim); r[made.Epoch].Secret != made.Secret {
		t.Fatal("the restart did not re-write the phone's keybox")
	}
	// The relay lost a keybox: the next start writes it again.
	name := peer.KeyboxName(kf.primPhones[0].phone.DeviceID, 1)
	if _, err := kf.prim.relay.Delete(t.Context(), kf.zone, []transport.DeleteItem{{Name: name}}); err != nil {
		t.Fatal(err)
	}
	kf.restart(t)
	kf.tickPrim(t)
	if r := phoneRing(t, kf.primPhones[0], kf.zone, kf.prim); r[1].Secret != kf.linkedAtLink.Secret {
		t.Fatal("a lost keybox was not written again at start")
	}
}

func TestAOHPhonePairedToAOHWhileMacAsleepReads(t *testing.T) {
	kf := newKeyFixture(t)
	kf.primM.off = true // the Mac sleeps: its keeper never runs
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.tickAOH(t)
	ring := phoneRing(t, pA, kf.zone, kf.aoh)
	if ring[1].Secret != kf.linkedAtLink.Secret {
		t.Fatalf("the phone paired to the AOH holds %v", epochsOf(ring))
	}
	kf.save(t, kf.aoh, "probe", kf.linkedAtLink)
	if _, err := peer.Open(ring, "probe", findRecord(t, pA.view, kf.zone, "probe")); err != nil {
		t.Fatalf("the phone cannot open the zone's records: %v", err)
	}
}

func TestAOHReaderAddRetriedAfterRelayDown(t *testing.T) {
	kf := newKeyFixture(t)
	p := newPhone(t, kf.f, "phone-late")
	kf.primM.pair(p.phone)
	kf.primR.addErr = errors.New("relay down")
	if err := kf.primK.Tick(t.Context(), kf.primR); err == nil {
		t.Fatal("a failed reader add reported nothing")
	}
	if _, err := p.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("read before the add went through: %v", err)
	}
	if got := kf.names(t, peer.KeyboxName(p.phone.DeviceID, 1)); len(got) != 0 {
		t.Fatal("a keybox went out before the reader add")
	}
	kf.tickPrim(t)
	if r := phoneRing(t, p, kf.zone, kf.prim); r[1].Secret != kf.linkedAtLink.Secret {
		t.Fatal("the retried add gave the phone no key")
	}
}

func TestAOHReaderRemoveRetriedAfterRelayDown(t *testing.T) {
	kf := newKeyFixture(t, "phone-p")
	kf.tickPrim(t)
	p := kf.primPhones[0]
	kf.primM.unlink(p.phone.DeviceID)
	kf.primR.removeErr = errors.New("relay down")
	if err := kf.primK.Tick(t.Context(), kf.primR); err == nil {
		t.Fatal("a failed reader remove reported nothing")
	}
	file, err := loadReaders(kf.prim.dir)
	if err != nil || !file[p.phone.DeviceID][p.phone.RelayID] {
		t.Fatalf("the phone left the readers file before its removal: %v", err)
	}
	if got := kf.names(t, peer.RotatePrefix); len(got) != 0 {
		t.Fatalf("a rotation was asked while the phone still reads: %v", got)
	}
	kf.restart(t) // the to-do list survives a restart
	kf.tickPrim(t)
	if _, err := p.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the retried remove left the phone a reader: %v", err)
	}
	if file, _ := loadReaders(kf.prim.dir); file[p.phone.DeviceID] != nil {
		t.Fatal("the phone stays in the readers file")
	}
}

func TestAOHEpochKeptWhileReferenced(t *testing.T) {
	kf := newKeyFixture(t)
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	kf.save(t, kf.aoh, peer.AppliedPrefix+"aoh", kf.linkedAtLink) // a long-lived record on epoch 1
	kf.rotateByHubEpoch(t)
	kf.tickPrim(t)
	kf.tickAOH(t)
	kf.clock = time.Now().Add(EpochRetention + time.Hour)
	kf.tickPrim(t)
	kf.tickAOH(t)
	for _, k := range []*Keeper{kf.primK, kf.aohK} {
		if _, ok := k.Keys.Key(1); !ok {
			t.Fatal("epoch 1 left a ring while a long-lived record names it")
		}
	}
	kf.save(t, kf.aoh, peer.AppliedPrefix+"aoh", current(t, kf.aohK)) // its writer re-encrypted it
	kf.tickPrim(t)
	kf.tickAOH(t)
	for _, k := range []*Keeper{kf.primK, kf.aohK} {
		if _, ok := k.Keys.Key(1); ok {
			t.Fatal("epoch 1 stayed past retention with nothing naming it")
		}
	}
	kf.tickPrim(t) // the primary deletes the AOH's keybox of the dropped epoch
	if got := kf.names(t, peer.KeyboxName(kf.aohK.State.AOH.HubID, 1)); len(got) != 0 {
		t.Fatalf("keybox of a dropped epoch left: %v", got)
	}
}

func TestAOHPurgeRotationShredsRelayCopies(t *testing.T) {
	kf := newKeyFixture(t)
	kf.tickPrim(t)
	kf.tickAOH(t)
	jr := peer.JournalName("base", "aoh", 1, "0123456789abcdef0123456789abcdef")
	kf.save(t, kf.aoh, jr, kf.linkedAtLink) // a copy the delete never reached
	kf.save(t, kf.aoh, peer.PurgePrefix+"0123456789abcdef0123456789abcdef/aoh", kf.linkedAtLink)
	kf.tickPrim(t)
	kf.tickAOH(t)
	if got := current(t, kf.aohK).Epoch; got != 2 {
		t.Fatalf("no rotation for the purge: epoch %d", got)
	}
	kf.clock = time.Now().Add(EpochRetention + time.Hour)
	kf.tickPrim(t)
	kf.tickAOH(t)
	sealed := findRecord(t, kf.prim.view, kf.zone, jr)
	for _, k := range []*Keeper{kf.primK, kf.aohK} {
		if _, err := peer.Open(k.Keys, jr, sealed); !errors.Is(err, peer.ErrUnknownEpoch) {
			t.Fatalf("the purged copy still opens: %v", err)
		}
	}
}

func TestAOHPurgeRotatesOnce(t *testing.T) {
	kf := newKeyFixture(t)
	kf.save(t, kf.aoh, peer.PurgePrefix+"0123456789abcdef0123456789abcdef/aoh", kf.linkedAtLink)
	kf.tickPrim(t)
	kf.tickPrim(t)
	kf.restart(t)
	kf.tickPrim(t)
	if got := current(t, kf.primK).Epoch; got != 2 {
		t.Fatalf("epoch %d: want one rotation for one purge", got)
	}
	kf.save(t, kf.prim, peer.PurgePrefix+"fedcba9876543210fedcba9876543210/prim", current(t, kf.primK))
	kf.tickPrim(t)
	if got := current(t, kf.primK).Epoch; got != 3 {
		t.Fatalf("epoch %d: a second purge did not rotate", got)
	}
	// The purge records leave the zone: rotated_for forgets them.
	for _, n := range kf.names(t, peer.PurgePrefix) {
		if _, err := kf.prim.relay.Delete(t.Context(), kf.zone, []transport.DeleteItem{{Name: n}}); err != nil {
			t.Fatal(err)
		}
	}
	kf.tickPrim(t)
	if got := kf.primK.Keys.RotatedFor(); slices.ContainsFunc(got, func(n string) bool { return strings.HasPrefix(n, peer.PurgePrefix) }) {
		t.Fatalf("rotated_for keeps purges gone from the zone: %v", got)
	}
}

func TestAOHKeeperIdleWhileHubOff(t *testing.T) {
	kf := newKeyFixture(t)
	kf.primM.off = true
	kf.save(t, kf.aoh, peer.PurgePrefix+"0123456789abcdef0123456789abcdef/aoh", kf.linkedAtLink)
	kf.tickPrim(t)
	if got := current(t, kf.primK).Epoch; got != 1 {
		t.Fatalf("the keeper rotated with its hub off: epoch %d", got)
	}
}

// TestAOHLateKeyboxBelowCurrentIsTaken: two rotations while the AOH slept,
// and the relay lost the first one's keybox. The AOH takes the newer epoch
// first; once the primary writes the lost box again it takes that epoch
// too, below its current one (records sealed under it still open).
func TestAOHLateKeyboxBelowCurrentIsTaken(t *testing.T) {
	kf := newKeyFixture(t)
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	kf.rotateByHubEpoch(t)
	kf.tickPrim(t)
	mid := current(t, kf.primK)
	kf.rotateByHubEpoch(t)
	kf.tickPrim(t)
	top := current(t, kf.primK)
	lost := peer.KeyboxName(kf.aohK.State.AOH.HubID, mid.Epoch)
	if _, err := kf.prim.relay.Delete(t.Context(), kf.zone, []transport.DeleteItem{{Name: lost}}); err != nil {
		t.Fatal(err)
	}
	kf.tickAOH(t)
	if got := current(t, kf.aohK); got.Epoch != top.Epoch {
		t.Fatalf("the AOH is on epoch %d, want %d", got.Epoch, top.Epoch)
	}
	if _, ok := kf.aohK.Keys.Key(mid.Epoch); ok {
		t.Fatal("the AOH holds an epoch whose keybox the relay lost")
	}
	kf.tickPrim(t) // writes the lost keybox again
	kf.tickAOH(t)
	got, ok := kf.aohK.Keys.Key(mid.Epoch)
	if !ok || got.Secret != mid.Secret {
		t.Fatal("the late keybox below current was not taken")
	}
	if c := current(t, kf.aohK); c.Epoch != top.Epoch {
		t.Fatalf("the late epoch became current: %d", c.Epoch)
	}
}

// TestAOHPhoneOfBothHostsKeepsReadingAfterOneUnlink: one phone paired with
// both hosts is one reader of the zone with one set of keyboxes. Unlinked
// from the primary, it loses read (the primary's grant and boxes go); the
// AOH, still its host, gives the grant back within regrantEvery and writes
// its boxes again, the new epoch's included.
func TestAOHPhoneOfBothHostsKeepsReadingAfterOneUnlink(t *testing.T) {
	kf := newKeyFixture(t, "phone-both")
	p := kf.primPhones[0]
	kf.aohM.pair(p.phone)
	kf.primM.epoch = 1
	kf.tickPrim(t)
	kf.tickAOH(t)
	kf.primM.unlink(p.phone.DeviceID)
	kf.tickPrim(t)
	kf.tickPrim(t) // rotated, boxes gone
	kf.tickAOH(t)
	if _, err := p.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the primary's unlink left the phone reading: %v", err)
	}
	kf.clock = kf.clock.Add(regrantEvery)
	kf.tickAOH(t)
	kf.tickAOH(t)
	cur := current(t, kf.aohK)
	if cur.Epoch != 2 {
		t.Fatalf("the AOH is on epoch %d", cur.Epoch)
	}
	ring := phoneRing(t, p, kf.zone, kf.aoh)
	if got := ring[cur.Epoch]; got.Secret != cur.Secret {
		t.Fatalf("the phone the AOH still holds lacks the new epoch: %v", epochsOf(ring))
	}
}

// TestAOHReaderAddLostAnswerStillRevoked: the relay made the phone a reader
// but its answer was lost. The grant was recorded before the call, so the
// unlink takes it back all the same.
func TestAOHReaderAddLostAnswerStillRevoked(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.aohR.addLost = true
	if err := kf.aohK.Tick(t.Context(), kf.aohR); err == nil {
		t.Fatal("a lost answer was not reported")
	}
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); err != nil {
		t.Fatalf("the relay's grant did not take: %v", err)
	}
	kf.aohM.unlink(pA.phone.DeviceID)
	kf.tickAOH(t)
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("a grant whose answer was lost survived the unlink: %v", err)
	}
}

// TestAOHPhoneNewRelayIDRevokesTheOld: a phone that registered with the
// relay again under a new id reads under the new one; the old id's grant
// is taken back.
func TestAOHPhoneNewRelayIDRevokesTheOld(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.tickAOH(t)
	moved := pA.phone
	moved.RelayID = "phone-a-2"
	newView := kf.f.AsPhone(moved.RelayID)
	drain(t, newView)
	kf.aohM.unlink(pA.phone.DeviceID)
	kf.aohM.pair(moved)
	kf.tickAOH(t)
	if _, err := newView.Changes(t.Context(), kf.zone, 0); err != nil {
		t.Fatalf("the new relay id cannot read: %v", err)
	}
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the old relay id still reads: %v", err)
	}
	file, err := loadReaders(kf.aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(file[moved.DeviceID])); !slices.Equal(got, []string{moved.RelayID}) {
		t.Fatalf("the readers file keeps relay ids %v", got)
	}
}

// TestAOHRotationAskedOnlyOnACompleteView: an unlinked phone loses read at
// once, but its rotation request waits for a complete view of the zone (an
// incomplete one may miss a request already there).
func TestAOHRotationAskedOnlyOnACompleteView(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.tickAOH(t)
	kf.aohM.unlink(pA.phone.DeviceID)
	kf.aohR.partial = true
	kf.tickAOH(t)
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the unlinked phone still reads on an incomplete view: %v", err)
	}
	if got := kf.names(t, peer.RotatePrefix); len(got) != 0 {
		t.Fatalf("a rotation was asked on an incomplete view: %v", got)
	}
	kf.aohR.partial = false
	kf.tickAOH(t)
	if got := kf.names(t, peer.RotatePrefix); !slices.Equal(got, []string{peer.RotateName(pA.phone.DeviceID)}) {
		t.Fatalf("rotation requests %v", got)
	}
}

// notDurableRing fails the next rotation that mints with peer.ErrNotDurable
// after the new epoch is in (a dir sync that failed after the rename).
type notDurableRing struct {
	KeyRing
	fail bool
}

func (r *notDurableRing) RotateFor(ctx context.Context, names []string) (peer.WorkspaceKey, bool, error) {
	made, rotated, err := r.KeyRing.RotateFor(ctx, names)
	if err == nil && rotated && r.fail {
		r.fail = false
		return made, rotated, peer.ErrNotDurable
	}
	return made, rotated, err
}

// TestAOHNoKeyboxForAnEpochNotDurable: a rotation whose ring write is not
// confirmed durable publishes no keybox in that tick (a power loss may
// take the epoch back); the next tick writes them.
func TestAOHNoKeyboxForAnEpochNotDurable(t *testing.T) {
	kf := newKeyFixture(t, "phone-p")
	kf.primM.epoch = 1
	kf.tickPrim(t)
	ring := &notDurableRing{KeyRing: kf.primK.Keys, fail: true}
	kf.primK.Keys = ring
	kf.rotateByHubEpoch(t)
	if err := kf.primK.Tick(t.Context(), kf.primR); !errors.Is(err, peer.ErrNotDurable) {
		t.Fatalf("tick: %v", err)
	}
	made := current(t, kf.primK)
	if got := kf.names(t, "kb/"); slices.ContainsFunc(got, func(n string) bool {
		_, e, _ := peer.ParseKeyboxName(n)
		return e == made.Epoch
	}) {
		t.Fatalf("a keybox for epoch %d went out before it was durable: %v", made.Epoch, got)
	}
	kf.tickPrim(t)
	kf.tickAOH(t)
	if got := current(t, kf.aohK); got.Epoch != made.Epoch {
		t.Fatalf("the next tick did not send epoch %d: AOH on %d", made.Epoch, got.Epoch)
	}
}

// TestAOHRefusedGrantIsForgottenAndAskedLess: a linked phone the relay
// does not know gets no grant; its pending id goes from the readers file
// (the device stays: it may owe an earlier unlink's rotation), and the grant
// is asked again only every refusedRetryEvery (each try costs two synced
// rewrites of the file).
func TestAOHRefusedGrantIsForgottenAndAskedLess(t *testing.T) {
	kf := newKeyFixture(t)
	ghost := newPhone(t, kf.f, "phone-x").phone
	ghost.RelayID = "never-registered"
	kf.aohM.pair(ghost)
	kf.tickAOH(t)
	if file, _ := loadReaders(kf.aoh.dir); len(file[ghost.DeviceID]) != 0 {
		t.Fatalf("a refused grant stays in the readers file: %v", file[ghost.DeviceID])
	}
	adds := kf.aohR.adds
	kf.tickAOH(t)
	if kf.aohR.adds != adds {
		t.Fatal("a refused grant was asked again at once")
	}
	kf.clock = kf.clock.Add(refusedRetryEvery)
	kf.tickAOH(t)
	if kf.aohR.adds != adds+1 {
		t.Fatalf("a refused grant was asked %d times after the pause, want 1", kf.aohR.adds-adds)
	}
	// Refused again, then unlinked and paired anew: asked at once.
	kf.aohM.unlink(ghost.DeviceID)
	kf.tickAOH(t)
	kf.aohM.pair(ghost)
	adds = kf.aohR.adds
	kf.tickAOH(t)
	if kf.aohR.adds != adds+1 {
		t.Fatal("a re-paired phone waited out an old refusal")
	}
}

// TestAOHReadersDropDeviceKeepsANewID: the keeper forgets an unlinked
// device only when no relay id of it is left, so a grant Accept recorded
// meanwhile (a re-link) is not lost; a refused pending grant goes, a
// confirmed one stays, and so does the device.
func TestAOHReadersDropDeviceKeepsANewID(t *testing.T) {
	g := readerGrants{"dev": {"new": false}}
	g.dropDevice("dev")
	if _, ok := g["dev"]["new"]; !ok {
		t.Fatal("a pending grant recorded meanwhile was dropped")
	}
	g.revoked("dev", "new")
	g.dropDevice("dev")
	if _, ok := g["dev"]; ok {
		t.Fatal("an empty device stays")
	}
	g = readerGrants{"dev": {"a": true, "b": false}}
	g.refused("dev", "a")
	g.refused("dev", "b")
	if !g["dev"]["a"] || len(g["dev"]) != 1 {
		t.Fatalf("refused: %v", g)
	}
	// A device a revoke left with no id still owes its unlink's rotation:
	// a refused grant does not drop it.
	g = readerGrants{"dev": {}}
	g.pending("dev", "c")
	g.refused("dev", "c")
	if _, ok := g["dev"]; !ok {
		t.Fatal("refused dropped a device that still owes a rotation")
	}
}

// confirmFailRing answers ErrNotDurable from Confirm: a past ring write the
// dir sync never confirmed.
type confirmFailRing struct{ KeyRing }

func (confirmFailRing) Confirm(context.Context) error {
	return fmt.Errorf("syncing: %w", peer.ErrNotDurable)
}

// TestAOHKeeperConfirmsTheRingFirst: while the ring is not durable the
// keeper does nothing else and says so (the host then seals nothing); a
// held epoch is never added again, so only Confirm can make it durable.
func TestAOHKeeperConfirmsTheRingFirst(t *testing.T) {
	kf := newKeyFixture(t, "phone-p")
	kf.primK.Keys = confirmFailRing{kf.primK.Keys}
	kf.rotateByHubEpoch(t)
	before := kf.names(t, "kb/")
	if err := kf.primK.Tick(t.Context(), kf.primR); !errors.Is(err, peer.ErrNotDurable) {
		t.Fatalf("tick on a ring not durable: %v", err)
	}
	if got := kf.names(t, "kb/"); !slices.Equal(got, before) {
		t.Fatalf("keyboxes changed on a ring not durable: %v -> %v", before, got)
	}
	// Checked before the hub's phones: a hub off (or a failed read) does
	// not get past it.
	kf.primM.off = true
	if err := kf.primK.Tick(t.Context(), kf.primR); !errors.Is(err, peer.ErrNotDurable) {
		t.Fatalf("tick with the hub off on a ring not durable: %v", err)
	}
}
