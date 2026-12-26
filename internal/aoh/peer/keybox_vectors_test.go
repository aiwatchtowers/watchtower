package peer

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/hub/secure"
)

// keyboxVectors pins the peer keybox (§6.5) for the Kit's KeyboxReader:
// fixed hub and phone keys, and keyboxes Go sealed once (HPKE draws an
// ephemeral key, so the bytes are kept, not re-derived: -update rewrites
// them, and the test checks they still open here).
type keyboxVectors struct {
	Zone             string         `json:"zone"`
	HubSigningSeed   string         `json:"hub_signing_seed"`
	HubSigningPublic string         `json:"hub_signing_public"`
	HubID            string         `json:"hub_id"`
	PhoneAgreement   string         `json:"phone_agreement_private"`
	PhoneSigningSeed string         `json:"phone_signing_seed"`
	PhoneID          string         `json:"phone_id"`
	Boxes            []keyboxVector `json:"boxes"`
}

type keyboxVector struct {
	Case   string `json:"case"`
	Name   string `json:"name"`
	Sealed string `json:"sealed"`
	// Opens: the phone opens it to this key; otherwise it must not open.
	Opens  bool   `json:"opens"`
	KeyID  string `json:"key_id,omitempty"`
	Epoch  uint32 `json:"epoch,omitempty"`
	Secret string `json:"secret,omitempty"`
}

func vectorDevice(seed byte) (ed25519.PrivateKey, secure.ID) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	return priv, secure.DeviceID(priv.Public().(ed25519.PublicKey))
}

func vectorKeyOf(epoch uint32, fill byte) WorkspaceKey {
	k := WorkspaceKey{ID: "00112233-4455-6677-8899-AABBCCDDEEFF", Epoch: epoch}
	for i := range k.Secret {
		k.Secret[i] = fill + byte(i)
	}
	return k
}

func TestKeyboxVectors(t *testing.T) {
	const zone = "peer/vector-link"
	hubKey, hubID := vectorDevice(0x11)
	phoneSign, phoneID := vectorDevice(0x22)

	phoneKX, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _ := vectorDevice(0x44)
	v := keyboxVectors{
		Zone:             zone,
		HubSigningSeed:   hex.EncodeToString(hubKey.Seed()),
		HubSigningPublic: hex.EncodeToString(hubKey.Public().(ed25519.PublicKey)),
		HubID:            hubID.String(),
		PhoneAgreement:   hex.EncodeToString(phoneKX.Bytes()),
		PhoneSigningSeed: hex.EncodeToString(phoneSign.Seed()),
		PhoneID:          phoneID.String(),
	}
	seal := func(c string, k WorkspaceKey, signer ed25519.PrivateKey, opens bool) keyboxVector {
		rec, err := SealKeybox(zone, phoneKX.PublicKey(), hubID, phoneID, k, signer)
		if err != nil {
			t.Fatal(err)
		}
		out := keyboxVector{Case: c, Name: rec.WireName(), Sealed: hex.EncodeToString(rec.Envelope()), Opens: opens}
		if opens {
			out.KeyID, out.Epoch, out.Secret = k.ID, k.Epoch, hex.EncodeToString(k.Secret[:])
		}
		return out
	}
	fresh := []keyboxVector{
		seal("epoch_1", vectorKeyOf(1, 0x40), hubKey, true),
		seal("epoch_2", vectorKeyOf(2, 0x80), hubKey, true),
		seal("signed_by_another_hub", vectorKeyOf(3, 0xc0), otherKey, false),
	}
	// A keybox of epoch 1 stored under epoch 4's name: bound to its name.
	moved := fresh[0]
	moved.Case, moved.Name, moved.Opens, moved.KeyID, moved.Epoch, moved.Secret = "renamed_epoch", KeyboxName(phoneID.String(), 4), false, "", 0, ""
	fresh = append(fresh, moved)

	path := filepath.Join("testdata", "keybox_vectors_v1.json")
	if *updateVectors {
		v.Boxes = fresh
		out, _ := json.MarshalIndent(v, "", "  ")
		if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update once)", err)
	}
	var want keyboxVectors
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	boxes := want.Boxes
	want.Boxes, v.Boxes = nil, nil
	if !equalJSON(t, want, v) {
		t.Fatalf("the fixed keys drifted:\n got %+v\nwant %+v", v, want)
	}
	if len(boxes) != len(fresh) {
		t.Fatalf("%d boxes pinned, want %d", len(boxes), len(fresh))
	}
	verifier := hubKey.Public().(ed25519.PublicKey)
	for i, b := range boxes {
		if b.Case != fresh[i].Case || b.Name != fresh[i].Name || b.Opens != fresh[i].Opens {
			t.Fatalf("box %d drifted: %+v", i, b)
		}
		sealed, err := hex.DecodeString(b.Sealed)
		if err != nil {
			t.Fatal(err)
		}
		k, err := OpenKeybox(b.Name, sealed, phoneKX, hubID, phoneID, verifier)
		if !b.Opens {
			if err == nil {
				t.Fatalf("%s opened", b.Case)
			}
			continue
		}
		if err != nil || k.ID != b.KeyID || k.Epoch != b.Epoch || hex.EncodeToString(k.Secret[:]) != b.Secret {
			t.Fatalf("%s: %v", b.Case, err)
		}
	}
}

func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	x, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(x, y)
}
