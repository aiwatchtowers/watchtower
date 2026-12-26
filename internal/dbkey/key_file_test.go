package dbkey_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/dbkey"
)

// seedDev is a working dev workspace: dbkey.json and its dbkey.dev.
func seedDev(t *testing.T, dir string) []byte {
	t.Helper()
	key := bytes.Repeat([]byte{0x6b}, dbkey.KeyLen)
	writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
	writeFile(t, dir, dbkey.DevKeyFile, key)
	return key
}

func chmod(t *testing.T, dir, name string, mode fs.FileMode) {
	t.Helper()
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

// requireExposed fails unless err is ErrKeyFileExposed and nothing that
// lets a caller replace the key.
func requireExposed(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, dbkey.ErrKeyFileExposed) {
		t.Fatalf("%s = %v, want ErrKeyFileExposed", what, err)
	}
	if errors.Is(err, dbkey.ErrKeyMissing) || errors.Is(err, dbkey.ErrSidecarCorrupt) {
		t.Fatalf("%s = %v, which reads as a lost key", what, err)
	}
}

// dirState is dir's files with their modes and content, dbkey.lock left out.
func dirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := map[string]string{}
	for name, data := range dirFiles(t, dir) {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		state[name] = info.Mode().String() + " " + data
	}
	return state
}

