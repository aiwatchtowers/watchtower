package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/secretstore"
)

const (
	secretSample  = `{"access_token":"acme-sample"}`
	secretSample2 = `{"access_token":"acme-second"}`
)

// secretWorkspace is a folder with a migrated plaintext watchtower.db; the
// returned handle stays open for the test to look at the rows.
func secretWorkspace(t *testing.T) (dir string, d *DB) {
	t.Helper()
	dir = t.TempDir()
	d, err := Open(filepath.Join(dir, mainDBFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return dir, d
}

// testSecretBackend is the backend on ks that hardly waits for a lock.
func testSecretBackend(ks KeySource) *secretBackend {
	return &secretBackend{keys: ks, busy: time.Millisecond}
}

func mustPut(t *testing.T, b secretstore.Backend, dir string, k secretstore.Kind, id int64, value string) {
	t.Helper()
	stored, err := b.Put(dir, k, id, []byte(value), time.Time{})
	if err != nil || !stored {
		t.Fatalf("Put = %v, %v; want stored", stored, err)
	}
}

// requireSignInAgain and requireUnavailable check an error's class: exactly
// one of the two, and never fs.ErrNotExist, which means "no sign-in".
func requireSignInAgain(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, secretstore.ErrSignInAgain) || errors.Is(err, secretstore.ErrUnavailable) ||
		errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v; want ErrSignInAgain alone", err)
	}
}

func requireUnavailable(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, secretstore.ErrUnavailable) || errors.Is(err, secretstore.ErrSignInAgain) ||
		errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v; want ErrUnavailable alone", err)
	}
}

// The hex was computed with Node's crypto (hkdfSync, aes-256-gcm), not with
// the code under test.
func TestSealVector(t *testing.T) {
	const want = "01" + "000102030405060708090a0b" +
		"57b348a2936d0de04618a2dea2a6c9dc1ef9c9ea1a5c060f87992d5e361a" +
		"70d29dc6f348fca431f8a71cf12b7ea3"
	nonce, err := hex.DecodeString("000102030405060708090a0b")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealSecret(testDBKey, nonce, secretstore.SlackToken, 42, []byte(secretSample))
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(sealed); got != want {
		t.Fatalf("sealed = %s\nwant     %s", got, want)
	}
	got, err := openSecret(testDBKey, secretstore.SlackToken, 42, sealed)
	if err != nil || string(got) != secretSample {
		t.Fatalf("openSecret = %q, %v", got, err)
	}
}

