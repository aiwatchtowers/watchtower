package dbencrypt

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/fsutil"
)

const (
	// helperKeyEnv carries the hex key of the keyed-holder helper.
	helperKeyEnv = "DBENCRYPT_TEST_HELPER_KEY"
	// restoreStamp is the set-aside stamp of setRestoreNow's default time.
	restoreStamp = "20261215T101500Z"
)

var restoreTime = time.Date(2026, 12, 15, 10, 15, 0, 0, time.UTC)

// restoreHelpers are the restore tests' child modes (runHelper dispatches
// to them).
var restoreHelpers = map[string]func(path string) int{
	// keyed-holder opens the encrypted file with the key in helperKeyEnv,
	// writes a row (frames in its -wal), prints ready and, when stdin
	// closes, exits without closing the database: the frames stay in the
	// -wal, as a killed process leaves them.
	"keyed-holder": func(path string) int {
		key, err := hex.DecodeString(os.Getenv(helperKeyEnv))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		d := openPrivate(path, "mode=rw", key)
		if _, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES ('held', 'frame')`); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		os.Exit(0)
		return 0
	},
	// keyed-writer opens the encrypted file with the key in helperKeyEnv
	// and writes a row, printing "wrote" or "refused" (the error on
	// stderr).
	"keyed-writer": func(path string) int {
		key, err := hex.DecodeString(os.Getenv(helperKeyEnv))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		d := openPrivate(path, "mode=rw", key)
		defer d.Close()
		if _, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES ('late', 'frame')`); err != nil {
			fmt.Fprintln(os.Stderr, err)
			fmt.Println("refused")
			return 0
		}
		fmt.Println("wrote")
		return 0
	},
	// shm-holder takes a shared lock on the dead-man byte of path (a -shm
	// file), as an open SQLite connection holds it, prints ready and keeps
	// it until stdin closes.
	"shm-holder": func(path string) int {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		defer f.Close()
		lk := unix.Flock_t{Type: unix.F_RDLCK, Whence: io.SeekStart, Start: shmDeadManByte, Len: 1}
		if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return 0
	},
	// shm-probe tries the restore's lock on path (a -shm file) and prints
	// held or free.
	"shm-probe": func(path string) int {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		defer f.Close()
		lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: shmDeadManByte, Len: 1}
		switch err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); {
		case err == nil:
			fmt.Println("free")
		case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EACCES):
			fmt.Println("held")
		default:
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	},
}

// setRestoreNow fixes the restore's stamp time.
func setRestoreNow(t *testing.T, at time.Time) {
	t.Helper()
	prev := restoreNow
	restoreNow = func() time.Time { return at }
	t.Cleanup(func() { restoreNow = prev })
}

func (w *ws) restore() (RestoreResult, error) {
	w.t.Helper()
	return RestorePlaintext(context.Background(), w.dir, w.opts())
}

// swappedForRestore is a workspace where a run crashed right after the swap
// of watchtower.db (afterSwapHook): the encrypted file under the name, the
// plaintext original at watchtower.db.encrypting, the minted key still
// pending. The process is a new one (no cached key) on the same Keychain.
func swappedForRestore(t *testing.T) *ws {
	t.Helper()
	setRestoreNow(t, restoreTime)
	w := plainWorkspace(t)
	w.crashAt(stageSwapped, Files[0])
	w.restart()
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertState(Files[0]+SuffixEncrypting, dbfile.Plaintext)
	return w
}

// lostKeyWorkspace is swappedForRestore on a wiped Keychain: the key is gone
// for good (ErrKeyMissing).
func lostKeyWorkspace(t *testing.T) *ws {
	t.Helper()
	w := swappedForRestore(t)
	w.kc.Wipe()
	w.restart()
	return w
}

