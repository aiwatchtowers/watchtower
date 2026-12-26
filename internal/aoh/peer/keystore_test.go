package peer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/fsutil"
)

func newTestStore(t *testing.T) *KeyStore {
	t.Helper()
	ks, err := OpenKeyStore(filepath.Join(t.TempDir(), ".hub"))
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

func TestKeyStoreEmptyAndRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	ks, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ks.Current(); ok {
		t.Fatal("a fresh store has a current key")
	}
	if _, err := os.Stat(filepath.Join(dir, KeyRingFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("opening wrote the file: %v", err)
	}
	k1, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if k1.Epoch != 1 {
		t.Fatalf("first epoch %d", k1.Epoch)
	}
	k2, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, KeyRingFileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, %v", fi.Mode(), err)
	}
	if di, err := os.Stat(dir); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, %v", di.Mode(), err)
	}

	again, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []WorkspaceKey{k1, k2} {
		got, ok := again.Key(want.Epoch)
		if !ok || got != want {
			t.Fatalf("epoch %d after restart: %v", want.Epoch, ok)
		}
	}
	if cur, ok := again.Current(); !ok || cur != k2 {
		t.Fatal("current epoch lost on restart")
	}
	eps := again.Epochs()
	if len(eps) != 2 || eps[0].Epoch != 1 || eps[0].SupersededAt.IsZero() || !eps[1].SupersededAt.IsZero() {
		t.Fatalf("epochs: %+v", eps)
	}
}

func TestKeyStoreAddFromKeybox(t *testing.T) {
	primary := newTestStore(t)
	k1, _ := primary.Rotate(t.Context())
	k2, _ := primary.Rotate(t.Context())

	aoh := newTestStore(t)
	// Keyboxes can arrive out of order; the highest epoch is current.
	if err := aoh.Add(t.Context(), k2); err != nil {
		t.Fatal(err)
	}
	if err := aoh.Add(t.Context(), k1); err != nil {
		t.Fatal(err)
	}
	if cur, _ := aoh.Current(); cur != k2 {
		t.Fatalf("current epoch %d, want %d", cur.Epoch, k2.Epoch)
	}
	if err := aoh.Add(t.Context(), k2); err != nil {
		t.Fatalf("the same keybox read twice: %v", err)
	}
	clash := NewWorkspaceKey()
	clash.Epoch = k2.Epoch
	if err := aoh.Add(t.Context(), clash); !errors.Is(err, ErrEpochConflict) {
		t.Fatalf("another key under a held epoch: %v", err)
	}
	if got, _ := aoh.Key(k2.Epoch); got != k2 {
		t.Fatal("a conflicting key replaced the held one")
	}
	for _, bad := range []WorkspaceKey{{ID: k1.ID, Epoch: 0, Secret: k1.Secret}, {ID: "not-an-id", Epoch: 9, Secret: k1.Secret}, {ID: k1.ID, Epoch: 9}} {
		if err := aoh.Add(t.Context(), bad); err == nil {
			t.Fatalf("invalid key added: epoch %d", bad.Epoch)
		}
	}
	if err := aoh.Drop(t.Context(), 77); err != nil {
		t.Fatalf("dropping an absent epoch: %v", err)
	}
}

// A crash between writing the temp file and renaming it over the ring
// leaves the old ring on disk and in memory, and a leftover temp file does
// not disturb the next start.
func TestKeyStoreCrashMidWriteKeepsOldRing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	ks, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, _ := ks.Rotate(t.Context())
	before, err := os.ReadFile(filepath.Join(dir, KeyRingFileName))
	if err != nil {
		t.Fatal(err)
	}
	ks.rename = func(string, string) error { return errors.New("power cut") }
	if _, err := ks.Rotate(t.Context()); err == nil {
		t.Fatal("a failed write reported success")
	}
	if cur, _ := ks.Current(); cur != k1 {
		t.Fatal("memory moved on although the file did not")
	}
	after, _ := os.ReadFile(filepath.Join(dir, KeyRingFileName))
	if !bytes.Equal(before, after) {
		t.Fatal("the ring file changed")
	}
	// A crash leaves the temp file behind (no cleanup ran).
	if err := os.WriteFile(filepath.Join(dir, ".aoh-keys-123.tmp"), []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := again.Current(); cur != k1 {
		t.Fatal("restart lost the old ring")
	}
	if _, err := again.Rotate(t.Context()); err != nil {
		t.Fatalf("writing past a leftover temp file: %v", err)
	}
	if left := leftoverTemps(t, dir); len(left) != 0 {
		t.Fatalf("a leftover temp file (it holds every secret) outlived the next write: %v", left)
	}
}