func TestSecretRoundTrip(t *testing.T) {
	dir, d := secretWorkspace(t)
	ks := newFakeKeySource(testDBKey)
	b := testSecretBackend(ks)
	const k = secretstore.GoogleToken

	if _, _, err := b.Get(dir, k, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Get of nothing = %v, want fs.ErrNotExist", err)
	}
	before := time.Now().UTC().Truncate(time.Millisecond)
	mustPut(t, b, dir, k, 1, secretSample)
	got, at, err := b.Get(dir, k, 1)
	if err != nil || string(got) != secretSample {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if at.Before(before) || at.After(time.Now()) || at.Location() != time.UTC {
		t.Fatalf("updated_at = %v, want a UTC time from %v on", at, before)
	}
	var stored string
	var sealed []byte
	if err := d.QueryRow(`SELECT updated_at, sealed FROM account_secrets WHERE kind = 'google_token' AND account_id = 1`).
		Scan(&stored, &sealed); err != nil {
		t.Fatal(err)
	}
	if stored != at.Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("updated_at = %q, want UTC with milliseconds", stored)
	}
	if bytes.Contains(sealed, []byte("acme-sample")) {
		t.Fatal("the row holds the value unsealed")
	}

	mustPut(t, b, dir, k, 1, secretSample2)
	if got, _, err := b.Get(dir, k, 1); err != nil || string(got) != secretSample2 {
		t.Fatalf("Get after a replace = %q, %v", got, err)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM account_secrets`); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}

	ks.existingErr = dbkey.ErrLocked
	for id, want := range map[int64]bool{1: true, 2: false} {
		if has, err := b.Has(dir, k, id); err != nil || has != want {
			t.Fatalf("Has(%d) without the key = %v, %v; want %v", id, has, err, want)
		}
	}
	for range 2 {
		if err := b.Delete(dir, k, 1); err != nil {
			t.Fatalf("Delete = %v; want nil, absent or not", err)
		}
	}
	if has, err := b.Has(dir, k, 1); err != nil || has {
		t.Fatalf("Has after Delete = %v, %v", has, err)
	}
}

func TestSecretBackendWithoutADatabaseFile(t *testing.T) {
	dir := t.TempDir()
	ks := newFakeKeySource(testDBKey)
	b := testSecretBackend(ks)
	if _, _, err := b.Get(dir, secretstore.SlackToken, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Get = %v, want fs.ErrNotExist", err)
	}
	if has, err := b.Has(dir, secretstore.SlackToken, 1); err != nil || has {
		t.Fatalf("Has = %v, %v; want false, nil", has, err)
	}
	if err := b.Delete(dir, secretstore.SlackToken, 1); err != nil {
		t.Fatalf("Delete = %v, want nil", err)
	}
	_, err := b.Put(dir, secretstore.SlackToken, 1, []byte(secretSample), time.Time{})
	requireUnavailable(t, err)
	if ks.forNewCalls != 0 {
		t.Fatal("a Put with no database asked for a new key")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the folder holds %v, %v; want nothing", entries, err)
	}
}

// F12: a row opens only for its own kind and account.
func TestSecretRowMovedToAnotherAccountOrKind(t *testing.T) {
	dir, d := secretWorkspace(t)
	b := testSecretBackend(newFakeKeySource(testDBKey))
	mustPut(t, b, dir, secretstore.SlackToken, 1, secretSample)
	var sealed []byte
	if err := d.QueryRow(`SELECT sealed FROM account_secrets`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	version2 := bytes.Clone(sealed)
	version2[0] = 2
	cases := []struct {
		name string
		kind secretstore.Kind
		id   int64
		row  []byte // nil: the item's own row with one byte changed
	}{
		{"another account", secretstore.SlackToken, 2, sealed},
		{"another kind", secretstore.JiraToken, 1, sealed},
		{"one byte changed", secretstore.SlackToken, 3, nil},
		{"version 2", secretstore.SlackToken, 1, version2},
		{"cut short", secretstore.SlackToken, 4, sealed[:5]},
		{"empty", secretstore.SlackToken, 5, []byte{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.row == nil {
				mustPut(t, b, dir, tc.kind, tc.id, secretSample)
				if err := d.QueryRow(`SELECT sealed FROM account_secrets WHERE kind = ? AND account_id = ?`,
					string(tc.kind), tc.id).Scan(&tc.row); err != nil {
					t.Fatal(err)
				}
				tc.row[20] ^= 1
			}
			if _, err := d.Exec(`INSERT OR REPLACE INTO account_secrets (kind, account_id, sealed, updated_at)
				VALUES (?, ?, ?, '2026-12-26T10:00:00.000Z')`, string(tc.kind), tc.id, tc.row); err != nil {
				t.Fatal(err)
			}
			_, _, err := b.Get(dir, tc.kind, tc.id)
			requireSignInAgain(t, err)
			mustPut(t, b, dir, tc.kind, tc.id, secretSample2)
			if got, _, err := b.Get(dir, tc.kind, tc.id); err != nil || string(got) != secretSample2 {
				t.Fatalf("Get after a new sign-in = %q, %v", got, err)
			}
		})
	}
}

func TestSecretErrorsAreClassed(t *testing.T) {
	const k, id = secretstore.LinearToken, 1
	for _, tc := range []struct {
		name  string
		cause error
		check func(*testing.T, error)
	}{
		{"key missing", dbkey.ErrKeyMissing, requireSignInAgain},
		// dbkey's own shape for a dbkey.json that is gone.
		{"sidecar gone", fmt.Errorf("%w: %w", dbkey.ErrKeyMissing, fs.ErrNotExist), requireSignInAgain},
		{"key file vanished", fs.ErrNotExist, requireUnavailable},
		{"sidecar damaged", dbkey.ErrSidecarCorrupt, requireSignInAgain},
		{"keychain locked", dbkey.ErrLocked, requireUnavailable},
		{"no entitlement", dbkey.ErrNoEntitlement, requireUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := secretWorkspace(t)
			ks := newFakeKeySource(testDBKey)
			b := testSecretBackend(ks)
			mustPut(t, b, dir, k, id, secretSample)
			ks.existingErr, ks.forNewErr = tc.cause, tc.cause
			_, _, err := b.Get(dir, k, id)
			tc.check(t, err)
			_, err = b.Put(dir, k, id, []byte(secretSample2), time.Time{})
			tc.check(t, err)
		})
	}
	t.Run("busy database", func(t *testing.T) {
		dir, d := secretWorkspace(t)
		b := testSecretBackend(newFakeKeySource(testDBKey))
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		_, err = b.Put(dir, k, id, []byte(secretSample), time.Time{})
		requireUnavailable(t, err)
		requireUnavailable(t, b.Delete(dir, k, id))
	})
	t.Run("missing table", func(t *testing.T) {
		dir, d := secretWorkspace(t)
		if _, err := d.Exec(`DROP TABLE account_secrets`); err != nil {
			t.Fatal(err)
		}
		b := testSecretBackend(newFakeKeySource(testDBKey))
		_, _, err := b.Get(dir, k, id)
		requireUnavailable(t, err)
		_, err = b.Has(dir, k, id)
		requireUnavailable(t, err)
		_, err = b.Put(dir, k, id, []byte(secretSample), time.Time{})
		requireUnavailable(t, err)
		requireUnavailable(t, b.Delete(dir, k, id))
	})
	t.Run("a source that gives no key", func(t *testing.T) {
		dir, _ := secretWorkspace(t)
		_, err := testSecretBackend(newFakeKeySource(nil)).Put(dir, k, id, []byte(secretSample), time.Time{})
		requireUnavailable(t, err)
	})
	t.Run("no key source", func(t *testing.T) {
		dir, _ := secretWorkspace(t)
		previous := SetKeySource(nil)
		t.Cleanup(func() { SetKeySource(previous) })
		_, err := testSecretBackend(nil).Put(dir, k, id, []byte(secretSample), time.Time{})
		requireUnavailable(t, err)
	})
}

func TestSecretPutUnlessNewer(t *testing.T) {
	dir, _ := secretWorkspace(t)
	b := testSecretBackend(newFakeKeySource(testDBKey))
	const k, id = secretstore.MCPSecret, 9
	stored, err := b.Put(dir, k, id, []byte(secretSample), time.Now().Add(-time.Hour))
	if err != nil || !stored {
		t.Fatalf("Put with no row = %v, %v; want stored", stored, err)
	}
	_, at, err := b.Get(dir, k, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		than  time.Time
		value string
		want  bool
	}{
		{"newer row", at.Add(-time.Millisecond), secretSample, false},
		{"equal row", at, secretSample, false},
		{"equal within the stored millisecond", at.Add(time.Millisecond - 1), secretSample, false},
		{"older row", at.Add(time.Millisecond), secretSample2, true},
	} {
		stored, err := b.Put(dir, k, id, []byte(secretSample2), tc.than)
		if err != nil || stored != tc.want {
			t.Fatalf("%s: Put = %v, %v; want %v", tc.name, stored, err, tc.want)
		}
		if got, _, err := b.Get(dir, k, id); err != nil || string(got) != tc.value {
			t.Fatalf("%s: the row holds %q, %v; want %q", tc.name, got, err, tc.value)
		}
	}
}

// A Put that cannot or need not write makes no key: the source is not asked
// and no key file appears.
func TestSecretPutChecksTheRowBeforeTheKey(t *testing.T) {
	const k, id = secretstore.MCPSecret, 9
	for _, tc := range []struct {
		name    string
		prepare string
		check   func(t *testing.T, stored bool, err error)
	}{
		{"missing table", `DROP TABLE account_secrets`, func(t *testing.T, _ bool, err error) {
			requireUnavailable(t, err)
		}},
		{"newer row", `INSERT INTO account_secrets (kind, account_id, sealed, updated_at)
			VALUES ('mcp_secret', 9, x'01', '2026-12-26T10:00:00.000Z')`, func(t *testing.T, stored bool, err error) {
			if stored || err != nil {
				t.Fatalf("Put = %v, %v; want the newer row kept", stored, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, d := secretWorkspace(t)
			if _, err := d.Exec(tc.prepare); err != nil {
				t.Fatal(err)
			}
			b := testSecretBackend(dbkey.NewStore(dbkeytest.NoEntitlement()))
			than := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
			stored, err := b.Put(dir, k, id, []byte(secretSample), than)
			tc.check(t, stored, err)
			keyFiles, err := filepath.Glob(filepath.Join(dir, "dbkey*"))
			if err != nil || len(keyFiles) != 0 {
				t.Fatalf("key files %v, %v; want none", keyFiles, err)
			}
		})
	}
}

// The commit must reach the disk itself: on macOS SQLite asks for that
// (F_FULLFSYNC) only with fullfsync on.
func TestSecretWriteIsFullySynced(t *testing.T) {
	_, d := secretWorkspace(t)
	err := writeSecret(d, func(ctx context.Context, tx *sql.Tx) error {
		for pragma, want := range map[string]int{"synchronous": 2, "fullfsync": 1} {
			var got int
			if err := tx.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
				return err
			}
			if got != want {
				t.Errorf("%s = %d on the writing connection, want %d", pragma, got, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// F10 end to end on the real key store: with the key gone beside a plaintext
// database the old sign-in says "sign in again", and the next one works.
func TestSecretSignInAgainAfterALostKey(t *testing.T) {
	dir, _ := secretWorkspace(t)
	// A new store each time: nothing comes from another one's key cache.
	backend := func() *secretBackend { return testSecretBackend(dbkey.NewStore(dbkeytest.NoEntitlement())) }
	mustPut(t, backend(), dir, secretstore.SlackToken, 1, secretSample)
	mustPut(t, backend(), dir, secretstore.SlackToken, 2, secretSample)
	if err := os.Remove(filepath.Join(dir, dbkey.DevKeyFile)); err != nil {
		t.Fatal(err)
	}
	b := backend()
	_, _, err := b.Get(dir, secretstore.SlackToken, 1)
	requireSignInAgain(t, err)
	mustPut(t, b, dir, secretstore.SlackToken, 1, secretSample2)
	if got, _, err := b.Get(dir, secretstore.SlackToken, 1); err != nil || string(got) != secretSample2 {
		t.Fatalf("Get after a new sign-in = %q, %v", got, err)
	}
	// The other account's row was sealed with the lost key.
	_, _, err = b.Get(dir, secretstore.SlackToken, 2)
	requireSignInAgain(t, err)
}

// A key file others can read is no lost key: the sign-in stays, a save
// changes nothing, and after chmod 600 it loads.
func TestSecretWithAnExposedKeyFile(t *testing.T) {
	dir, _ := secretWorkspace(t)
	backend := func() *secretBackend { return testSecretBackend(dbkey.NewStore(dbkeytest.NoEntitlement())) }
	mustPut(t, backend(), dir, secretstore.SlackToken, 1, secretSample)
	keyFile := filepath.Join(dir, dbkey.DevKeyFile)
	if err := os.Chmod(keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, getErr := backend().Get(dir, secretstore.SlackToken, 1)
	_, putErr := backend().Put(dir, secretstore.SlackToken, 1, []byte(secretSample2), time.Time{})
	for call, err := range map[string]error{"Get": getErr, "Put": putErr} {
		if !errors.Is(err, secretstore.ErrUnavailable) || !errors.Is(err, dbkey.ErrKeyFileExposed) ||
			errors.Is(err, secretstore.ErrSignInAgain) {
			t.Fatalf("%s = %v; want ErrUnavailable and ErrKeyFileExposed", call, err)
		}
	}
	if err := os.Chmod(keyFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := backend().Get(dir, secretstore.SlackToken, 1); err != nil || string(got) != secretSample {
		t.Fatalf("Get after chmod 600 = %q, %v", got, err)
	}
}

// A row with no dbkey.json beside a plaintext database: "sign in again", and
// the text does not speak of an encrypted database.
func TestSecretWithoutASidecarBesideAPlaintextDatabase(t *testing.T) {
	dir, _ := secretWorkspace(t)
	backend := func() *secretBackend { return testSecretBackend(dbkey.NewStore(dbkeytest.NoEntitlement())) }
	mustPut(t, backend(), dir, secretstore.SlackToken, 1, secretSample)
	if err := os.Remove(filepath.Join(dir, dbkey.SidecarFile)); err != nil {
		t.Fatal(err)
	}
	_, _, err := backend().Get(dir, secretstore.SlackToken, 1)
	requireSignInAgain(t, err)
	if strings.Contains(err.Error(), "encrypted database") || !strings.Contains(err.Error(), dbkey.SidecarFile) {
		t.Fatalf("error = %v; want it to name the missing file of a plaintext database", err)
	}
}

// A Mac's folder where there is no Keychain. Its key never loads here: beside
// a plaintext database that is "sign in again" and the next sign-in works;
// an encrypted one does not open at all, which is not key loss.
func TestSecretInAMacFolderWithoutAKeychain(t *testing.T) {
	kc := dbkeytest.NewFakeKeychain("test.group")
	for _, pendingOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("plaintext, pending only %v", pendingOnly), func(t *testing.T) {
			dir, _ := secretWorkspace(t)
			mac := testSecretBackend(dbkey.NewStore(kc))
			mustPut(t, mac, dir, secretstore.SlackToken, 1, secretSample)
			mustPut(t, mac, dir, secretstore.JiraToken, 2, secretSample)
			if pendingOnly {
				if err := os.Rename(filepath.Join(dir, dbkey.SidecarFile), filepath.Join(dir, dbkey.PendingFile)); err != nil {
					t.Fatal(err)
				}
			}
			b := testSecretBackend(dbkey.NewStore(nil))
			_, _, err := b.Get(dir, secretstore.SlackToken, 1)
			requireSignInAgain(t, err)
			_, _, err = b.Get(dir, secretstore.JiraToken, 2)
			requireSignInAgain(t, err)
			mustPut(t, b, dir, secretstore.SlackToken, 1, secretSample2)
			if got, _, err := b.Get(dir, secretstore.SlackToken, 1); err != nil || string(got) != secretSample2 {
				t.Fatalf("Get after a new sign-in = %q, %v", got, err)
			}
			_, _, err = b.Get(dir, secretstore.JiraToken, 2)
			requireSignInAgain(t, err)
		})
	}
	t.Run("encrypted", func(t *testing.T) {
		dir := t.TempDir()
		key, err := dbkey.NewStore(kc).ForNew(dir)
		if err != nil {
			t.Fatal(err)
		}
		encryptedFixture(t, filepath.Join(dir, mainDBFile), key)
		b := testSecretBackend(dbkey.NewStore(nil))
		_, _, err = b.Get(dir, secretstore.SlackToken, 1)
		requireUnavailable(t, err)
		_, err = b.Put(dir, secretstore.SlackToken, 1, []byte(secretSample), time.Time{})
		requireUnavailable(t, err)
	})
	// An unentitled Mac build: the signed app there may still load the key.
	t.Run("plaintext, no entitlement", func(t *testing.T) {
		dir, _ := secretWorkspace(t)
		mustPut(t, testSecretBackend(dbkey.NewStore(kc)), dir, secretstore.SlackToken, 1, secretSample)
		b := testSecretBackend(dbkey.NewStore(dbkeytest.NoEntitlement()))
		_, _, err := b.Get(dir, secretstore.SlackToken, 1)
		requireUnavailable(t, err)
	})
}

// The table inside an encrypted database, with the installed key source.
func TestSecretInAnEncryptedDatabase(t *testing.T) {
	dir := t.TempDir()
	ks := newFakeKeySource(nil)
	ks.setKey(dir, testDBKey)
	useKeySource(t, ks)
	encryptedFixture(t, filepath.Join(dir, mainDBFile), testDBKey)
	b := NewSecretBackend(nil)
	mustPut(t, b, dir, secretstore.IMAPCredentials, 1, secretSample)
	if got, _, err := b.Get(dir, secretstore.IMAPCredentials, 1); err != nil || string(got) != secretSample {
		t.Fatalf("Get = %q, %v", got, err)
	}
	// Another workspace key: the file does not open, which is not key loss.
	ks.setKey(dir, otherDBKey)
	_, _, err := b.Get(dir, secretstore.IMAPCredentials, 1)
	requireUnavailable(t, err)
}

// The backend's own source opens the database too, whatever the process has
// installed.
func TestSecretBackendUsesItsOwnKeySource(t *testing.T) {
	dir := t.TempDir()
	encryptedFixture(t, filepath.Join(dir, mainDBFile), testDBKey)
	ks := newFakeKeySource(nil)
	ks.setKey(dir, testDBKey)
	other := newFakeKeySource(nil)
	other.setKey(dir, otherDBKey)
	for name, installed := range map[string]KeySource{"none installed": nil, "another installed": other} {
		t.Run(name, func(t *testing.T) {
			useKeySource(t, installed)
			b := testSecretBackend(ks)
			mustPut(t, b, dir, secretstore.JiraToken, 1, secretSample)
			if got, _, err := b.Get(dir, secretstore.JiraToken, 1); err != nil || string(got) != secretSample {
				t.Fatalf("Get = %q, %v", got, err)
			}
			if has, err := b.Has(dir, secretstore.JiraToken, 1); err != nil || !has {
				t.Fatalf("Has = %v, %v", has, err)
			}
			if err := b.Delete(dir, secretstore.JiraToken, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
	if forNew, existing := other.calls(); forNew+existing != 0 {
		t.Fatalf("the installed source was asked %d times", forNew+existing)
	}
}

// BenchmarkSecretLoad is one read on an encrypted database, its open and
// close included, with no other handle on the file.
func BenchmarkSecretLoad(b *testing.B) {
	dir := b.TempDir()
	ks := newFakeKeySource(nil)
	ks.setKey(dir, testDBKey)
	useKeySource(b, ks)
	encryptedFixture(b, filepath.Join(dir, mainDBFile), testDBKey)
	backend := NewSecretBackend(nil)
	if _, err := backend.Put(dir, secretstore.SlackToken, 1, []byte(secretSample), time.Time{}); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, _, err := backend.Get(dir, secretstore.SlackToken, 1); err != nil {
			b.Fatal(err)
		}
	}
}
