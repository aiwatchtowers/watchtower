package dbkey_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

// stage3PendingID is a pending key id the Stage 3 tests seed by hand.
const stage3PendingID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// requireNoKeychainCalls fails on any Keychain call after the first from.
func requireNoKeychainCalls(t *testing.T, f *dbkeytest.FakeKeychain, from int) {
	t.Helper()
	if calls := f.Calls()[from:]; len(calls) != 0 {
		t.Fatalf("unexpected Keychain calls: %v", calls)
	}
}

// --- Resume ---

func TestResume_States(t *testing.T) {
	t.Run("sidecar present", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		p, err := s.Resume(dir)
		if !errors.Is(err, fs.ErrExist) || p != nil {
			t.Fatalf("Resume = %v, %v; want fs.ErrExist", p, err)
		}
		requireNoKeychainCalls(t, f, 0)
	})

	t.Run("nothing", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		if _, err := s.Resume(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Resume = %v, want fs.ErrNotExist", err)
		}
		requireNoKeychainCalls(t, f, 0)
		for _, name := range []string{dbkey.SidecarFile, dbkey.PendingFile, dbkey.DevKeyFile} {
			if exists(t, dir, name) {
				t.Fatalf("%s written", name)
			}
		}
	})

	t.Run("torn pending", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, []byte(`{"format":`))
		if _, err := s.Resume(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Resume = %v, want fs.ErrNotExist", err)
		}
		if exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the torn pending file is still there")
		}
		requireNoKeychainCalls(t, f, 0)
	})

	t.Run("pending whose key loads", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		minted, err := s.Mint(dir)
		if err != nil {
			t.Fatalf("Mint: %v", err)
		}
		n := len(f.Calls())
		p, err := dbkey.NewStore(f).Resume(dir)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if !bytes.Equal(p.Key(), minted.Key()) || p.Sidecar() != minted.Sidecar() {
			t.Fatalf("Resume = %+v, want the minted key %+v", p.Sidecar(), minted.Sidecar())
		}
		if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
			t.Fatal("Resume committed: want the pending file only")
		}
		requireNoChanges(t, f, n)
	})

	t.Run("pending, key gone, plaintext watchtower.db", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		writeFile(t, dir, "watchtower.db", plaintextPage)
		// The SE key exists but no wrapped item: a mint that crashed
		// between the two.
		tag := dbkey.SETagPrefix + stage3PendingID
		if err := f.CreateSEKey(group, tag); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Resume(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Resume = %v, want fs.ErrNotExist", err)
		}
		if countOp(f, "DeleteSEKey") != 1 || countOp(f, "DeleteWrapped") != 1 {
			t.Fatalf("want the SE key and item deleted: %v", f.Calls())
		}
		if err := f.CreateSEKey(group, tag); err != nil {
			t.Fatalf("the leftover SE key is still there: %v", err)
		}
		if exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is still there")
		}
	})

	t.Run("pending, key gone, encrypted watchtower.db", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		writeFile(t, dir, "watchtower.db", encryptedPage)
		if _, err := s.Resume(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("Resume = %v, want ErrKeyMissing", err)
		}
		requireNoChanges(t, f, 0)
		if !exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is gone")
		}
	})

	t.Run("pending, keychain locked", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		seedMacItems(t, f, stage3PendingID, dbkey.KeyLen)
		n := len(f.Calls())
		f.Fail("GetWrapped", dbkey.ErrLocked)
		if _, err := s.Resume(dir); !errors.Is(err, dbkey.ErrLocked) || errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("Resume = %v, want ErrLocked only", err)
		}
		requireNoChanges(t, f, n)
		if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
			t.Fatal("want the pending file kept and no sidecar")
		}
	})

	t.Run("damaged dev pending key", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindDev))
		writeFile(t, dir, dbkey.DevKeyFile, []byte("short"))
		writeFile(t, dir, "watchtower.db", plaintextPage)
		if _, err := newDevStore().Resume(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Resume = %v, want fs.ErrNotExist: ForNew drops this key too", err)
		}
		if exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is still there")
		}
	})

	t.Run("pending mac without the entitlement", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		if _, err := newDevStore().Resume(dir); !errors.Is(err, dbkey.ErrNoEntitlement) {
			t.Fatalf("Resume = %v, want ErrNoEntitlement", err)
		}
		for _, name := range []string{dbkey.DevKeyFile, dbkey.SidecarFile} {
			if exists(t, dir, name) {
				t.Fatalf("%s written on a mac workspace", name)
			}
		}
		if !exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is gone")
		}
	})
}

