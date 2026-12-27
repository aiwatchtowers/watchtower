package db_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/db/lockmetrics"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/sqlcipher"
)

// nilKeySource gives every new database no key (plaintext) and counts its
// calls.
type nilKeySource struct{ forNew, existing atomic.Int32 }

func (s *nilKeySource) ForNew(string) ([]byte, error) { s.forNew.Add(1); return nil, nil }

func (s *nilKeySource) Existing(string) ([]byte, error) {
	s.existing.Add(1)
	return nil, dbkey.ErrKeyMissing
}

func installKeySource(t *testing.T, ks db.KeySource) {
	t.Helper()
	prev := db.SetKeySource(ks)
	t.Cleanup(func() { db.SetKeySource(prev) })
}

// assertNewWorkspacePlaintext opens a new workspace's watchtower.db and
// agentlog.db with ks installed and checks both are plaintext and that
// nothing but the database files was written beside them.
func assertNewWorkspacePlaintext(t *testing.T, ks db.KeySource) {
	t.Helper()
	installKeySource(t, ks)
	dir := filepath.Join(t.TempDir(), "ws")
	mainPath := filepath.Join(dir, "watchtower.db")
	db.LeaveTestFileUnseeded(mainPath)
	d, err := db.Open(mainPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	if d.Keyed() {
		t.Error("Keyed() = true on a plaintext workspace")
	}
	_ = d.Close()
	a, err := agentlogdb.Open(agentlogdb.PathFor(mainPath))
	if err != nil {
		t.Fatalf("agentlogdb.Open: %v", err)
	}
	_ = a.Close()

	for _, name := range []string{"watchtower.db", "agentlog.db"} {
		if s, err := dbfile.Classify(filepath.Join(dir, name)); err != nil || s != dbfile.Plaintext {
			t.Errorf("%s: (%v, %v), want plaintext", name, s, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !databaseFile(e.Name()) {
			t.Errorf("unexpected file in a plaintext workspace: %s", e.Name())
		}
	}
}

// assertNewWorkspaceDevKey opens a new workspace's two databases on a store
// with no Keychain and checks both are encrypted with a key file.
func assertNewWorkspaceDevKey(t *testing.T, kc dbkey.Keychain) {
	t.Helper()
	installKeySource(t, dbkey.NewStore(kc))
	dir := filepath.Join(t.TempDir(), "ws")
	mainPath := filepath.Join(dir, "watchtower.db")
	db.LeaveTestFileUnseeded(mainPath)
	for range 2 { // the second time as the next process: a new store
		d, err := db.Open(mainPath)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		if !d.Keyed() {
			t.Error("Keyed() = false")
		}
		_ = d.Close()
		a, err := agentlogdb.Open(agentlogdb.PathFor(mainPath))
		if err != nil {
			t.Fatalf("agentlogdb.Open: %v", err)
		}
		_ = a.Close()
		installKeySource(t, dbkey.NewStore(kc))
	}
	for _, name := range []string{"watchtower.db", "agentlog.db"} {
		if s, err := dbfile.Classify(filepath.Join(dir, name)); err != nil || s != dbfile.Encrypted {
			t.Errorf("%s: (%v, %v), want encrypted", name, s, err)
		}
	}
	if sc, err := dbkey.ReadSidecar(dir); err != nil || sc.Kind != dbkey.KindDev {
		t.Errorf("sidecar = %+v, %v; want kind dev", sc, err)
	}
	if info, err := os.Stat(filepath.Join(dir, dbkey.DevKeyFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v, %v; want mode 0600", dbkey.DevKeyFile, info, err)
	}
}

// databaseFile: one of the two databases, their WAL/SHM, the migration
// lock Open has always left beside each, or the lock-metrics sink Open points
// at the workspace (its dblock.jsonl, rotation and lock files appear only
// when a write took the threshold or longer, so their presence depends on
// the machine's load, never on the key path).
func databaseFile(name string) bool {
	switch name {
	case lockmetrics.FileName, lockmetrics.FileName + ".1", lockmetrics.LockFileName:
		return true
	}
	for _, base := range []string{"watchtower.db", "agentlog.db"} {
		switch strings.TrimPrefix(name, base) {
		case "", "-wal", "-shm", ".migrate.lock":
			if strings.HasPrefix(name, base) {
				return true
			}
		}
	}
	return false
}

// testDBKey is a fixed test literal (x'00…01'), never a real key.
var testDBKey = append(make([]byte, sqlcipher.KeyLen-1), 0x01)

// assertMacSidecarRefused puts an encrypted watchtower.db with a mac
// dbkey.json in a workspace and checks OpenExisting refuses it with
// ErrNoEntitlement under ks.
func assertMacSidecarRefused(t *testing.T, ks db.KeySource) {
	t.Helper()
	installKeySource(t, nil) // the export's source is plaintext
	plain := filepath.Join(t.TempDir(), "watchtower.db")
	p, err := db.Open(plain)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	installKeySource(t, ks)
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "watchtower.db")
	raw := sql.OpenDB(&sqlcipher.Connector{Path: plain})
	defer raw.Close()
	ctx := context.Background()
	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ExportEncrypted(ctx, conn, mainPath, testDBKey); err != nil {
		t.Fatalf("ExportEncrypted: %v", err)
	}
	_ = conn.Close()
	sidecar := `{"format":1,"key_id":"0123456789abcdef0123456789abcdef","kind":"mac","created_at":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, dbkey.SidecarFile), []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := db.OpenExisting(mainPath, 0)
	if err == nil {
		_ = d.Close()
		t.Fatal("OpenExisting opened a mac database without the Keychain")
	}
	if !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("want ErrNoEntitlement, got %v", err)
	}
}

// The all-platform twin of TestOpen_NewWorkspaceEncryptedOffDarwin, and a key
// source that gives no key.
func TestOpen_NewWorkspacePlaintextNilKeyFromSource(t *testing.T) {
	t.Run("nil key", func(t *testing.T) {
		src := &nilKeySource{}
		assertNewWorkspacePlaintext(t, src)
		if src.forNew.Load() == 0 {
			t.Error("ForNew never asked for the new workspace")
		}
		if n := src.existing.Load(); n != 0 {
			t.Errorf("Existing called %d times", n)
		}
	})
	// A store with no Keychain is what SystemKeychain gives off darwin.
	t.Run("store without a keychain", func(t *testing.T) {
		assertNewWorkspaceDevKey(t, nil)
	})
	t.Run("mac sidecar refused without a keychain", func(t *testing.T) {
		assertMacSidecarRefused(t, dbkey.NewStore(nil))
	})
}
