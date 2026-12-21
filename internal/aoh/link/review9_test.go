package link

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// TestAOHLinkAckSavedBeforeRefusal: the ack is saved before the refused
// invite goes out, so a crash while writing it leaves the old link known
// confirmed even once its joined is gone from the relay.
func TestAOHLinkAckSavedBeforeRefusal(t *testing.T) {
	for _, atAck := range []bool{false, true} {
		t.Run(map[bool]string{false: "keyboxes step", true: "ack step"}[atAck], func(t *testing.T) { ackSavedBeforeRefusal(t, atAck) })
	}
}

// ackSavedBeforeRefusal: the old link stopped at stepKeyboxes, or at
// stepAck when atAck.
func ackSavedBeforeRefusal(t *testing.T, atAck bool) {
	var ck Phone
	setup := func(t *testing.T) (*memfake.Fake, testHost, testHost, *hideJoined) {
		f := memfake.New(transport.KindRelay, nil)
		aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
		if atAck {
			// A CloudKit-only phone skipped at stepAck: its NoKey entry
			// outlives the crash and the joined record.
			ck = newPhone(t, f, "phone-relay-r10").phone
			ck.RelayID = ""
			b := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH1 stopped"))})
			a := accept(prim, b.code)
			a.AckWait = 300 * time.Millisecond
			a.Phones = func() ([]Phone, error) { return []Phone{ck}, nil }
			if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
				t.Fatalf("first run: %v", err)
			}
			b.wait(t)
		} else {
			keyboxesOutAOHStopped(t, aoh1, prim, nil)
		}
		hj := &hideJoined{Relay: prim.relay}
		b2 := startAOH(t, aoh2, nil)
		a := accept(prim, b2.code)
		a.Relay = hj
		a.Confirm = func(context.Context, string) (bool, error) { finishAOH(t, aoh1); return true, nil }
		var crash error
		a.hook, crash = crashAt(stepRefusing, nil)
		if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
			t.Fatalf("code from AOH2: %v", err)
		}
		hj.on.Store(true)
		return f, aoh1, prim, hj
	}
	t.Run("code from a third AOH", func(t *testing.T) {
		f, aoh1, prim, hj := setup(t)
		b3 := startAOH(t, newHost(t, f), nil)
		a3 := accept(prim, b3.code)
		a3.Relay = hj
		res, err := a3.Run(t.Context())
		if !errors.Is(err, ErrLinkedElsewhere) {
			t.Fatalf("code from AOH3: %v", err)
		}
		assertDone(t, prim, aoh1)
		assertKeptSkip(t, atAck, res.NoKey, ck)
	})
	t.Run("resume", func(t *testing.T) {
		_, aoh1, prim, hj := setup(t)
		r := accept(prim, "")
		r.Relay = hj
		res, err := r.Run(t.Context())
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		assertDone(t, prim, aoh1)
		assertKeptSkip(t, atAck, res.NoKey, ck)
	})
}

// assertKeptSkip: at the ack step, the CloudKit phone skipped then is still
// reported.
func assertKeptSkip(t *testing.T, atAck bool, got []PhoneSkip, ck Phone) {
	t.Helper()
	if want := []PhoneSkip{{DeviceID: ck.DeviceID, Reason: SkipNeedsRelay}}; atAck && !sameSkips(got, want) {
		t.Fatalf("no key %+v", got)
	}
}

// TestAOHLinkPhoneWithHubID: a phone whose relay id is a hub's is refused
// as a reader; the zone is still the primary's, so the link completes and
// names the phone with its own reason.
func TestAOHLinkPhoneWithHubID(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ph := newPhone(t, f, "phone-relay-r9a").phone
	ph.RelayID = newHost(t, f).self.RelayID
	b := startAOH(t, aoh, nil)
	a := accept(prim, b.code)
	a.Phones = func() ([]Phone, error) { return []Phone{ph}, nil }
	res, err := a.Run(t.Context())
	if err != nil {
		t.Fatalf("primary: %v", err)
	}
	b.wait(t)
	if want := []PhoneSkip{{DeviceID: ph.DeviceID, Reason: SkipHubID}}; !sameSkips(res.NoKey, want) {
		t.Fatalf("no key %+v", res.NoKey)
	}
	assertDone(t, prim, aoh)
}

// lostZone refuses the link's zone once a phone reader is asked for, as
// the relay does for a zone this host may not manage.
type lostZone struct {
	Relay
	lost atomic.Bool
}

func (r *lostZone) AddPeerReader(ctx context.Context, zone, phone string) error {
	r.lost.Store(true)
	return fmt.Errorf("fake: %w", transport.ErrZoneForbidden)
}

func (r *lostZone) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	if r.lost.Load() && strings.HasPrefix(zone, transport.PeerZone("")) {
		return transport.Batch{}, fmt.Errorf("fake: %w", transport.ErrZoneForbidden)
	}
	return r.Relay.Changes(ctx, zone, since)
}

// TestAOHLinkUnmanageableZoneFails: every phone refused and the zone
// itself refused: the run fails, the link stays pending.
func TestAOHLinkUnmanageableZoneFails(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ackedAtZoneStep(t, aoh, prim)
	ph := newPhone(t, f, "phone-relay-r9b")
	r := accept(prim, "")
	r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	r.Relay = &lostZone{Relay: prim.relay}
	if _, err := r.Run(t.Context()); !errors.Is(err, transport.ErrZoneForbidden) {
		t.Fatalf("resume: %v", err)
	}
	if ps, _, _ := Load(prim.dir); ps.Linking == "" {
		t.Fatal("the link was marked done")
	}
}
