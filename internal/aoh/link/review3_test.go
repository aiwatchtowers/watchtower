package link

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

func stopAt(step string, err error) func(string) error {
	return func(s string) error {
		if s == step {
			return err
		}
		return nil
	}
}

// pendingAOH links aoh to prim with the AOH stopping before its joined
// record: the AOH holds aoh.json at stepAck, the primary waits at stepAck.
func pendingAOH(t *testing.T, aoh, prim testHost) {
	t.Helper()
	stop := errors.New("AOH stopped before joined")
	b := startAOH(t, aoh, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, stop)})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("primary: %v", err)
	}
	b.wait(t)
	if !errors.Is(b.err, stop) {
		t.Fatalf("aoh: %v", b.err)
	}
}

// TestAOHLinkResumeAfterRotateLinksTheNewAOH: a start-over that crashed
// right after its rotation resumes the new AOH's link, not the old AOH's,
// even when the old AOH writes its joined record (under the old epoch)
// after the start-over was saved.
func TestAOHLinkResumeAfterRotateLinksTheNewAOH(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	b1 := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH1 stopped"))})
	a := accept(prim, b1.code)
	var crash error
	a.hook, crash = crashAt(stepDelivered, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	b1.wait(t) // AOH1 holds its keybox, no joined yet

	b2 := startAOH(t, aoh2, nil)
	a = accept(prim, b2.code)
	a.hook, crash = crashAt(stepRotated, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("start-over: %v", err)
	}
	// AOH1 writes joined only now, under the old epoch, into its zone that
	// is not deleted yet (after the start-over's last check).
	finishAOH(t, aoh1)
	res, err := accept(prim, "").Run(t.Context())
	if err == nil && res.AOH.HubID != secure.DeviceID(aoh2.self.Identity.Signing.Public().(ed25519.PublicKey)).String() {
		t.Fatal("the resume finished the dropped AOH's link")
	}
	key := checkLinked(t, aoh2, prim, b2, res, err)
	if n := epochs(t, prim); n != 2 || key.Epoch != 2 {
		t.Fatalf("%d epochs, current %d", n, key.Epoch)
	}
	// AOH1 finished its side after the last check: its zone is deleted, so
	// it is stranded, linked to nothing (a v1 limit; unlinking, Task 35,
	// is the way out). aoh link on it says so.
	l := &Link{HubDir: aoh1.dir, Self: aoh1.self, Relay: aoh1.relay, Poll: testPoll, ShowCode: func(string, time.Time) {}}
	if _, err := l.Run(t.Context()); !errors.Is(err, ErrAlreadyLinked) || !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("AOH1 after the start-over: %v", err)
	}
}

// TestAOHLinkJoinedForAnotherEpochRefused: joined counts only for the
// epoch the link's keyboxes went out under.
func TestAOHLinkJoinedForAnotherEpochRefused(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	pendingAOH(t, aoh, prim)
	ps, _, _ := Load(prim.dir)
	ks, err := peer.OpenKeyStore(aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := ks.Current()
	plain, _ := json.Marshal(joined{Sig: ed25519.Sign(aoh.self.Identity.Signing,
		joinedMessage(ps.WorkspaceLinkID, ps.AOH.HubID, ps.AckNonce, ps.KeyOutEpoch+1))})
	rec, err := peer.SealRecord(k, transport.PeerZone(ps.WorkspaceLinkID), joinedName(ps.AOH.HubID), plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveAll(t.Context(), aoh.relay, "forging", []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
	r := accept(prim, "")
	r.AckWait = 300 * time.Millisecond
	if _, err := r.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("a joined record for another epoch finished the link: %v", err)
	}
}

// TestAOHLinkDroppedPendingAOHStartsFresh: an AOH waiting to send joined
// whose link the primary dropped (its zone deleted on a start-over) does
// not retry forever: aoh link clears the dropped link and shows a new code.
func TestAOHLinkDroppedPendingAOHStartsFresh(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	pendingAOH(t, aoh1, prim)
	b2 := startAOH(t, aoh2, nil)
	res, err := accept(prim, b2.code).Run(t.Context())
	checkLinked(t, aoh2, prim, b2, res, err)

	ring := filepath.Join(aoh1.dir, peer.KeyRingFileName)
	before, err := os.ReadFile(ring)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	shown := false
	l := &Link{HubDir: aoh1.dir, Self: aoh1.self, Relay: aoh1.relay, Poll: testPoll, Confirm: okConfirm,
		ShowCode: func(string, time.Time) { shown = true; cancel() }}
	if _, err := l.Run(ctx); errors.Is(err, ErrAlreadyLinked) {
		t.Fatalf("re-run: %v", err)
	}
	if !shown {
		t.Fatal("no new code after the primary dropped the link")
	}
	if _, had, _ := Load(aoh1.dir); had {
		t.Fatal("the dropped link is still in aoh.json")
	}
	// Nothing is confirmed yet: the ring stays as it was until a confirmed
	// link's keyboxes replace it.
	if after, err := os.ReadFile(ring); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the key ring changed before any link was confirmed: %v", err)
	}
	prim2 := newHost(t, f)
	b := startAOH(t, aoh1, nil)
	res, err = accept(prim2, b.code).Run(t.Context())
	key := checkLinked(t, aoh1, prim2, b, res, err)
	ks, err := peer.OpenKeyStore(aoh1.dir)
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := ks.Current(); len(ks.Epochs()) != 1 || cur.ID != key.ID {
		t.Fatalf("the ring after a confirmed link: %d epochs, current %s, want only %s", len(ks.Epochs()), cur.ID, key.ID)
	}
}

// TestAOHLinkPendingAOHKeepsLinkOnRelayFailure: a relay failure while
// sending joined is not a dropped link: aoh.json stays, the next run sends.
func TestAOHLinkPendingAOHKeepsLinkOnRelayFailure(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	pendingAOH(t, aoh, prim)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll,
		ShowCode: func(string, time.Time) { t.Error("a code was shown"); cancel() }}
	f.FailNext("save", transport.ErrUnavailable)
	if _, err := l.Run(ctx); err == nil {
		t.Fatal("a failed joined write passed")
	}
	if st, had, _ := Load(aoh.dir); !had || st.Linking != stepAck {
		t.Fatalf("aoh.json after a relay failure: %v %+v", had, st)
	}
	if _, err := l.Run(ctx); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, err := accept(prim, "").Run(t.Context()); err != nil {
		t.Fatalf("primary: %v", err)
	}
}

