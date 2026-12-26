package link

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// setStep puts aoh.json at step, as a crash right after recording it leaves
// the file.
func setStep(t *testing.T, dir, s string) {
	t.Helper()
	st, ok, err := Load(dir)
	if err != nil || !ok || st.Unlinking == nil {
		t.Fatalf("aoh.json: ok %v, %v", ok, err)
	}
	st.Unlinking.Step = s
	if err := save(dir, st); err != nil {
		t.Fatal(err)
	}
}

// removalRec is the removal record in the zone (ok false: none).
func removalRec(t *testing.T, kf *keyFixture) (transport.Stored, bool) {
	t.Helper()
	recs, err := tryReadAll(t.Context(), kf.prim.view, kf.zone)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Name == RemovalName(kf.primK.State.AOH.HubID) {
			return r, true
		}
	}
	return transport.Stored{}, false
}

// TestAOHUnlinkRemovalWaitsForLease: a primary that restarts at the removal
// step without the lease (it lapsed while it was down, the AOH may hold it
// again) goes back to the hand-back: no removal is written, no AOH demoted,
// until the lease is the primary's again.
func TestAOHUnlinkRemovalWaitsForLease(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	setStep(t, kf.prim.dir, StepRemoved)

	if u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view}) {
		t.Fatal("dropped without the lease")
	}
	if _, ok := removalRec(t, kf); ok {
		t.Fatal("a removal was written without the lease")
	}
	if got := step(t, kf.prim.dir); got != StepHandback {
		t.Fatalf("step %q, want handback", got)
	}
	if got := u.prim.Progress(); got.Step != StepHandback {
		t.Fatalf("progress %+v", got)
	}
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	if _, ok := removalRec(t, kf); !ok || step(t, kf.prim.dir) != StepRotate {
		t.Fatalf("with the lease: record %v, step %q", ok, step(t, kf.prim.dir))
	}
}

// TestAOHUnlinkRemovalRetryKeepsFirstRecord: a crash after the removal was
// saved but before the step moved on, and a rotation meanwhile, never
// reseals the record under the new epoch (which the AOH does not get):
// the retry keeps the first record and its time, and the AOH still reads
// it and wipes. A record in its place that is not the primary's is
// overwritten.
func TestAOHUnlinkRemovalRetryKeepsFirstRecord(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	first, ok := removalRec(t, kf)
	if !ok {
		t.Fatal("no removal record")
	}
	st, _, _ := Load(kf.prim.dir)
	at := st.Unlinking.RemovedAt
	kf.tickPrim(t) // rotates for the removal
	kf.clock = kf.clock.Add(5 * time.Minute)
	setStep(t, kf.prim.dir, StepRemoved)

	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	again, _ := removalRec(t, kf)
	if again.RecordSeq != first.RecordSeq {
		t.Fatal("the retry rewrote the removal record")
	}
	if exists(kf.prim.dir, StateFileName) {
		runPrimary(t, kf, u)
	}
	if es, err := LoadRemoved(kf.prim.dir); err != nil || len(es) != 1 || !es[0].RemovedAt.Equal(at) {
		t.Fatalf("removed entries %+v, %v; want the first record's time %v", es, err, at)
	}
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatalf("the AOH did not read the removal: step %q", step(t, kf.aoh.dir))
	}
}

// TestAOHUnlinkRemovalOverwritesForeignRecord: a removal record the primary
// cannot verify (the AOH wrote one under its own key) is replaced by the
// primary's, which the AOH then reads.
func TestAOHUnlinkRemovalOverwritesForeignRecord(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	saveForgedRemoval(t, kf)
	foreign, _ := removalRec(t, kf)
	request(t, kf.prim.dir, false)
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	if got, _ := removalRec(t, kf); got.RecordSeq == foreign.RecordSeq {
		t.Fatal("the foreign removal record stayed")
	}
	runPrimary(t, kf, u)
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatalf("the AOH did not read the primary's removal: step %q", step(t, kf.aoh.dir))
	}
}