func leftoverTemps(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ".aoh-keys-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Opening the store sweeps a crash's leftover temp files too, when no
// writer holds the lock.
func TestKeyStoreOpenSweepsLeftoverTemps(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aoh-keys-9.tmp"), []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeyStore(dir); err != nil {
		t.Fatal(err)
	}
	if left := leftoverTemps(t, dir); len(left) != 0 {
		t.Fatalf("open left %v", left)
	}
}

// A failed dir sync after the rename is returned as ErrNotDurable: the
// caller must not publish keyboxes for the epoch yet. Retrying Rotate on the
// same store confirms that epoch (it is on disk) instead of minting the
// next one; retrying Add confirms the key it already placed.
func TestKeyStoreDirSyncFailureIsReturnedAndRetryConfirms(t *testing.T) {
	ks := newTestStore(t)
	k1, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	syncs := 0
	ks.syncDir = func(string) error { syncs++; return errors.New("io error") }
	if _, err := ks.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Rotate with a failed dir sync: %v", err)
	}
	ks.syncDir = func(string) error { syncs++; return nil }
	k2, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if k2.Epoch != k1.Epoch+1 {
		t.Fatalf("retry minted epoch %d, want %d (the unconfirmed one)", k2.Epoch, k1.Epoch+1)
	}
	if n := len(ks.Epochs()); n != 2 {
		t.Fatalf("ring holds %d epochs, want 2", n)
	}
	if syncs != 2 {
		t.Fatalf("dir synced %d times, want 2 (the retry confirms)", syncs)
	}
	// Once confirmed, Rotate mints again.
	if k3, err := ks.Rotate(t.Context()); err != nil || k3.Epoch != k2.Epoch+1 {
		t.Fatalf("after confirmation: epoch %d, %v", k3.Epoch, err)
	}

	other := newTestStore(t)
	k := NewWorkspaceKey()
	other.syncDir = func(string) error { return errors.New("io error") }
	if err := other.Add(t.Context(), k); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Add with a failed dir sync: %v", err)
	}
	confirmed := false
	other.syncDir = func(string) error { confirmed = true; return nil }
	if err := other.Add(t.Context(), k); err != nil || !confirmed {
		t.Fatalf("retried Add: %v, confirmed %v", err, confirmed)
	}
}

// A FIFO at the ring path is refused at once, never waited on.
func TestKeyStoreRefusesFIFO(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, KeyRingFileName), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := OpenKeyStore(dir); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrInsecureMode) {
			t.Fatalf("FIFO: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO ring hung")
	}
}

// Add compares keys by their parsed id, not its spelling.
func TestKeyStoreAddIDCaseIsTheSameKey(t *testing.T) {
	ks := newTestStore(t)
	k := NewWorkspaceKey()
	k.ID = strings.ToUpper(k.ID)
	if err := ks.Add(t.Context(), k); err != nil {
		t.Fatal(err)
	}
	lower := k
	lower.ID = strings.ToLower(k.ID)
	if err := ks.Add(t.Context(), lower); err != nil {
		t.Fatalf("the same key with a lower-case id: %v", err)
	}
	other := k
	other.Secret[0] ^= 1
	if err := ks.Add(t.Context(), other); !errors.Is(err, ErrEpochConflict) {
		t.Fatalf("another secret under the epoch: %v", err)
	}
}

