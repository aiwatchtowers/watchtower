package link

import (
	"testing"

	"watchtower/internal/hub/wire"
)

// withFacts is a hello edit naming the phone's model and app version.
func withFacts(model, version string) func(*wire.DeviceHello) {
	return func(h *wire.DeviceHello) { h.Device.Model, h.Device.AppVersion = model, version }
}

// TestARelinkKeepsGrantsAndRefreshesFacts: a phone linking again with a new
// code keeps the owner's grants, and its model and app version are the new
// hello's (#2865).
func TestARelinkKeepsGrantsAndRefreshesFacts(t *testing.T) {
	r := newRig(t)
	p := r.linkPhone(withFacts("iPhone 17", "0.30.0"))
	id := p.id.String()
	d, ok, err := r.st.Device(id)
	if err != nil || !ok || d.Model != "iPhone 17" || d.AppVersion != "0.30.0" {
		t.Fatalf("first link: model %q version %q (ok %v, %v)", d.Model, d.AppVersion, ok, err)
	}
	for _, g := range []Grant{GrantTyping, GrantPermissions, GrantStartSessions} {
		if err := r.c.Allow(id, g, true); err != nil {
			t.Fatalf("Allow %s: %v", g, err)
		}
	}
	r.handle(p, r.issue().Nonce, withFacts("iPhone 18 Pro", "0.31.0"))
	if err := r.c.Confirm(id, r.code(p), true); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	d, ok, err = r.st.Device(id)
	if err != nil || !ok {
		t.Fatalf("after the re-link: ok %v, %v", ok, err)
	}
	if !d.TypingAllowed || !d.PermissionsAllowed || !d.StartSessionsGranted {
		t.Fatalf("grants after the re-link: typing %v permissions %v start %v",
			d.TypingAllowed, d.PermissionsAllowed, d.StartSessionsGranted)
	}
	if d.Model != "iPhone 18 Pro" || d.AppVersion != "0.31.0" {
		t.Fatalf("facts after the re-link: model %q version %q", d.Model, d.AppVersion)
	}
}

// TestSASEventCarriesTypingRequested: the sas event of a hello that waits
// for the owner says whether the phone asks to type into sessions (#2865:
// the pairing sheet's first frame marks that request).
func TestSASEventCarriesTypingRequested(t *testing.T) {
	for _, want := range []bool{true, false} {
		r := newRig(t)
		p := newPhone(t)
		r.handle(p, r.issue().Nonce, func(h *wire.DeviceHello) { h.Device.TypingRequested = want })
		var sas *PairEvent
		for ev := range drain(r.c) {
			if ev.Kind == EventSAS {
				sas = &ev
			}
		}
		if sas == nil {
			t.Fatal("no sas event")
		}
		if sas.TypingRequested != want {
			t.Fatalf("TypingRequested = %v, want %v", sas.TypingRequested, want)
		}
	}
}
