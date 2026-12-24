package dbkey

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDatabasePresent_WalKeepsNoDescriptor: a -wal read by databasePresent
// keeps no descriptor, so a removed -wal frees its space.
func TestDatabasePresent_WalKeepsNoDescriptor(t *testing.T) {
	dir := t.TempDir()
	count := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skipf("no /dev/fd: %v", err)
		}
		return len(entries)
	}
	if _, err := databasePresent(dir); err != nil { // nothing there yet
		t.Fatal(err)
	}
	before := count()
	wal := filepath.Join(dir, "watchtower.db-wal")
	for range 3 {
		if err := os.WriteFile(wal, []byte("wal frames"), 0o600); err != nil {
			t.Fatal(err)
		}
		if ok, err := databasePresent(dir); err != nil || !ok {
			t.Fatalf("databasePresent = %v, %v", ok, err)
		}
		if err := os.Remove(wal); err != nil {
			t.Fatal(err)
		}
	}
	if got := count() - before; got != 0 {
		t.Fatalf("descriptors open: %d more, want 0", got)
	}
}