// Another process's Rotate or Add is seen by this store's reads without a
// restart: Key, Current and Epochs reload the file when it changed.
func TestKeyStoreSeesAnotherStoresWrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if cur, ok := b.Current(); !ok || cur != k1 {
		t.Fatalf("b does not see a's first epoch: %v", ok)
	}
	k2, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := b.Key(k2.Epoch); !ok || got != k2 {
		t.Fatal("b does not see a's rotation")
	}
	if n := len(b.Epochs()); n != 2 {
		t.Fatalf("b lists %d epochs", n)
	}
	sealed, err := Seal(k2, "jr/b/h/1/none", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(b, "jr/b/h/1/none", sealed); err != nil {
		t.Fatalf("b opens a's new epoch: %v", err)
	}
	if err := b.Drop(t.Context(), k1.Epoch); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Key(k1.Epoch); ok {
		t.Fatal("a still holds the epoch b dropped")
	}
}

func TestKeyStoreRefusesBadFiles(t *testing.T) {
	write := func(t *testing.T, body []byte, mode os.FileMode) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), ".hub")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, KeyRingFileName), body, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, KeyRingFileName), mode); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	good := newTestStore(t)
	if _, err := good.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(good.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("trailing whitespace", func(t *testing.T) {
		dir := write(t, append(bytes.Clone(valid), " \n\t"...), 0o600)
		if _, err := OpenKeyStore(dir); err != nil {
			t.Fatalf("whitespace after the object: %v", err)
		}
	})
	for name, c := range map[string]struct {
		body []byte
		mode os.FileMode
		want error
	}{
		"group readable": {valid, 0o640, ErrInsecureMode},
		"world readable": {valid, 0o604, ErrInsecureMode},
		"corrupt":        {[]byte("{not json"), 0o600, ErrCorrupt},
		"empty":          {nil, 0o600, ErrCorrupt},
		"oversized":      {bytes.Repeat([]byte(" "), maxRingFileBytes+1), 0o600, ErrCorrupt},
		"wrong format":   {[]byte(`{"format":2,"keys":[]}`), 0o600, ErrCorrupt},
		"bad secret":     {[]byte(`{"format":1,"keys":[{"id":"00112233-4455-6677-8899-AABBCCDDEEFF","epoch":1,"secret":"AAAA"}]}`), 0o600, ErrCorrupt},
		"duplicate":      {dupEpochs(t, valid), 0o600, ErrCorrupt},
		"zero secret":    {[]byte(`{"format":1,"keys":[{"id":"00112233-4455-6677-8899-AABBCCDDEEFF","epoch":1,"secret":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}]}`), 0o600, ErrCorrupt},
		"bad id":         {bytes.Replace(valid, []byte(`"id":"`), []byte(`"id":"x`), 1), 0o600, ErrCorrupt},
		"trailing data":  {append(bytes.Clone(valid), []byte(` {"format":1,"keys":[]}`)...), 0o600, ErrCorrupt},
		"trailing junk":  {append(bytes.Clone(valid), 'x'), 0o600, ErrCorrupt},
	} {
		t.Run(name, func(t *testing.T) {
			dir := write(t, c.body, c.mode)
			if _, err := OpenKeyStore(dir); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
	t.Run("symlink", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), ".hub")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(good.path, filepath.Join(dir, KeyRingFileName)); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenKeyStore(dir); !errors.Is(err, ErrInsecureMode) {
			t.Fatalf("symlink: %v", err)
		}
	})
}

// dupEpochs is valid with its one key listed twice.
func dupEpochs(t *testing.T, valid []byte) []byte {
	t.Helper()
	s := string(valid)
	i := strings.Index(s, `"keys":[`) + len(`"keys":[`)
	j := strings.LastIndex(s, "]")
	entry := s[i:j]
	return []byte(s[:i] + entry + "," + entry + s[j:])
}

