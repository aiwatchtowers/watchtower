package db

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/dbfile"
)

// openForCreation opens name in dir as its owner package does.
func openForCreation(dir, name string) error {
	path := filepath.Join(dir, name)
	if name == mainDBFile {
		LeaveTestFileUnseeded(path)
		d, err := Open(path)
		if err == nil {
			_ = d.Close()
		}
		return err
	}
	d, err := OpenSidecar(path, sidecarMigrations, Keyed())
	if err == nil {
		_ = d.Close()
	}
	return err
}

// dirDigest is every file of dir with its content's digest.
func dirDigest(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][32]byte{}
	for _, e := range entries {
		out[e.Name()] = fileDigest(t, filepath.Join(dir, e.Name()))
	}
	return out
}

func sameDigests(a, b map[string][32]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, sum := range a {
		if got, ok := b[name]; !ok || got != sum {
			return false
		}
	}
	return true
}

// TestOpenRefusesBesideAnOrphanOriginal (F37): a plaintext <file>.encrypting
// beside a missing or empty database is the only copy of the data, so no
// open makes a new database there, with or without a key source, and the
// source is never asked for a new key.
func TestOpenRefusesBesideAnOrphanOriginal(t *testing.T) {
	for _, name := range []string{mainDBFile, agentlogDBFile} {
		for _, main := range []string{"missing", "empty"} {
			for _, keys := range []string{"keys", "no keys"} {
				t.Run(name+"/"+main+"/"+keys, func(t *testing.T) {
					src := newFakeKeySource(testDBKey)
					if keys == "keys" {
						useKeySource(t, src)
					} else {
						useKeySource(t, nil)
					}
					dir := t.TempDir()
					path := filepath.Join(dir, name)
					copyFile(t, plaintextFixture(t), path+".encrypting")
					if name == agentlogDBFile {
						// The main database is fine: the plaintext rule for a
						// new sidecar must not skip the refusal.
						copyFile(t, plaintextFixture(t), filepath.Join(dir, mainDBFile))
					}
					if main == "empty" {
						if err := os.WriteFile(path, nil, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					before := dirDigest(t, dir)
					assertRefusesOrphan(t, dir, name)
					if after := dirDigest(t, dir); !sameDigests(before, after) {
						t.Errorf("a refused open changed files: before %v, after %v", before, after)
					}
					if forNew, _ := src.calls(); forNew != 0 {
						t.Errorf("a refused open asked for a new key %d times", forNew)
					}
				})
			}
		}
	}
}

// assertRefusesOrphan opens name in dir through its creating opener twice,
// and the main database through every other opener too.
func assertRefusesOrphan(t *testing.T, dir, name string) {
	t.Helper()
	path := filepath.Join(dir, name)
	for range 2 {
		err := openForCreation(dir, name)
		if !errors.Is(err, ErrOrphanTemp) {
			t.Fatalf("open: %v, want ErrOrphanTemp", err)
		}
		var orphan *OrphanTempError
		if !errors.As(err, &orphan) || orphan.Path != path {
			t.Fatalf("open: %#v, want an OrphanTempError for %s", err, name)
		}
		if !strings.Contains(err.Error(), name+".encrypting is plaintext") {
			t.Errorf("the error does not name the file: %v", err)
		}
	}
	if name != mainDBFile {
		return
	}
	for opener, open := range existingOpeners() {
		if _, err := open(path); !errors.Is(err, ErrOrphanTemp) {
			t.Errorf("%s: %v, want ErrOrphanTemp", opener, err)
		}
	}
	if err := RunSchemaUpgrade(path); !errors.Is(err, ErrOrphanTemp) {
		t.Errorf("RunSchemaUpgrade: %v, want ErrOrphanTemp", err)
	}
}

// TestOpenCreatesBesideNoOrphan: a missing database beside no temp, an
// encrypted copy (a crash before the swap) or an empty temp is a new one.
func TestOpenCreatesBesideNoOrphan(t *testing.T) {
	for _, name := range []string{mainDBFile, agentlogDBFile} {
		for _, temp := range []string{"absent", "encrypted", "empty"} {
			t.Run(name+"/"+temp, func(t *testing.T) {
				useKeySource(t, newFakeKeySource(testDBKey))
				dir := t.TempDir()
				path := filepath.Join(dir, name)
				switch temp {
				case "encrypted":
					encryptedFixture(t, path+".encrypting", testDBKey)
				case "empty":
					if err := os.WriteFile(path+".encrypting", nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := openForCreation(dir, name); err != nil {
					t.Fatalf("open: %v", err)
				}
				if got := classify(t, path); got != dbfile.Encrypted {
					t.Errorf("the new database is %v, want encrypted", got)
				}
			})
		}
	}
}

// TestHandleRefusesToRecreateBesideAnOrphanOriginal: a handle opened before
// the database disappeared dials a new connection later (idle ones close);
// that connection must not make an empty database either.
func TestHandleRefusesToRecreateBesideAnOrphanOriginal(t *testing.T) {
	for _, kind := range []string{"encrypted", "plaintext"} {
		t.Run(kind, func(t *testing.T) {
			useKeySource(t, newFakeKeySource(testDBKey))
			path := filepath.Join(t.TempDir(), mainDBFile)
			if kind == "encrypted" {
				LeaveTestFileUnseeded(path) // created keyed: the handle's connector may create
			}
			d, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if d.Keyed() != (kind == "encrypted") {
				t.Fatalf("Keyed() = %v on an %s database", d.Keyed(), kind)
			}
			dropIdle(d)
			copyFile(t, plaintextFixture(t), path+".encrypting")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}

			var n int
			err = d.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n)
			if !errors.Is(err, ErrOrphanTemp) {
				t.Fatalf("query: %v, want ErrOrphanTemp", err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the handle made a new database (Lstat: %v)", err)
			}
		})
	}
}
