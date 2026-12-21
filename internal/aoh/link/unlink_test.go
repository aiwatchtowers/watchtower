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
)

// unlinkers is a primary and an AOH Unlinker over a key fixture, with
// counters of the side steps.
type unlinkers struct {
	prim, aoh             *Unlinker
	primLeft, aohLeft     int
	hubOffCalls, revoked  int
	hubOffDone            bool
	leaveErr              error
	primDropped, aohDropd int
}

func newUnlinkers(t *testing.T, kf *keyFixture) *unlinkers {
	t.Helper()
	u := &unlinkers{hubOffDone: true}
	now := func() time.Time { return kf.clock }
	u.prim = &Unlinker{
		HubDir: kf.prim.dir, Keeper: kf.primK, Signer: keySigner(kf.prim.self.Identity.RelayAuth),
		Leave: func(context.Context) error {
			if u.leaveErr != nil {
				return u.leaveErr
			}
			u.primLeft++
			return nil
		},
		Name: func() string { return "Pi in the hall" }, Now: now, Logf: t.Logf,
	}
	u.aoh = &Unlinker{
		HubDir: kf.aoh.dir, Keeper: kf.aohK,
		HubOff: func() (bool, error) { u.hubOffCalls++; return u.hubOffDone, nil },
		Revoke: func(context.Context) error { u.revoked++; return nil },
		Leave:  func(context.Context) error { u.aohLeft++; return nil },
		Now:    now, Logf: t.Logf,
	}
	return u
}

func (u *unlinkers) tickPrim(t *testing.T, kf *keyFixture, f UnlinkFacts) bool {
	t.Helper()
	if f.DropHost == nil {
		f.DropHost = func() error { u.primDropped++; return nil }
	}
	done, err := u.prim.Tick(t.Context(), f)
	if err != nil {
		t.Fatalf("primary unlink tick: %v", err)
	}
	return done
}

func (u *unlinkers) tickAOH(t *testing.T, kf *keyFixture) bool {
	t.Helper()
	done, err := u.aoh.Tick(t.Context(), UnlinkFacts{T: kf.aoh.view, DropHost: func() error { u.aohDropd++; return nil }})
	if err != nil {
		t.Fatalf("AOH unlink tick: %v", err)
	}
	return done
}

func request(t *testing.T, dir string, gone bool) State {
	t.Helper()
	st, err := RequestUnlink(t.Context(), dir, gone, time.Now())
	if err != nil {
		t.Fatalf("RequestUnlink: %v", err)
	}
	return st
}

func step(t *testing.T, dir string) string {
	t.Helper()
	st, ok, err := Load(dir)
	if err != nil || !ok {
		t.Fatalf("aoh.json: ok %v, %v", ok, err)
	}
	if st.Unlinking == nil {
		return ""
	}
	return st.Unlinking.Step
}

func exists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

// runPrimary unlinks the primary with the lease held, the keeper ticking in
// between, to the end.
func runPrimary(t *testing.T, kf *keyFixture, u *unlinkers) {
	t.Helper()
	for range 4 {
		if u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
			return
		}
		kf.tickPrim(t)
	}
	t.Fatalf("the primary did not finish its unlink: step %q", step(t, kf.prim.dir))
}