// TestAOHUnlinkRemovalBeatsAHostileAOH: an AOH that rewrites a forged
// removal record before every save of the primary cannot keep the
// primary's own record off the relay: it is demoted to a reader first, so
// its rewrite is refused and the primary's overwrite lands.
func TestAOHUnlinkRemovalBeatsAHostileAOH(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	saveForgedRemoval(t, kf)
	request(t, kf.prim.dir, false)
	st, _, _ := Load(kf.aoh.dir)
	forged := st
	forged.PrimaryRelayAuthKey = kf.aoh.self.Identity.RelayAuth.Public().(ed25519.PublicKey)
	hostile := &forgeBeforeSave{Fake: kf.prim.view, forge: func() {
		rec, err := SealRemoval(current(t, kf.aohK), forged, kf.clock, keySigner(kf.aoh.self.Identity.RelayAuth))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = kf.aoh.view.Save(t.Context(), []transport.SaveItem{{Record: rec}}) // refused once demoted
	}}
	u.tickPrim(t, kf, UnlinkFacts{T: hostile, Held: true})
	got, _ := removalRec(t, kf)
	if _, err := OpenRemoval(kf.primK.Keys, kf.primK.State, got.Envelope); err != nil {
		t.Fatalf("the primary's removal record is not on the relay: %v", err)
	}
}

// forgeBeforeSave runs forge before each Save of the primary's view.
type forgeBeforeSave struct {
	*memfake.Fake
	forge func()
}

func (f *forgeBeforeSave) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	f.forge()
	return f.Fake.Save(ctx, items)
}

// TestAOHForgedRemovalDoesNotMovePrimary: a removal record the AOH wrote
// itself (it is a host member, it can) neither makes the primary rotate
// nor stops the AOH's keyboxes; only the primary's own record does.
func TestAOHForgedRemovalDoesNotMovePrimary(t *testing.T) {
	kf := newKeyFixture(t)
	saveForgedRemoval(t, kf)
	before := current(t, kf.primK).Epoch
	kf.tickPrim(t)
	if after := current(t, kf.primK).Epoch; after != before {
		t.Fatalf("a forged removal rotated the key: epoch %d → %d", before, after)
	}
	if _, _, ok := kf.primK.removal(); ok {
		t.Fatal("the primary kept a forged removal")
	}
	if slices.Contains(kf.primK.Keys.RotatedFor(), RemovalName(kf.primK.State.AOH.HubID)) {
		t.Fatal("a forged removal counts as rotated for")
	}
}

// saveForgedRemoval writes a removal record the AOH sealed and signed with
// its own relay key.
func saveForgedRemoval(t *testing.T, kf *keyFixture) {
	t.Helper()
	st, _, _ := Load(kf.aoh.dir)
	forged := st
	forged.PrimaryRelayAuthKey = kf.aoh.self.Identity.RelayAuth.Public().(ed25519.PublicKey)
	rec, err := SealRemoval(current(t, kf.aohK), forged, kf.clock, keySigner(kf.aoh.self.Identity.RelayAuth))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kf.aoh.view.Save(t.Context(), []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
}

// TestAOHUnlinkFenced: the primary is fenced from the moment its removal
// is written, not before (the hand-back still ships); the AOH from the
// start of its wipe.
func TestAOHUnlinkFenced(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	if u.prim.Fenced() || u.aoh.Fenced() {
		t.Fatal("fenced with no removal")
	}
	request(t, kf.prim.dir, false)
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view})
	if u.prim.Fenced() {
		t.Fatal("fenced during the hand-back")
	}
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	if step(t, kf.prim.dir) != StepRotate || !u.prim.Fenced() {
		t.Fatalf("step %q: not fenced after the removal", step(t, kf.prim.dir))
	}
	kf.tickPrim(t)
	kf.tickAOH(t)
	u.hubOffDone = false
	u.tickAOH(t, kf)
	if step(t, kf.aoh.dir) != StepHubOff || !u.aoh.Fenced() {
		t.Fatalf("AOH step %q: not fenced in its wipe", step(t, kf.aoh.dir))
	}
}

