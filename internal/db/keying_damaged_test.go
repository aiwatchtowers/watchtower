package db

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// corruptPageOne overwrites the start of path's first page, keeping its
// size: the key's check of page 1 fails (SQLITE_NOTADB) as with a wrong key.
func corruptPageOne(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	garbage := make([]byte, 1024)
	for i := range garbage {
		garbage[i] = byte(i*7 + 3)
	}
	if _, err := f.WriteAt(garbage, 0); err != nil {
		t.Fatal(err)
	}
}

// truncateTo cuts path to size bytes.
func truncateTo(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// openErrors opens path through every opener (the installed key source)
// and returns each opener's error.
func openErrors(t *testing.T, path string) map[string]error {
	t.Helper()
	errs := map[string]error{}
	for name, open := range allOpeners() {
		d, err := open(path)
		if err == nil {
			_ = d.Close()
		}
		errs[name] = err
	}
	return errs
}

// A file the workspace's key does not open, whose size cannot be a SQLCipher
// database's (under one page, or not a whole number of pages), is damaged,
// never a wrong key.
func TestWrongKeyError_DamagedBySize(t *testing.T) {
	for name, size := range map[string]int64{
		"under one page":         2000,
		"not a whole page count": 3*cipherPageSize + 100,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "watchtower.db")
			encryptedFixture(t, path, testDBKey)
			corruptPageOne(t, path)
			truncateTo(t, path, size)
			src := newFakeKeySource(nil)
			src.setKey(dir, testDBKey)
			useKeySource(t, src)

			for opener, err := range openErrors(t, path) {
				if !errors.Is(err, ErrDatabaseDamaged) {
					t.Errorf("%s: want ErrDatabaseDamaged, got %v", opener, err)
				}
				if errors.Is(err, ErrWrongKey) {
					t.Errorf("%s: a damaged file reads as a wrong key: %v", opener, err)
				}
			}
		})
	}
}

// A page-aligned file the key does not open is damaged when the same key
// opens its sibling (agentlog.db for watchtower.db, and back).
func TestWrongKeyError_DamagedBySiblingKey(t *testing.T) {
	for _, pair := range [][2]string{{"watchtower.db", "agentlog.db"}, {"agentlog.db", "watchtower.db"}} {
		t.Run(pair[0], func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, pair[0])
			encryptedFixture(t, path, testDBKey)
			encryptedFixture(t, filepath.Join(dir, pair[1]), testDBKey)
			corruptPageOne(t, path)
			src := newFakeKeySource(nil)
			src.setKey(dir, testDBKey)
			useKeySource(t, src)

			for opener, err := range openErrors(t, path) {
				if !errors.Is(err, ErrDatabaseDamaged) || errors.Is(err, ErrWrongKey) {
					t.Errorf("%s: want ErrDatabaseDamaged alone, got %v", opener, err)
				}
			}
		})
	}
}

// A real wrong key stays ErrWrongKey: a page-aligned file whose sibling is
// absent, plaintext, or does not open with the key either.
func TestWrongKeyError_RealWrongKeyStays(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"no sibling": func(*testing.T, string) {},
		"plaintext sibling": func(t *testing.T, dir string) {
			if written, err := writeTemplateFile(filepath.Join(dir, "agentlog.db")); err != nil || !written {
				t.Fatalf("writing the template: (%v, %v)", written, err)
			}
		},
		"sibling the key does not open": func(t *testing.T, dir string) {
			encryptedFixture(t, filepath.Join(dir, "agentlog.db"), testDBKey)
		},
	}
	for name, sibling := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "watchtower.db")
			encryptedFixture(t, path, testDBKey)
			sibling(t, dir)
			src := newFakeKeySource(nil)
			src.setKey(dir, otherDBKey)
			useKeySource(t, src)

			for opener, err := range openErrors(t, path) {
				if !errors.Is(err, ErrWrongKey) || errors.Is(err, ErrDatabaseDamaged) {
					t.Errorf("%s: want ErrWrongKey alone, got %v", opener, err)
				}
			}
		})
	}
}

// Two damaged siblings: the sibling probe never applies the damaged rule, so
// a call ends. A file damaged by its size is ErrDatabaseDamaged; a
// page-aligned one whose sibling is damaged too has no proof and stays
// ErrWrongKey (a damaged-looking sibling is never proof).
func TestWrongKeyError_TwoDamagedSiblingsEnd(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "watchtower.db")
	agentlog := filepath.Join(dir, "agentlog.db")
	encryptedFixture(t, main, testDBKey)
	encryptedFixture(t, agentlog, testDBKey)
	corruptPageOne(t, main)
	corruptPageOne(t, agentlog)
	truncateTo(t, agentlog, 2*cipherPageSize+1)
	src := newFakeKeySource(nil)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)

	for opener, err := range openErrors(t, agentlog) {
		if !errors.Is(err, ErrDatabaseDamaged) {
			t.Errorf("agentlog.db %s: want ErrDatabaseDamaged, got %v", opener, err)
		}
	}
	for opener, err := range openErrors(t, main) {
		if !errors.Is(err, ErrWrongKey) || errors.Is(err, ErrDatabaseDamaged) {
			t.Errorf("watchtower.db %s: want ErrWrongKey alone, got %v", opener, err)
		}
	}
}

// VerifyKey never applies the damaged rule: a damaged file is plain
// ErrWrongKey there, so a proof built on VerifyKey (the encryption run's
// rollback) never takes a damaged-looking file for a key match.
func TestVerifyKey_DamagedFileIsWrongKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	encryptedFixture(t, filepath.Join(dir, "agentlog.db"), testDBKey)
	corruptPageOne(t, path)
	truncateTo(t, path, 2000)

	err := VerifyKey(path, testDBKey)
	if !errors.Is(err, ErrWrongKey) || errors.Is(err, ErrDatabaseDamaged) {
		t.Fatalf("want ErrWrongKey alone, got %v", err)
	}
}