func TestResume_TwoRacersOneKey(t *testing.T) {
	dir := t.TempDir()
	f := dbkeytest.NewFakeKeychain(group)
	writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
	want := seedMacItems(t, f, stage3PendingID, dbkey.KeyLen)
	n := len(f.Calls())

	stores := []*dbkey.Store{dbkey.NewStore(f), dbkey.NewStore(f)}
	keys := make([][]byte, len(stores))
	errs := make([]error, len(stores))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			p, err := s.Resume(dir)
			errs[i] = err
			if err == nil {
				keys[i] = p.Key()
			}
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racer %d: %v", i, err)
		}
	}
	if !bytes.Equal(keys[0], keys[1]) || !bytes.Equal(keys[0], want) {
		t.Fatal("the racers got different keys")
	}
	if countOp(f, "CreateSEKey") != 1 { // seedMacItems's own
		t.Fatalf("a racer minted: %v", f.Calls())
	}
	requireNoChanges(t, f, n)
}

// --- Commit ---

func TestCommit_IdempotentWhenPromoted(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	p, err := s.Mint(dir)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	// Another process's opener promotes the pending key first.
	key, err := dbkey.NewStore(f).ForNew(dir)
	if err != nil || !bytes.Equal(key, p.Key()) {
		t.Fatalf("ForNew = %x, %v; want the pending key", key, err)
	}
	before, err := dbkey.ReadSidecar(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatalf("Commit after a promotion = %v, want nil", err)
	}
	if after, err := dbkey.ReadSidecar(dir); err != nil || after != before {
		t.Fatalf("sidecar = %+v, %v; want it unchanged %+v", after, err, before)
	}
	if exists(t, dir, dbkey.PendingFile) {
		t.Fatal("a pending file came back")
	}
	if k, err := s.Existing(dir); err != nil || !bytes.Equal(k, p.Key()) {
		t.Fatalf("Existing = %x, %v; want the minted key", k, err)
	}
}

func TestCommit_OtherSidecarIsAnError(t *testing.T) {
	dir := t.TempDir()
	s, _ := newMacStore(t)
	p, err := s.Mint(dir)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
	err = p.Commit()
	if err == nil {
		t.Fatal("Commit beside another key's sidecar = nil, want an error")
	}
	for _, id := range []string{testKeyID, p.Sidecar().KeyID} {
		if !strings.Contains(err.Error(), id) {
			t.Fatalf("Commit error %q does not name %s", err, id)
		}
	}
	if sc, _ := dbkey.ReadSidecar(dir); sc.KeyID != testKeyID {
		t.Fatalf("sidecar %+v, want the other key's untouched", sc)
	}
}

// --- Existing promotes a pending sidecar ---

func TestExisting_PromotesPendingBesideEncryptedDB(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	p, err := s.Mint(dir)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	writeFile(t, dir, "watchtower.db", encryptedPage)
	n := len(f.Calls())
	key, err := dbkey.NewStore(f).Existing(dir)
	if err != nil || !bytes.Equal(key, p.Key()) {
		t.Fatalf("Existing = %x, %v; want the pending key", key, err)
	}
	if sc, err := dbkey.ReadSidecar(dir); err != nil || sc != p.Sidecar() {
		t.Fatalf("sidecar = %+v, %v; want the pending one", sc, err)
	}
	if exists(t, dir, dbkey.PendingFile) {
		t.Fatal("the pending file is still there")
	}
	requireNoChanges(t, f, n)
}

func TestExisting_PendingBesidePlaintextStaysMissing(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	if _, err := s.Mint(dir); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	writeFile(t, dir, "watchtower.db", plaintextPage)
	n := len(f.Calls())
	if _, err := dbkey.NewStore(f).Existing(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("Existing = %v, want ErrKeyMissing", err)
	}
	requireNoKeychainCalls(t, f, n)
	if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("want the pending file untouched and no sidecar")
	}
}

func TestExisting_PendingKeyGoneStaysMissing(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	if _, err := s.Mint(dir); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	f.Wipe()
	writeFile(t, dir, "watchtower.db", encryptedPage)
	n := len(f.Calls())
	_, err := dbkey.NewStore(f).Existing(dir)
	if !errors.Is(err, dbkey.ErrKeyMissing) || !strings.Contains(err.Error(), "encrypted database without "+dbkey.SidecarFile) {
		t.Fatalf("Existing = %v, want ErrKeyMissing in today's wording", err)
	}
	requireNoChanges(t, f, n)
	if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("want the pending file kept and no sidecar")
	}
}

