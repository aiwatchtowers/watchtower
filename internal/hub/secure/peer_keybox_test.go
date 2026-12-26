package secure

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
)

func TestPeerKeyboxRoundTrip(t *testing.T) {
	sigPub, sig, _ := ed25519.GenerateKey(rand.Reader)
	kx, _ := ecdh.X25519().GenerateKey(rand.Reader)
	hub := DeviceID(sigPub)
	member, _ := ParseID("00112233-4455-6677-8899-AABBCCDDEEFF")
	const name = "kb/00112233-4455-6677-8899-AABBCCDDEEFF/3"

	rec, err := SealPeerKeybox("peer/ws", name, kx.PublicKey(), hub, member, 3, []byte("key"), sig)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Sealed() || rec.Zone() != "peer/ws" || rec.WireName() != name {
		t.Fatalf("record %q %q sealed=%v", rec.Zone(), rec.WireName(), rec.Sealed())
	}
	epoch, plain, err := OpenPeerKeybox(name, rec.Envelope(), kx, hub, member, sigPub)
	if err != nil || epoch != 3 || string(plain) != "key" {
		t.Fatalf("open: epoch %d %q %v", epoch, plain, err)
	}

	if _, _, err := OpenPeerKeybox(name+"x", rec.Envelope(), kx, hub, member, sigPub); err == nil {
		t.Fatal("a keybox moved to another name opened")
	}
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, _, err := OpenPeerKeybox(name, rec.Envelope(), kx, hub, member, otherPub); err == nil {
		t.Fatal("a keybox opened under another sender's key")
	}
	other, _ := ecdh.X25519().GenerateKey(rand.Reader)
	if _, _, err := OpenPeerKeybox(name, rec.Envelope(), other, hub, member, sigPub); err == nil {
		t.Fatal("a keybox opened with another member's key")
	}
	if _, _, err := OpenPeerKeybox(name, rec.Envelope(), kx, hub, hub, sigPub); err == nil {
		t.Fatal("a keybox opened for another member id")
	}
	if _, err := SealPeerKeybox("data/x", name, kx.PublicKey(), hub, member, 3, []byte("key"), sig); err == nil {
		t.Fatal("a peer keybox sealed for a non-peer zone")
	}
	if _, err := SealPeerKeybox("peer/ws", name, kx.PublicKey(), hub, member, 3, []byte("key"), nil); !errors.Is(err, ErrSignatureRequired) {
		t.Fatalf("no signer: %v", err)
	}
}
