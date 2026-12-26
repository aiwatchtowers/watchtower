package secure

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/chacha20poly1305"
)

func peerTestKey() ([]byte, ID) {
	key := bytes.Repeat([]byte{0x42}, 32)
	id, _ := ParseID("00112233-4455-6677-8899-AABBCCDDEEFF")
	return key, id
}

func TestPeerSealOpenRoundTrip(t *testing.T) {
	key, id := peerTestKey()
	sealed, err := SealPeer(key, id, 7, "jr/b/h/1/none", []byte("rows"), nil)
	if err != nil {
		t.Fatal(err)
	}
	h, err := ParsePeerHeader(sealed)
	if err != nil || h.Epoch != 7 || h.KeyID != id {
		t.Fatalf("header %+v, %v", h, err)
	}
	plain, err := OpenPeer(key, "jr/b/h/1/none", sealed)
	if err != nil || string(plain) != "rows" {
		t.Fatalf("open: %q, %v", plain, err)
	}
	again, err := SealPeer(key, id, 7, "jr/b/h/1/none", []byte("rows"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(again, sealed) {
		t.Fatal("two seals of the same record are byte-equal: the nonce is not fresh")
	}
}

func TestPeerOpenRefusesMovedOrFlipped(t *testing.T) {
	key, id := peerTestKey()
	sealed, err := SealPeer(key, id, 1, "config", []byte("x"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPeer(key, "lease", sealed); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("renamed: %v", err)
	}
	for i := range sealed {
		if i < len(peerMagic)+1 { // magic and version are refused before the AEAD
			continue
		}
		bad := bytes.Clone(sealed)
		bad[i] ^= 1
		if _, err := OpenPeer(key, "config", bad); !errors.Is(err, ErrAuthenticationFailed) {
			t.Fatalf("byte %d flipped: %v", i, err)
		}
	}
	other := bytes.Repeat([]byte{0x43}, 32)
	if _, err := OpenPeer(other, "config", sealed); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("other key: %v", err)
	}
}

func TestPeerMalformed(t *testing.T) {
	key, id := peerTestKey()
	sealed, _ := SealPeer(key, id, 1, "config", nil, nil)
	cases := map[string][]byte{
		"empty":       nil,
		"short":       sealed[:PeerOverhead-1],
		"bad magic":   append([]byte("XXX"), sealed[3:]...),
		"bad version": append(append([]byte(peerMagic), 9), sealed[len(peerMagic)+1:]...),
		"oversized":   make([]byte, MaxEnvelopeBytes+1),
	}
	for name, b := range cases {
		if _, err := ParsePeerHeader(b); !errors.Is(err, errPeerMalformed) {
			t.Errorf("%s header: %v", name, err)
		}
		if _, err := OpenPeer(key, "config", b); !errors.Is(err, errPeerMalformed) {
			t.Errorf("%s open: %v", name, err)
		}
	}
}

func TestPeerSealRefusesBadInput(t *testing.T) {
	key, id := peerTestKey()
	if _, err := SealPeer(key[:31], id, 1, "config", nil, nil); err == nil {
		t.Error("short key sealed")
	}
	if _, err := SealPeer(key, id, 1, "", nil, nil); err == nil {
		t.Error("empty name sealed")
	}
	if _, err := SealPeer(key, id, 1, strings.Repeat("n", maxPeerNameBytes+1), nil, nil); err == nil {
		t.Error("long name sealed")
	}
	if _, err := SealPeer(key, id, 1, "bad\xff", nil, nil); err == nil {
		t.Error("non-UTF-8 name sealed")
	}
	if _, err := SealPeer(key, id, 1, "config", make([]byte, MaxEnvelopeBytes), nil); !errors.Is(err, ErrOversized) {
		t.Errorf("oversized: %v", err)
	}
	if _, err := SealPeer(key, id, 1, "config", nil, make([]byte, 5)); !errors.Is(err, ErrLengthMismatch) {
		t.Errorf("short nonce: %v", err)
	}
	zero := make([]byte, 32)
	if _, err := SealPeer(zero, id, 1, "config", []byte("p"), nil); err == nil {
		t.Error("all-zero key sealed")
	}
	if _, err := SealPeerRecord("peer/ws", "config", zero, id, 1, []byte("p")); err == nil {
		t.Error("all-zero key sealed a Record")
	}
}

// TestPeerRecordIsSealedOnlyFromSealPeer: the transport's red line — a peer
// Record exists only for bytes SealPeerRecord sealed itself, in a peer zone.
func TestPeerRecordIsSealedOnlyFromSealPeer(t *testing.T) {
	key, id := peerTestKey()
	r, err := SealPeerRecord("peer/ws", "lease", key, id, 3, []byte("holder"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Sealed() || r.Zone() != "peer/ws" || r.WireName() != "lease" || r.AssetPath() != "" {
		t.Fatalf("record %+v", r)
	}
	plain, err := OpenPeer(key, "lease", r.Envelope())
	if err != nil || string(plain) != "holder" {
		t.Fatalf("open: %q, %v", plain, err)
	}
	for _, zone := range []string{"", "data/hub", "relay/hub/phone", "peer/"} {
		if _, err := SealPeerRecord(zone, "lease", key, id, 3, nil); err == nil {
			t.Errorf("zone %q: sealed", zone)
		}
	}
}

// TestPeerConstructionFromPrimitives rebuilds a sealed record from the
// documented steps alone, so the layout comment is what the code does.
func TestPeerConstructionFromPrimitives(t *testing.T) {
	key, id := peerTestKey()
	nonce := bytes.Repeat([]byte{0xa5}, 24)
	name, plain := "jr/b/h/1/none", []byte("rows")
	sealed, err := SealPeer(key, id, 0x01020304, name, plain, nonce)
	if err != nil {
		t.Fatal(err)
	}
	header := append([]byte("WTP\x01\x01\x02\x03\x04"), id[:]...)
	header = append(header, nonce...)
	if !bytes.Equal(sealed[:len(header)], header) {
		t.Fatalf("header %x", sealed[:48])
	}
	rk, err := hkdf.Key(sha256.New, key, nonce, "wt/peer/record/v1", 32)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := chacha20poly1305.New(rk)
	if err != nil {
		t.Fatal(err)
	}
	aad := append(bytes.Clone(header), "wt/peer/name/v1"...)
	aad = append(aad, 0, byte(len(name)))
	aad = append(aad, name...)
	want := aead.Seal(bytes.Clone(header), make([]byte, 12), plain, aad)
	if !bytes.Equal(sealed, want) {
		t.Fatal("SealPeer differs from its documented construction")
	}
}
