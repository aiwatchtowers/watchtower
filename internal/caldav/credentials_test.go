package caldav

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/secretstore/secretstoretest"
)

// TestCredentialStore_RoundTripAndLifecycle: a save drops an old
// file, Load returns what was saved (an ICS feed URL here), Exists tracks the
// sign-in, and Delete is idempotent.
func TestCredentialStore_RoundTripAndLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	st := NewCredentialStore(dir, 42)
	path := filepath.Join(dir, "caldav_credentials_42.json")

	if secretstoretest.Has(t, st) {
		t.Fatal("Exists before Save = true")
	}
	if _, err := st.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load before Save: err = %v, want fs.ErrNotExist", err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"password":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&Credentials{FeedURL: "https://cal.example.com/secret.ics"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old file is still there after Save (stat: %v)", err)
	}
	if !secretstoretest.Has(t, st) {
		t.Error("Exists after Save = false")
	}
	got, err := st.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.FeedURL != "https://cal.example.com/secret.ics" || got.Password != "" {
		t.Errorf("Load = %+v, want only the feed URL", got)
	}

	if err := st.Delete(); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if secretstoretest.Has(t, st) {
		t.Error("Exists after Delete = true")
	}
	if err := st.Delete(); err != nil {
		t.Errorf("second Delete: %v, want nil (no sign-in is not an error)", err)
	}
}

// TestCredentialStore_LoadCorruptFile: a torn or hand-edited file is a parse
// error, never an empty credential that would look like a valid login.
func TestCredentialStore_LoadCorruptFile(t *testing.T) {
	dir := t.TempDir()
	st := NewCredentialStore(dir, 1)
	if err := os.WriteFile(filepath.Join(dir, "caldav_credentials_1.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := st.Load()
	if err == nil {
		t.Fatalf("Load = %+v, nil; want a parse error", creds)
	}
}

// TestCredentialStore_DeleteSurfacesRealErrors: only a missing file is
// swallowed — a path Delete cannot remove (a non-empty directory) errors.
func TestCredentialStore_DeleteSurfacesRealErrors(t *testing.T) {
	dir := t.TempDir()
	st := NewCredentialStore(dir, 2)
	occupied := filepath.Join(dir, "caldav_credentials_2.json")
	if err := os.MkdirAll(filepath.Join(occupied, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(); err == nil {
		t.Error("Delete over a non-empty directory = nil, want an error")
	}
}
