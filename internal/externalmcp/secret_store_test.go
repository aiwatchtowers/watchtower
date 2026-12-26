package externalmcp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// fixedKey is a key source with one key for every workspace.
type fixedKey struct{}

func (fixedKey) Existing(string) ([]byte, error) {
	return bytes.Repeat([]byte{0x7e}, dbkey.KeyLen), nil
}

func (k fixedKey) ForNew(dir string) ([]byte, error) { return k.Existing(dir) }

// QC-03: the secret is saved in its account_secrets row, sealed: SQL cannot
// read it there.
func TestSecretStore_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(filepath.Join(dir, "watchtower.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	prev := secretstore.SetBackend(db.NewSecretBackend(fixedKey{}))
	defer secretstore.SetBackend(prev)
	st := NewSecretStore(dir, 7)
	if got, err := st.Load(); err != nil || got != nil {
		t.Fatalf("empty load = %v, %v", got, err)
	}
	const marker = "marker-acme-7f3e"
	want := &Secret{Env: map[string]string{"TRELLO_TOKEN": marker}}
	if err := st.Save(want); err != nil {
		t.Fatal(err)
	}
	secretstoretest.NoFiles(t, dir)
	var sealed []byte
	if err := database.QueryRow(`SELECT sealed FROM account_secrets WHERE kind = 'mcp_secret' AND account_id = 7`).Scan(&sealed); err != nil {
		t.Fatalf("no row for the secret: %v", err)
	}
	for _, readable := range []string{marker, "TRELLO_TOKEN"} {
		if bytes.Contains(sealed, []byte(readable)) {
			t.Fatalf("the row holds %q readable", readable)
		}
	}
	got, err := st.Load()
	if err != nil || got.Env["TRELLO_TOKEN"] != marker {
		t.Fatalf("load = %v, %v", got, err)
	}
}

func TestSecret_OAuthRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := NewSecretStore(dir, 9)
	want := &Secret{
		Headers: map[string]string{"X-Foo": "bar"},
		OAuth: &OAuthGrant{
			AccessToken:        "at-123",
			RefreshToken:       "rt-456",
			ExpiresAt:          time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC),
			TokenEndpoint:      "https://issuer.example/token",
			ClientID:           "client-abc",
			ClientSecret:       "secret-xyz",
			Scope:              "mcp:read mcp:write",
			Resource:           "https://mcp.example/server",
			RevocationEndpoint: "https://issuer.example/revoke",
		},
	}
	if err := st.Save(want); err != nil {
		t.Fatal(err)
	}
	secretstoretest.NoFiles(t, dir)
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\n got  = %+v\n want = %+v", got, want)
	}
	if !got.OAuth.ExpiresAt.Equal(want.OAuth.ExpiresAt) {
		t.Fatalf("ExpiresAt mismatch: got %v want %v", got.OAuth.ExpiresAt, want.OAuth.ExpiresAt)
	}
}

func TestSecret_LegacyJSONDecodesWithNilOAuth(t *testing.T) {
	dir := t.TempDir()
	st := NewSecretStore(dir, 11)
	legacy := []byte(`{"headers":{"X":"y"}}`)
	if err := st.Item.Save(legacy); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.OAuth != nil {
		t.Fatalf("expected nil OAuth for a legacy secret, got %+v", got.OAuth)
	}
	if got.Headers["X"] != "y" {
		t.Fatalf("headers not intact: %+v", got.Headers)
	}
}

// TestSecretStore_SaveIsAtomic: a save (a rotated token's too) replaces the
// secret whole and writes no file; one that fails says so and leaves the
// previous secret as it was.
func TestSecretStore_SaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	st := NewSecretStore(dir, 42)
	for _, v := range []string{"v1", "v2"} {
		if err := st.Save(&Secret{Env: map[string]string{"K": v}}); err != nil {
			t.Fatal(err)
		}
		secretstoretest.NoFiles(t, dir)
		if got, err := st.Load(); err != nil || got.Env["K"] != v {
			t.Fatalf("load after saving %s = %+v, %v", v, got, err)
		}
	}

	secretstoretest.InstallFailing(t).PutErr = secretstore.ErrUnavailable
	if err := st.Save(&Secret{Env: map[string]string{"K": "v3"}}); !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("a failed save = %v, want ErrUnavailable", err)
	}
	secretstoretest.NoFiles(t, dir)
	if got, err := st.Load(); err != nil || got.Env["K"] != "v2" {
		t.Fatalf("load after a failed save = %+v, %v; want v2", got, err)
	}
}

func TestOAuthGrant_Expiring(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	skew := 5 * time.Minute
	tests := []struct {
		name      string
		expiresAt time.Time
		want      bool
	}{
		{"expired", now.Add(-time.Minute), true},
		{"within skew", now.Add(2 * time.Minute), true},
		{"well ahead", now.Add(time.Hour), false},
		{"zero ExpiresAt", time.Time{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &OAuthGrant{ExpiresAt: tt.expiresAt}
			if got := g.Expiring(now, skew); got != tt.want {
				t.Fatalf("Expiring() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestSecretStore_DeleteAndExists: Delete removes the secret, a second
// Delete with nothing saved is not an error, and an old file Delete cannot
// remove (a non-empty directory) surfaces its error.
func TestSecretStore_DeleteAndExists(t *testing.T) {
	dir := t.TempDir()
	st := NewSecretStore(dir, 3)
	if secretstoretest.Has(t, st) {
		t.Fatal("Exists before Save = true")
	}
	if err := st.Save(&Secret{Env: map[string]string{"K": "v"}}); err != nil {
		t.Fatal(err)
	}
	if !secretstoretest.Has(t, st) {
		t.Fatal("Exists after Save = false")
	}
	if err := st.Delete(); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if secretstoretest.Has(t, st) {
		t.Error("Exists after Delete = true")
	}
	if err := st.Delete(); err != nil {
		t.Errorf("second Delete: %v, want nil", err)
	}

	if err := os.MkdirAll(filepath.Join(dir, "mcp_secret_3.json", "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(); err == nil {
		t.Error("Delete over a non-empty directory = nil, want an error")
	}
}

// TestSecretStore_LockSerializesHolders: while one holder has the lock a
// second Lock waits and gives up with the context's error; after unlock the
// next Lock succeeds. Lock also creates a missing workspace directory.
func TestSecretStore_LockSerializesHolders(t *testing.T) {
	// Virtual time: the second Lock polls on a timer until its deadline.
	synctest.Test(t, func(t *testing.T) {
		st := NewSecretStore(filepath.Join(t.TempDir(), "ws"), 4)
		unlock, err := st.Lock(context.Background())
		if err != nil {
			t.Fatalf("first Lock: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if second, err := st.Lock(ctx); err == nil {
			second()
			t.Fatal("second Lock while held = nil error, want a context error")
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("second Lock err = %v, want context.DeadlineExceeded", err)
		}

		unlock()
		again, err := st.Lock(context.Background())
		if err != nil {
			t.Fatalf("Lock after unlock: %v", err)
		}
		again()
	})
}