// TestAOHRelinkAfterCrashMidDropErasesOldRing: a crash after aoh.json went
// but before the key ring did (no sweep ran since) leaves the old ring; a
// new link never takes it over — none of its epochs is in the new ring.
func TestAOHRelinkAfterCrashMidDropErasesOldRing(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	kf.tickPrim(t)
	old := map[[32]byte]bool{}
	for _, e := range kf.primK.Keys.Epochs() {
		if k, ok := kf.primK.Keys.Key(e.Epoch); ok {
			old[k.Secret] = true
		}
	}
	if len(old) == 0 {
		t.Fatal("no epochs in the old ring")
	}
	// The crash point: the entry and the drop done, aoh.json gone, keys
	// left.
	st, _, _ := Load(kf.prim.dir)
	if err := addRemoved(kf.prim.dir, RemovedEntry{WorkspaceLinkID: st.WorkspaceLinkID, Role: RolePrimary, AOH: st.AOH.HubID, RemovedAt: kf.clock, ZonePending: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(kf.prim.dir, StateFileName)); err != nil {
		t.Fatal(err)
	}
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatal("AOH not dropped")
	}

	r := linkOnce(t, kf.aoh, kf.prim, yes())
	assertLinked(t, kf.aoh, kf.prim, r)
	ks, err := peer.OpenKeyStore(kf.prim.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ks.Epochs() {
		if k, _ := ks.Key(e.Epoch); old[k.Secret] {
			t.Fatalf("the new link holds epoch %d of the removed link's ring", e.Epoch)
		}
	}
	es, err := LoadRemoved(kf.prim.dir)
	if err != nil || len(es) != 1 || !es[0].Erased {
		t.Fatalf("the old entry %+v, %v: not marked erased", es, err)
	}
}

// TestAOHUnfinishedRelinkKeepsOldRemoval: while a new link of this AOH is
// still being made (it may yet be dropped) the old removal stays shown.
func TestAOHUnfinishedRelinkKeepsOldRemoval(t *testing.T) {
	kf := newKeyFixture(t)
	old := RemovedEntry{WorkspaceLinkID: "old-link", Role: RoleAOH, RemovedAt: kf.clock, Erased: true}
	if err := saveRemoved(kf.aoh.dir, []RemovedEntry{old}); err != nil {
		t.Fatal(err)
	}
	st, _, _ := Load(kf.aoh.dir)
	st.Linking = "joined"
	if err := save(kf.aoh.dir, st); err != nil {
		t.Fatal(err)
	}
	if err := SweepRemoved(t.Context(), kf.aoh.dir, nil, kf.clock); err != nil {
		t.Fatalf("SweepRemoved: %v", err)
	}
	if es, err := LoadRemoved(kf.aoh.dir); err != nil || len(es) != 1 {
		t.Fatalf("the old removal went while the new link is unfinished: %+v, %v", es, err)
	}
}

// TestAOHRelinkOfAOHAfterCrashMidDropErasesOldFiles: the AOH's own drop
// crashed after aoh.json went; its readers and progress files of the old
// link are not carried into the next link.
func TestAOHRelinkOfAOHAfterCrashMidDropErasesOldFiles(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	runPrimary(t, kf, u)
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatal("AOH not dropped")
	}
	// The crash point on the AOH: aoh.json gone, the entry not erased,
	// the readers and progress files left.
	if err := saveRemoved(kf.aoh.dir, []RemovedEntry{{WorkspaceLinkID: "old-link", Role: RoleAOH, RemovedAt: kf.clock}}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{ReadersFileName, ProgressFileName} {
		if err := os.WriteFile(filepath.Join(kf.aoh.dir, n), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := linkOnce(t, kf.aoh, kf.prim, yes())
	assertLinked(t, kf.aoh, kf.prim, r)
	for _, n := range []string{ReadersFileName, ProgressFileName} {
		if exists(kf.aoh.dir, n) {
			t.Fatalf("%s of the removed link was carried into the new one", n)
		}
	}
}

// TestAOHSelfUnlinkTakesPhonesOutAsReaders: the owner unlinks on the AOH
// itself. Its hub goes off first (no phone linked: the keeper then grants
// and revokes nothing), and the phones it made readers of the zone are
// taken out before the wipe, so none keeps reading the primary's link.
func TestAOHSelfUnlinkTakesPhonesOutAsReaders(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(pA.phone)
	kf.tickAOH(t)
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); err != nil {
		t.Fatalf("the paired phone cannot read: %v", err)
	}
	u := newUnlinkers(t, kf)
	u.aoh.HubOff = func() (bool, error) {
		u.hubOffCalls++
		kf.aohM.mu.Lock()
		kf.aohM.off, kf.aohM.phones = true, nil
		kf.aohM.mu.Unlock()
		return true, nil
	}
	request(t, kf.aoh.dir, false)
	kf.tickAOH(t) // the keeper's tick before the hook, as the runner's
	if !u.tickAOH(t, kf) {
		t.Fatalf("the AOH's unlink did not finish: step %q", step(t, kf.aoh.dir))
	}
	if _, err := pA.view.Changes(t.Context(), kf.zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the AOH's phone still reads the zone after the AOH left: %v", err)
	}
}

// TestAOHSelfUnlinkOfflineDoesNotWaitForReaders: the owner's wipe of an AOH
// whose relay does not answer a reader removal retries it on every tick,
// trying every phone each time, for ReaderRevokeGrace from the request,
// then runs to the end: it never waits on the relay for good.
func TestAOHSelfUnlinkOfflineDoesNotWaitForReaders(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	pB := newPhone(t, kf.f, "phone-b")
	kf.aohM.pair(pA.phone)
	kf.aohM.pair(pB.phone)
	kf.tickAOH(t)
	u := newUnlinkers(t, kf)
	request(t, kf.aoh.dir, false)
	down := &readersDown{Fake: kf.aoh.view, up: pB.phone.RelayID}
	tick := func() bool {
		t.Helper()
		done, err := u.aoh.Tick(t.Context(), UnlinkFacts{T: down, DropHost: func() error { u.aohDropd++; return nil }})
		if err != nil && !errors.Is(err, errWaitRelay) {
			t.Fatalf("AOH unlink tick: %v", err)
		}
		return done
	}
	for range 3 {
		if tick() {
			t.Fatal("the wipe went past the readers on a relay blip")
		}
	}
	if got := step(t, kf.aoh.dir); got != StepHubOff {
		t.Fatalf("step %q during the grace, want %q", got, StepHubOff)
	}
	if down.calls < 4 {
		t.Fatalf("%d reader removals over 3 ticks: one failure skipped the rest", down.calls)
	}
	// The phone the relay removed left the file; the failed one stays.
	file, err := loadReaders(kf.aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	if file[pB.phone.DeviceID][pB.phone.RelayID] || !file[pA.phone.DeviceID][pA.phone.RelayID] {
		t.Fatalf("readers file after a partial revoke: %v", file)
	}
	kf.clock = kf.clock.Add(ReaderRevokeGrace + time.Minute)
	var done bool
	for range 5 {
		if done = tick(); done {
			break
		}
	}
	if !done {
		t.Fatalf("the offline wipe waits on the relay past the grace: step %q", step(t, kf.aoh.dir))
	}
}

// readersDown is a relay that does not answer a reader removal.
type readersDown struct {
	*memfake.Fake
	calls int
	up    string // the one reader the relay does remove ("": none)
}

func (r *readersDown) RemovePeerReader(ctx context.Context, zone, reader string) error {
	r.calls++
	if r.up != "" && reader == r.up {
		return r.Fake.RemovePeerReader(ctx, zone, reader)
	}
	return transport.ErrUnavailable
}

// TestAOHRelinkedHostDropsItsOldRemoval: an AOH removed once and linked
// again keeps no "removed" entry of the old link: the sweep drops it (with
// no relay too), and a primary's pending zone entry stays for its delete.
func TestAOHRelinkedHostDropsItsOldRemoval(t *testing.T) {
	kf := newKeyFixture(t)
	old := RemovedEntry{WorkspaceLinkID: "old-link", Role: RoleAOH, RemovedAt: kf.clock, Erased: true}
	pending := RemovedEntry{WorkspaceLinkID: "older-link", Role: RolePrimary, RemovedAt: kf.clock, ZonePending: true}
	if err := saveRemoved(kf.aoh.dir, []RemovedEntry{old, pending}); err != nil {
		t.Fatal(err)
	}
	if err := SweepRemoved(t.Context(), kf.aoh.dir, nil, kf.clock); err != nil {
		t.Fatalf("SweepRemoved: %v", err)
	}
	es, err := LoadRemoved(kf.aoh.dir)
	if err != nil || len(es) != 1 || es[0].WorkspaceLinkID != "older-link" {
		t.Fatalf("entries after the sweep: %+v, %v", es, err)
	}
}

// TestAOHRemovedRewriteKeepsGoneForGood: the owner's gone-for-good mark on
// a removed row (--link) survives the drop rewriting that row on a retry.
func TestAOHRemovedRewriteKeepsGoneForGood(t *testing.T) {
	dir := t.TempDir()
	e := RemovedEntry{WorkspaceLinkID: "link-0", Role: RolePrimary, AOH: "aoh-0", ZonePending: true, RemovedAt: time.Unix(1, 0).UTC()}
	if err := addRemoved(dir, e); err != nil {
		t.Fatal(err)
	}
	if ok, err := MarkGoneForGood(t.Context(), dir, "link-0"); err != nil || !ok {
		t.Fatalf("mark: %v %v", ok, err)
	}
	if err := addRemoved(dir, e); err != nil {
		t.Fatal(err)
	}
	es, err := LoadRemoved(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || !es[0].GoneForGood {
		t.Fatalf("the rewrite lost the mark: %+v", es)
	}
}

// TestAOHRevokeReadersHangingPhoneDoesNotStarveTheRest: a reader removal
// that hangs until its deadline holds the tick's budget, but the next tick
// starts one phone further, so the other phone still reaches the relay;
// the hung one stays in the readers file.
func TestAOHRevokeReadersHangingPhoneDoesNotStarveTheRest(t *testing.T) {
	kf := newKeyFixture(t)
	pA := newPhone(t, kf.f, "phone-a")
	pB := newPhone(t, kf.f, "phone-b")
	kf.aohM.pair(pA.phone)
	kf.aohM.pair(pB.phone)
	kf.tickAOH(t)
	// The phone tried first (sorted by device) hangs.
	if pB.phone.DeviceID < pA.phone.DeviceID {
		pA, pB = pB, pA
	}
	hang := &readerHangs{Fake: kf.aoh.view, hangs: pA.phone.RelayID}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		err := kf.aohK.RevokeReaders(ctx, hang)
		cancel()
		if err == nil {
			t.Fatal("a hung removal reported nothing")
		}
	}
	file, err := loadReaders(kf.aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	if file[pB.phone.DeviceID][pB.phone.RelayID] || !file[pA.phone.DeviceID][pA.phone.RelayID] {
		t.Fatalf("readers file after a hung removal: %v", file)
	}
}

// TestAOHRevokeReadersSlowRelayGetsTheBudget: removals each slower than
// an even share of the budget still get through, as many as fit, one
// after the other; the rest wait for the next tick.
func TestAOHRevokeReadersSlowRelayGetsTheBudget(t *testing.T) {
	kf := newKeyFixture(t)
	slow := &readerSlow{Fake: kf.aoh.view, delay: map[string]time.Duration{}}
	for _, name := range []string{"phone-a", "phone-b", "phone-c"} {
		p := newPhone(t, kf.f, name)
		kf.aohM.pair(p.phone)
		slow.delay[p.phone.RelayID] = 350 * time.Millisecond
	}
	kf.tickAOH(t)
	// Budget 1 s (half the tick): an even split (333 ms) completes none;
	// one by one, two fit.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_ = kf.aohK.RevokeReaders(ctx, slow)
	file, err := loadReaders(kf.aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	left := 0
	for _, ids := range file {
		left += len(ids)
	}
	if left > 1 {
		t.Fatalf("%d of 3 readers left after one tick of a slow relay: %v", left, file)
	}
}

// readerSlow is a relay whose removal of a reader takes its delay.
type readerSlow struct {
	*memfake.Fake
	delay map[string]time.Duration
}

func (r *readerSlow) RemovePeerReader(ctx context.Context, zone, reader string) error {
	select {
	case <-time.After(r.delay[reader]):
	case <-ctx.Done():
		return ctx.Err()
	}
	return r.Fake.RemovePeerReader(ctx, zone, reader)
}

// TestAOHRevokeReadersLeavesTheTickForTheNextStep: one phone that hangs
// uses at most half of the tick, so the step after the readers (the
// grants, once the grace is over) does not start on a spent context.
func TestAOHRevokeReadersLeavesTheTickForTheNextStep(t *testing.T) {
	kf := newKeyFixture(t)
	p := newPhone(t, kf.f, "phone-a")
	kf.aohM.pair(p.phone)
	kf.tickAOH(t)
	hang := &readerHangs{Fake: kf.aoh.view, hangs: p.phone.RelayID}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if err := kf.aohK.RevokeReaders(ctx, hang); err == nil {
		t.Fatal("a hung removal reported nothing")
	}
	if ctx.Err() != nil {
		t.Fatal("the hung removal spent the whole tick")
	}
}

// readerHangs is a relay whose removal of one reader hangs until its
// context ends.
type readerHangs struct {
	*memfake.Fake
	hangs string
}

func (r *readerHangs) RemovePeerReader(ctx context.Context, zone, reader string) error {
	if reader == r.hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil { // as a real request on a spent context
		return err
	}
	return r.Fake.RemovePeerReader(ctx, zone, reader)
}
