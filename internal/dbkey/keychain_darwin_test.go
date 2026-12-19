//go:build darwin

package dbkey

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// allAttrSets is every dictionary the backend builds.
func allAttrSets() map[string][]attr {
	return map[string][]attr{
		"seKeyCreateAttrs":       seKeyCreateAttrs(testGroup, testTag()),
		"seKeyQueryAttrs":        seKeyQueryAttrs(testGroup, testTag()),
		"seKeyQueryAttrs+ref":    fetchOne(seKeyQueryAttrs(testGroup, testTag()), "kSecReturnRef"),
		"wrappedAddAttrs":        wrappedAddAttrs(testGroup, testAccount),
		"wrappedQueryAttrs":      wrappedQueryAttrs(testGroup, testAccount),
		"wrappedQueryAttrs+data": fetchOne(wrappedQueryAttrs(testGroup, testAccount), "kSecReturnData"),
		"wrappedListAttrs":       wrappedListAttrs(testGroup),
	}
}

func TestAttrs_EveryNameKnownToC(t *testing.T) {
	if knownToC("kSecNoSuchConstant") {
		t.Fatal("the lookup table answers an unknown name")
	}
	for name, attrs := range allAttrSets() {
		walk(attrs, func(a attr) {
			if !knownToC(a.Key) {
				t.Errorf("%s: key %s is not in the C table", name, a.Key)
			}
			if c := constName(a.Value); c != "" && !knownToC(c) {
				t.Errorf("%s: value %s is not in the C table", name, c)
			}
		})
	}
}

func TestStatusErr_Mapping(t *testing.T) {
	cases := []struct {
		st   int32
		want error
	}{
		{-25308, ErrLocked},
		{-25300, ErrKeyMissing},
		{-34018, ErrNoEntitlement},
		{-25299, ErrKeychain}, // errSecDuplicateItem
	}
	for _, c := range cases {
		err := statusErr("op", c.st)
		if !errors.Is(err, c.want) {
			t.Errorf("statusErr(%d) = %v, want %v", c.st, err, c.want)
		}
	}
	var oe *OSStatusError
	if err := statusErr("op", -25299); !errors.As(err, &oe) || oe.Status != -25299 {
		t.Errorf("statusErr(-25299) = %v, want *OSStatusError", err)
	}
	if errors.Is(statusErr("op", -34018), ErrKeyMissing) {
		t.Error("a missing entitlement reads as key loss")
	}
	if statusErr("op", 0) != nil {
		t.Error("statusErr(0) is an error")
	}
}

// TestSystemKeychain_UnsignedTestBinary: a go test binary has no entitlement,
// so the real store makes dev keys and refuses a mac database without one
// SecItem call (spec §10, "a refused mac DB on a build without the
// entitlement").
func TestSystemKeychain_UnsignedTestBinary(t *testing.T) {
	before := secCalls.Load()
	kc := SystemKeychain()
	if _, err := kc.AccessGroup(); !errors.Is(err, ErrNoEntitlement) {
		t.Fatalf("AccessGroup = %v, want ErrNoEntitlement", err)
	}
	store := NewStore(kc)
	if kind, err := store.Capability(); err != nil || kind != KindDev {
		t.Fatalf("Capability = %q, %v, want %q", kind, err, KindDev)
	}

	dir := t.TempDir()
	sc := Sidecar{Format: SidecarFormat, KeyID: testAccount, Kind: KindMac, CreatedAt: "2026-01-01T00:00:00Z"}
	data, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SidecarFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Existing(dir); !errors.Is(err, ErrNoEntitlement) {
		t.Fatalf("Existing on a mac sidecar = %v, want ErrNoEntitlement", err)
	}
	if st := store.Status(dir); st.Keychain != "no_entitlement" {
		t.Errorf("Status.Keychain = %q, want no_entitlement", st.Keychain)
	}
	if n := secCalls.Load() - before; n != 0 {
		t.Errorf("%d Security calls on an unentitled build, want 0", n)
	}
}

func TestWrapBlobShape(t *testing.T) {
	x963, _ := newSoftwareKey(t)
	key, err := importPrivateKeyX963(x963)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	defer releaseKey(key)
	plain := make([]byte, KeyLen)
	if _, err := rand.Read(plain); err != nil {
		t.Fatal(err)
	}
	blob, err := wrapWithKey(key, plain)
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}
	if want := 65 + KeyLen + 16; len(blob) != want {
		t.Errorf("blob is %d bytes, want %d (ephemeral point + key + GCM tag)", len(blob), want)
	}
	if blob[0] != 0x04 {
		t.Errorf("blob starts with %#x, want an uncompressed point (0x04)", blob[0])
	}
}