// Two stores over one file (the hub and a CLI on the same host) never lose
// an epoch: each write reloads the file under its lock.
func TestKeyStoreConcurrentWriters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		s := a
		if i%2 == 1 {
			s = b
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Rotate(t.Context()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	final, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if eps := final.Epochs(); len(eps) != 8 || eps[7].Epoch != 8 {
		t.Fatalf("epochs after 8 rotations: %+v", eps)
	}
}

func TestKeyStoreSupersededAtUsesItsClock(t *testing.T) {
	ks := newTestStore(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ks.now = func() time.Time { return at }
	_, _ = ks.Rotate(t.Context())
	_, _ = ks.Rotate(t.Context())
	if eps := ks.Epochs(); !eps[0].SupersededAt.Equal(at) {
		t.Fatalf("superseded at %v", eps[0].SupersededAt)
	}
}

func hexSecret(k WorkspaceKey) string { return hex.EncodeToString(k.Secret[:]) }

// Only Rotate's own unconfirmed epoch makes a later Rotate confirm instead
// of mint: an Add or Drop that hit ErrNotDurable must not turn the next real
// rotation (revoking a phone) into a no-op.
func TestKeyStoreRotateRetryOnlyAfterItsOwnNotDurable(t *testing.T) {
	failSync := func(string) error { return errors.New("io error") }
	okSync := func(string) error { return nil }

	t.Run("drop then rotate", func(t *testing.T) {
		ks := newTestStore(t)
		var last WorkspaceKey
		for range 5 {
			k, err := ks.Rotate(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			last = k
		}
		ks.syncDir = failSync
		if err := ks.Drop(t.Context(), 3); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Drop: %v", err)
		}
		ks.syncDir = okSync
		k, err := ks.Rotate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if k.Epoch != last.Epoch+1 {
			t.Fatalf("Rotate after Drop's ErrNotDurable gave epoch %d, want %d", k.Epoch, last.Epoch+1)
		}
	})
	t.Run("add then rotate", func(t *testing.T) {
		ks := newTestStore(t)
		k1, err := ks.Rotate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		k2 := k1.next()
		ks.syncDir = failSync
		if err := ks.Add(t.Context(), k2); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Add: %v", err)
		}
		ks.syncDir = okSync
		k, err := ks.Rotate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if k.Epoch != k2.Epoch+1 {
			t.Fatalf("Rotate after Add's ErrNotDurable gave epoch %d, want %d", k.Epoch, k2.Epoch+1)
		}
	})
	t.Run("rotate whose retry fails otherwise", func(t *testing.T) {
		ks := newTestStore(t)
		if _, err := ks.Rotate(t.Context()); err != nil {
			t.Fatal(err)
		}
		ks.syncDir = failSync
		if _, err := ks.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate: %v", err)
		}
		ks.syncDir = okSync
		ks.rename = func(string, string) error { return errors.New("power cut") }
		if _, err := ks.Rotate(t.Context()); err == nil || errors.Is(err, ErrNotDurable) {
			t.Fatalf("retry with a failed rename: %v", err)
		}
		ks.rename = os.Rename
		k, err := ks.Rotate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if k.Epoch != 3 {
			t.Fatalf("after a retry that failed otherwise: epoch %d, want 3", k.Epoch)
		}
	})
}

// A store never adopts another writer's file before the dir holding its
// rename is synced: refresh syncs first, and an Add that finds its key
// already present syncs before reporting success.
func TestKeyStoreSyncsBeforeAdoptingAnotherWriter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b.syncDir = func(string) error { return errors.New("io error") }
	if _, ok := b.Current(); ok {
		t.Fatal("b adopted a file whose dir it could not sync")
	}
	synced := 0
	b.syncDir = func(string) error { synced++; return nil }
	if cur, ok := b.Current(); !ok || cur != k1 || synced != 1 {
		t.Fatalf("b after a good sync: ok %v, synced %d", ok, synced)
	}
	if _, ok := b.Current(); !ok || synced != 1 {
		t.Fatalf("an unchanged file synced again: %d", synced)
	}

	k2, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Rotate(t.Context()); err != nil { // c's view is now stale
		t.Fatal(err)
	}
	c.syncDir = func(string) error { return errors.New("io error") }
	if err := c.Add(t.Context(), k2); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Add of a present key with a failed sync: %v", err)
	}
	c.syncDir = func(string) error { synced++; return nil }
	before := synced
	if err := c.Add(t.Context(), k2); err != nil || synced != before+1 {
		t.Fatalf("Add of a present key: %v, synced %d", err, synced-before)
	}
}