// TestAOHLinkFinishedAOHResendsJoined: aoh link on a finished AOH writes
// joined again (its record may have expired) and runs nothing else.
func TestAOHLinkFinishedAOHResendsJoined(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	r := linkOnce(t, aoh, prim, yes())
	assertLinked(t, aoh, prim, r)
	zone := transport.PeerZone(r.aohState.WorkspaceLinkID)
	name := joinedName(r.aohState.AOH.HubID)
	if _, err := aoh.relay.Delete(t.Context(), zone, []transport.DeleteItem{{Name: name}}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll, ShowCode: func(string, time.Time) {},
		OnLinked: func(context.Context, State) error { calls.Add(1); return nil }}
	if _, err := l.Run(t.Context()); !errors.Is(err, ErrAlreadyLinked) {
		t.Fatalf("re-run: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("OnLinked ran on a finished AOH")
	}
	b, err := prim.relay.Changes(t.Context(), zone, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range b.Changed {
		found = found || s.Name == name
	}
	if !found {
		t.Fatal("joined was not written again")
	}
}

// TestAOHLinkKeyOutRecordedBeforeKeyboxes: a keybox write that fails part
// way (it may have reached the relay) still counts as a key out: the next
// start-over rotates.
func TestAOHLinkKeyOutRecordedBeforeKeyboxes(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	b1 := startAOH(t, aoh1, nil)
	a := accept(prim, b1.code)
	a.hook = func(s string) error {
		if s == stepKeyboxes {
			f.FailNext("save", transport.ErrUnavailable)
		}
		return nil
	}
	if _, err := a.Run(t.Context()); err == nil {
		t.Fatal("a failed keybox write passed")
	}
	b1.kill()
	b2 := startAOH(t, aoh2, nil)
	res, err := accept(prim, b2.code).Run(t.Context())
	key := checkLinked(t, aoh2, prim, b2, res, err)
	if n := epochs(t, prim); n != 2 || key.Epoch != 2 {
		t.Fatalf("%d epochs, current %d", n, key.Epoch)
	}
}

// TestAOHLinkInviteWithoutAckNonceRefused: an invite with no AckNonce,
// signed or not, is refused by the AOH.
func TestAOHLinkInviteWithoutAckNonceRefused(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	b := startAOH(t, aoh, nil)
	a := accept(prim, b.code)
	var crash error
	a.hook, crash = crashAt(stepInvite, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	ps, _, _ := Load(prim.dir)
	ps.AckNonce = nil
	if err := save(prim.dir, ps); err != nil {
		t.Fatal(err)
	}
	r := accept(prim, "")
	r.AckWait = 300 * time.Millisecond
	_, _ = r.Run(t.Context())
	b.wait(t)
	if !errors.Is(b.err, ErrRefused) {
		t.Fatalf("aoh took an invite without an AckNonce: %v", b.err)
	}
}
