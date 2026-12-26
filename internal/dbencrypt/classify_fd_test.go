package dbencrypt

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// openDescriptors counts this process's open descriptors.
func openDescriptors(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skipf("no /dev/fd: %v", err)
	}
	return len(entries)
}

// TestInspect_TempKeepsNoDescriptor: Inspect reads a leftover temp without
// keeping a descriptor on it, so the repair that removes it frees its space
// (a kept one would hold a full-size copy and starve the disk check).
func TestInspect_TempKeepsNoDescriptor(t *testing.T) {
	w := plainWorkspace(t)
	if _, err := Inspect(w.dir); err != nil { // the databases' own descriptors
		t.Fatal(err)
	}
	before := openDescriptors(t)
	for range 3 {
		temp := w.path(Files[0] + SuffixEncrypting)
		data, err := os.ReadFile(w.path(Files[0]))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(temp, data, 0o600); err != nil {
			t.Fatal(err)
		}
		states, err := Inspect(w.dir)
		if err != nil {
			t.Fatal(err)
		}
		if !states[0].TempExists {
			t.Fatal("Inspect missed the temp")
		}
		if err := os.Remove(temp); err != nil {
			t.Fatal(err)
		}
	}
	if got := openDescriptors(t) - before; got != 0 {
		t.Fatalf("descriptors open: %d more, want 0", got)
	}
}

// TestFindCopies_KeepsNoDescriptor: listing and deleting plaintext copies
// keeps no descriptor on them.
func TestFindCopies_KeepsNoDescriptor(t *testing.T) {
	w := plainWorkspace(t)
	if _, err := Inspect(w.dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(w.path(Files[0]))
	if err != nil {
		t.Fatal(err)
	}
	before := openDescriptors(t)
	var names []string
	for i := range 5 {
		name := fmt.Sprintf("backup-%d.db", i)
		if err := os.WriteFile(filepath.Join(w.dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	copies, err := FindCopies(w.dir)
	if err != nil || len(copies) != len(names) {
		t.Fatalf("FindCopies = %v, %v", copies, err)
	}
	if err := DeleteCopies(w.dir, names); err != nil {
		t.Fatal(err)
	}
	if got := openDescriptors(t) - before; got != 0 {
		t.Fatalf("descriptors open: %d more, want 0", got)
	}
}