// A failed directory listing under the lock fails the write: a leftover
// temp file with every secret must not stay unnoticed.
func TestKeyStoreSweepFailureFailsTheWrite(t *testing.T) {
	ks := newTestStore(t)
	ks.readDir = func(string) ([]fs.DirEntry, error) { return nil, errors.New("io error") }
	if _, err := ks.Rotate(t.Context()); err == nil {
		t.Fatal("a write went on without its temp sweep")
	}
	if _, ok := ks.Current(); ok {
		t.Fatal("the failed write left a key")
	}
}

// A ring file that will not load is logged once, not on every read, until
// it changes.
func TestKeyStoreBadFileLoggedOnce(t *testing.T) {
	buf := captureLog(t)

	ks := newTestStore(t)
	k1, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	writeRing := func(body []byte) {
		t.Helper()
		tmp := ks.path + ".new"
		if err := os.WriteFile(tmp, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, ks.path); err != nil {
			t.Fatal(err)
		}
	}
	writeRing([]byte("{not json"))
	for range 3 {
		if cur, ok := ks.Current(); !ok || cur != k1 {
			t.Fatal("a bad file replaced the ring held")
		}
	}
	if n := strings.Count(buf.String(), "not re-read"); n != 1 {
		t.Fatalf("logged %d times, want 1:\n%s", n, buf.String())
	}
	// The repair brings a different ring: its current epoch must win.
	other := newTestStore(t)
	if _, err := other.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	k2, err := other.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	repaired, err := os.ReadFile(other.path)
	if err != nil {
		t.Fatal(err)
	}
	writeRing(repaired)
	if cur, ok := ks.Current(); !ok || cur != k2 {
		t.Fatalf("the repaired file was not read: current %d", cur.Epoch)
	}
}

// captureLog sends the std logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

// replaceRing puts body at the store's ring path by rename, with mode.
func replaceRing(t *testing.T, ks *KeyStore, body []byte, mode os.FileMode) {
	t.Helper()
	tmp := ks.path + ".new"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, ks.path); err != nil {
		t.Fatal(err)
	}
}

// An operational read failure (EMFILE, EIO, ...) is not memoised: the next
// read of the same, unchanged file retries it.
func TestKeyStoreOperationalLoadErrorRetries(t *testing.T) {
	buf := captureLog(t)
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b.openRing = func(string) (*os.File, error) { return nil, syscall.EMFILE }
	for range 3 {
		if _, ok := b.Current(); ok {
			t.Fatal("b read through a failing open")
		}
	}
	if n := strings.Count(buf.String(), "not re-read"); n != 1 {
		t.Fatalf("the operational error logged %d times, want once per file:\n%s", n, buf.String())
	}
	b.openRing = openRing
	if cur, ok := b.Current(); !ok || cur != k1 {
		t.Fatal("b did not retry the unchanged file once the error cleared")
	}
}

// A ring file that existed and is gone (a wipe) drops the keys held: the
// store stops serving them.
func TestKeyStoreWipedFileDropsKeys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := Seal(k1, "config", []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(b, "config", sealed); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.path); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Current(); ok {
		t.Fatal("b serves a current key after the wipe")
	}
	if _, ok := b.Key(k1.Epoch); ok {
		t.Fatal("b serves the wiped epoch")
	}
	if _, err := Open(b, "config", sealed); !errors.Is(err, ErrUnknownEpoch) {
		t.Fatalf("Open after the wipe: %v", err)
	}
	if n := len(b.Epochs()); n != 0 {
		t.Fatalf("b lists %d epochs after the wipe", n)
	}
}

// A wipe of a file that was bad (memoised) is noticed too.
func TestKeyStoreWipeAfterBadFileIsNoticed(t *testing.T) {
	captureLog(t)
	ks := newTestStore(t)
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	replaceRing(t, ks, []byte("{bad"), 0o600)
	if _, ok := ks.Current(); !ok {
		t.Fatal("a bad file dropped the ring held")
	}
	if err := os.Remove(ks.path); err != nil {
		t.Fatal(err)
	}
	if _, ok := ks.Current(); ok {
		t.Fatal("the wipe after a bad file was not noticed")
	}
}