// TestAOHRemovedHostStopsAndErasesKeys: the primary's unlink writes the
// signed removal, demotes the AOH, rotates without it and drops its side;
// the AOH reads the removal, turns its hub off, revokes its sign-ins and
// erases its keys and link; the new epoch never reached the AOH.
func TestAOHRemovedHostStopsAndErasesKeys(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	before := current(t, kf.primK).Epoch

	if u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
		t.Fatal("the primary dropped before the rotation")
	}
	if got := step(t, kf.prim.dir); got != StepRotate {
		t.Fatalf("step %q, want rotate", got)
	}
	if got := kf.names(t, peer.RemovedPrefix); !slices.Equal(got, []string{RemovalName(kf.aohK.State.AOH.HubID)}) {
		t.Fatalf("removal records %v", got)
	}
	kf.tickPrim(t)
	after := current(t, kf.primK).Epoch
	if after <= before {
		t.Fatalf("no rotation for the removal: epoch %d → %d", before, after)
	}
	if slices.Contains(kf.names(t, peer.KeyboxPrefix), peer.KeyboxName(kf.aohK.State.AOH.HubID, after)) {
		t.Fatal("the removed AOH got a keybox of the new epoch")
	}
	if !u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
		t.Fatalf("the primary did not drop: step %q", step(t, kf.prim.dir))
	}
	for _, name := range []string{StateFileName, peer.KeyRingFileName, ReadersFileName} {
		if exists(kf.prim.dir, name) {
			t.Fatalf("the primary kept %s", name)
		}
	}
	es, err := LoadRemoved(kf.prim.dir)
	if err != nil || len(es) != 1 || !es[0].ZonePending || !es[0].Erased || es[0].Name != "Pi in the hall" || u.primLeft != 1 || u.primDropped != 1 {
		t.Fatalf("primary removed entries %+v, %v (left %d, dropped %d)", es, err, u.primLeft, u.primDropped)
	}

	// The AOH: its keeper reads the removal, its Unlinker wipes it.
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatalf("the AOH did not finish: step %q", step(t, kf.aoh.dir))
	}
	if u.hubOffCalls == 0 || u.revoked != 1 || u.aohLeft != 1 || u.aohDropd != 1 {
		t.Fatalf("AOH wipe steps: hub off %d, revoked %d, left %d, dropped %d", u.hubOffCalls, u.revoked, u.aohLeft, u.aohDropd)
	}
	for _, name := range []string{StateFileName, peer.KeyRingFileName, ReadersFileName} {
		if exists(kf.aoh.dir, name) {
			t.Fatalf("the AOH kept %s", name)
		}
	}
	es, err = LoadRemoved(kf.aoh.dir)
	if err != nil || len(es) != 1 || es[0].ZonePending || !es[0].Erased || es[0].RemovedAt.IsZero() {
		t.Fatalf("AOH removed entries %+v, %v", es, err)
	}
}

// TestAOHUnlinkWhileHoldingHandsBackFirst: nothing is written to the zone
// while the AOH holds the lease; the removal goes once the lease is back.
func TestAOHUnlinkWhileHoldingHandsBackFirst(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	for range 3 {
		if u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: false}) {
			t.Fatal("dropped without the lease")
		}
	}
	if got := step(t, kf.prim.dir); got != StepHandback || len(kf.names(t, peer.RemovedPrefix)) != 0 {
		t.Fatalf("step %q, removal records %v", got, kf.names(t, peer.RemovedPrefix))
	}
	if p := u.prim.Progress(); p.Step != StepHandback || p.WaitingRelay {
		t.Fatalf("progress %+v", p)
	}
	runPrimary(t, kf, u)
}

// TestAOHUnlinkDeadHostTakesByExpiry: a dead AOH never hands back; the
// unlink goes on once the runner holds the lease by its expiry (Held is
// the runner's fact, whichever way it came), not on any AOH step.
func TestAOHUnlinkDeadHostTakesByExpiry(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: false})
	runPrimary(t, kf, u) // the lease expired: the runner holds it
	if _, ok, _ := Load(kf.aoh.dir); !ok {
		t.Fatal("the dead AOH's side was touched")
	}
}

// TestAOHUnlinkWaitsForRelay: with no relay the steps that need it wait,
// say so, and write nothing; the relay back, they go on.
func TestAOHUnlinkWaitsForRelay(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	if u.tickPrim(t, kf, UnlinkFacts{T: nil, Held: true}) {
		t.Fatal("dropped with no relay")
	}
	if p := u.prim.Progress(); !p.WaitingRelay || p.Step != StepHandback {
		t.Fatalf("progress %+v", p)
	}
	kf.f.SetAvailable(false)
	_, err := u.prim.Tick(t.Context(), UnlinkFacts{T: kf.prim.view, Held: true, DropHost: func() error { return nil }})
	kf.f.SetAvailable(true)
	if err != nil {
		t.Fatalf("relay down: %v", err)
	}
	if p := u.prim.Progress(); !p.WaitingRelay || p.Step != StepRemoved {
		t.Fatalf("progress with the relay down %+v", p)
	}
	runPrimary(t, kf, u)
}