func TestECIESFixture(t *testing.T) {
	if *update {
		writeFixture(t)
	}
	f := readFixture(t)
	x963 := mustHex(t, f.PrivateKeyX963Hex)
	key, err := importPrivateKeyX963(x963)
	if err != nil {
		t.Fatalf("import fixture key: %v", err)
	}
	defer releaseKey(key)

	got, err := unwrapWithKey(key, mustHex(t, f.WrappedHex))
	if err != nil {
		t.Fatalf("unwrap fixture blob: %v", err)
	}
	if hex.EncodeToString(got) != f.DBKeyHex {
		t.Fatalf("fixture blob opens to %x, want %s", got, f.DBKeyHex)
	}

	blob, err := wrapWithKey(key, got)
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}
	again, err := unwrapWithKey(key, blob)
	if err != nil {
		t.Fatalf("unwrap fresh blob: %v", err)
	}
	if hex.EncodeToString(again) != f.DBKeyHex {
		t.Fatalf("fresh blob opens to %x, want %s", again, f.DBKeyHex)
	}

	// A blob for another key does not open.
	other, _ := newSoftwareKey(t)
	otherKey, err := importPrivateKeyX963(other)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseKey(otherKey)
	if _, err := unwrapWithKey(otherKey, blob); !errors.Is(err, ErrUnwrapRejected) {
		t.Errorf("unwrap with another key = %v, want ErrUnwrapRejected", err)
	}
	// A flipped tag byte and a short blob are refused the same way.
	flipped := slices.Clone(blob)
	flipped[len(flipped)-1] ^= 0x01
	if _, err := unwrapWithKey(key, flipped); !errors.Is(err, ErrUnwrapRejected) {
		t.Errorf("unwrap with a flipped tag = %v, want ErrUnwrapRejected", err)
	}
	if _, err := unwrapWithKey(key, blob[:20]); !errors.Is(err, ErrUnwrapRejected) {
		t.Errorf("unwrap of a short blob = %v, want ErrUnwrapRejected", err)
	}
}

// TestUnwrapErr_Mapping: only (OSStatus domain, -50) is key loss.
func TestUnwrapErr_Mapping(t *testing.T) {
	cases := []struct {
		name     string
		domain   unwrapDomain
		code     int32
		want     error
		rejected bool
	}{
		{"osstatus -50 refused the blob", unwrapOSStatus, -50, ErrUnwrapRejected, true},
		{"no CFError", unwrapNoError, -26276, ErrKeychain, false},
		{"other domain -50", unwrapOtherDomain, -50, ErrKeychain, false},
		{"osstatus other code", unwrapOSStatus, -26275, ErrKeychain, false},
		{"osstatus item not found", unwrapOSStatus, -25300, ErrKeychain, false},
		{"osstatus locked", unwrapOSStatus, -25308, ErrLocked, false},
		{"osstatus no entitlement", unwrapOSStatus, -34018, ErrNoEntitlement, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := unwrapErr(c.domain, c.code)
			if !errors.Is(err, c.want) {
				t.Errorf("unwrapErr = %v, want %v", err, c.want)
			}
			if errors.Is(err, ErrUnwrapRejected) != c.rejected {
				t.Errorf("unwrapErr = %v, rejected want %v", err, c.rejected)
			}
			if errors.Is(err, ErrKeyMissing) {
				t.Errorf("unwrapErr = %v reads as key loss", err)
			}
		})
	}
	var oe *OSStatusError
	if err := unwrapErr(unwrapOtherDomain, 7); !errors.As(err, &oe) || oe.Status != 7 {
		t.Errorf("other domain = %v, want *OSStatusError", err)
	}
}

// newSoftwareKey returns a fresh P-256 private key in X9.63 form
// (04 || X || Y || D) and its raw scalar.
func newSoftwareKey(t *testing.T) (x963, d []byte) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d = priv.Bytes()
	return append(priv.PublicKey().Bytes(), d...), d
}

func writeFixture(t *testing.T) {
	t.Helper()
	x963, _ := newSoftwareKey(t)
	key, err := importPrivateKeyX963(x963)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseKey(key)
	dbKey := make([]byte, KeyLen)
	keyID := make([]byte, 16)
	for _, b := range [][]byte{dbKey, keyID} {
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
	}
	blob, err := wrapWithKey(key, dbKey)
	if err != nil {
		t.Fatal(err)
	}
	f := eciesFixture{
		Service:           Service,
		SETagPrefix:       SETagPrefix,
		PrivateKeyX963Hex: hex.EncodeToString(x963),
		WrappedHex:        hex.EncodeToString(blob),
		DBKeyHex:          hex.EncodeToString(dbKey),
		Sidecar: Sidecar{
			Format:    SidecarFormat,
			KeyID:     hex.EncodeToString(keyID),
			Kind:      KindMac,
			CreatedAt: time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		},
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixturePath, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex %q: %v", s, err)
	}
	return b
}
