package dbencrypt

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
)

func TestRun_InUse(t *testing.T) {
	w := plainWorkspace(t)
	h := startHelper(t, "reader", w.path(Files[0]))
	if got := h.waitLine(t); got != "ready" {
		t.Fatalf("helper said %q", got)
	}
	before, err := os.ReadFile(w.path(Files[0]))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := w.run()
	took := time.Since(start)
	if !errors.Is(err, ErrInUse) || res.Skipped != "in_use" {
		t.Fatalf("Run = %+v, %v; want ErrInUse", res, err)
	}
	if took > inUseBusy+3*time.Second {
		t.Errorf("took %v, want about %v", took, inUseBusy)
	}
	after, err := os.ReadFile(w.path(Files[0]))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("watchtower.db changed")
	}
	assertWAL(t, w.path(Files[0]))
	assertNotExist(t, w.path(Files[0]+SuffixEncrypting))
	if w.failures() != 0 {
		t.Error("counted")
	}
}

// TestRun_OpenedBeforeTheSwap: a process that opened the plaintext (after
// it left WAL, before the exclusive lock) and then waits on the lock to
// write meets the retired file: SQLITE_NOTADB, and it never leaves a
// -journal, -wal or -shm under the live name.
func TestRun_OpenedBeforeTheSwap(t *testing.T) {
	w := plainWorkspace(t)
	var h *helper
	setHook(t, func(at stage, name string) error {
		if name != Files[0] {
			return nil
		}
		if at == stageDeleteMode {
			h = startHelper(t, "writer", w.path(Files[0]))
			if got := h.waitLine(t); got != "ready" {
				t.Fatalf("helper said %q", got)
			}
		}
		if at == stageExported {
			// The exclusive lock is held: the helper's INSERT waits on it.
			if _, err := h.stdin.Write([]byte("go\n")); err != nil {
				t.Fatal(err)
			}
			time.Sleep(300 * time.Millisecond)
		}
		if at == stageSwapped {
			// Nothing under the live name pairs with the new file yet: the
			// source left WAL (its -wal/-shm went) and the copy's were
			// removed when it closed. Any -wal/-shm after this point was made
			// by a connection to the new file.
			for _, c := range []string{"-wal", "-shm", "-journal"} {
				assertNotExist(t, w.path(Files[0]+c))
			}
			select {
			case err := <-h.done:
				h.done <- err
				t.Errorf("the helper finished before the swap (%v): it never waited on the lock", err)
			default:
			}
		}
		return nil
	})
	w.mustRun()
	hook = nil
	if h == nil {
		t.Fatal("the helper never started")
	}
	err := h.wait(t, 40*time.Second)
	if err == nil || !strings.Contains(h.stderr.String(), "file is not a database") {
		t.Fatalf("helper exit %v, stderr %q; want SQLITE_NOTADB", err, h.stderr.String())
	}
	assertNotExist(t, w.path(Files[0]+"-journal"))
	w.assertState(Files[0], dbfile.Encrypted)
	w.restart()
	d, err := db.OpenExisting(w.path(Files[0]), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var quick string
	if err := d.QueryRow(`PRAGMA quick_check`).Scan(&quick); err != nil || quick != "ok" {
		t.Fatalf("quick_check %q, %v", quick, err)
	}
	var late int
	if err := d.QueryRow(`SELECT count(*) FROM db_maintenance WHERE key = 'late'`).Scan(&late); err != nil || late != 0 {
		t.Errorf("the late insert landed: %d, %v", late, err)
	}
	w.assertRowsIntact()
}