// A chmod that repairs a loose mode is seen: the stamp carries mode and
// ctime, so the fixed file is re-read.
func TestKeyStoreChmodRepairIsReRead(t *testing.T) {
	captureLog(t)
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	k2, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	b := newTestStore(t)
	k1b, err := b.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	replaceRing(t, b, body, 0o644)
	if cur, _ := b.Current(); cur != k1b {
		t.Fatal("a 0644 file was used")
	}
	if err := os.Chmod(b.path, 0o600); err != nil {
		t.Fatal(err)
	}
	if cur, ok := b.Current(); !ok || cur != k2 {
		t.Fatalf("the chmod repair was not re-read: current %d", cur.Epoch)
	}
}

// A refresh whose dir sync fails retries the sync on every read but logs
// once per file.
func TestKeyStoreRefreshSyncFailureLoggedOnce(t *testing.T) {
	buf := captureLog(t)
	dir := filepath.Join(t.TempDir(), ".hub")
	a, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := a.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tries := 0
	b.syncDir = func(string) error { tries++; return errors.New("io error") }
	for range 3 {
		if _, ok := b.Current(); ok {
			t.Fatal("adopted without a sync")
		}
	}
	if tries != 3 {
		t.Fatalf("sync tried %d times, want 3", tries)
	}
	if n := strings.Count(buf.String(), "not synced"); n != 1 {
		t.Fatalf("logged %d times, want 1:\n%s", n, buf.String())
	}
	b.syncDir = func(string) error { return nil }
	if cur, ok := b.Current(); !ok || cur != k1 {
		t.Fatal("not adopted once the sync works")
	}
}

