package dbkey_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/dbkey"
)

const testKeyID = "0123456789abcdef0123456789abcdef"

func TestReadSidecar_RoundTripAndRejects(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		if _, err := dbkey.ReadSidecar(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadSidecar of a missing file = %v, want fs.ErrNotExist", err)
		}
	})

	roundTrips := []dbkey.Sidecar{
		{Format: dbkey.SidecarFormat, KeyID: testKeyID, Kind: dbkey.KindMac, CreatedAt: "2026-12-12T10:15:00Z"},
		{Format: dbkey.SidecarFormat, KeyID: testKeyID, Kind: dbkey.KindDev, CreatedAt: "2026-12-12T10:15:00Z",
			RestoredAt: "2026-12-13T08:00:00Z"},
	}
	for _, sc := range roundTrips {
		t.Run("round trip "+string(sc.Kind), func(t *testing.T) {
			dir := t.TempDir()
			data, err := json.Marshal(sc)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, dir, dbkey.SidecarFile, data)
			got, err := dbkey.ReadSidecar(dir)
			if err != nil {
				t.Fatalf("ReadSidecar: %v", err)
			}
			if got != sc {
				t.Fatalf("ReadSidecar = %+v, want %+v", got, sc)
			}
		})
	}

	rejects := map[string]string{
		"bad json":           `{"format":1,`,
		"format 2":           `{"format":2,"key_id":"` + testKeyID + `","kind":"mac","created_at":"2026-12-12T10:15:00Z"}`,
		"short key id":       `{"format":1,"key_id":"0123abcd","kind":"mac","created_at":"2026-12-12T10:15:00Z"}`,
		"uppercase key id":   `{"format":1,"key_id":"0123456789ABCDEF0123456789ABCDEF","kind":"mac","created_at":"2026-12-12T10:15:00Z"}`,
		"kind x":             `{"format":1,"key_id":"` + testKeyID + `","kind":"x","created_at":"2026-12-12T10:15:00Z"}`,
		"malformed restored": `{"format":1,"key_id":"` + testKeyID + `","kind":"mac","created_at":"2026-12-12T10:15:00Z","restored_at":"yesterday"}`,
	}
	for name, body := range rejects {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, dbkey.SidecarFile, []byte(body))
			if _, err := dbkey.ReadSidecar(dir); !errors.Is(err, dbkey.ErrSidecarCorrupt) {
				t.Fatalf("ReadSidecar = %v, want ErrSidecarCorrupt", err)
			}
		})
	}
}

func TestOSStatusError_UnwrapsToErrKeychain(t *testing.T) {
	var err error = &dbkey.OSStatusError{Op: "GetWrapped", Status: -25300}
	if !errors.Is(err, dbkey.ErrKeychain) {
		t.Fatalf("%v does not unwrap to ErrKeychain", err)
	}
}

func writeFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
