package link

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// TestAOHLinkZoneDeniedNoHubIDSkips: a run that fails because the zone
// itself is refused reports no phone as a hub's id (the CLI prints NoKey
// on a failure too).
func TestAOHLinkZoneDeniedNoHubIDSkips(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ackedAtZoneStep(t, aoh, prim)
	ph := newPhone(t, f, "phone-relay-r10a")
	r := accept(prim, "")
	r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	r.Relay = &lostZone{Relay: prim.relay}
	res, err := r.Run(t.Context())
	if !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("resume: %v", err)
	}
	for _, s := range res.NoKey {
		if s.Reason == SkipHubID {
			t.Fatalf("no key %+v", res.NoKey)
		}
	}
}

// TestAOHLinkRefusedWhenAckSaveFails: the old link is known confirmed but
// its ack cannot be saved: the new AOH is still told at once, and the
// error is the refusal joined with the write error.
func TestAOHLinkRefusedWhenAckSaveFails(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	keyboxesOutAOHStopped(t, aoh1, prim, nil)
	b2 := startAOH(t, aoh2, nil)
	a := accept(prim, b2.code)
	a.Confirm = func(context.Context, string) (bool, error) {
		finishAOH(t, aoh1)
		// aoh.json becomes a non-empty directory: no save can replace it.
		path := filepath.Join(prim.dir, StateFileName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return true, nil
	}
	_, err := a.Run(t.Context())
	if !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("code from AOH2: %v", err)
	}
	select {
	case <-b2.done:
	case <-time.After(3 * time.Second):
		t.Fatal("AOH2 still waits after the refusal")
	}
	if !errors.Is(b2.err, ErrRefused) {
		t.Fatalf("AOH2: %v", b2.err)
	}
}
