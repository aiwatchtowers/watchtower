package hub

import (
	"crypto/ed25519"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// TestAOHRelayFollowsTheRunningHub: the runner's relay accessor is (nil,
// false) before the hub runs, the hub's transport and not admitted while it
// is paused for want of a paying phone, admitted once a phone pays, not
// admitted again when it pauses, and (nil, false) once Run returned.
func TestAOHRelayFollowsTheRunningHub(t *testing.T) {
	bubble(t, func(t *testing.T) {
		rel := &AOHRelay{}
		if tr, ok := rel.Get(); tr != nil || ok {
			t.Fatalf("before Run: (%v, %v)", tr, ok)
		}
		r := startRelayOnly(t, true, nil, false, func(o *Options) { o.AOHRelay = rel })
		r.waitState(StatePaused, ReasonNeedsRelay)
		if tr, ok := rel.Get(); tr != transport.Transport(r.ct) || ok {
			t.Fatalf("paused: (%v, %v), want the hub's transport, not admitted", tr, ok)
		}
		r.pairAndRun()
		if tr, ok := rel.Get(); tr != transport.Transport(r.ct) || !ok {
			t.Fatalf("running with a paying phone: (%v, %v)", tr, ok)
		}
		r.pauseNow()
		if _, ok := rel.Get(); ok {
			t.Fatal("paused again: still admitted")
		}
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if tr, ok := rel.Get(); tr != nil || ok {
			t.Fatalf("after Run returned: (%v, %v)", tr, ok)
		}
	})
}

// admissionFake is a relay transport that says whether it is admitted.
type admissionFake struct {
	*memfake.Fake
	vouched, admitted bool
}

func (f admissionFake) Vouched() bool                         { return f.vouched }
func (f admissionFake) Admitted() bool                        { return f.admitted }
func (admissionFake) LastAccountState() *relayv1.AccountState { return nil }

// TestAOHRelayAdmissionFailsClosed: each reason the hub is not admitted
// on the relay reads as not admitted; no relay is no transport.
func TestAOHRelayAdmissionFailsClosed(t *testing.T) {
	fake := memfake.New(transport.KindRelay, time.Now)
	cases := []struct {
		name         string
		tr           transport.Transport
		paused, unvc bool
		wantT, want  bool
	}{
		{name: "no relay"},
		{name: "admitted", tr: admissionFake{Fake: fake, vouched: true, admitted: true}, wantT: true, want: true},
		{name: "no paying phone in the account state", tr: admissionFake{Fake: fake, vouched: true}, wantT: true},
		{name: "paused (needs_relay)", tr: admissionFake{Fake: fake, vouched: true, admitted: true}, paused: true, wantT: true},
		{name: "unvouched", tr: admissionFake{Fake: fake, vouched: true, admitted: true}, unvc: true, wantT: true},
		{name: "a transport without admission, running", tr: fake, wantT: true, want: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &hubRuntime{sup: &supervisor{}, tr: c.tr, paused: c.paused, unvouched: c.unvc}
			tr, ok := h.aohRelay()
			if (tr != nil) != c.wantT || ok != c.want {
				t.Fatalf("got (%v, %v), want transport %v admitted %v", tr != nil, ok, c.wantT, c.want)
			}
		})
	}
	var nilRelay *AOHRelay
	if tr, ok := nilRelay.Get(); tr != nil || ok {
		t.Fatal("a nil AOHRelay lends a transport")
	}
}

// TestAOHRelayMembersAndPhoneKick: the key keeper's view of the hub is
// off before Run; once a phone pairs it carries the phone with its relay
// id, the hub's device keys (a copy the caller may zero) and its current
// key epoch, and the pairing kicked the runner; once Run returned it is
// off again.
func TestAOHRelayMembersAndPhoneKick(t *testing.T) {
	bubble(t, func(t *testing.T) {
		rel := &AOHRelay{}
		if _, ok, err := rel.Members(); ok || err != nil {
			t.Fatalf("before Run: ok %v, %v", ok, err)
		}
		var mu sync.Mutex
		kicks := 0
		rel.OnPhonesChanged(func() { mu.Lock(); kicks++; mu.Unlock() })
		r := startRelayOnly(t, true, nil, false, func(o *Options) { o.AOHRelay = rel })
		phone := r.pairAndRun()
		synctest.Wait()
		mu.Lock()
		if kicks == 0 {
			t.Error("pairing a phone did not kick the runner")
		}
		mu.Unlock()
		m, ok, err := rel.Members()
		if !ok || err != nil {
			t.Fatalf("running: ok %v, %v", ok, err)
		}
		if len(m.Phones) != 1 || m.Phones[0].DeviceID != phone.ID().String() || m.Phones[0].RelayID == "" || len(m.Phones[0].AgreementKey) == 0 {
			t.Fatalf("phones %+v", m.Phones)
		}
		if m.HubEpoch == 0 {
			t.Error("no hub key epoch")
		}
		again, _, _ := rel.Members()
		m.Identity.Zero()
		if len(again.Identity.Signing) != ed25519.PrivateKeySize || again.Identity.Agreement == nil || allZero(again.Identity.Signing) {
			t.Fatal("zeroing one copy reached the hub's keys")
		}
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := rel.Members(); ok {
			t.Fatal("after Run returned: still on")
		}
	})
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