// Preflight F1: only key loss reads as ErrKeyMissing; a locked Keychain
// stays ErrLocked, so no caller offers Start fresh or a restore for it.
func TestExisting_PendingLockedIsNotKeyMissing(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	if _, err := s.Mint(dir); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	writeFile(t, dir, "watchtower.db", encryptedPage)
	n := len(f.Calls())
	f.Fail("GetWrapped", dbkey.ErrLocked)
	_, err := dbkey.NewStore(f).Existing(dir)
	if !errors.Is(err, dbkey.ErrLocked) || errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("Existing = %v, want ErrLocked and not ErrKeyMissing", err)
	}
	requireNoChanges(t, f, n)
	if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("want the pending file kept and no sidecar")
	}
}

func TestExisting_TornPendingBesideEncryptedIsMissing(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	writeFile(t, dir, dbkey.PendingFile, []byte(`{"format":`))
	writeFile(t, dir, "watchtower.db", encryptedPage)
	if _, err := s.Existing(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("Existing = %v, want ErrKeyMissing", err)
	}
	requireNoKeychainCalls(t, f, 0)
	if !exists(t, dir, dbkey.PendingFile) {
		t.Fatal("Existing removed the torn pending file")
	}
}

// A caller that already holds dbkey.lock in this process (Start fresh's
// check, an unlock) opens the database through Existing: the promotion must
// not wait on its own process's lock. It loads the pending key and leaves
// the promotion to the next opener.
func TestExisting_PendingUnderHeldLockDoesNotWait(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	p, err := s.Mint(dir)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	writeFile(t, dir, "watchtower.db", encryptedPage)
	unlock, err := s.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	other := dbkey.NewStore(f)
	other.SetLockWait(5 * time.Second)
	start := time.Now()
	key, err := other.Existing(dir)
	unlock()
	if err != nil || !bytes.Equal(key, p.Key()) {
		t.Fatalf("Existing under a held lock = %x, %v; want the pending key", key, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Existing waited %v on this process's own lock", d)
	}
	if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("want no promotion while the lock is held")
	}
	// Once released, the next opener promotes it.
	if _, err := other.Existing(dir); err != nil {
		t.Fatal(err)
	}
	if exists(t, dir, dbkey.PendingFile) || !exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("want the pending key promoted after the lock is released")
	}
}

// A second unlock is a no-op: it must not drop the count another holder
// of the same directory's lock still has, or a nested Existing would wait
// on this process's own lock.
func TestLock_DoubleUnlockKeepsOtherHolder(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	p, err := s.Mint(dir)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	writeFile(t, dir, "watchtower.db", encryptedPage)
	first, err := s.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	first()
	first()
	held, err := s.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	first() // a third stray call while another holder has the lock
	other := dbkey.NewStore(f)
	other.SetLockWait(5 * time.Second)
	start := time.Now()
	key, err := other.Existing(dir)
	if err != nil || !bytes.Equal(key, p.Key()) {
		t.Fatalf("nested Existing = %x, %v; want the pending key", key, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("nested Existing waited %v on this process's own lock", d)
	}
}

// --- LoadPending (preflight F8: the check loads keys without promoting) ---

func TestLoadPending(t *testing.T) {
	t.Run("sidecar", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		want := seedMac(t, f, dir, testKeyID)
		if key, err := s.LoadPending(dir); err != nil || !bytes.Equal(key, want) {
			t.Fatalf("LoadPending = %x, %v; want the sidecar's key", key, err)
		}
	})

	t.Run("pending beside an encrypted database", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		p, err := s.Mint(dir)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "watchtower.db", encryptedPage)
		if err := os.Remove(filepath.Join(dir, dbkey.LockFile)); err != nil {
			t.Fatal(err)
		}
		before := dirNames(t, dir)
		n := len(f.Calls())
		key, err := dbkey.NewStore(f).LoadPending(dir)
		if err != nil || !bytes.Equal(key, p.Key()) {
			t.Fatalf("LoadPending = %x, %v; want the pending key", key, err)
		}
		if after := dirNames(t, dir); !slices.Equal(before, after) {
			t.Fatalf("LoadPending wrote: %v -> %v", before, after)
		}
		if exists(t, dir, dbkey.LockFile) {
			t.Fatal("LoadPending took dbkey.lock")
		}
		requireNoChanges(t, f, n)
	})

	t.Run("neither", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		_, err := s.LoadPending(dir)
		if !errors.Is(err, dbkey.ErrKeyMissing) || !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("LoadPending = %v, want ErrKeyMissing and fs.ErrNotExist", err)
		}
		requireNoKeychainCalls(t, f, 0)
	})

	t.Run("torn pending", func(t *testing.T) {
		dir := t.TempDir()
		s, _ := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, []byte(`{"format":`))
		if _, err := s.LoadPending(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("LoadPending = %v, want ErrKeyMissing", err)
		}
		if !exists(t, dir, dbkey.PendingFile) {
			t.Fatal("LoadPending removed the torn pending file")
		}
	})

	t.Run("locked", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		if _, err := s.Mint(dir); err != nil {
			t.Fatal(err)
		}
		f.Fail("GetWrapped", dbkey.ErrLocked)
		if _, err := dbkey.NewStore(f).LoadPending(dir); !errors.Is(err, dbkey.ErrLocked) || errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("LoadPending = %v, want ErrLocked only", err)
		}
	})
}