// TestAOHUnlinkWithHubStopped: with the hub off the keeper does not run,
// so the rotation is not waited for; the removal still goes out.
func TestAOHUnlinkWithHubStopped(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	kf.primM.off = true
	request(t, kf.prim.dir, false)
	if !u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
		t.Fatalf("not dropped with the hub off: step %q", step(t, kf.prim.dir))
	}
	if len(kf.names(t, peer.RemovedPrefix)) != 1 {
		t.Fatal("no removal record")
	}
}

// TestAOHUnlinkResumesAfterCrash: a drop that fails part-way (the journal
// could not be left) keeps aoh.json and its step; the next tick, after a
// restart, finishes. A crash after aoh.json went but before the key ring
// did leaves the entry unerased, and the sweep erases the rest.
func TestAOHUnlinkResumesAfterCrash(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true})
	kf.tickPrim(t)
	u.leaveErr = errors.New("disk full")
	if _, err := u.prim.Tick(t.Context(), UnlinkFacts{T: kf.prim.view, Held: true, DropHost: func() error { return nil }}); err == nil {
		t.Fatal("a failed leave reported no error")
	}
	if got := step(t, kf.prim.dir); got != StepDrop || !exists(kf.prim.dir, peer.KeyRingFileName) {
		t.Fatalf("after the failed drop: step %q", got)
	}
	u.leaveErr = nil
	kf.restart(t)
	u2 := newUnlinkers(t, kf)
	if !u2.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
		t.Fatal("the restarted unlink did not finish")
	}

	// The second crash point, on the AOH: aoh.json gone, keys left.
	st, _, _ := Load(kf.aoh.dir)
	if err := addRemoved(kf.aoh.dir, RemovedEntry{WorkspaceLinkID: st.WorkspaceLinkID, Role: RoleAOH, AOH: st.AOH.HubID, RemovedAt: kf.clock}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(kf.aoh.dir, StateFileName)); err != nil {
		t.Fatal(err)
	}
	if err := SweepRemoved(t.Context(), kf.aoh.dir, nil, kf.clock); err != nil {
		t.Fatal(err)
	}
	es, _ := LoadRemoved(kf.aoh.dir)
	if exists(kf.aoh.dir, peer.KeyRingFileName) || len(es) != 1 || !es[0].Erased {
		t.Fatalf("the sweep left keys or the entry: %+v", es)
	}
}

// TestAOHWipeResumesAfterCrash: the AOH's wipe waits on its hub's owner-off
// and resumes from aoh.json after a restart.
func TestAOHWipeResumesAfterCrash(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	runPrimary(t, kf, u)
	kf.tickAOH(t)
	u.hubOffDone = false
	if u.tickAOH(t, kf) {
		t.Fatal("dropped before the hub was off")
	}
	if got := step(t, kf.aoh.dir); got != StepHubOff {
		t.Fatalf("step %q", got)
	}
	// A restart: a fresh keeper and Unlinker, the step from aoh.json (the
	// primary has no link left to open).
	kf.aohK = kf.keeper(t, kf.aoh, kf.aohM)
	u2 := newUnlinkers(t, kf)
	if !u2.tickAOH(t, kf) || u2.revoked != 1 {
		t.Fatalf("the restarted wipe did not finish (revoked %d)", u2.revoked)
	}
}

