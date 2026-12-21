package link

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// refusePhoneKeybox refuses, while on, the keybox of one phone item by item
// (the rest of the batch is written), as a relay over quota would.
type refusePhoneKeybox struct {
	Relay
	phoneID string
	on      atomic.Bool
}

func (r *refusePhoneKeybox) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if !r.on.Load() {
		return r.Relay.Save(ctx, items)
	}
	outs := make([]transport.Outcome, len(items))
	var keep []transport.SaveItem
	var idx []int
	for i, it := range items {
		if strings.HasPrefix(it.Record.WireName(), peer.KeyboxPrefix+r.phoneID+"/") {
			outs[i] = transport.Outcome{Refused: transport.ErrMailboxQuota}
			continue
		}
		keep, idx = append(keep, it), append(idx, i)
	}
	o, err := r.Relay.Save(ctx, keep)
	if err != nil {
		return nil, err
	}
	for j, i := range idx {
		outs[i] = o[j]
	}
	return outs, nil
}

// hasKeybox reports whether the link's zone holds member's keybox for the
// primary's KeyOutEpoch.
func hasKeybox(t *testing.T, prim testHost, member string) bool {
	t.Helper()
	ps, _, err := Load(prim.dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := prim.relay.Changes(t.Context(), transport.PeerZone(ps.WorkspaceLinkID), 0)
	if err != nil {
		t.Fatal(err)
	}
	name := peer.KeyboxName(member, ps.KeyOutEpoch)
	for _, s := range b.Changed {
		if s.Name == name {
			return true
		}
	}
	return false
}

// TestAOHLinkAckedResumeWritesPhoneKeyboxes: the AOH's joined proves only
// its own keybox; a resume of an acked link still writes the phones'.
func TestAOHLinkAckedResumeWritesPhoneKeyboxes(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ph := newPhone(t, f, "phone-relay-r6")
	phones := func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	b := startAOH(t, aoh, nil)
	a := accept(prim, b.code)
	a.Phones = phones
	rr := &refusePhoneKeybox{Relay: prim.relay, phoneID: ph.phone.DeviceID}
	rr.on.Store(true)
	a.Relay = rr
	if _, err := a.Run(t.Context()); !errors.Is(err, transport.ErrMailboxQuota) {
		t.Fatalf("first run: %v", err)
	}
	b.wait(t) // its own keybox was written: the AOH links and acks
	if b.err != nil {
		t.Fatalf("aoh: %v", b.err)
	}
	r := accept(prim, "")
	r.Phones = phones
	r.Relay = rr // still over quota: the link stays pending, nothing lost
	if _, err := r.Run(t.Context()); !errors.Is(err, transport.ErrMailboxQuota) {
		t.Fatalf("resume over quota: %v", err)
	}
	if ps, _, _ := Load(prim.dir); ps.Linking == "" {
		t.Fatal("a resume whose phone keybox was refused marked the link done")
	}
	rr.on.Store(false)
	res, err := r.Run(t.Context())
	if err != nil || len(res.NoKey) != 0 {
		t.Fatalf("resume: %v %+v", err, res.NoKey)
	}
	assertDone(t, prim, aoh)
	if !hasKeybox(t, prim, ph.phone.DeviceID) {
		t.Fatal("the acked resume wrote no keybox for the phone")
	}
}

// TestAOHLinkAckedSameAOHRerunKeysNewPhone: a re-run with the same AOH
// that the AOH acked before the primary's crash still makes a phone linked
// since the previous run a reader with a keybox.
func TestAOHLinkAckedSameAOHRerunKeysNewPhone(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ackedAtZoneStep(t, aoh, prim)
	ph := newPhone(t, f, "phone-relay-r6b")
	r := accept(prim, "")
	r.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	if _, err := r.Run(t.Context()); err != nil {
		t.Fatalf("resume: %v", err)
	}
	assertDone(t, prim, aoh)
	if !hasKeybox(t, prim, ph.phone.DeviceID) {
		t.Fatal("the phone linked since the previous run got no keybox")
	}
	if n := epochs(t, prim); n != 1 {
		t.Fatalf("%d epochs: the acked resume rotated", n)
	}
}

// TestAOHLinkAckedResumeReportsNoKey: the phones left without a key are
// known again on an acked resume after a crash between the keyboxes and
// the stepAck save (the list was never saved).
func TestAOHLinkAckedResumeReportsNoKey(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	ck := newPhone(t, f, "phone-relay-r6c").phone
	ck.RelayID = "" // CloudKit only
	phones := func() ([]Phone, error) { return []Phone{ck}, nil }
	b := startAOH(t, aoh, nil)
	a := accept(prim, b.code)
	a.Phones = phones
	var crash error
	a.hook, crash = crashAt(stepDelivered, nil)
	if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
		t.Fatalf("first run: %v", err)
	}
	b.wait(t)
	if b.err != nil {
		t.Fatalf("aoh: %v", b.err)
	}
	r := accept(prim, "")
	r.Phones = phones
	r.AckWait = 300 * time.Millisecond
	res, err := r.Run(t.Context())
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if want := []PhoneSkip{{DeviceID: ck.DeviceID, Reason: SkipNeedsRelay}}; !sameSkips(res.NoKey, want) {
		t.Fatalf("no key after the resume: %+v", res.NoKey)
	}
}

// TestAOHLinkStartOverRefusalKeysPhones: a start-over refused because the
// unfinished link's AOH already confirmed it completes that link with the
// phones' readers and keyboxes too.
func TestAOHLinkStartOverRefusalKeysPhones(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	ackedAtZoneStep(t, aoh1, prim)
	ph := newPhone(t, f, "phone-relay-r6d")
	b2 := startAOH(t, aoh2, nil)
	a := accept(prim, b2.code)
	a.Phones = func() ([]Phone, error) { return []Phone{ph.phone}, nil }
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("code from AOH2: %v", err)
	}
	assertDone(t, prim, aoh1)
	if !hasKeybox(t, prim, ph.phone.DeviceID) {
		t.Fatal("the refusal completed the link without the phone's keybox")
	}
}