// F27: dbkey.dev is used only when it is a regular file nobody else can read
// or write. Refusing a FIFO does not wait for a writer.
func TestReadDevKeyRefusesAnExposedFile(t *testing.T) {
	for _, mode := range []fs.FileMode{0o640, 0o604, 0o620, 0o660} {
		t.Run(fmt.Sprintf("%#o", mode), func(t *testing.T) {
			dir := t.TempDir()
			seedDev(t, dir)
			chmod(t, dir, dbkey.DevKeyFile, mode)
			_, err := newDevStore().Existing(dir)
			requireExposed(t, "Existing", err)
		})
	}
	for name, replace := range map[string]func(path string) error{
		"symlink": func(path string) error {
			return errors.Join(os.Rename(path, path+".real"), os.Symlink(path+".real", path)) // the target is 0600
		},
		"directory": func(path string) error {
			return errors.Join(os.Remove(path), os.Mkdir(path, 0o700))
		},
		"fifo": func(path string) error {
			return errors.Join(os.Remove(path), unix.Mkfifo(path, 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			seedDev(t, dir)
			if err := replace(filepath.Join(dir, dbkey.DevKeyFile)); err != nil {
				t.Fatal(err)
			}
			_, err := newDevStore().Existing(dir)
			requireExposed(t, "Existing", err)
		})
	}
	for _, mode := range []fs.FileMode{0o600, 0o400} {
		t.Run(fmt.Sprintf("%#o loads", mode), func(t *testing.T) {
			dir := t.TempDir()
			want := seedDev(t, dir)
			chmod(t, dir, dbkey.DevKeyFile, mode)
			if got, err := newDevStore().Existing(dir); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("Existing = %v; want the key", err)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
		if _, err := newDevStore().Existing(dir); !errors.Is(err, dbkey.ErrKeyFileMissing) {
			t.Fatalf("Existing = %v, want ErrKeyFileMissing", err)
		}
	})
}

// An exposed key file is not a lost key: no entry point moves, replaces or
// drops anything, and after chmod 600 the same key loads.
func TestExposedKeyFileChangesNoFile(t *testing.T) {
	type call = func(s *dbkey.Store, dir string) ([]byte, error)
	calls := map[string]call{
		"Existing":    (*dbkey.Store).Existing,
		"LoadPending": (*dbkey.Store).LoadPending,
		"ForNew":      (*dbkey.Store).ForNew,
		"ForEncryption": func(s *dbkey.Store, dir string) ([]byte, error) {
			key, pending, err := s.ForEncryption(dir)
			if pending != nil {
				key = pending.Key()
			}
			return key, err
		},
		"Resume": func(s *dbkey.Store, dir string) ([]byte, error) {
			p, err := s.Resume(dir)
			if err != nil {
				return nil, err
			}
			return p.Key(), nil
		},
	}
	for _, tc := range []struct {
		name, sidecar string
		page          []byte
		calls         []string
	}{
		{"plaintext", dbkey.SidecarFile, plaintextPage, []string{"Existing", "ForNew", "ForEncryption"}},
		{"encrypted", dbkey.SidecarFile, encryptedPage, []string{"Existing", "ForNew", "ForEncryption"}},
		// A plaintext database's pending key is not Existing's to load.
		{"plaintext pending", dbkey.PendingFile, plaintextPage, []string{"LoadPending", "Resume", "ForNew", "ForEncryption"}},
		{"encrypted pending", dbkey.PendingFile, encryptedPage, []string{"Existing", "Resume", "ForNew", "ForEncryption"}},
	} {
		for _, name := range tc.calls {
			t.Run(tc.name+" "+name, func(t *testing.T) {
				dir := t.TempDir()
				want := bytes.Repeat([]byte{0x6b}, dbkey.KeyLen)
				writeFile(t, dir, tc.sidecar, sidecarJSON(t, testKeyID, dbkey.KindDev))
				writeFile(t, dir, dbkey.DevKeyFile, want)
				writeFile(t, dir, "watchtower.db", tc.page)
				chmod(t, dir, dbkey.DevKeyFile, 0o644)
				before := dirState(t, dir)
				s := newDevStore()
				_, err := calls[name](s, dir)
				requireExposed(t, name, err)
				if after := dirState(t, dir); !maps.Equal(before, after) {
					t.Fatalf("dir changed: %q -> %q", before, after)
				}
				chmod(t, dir, dbkey.DevKeyFile, 0o600)
				if got, err := calls[name](s, dir); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("%s after chmod 600 = %v; want the same key", name, err)
				}
			})
		}
	}
}

// mintCalls are the two entry points that make a key.
var mintCalls = map[string]func(s *dbkey.Store, dir string) ([]byte, error){
	"ForNew": (*dbkey.Store).ForNew,
	"ForEncryption": func(s *dbkey.Store, dir string) ([]byte, error) {
		_, pending, err := s.ForEncryption(dir)
		if err != nil {
			return nil, err
		}
		return pending.Key(), pending.Commit()
	},
}

// F29: on a disk that keeps no file permissions the new key file reads back
// as exposed. The mint takes back what it wrote; what was set aside stays.
func TestMintRefusesADiskWithoutPermissions(t *testing.T) {
	const damaged = "short"
	for name, old := range map[string]map[string]string{
		"new workspace": {},
		"old key lost": {
			dbkey.SidecarFile:  string(sidecarJSON(t, testKeyID, dbkey.KindDev)),
			dbkey.RecoveryFile: "recovery",
			dbkey.DevKeyFile:   damaged,
		},
		"lone key file": {dbkey.DevKeyFile: damaged},
	} {
		for call, mint := range mintCalls {
			t.Run(name+" "+call, func(t *testing.T) {
				dir := t.TempDir()
				want := map[string]string{"watchtower.db": string(plaintextPage)}
				writeFile(t, dir, "watchtower.db", plaintextPage)
				for file, data := range old {
					writeFile(t, dir, file, []byte(data))
					want[file+".stale-"+fixedStamp] = data
				}
				s := newDevStore()
				restore := s.SetReadBack(func(dir string) ([]byte, error) {
					chmod(t, dir, dbkey.DevKeyFile, 0o777)
					return dbkey.ReadDevKey(dir)
				})
				_, err := mint(s, dir)
				requireExposed(t, call, err)
				if got := dirFiles(t, dir); !maps.Equal(got, want) {
					t.Fatalf("dir = %q, want %q", got, want)
				}
				// On a disk that keeps permissions the next call makes the key.
				restore()
				if key, err := mint(s, dir); err != nil || len(key) != dbkey.KeyLen {
					t.Fatalf("%s on a good disk = %d bytes, %v", call, len(key), err)
				}
			})
		}
	}
}

var loneAside = dbkey.DevKeyFile + ".stale-" + fixedStamp

// F36: a dbkey.dev with no dbkey.json (a partly restored backup) may be the
// last copy of a key. A new key never overwrites it.
func TestMintKeepsALoneKeyFile(t *testing.T) {
	for _, mode := range []fs.FileMode{0o600, 0o644} {
		for call, mint := range mintCalls {
			t.Run(fmt.Sprintf("%s %#o", call, mode), func(t *testing.T) {
				dir := t.TempDir()
				old := seedDev(t, dir)
				if err := os.Remove(filepath.Join(dir, dbkey.SidecarFile)); err != nil {
					t.Fatal(err)
				}
				chmod(t, dir, dbkey.DevKeyFile, mode)
				writeFile(t, dir, "watchtower.db", plaintextPage)

				key, err := mint(newDevStore(), dir)
				if err != nil || len(key) != dbkey.KeyLen || bytes.Equal(key, old) {
					t.Fatalf("%s = %d bytes, %v; want a new key", call, len(key), err)
				}
				if got := dirFiles(t, dir)[loneAside]; got != string(old) {
					t.Fatalf("%s = %q, want the old key's bytes", loneAside, got)
				}
				checkMode(t, dir, dbkey.DevKeyFile)

				// The other half of the backup comes: the old pair loads.
				writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
				if err := os.Rename(filepath.Join(dir, loneAside), filepath.Join(dir, dbkey.DevKeyFile)); err != nil {
					t.Fatal(err)
				}
				chmod(t, dir, dbkey.DevKeyFile, 0o600)
				if got, err := newDevStore().Existing(dir); err != nil || !bytes.Equal(got, old) {
					t.Fatalf("the old pair put back = %v; want the old key", err)
				}
			})
		}
	}
}

// A mint that fails after it set the lone key file aside leaves it there.
func TestMintKeepsALoneKeyFile_FailureAfterTheRename(t *testing.T) {
	for step, arrange := range map[string]func(t *testing.T, s *dbkey.Store, dir string){
		"pending file": func(t *testing.T, s *dbkey.Store, dir string) {
			// The clock is read after the checks and before the rename:
			// another writer's pending file appears there.
			s.SetNow(func() time.Time {
				writeFile(t, dir, dbkey.PendingFile, []byte("other"))
				return fixedNow
			})
		},
		"random key": func(_ *testing.T, s *dbkey.Store, _ string) {
			s.SetRand(bytes.NewReader(make([]byte, 16))) // the key id only
		},
		"key file": func(t *testing.T, _ *dbkey.Store, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, dbkey.DevKeyFile+".tmp", "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"read back": func(_ *testing.T, s *dbkey.Store, _ string) {
			s.SetReadBack(func(string) ([]byte, error) { return nil, dbkey.ErrKeyFileExposed })
		},
	} {
		for call, mint := range mintCalls {
			t.Run(call+" "+step, func(t *testing.T) {
				dir := t.TempDir()
				old := strings.Repeat("o", dbkey.KeyLen)
				writeFile(t, dir, dbkey.DevKeyFile, []byte(old))
				s := newDevStore()
				arrange(t, s, dir)
				if _, err := mint(s, dir); err == nil {
					t.Fatal("no error")
				}
				got, err := os.ReadFile(filepath.Join(dir, loneAside))
				if err != nil || string(got) != old {
					t.Fatalf("%s = %q, %v; want the old key's bytes", loneAside, got, err)
				}
				if exists(t, dir, dbkey.SidecarFile) || exists(t, dir, dbkey.DevKeyFile) {
					t.Fatal("a failed mint left a key")
				}
			})
		}
	}
}

// A refused mint leaves the lone key file under its own name.
func TestMintKeepsALoneKeyFile_Refused(t *testing.T) {
	mint := func(s *dbkey.Store, dir string) ([]byte, error) {
		_, err := s.Mint(dir)
		return nil, err
	}
	all := []func(s *dbkey.Store, dir string) ([]byte, error){mintCalls["ForNew"], mintCalls["ForEncryption"]}
	for _, tc := range []struct {
		name, file string
		data       []byte
		calls      []func(s *dbkey.Store, dir string) ([]byte, error)
		want       error
	}{
		{"set-aside name taken", loneAside, []byte("older"), append(all, mint), fs.ErrExist},
		{"encrypted database", "watchtower.db", encryptedPage, all, dbkey.ErrKeyMissing},
		// The file may be the pending key's.
		{"pending file", dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindDev),
			[]func(s *dbkey.Store, dir string) ([]byte, error){mint}, fs.ErrExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, dbkey.DevKeyFile, []byte("old"))
			writeFile(t, dir, tc.file, tc.data)
			before := dirState(t, dir)
			for i, call := range tc.calls {
				if _, err := call(newDevStore(), dir); !errors.Is(err, tc.want) {
					t.Errorf("call %d = %v, want %v", i, err, tc.want)
				}
				if after := dirState(t, dir); !maps.Equal(before, after) {
					t.Fatalf("call %d: dir changed: %q -> %q", i, before, after)
				}
			}
		})
	}
}
