package link

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

func okConfirm(context.Context, string) (bool, error) { return true, nil }

// forgetLink stands for an AOH whose aoh.json is gone (deleted, or never
// written by a run killed at the primary's hook) while its identity and
// key ring stay.
func forgetLink(t *testing.T, h testHost) {
	t.Helper()
	if err := os.Remove(filepath.Join(h.dir, StateFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func epochs(t *testing.T, h testHost) int {
	t.Helper()
	ks, err := peer.OpenKeyStore(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(ks.Epochs())
}

// TestAOHLinkKeyOutStaysAcrossRetries: a keybox that went out to an AOH
// that then died is remembered past a re-run with the same AOH that dies
// earlier: linking another AOH rotates the key, so the dead one's key
// opens nothing new.
func TestAOHLinkKeyOutStaysAcrossRetries(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)

	b := startAOH(t, aoh1, nil)
	a := accept(prim, b.code)
	var crash error
	a.hook, crash = crashAt(stepDelivered, b.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	forgetLink(t, aoh1)

	b = startAOH(t, aoh1, nil)
	a = accept(prim, b.code)
	a.hook, crash = crashAt(stepZone, b.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("re-run: %v", err)
	}

	b2 := startAOH(t, aoh2, nil)
	res, err := accept(prim, b2.code).Run(t.Context())
	key := checkLinked(t, aoh2, prim, b2, res, err)
	if n := epochs(t, prim); n != 2 || key.Epoch != 2 {
		t.Fatalf("%d epochs, current %d: the dead AOH's key still reads the new link", n, key.Epoch)
	}
}

// TestAOHLinkStartOverAfterAck: an AOH that got its keybox and died
// before its joined record (the primary left at stepAck) is replaced with
// a rotation too.
func TestAOHLinkStartOverAfterAck(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	b := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: func(s string) error {
		if s == stepSaved {
			return errors.New("AOH died for good")
		}
		return nil
	}})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("first run: %v", err)
	}
	if ps, _, _ := Load(prim.dir); ps.Linking != stepAck {
		t.Fatalf("primary step %q", ps.Linking)
	}
	b2 := startAOH(t, aoh2, nil)
	res, err := accept(prim, b2.code).Run(t.Context())
	key := checkLinked(t, aoh2, prim, b2, res, err)
	if n := epochs(t, prim); n != 2 || key.Epoch != 2 {
		t.Fatalf("%d epochs, current %d", n, key.Epoch)
	}
}

// TestAOHLinkRotatesOncePerKeyOut: a start-over that crashed after its
// rotation does not rotate again on the next run: the key that went out is
// no longer the current one.
func TestAOHLinkRotatesOncePerKeyOut(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, aoh3, prim := newHost(t, f), newHost(t, f), newHost(t, f), newHost(t, f)
	// AOH1 stops before joined: a joined of a finished AOH would refuse
	// the start-over (TestAOHLinkStartOverRefusedWhenOldAOHFinished).
	b := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH1 died"))})
	a := accept(prim, b.code)
	var crash error
	a.hook, crash = crashAt(stepDelivered, b.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	b2 := startAOH(t, aoh2, nil)
	a = accept(prim, b2.code)
	a.hook, crash = crashAt(stepRotated, b2.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("start-over: %v", err)
	}
	b3 := startAOH(t, aoh3, nil)
	res, err := accept(prim, b3.code).Run(t.Context())
	key := checkLinked(t, aoh3, prim, b3, res, err)
	if n := epochs(t, prim); n != 2 || key.Epoch != 2 {
		t.Fatalf("%d epochs, current %d; want one rotation", n, key.Epoch)
	}
}

// TestAOHLinkStaleJoinedRefused: a joined record left from an earlier link
// with the same AOH does not finish a new one: the AOH lost aoh.json and
// links again, stopping before it writes its own joined; the primary keeps
// waiting.
func TestAOHLinkStaleJoinedRefused(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	assertLinked(t, aoh, prim, linkOnce(t, aoh, prim, yes()))
	forgetLink(t, aoh)

	stop := errors.New("AOH stopped before joined")
	b := startAOH(t, aoh, &Link{Confirm: okConfirm, hook: func(s string) error {
		if s == stepSaved {
			return stop
		}
		return nil
	}})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("the old joined record finished the new link: %v", err)
	}
	b.wait(t)
	if !errors.Is(b.err, stop) {
		t.Fatalf("aoh: %v", b.err)
	}
}

// TestAOHLinkForgedJoinedRefused: a joined record sealed under the
// workspace key but not signed by the AOH does not finish the link.
func TestAOHLinkForgedJoinedRefused(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	b := startAOH(t, aoh, &Link{Confirm: okConfirm, hook: func(s string) error {
		if s == stepSaved {
			return errors.New("AOH crashed")
		}
		return nil
	}})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("first run: %v", err)
	}
	b.wait(t)
	ps, _, _ := Load(prim.dir)
	ks, err := peer.OpenKeyStore(aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := ks.Current()
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	plain, _ := json.Marshal(joined{Sig: ed25519.Sign(other, joinedMessage(ps.WorkspaceLinkID, ps.AOH.HubID, ps.AckNonce, ps.KeyOutEpoch))})
	zone := transport.PeerZone(ps.WorkspaceLinkID)
	rec, err := peer.SealRecord(k, zone, joinedName(ps.AOH.HubID), plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveAll(t.Context(), aoh.relay, "forging", []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
	r := accept(prim, "")
	r.AckWait = 300 * time.Millisecond
	if _, err := r.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("a forged joined record finished the link: %v", err)
	}
}

// TestAOHLinkRetiredZoneNotReused: the start-over records the new link
// before it deletes the old zone; a crash right after the deletion and a
// retry with the first AOH makes a fresh zone instead of re-creating the
// deleted one (which the relay refuses for good).
func TestAOHLinkRetiredZoneNotReused(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	b := startAOH(t, aoh1, nil)
	a := accept(prim, b.code)
	var crash error
	a.hook, crash = crashAt(stepZone, b.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	old, _, _ := Load(prim.dir)

	b2 := startAOH(t, aoh2, nil)
	a = accept(prim, b2.code)
	a.hook, crash = crashAt(stepRetired, b2.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("start-over: %v", err)
	}

	forgetLink(t, aoh1)
	b = startAOH(t, aoh1, nil)
	res, err := accept(prim, b.code).Run(t.Context())
	checkLinked(t, aoh1, prim, b, res, err)
	if res.WorkspaceLinkID == old.WorkspaceLinkID {
		t.Fatal("the retry re-used the deleted zone")
	}
	if res.RetiredLinks != nil {
		t.Fatalf("retired links left: %v", res.RetiredLinks)
	}
}

// TestAOHLinkRetiredZoneDeletedOnResume: a start-over that crashed after
// recording the new link and before deleting the old zone deletes it on
// the resume.
func TestAOHLinkRetiredZoneDeletedOnResume(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	b := startAOH(t, aoh1, nil)
	a := accept(prim, b.code)
	var crash error
	a.hook, crash = crashAt(stepZone, b.kill)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	old, _, _ := Load(prim.dir)
	b2 := startAOH(t, aoh2, nil)
	a = accept(prim, b2.code)
	a.hook, crash = crashAt(stepRetiring, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("start-over: %v", err)
	}
	if _, err := prim.relay.Changes(t.Context(), transport.PeerZone(old.WorkspaceLinkID), 0); err != nil {
		t.Fatalf("the old zone is gone before the crash point: %v", err)
	}
	res, err := accept(prim, "").Run(t.Context())
	checkLinked(t, aoh2, prim, b2, res, err)
	if _, err := prim.relay.Changes(t.Context(), transport.PeerZone(old.WorkspaceLinkID), 0); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("the old zone was not deleted on the resume: %v", err)
	}
}

// TestAOHLinkAOHRetryRunsAckAndOnLinked: an AOH run that died before its
// joined record, or whose first copy (OnLinked) failed, keeps that step in
// aoh.json; aoh link again sends joined and runs OnLinked, then the link
// is done (a third run is ErrAlreadyLinked and runs nothing).
func TestAOHLinkAOHRetryRunsAckAndOnLinked(t *testing.T) {
	for _, diedBeforeAck := range []bool{true, false} {
		name := "first copy failed"
		if diedBeforeAck {
			name = "died before joined"
		}
		t.Run(name, func(t *testing.T) {
			f := memfake.New(transport.KindRelay, nil)
			aoh, prim := newHost(t, f), newHost(t, f)
			var calls atomic.Int32
			l := &Link{Confirm: okConfirm, OnLinked: func(context.Context, State) error {
				calls.Add(1)
				return errors.New("the first copy failed")
			}}
			if diedBeforeAck {
				l.hook = func(s string) error {
					if s == stepSaved {
						return errors.New("AOH crashed")
					}
					return nil
				}
			}
			b := startAOH(t, aoh, l)
			a := accept(prim, b.code)
			a.AckWait = 2 * time.Second
			if diedBeforeAck {
				a.AckWait = 300 * time.Millisecond
			}
			_, perr := a.Run(t.Context())
			b.wait(t)
			if b.err == nil {
				t.Fatal("the AOH run did not fail")
			}
			if diedBeforeAck != errors.Is(perr, ErrWaitingForAOH) || !diedBeforeAck && perr != nil {
				t.Fatalf("primary: %v", perr)
			}
			if _, _, err := Open(aoh.dir); !errors.Is(err, ErrNotLinked) {
				t.Fatalf("an AOH with its last step pending opens as linked: %v", err)
			}
			before := calls.Load()

			retry := func() (State, error) {
				l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll, ShowCode: func(string, time.Time) {},
					OnLinked: func(context.Context, State) error { calls.Add(1); return nil }}
				return l.Run(t.Context())
			}
			st, err := retry()
			if err != nil || st.Linking != "" {
				t.Fatalf("retry: %+v %v", st, err)
			}
			if calls.Load() != before+1 {
				t.Fatal("the retry did not run OnLinked")
			}
			if _, _, err := Open(aoh.dir); err != nil {
				t.Fatalf("after the retry: %v", err)
			}
			if _, err := retry(); !errors.Is(err, ErrAlreadyLinked) || calls.Load() != before+1 {
				t.Fatalf("a run on a finished AOH: %v (OnLinked %d times)", err, calls.Load()-before)
			}
			if diedBeforeAck {
				if _, err := accept(prim, "").Run(t.Context()); err != nil {
					t.Fatalf("primary resume after the retry: %v", err)
				}
			}
		})
	}
}

// TestAOHLinkResumeKeepsNoKey: the phones left without a keybox are kept
// with stepAck; a resume that only waits for joined still names them.
func TestAOHLinkResumeKeepsNoKey(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ck := newPhone(t, f, "phone-relay-ck").phone
	ck.RelayID = ""
	ck.Name = "Phone B"
	b := startAOH(t, aoh, &Link{Confirm: okConfirm, hook: func(s string) error {
		if s == stepSaved {
			return errors.New("AOH crashed")
		}
		return nil
	}})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	a.Phones = func() ([]Phone, error) { return []Phone{ck}, nil }
	first, err := a.Run(t.Context())
	if !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("first run: %v", err)
	}
	want := []PhoneSkip{{DeviceID: ck.DeviceID, Reason: SkipNeedsRelay}}
	if !sameSkips(first.NoKey, want) {
		t.Fatalf("first run no key: %+v", first.NoKey)
	}
	b.wait(t)
	l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll, ShowCode: func(string, time.Time) {}}
	_, _ = l.Run(t.Context()) // re-sends joined
	res, err := accept(prim, "").Run(t.Context())
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !sameSkips(res.NoKey, want) || res.NoKey[0].Name != "Phone B" {
		t.Fatalf("the resume lost the phones without a key: %+v", res.NoKey)
	}
}
