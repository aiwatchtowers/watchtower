package dbencrypt

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

// checkReadsOnly runs CheckDir and fails when it changed the directory: a
// file, a byte or the directory's mtime.
func checkReadsOnly(t *testing.T, w *ws, opts Options) Check {
	t.Helper()
	before := snapshot(t, w.dir)
	beforeNames := dirNames(t, w.dir)
	info, err := os.Stat(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := CheckDir(w.dir, opts)
	if err != nil {
		t.Fatalf("CheckDir: %v", err)
	}
	assertSnapshot(t, w.dir, before)
	if got := dirNames(t, w.dir); !slices.Equal(got, beforeNames) {
		t.Errorf("files %v, before %v", got, beforeNames)
	}
	if after, err := os.Stat(w.dir); err != nil || !after.ModTime().Equal(info.ModTime()) {
		t.Errorf("the directory's mtime changed (%v)", err)
	}
	return c
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func size(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func TestCheckDir_Fields(t *testing.T) {
	t.Run("plaintext", func(t *testing.T) {
		w := plainWorkspace(t)
		c := checkReadsOnly(t, w, w.opts())
		dbBytes := size(t, w.path(Files[0])) + size(t, w.path(Files[1]))
		want := Check{Due: true, Reason: "plaintext", Files: Files, DBBytes: dbBytes,
			FreeDiskBytes: 1 << 50, NeedsDiskBytes: 2 * dbBytes, DiskOK: true}
		if !equalCheck(c, want) {
			t.Errorf("CheckDir = %+v, want %+v", c, want)
		}
		if len(w.kc.Calls()) == 0 {
			t.Error("the capability was not asked")
		}
	})
	t.Run("short disk", func(t *testing.T) {
		w := plainWorkspace(t)
		t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 10, nil }))
		c := checkReadsOnly(t, w, w.opts())
		if !c.Due || c.DiskOK || c.FreeDiskBytes != 10 {
			t.Errorf("CheckDir = %+v", c)
		}
	})
	t.Run("leftover", func(t *testing.T) {
		w := plainWorkspace(t)
		w.crashAt(stageExported, Files[0])
		w.restart()
		c := checkReadsOnly(t, w, w.opts())
		if !c.Due || c.Reason != "leftover" || c.Swapped || !slices.Equal(c.Files, Files) {
			t.Errorf("CheckDir = %+v", c)
		}
	})
	t.Run("all encrypted", func(t *testing.T) {
		w := plainWorkspace(t)
		w.mustRun()
		w.restart()
		c := checkReadsOnly(t, w, w.opts())
		if !equalCheck(c, Check{Files: []string{}, DiskOK: true}) {
			t.Errorf("CheckDir = %+v", c)
		}
	})
	for name, kc := range map[string]dbkey.Keychain{"no entitlement": dbkeytest.NoEntitlement(), "unsupported": nil} {
		t.Run("no_keychain/"+name, func(t *testing.T) {
			w := plainWorkspace(t)
			w.install(dbkey.NewStore(kc))
			c := checkReadsOnly(t, w, w.opts())
			if c.Due || c.Skipped != "no_keychain" {
				t.Errorf("CheckDir = %+v", c)
			}
		})
	}
	t.Run("gave_up", func(t *testing.T) {
		w := plainWorkspace(t)
		d, err := db.OpenExistingRW(w.path(Files[0]), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for range db.EncryptMaxFailures {
			if _, err := db.CountEncryptFailure(d, testVersion); err != nil {
				t.Fatal(err)
			}
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		c := checkReadsOnly(t, w, w.opts())
		if c.Due || c.Skipped != "gave_up" || c.Failures != db.EncryptMaxFailures {
			t.Errorf("CheckDir = %+v", c)
		}
		next := w.opts()
		next.Version = "1.1.0"
		if c := checkReadsOnly(t, w, next); !c.Due || c.Skipped != "" || c.Failures != 0 {
			t.Errorf("a new version: CheckDir = %+v", c)
		}
	})
	t.Run("restored", func(t *testing.T) {
		w := plainWorkspace(t)
		writeMarker(t, w.dir, `{"state":"restored","version":"`+testVersion+`","stamp":"20261201T000000Z"}`)
		if c := checkReadsOnly(t, w, w.opts()); c.Due || c.Skipped != "restored" {
			t.Errorf("this version: CheckDir = %+v", c)
		}
		next := w.opts()
		next.Version = "1.1.0"
		if c := checkReadsOnly(t, w, next); !c.Due || c.Skipped != "" {
			t.Errorf("another version: CheckDir = %+v", c)
		}
	})
	t.Run("encrypted watchtower.db, plaintext agentlog.db", func(t *testing.T) {
		w := encryptedWatchtower(t, dbkeytest.NewFakeKeychain(testGroup))
		c := checkReadsOnly(t, w, w.opts())
		if !c.Due || c.Reason != "plaintext" || !slices.Equal(c.Files, []string{Files[1]}) {
			t.Errorf("CheckDir = %+v", c)
		}
	})
	t.Run("pending beside an encrypted watchtower.db", func(t *testing.T) {
		w := encryptedWatchtower(t, dbkeytest.NewFakeKeychain(testGroup))
		if err := os.Rename(w.path(dbkey.SidecarFile), w.path(dbkey.PendingFile)); err != nil {
			t.Fatal(err)
		}
		w.restart()
		c := checkReadsOnly(t, w, w.opts())
		if !c.Due || c.Reason != "leftover" || !slices.Equal(c.Files, Files) {
			t.Errorf("CheckDir = %+v", c)
		}
		if w.exists(dbkey.SidecarFile) {
			t.Error("the check promoted the pending key")
		}
	})
}

// equalCheck compares two checks, Files by content.
func equalCheck(a, b Check) bool {
	return slices.Equal(a.Files, b.Files) && a.Due == b.Due && a.Reason == b.Reason &&
		a.DBBytes == b.DBBytes && a.WALBytes == b.WALBytes && a.FreeDiskBytes == b.FreeDiskBytes &&
		a.NeedsDiskBytes == b.NeedsDiskBytes && a.DiskOK == b.DiskOK && a.Skipped == b.Skipped &&
		a.Failures == b.Failures && a.Swapped == b.Swapped
}

func TestCheckDir_SwappedState(t *testing.T) {
	w, _ := swappedWorkspace(t, Files[0])
	c := checkReadsOnly(t, w, w.opts())
	if !c.Due || !c.Swapped || c.Reason != "leftover" {
		t.Fatalf("CheckDir = %+v", c)
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["swapped"] != true {
		t.Errorf("JSON %s", data)
	}
}

// The Check keys are the contract Task 6 pins and the Desktop decodes.
func TestCheck_JSONKeys(t *testing.T) {
	data, err := json.Marshal(Check{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"db_bytes", "disk_ok", "due", "failures", "files", "free_disk_bytes",
		"needs_disk_bytes", "reason", "skipped", "swapped", "wal_bytes"}
	if !slices.Equal(keys, want) {
		t.Errorf("keys %v, want %v", keys, want)
	}
}
