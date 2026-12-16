package link

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

type keySigner ed25519.PrivateKey

func (s keySigner) SignRelayAuth(msg []byte) ([]byte, error) {
	return ed25519.Sign(ed25519.PrivateKey(s), msg), nil
}

type oneKey peer.WorkspaceKey

func (k oneKey) Key(e uint32) (peer.WorkspaceKey, bool) {
	return peer.WorkspaceKey(k), e == k.Epoch
}

func removalState(t *testing.T) (State, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return State{WorkspaceLinkID: "wl-1", Role: RoleAOH, Primary: HostKeys{HubID: "prim"},
		AOH: HostKeys{HubID: "aoh-1"}, PrimaryRelayAuthKey: pub}, priv
}

// TestAOHForgedRemovalIgnored: only the primary's signed removal of this
// host from this link opens; a forged signature, another host's or another
// link's record, a renamed record and junk are all refused.
func TestAOHForgedRemovalIgnored(t *testing.T) {
	st, priv := removalState(t)
	k := peer.NewWorkspaceKey()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	rec, err := SealRemoval(k, st, at, keySigner(priv))
	if err != nil {
		t.Fatal(err)
	}
	if rec.WireName() != RemovalName("aoh-1") || rec.Zone() != transport.PeerZone("wl-1") {
		t.Fatalf("record %s/%s", rec.Zone(), rec.WireName())
	}
	got, err := OpenRemoval(oneKey(k), st, rec.Envelope())
	if err != nil {
		t.Fatalf("genuine removal: %v", err)
	}
	if got.AOH != "aoh-1" || got.WorkspaceLinkID != "wl-1" || !got.At.Equal(at) {
		t.Fatalf("removal %+v", got)
	}

	// Another key (a member that is not the primary) signs: the sealer refuses.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := SealRemoval(k, st, at, keySigner(other)); err == nil {
		t.Fatal("a removal signed by a key the link did not pin was sealed")
	}

	forge := func(t *testing.T, name string, w removalWire) []byte {
		t.Helper()
		plain, _ := json.Marshal(w)
		env, err := peer.Seal(k, name, plain)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	good := Removal{WorkspaceLinkID: "wl-1", AOH: "aoh-1", At: at}
	signed := func(r Removal, key ed25519.PrivateKey) removalWire {
		return removalWire{Removal: r, Sig: ed25519.Sign(key, r.signedBytes())}
	}
	cases := map[string][]byte{
		"forged signature": forge(t, RemovalName("aoh-1"), signed(good, other)),
		"no signature":     forge(t, RemovalName("aoh-1"), removalWire{Removal: good}),
		"another link": forge(t, RemovalName("aoh-1"),
			signed(Removal{WorkspaceLinkID: "wl-0", AOH: "aoh-1", At: at}, priv)),
		"another host": forge(t, RemovalName("aoh-1"),
			signed(Removal{WorkspaceLinkID: "wl-1", AOH: "aoh-2", At: at}, priv)),
		"tampered time": forge(t, RemovalName("aoh-1"),
			removalWire{Removal: Removal{WorkspaceLinkID: "wl-1", AOH: "aoh-1", At: at.Add(time.Hour)},
				Sig: signed(good, priv).Sig}),
		"renamed record": forge(t, RemovalName("aoh-2"), signed(good, priv)),
		"junk":           []byte("not a record"),
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := OpenRemoval(oneKey(k), st, env); !errors.Is(err, ErrBadRemoval) {
				t.Fatalf("got %v, want ErrBadRemoval", err)
			}
		})
	}
	// A key this host does not hold: not opened, not trusted.
	if _, err := OpenRemoval(oneKey(peer.NewWorkspaceKey()), st, rec.Envelope()); !errors.Is(err, ErrBadRemoval) {
		t.Fatalf("unknown key: %v", err)
	}
}
