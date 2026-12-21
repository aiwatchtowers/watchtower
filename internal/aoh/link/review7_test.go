package link

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// hideJoined answers Changes without the joined records while on, as the
// relay does once they expired.
type hideJoined struct {
	Relay
	on atomic.Bool
}

func (r *hideJoined) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	b, err := r.Relay.Changes(ctx, zone, since)
	if err != nil || !r.on.Load() {
		return b, err
	}
	kept := b.Changed[:0:0]
	for _, s := range b.Changed {
		if !strings.HasPrefix(s.Name, "joined/") {
			kept = append(kept, s)
		}
	}
	b.Changed = kept
	return b, nil
}

// TestAOHLinkStartOverRefusedWhenAckedCompletionFails: the old AOH
// confirms its link while the owner compares the new code, and completing
// that link fails on a refused phone keybox: the new code is refused all
// the same, and the new AOH told so at once.
func TestAOHLinkStartOverRefusedWhenAckedCompletionFails(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	ph := newPhone(t, f, "phone-relay-r7a")
	phones := func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	b := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH1 stopped"))})
	a := accept(prim, b.code)
	a.Phones = phones
	var crash error
	a.hook, crash = crashAt(stepDelivered, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	b.wait(t)
	b2 := startAOH(t, aoh2, nil)
	a2 := accept(prim, b2.code)
	a2.Phones = phones
	rr := &refusePhoneKeybox{Relay: prim.relay, phoneID: ph.phone.DeviceID}
	rr.on.Store(true)
	a2.Relay = rr
	a2.Confirm = func(context.Context, string) (bool, error) { finishAOH(t, aoh1); return true, nil }
	_, err := a2.Run(t.Context())
	if !errors.Is(err, ErrLinkedElsewhere) || !errors.Is(err, transport.ErrMailboxQuota) {
		t.Fatalf("code from AOH2: %v", err)
	}
	select {
	case <-b2.done:
	case <-time.After(3 * time.Second):
		t.Fatal("AOH2 still waits for an invite after the refusal")
	}
	if !errors.Is(b2.err, ErrRefused) {
		t.Fatalf("AOH2: %v", b2.err)
	}
}

// TestAOHLinkAckIsKept: once the primary saw the AOH's joined, the fact is
// saved; with the phone keys still owed and joined gone from the relay, a
// resume still completes the link and another AOH's code is still refused.
func TestAOHLinkAckIsKept(t *testing.T) {
	setup := func(t *testing.T) (*memfake.Fake, testHost, testHost, testPhone, *hideJoined) {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		ackedAtZoneStep(t, aoh, prim)
		ph := newPhone(t, f, "phone-relay-r7b")
		hj := &hideJoined{Relay: prim.relay}
		rr := &refusePhoneKeybox{Relay: hj, phoneID: ph.phone.DeviceID}
		rr.on.Store(true)
		r := accept(prim, "")
		r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
		r.Relay = rr
		_, err := r.Run(t.Context())
		if !errors.Is(err, transport.ErrMailboxQuota) {
			t.Fatalf("resume over quota: %v", err)
		}
		if !strings.Contains(err.Error(), "aoh accept --resume") {
			t.Fatalf("no way out in %q", err)
		}
		hj.on.Store(true)
		return f, aoh, prim, ph, hj
	}
	t.Run("resume", func(t *testing.T) {
		_, aoh, prim, ph, hj := setup(t)
		r := accept(prim, "")
		r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
		r.Relay = hj
		if _, err := r.Run(t.Context()); err != nil {
			t.Fatalf("resume: %v", err)
		}
		assertDone(t, prim, aoh)
		if !hasKeybox(t, prim, ph.phone.DeviceID) {
			t.Fatal("no phone keybox")
		}
	})
	t.Run("code from another AOH", func(t *testing.T) {
		f, aoh, prim, _, hj := setup(t)
		b2 := startAOH(t, newHost(t, f), nil)
		a := accept(prim, b2.code)
		a.Relay = hj
		if _, err := a.Run(t.Context()); !errors.Is(err, ErrLinkedElsewhere) {
			t.Fatalf("code from AOH2: %v", err)
		}
		if ps, _, _ := Load(prim.dir); ps.AOH.HubID != hubIDOf(aoh) {
			t.Fatalf("primary now links %s", ps.AOH.HubID)
		}
	})
}