// TestAOHForgedRemovalIgnored's runner side: a removal record the AOH
// itself wrote (a host member, not the primary) starts no wipe.
func TestAOHSelfWrittenRemovalStartsNoWipe(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	st, _, _ := Load(kf.aoh.dir)
	// The AOH signs with its own relay key, as if it were the primary.
	forged := st
	forged.PrimaryRelayAuthKey = kf.aoh.self.Identity.RelayAuth.Public().(ed25519.PublicKey)
	rec, err := SealRemoval(current(t, kf.aohK), forged, kf.clock, keySigner(kf.aoh.self.Identity.RelayAuth))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kf.aoh.view.Save(t.Context(), []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
	kf.tickAOH(t)
	for range 2 {
		if u.tickAOH(t, kf) {
			t.Fatal("a forged removal wiped the AOH")
		}
	}
	if got := step(t, kf.aoh.dir); got != "" || u.hubOffCalls != 0 {
		t.Fatalf("a forged removal started step %q", got)
	}
}

// TestAOHRemovedEntrySurvivesRestart: the removed entry is a file, read
// again after a restart; the primary's zone goes 30 days after the removal
// (or at once on gone-for-good), and only then is the entry dropped.
func TestAOHRemovedEntrySurvivesRestart(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	runPrimary(t, kf, u)
	es, err := LoadRemoved(kf.prim.dir)
	if err != nil || len(es) != 1 {
		t.Fatalf("entries %+v, %v", es, err)
	}
	if err := SweepRemoved(t.Context(), kf.prim.dir, kf.prim.view, es[0].RemovedAt.Add(ZoneRetention-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if es, _ := LoadRemoved(kf.prim.dir); len(es) != 1 {
		t.Fatal("the entry went before 30 days")
	}
	if _, err := tryReadAll(t.Context(), kf.prim.view, kf.zone); err != nil {
		t.Fatalf("the zone went before 30 days: %v", err)
	}
	if ok, err := MarkGoneForGood(t.Context(), kf.prim.dir, ""); !ok || err != nil {
		t.Fatalf("gone for good: %v %v", ok, err)
	}
	if err := SweepRemoved(t.Context(), kf.prim.dir, kf.prim.view, kf.clock); err != nil {
		t.Fatal(err)
	}
	if es, _ := LoadRemoved(kf.prim.dir); len(es) != 0 {
		t.Fatalf("the entry stayed after its zone went: %+v", es)
	}
	if _, err := tryReadAll(t.Context(), kf.prim.view, kf.zone); err == nil {
		t.Fatal("the zone is still there")
	}
	// A second sweep: nothing to do.
	if err := SweepRemoved(t.Context(), kf.prim.dir, kf.prim.view, kf.clock); err != nil {
		t.Fatal(err)
	}
}

// TestAOHUnlinkRequestRefusals: no link, an unfinished link; a second
// request keeps the step and only adds gone-for-good.
func TestAOHUnlinkRequestRefusals(t *testing.T) {
	if _, err := RequestUnlink(t.Context(), t.TempDir(), false, time.Now()); !errors.Is(err, ErrNotLinked) {
		t.Fatalf("no link: %v", err)
	}
	kf := newKeyFixture(t)
	st := request(t, kf.aoh.dir, false)
	if st.Unlinking.Step != StepHubOff {
		t.Fatalf("AOH first step %q", st.Unlinking.Step)
	}
	st = request(t, kf.prim.dir, false)
	if st.Unlinking.Step != StepHandback || st.Unlinking.GoneForGood {
		t.Fatalf("primary %+v", st.Unlinking)
	}
	st = request(t, kf.prim.dir, true)
	if st.Unlinking.Step != StepHandback || !st.Unlinking.GoneForGood {
		t.Fatalf("gone for good %+v", st.Unlinking)
	}
}

// TestAOHRelinkAfterUnlinkGetsNewLinkID: after both sides dropped, a new
// link has a new workspace link id (a new zone; the old name is never
// reused).
func TestAOHRelinkAfterUnlinkGetsNewLinkID(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	old := kf.primK.State.WorkspaceLinkID
	request(t, kf.prim.dir, false)
	runPrimary(t, kf, u)
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatal("AOH not dropped")
	}
	r := linkOnce(t, kf.aoh, kf.prim, yes())
	assertLinked(t, kf.aoh, kf.prim, r)
	if r.prState.WorkspaceLinkID == old {
		t.Fatal("the relink reused the workspace link id")
	}
	// 30 days on, the old zone goes while the new link stands, and the
	// new link's key ring stays.
	es, err := LoadRemoved(kf.prim.dir)
	if err != nil || len(es) != 1 {
		t.Fatalf("entries %+v, %v", es, err)
	}
	if err := SweepRemoved(t.Context(), kf.prim.dir, kf.prim.view, es[0].RemovedAt.Add(ZoneRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if es, _ := LoadRemoved(kf.prim.dir); len(es) != 0 {
		t.Fatalf("the old link's entry stayed: %+v", es)
	}
	if _, err := tryReadAll(t.Context(), kf.prim.view, kf.zone); err == nil {
		t.Fatal("the old zone is still there")
	}
	if !exists(kf.prim.dir, peer.KeyRingFileName) {
		t.Fatal("the sweep erased the new link's key ring")
	}
}

// TestAOHRemovedAfterZoneGoneWaitsForOwner: an AOH that was away until its
// zone was deleted (the primary's sweep after ZoneRetention) never sees the
// removal record: its keeper fails on the missing zone, its Unlinker starts
// nothing and erases nothing (the runner reports removed_suspected and
// writes nothing: host's TestAOHZoneMissingGlitchRecovers). Only the owner's
// `aoh unlink` on that host wipes it, with no relay needed.
func TestAOHRemovedAfterZoneGoneWaitsForOwner(t *testing.T) {
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	request(t, kf.prim.dir, false)
	runPrimary(t, kf, u)
	es, err := LoadRemoved(kf.prim.dir)
	if err != nil || len(es) != 1 {
		t.Fatalf("entries %+v, %v", es, err)
	}
	if err := SweepRemoved(t.Context(), kf.prim.dir, kf.prim.view, es[0].RemovedAt.Add(ZoneRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := tryReadAll(t.Context(), kf.prim.view, kf.zone); err == nil {
		t.Fatal("the zone is still there")
	}

	if err := kf.aohK.Tick(t.Context(), kf.aohR); err == nil {
		t.Fatal("the AOH keeper read a deleted zone")
	}
	for range 3 {
		if u.tickAOH(t, kf) {
			t.Fatal("the AOH wiped itself with no removal record")
		}
	}
	if step(t, kf.aoh.dir) != "" || u.hubOffCalls != 0 || u.revoked != 0 || u.aohDropd != 0 {
		t.Fatalf("the AOH started a wipe: step %q, hub off %d, revoked %d, dropped %d", step(t, kf.aoh.dir), u.hubOffCalls, u.revoked, u.aohDropd)
	}
	for _, name := range []string{StateFileName, peer.KeyRingFileName} {
		if !exists(kf.aoh.dir, name) {
			t.Fatalf("the AOH lost %s on a suspicion", name)
		}
	}

	// The owner runs `aoh unlink` there: hub off, grants, drop, all local.
	request(t, kf.aoh.dir, false)
	done, err := u.aoh.Tick(t.Context(), UnlinkFacts{DropHost: func() error { u.aohDropd++; return nil }})
	if err != nil || !done {
		t.Fatalf("the owner's unlink did not finish: %v, step %q", err, step(t, kf.aoh.dir))
	}
	if u.revoked != 1 || u.aohLeft != 1 || u.aohDropd != 1 {
		t.Fatalf("AOH wipe steps: revoked %d, left %d, dropped %d", u.revoked, u.aohLeft, u.aohDropd)
	}
	for _, name := range []string{StateFileName, peer.KeyRingFileName, ReadersFileName} {
		if exists(kf.aoh.dir, name) {
			t.Fatalf("the AOH kept %s", name)
		}
	}
}