func (w *ws) hash(name string) string {
	w.t.Helper()
	data, err := os.ReadFile(w.path(name))
	if err != nil {
		w.t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (w *ws) marker() *Restore {
	w.t.Helper()
	m, err := ReadRestore(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	return m
}

// unreadable lists the workspace's *.unreadable-* names.
func (w *ws) unreadable() []string {
	w.t.Helper()
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Name(), ".unreadable-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// crashRestoreAt runs RestorePlaintext with a hook that crashes at stage
// (for any file), as a killed process.
func (w *ws) crashRestoreAt(at stage) {
	w.t.Helper()
	setHook(w.t, func(s stage, _ string) error {
		if s == at {
			panic(errCrash)
		}
		return nil
	})
	crashed := func() (crashed bool) {
		defer func() {
			if p := recover(); p != nil {
				if p != errCrash { //nolint:errorlint // the panic value itself
					panic(p)
				}
				crashed = true
			}
		}()
		_, _ = w.restore()
		return false
	}()
	hook = nil
	if !crashed {
		w.t.Fatalf("the restore never reached %s", at)
	}
}

// assertWatchtowerRestored is the state a finished restore of watchtower.db
// leaves (encHash: the encrypted file's bytes before the restore): the
// plaintext under the name with every row, the encrypted file set aside
// unchanged, no temp, the key files set aside, no -wal/-shm of the
// encrypted file beside the plaintext, the marker "restored" under
// testVersion, and CheckDir skipping "restored".
func (w *ws) assertWatchtowerRestored(encHash string) {
	w.t.Helper()
	name := Files[0]
	aside := dbkey.SetAsideName(name, restoreStamp)
	w.assertState(name, dbfile.Plaintext)
	w.assertState(aside, dbfile.Encrypted)
	if got := w.hash(aside); got != encHash {
		w.t.Errorf("%s is not the encrypted file's bytes", aside)
	}
	for _, p := range withCompanions(name + SuffixEncrypting) {
		assertNotExist(w.t, w.path(p))
	}
	// No -wal beside the plaintext; a -shm may stay (the lock's, or the
	// encrypted file's: the next connection reinitialises it).
	assertNotExist(w.t, w.path(name+"-wal"))
	assertNotExist(w.t, w.path(dbkey.SetAsideName(name+"-shm", restoreStamp)))
	for _, k := range []string{dbkey.SidecarFile, dbkey.PendingFile} {
		assertNotExist(w.t, w.path(k))
	}
	if !w.exists(dbkey.SetAsideName(dbkey.PendingFile, restoreStamp)) {
		w.t.Errorf("%s not set aside", dbkey.PendingFile)
	}
	m := w.marker()
	if m == nil || m.State != RestoreRestored || m.Version != testVersion || m.Stamp != restoreStamp {
		w.t.Fatalf("marker %+v; want restored under %s, stamp %s", m, testVersion, restoreStamp)
	}
	c, err := CheckDir(w.dir, w.opts())
	if err != nil || c.Skipped != "restored" || c.Due {
		w.t.Errorf("CheckDir = %+v, %v; want skipped restored", c, err)
	}
	w.assertRowsIntact()
}

func TestRestore_SwappedWatchtowerDB(t *testing.T) {
	w := lostKeyWorkspace(t)
	encHash := w.hash(Files[0])
	res, err := w.restore()
	if err != nil {
		t.Fatalf("RestorePlaintext: %v", err)
	}
	want := RestoreResult{
		Restored: true,
		Files:    []string{Files[0]},
		SetAside: []string{
			dbkey.SetAsideName(Files[0], restoreStamp),
			dbkey.SetAsideName(dbkey.PendingFile, restoreStamp),
		},
	}
	if !slices.Equal(res.Files, want.Files) || !slices.Equal(res.SetAside, want.SetAside) || !res.Restored {
		t.Errorf("result %+v; want %+v", res, want)
	}
	w.assertWatchtowerRestored(encHash)
	w.assertState(Files[1], dbfile.Plaintext)

	// Under a new version the step is due again, with a fresh key.
	created := w.calls("CreateSEKey")
	opts := w.opts()
	opts.Version = "2.0.0"
	c, err := CheckDir(w.dir, opts)
	if err != nil || !c.Due || c.Skipped != "" {
		t.Fatalf("CheckDir under a new version = %+v, %v; want due", c, err)
	}
	if res, err := Run(context.Background(), w.dir, opts); err != nil || !res.Encrypted {
		t.Fatalf("Run under a new version = %+v, %v", res, err)
	}
	if n := w.calls("CreateSEKey") - created; n != 1 {
		t.Errorf("%d CreateSEKey calls, want 1", n)
	}
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertRowsIntact()
}

// TestRestore_WALSetAsideWithTheEncryptedFile: the encrypted file's -wal
// leaves the name before the swap back, so it never pairs with the
// plaintext, and ends up as the set-aside file's own; the -shm stays where
// it is.
func TestRestore_WALSetAsideWithTheEncryptedFile(t *testing.T) {
	w := lostKeyWorkspace(t)
	writeFile(t, w.path(Files[0]+"-wal"), "encrypted wal")
	writeFile(t, w.path(Files[0]+"-shm"), "encrypted shm")
	setHook(t, func(at stage, name string) error {
		if at == stageRestoreSwapped {
			assertNotExist(t, w.path(name+"-wal"))
		}
		return nil
	})
	res, err := w.restore()
	if err != nil {
		t.Fatalf("RestorePlaintext: %v", err)
	}
	aside := dbkey.SetAsideName(Files[0]+"-wal", restoreStamp)
	if got, err := os.ReadFile(w.path(aside)); err != nil || string(got) != "encrypted wal" {
		t.Errorf("-wal set aside as %q, %v", got, err)
	}
	if !slices.Contains(res.SetAside, aside) {
		t.Errorf("set_aside %v lacks %s", res.SetAside, aside)
	}
	assertNotExist(t, w.path(Files[0]+"-wal"))
	if got, err := os.ReadFile(w.path(Files[0] + "-shm")); err != nil || string(got) != "encrypted shm" {
		t.Errorf("-shm: %q, %v; want it left in place", got, err)
	}
	assertNotExist(t, w.path(dbkey.SetAsideName(Files[0]+"-shm", restoreStamp)))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// encryptWithForeignKey replaces name with an encrypted database under a
// key the workspace never had.
func encryptWithForeignKey(t *testing.T, path string) {
	t.Helper()
	for _, p := range withCompanions(path) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	other := make([]byte, dbkey.KeyLen)
	for i := range other {
		other[i] = byte(0x30 + i)
	}
	d := openPrivate(path, "mode=rwc", other)
	for _, q := range []string{`PRAGMA journal_mode = WAL`, `CREATE TABLE t (x)`} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

// agentlogBesideStage2 is an encrypted watchtower.db with a working
// sidecar, and agentlog.db swapped: encrypted under a key that is gone,
// beside its plaintext original.
func agentlogBesideStage2(t *testing.T) *ws {
	t.Helper()
	setRestoreNow(t, restoreTime)
	w := plainWorkspace(t)
	w.mustRun()
	data, err := os.ReadFile(filepath.Join(template(t), Files[1]))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.path(Files[1]+SuffixEncrypting), data, 0o600); err != nil {
		t.Fatal(err)
	}
	encryptWithForeignKey(t, w.path(Files[1]))
	w.restart()
	return w
}

func TestRestore_AgentlogBesideStage2DB(t *testing.T) {
	w := agentlogBesideStage2(t)
	wtHash, sidecarHash := w.hash(Files[0]), w.hash(dbkey.SidecarFile)
	res, err := w.restore()
	if err != nil {
		t.Fatalf("RestorePlaintext: %v", err)
	}
	if !res.Restored || !slices.Equal(res.Files, []string{Files[1]}) {
		t.Errorf("result %+v", res)
	}
	w.assertState(Files[1], dbfile.Plaintext)
	w.assertState(dbkey.SetAsideName(Files[1], restoreStamp), dbfile.Encrypted)
	if w.hash(Files[0]) != wtHash {
		t.Error("watchtower.db changed")
	}
	if w.hash(dbkey.SidecarFile) != sidecarHash {
		t.Error("the sidecar changed")
	}
	if got := w.unreadable(); !slices.Equal(got, []string{dbkey.SetAsideName(Files[1], restoreStamp)}) {
		t.Errorf("set aside %v; want only agentlog.db", got)
	}
	if m := w.marker(); m == nil || m.State != RestoreRestored {
		t.Errorf("marker %+v", m)
	}
}

// TestRestore_ResumeLeavesEncryptedMainWithNoTemp: a resume finishes only
// the marker for a database with no temp beside it, never touching an
// encrypted one (the Stage 2 watchtower.db during an agentlog.db restore).
func TestRestore_ResumeLeavesEncryptedMainWithNoTemp(t *testing.T) {
	for _, at := range []stage{stageRestoreMarked, stageRestoreSetAside} {
		t.Run(string(at), func(t *testing.T) {
			w := agentlogBesideStage2(t)
			wtHash, sidecarHash := w.hash(Files[0]), w.hash(dbkey.SidecarFile)
			w.crashRestoreAt(at)
			if res, err := w.run(); err != nil || res.Skipped != "restored" {
				t.Fatalf("Run = %+v, %v; want skipped restored", res, err)
			}
			if w.hash(Files[0]) != wtHash || w.hash(dbkey.SidecarFile) != sidecarHash {
				t.Error("watchtower.db or its sidecar changed")
			}
			w.assertState(Files[1], dbfile.Plaintext)
			w.assertState(dbkey.SetAsideName(Files[1], restoreStamp), dbfile.Encrypted)
			if m := w.marker(); m == nil || m.State != RestoreRestored {
				t.Errorf("marker %+v", m)
			}
		})
	}
}

// assertRefusedUnchanged: err is want, the files are before, no marker.
func (w *ws) assertRefusedUnchanged(err, want error, before map[string]string) {
	w.t.Helper()
	if !errors.Is(err, want) {
		w.t.Fatalf("RestorePlaintext: %v; want %v", err, want)
	}
	assertSnapshot(w.t, w.dir, before)
	assertNotExist(w.t, w.path(RestoreMarker))
}

func TestRestore_KeyWorksRefused(t *testing.T) {
	w := swappedForRestore(t)
	before := snapshot(t, w.dir)
	_, err := w.restore()
	w.assertRefusedUnchanged(err, ErrKeyWorks, before)
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertState(Files[0]+SuffixEncrypting, dbfile.Plaintext)
}

func TestRestore_WriterLoadedKeyBetweenSwapAndRestore(t *testing.T) {
	w := swappedForRestore(t)
	d, err := db.OpenExistingRW(w.path(Files[0]), 5*time.Second)
	if err != nil {
		t.Fatalf("OpenExistingRW: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES ('late', 'write')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	w.restart()
	if _, err := w.restore(); !errors.Is(err, ErrKeyWorks) {
		t.Fatalf("RestorePlaintext: %v; want ErrKeyWorks", err)
	}
	d, err = db.OpenExisting(w.path(Files[0]), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var v string
	if err := d.QueryRow(`SELECT value FROM db_maintenance WHERE key = 'late'`).Scan(&v); err != nil || v != "write" {
		t.Errorf("the write is gone: %q, %v", v, err)
	}
	if got := w.unreadable(); len(got) != 0 {
		t.Errorf("set aside %v", got)
	}
	assertNotExist(t, w.path(RestoreMarker))
}

func TestRestore_CachedKeyHolderRefused(t *testing.T) {
	w := swappedForRestore(t)
	key, err := w.store.LoadPending(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperKeyEnv, hex.EncodeToString(key))
	h := startHelper(t, "keyed-holder", w.path(Files[0]))
	if line := h.waitLine(t); line != "ready" {
		t.Fatalf("helper: %q", line)
	}
	w.kc.Wipe()
	w.restart()
	before := snapshot(t, w.dir)
	_, err = w.restore()
	w.assertRefusedUnchanged(err, ErrInUse, before)

	_ = h.stdin.Close()
	if err := h.wait(t, 10*time.Second); err != nil {
		t.Fatalf("helper: %v (stderr %q)", err, h.stderr.String())
	}
	if _, err := w.restore(); err != nil {
		t.Fatalf("RestorePlaintext after the holder exited: %v", err)
	}
	w.assertState(Files[0], dbfile.Plaintext)
	aside := w.path(dbkey.SetAsideName(Files[0], restoreStamp))
	if n, err := fileSize(aside + "-wal"); err != nil || n == 0 {
		t.Fatalf("no -wal beside the set-aside file (%d, %v)", n, err)
	}
	// The frames pair with the set-aside file: the key reads the row.
	d := openPrivate(aside, "mode=rw", key)
	var v string
	if err := d.QueryRow(`SELECT value FROM db_maintenance WHERE key = 'held'`).Scan(&v); err != nil || v != "frame" {
		t.Errorf("the held frame: %q, %v", v, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	// The holder's -shm stayed beside the plaintext, stale: the next
	// connection reinitialises it, and the plaintext reads and writes in
	// WAL as it should.
	if n, err := fileSize(w.path(Files[0] + "-shm")); err != nil || n == 0 {
		t.Fatalf("no stale -shm beside the plaintext (%d, %v)", n, err)
	}
	assertStaleSHMHarmless(t, w)
}

// assertStaleSHMHarmless opens the restored plaintext beside a stale -shm,
// switches it to WAL, writes and reads back, and checks every row.
func assertStaleSHMHarmless(t *testing.T, w *ws) {
	t.Helper()
	d, err := db.OpenExistingRW(w.path(Files[0]), 5*time.Second)
	if err != nil {
		t.Fatalf("OpenExistingRW: %v", err)
	}
	var mode string
	if err := d.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode: %q, %v", mode, err)
	}
	if _, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES ('after', 'restore')`); err != nil {
		t.Fatal(err)
	}
	var check string
	if err := d.QueryRow(`PRAGMA quick_check`).Scan(&check); err != nil || check != "ok" {
		t.Errorf("quick_check: %q, %v", check, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	w.assertRowsIntact()
	d, err = db.OpenExisting(w.path(Files[0]), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var v string
	if err := d.QueryRow(`SELECT value FROM db_maintenance WHERE key = 'after'`).Scan(&v); err != nil || v != "restore" {
		t.Errorf("the write after the restore: %q, %v", v, err)
	}
}

// TestRestore_CachedKeyHolderReconnectsDuringRestore: a process that cached
// the key and tries to connect while the restore holds the -shm lock (at
// the -wal set-aside) is refused; no frame of its ends up beside the
// restored plaintext.
func TestRestore_CachedKeyHolderReconnectsDuringRestore(t *testing.T) {
	w := swappedForRestore(t)
	key, err := w.store.LoadPending(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperKeyEnv, hex.EncodeToString(key))
	w.kc.Wipe()
	w.restart()
	var line, stderr string
	setHook(t, func(at stage, name string) error {
		if at == stageRestoreWALAside {
			h := startHelper(t, "keyed-writer", w.path(name))
			line = h.waitLine(t)
			_ = h.wait(t, 30*time.Second)
			stderr = h.stderr.String()
		}
		return nil
	})
	if _, err := w.restore(); err != nil {
		t.Fatalf("RestorePlaintext: %v", err)
	}
	if line != "refused" {
		t.Errorf("the reconnecting writer: %q (stderr %q); want refused", line, stderr)
	}
	assertNotExist(t, w.path(Files[0]+"-wal"))
	w.assertState(Files[0], dbfile.Plaintext)
	w.assertRowsIntact()
	assertStaleSHMHarmless(t, w)
}

// TestRestore_SHMLockHeldUntilSwapBack (C11): the -shm lock — on a -shm the
// restore creates, there being none — is held from before the key proof
// through the swap back and released right after it.
func TestRestore_SHMLockHeldUntilSwapBack(t *testing.T) {
	w := lostKeyWorkspace(t)
	shm := w.path(Files[0] + "-shm")
	probe := func() string {
		h := startHelper(t, "shm-probe", shm)
		line := h.waitLine(t)
		if err := h.wait(t, 10*time.Second); err != nil {
			t.Fatalf("probe: %v (stderr %q)", err, h.stderr.String())
		}
		return line
	}
	seen := map[stage]string{}
	setHook(t, func(at stage, _ string) error {
		if at == stageRestoreProve || at == stageRestoreWALAside || at == stageRestoreSwapped {
			seen[at] = probe()
		}
		return nil
	})
	if _, err := w.restore(); err != nil {
		t.Fatalf("RestorePlaintext: %v", err)
	}
	if seen[stageRestoreProve] != "held" || seen[stageRestoreWALAside] != "held" || seen[stageRestoreSwapped] != "free" {
		t.Errorf("lock at the proof, before and after the swap back: %v; want held at both, then free", seen)
	}
}

// TestLockSHMDeadMan_CreatesAMissingSHM: with no -shm the lock creates one
// and locks it; a refusal's discard removes it, and a second release does
// nothing.
func TestLockSHMDeadMan_CreatesAMissingSHM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	l, err := lockSHMDeadMan(path)
	if err != nil {
		t.Fatal(err)
	}
	if !l.created {
		t.Error("created not set")
	}
	h := startHelper(t, "shm-probe", path+"-shm")
	if line := h.waitLine(t); line != "held" {
		t.Errorf("probe: %q, want held", line)
	}
	l.discard()
	l.discard()
	l.unlock()
	assertNotExist(t, path+"-shm")

	// An existing -shm is kept by discard.
	writeFile(t, path+"-shm", "")
	if l, err = lockSHMDeadMan(path); err != nil {
		t.Fatal(err)
	}
	l.discard()
	if _, err := os.Lstat(path + "-shm"); err != nil {
		t.Errorf("discard removed a -shm it did not create: %v", err)
	}
}

func TestRestore_PermanentFailures(t *testing.T) {
	for name, fail := range map[string]func(w *ws){
		"key missing": func(w *ws) { w.kc.Wipe() },
		"wrong key":   func(w *ws) { w.rewrap(w.pendingSidecar().KeyID) },
		"no key files": func(w *ws) {
			if err := os.Remove(w.path(dbkey.PendingFile)); err != nil {
				w.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := swappedForRestore(t)
			fail(w)
			w.restart()
			if ok, err := RestoreOffered(w.dir, w.store); err != nil || !ok {
				t.Errorf("RestoreOffered = %v, %v; want true", ok, err)
			}
			res, err := w.restore()
			if err != nil || !res.Restored {
				t.Fatalf("RestorePlaintext = %+v, %v", res, err)
			}
			w.assertState(Files[0], dbfile.Plaintext)
			w.assertState(dbkey.SetAsideName(Files[0], restoreStamp), dbfile.Encrypted)
			w.assertRowsIntact()
		})
	}
}

// transientFailures make the key fail to load for a reason that may pass.
var transientFailures = map[string]func(w *ws){
	"locked":         func(w *ws) { w.kc.Fail("GetWrapped", dbkey.ErrLocked) },
	"osstatus -50":   func(w *ws) { w.kc.Fail("GetWrapped", &dbkey.OSStatusError{Op: "get", Status: -50}) },
	"unknown status": func(w *ws) { w.kc.Fail("Unwrap", &dbkey.OSStatusError{Op: "unwrap", Status: -99999}) },
	"unknown error":  func(w *ws) { w.kc.Fail("GetWrapped", errors.New("something new")) },
	"no entitlement": func(w *ws) { w.kc.Fail("AccessGroup", dbkey.ErrNoEntitlement) },
	"create busy":    func(w *ws) { w.kc.Fail("GetWrapped", dbkey.ErrCreateBusy) },
	"corrupt sidecar": func(w *ws) {
		writeFile(w.t, w.path(dbkey.SidecarFile), "{")
	},
}

func TestRestore_TransientFailuresRefused(t *testing.T) {
	for name, fail := range transientFailures {
		t.Run(name, func(t *testing.T) {
			w := swappedForRestore(t)
			fail(w)
			before := snapshot(t, w.dir)
			_, err := w.restore()
			w.assertRefusedUnchanged(err, ErrKeyUnavailable, before)
		})
	}
}

func TestClassifyRestoreKey(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want restoreKey
	}{
		{nil, keyWorks},
		{dbkey.ErrKeyMissing, permanent},
		{fmt.Errorf("x: %w", db.ErrWrongKey), permanent},
		// Torn pending: written before any key material.
		{fmt.Errorf("%w: %w", dbkey.ErrKeyMissing, dbkey.ErrSidecarCorrupt), permanent},
		// A transient cause wrapped with ErrKeyMissing is never key loss.
		{fmt.Errorf("%w: %w", dbkey.ErrKeyMissing, dbkey.ErrLocked), transient},
		{fmt.Errorf("%w: %w", dbkey.ErrKeyMissing, &dbkey.OSStatusError{Status: -1}), transient},
		{dbkey.ErrSidecarCorrupt, transient},
		{dbkey.ErrKeychain, transient},
		{dbkey.ErrNoEntitlement, transient},
		{dbkey.ErrCreateBusy, transient},
		{errors.New("unknown"), transient},
	} {
		if got := classifyRestoreKey(tc.err); got != tc.want {
			t.Errorf("classifyRestoreKey(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestRestoreOffered_MatchesTheProof(t *testing.T) {
	check := func(t *testing.T, w *ws, want bool) {
		t.Helper()
		before := snapshot(t, w.dir)
		ok, err := RestoreOffered(w.dir, w.store)
		if err != nil || ok != want {
			t.Errorf("RestoreOffered = %v, %v; want %v", ok, err, want)
		}
		c, err := CheckDir(w.dir, w.opts())
		if err != nil || c.RestoreOffered != want {
			t.Errorf("CheckDir = %+v, %v; want restore_offered %v", c, err, want)
		}
		assertSnapshot(t, w.dir, before)
	}
	t.Run("permanent failure", func(t *testing.T) {
		w := lostKeyWorkspace(t)
		check(t, w, true)
	})
	t.Run("the key works", func(t *testing.T) { check(t, swappedForRestore(t), false) })
	t.Run("transient failure", func(t *testing.T) {
		w := swappedForRestore(t)
		w.kc.Fail("GetWrapped", dbkey.ErrLocked)
		check(t, w, false)
	})
	t.Run("plaintext", func(t *testing.T) { check(t, plainWorkspace(t), false) })
	t.Run("encrypted", func(t *testing.T) {
		w := plainWorkspace(t)
		w.mustRun()
		w.kc.Wipe()
		w.restart()
		check(t, w, false)
	})
}

func TestRestore_NotNeeded(t *testing.T) {
	plain := plainWorkspace(t)
	enc := plainWorkspace(t)
	enc.mustRun()
	enc.kc.Wipe()
	enc.restart()
	for _, w := range []*ws{plain, enc} {
		before := snapshot(t, w.dir)
		_, err := w.restore()
		w.assertRefusedUnchanged(err, ErrNotNeeded, before)
	}
}

func TestRestore_CopyDamaged(t *testing.T) {
	w := lostKeyWorkspace(t)
	damagePage2(t, w.path(Files[0]+SuffixEncrypting))
	before := snapshot(t, w.dir)
	_, err := w.restore()
	w.assertRefusedUnchanged(err, ErrCopyDamaged, before)
}

func TestRestore_Busy(t *testing.T) {
	w := lostKeyWorkspace(t)
	unlock, ok, err := fsutil.TryLockFile(w.path(LockFile))
	if err != nil || !ok {
		t.Fatalf("TryLockFile: %v, %v", ok, err)
	}
	defer unlock()
	before := snapshot(t, w.dir)
	_, err = w.restore()
	w.assertRefusedUnchanged(err, ErrBusy, before)
}

func TestRestore_CrashResumes(t *testing.T) {
	finishers := map[string]func(w *ws) error{
		"restore-plaintext": func(w *ws) error {
			res, err := w.restore()
			if err == nil && !res.Restored {
				return fmt.Errorf("not restored: %+v", res)
			}
			return err
		},
		"if-due": func(w *ws) error {
			res, err := w.run()
			if err == nil && res.Skipped != "restored" {
				return fmt.Errorf("Run = %+v; want skipped restored", res)
			}
			return err
		},
	}
	stages := []stage{stageRestoreMarked, stageRestoreWALAside, stageRestoreSwapped, stageRestoreSetAside, stageRestoreKeysAside}
	for _, at := range stages {
		for fname, finish := range finishers {
			t.Run(string(at)+"/"+fname, func(t *testing.T) {
				w := lostKeyWorkspace(t)
				writeFile(t, w.path(Files[0]+"-wal"), "encrypted wal")
				encHash := w.hash(Files[0])
				w.crashRestoreAt(at)
				if m := w.marker(); m == nil || m.State != RestoreRestoring {
					t.Fatalf("marker after the crash: %+v", m)
				}
				// Whatever the crash left, the encrypted file is somewhere.
				if !w.exists(Files[0]+SuffixEncrypting) && !w.exists(dbkey.SetAsideName(Files[0], restoreStamp)) &&
					w.state(Files[0]) != dbfile.Encrypted {
					t.Fatal("the encrypted file is gone after the crash")
				}
				w.restart()
				if err := finish(w); err != nil {
					t.Fatalf("finishing: %v", err)
				}
				w.assertWatchtowerRestored(encHash)
				got, err := os.ReadFile(w.path(dbkey.SetAsideName(Files[0]+"-wal", restoreStamp)))
				if err != nil || string(got) != "encrypted wal" {
					t.Errorf("the encrypted -wal: %q, %v", got, err)
				}
				if _, err := w.restore(); !errors.Is(err, ErrNotNeeded) {
					t.Errorf("second RestorePlaintext: %v; want ErrNotNeeded", err)
				}
			})
		}
	}
}

// TestRestore_ResumeWithWorkingKeyGivesUp: under a "restoring" marker with
// the swap not done, a key that opens the file again gives the restore up:
// the encrypted file's -wal/-shm are back beside it, the marker is removed,
// and Run then finishes the encryption the normal way.
func TestRestore_ResumeWithWorkingKeyGivesUp(t *testing.T) {
	w := swappedForRestore(t)
	writeMarker(t, w.dir, `{"state":"restoring","version":"`+testVersion+`","stamp":"`+restoreStamp+`"}`)
	if _, err := w.restore(); !errors.Is(err, ErrKeyWorks) {
		t.Fatalf("RestorePlaintext: %v; want ErrKeyWorks", err)
	}
	assertNotExist(t, w.path(RestoreMarker))
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertState(Files[0]+SuffixEncrypting, dbfile.Plaintext)
	res := w.mustRun()
	if !slices.Contains(res.Files, Files[0]) {
		t.Errorf("Run %+v; want watchtower.db retired", res)
	}
	w.assertNoLeftovers()
	w.assertRowsIntact()
}

func TestRestore_NeverOverwritesSetAsideName(t *testing.T) {
	w := lostKeyWorkspace(t)
	taken := dbkey.SetAsideName(Files[0], restoreStamp)
	writeFile(t, w.path(taken), "someone else's")
	before := snapshot(t, w.dir)
	_, err := w.restore()
	if err == nil || !strings.Contains(err.Error(), taken) {
		t.Fatalf("RestorePlaintext: %v; want an error naming %s", err, taken)
	}
	assertSnapshot(t, w.dir, before)
	assertNotExist(t, w.path(RestoreMarker))

	setRestoreNow(t, restoreTime.Add(time.Minute))
	res, err := w.restore()
	if err != nil || !res.Restored {
		t.Fatalf("RestorePlaintext with a later stamp = %+v, %v", res, err)
	}
	if got, _ := os.ReadFile(w.path(taken)); string(got) != "someone else's" {
		t.Errorf("%s overwritten", taken)
	}
	w.assertState(Files[0], dbfile.Plaintext)
}

// TestRestore_ResumeNeverOverwritesSetAsideName: a name taken when a resume
// sets the encrypted file aside stops it with nothing renamed after it.
func TestRestore_ResumeNeverOverwritesSetAsideName(t *testing.T) {
	w := lostKeyWorkspace(t)
	w.crashRestoreAt(stageRestoreSwapped)
	taken := dbkey.SetAsideName(Files[0], restoreStamp)
	writeFile(t, w.path(taken), "someone else's")
	before := snapshot(t, w.dir)
	if _, err := w.restore(); err == nil || !strings.Contains(err.Error(), taken) {
		t.Fatalf("RestorePlaintext: %v; want an error naming %s", err, taken)
	}
	assertSnapshot(t, w.dir, before)
	w.assertState(Files[0]+SuffixEncrypting, dbfile.Encrypted)
}

func TestRestore_TornMarkerStops(t *testing.T) {
	w := lostKeyWorkspace(t)
	writeMarker(t, w.dir, `{"state":"restoring"`)
	before := snapshot(t, w.dir)
	_, err := w.restore()
	if err == nil || !strings.Contains(err.Error(), RestoreMarker) {
		t.Fatalf("RestorePlaintext: %v; want an error naming %s", err, RestoreMarker)
	}
	assertSnapshot(t, w.dir, before)
}

// The RestoreResult keys are the contract Task 6 pins.
func TestRestoreResult_JSONKeys(t *testing.T) {
	data, err := json.Marshal(RestoreResult{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), `{"restored":false,"files":null,"set_aside":null}`; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// TestRestore_ResumeGivesBackTheWALBeforeTheProof: a crash after the
// encrypted file's -wal was set aside and before its swap back; the key
// opens the file again, so the resume gives up, and the file has its -wal
// back under its own name: nothing of it stays set aside.
func TestRestore_ResumeGivesBackTheWALBeforeTheProof(t *testing.T) {
	w := swappedForRestore(t)
	writeMarker(t, w.dir, `{"state":"restoring","version":"`+testVersion+`","stamp":"`+restoreStamp+`"}`)
	writeFile(t, w.path(dbkey.SetAsideName(Files[0]+"-wal", restoreStamp)), "encrypted wal")
	if _, err := w.restore(); !errors.Is(err, ErrKeyWorks) {
		t.Fatalf("RestorePlaintext: %v; want ErrKeyWorks", err)
	}
	if got, err := os.ReadFile(w.path(Files[0] + "-wal")); err != nil || string(got) != "encrypted wal" {
		t.Errorf("-wal back as %q, %v", got, err)
	}
	if got := w.unreadable(); len(got) != 0 {
		t.Errorf("still set aside: %v", got)
	}
	assertNotExist(t, w.path(RestoreMarker))
}

// TestRestore_KeyLoadWaitsForAPromotion: the restore loads the key under
// dbkey.lock, so a promotion of the pending key under way (the moment both
// key files are out of their names) is waited for, and the key it commits
// opens the file: ErrKeyWorks, nothing changed, never a restore.
func TestRestore_KeyLoadWaitsForAPromotion(t *testing.T) {
	w := swappedForRestore(t)
	promoter := dbkey.NewStore(w.kc)
	unlock, err := promoter.Lock(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	// Mid-promotion: the pending file is out of its name, dbkey.json not
	// yet in.
	pending, err := os.ReadFile(w.path(dbkey.PendingFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(w.path(dbkey.PendingFile)); err != nil {
		t.Fatal(err)
	}
	proving := make(chan struct{})
	setHook(t, func(at stage, _ string) error {
		if at == stageRestoreProve {
			close(proving)
		}
		return nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := w.restore()
		done <- err
	}()
	<-proving
	// Long enough for a restore that loads without the lock to read
	// neither file and go ahead.
	time.Sleep(300 * time.Millisecond)
	writeFile(t, w.path(dbkey.SidecarFile), string(pending))
	unlock()
	if err := <-done; !errors.Is(err, ErrKeyWorks) {
		t.Fatalf("RestorePlaintext: %v; want ErrKeyWorks", err)
	}
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertState(Files[0]+SuffixEncrypting, dbfile.Plaintext)
	assertNotExist(t, w.path(RestoreMarker))
	if got := w.unreadable(); len(got) != 0 {
		t.Errorf("set aside %v", got)
	}
}

// TestRestoreOffered_RereadsAMissingKey: the lock-free check reads the key
// again after ErrKeyMissing, so a promotion between its two reads (dbkey.json
// committed meanwhile) is no offer.
func TestRestoreOffered_RereadsAMissingKey(t *testing.T) {
	w := swappedForRestore(t)
	calls := 0
	prev := loadPending
	loadPending = func(s *dbkey.Store, dir string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, fmt.Errorf("%w: neither file", dbkey.ErrKeyMissing)
		}
		return prev(s, dir)
	}
	t.Cleanup(func() { loadPending = prev })
	if ok, err := RestoreOffered(w.dir, w.store); err != nil || ok {
		t.Errorf("RestoreOffered = %v, %v; want false", ok, err)
	}
	if calls != 2 {
		t.Errorf("%d key loads, want 2", calls)
	}
}

// TestLockSHMDeadMan_LostRaceKeepsTheSHM: another process opens the -shm
// this call just created and takes the dead-man byte before the lock (as
// a connection opening the database would): ErrInUse, and the -shm is
// still there, the same inode — never unlinked under a live connection.
func TestLockSHMDeadMan_LostRaceKeepsTheSHM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	var before os.FileInfo
	prev := afterSHMOpen
	afterSHMOpen = func(shm string) {
		h := startHelper(t, "shm-holder", shm)
		if line := h.waitLine(t); line != "ready" {
			t.Fatalf("holder: %q", line)
		}
		var err error
		if before, err = os.Stat(shm); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterSHMOpen = prev })
	l, err := lockSHMDeadMan(path)
	if !errors.Is(err, ErrInUse) {
		if l != nil {
			l.unlock()
		}
		t.Fatalf("lockSHMDeadMan: %v; want ErrInUse", err)
	}
	after, err := os.Stat(path + "-shm")
	if err != nil {
		t.Fatalf("the -shm is gone: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("the -shm is another inode")
	}
}

// TestRestore_ResumeKeyWorksBeforeADamagedCopy: under a "restoring" marker
// the key proof runs before quick_check, so a key that works again gives
// the restore up (marker dropped, files untouched) even when the spare
// plaintext is damaged; a first restore would refuse it as copy_damaged.
func TestRestore_ResumeKeyWorksBeforeADamagedCopy(t *testing.T) {
	w := swappedForRestore(t)
	writeMarker(t, w.dir, `{"state":"restoring","version":"`+testVersion+`","stamp":"`+restoreStamp+`"}`)
	damagePage2(t, w.path(Files[0]+SuffixEncrypting))
	want := snapshot(t, w.dir)
	delete(want, RestoreMarker)
	if _, err := w.restore(); !errors.Is(err, ErrKeyWorks) {
		t.Fatalf("RestorePlaintext: %v; want ErrKeyWorks", err)
	}
	assertSnapshot(t, w.dir, want)
}

// damagePage2 overwrites the second page of the plaintext at path.
func damagePage2(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	garbage := make([]byte, 4096)
	for i := range garbage {
		garbage[i] = 0xab
	}
	_, err = f.WriteAt(garbage, 4096)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestRestore_ResumeRefusesADamagedCopyAfterTheProof: under a "restoring"
// marker with the key gone for good, quick_check runs after the locks and
// the proof; a damaged spare copy is ErrCopyDamaged, the marker stays, the
// -shm the lock created is removed, and nothing else changes.
func TestRestore_ResumeRefusesADamagedCopyAfterTheProof(t *testing.T) {
	w := lostKeyWorkspace(t)
	writeMarker(t, w.dir, `{"state":"restoring","version":"`+testVersion+`","stamp":"`+restoreStamp+`"}`)
	damagePage2(t, w.path(Files[0]+SuffixEncrypting))
	assertNotExist(t, w.path(Files[0]+"-shm"))
	proved := false
	setHook(t, func(at stage, _ string) error {
		if at == stageRestoreProve {
			proved = true
		}
		return nil
	})
	before := snapshot(t, w.dir)
	if _, err := w.restore(); !errors.Is(err, ErrCopyDamaged) {
		t.Fatalf("RestorePlaintext: %v; want ErrCopyDamaged", err)
	}
	if !proved {
		t.Error("quick_check ran before the locks and the proof")
	}
	assertSnapshot(t, w.dir, before)
	assertNotExist(t, w.path(Files[0]+"-shm"))
	if m := w.marker(); m == nil || m.State != RestoreRestoring {
		t.Errorf("marker %+v; want restoring", m)
	}
}

// TestRestore_ResumeRemovesARefusedConnectionsEmptyWAL: a crash after the
// encrypted file's -wal was set aside and before the swap back, with an
// empty live -wal a connection the -shm lock refused left: the resume
// removes the empty one, gives the set-aside -wal back and finishes. A
// live -wal with frames is still refused, nothing overwritten.
func TestRestore_ResumeRemovesARefusedConnectionsEmptyWAL(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		w := lostKeyWorkspace(t)
		writeFile(t, w.path(Files[0]+"-wal"), "encrypted wal")
		encHash := w.hash(Files[0])
		w.crashRestoreAt(stageRestoreWALAside)
		writeFile(t, w.path(Files[0]+"-wal"), "")
		w.restart()
		res, err := w.restore()
		if err != nil || !res.Restored {
			t.Fatalf("RestorePlaintext = %+v, %v", res, err)
		}
		w.assertWatchtowerRestored(encHash)
		got, err := os.ReadFile(w.path(dbkey.SetAsideName(Files[0]+"-wal", restoreStamp)))
		if err != nil || string(got) != "encrypted wal" {
			t.Errorf("the encrypted -wal: %q, %v", got, err)
		}
	})
	t.Run("with frames", func(t *testing.T) {
		w := lostKeyWorkspace(t)
		writeFile(t, w.path(Files[0]+"-wal"), "encrypted wal")
		w.crashRestoreAt(stageRestoreWALAside)
		writeFile(t, w.path(Files[0]+"-wal"), "other frames")
		w.restart()
		before := snapshot(t, w.dir)
		if _, err := w.restore(); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("RestorePlaintext: %v; want the live -wal refused", err)
		}
		assertSnapshot(t, w.dir, before)
	})
}
