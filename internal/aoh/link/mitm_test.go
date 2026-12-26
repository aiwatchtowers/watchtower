package link

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// rewriteRelay is one host's relay view whose Changes answers pass through
// edit: the relay, or whoever holds it, changing what that host reads.
type rewriteRelay struct {
	Relay
	edit func(zone string, b *transport.Batch)
}

func (r *rewriteRelay) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	b, err := r.Relay.Changes(ctx, zone, since)
	if err == nil && r.edit != nil {
		r.edit(zone, &b)
	}
	return b, err
}

// sealRV seals v as a rendezvous record of code c, as either host would.
func sealRV(t *testing.T, c linkCode, name string, v any) transport.Stored {
	t.Helper()
	plain, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	key, keyID := c.rendezvousKey()
	zone := transport.PeerZone(c.rendezvous)
	rec, err := secure.SealPeerRecord(zone, name, key, keyID, rendezvousEpoch, plain)
	if err != nil {
		t.Fatal(err)
	}
	return transport.Stored{Zone: zone, Name: name, Envelope: rec.Envelope()}
}

// openRV opens a rendezvous record of code c into a field map.
func openRV(t *testing.T, c linkCode, st transport.Stored) map[string]json.RawMessage {
	t.Helper()
	key, _ := c.rendezvousKey()
	plain, err := secure.OpenPeer(key, st.Name, st.Envelope)
	if err != nil {
		t.Fatalf("open %s: %v", st.Name, err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(plain, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func decodeFields[T any](t *testing.T, m map[string]json.RawMessage) T {
	t.Helper()
	b, _ := json.Marshal(m)
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// attacker holds the relay and a leaked link code. To the AOH it plays the
// primary with its own keys; to the primary it passes the AOH's hello with
// a confirm nonce ground until the primary's SAS equals the AOH's.
type attacker struct {
	t    *testing.T
	f    *memfake.Fake
	id   identity.Identity
	view *memfake.Fake
	code codeBox

	mu       sync.Mutex
	realPrim *hello
	realAOH  map[string]json.RawMessage
	injected bool
}

func newAttacker(t *testing.T, f *memfake.Fake) *attacker {
	t.Helper()
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	v := f.As(identity.RelayDeviceID(id.RelayAuth.Public().(ed25519.PublicKey)))
	drain(t, v)
	return &attacker{t: t, f: f, id: id, view: v}
}

func (a *attacker) hello() hello {
	return helloOf(Host{Identity: a.id, RelayID: identity.RelayDeviceID(a.id.RelayAuth.Public().(ed25519.PublicKey))})
}

func (a *attacker) learn(b *transport.Batch) {
	for _, st := range b.Changed {
		switch st.Name {
		case nameHelloPrimary:
			if a.realPrim == nil {
				h := decodeFields[hello](a.t, openRV(a.t, a.code.get(), st))
				a.realPrim = &h
			}
		case nameHelloAOH:
			a.realAOH = openRV(a.t, a.code.get(), st)
		}
	}
}

// aohView is what the AOH reads: the attacker's hello for the primary's,
// and once the primary confirmed, the attacker's confirmation and invite.
func (a *attacker) aohView(zone string, b *transport.Batch) {
	if zone != transport.PeerZone(a.code.get().rendezvous) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.learn(b)
	for i, st := range b.Changed {
		switch st.Name {
		case nameHelloPrimary:
			b.Changed[i] = sealRV(a.t, a.code.get(), nameHelloPrimary, a.hello())
		case nameConfirmPrimary:
			if a.realAOH == nil {
				continue
			}
			s := &session{code: a.code.get(), prim: a.hello(), aoh: decodeFields[hello](a.t, a.realAOH)}
			if err := s.agree(); err != nil {
				a.t.Errorf("attacker agree: %v", err)
				return
			}
			msg := confirmMessage(RolePrimary, s.transcript)
			b.Changed[i] = sealRV(a.t, a.code.get(), nameConfirmPrimary, confirmation{OK: true,
				Sig: ed25519.Sign(a.id.Signing, msg), RelaySig: ed25519.Sign(a.id.RelayAuth, msg)})
			if !a.injected {
				a.injected = true
				b.Changed = append(b.Changed, sealRV(a.t, a.code.get(), nameInvite, a.ownZone(s)))
			}
		}
	}
}

// ownZone opens the attacker's workspace zone with a keybox for the AOH and
// returns the signed invite to it.
func (a *attacker) ownZone(s *session) invite {
	ctx := a.t.Context()
	ws := newID().String()
	zone := transport.PeerZone(ws)
	if err := a.view.CreatePeerZone(ctx, zone); err != nil {
		a.t.Fatal(err)
	}
	tok, _, err := a.view.InvitePeerHost(ctx, zone)
	if err != nil {
		a.t.Fatal(err)
	}
	k := peer.NewWorkspaceKey()
	payload, _ := peer.EncodeKeyPayload(k)
	kx, _ := s.aoh.check()
	me := secure.DeviceID(a.id.Signing.Public().(ed25519.PublicKey))
	rec, err := secure.SealPeerKeybox(zone, peer.KeyboxName(a.code.get().aohHub.String(), k.Epoch), kx, me, a.code.get().aohHub, k.Epoch, payload, a.id.Signing)
	if err != nil {
		a.t.Fatal(err)
	}
	if _, err := a.view.Save(ctx, []transport.SaveItem{{Record: rec}}); err != nil {
		a.t.Fatal(err)
	}
	inv := invite{WorkspaceLinkID: ws, Token: tok}
	inv.Sig = ed25519.Sign(a.id.Signing, inviteMessage(s.transcript, inv))
	return inv
}

// primView is what the primary reads: the AOH's hello with a confirm nonce
// ground so that its SAS equals the one the AOH shows.
func (a *attacker) primView(zone string, b *transport.Batch) {
	if zone != transport.PeerZone(a.code.get().rendezvous) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.learn(b)
	for i, st := range b.Changed {
		if st.Name != nameHelloAOH || a.realPrim == nil {
			continue
		}
		genuine := decodeFields[hello](a.t, a.realAOH)
		aohKX, _ := genuine.check()
		atk := a.hello()
		atkKX, _ := atk.check()
		primKX, _ := a.realPrim.check()
		lc := a.code.get()
		want := secure.SAS(lc.aohHub, lc.nonce[:], genuine.SigningKey, aohKX, atk.SigningKey, atkKX, genuine.ConfirmNonce)
		for {
			n := randomNonce()
			if secure.SAS(lc.aohHub, lc.nonce[:], genuine.SigningKey, aohKX, a.realPrim.SigningKey, primKX, n) == want {
				m := map[string]json.RawMessage{}
				for k, v := range a.realAOH {
					m[k] = v
				}
				m["confirm_nonce"], _ = json.Marshal(n)
				b.Changed[i] = sealRV(a.t, a.code.get(), nameHelloAOH, m)
				break
			}
		}
	}
}

// TestAOHLinkRelayMITMWithLeakedCode: someone holding the relay and the
// code swaps the hellos so that both hosts show the same four digits. The
// owner compares them and says yes on both; still neither host links, and
// the AOH pins nothing.
func TestAOHLinkRelayMITMWithLeakedCode(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	atk := newAttacker(t, f)
	aoh.relay = &rewriteRelay{Relay: aoh.relay, edit: atk.aohView}
	prim.relay = &rewriteRelay{Relay: prim.relay, edit: atk.primView}

	// The owner: says yes on the AOH only when the primary shows the same
	// code; the primary's answer is yes.
	primSAS := make(chan string, 1)
	primEnded := make(chan struct{})
	o := runOpts{
		code: func(c string) string {
			lc, err := parseCode(c)
			if err != nil {
				t.Fatal(err)
			}
			atk.code.set(lc)
			return c
		},
		primConfirm: func(_ context.Context, sas string) (bool, error) { primSAS <- sas; return true, nil },
		aohConfirm: func(ctx context.Context, sas string) (bool, error) {
			select {
			case got := <-primSAS:
				return got == sas, nil
			case <-primEnded:
				return false, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		},
		afterAccept: func() { close(primEnded) },
	}
	r := linkOnce(t, aoh, prim, o)
	if !errors.Is(r.prErr, ErrRefused) {
		t.Fatalf("primary: %v", r.prErr)
	}
	if r.primSAS != "" {
		t.Fatal("the primary showed a code for a hello its AOH never signed")
	}
	if r.aohErr == nil {
		t.Fatal("the AOH linked to the attacker")
	}
	assertNotLinked(t, aoh, prim)
	if ks, err := peer.OpenKeyStore(aoh.dir); err != nil {
		t.Fatal(err)
	} else if _, ok := ks.Current(); ok {
		t.Fatal("the AOH took a workspace key from the attacker")
	}
}

// tamperRV changes one field of one rendezvous record as a host reads it.
func tamperRV(t *testing.T, code *codeBox, name, field string, change func(json.RawMessage) json.RawMessage) func(string, *transport.Batch) {
	return func(zone string, b *transport.Batch) {
		if zone != transport.PeerZone(code.get().rendezvous) {
			return
		}
		for i, st := range b.Changed {
			if st.Name != name {
				continue
			}
			m := openRV(t, code.get(), st)
			if _, ok := m[field]; !ok {
				continue // a refusal carries no signature
			}
			m[field] = change(m[field])
			b.Changed[i] = sealRV(t, code.get(), name, m)
		}
	}
}

func flipBytes(raw json.RawMessage) json.RawMessage {
	var b []byte
	_ = json.Unmarshal(raw, &b)
	b[0] ^= 1
	out, _ := json.Marshal(b)
	return out
}

// TestAOHLinkTamperedSignaturesRefused: each signed record of the link,
// changed on the relay, ends the link on the host that reads it, though the
// owner confirmed the same code on both.
func TestAOHLinkTamperedSignaturesRefused(t *testing.T) {
	cases := []struct {
		name, record, field string
		onAOH               bool // the AOH reads the tampered record
		change              func(json.RawMessage) json.RawMessage
	}{
		{"primary confirmation sig", nameConfirmPrimary, "sig", true, flipBytes},
		{"primary confirmation relay sig", nameConfirmPrimary, "relay_sig", true, flipBytes},
		{"AOH confirmation sig", nameConfirmAOH, "sig", false, flipBytes},
		{"invite sig", nameInvite, "sig", true, flipBytes},
		{"invite of another zone", nameInvite, "workspace_link_id", true, func(json.RawMessage) json.RawMessage {
			b, _ := json.Marshal(newID().String())
			return b
		}},
		// The relay id is in neither SAS: both owners see the same code and
		// say yes over different transcripts.
		{"both yes over different transcripts", nameHelloPrimary, "relay_id", true, func(json.RawMessage) json.RawMessage {
			return json.RawMessage(`"someone-else"`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := memfake.New(transport.KindRelay, nil)
			aoh, prim := newHost(t, f), newHost(t, f)
			code := &codeBox{}
			edit := tamperRV(t, code, tc.record, tc.field, tc.change)
			if tc.onAOH {
				aoh.relay = &rewriteRelay{Relay: aoh.relay, edit: edit}
			} else {
				prim.relay = &rewriteRelay{Relay: prim.relay, edit: edit}
			}
			o := yes()
			o.code = func(c string) string {
				lc, err := parseCode(c)
				if err != nil {
					t.Fatal(err)
				}
				code.set(lc)
				return c
			}
			r := linkOnce(t, aoh, prim, o)
			reader := r.prErr
			if tc.onAOH {
				reader = r.aohErr
			}
			if !errors.Is(reader, ErrRefused) {
				t.Fatalf("the host reading the changed record: %v (aoh %v, primary %v)", reader, r.aohErr, r.prErr)
			}
			assertNotLinked(t, aoh)
			if ps, ok, _ := Load(prim.dir); ok && ps.Linking == "" {
				t.Fatal("the primary finished a link the AOH refused")
			}
		})
	}
}

// codeBox is the link code the test learns once the AOH shows it, read by
// the relay rewriters on the hosts' goroutines.
type codeBox struct {
	mu sync.Mutex
	c  linkCode
}

func (b *codeBox) set(c linkCode) { b.mu.Lock(); b.c = c; b.mu.Unlock() }

func (b *codeBox) get() linkCode { b.mu.Lock(); defer b.mu.Unlock(); return b.c }
