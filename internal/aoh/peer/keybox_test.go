package peer

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/hub/secure"
)

func testDevice(t *testing.T) (secure.ID, ed25519.PrivateKey, *ecdh.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kx, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return secure.DeviceID(pub), priv, kx
}

func TestKeyboxRoundTrip(t *testing.T) {
	hub, hubKey, _ := testDevice(t)
	member, _, memberKX := testDevice(t)
	k := NewWorkspaceKey()
	k.Epoch = 7
	rec, err := SealKeybox("peer/ws", memberKX.PublicKey(), hub, member, k, hubKey)
	if err != nil {
		t.Fatal(err)
	}
	name := KeyboxName(member.String(), 7)
	if rec.WireName() != name {
		t.Fatalf("record name %q, want %q", rec.WireName(), name)
	}
	got, err := OpenKeybox(name, rec.Envelope(), memberKX, hub, member, hubKey.Public().(ed25519.PublicKey))
	if err != nil || got.ID != k.ID || got.Epoch != 7 || got.Secret != k.Secret {
		t.Fatalf("open: %+v %v", got.Epoch, err)
	}

	other, _, otherKX := testDevice(t)
	if _, err := OpenKeybox(name, rec.Envelope(), otherKX, hub, other, hubKey.Public().(ed25519.PublicKey)); err == nil {
		t.Fatal("another member opened the keybox")
	}
	_, forger, _ := testDevice(t)
	if _, err := OpenKeybox(name, rec.Envelope(), memberKX, hub, member, forger.Public().(ed25519.PublicKey)); err == nil {
		t.Fatal("the keybox opened under another hub's key")
	}
	// Renamed to another epoch: the name is bound, so it does not open.
	if _, err := OpenKeybox(KeyboxName(member.String(), 8), rec.Envelope(), memberKX, hub, member, hubKey.Public().(ed25519.PublicKey)); err == nil {
		t.Fatal("a keybox renamed to another epoch opened")
	}
	if _, err := OpenKeybox("kb/x/7", rec.Envelope(), memberKX, hub, member, hubKey.Public().(ed25519.PublicKey)); !errors.Is(err, ErrBadKeybox) {
		t.Fatalf("a malformed name: %v", err)
	}
}

func TestParseKeyboxName(t *testing.T) {
	member, _, _ := testDevice(t)
	m := member.String()
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{KeyboxName(m, 1), true},
		{KeyboxName(m, 4294967295), true},
		{"kb/" + m + "/0", false},
		{"kb/" + m + "/01", false},
		{"kb/" + m + "/4294967296", false},
		{"kb/" + m, false},
		{"kb/" + m + "/1/2", false},
		{"kb/not-an-id/1", false},
		{"kb/" + strings.ToUpper(m) + "/1", strings.ToUpper(m) == m},
		{"rotate/" + m, false},
	} {
		gotM, _, ok := ParseKeyboxName(tc.name)
		if ok != tc.ok || (ok && gotM != m) {
			t.Errorf("ParseKeyboxName(%q) = %q, %v; want ok %v", tc.name, gotM, ok, tc.ok)
		}
	}
}

func TestDecodeKeyPayloadRefusesBadKeys(t *testing.T) {
	k := NewWorkspaceKey()
	good, err := EncodeKeyPayload(k)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeKeyPayload(good); err != nil || got.Secret != k.Secret {
		t.Fatalf("decode: %v", err)
	}
	for _, bad := range []string{`{}`, `{"id":"x","epoch":1,"secret":"AA=="}`, `{"id":"` + k.ID + `","epoch":0,"secret":"` + strings.Repeat("A", 43) + `="}`, `not json`} {
		if _, err := DecodeKeyPayload([]byte(bad)); !errors.Is(err, ErrBadKeybox) {
			t.Errorf("DecodeKeyPayload(%s): %v", bad, err)
		}
	}
}

func TestKeyStoreRotateForOncePerRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	ks, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ks.RotateFor(t.Context(), []string{"purge/a/h"}); err == nil {
		t.Fatal("rotated an empty ring")
	}
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	made, rotated, err := ks.RotateFor(t.Context(), []string{"purge/a/h", "rotate/p@3"})
	if err != nil || !rotated || made.Epoch != 2 {
		t.Fatalf("first request: %v %v %v", made.Epoch, rotated, err)
	}
	// A restart reads the list back and does not rotate again.
	ks, err = OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, rotated, err := ks.RotateFor(t.Context(), []string{"rotate/p@3", "purge/a/h"}); err != nil || rotated {
		t.Fatalf("the same requests rotated again: %v %v", rotated, err)
	}
	if _, rotated, _ := ks.RotateFor(t.Context(), []string{"purge/a/h", "purge/b/h"}); !rotated {
		t.Fatal("a new request did not rotate")
	}
	if cur, _ := ks.Current(); cur.Epoch != 3 {
		t.Fatalf("epoch %d", cur.Epoch)
	}
	if err := ks.NoteRotated(t.Context(), []string{"hub/1"}); err != nil {
		t.Fatal(err)
	}
	if cur, _ := ks.Current(); cur.Epoch != 3 {
		t.Fatal("NoteRotated rotated")
	}
	if err := ks.ForgetRotated(t.Context(), func(n string) bool { return n != "purge/a/h" }); err != nil {
		t.Fatal(err)
	}
	ks, err = OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := ks.RotatedFor()
	slices.Sort(got)
	if want := []string{"hub/1", "purge/b/h", "rotate/p@3"}; !slices.Equal(got, want) {
		t.Fatalf("rotated_for %v, want %v", got, want)
	}
}