// --- DropPending ---

func TestDropPending_RefusesBesideEncryptedFile(t *testing.T) {
	for _, name := range []string{"watchtower.db", "agentlog.db"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s, f := newMacStore(t)
			p, err := s.Mint(dir)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, dir, name, encryptedPage)
			n := len(f.Calls())
			err = s.DropPending(dir, p.Sidecar().KeyID)
			if err == nil {
				t.Fatal("DropPending beside an encrypted file = nil, want a refusal")
			}
			if !errors.Is(err, dbkey.ErrPendingInUse) {
				t.Fatalf("DropPending refusal = %v, want ErrPendingInUse", err)
			}
			if errors.Is(err, dbkey.ErrKeyMissing) {
				t.Fatalf("DropPending refusal %v reads as key loss", err)
			}
			requireNoChanges(t, f, n)
			if !exists(t, dir, dbkey.PendingFile) {
				t.Fatal("the pending file is gone")
			}
			if _, err := dbkey.NewStore(f).Resume(dir); err != nil {
				t.Fatalf("the pending key no longer loads: %v", err)
			}
		})
	}
}

func TestDropPending_ClearsLeftovers(t *testing.T) {
	t.Run("pending key", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		p, err := s.Mint(dir)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "watchtower.db", plaintextPage)
		id := p.Sidecar().KeyID
		if err := s.DropPending(dir, id); err != nil {
			t.Fatalf("DropPending: %v", err)
		}
		if exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
			t.Fatal("want neither sidecar file")
		}
		if ids, _ := f.ListWrapped(group); len(ids) != 0 {
			t.Fatalf("wrapped items left: %v", ids)
		}
		if err := f.CreateSEKey(group, dbkey.SETagPrefix+id); err != nil {
			t.Fatalf("the SE key is still there: %v", err)
		}
		// Idempotent: nothing left to clear.
		if err := s.DropPending(dir, id); err != nil {
			t.Fatalf("second DropPending = %v, want nil", err)
		}
	})

	t.Run("items already gone", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		if err := s.DropPending(dir, stage3PendingID); err != nil {
			t.Fatalf("DropPending = %v, want nil (ErrKeyMissing ignored)", err)
		}
		if exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is still there")
		}
		if countOp(f, "DeleteSEKey") != 1 || countOp(f, "DeleteWrapped") != 1 {
			t.Fatalf("calls %v", f.Calls())
		}
	})

	t.Run("another key's pending is kept", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		err := s.DropPending(dir, testKeyID)
		if err == nil || !strings.Contains(err.Error(), stage3PendingID) || !strings.Contains(err.Error(), testKeyID) {
			t.Fatalf("DropPending for another id = %v, want an error naming both ids", err)
		}
		requireNoKeychainCalls(t, f, 0)
		if !exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is gone")
		}
	})

	t.Run("committed sidecar is kept", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, stage3PendingID, dbkey.KindMac))
		if err := s.DropPending(dir, stage3PendingID); !errors.Is(err, fs.ErrExist) {
			t.Fatalf("DropPending beside dbkey.json = %v, want fs.ErrExist", err)
		}
		requireNoKeychainCalls(t, f, 0)
		if !exists(t, dir, dbkey.SidecarFile) {
			t.Fatal("dbkey.json is gone")
		}
	})
}