// One temp file that will not go does not keep the sweep from removing the
// others; the update fails on it.
func TestKeyStoreSweepRemovesAllAndReportsFirstError(t *testing.T) {
	ks := newTestStore(t)
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(ks.dir, ".aoh-keys-"+n+".tmp"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stuck := filepath.Join(ks.dir, ".aoh-keys-a.tmp")
	ks.remove = func(p string) error {
		if p == stuck {
			return errors.New("busy")
		}
		return os.Remove(p)
	}
	if _, err := ks.Rotate(t.Context()); err == nil {
		t.Fatal("the update went on past a temp file it could not remove")
	}
	if left := leftoverTemps(t, ks.dir); len(left) != 1 || left[0] != stuck {
		t.Fatalf("left %v, want only the stuck one", left)
	}
}

// Opening syncs the dir before using a file found on disk.
func TestKeyStoreOpenNotDurable(t *testing.T) {
	ks := newTestStore(t)
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := openKeyStore(ks.dir, func(s *KeyStore) {
		s.syncDir = func(string) error { return errors.New("io error") }
	})
	if !errors.Is(err, ErrNotDurable) {
		t.Fatalf("open with a failed dir sync: %v", err)
	}
}

// A sweep that fails at open is logged; the open still succeeds.
func TestKeyStoreOpenSweepFailureLogged(t *testing.T) {
	buf := captureLog(t)
	ks := newTestStore(t)
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := openKeyStore(ks.dir, func(s *KeyStore) {
		s.readDir = func(string) ([]fs.DirEntry, error) { return nil, errors.New("io error") }
	}); err != nil {
		t.Fatalf("open: %v", err)
	}
	if !strings.Contains(buf.String(), "not swept") {
		t.Fatalf("the failed sweep was not logged:\n%s", buf.String())
	}
}

// A file an outside writer put in place between this store's rename and
// its stat (without the lock) is not taken for this store's own: the next
// read re-reads it.
func TestKeyStoreOutsideReplaceAfterRenameIsReRead(t *testing.T) {
	src := newTestStore(t)
	if _, err := src.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	outside3, err := src.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(src.path)
	if err != nil {
		t.Fatal(err)
	}

	ks := newTestStore(t)
	armed := false
	ks.lstat = func(p string) (fs.FileInfo, error) {
		if armed {
			armed = false
			replaceRing(t, ks, body, 0o600)
		}
		return os.Lstat(p)
	}
	armed = true
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if cur, ok := ks.Current(); !ok || cur != outside3 {
		t.Fatalf("the outside file was taken for this store's own: current %d", cur.Epoch)
	}
}

func TestPlacedStamp(t *testing.T) {
	dir := t.TempDir()
	tmp, err := os.Create(filepath.Join(dir, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	tfi, err := tmp.Stat()
	if err != nil {
		t.Fatal(err)
	}
	_ = tmp.Close()
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ofi, err := os.Lstat(filepath.Join(dir, "other"))
	if err != nil {
		t.Fatal(err)
	}
	if got := placedStamp(stampOf(tfi), ofi, nil); got != stampOf(tfi) {
		t.Error("another inode's stamp was cached")
	}
	if got := placedStamp(stampOf(tfi), nil, errors.New("gone")); got != stampOf(tfi) {
		t.Error("a failed stat did not fall back to the temp's stamp")
	}
	if err := os.Rename(filepath.Join(dir, "tmp"), filepath.Join(dir, "placed")); err != nil {
		t.Fatal(err)
	}
	pfi, err := os.Lstat(filepath.Join(dir, "placed"))
	if err != nil {
		t.Fatal(err)
	}
	if got := placedStamp(stampOf(tfi), pfi, nil); got != stampOf(pfi) {
		t.Error("the placed file's own stamp was not cached")
	}
}

// A stat failure is logged once while it lasts; after a stat that works, a
// new failure logs again.
func TestKeyStoreStatFailureLogResetsOnSuccess(t *testing.T) {
	buf := captureLog(t)
	ks := newTestStore(t)
	if _, err := ks.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	failing := func(string) (fs.FileInfo, error) { return nil, syscall.EIO }
	ks.lstat = failing
	ks.Current()
	ks.Current()
	ks.lstat = os.Lstat
	ks.Current()
	ks.lstat = failing
	ks.Current()
	if n := strings.Count(buf.String(), "not re-read"); n != 2 {
		t.Fatalf("logged %d times, want 2:\n%s", n, buf.String())
	}
}

// Confirm syncs a ring whose last write was not confirmed and answers
// ErrNotDurable while the sync still fails; a confirmed ring is left alone.
func TestKeyStoreConfirmMakesAnUnconfirmedWriteDurable(t *testing.T) {
	ks := newTestStore(t)
	syncs := 0
	ks.syncDir = func(string) error { syncs++; return errors.New("io error") }
	if err := ks.Add(t.Context(), NewWorkspaceKey()); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Add with a failed dir sync: %v", err)
	}
	if err := ks.Confirm(t.Context()); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Confirm while the sync fails: %v", err)
	}
	ks.syncDir = func(string) error { syncs++; return nil }
	if err := ks.Confirm(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := syncs
	if err := ks.Confirm(t.Context()); err != nil || syncs != before {
		t.Fatalf("Confirm on a confirmed ring: %v, %d more syncs", err, syncs-before)
	}
	if syncs != 3 {
		t.Fatalf("dir synced %d times, want 3", syncs)
	}
}

// Confirm on a store still unconfirmed answers ErrNotDurable whatever
// failed (here the ring's lock, held by another writer), so a caller that
// seals under the current key holds off; the epoch stays in the ring.
func TestKeyStoreConfirmFailingOtherwiseIsStillNotDurable(t *testing.T) {
	ks := newTestStore(t)
	ks.syncDir = func(string) error { return errors.New("io error") }
	k := NewWorkspaceKey()
	if err := ks.Add(t.Context(), k); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Add with a failed dir sync: %v", err)
	}
	ks.syncDir = func(string) error { return nil }
	unlock, err := fsutil.LockFile(t.Context(), filepath.Join(ks.dir, keyRingLockName))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	err = ks.Confirm(ctx)
	cancel()
	unlock()
	if !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Confirm with the lock held elsewhere: %v", err)
	}
	if cur, ok := ks.Current(); !ok || cur.Epoch != k.Epoch {
		t.Fatalf("the epoch left the ring: %v %v", cur.Epoch, ok)
	}
	if err := ks.Confirm(t.Context()); err != nil {
		t.Fatalf("Confirm once the lock is free: %v", err)
	}
}
