package dbencrypt

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/fsutil"
)

// Options.KeepLostKey: the run a Linux daemon makes by itself. It replaces no
// key and goes back from no swap, whatever state the key files are in.

// devWorkspace is plainWorkspace on a computer with no Keychain.
func devWorkspace(t *testing.T) *ws {
	t.Helper()
	w := plainWorkspace(t)
	w.install(dbkey.NewStore(nil))
	return w
}

func (w *ws) runKeeping() (Result, error) {
	w.t.Helper()
	opts := w.opts()
	opts.KeepLostKey = true
	return Run(context.Background(), w.dir, opts)
}

// moveAway renames name out of the way and returns the way back.
func (w *ws) moveAway(name string) (back func()) {
	w.t.Helper()
	aside := w.path(name + ".kept")
	if err := os.Rename(w.path(name), aside); err != nil {
		w.t.Fatal(err)
	}
	return func() {
		w.t.Helper()
		if err := os.Rename(aside, w.path(name)); err != nil {
			w.t.Fatal(err)
		}
	}
}

func TestRunKeepingALostKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose func(t *testing.T, w *ws)
		want error
	}{
		{"its key file is gone", func(t *testing.T, w *ws) {
			w.mustSaveSecret(1, secretValue)
			w.moveAway(dbkey.DevKeyFile)
		}, dbkey.ErrKeyFileMissing},
		{"a key file alone", func(t *testing.T, w *ws) {
			w.mustSaveSecret(1, secretValue)
			w.moveAway(dbkey.SidecarFile)
		}, dbkey.ErrKeyMissing},
		{"no key file but a sign-in", func(t *testing.T, w *ws) {
			w.mustSaveSecret(1, secretValue)
			w.moveAway(dbkey.SidecarFile)
			w.moveAway(dbkey.DevKeyFile)
		}, dbkey.ErrKeyMissing},
		{"a pending file whose key is gone", func(t *testing.T, w *ws) {
			writeSidecar(t, w.dir, dbkey.PendingFile, lostKeyID, dbkey.KindDev)
		}, dbkey.ErrKeyFileMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := devWorkspace(t)
			tc.lose(t, w)
			w.install(dbkey.NewStore(nil))
			before := snapshot(t, w.dir)
			res, err := w.runKeeping()
			if !errors.Is(err, tc.want) || !errors.Is(err, dbkey.ErrKeyMissing) {
				t.Fatalf("Run = %+v, %v; want %v", res, err, tc.want)
			}
			if res.Failures != 0 || res.GaveUp || w.failures() != 0 {
				t.Errorf("a key error counted toward the limit: %+v", res)
			}
			for name, sum := range before {
				if name != Files[0] && snapshot(t, w.dir)[name] != sum {
					t.Errorf("%s changed", name)
				}
			}
			if after := snapshot(t, w.dir); len(after) != len(before) {
				t.Errorf("%d files after the run, %d before", len(after), len(before))
			}
			w.assertState(Files[0], dbfile.Plaintext)
			w.assertRowsIntact()
			// The run a person starts still replaces the key.
			w.mustRun()
			w.assertAllEncrypted()
			w.assertRowsIntact()
		})
	}
}

