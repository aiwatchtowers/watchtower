package link

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// blockReaders holds every AddPeerReader until its ctx ends.
type blockReaders struct {
	Relay
	entered chan struct{}
}

func (r *blockReaders) AddPeerReader(ctx context.Context, zone, phone string) error {
	select {
	case r.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

// forbidReaders answers AddPeerReader with ErrZoneForbidden for the ids
// in deny (all when deny is nil), as the relay does for a zone this host
// may not manage.
type forbidReaders struct {
	Relay
	deny map[string]bool
}

func (r *forbidReaders) AddPeerReader(ctx context.Context, zone, phone string) error {
	if r.deny == nil || r.deny[phone] {
		return fmt.Errorf("fake: %w", transport.ErrZoneForbidden)
	}
	return r.Relay.AddPeerReader(ctx, zone, phone)
}

// keyboxesOutAOHStopped: the primary crashed right after the keyboxes
// (stepKeyboxes saved) and the AOH took them but stopped before joined.
func keyboxesOutAOHStopped(t *testing.T, aoh, prim testHost, phones func() ([]Phone, error)) {
	t.Helper()
	b := startAOH(t, aoh, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH stopped"))})
	a := accept(prim, b.code)
	a.Phones = phones
	var crash error
	a.hook, crash = crashAt(stepDelivered, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	b.wait(t)
}

// TestAOHLinkRefusalBeforeCompletion: the new AOH is told of the refusal
// as soon as the old link is known confirmed, not after completing it, so
// a completion that stalls does not keep it waiting.
func TestAOHLinkRefusalBeforeCompletion(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	ph := newPhone(t, f, "phone-relay-r8a")
	phones := func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	keyboxesOutAOHStopped(t, aoh1, prim, phones)
	b2 := startAOH(t, aoh2, nil)
	a := accept(prim, b2.code)
	a.Phones = phones
	br := &blockReaders{Relay: prim.relay, entered: make(chan struct{}, 1)}
	a.Relay = br
	a.Confirm = func(context.Context, string) (bool, error) { finishAOH(t, aoh1); return true, nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := a.Run(ctx); done <- err }()
	select {
	case <-b2.done:
	case <-time.After(3 * time.Second):
		t.Fatal("AOH2 still waits while the old link's completion stalls")
	}
	if !errors.Is(b2.err, ErrRefused) {
		t.Fatalf("AOH2: %v", b2.err)
	}
	cancel()
	if err := <-done; !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("primary: %v", err)
	}
}

// TestAOHLinkOneForbiddenPhoneSkippedAsHubID: one phone refused as a
// reader among others is skipped as a hub's id. (Every phone refused with the
// zone itself refused: TestAOHLinkUnmanageableZoneFails.)
func TestAOHLinkOneForbiddenPhoneSkippedAsHubID(t *testing.T) {
	t.Run("one phone", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		ackedAtZoneStep(t, aoh, prim)
		ok, bad := newPhone(t, f, "phone-relay-r8c"), newPhone(t, f, "phone-relay-r8d")
		r := accept(prim, "")
		r.Phones = func() ([]Phone, error) { return []Phone{ok.phone, bad.phone}, nil }
		r.Relay = &forbidReaders{Relay: prim.relay, deny: map[string]bool{"phone-relay-r8d": true}}
		res, err := r.Run(t.Context())
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		if want := []PhoneSkip{{DeviceID: bad.phone.DeviceID, Reason: SkipHubID}}; !sameSkips(res.NoKey, want) {
			t.Fatalf("no key %+v", res.NoKey)
		}
		if !hasKeybox(t, prim, ok.phone.DeviceID) {
			t.Fatal("no keybox for the phone the relay took")
		}
	})
}

// TestAOHLinkPendingPhoneKeysAdvice: only a refused keybox gets the
// unlink advice, naming the phone; other failures only the retry.
func TestAOHLinkPendingPhoneKeysAdvice(t *testing.T) {
	t.Run("refused keybox", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		ackedAtZoneStep(t, aoh, prim)
		ph := newPhone(t, f, "phone-relay-r8e")
		ph.phone.Name = "Test iPhone"
		rr := &refusePhoneKeybox{Relay: prim.relay, phoneID: ph.phone.DeviceID}
		rr.on.Store(true)
		r := accept(prim, "")
		r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
		r.Relay = rr
		_, err := r.Run(t.Context())
		if !errors.Is(err, transport.ErrMailboxQuota) {
			t.Fatalf("resume: %v", err)
		}
		for _, want := range []string{"aoh accept --resume", "unlink", "Test iPhone", ph.phone.DeviceID} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%q misses %q", err, want)
			}
		}
	})
	t.Run("other failure", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		ackedAtZoneStep(t, aoh, prim)
		ph := newPhone(t, f, "phone-relay-r8f")
		r := accept(prim, "")
		r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
		r.Relay = &lostZone{Relay: prim.relay}
		_, err := r.Run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "aoh accept --resume") || strings.Contains(err.Error(), "unlink") {
			t.Fatalf("resume: %v", err)
		}
	})
}
