package peer

import (
	"bytes"
	"encoding/hex"
	"errors"
	"regexp"
	"testing"

	"watchtower/internal/hub/secure"
)

// ring is a KeyRing over a fixed set of keys.
type ring map[uint32]WorkspaceKey

func (r ring) Key(epoch uint32) (WorkspaceKey, bool) { k, ok := r[epoch]; return k, ok }

func TestAOHAcctTagChangesWithGeneration(t *testing.T) {
	k := NewWorkspaceKey()
	other := NewWorkspaceKey()
	tag := AcctTag(k, "google:owner@example.com", 1)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(tag) {
		t.Fatalf("tag %q is not 16 bytes of lowercase hex", tag)
	}
	if AcctTag(k, "google:owner@example.com", 1) != tag {
		t.Fatal("the tag is not stable for the same input")
	}
	for what, got := range map[string]string{
		"next generation": AcctTag(k, "google:owner@example.com", 2),
		"other account":   AcctTag(k, "google:other@example.com", 1),
		"other workspace": AcctTag(other, "google:owner@example.com", 1),
		// Unambiguous encoding: the account key's end and the generation never run together.
		"shifted boundary": AcctTag(k, "google:owner@example.com1", 0),
	} {
		if got == tag {
			t.Errorf("%s: same tag", what)
		}
	}
	if !isAcctTag(tag) {
		t.Fatal("ParseJournalName would refuse the tag")
	}
}

// The id tag names an account whatever its generation, per epoch, and
// never coincides with its acct_tag (its own label).
func TestAOHAcctIDTagIgnoresGeneration(t *testing.T) {
	k := NewWorkspaceKey()
	other := NewWorkspaceKey()
	id := AcctIDTag(k, "google:owner@example.com")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("id tag %q is not 16 bytes of lowercase hex", id)
	}
	if AcctIDTag(k, "google:owner@example.com") != id {
		t.Fatal("the id tag is not stable for the same input")
	}
	for what, got := range map[string]string{
		"other account":   AcctIDTag(k, "google:other@example.com"),
		"other workspace": AcctIDTag(other, "google:owner@example.com"),
		"acct_tag gen 0":  AcctTag(k, "google:owner@example.com", 0),
		"acct_tag gen 1":  AcctTag(k, "google:owner@example.com", 1),
	} {
		if got == id {
			t.Errorf("%s: same tag", what)
		}
	}
	if bytes.HasPrefix(k.Secret[:], mustHex(t, id)) {
		t.Fatal("the id tag is the workspace secret")
	}
}