// Without a key file and without a sign-in there is no key to lose, also in a
// database older than the table of sign-ins.
func TestRunKeepingALostKey_MakesTheFirstKey(t *testing.T) {
	for _, table := range []string{"an empty table", "no table"} {
		t.Run(table, func(t *testing.T) {
			w := devWorkspace(t)
			if table == "no table" {
				d, err := db.OpenExistingRW(w.path(Files[0]), time.Second)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.Exec(`DROP TABLE account_secrets`); err != nil {
					t.Fatal(err)
				}
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if res, err := w.runKeeping(); err != nil || len(res.Files) != len(Files) {
				t.Fatalf("Run = %+v, %v; want both files", res, err)
			}
			w.assertAllEncrypted()
			w.assertRowsIntact()
		})
	}
}

// swappedWithAPromotedKey is a kill right after name's swap, then an opener
// that made the key current and wrote the row "late" into watchtower.db.
func swappedWithAPromotedKey(t *testing.T, name string) *ws {
	t.Helper()
	w := devWorkspace(t)
	w.crashAt(stageSwapped, name)
	w.install(dbkey.NewStore(nil))
	d, err := db.OpenExistingRW(w.path(Files[0]), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES ('late', 'write')`); err != nil {
		t.Fatal(err)
	}
	if !w.exists(dbkey.SidecarFile) {
		t.Fatal("the opener did not make the key current")
	}
	return w
}

func (w *ws) lateRow() bool {
	w.t.Helper()
	d, err := db.OpenExisting(w.path(Files[0]), 5*time.Second)
	if err != nil {
		w.t.Fatal(err)
	}
	defer d.Close()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM db_maintenance WHERE key = 'late'`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n == 1
}

// F38: a swapped database may hold rows written after the swap, so without
// its key the run changes nothing; with it back, the leftover is retired.
func TestRunKeepingALostKey_NeverGoesBackFromASwap(t *testing.T) {
	for _, name := range Files {
		for _, tc := range []struct {
			name string
			lose func(t *testing.T, w *ws) (back func())
			want error
		}{
			{"no dbkey.json", func(_ *testing.T, w *ws) func() {
				return w.moveAway(dbkey.SidecarFile)
			}, dbkey.ErrKeyFileMissing},
			{"another key", func(t *testing.T, w *ws) func() {
				back := w.moveAway(dbkey.DevKeyFile)
				writeFile(t, w.path(dbkey.DevKeyFile), string(bytes.Repeat([]byte{0x7c}, dbkey.KeyLen)))
				return back
			}, db.ErrWrongKey},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				w := swappedWithAPromotedKey(t, name)
				back := tc.lose(t, w)
				before := snapshot(t, w.dir)
				for range 2 {
					w.install(dbkey.NewStore(nil))
					if res, err := w.runKeeping(); !errors.Is(err, tc.want) || len(res.Files) != 0 {
						t.Fatalf("Run = %+v, %v; want %v", res, err, tc.want)
					}
					assertSnapshot(t, w.dir, before)
				}
				back()
				w.install(dbkey.NewStore(nil))
				if _, err := w.runKeeping(); err != nil {
					t.Fatalf("Run with the key back: %v", err)
				}
				w.assertAllEncrypted()
				w.assertRowsIntact()
				if !w.lateRow() {
					t.Error("the row written after the swap is gone")
				}
			})
		}
	}
	t.Run("the run a person starts still goes back", func(t *testing.T) {
		w := swappedWithAPromotedKey(t, Files[0])
		w.moveAway(dbkey.SidecarFile)
		w.install(dbkey.NewStore(nil))
		w.mustRun()
		w.assertAllEncrypted()
		w.assertRowsIntact()
		if w.lateRow() {
			t.Error("the row written after the swap survived a rollback")
		}
	})
}

// A disk that refuses the swap after the probe passed: the new key stays
// pending, so the next run by itself goes on with it. Dropped, it would leave
// dbkey.dev alone, which such a run never replaces.
func TestRunKeepingALostKey_KeepsItsKeyWhenTheSwapIsRefused(t *testing.T) {
	w := devWorkspace(t)
	prev := swapFiles
	t.Cleanup(func() { swapFiles = prev })
	calls := 0
	swapFiles = func(a, b string) error {
		if calls++; calls > 1 {
			return fsutil.ErrSwapUnsupported
		}
		return prev(a, b)
	}
	if _, err := w.runKeeping(); !errors.Is(err, ErrUnsupportedFS) {
		t.Fatalf("Run = %v; want ErrUnsupportedFS", err)
	}
	id := w.pendingSidecar().KeyID
	swapFiles = prev
	w.install(dbkey.NewStore(nil))
	if _, err := w.runKeeping(); err != nil {
		t.Fatalf("the next run: %v", err)
	}
	w.assertAllEncrypted()
	if got := w.sidecar().KeyID; got != id {
		t.Errorf("key %s, want the first run's %s", got, id)
	}
}
