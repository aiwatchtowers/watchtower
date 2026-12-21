package link

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// ackedAtZoneStep leaves the primary at Linking=zone with its AOH already
// linked: the AOH (aoh.json lost) re-links against the reused zone, takes
// the keybox already there and writes joined while the primary crashed
// right after writing the invite.
func ackedAtZoneStep(t *testing.T, aoh, prim testHost) {
	t.Helper()
	pendingAOH(t, aoh, prim)
	if err := os.Remove(filepath.Join(aoh.dir, StateFileName)); err != nil {
		t.Fatal(err)
	}
	b := startAOH(t, aoh, nil)
	a := accept(prim, b.code)
	var crash error
	a.hook, crash = crashAt(stepZone, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("primary: %v", err)
	}
	b.wait(t)
	if b.err != nil || b.st.Linking != "" {
		t.Fatalf("aoh: %v %q", b.err, b.st.Linking)
	}
	if ps, _, _ := Load(prim.dir); ps.Linking != stepZone {
		t.Fatalf("primary at %q", ps.Linking)
	}
}

func hubIDOf(h testHost) string {
	return secure.DeviceID(h.self.Identity.Signing.Public().(ed25519.PublicKey)).String()
}

func assertDone(t *testing.T, prim, aoh testHost) {
	t.Helper()
	ps, _, err := Load(prim.dir)
	if err != nil || ps.Linking != "" || ps.AOH.HubID != hubIDOf(aoh) {
		t.Fatalf("primary state %q %s: %v", ps.Linking, ps.AOH.HubID, err)
	}
}

// TestAOHLinkAckedLinkCompletesWithoutReplay: a link whose AOH already
// wrote joined is done; neither a resume nor a start-over replays its
// earlier steps (the invite into a rendezvous the AOH deleted).
func TestAOHLinkAckedLinkCompletesWithoutReplay(t *testing.T) {
	t.Run("resume", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh1, prim := newHost(t, f), newHost(t, f)
		ackedAtZoneStep(t, aoh1, prim)
		if _, err := accept(prim, "").Run(t.Context()); err != nil {
			t.Fatalf("resume: %v", err)
		}
		assertDone(t, prim, aoh1)
	})
	t.Run("code from another AOH", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
		ackedAtZoneStep(t, aoh1, prim)
		b2 := startAOH(t, aoh2, nil)
		if _, err := accept(prim, b2.code).Run(t.Context()); !errors.Is(err, ErrLinkedElsewhere) {
			t.Fatalf("code from AOH2: %v", err)
		}
		assertDone(t, prim, aoh1)
		if _, err := accept(prim, "").Run(t.Context()); !errors.Is(err, ErrNoLinkToResume) {
			t.Fatalf("a later resume: %v", err)
		}
	})
}

// TestAOHLinkStartOverRefusalKeepsNoKey: a start-over refused because the
// old AOH finished still reports that link's phones without a key.
func TestAOHLinkStartOverRefusalKeepsNoKey(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	ck := newPhone(t, f, "phone-relay-ck").phone
	ck.RelayID = ""
	b := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH1 stopped"))})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	a.Phones = func() ([]Phone, error) { return []Phone{ck}, nil }
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("first run: %v", err)
	}
	b.wait(t)
	finishAOH(t, aoh1)
	b2 := startAOH(t, aoh2, nil)
	res, err := accept(prim, b2.code).Run(t.Context())
	if !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("code from AOH2: %v", err)
	}
	if want := []PhoneSkip{{DeviceID: ck.DeviceID, Reason: SkipNeedsRelay}}; !sameSkips(res.NoKey, want) {
		t.Fatalf("no key on the refusal: %+v", res.NoKey)
	}
}

// flakyChanges answers the next fails Changes calls of this host only
// with ErrUnavailable.
type flakyChanges struct {
	Relay
	fails atomic.Int32
}

func (r *flakyChanges) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	if r.fails.Add(-1) >= 0 {
		return transport.Batch{}, transport.ErrUnavailable
	}
	return r.Relay.Changes(ctx, zone, since)
}

// TestAOHLinkStartOverCheckRetriesTransient: a relay hiccup at the second
// check (both owners compared, the code spent) is retried, not fatal.
func TestAOHLinkStartOverCheckRetriesTransient(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	pendingAOH(t, aoh1, prim)
	b2 := startAOH(t, aoh2, nil)
	a := accept(prim, b2.code)
	flaky := &flakyChanges{Relay: prim.relay}
	a.Relay = flaky
	a.hook = func(s string) error {
		if s == stepStartOver {
			finishAOH(t, aoh1)
			flaky.fails.Store(2)
		}
		return nil
	}
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("start-over with a relay hiccup: %v", err)
	}
	assertDone(t, prim, aoh1)
}