func TestAOHSealBindsName(t *testing.T) {
	k := NewWorkspaceKey()
	keys := ring{k.Epoch: k}
	name := JournalName(baseline, piHost, 1, NoAccountTag)
	sealed, err := Seal(k, name, []byte(`{"rows":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Open(keys, name, sealed)
	if err != nil || string(plain) != `{"rows":[]}` {
		t.Fatalf("open: %q, %v", plain, err)
	}

	renamed := JournalName(baseline, macHost, 1, NoAccountTag)
	if _, err := Open(keys, renamed, sealed); !errors.Is(err, ErrTampered) {
		t.Fatalf("renamed record: %v, want ErrTampered", err)
	}
	// The epoch is in the header in clear; every byte after it (key id,
	// nonce, ciphertext, tag) is bound.
	for _, i := range []int{9, 30, len(sealed) - 20, len(sealed) - 1} {
		bad := bytes.Clone(sealed)
		bad[i] ^= 0x80
		_, err := Open(keys, name, bad)
		if !errors.Is(err, ErrTampered) && !errors.Is(err, ErrUnknownEpoch) {
			t.Fatalf("byte %d flipped: %v", i, err)
		}
		if errors.Is(err, ErrUnknownEpoch) && i >= 25 {
			t.Fatalf("byte %d flipped reads as an unknown epoch: %v", i, err)
		}
	}
	// A flipped epoch byte names an epoch the ring lacks.
	bad := bytes.Clone(sealed)
	bad[7] ^= 1
	if _, err := Open(keys, name, bad); !errors.Is(err, ErrUnknownEpoch) {
		t.Fatalf("epoch flipped: %v", err)
	}
	// Under an epoch the ring has, but another key's id: never opens.
	if _, err := Open(ring{k.Epoch: NewWorkspaceKey()}, name, sealed); !errors.Is(err, ErrUnknownEpoch) {
		t.Fatalf("other key of the same epoch: %v", err)
	}
	for what, b := range map[string][]byte{"empty": nil, "truncated": sealed[:10], "garbage": bytes.Repeat([]byte{1}, 200)} {
		if _, err := Open(keys, name, b); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v, want ErrMalformed", what, err)
		}
	}
	if _, err := Seal(k, "", nil); err == nil {
		t.Fatal("empty name sealed")
	}
}

func TestAOHKeyRingRotation(t *testing.T) {
	ks := newTestStore(t)
	k1, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	old, err := Seal(k1, LeaseName, []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	k2, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if k2.Epoch != k1.Epoch+1 || k2.Secret == k1.Secret || k2.ID == k1.ID {
		t.Fatalf("rotation: %d→%d", k1.Epoch, k2.Epoch)
	}
	cur, ok := ks.Current()
	if !ok || cur.Epoch != k2.Epoch {
		t.Fatalf("current epoch %d, want %d", cur.Epoch, k2.Epoch)
	}
	fresh, err := Seal(cur, LeaseName, []byte("v2"))
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := SealedEpoch(fresh); e != k2.Epoch {
		t.Fatalf("new seal under epoch %d, want %d", e, k2.Epoch)
	}
	if p, err := Open(ks, LeaseName, old); err != nil || string(p) != "v1" {
		t.Fatalf("old epoch while in the ring: %q, %v", p, err)
	}
	if err := ks.Drop(t.Context(), k1.Epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ks, LeaseName, old); !errors.Is(err, ErrUnknownEpoch) {
		t.Fatalf("dropped epoch: %v, want ErrUnknownEpoch", err)
	}
	if p, err := Open(ks, LeaseName, fresh); err != nil || string(p) != "v2" {
		t.Fatalf("current epoch: %q, %v", p, err)
	}
	if err := ks.Drop(t.Context(), k2.Epoch); err == nil {
		t.Fatal("the current epoch was dropped")
	}
}

func TestSealRecordIsASealedPeerRecord(t *testing.T) {
	k := NewWorkspaceKey()
	r, err := SealRecord(k, "peer/ws-1", ConfigName, []byte("cfg"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Sealed() || r.WireName() != ConfigName || r.Zone() != "peer/ws-1" {
		t.Fatalf("record: sealed=%v name=%q zone=%q", r.Sealed(), r.WireName(), r.Zone())
	}
	if p, err := Open(ring{k.Epoch: k}, ConfigName, r.Envelope()); err != nil || string(p) != "cfg" {
		t.Fatalf("open: %q, %v", p, err)
	}
	if _, err := SealRecord(k, "data/hub", ConfigName, nil); err == nil {
		t.Fatal("a peer record went to a data zone")
	}
}

func FuzzOpen(f *testing.F) {
	k := WorkspaceKey{ID: "00112233-4455-6677-8899-AABBCCDDEEFF", Epoch: 1, Secret: [32]byte{7}}
	// A fixed nonce: every fuzz worker re-runs this setup and must hold the
	// same genuine record as the coordinator's seed.
	id, _ := k.keyID()
	sealed, err := secure.SealPeer(k.Secret[:], id, k.Epoch, LeaseName, []byte("holder"), bytes.Repeat([]byte{9}, 24))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(LeaseName, bytes.Clone(sealed))
	f.Add("", []byte{})
	f.Add(ConfigName, bytes.Clone(sealed[:secure.PeerOverhead]))
	keys := ring{1: k}
	f.Fuzz(func(t *testing.T, name string, b []byte) {
		plain, err := Open(keys, name, b)
		if err != nil {
			if !errors.Is(err, ErrTampered) && !errors.Is(err, ErrUnknownEpoch) && !errors.Is(err, ErrMalformed) {
				t.Fatalf("unclassified error: %v", err)
			}
			return
		}
		// Only the one genuine record opens, under its own name.
		if name != LeaseName || !bytes.Equal(b, sealed) || string(plain) != "holder" {
			t.Fatalf("forged record opened: name %q", name)
		}
	})
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A key without a secret never seals: an all-zero workspace key would hide
// nothing from anyone.
func TestAOHSealRefusesZeroKey(t *testing.T) {
	k := NewWorkspaceKey()
	k.Secret = [32]byte{}
	if _, err := Seal(k, "config", []byte("p")); err == nil {
		t.Error("Seal took an all-zero key")
	}
	if _, err := SealRecord(k, "peer/ws", "config", []byte("p")); err == nil {
		t.Error("SealRecord took an all-zero key")
	}
}
