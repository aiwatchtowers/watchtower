package dbencrypt

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/sqlcipher"
)

// swappedWorkspace is a crash right after name's swap: name encrypted, its
// plaintext original at the temp. For watchtower.db the key is still
// pending; for agentlog.db watchtower.db is done and dbkey.json exists. It
// returns the key id that names the swapped file.
func swappedWorkspace(t *testing.T, name string) (*ws, string) {
	t.Helper()
	w := plainWorkspace(t)
	w.crashAt(stageSwapped, name)
	w.assertState(name, dbfile.Encrypted)
	if s, err := dbfile.Classify(w.path(name + SuffixEncrypting)); err != nil || s != dbfile.Plaintext {
		t.Fatalf("temp is %v, %v; want plaintext", s, err)
	}
	var id string
	if name == Files[0] {
		id = w.pendingSidecar().KeyID
	} else {
		id = w.sidecar().KeyID
	}
	w.restart()
	return w, id
}

// swappedRow is one row of spec §6.3's refined table after a swap.
type swappedRow struct {
	name string
	// setup changes the workspace or the Keychain before the second run.
	setup func(t *testing.T, w *ws, file, id string)
	// outcome: "retire", "rollback" or "unchanged" (then want is the error).
	outcome string
	want    error
}

func swappedRows() []swappedRow {
	ioErr := errors.New("disk I/O error")
	return []swappedRow{
		{name: "key verifies", outcome: "retire",
			setup: func(*testing.T, *ws, string, string) {}},
		{name: "another key", outcome: "rollback",
			setup: func(_ *testing.T, w *ws, _, id string) { w.rewrap(id) }},
		{name: "no key files", outcome: "rollback",
			setup: func(t *testing.T, w *ws, _, _ string) {
				for _, f := range []string{dbkey.SidecarFile, dbkey.PendingFile} {
					if err := os.Remove(w.path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
				}
			}},
		{name: "wiped keychain", outcome: "unchanged", want: dbkey.ErrKeyMissing,
			setup: func(_ *testing.T, w *ws, _, _ string) { w.kc.Wipe() }},
		{name: "locked", outcome: "unchanged", want: dbkey.ErrLocked,
			setup: func(_ *testing.T, w *ws, _, _ string) { w.kc.Fail("GetWrapped", dbkey.ErrLocked) }},
		{name: "osstatus -50", outcome: "unchanged", want: dbkey.ErrKeychain,
			setup: func(_ *testing.T, w *ws, _, _ string) {
				w.kc.Fail("GetWrapped", &dbkey.OSStatusError{Op: "GetWrapped", Status: -50})
			}},
		{name: "unknown osstatus", outcome: "unchanged", want: dbkey.ErrKeychain,
			setup: func(_ *testing.T, w *ws, _, _ string) {
				w.kc.Fail("GetWrapped", &dbkey.OSStatusError{Op: "GetWrapped", Status: -99999})
			}},
		{name: "no entitlement", outcome: "unchanged", want: dbkey.ErrNoEntitlement,
			setup: func(_ *testing.T, w *ws, _, _ string) {
				w.install(dbkey.NewStore(dbkeytest.NoEntitlement()))
			}},
		{name: "verify io error", outcome: "unchanged", want: ioErr,
			setup: func(t *testing.T, _ *ws, _, _ string) {
				setVerifyKey(t, func(string, []byte) error { return ioErr })
			}},
	}
}

// setVerifyKey replaces both key proofs: db.VerifyKey's and the
// rollback's immutable one under the -shm lock.
func setVerifyKey(t *testing.T, fn func(string, []byte) error) {
	t.Helper()
	prev, prevSwapped := verifyKey, verifySwapped
	verifyKey, verifySwapped = fn, fn
	t.Cleanup(func() { verifyKey, verifySwapped = prev, prevSwapped })
}

// stageLog records the stages a run passes; leftoverRetires counts the
// retires of a file this run did not export (a crashed run's plaintext).
type stageLog []struct {
	at   stage
	name string
}

func (l *stageLog) record(t *testing.T) {
	t.Helper()
	setHook(t, func(at stage, name string) error {
		*l = append(*l, struct {
			at   stage
			name string
		}{at, name})
		return nil
	})
}

func (l stageLog) leftoverRetires() int {
	n := 0
	exported := map[string]bool{}
	for _, e := range l {
		if e.at == stageExported {
			exported[e.name] = true
		}
		if e.at == stageRetire && !exported[e.name] {
			n++
		}
	}
	return n
}

// rowRun is one swapped row's run: the workspace, the key id that names the
// swapped file, the run's error, the stages it passed and the snapshot
// before it.
type rowRun struct {
	w      *ws
	id     string
	err    error
	log    stageLog
	before map[string]string
}

// runSwappedRow sets up row for file and runs.
func runSwappedRow(t *testing.T, row swappedRow, file string) rowRun {
	t.Helper()
	w, id := swappedWorkspace(t, file)
	row.setup(t, w, file, id)
	r := rowRun{w: w, id: id, before: snapshot(t, w.dir)}
	created := w.seCreated()
	r.log.record(t)
	_, r.err = w.run()
	hook = nil
	if row.outcome == "unchanged" && w.seCreated() != created {
		t.Errorf("a key was minted")
	}
	return r
}

func TestRun_SwappedStateTable(t *testing.T) {
	for _, file := range Files {
		for _, row := range swappedRows() {
			t.Run(file+"/"+row.name, func(t *testing.T) {
				r := runSwappedRow(t, row, file)
				w, id, err, before := r.w, r.id, r.err, r.before
				tmp := w.path(file + SuffixEncrypting)
				switch row.outcome {
				case "retire":
					if err != nil {
						t.Fatalf("Run: %v", err)
					}
					for _, f := range Files {
						w.assertState(f, dbfile.Encrypted)
					}
					w.assertNoLeftovers()
					if got := w.sidecar().KeyID; got != id {
						t.Errorf("key %s, want %s", got, id)
					}
					w.assertRowsIntact()
				case "rollback":
					assertNotExist(t, tmp)
					if file == Files[0] {
						// Rolled back, the pending key dropped, then a fresh run:
						// one new key, everything encrypted with it.
						if err != nil {
							t.Fatalf("Run: %v", err)
						}
						if got := w.sidecar().KeyID; got == id {
							t.Error("still the old key")
						}
						if n := w.seCreated(); n != 2 {
							t.Errorf("%d SE keys, want the first and one new", n)
						}
						for _, f := range Files {
							w.assertState(f, dbfile.Encrypted)
						}
						w.assertNoLeftovers()
						w.assertRowsIntact()
						return
					}
					// agentlog.db back to plaintext; watchtower.db's key is the
					// one that failed (or gone), so the run stops at the counter
					// read and watchtower.db is untouched.
					if err == nil {
						t.Error("Run: nil error, want the watchtower.db key's failure")
					}
					w.assertState(Files[1], dbfile.Plaintext)
					if snapshot(t, w.dir)[Files[0]] != before[Files[0]] {
						t.Error("watchtower.db changed")
					}
				case "unchanged":
					if !errors.Is(err, row.want) {
						t.Fatalf("Run: %v; want %v", err, row.want)
					}
					assertSnapshot(t, w.dir, before)
				}
			})
		}
	}
}

func TestRun_NeverRetiresWithoutVerifiedKey(t *testing.T) {
	for _, file := range Files {
		for _, row := range swappedRows() {
			t.Run(file+"/"+row.name, func(t *testing.T) {
				log := runSwappedRow(t, row, file).log
				want := 0
				if row.outcome == "retire" {
					want = 1
				}
				if got := log.leftoverRetires(); got != want {
					t.Errorf("%d retires of the crashed run's plaintext, want %d (%v)", got, want, log)
				}
			})
		}
		classes := map[string]error{
			"wrong key": db.ErrWrongKey,
			"io":        errors.New("disk I/O error"),
			"busy":      sqlcipher.Error{Code: sqlcipher.ErrBusy},
		}
		for class, verr := range classes {
			t.Run(file+"/verify "+class, func(t *testing.T) {
				w, _ := swappedWorkspace(t, file)
				tmp := w.path(file + SuffixEncrypting)
				plain, err := os.ReadFile(tmp)
				if err != nil {
					t.Fatal(err)
				}
				setVerifyKey(t, func(string, []byte) error { return verr })
				var log stageLog
				log.record(t)
				_, _ = w.run()
				if n := log.leftoverRetires(); n != 0 {
					t.Errorf("retired after VerifyKey failed with %v", verr)
				}
				if errors.Is(verr, db.ErrWrongKey) {
					// Positive proof: the plaintext went back under its name.
					return
				}
				got, err := os.ReadFile(tmp)
				if err != nil {
					t.Fatalf("the plaintext at the temp: %v", err)
				}
				if !slices.Equal(got, plain) {
					t.Error("the plaintext at the temp changed")
				}
			})
		}
	}
}

func TestRun_Step0BeforeSwap(t *testing.T) {
	t.Run("sidecar key fails to load", func(t *testing.T) {
		w := plainWorkspace(t)
		writeSidecar(t, w.dir, dbkey.SidecarFile, "00112233445566778899aabbccddeeff", dbkey.KindMac)
		w.kc.Fail("GetWrapped", dbkey.ErrLocked)
		before := snapshot(t, w.dir)
		if _, err := w.run(); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("Run: %v; want ErrLocked", err)
		}
		assertSnapshot(t, w.dir, before)
	})
	t.Run("pending resumed", func(t *testing.T) {
		w := plainWorkspace(t)
		p, err := w.store.Mint(w.dir) // a run that crashed between its mint and its export
		if err != nil {
			t.Fatal(err)
		}
		id := p.Sidecar().KeyID
		w.restart()
		w.mustRun()
		if got := w.sidecar().KeyID; got != id || w.seCreated() != 1 {
			t.Errorf("key %s (want %s), %d SE keys", got, id, w.seCreated())
		}
		w.assertNoLeftovers()
	})
	t.Run("nothing: minted", func(t *testing.T) {
		w := plainWorkspace(t)
		w.mustRun()
		if w.seCreated() != 1 || w.sidecar().Kind != dbkey.KindMac {
			t.Errorf("%d SE keys, sidecar %+v", w.seCreated(), w.sidecar())
		}
	})
	t.Run("swapped file and a failing sidecar key", func(t *testing.T) {
		w, _ := swappedWorkspace(t, Files[1])
		w.kc.Fail("GetWrapped", dbkey.ErrLocked)
		before := snapshot(t, w.dir)
		created, calls := w.seCreated(), w.calls("CreateSEKey")
		if _, err := w.run(); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("Run: %v; want the table's ErrLocked row", err)
		}
		assertSnapshot(t, w.dir, before)
		if w.seCreated() != created || w.calls("CreateSEKey") != calls {
			t.Error("minted")
		}
	})
}

// TestRun_RollbackPendingOutcomes covers DropPending's two refusals after a
// rollback: an opener promoted the pending key meanwhile (fs.ErrExist), or
// an encrypted file still needs it (ErrPendingInUse). Neither fails the run:
// the next step 0 takes the key that is left.
func TestRun_RollbackPendingOutcomes(t *testing.T) {
	t.Run("promoted by an opener", func(t *testing.T) {
		w, id := swappedWorkspace(t, Files[0])
		w.rewrap(id)
		setVerifyKey(t, func(path string, key []byte) error {
			// Another process opens the database first: it promotes the
			// pending key, which loads (it is just not this file's).
			k, err := dbkey.NewStore(w.kc).Existing(w.dir)
			clear(k)
			if err != nil {
				t.Errorf("the other opener: %v", err)
			}
			return verifyKeyImmutable(path, key)
		})
		res, err := w.run()
		if err != nil {
			t.Fatalf("Run: %+v, %v", res, err)
		}
		if got := w.sidecar().KeyID; got != id {
			t.Errorf("sidecar key %s, want the promoted %s", got, id)
		}
		for _, f := range Files {
			w.assertState(f, dbfile.Encrypted)
		}
		w.assertNoLeftovers()
		verifyKey, verifySwapped = db.VerifyKey, verifyKeyImmutable
		w.restart()
		w.assertRowsIntact()
	})
	t.Run("an encrypted file needs it", func(t *testing.T) {
		w, id := swappedWorkspace(t, Files[0])
		w.rewrap(id)
		// agentlog.db encrypted with the pending key: DropPending refuses.
		enc, err := os.ReadFile(w.path(Files[0]))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(w.path(Files[1]), enc, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := w.run()
		if err != nil {
			t.Fatalf("Run: %+v, %v", res, err)
		}
		if got := w.sidecar().KeyID; got != id {
			t.Errorf("sidecar key %s, want the kept pending %s", got, id)
		}
		w.assertState(Files[0], dbfile.Encrypted)
		w.assertNoLeftovers()
		w.restart()
		w.assertRowsIntact()
	})
}

func TestRun_RollbackRemovesTheEncryptedWAL(t *testing.T) {
	w, _ := swappedWorkspace(t, Files[0])
	if err := os.Remove(w.path(dbkey.PendingFile)); err != nil {
		t.Fatal(err)
	}
	// An opener keyed the encrypted file and left a WAL under its name.
	for _, c := range []string{"-wal", "-shm"} {
		if err := os.WriteFile(w.path(Files[0]+c), []byte("encrypted frames"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setHook(t, func(at stage, name string) error {
		if at == stageExported && name == Files[0] {
			// The fresh run after the rollback: no foreign WAL beside the
			// plaintext it exported from. The -shm stays (the rollback
			// held its dead-man byte, as the restore's swap back does);
			// the first connection reinitialises it.
			if data, err := os.ReadFile(w.path(Files[0] + "-wal")); err == nil && string(data) == "encrypted frames" {
				t.Error("the encrypted file's -wal met the plaintext")
			}
		}
		return nil
	})
	if _, err := w.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	w.restart()
	w.assertRowsIntact()
}

func TestRun_CleanTempNeedsTheKey(t *testing.T) {
	t.Run("key opens it", func(t *testing.T) {
		w := plainWorkspace(t)
		w.crashAt(stageZeroed, Files[0])
		w.restart()
		w.mustRun()
		w.assertNoLeftovers()
	})
	t.Run("key does not load", func(t *testing.T) {
		w := plainWorkspace(t)
		w.crashAt(stageZeroed, Files[0])
		w.restart()
		w.kc.Fail("GetWrapped", dbkey.ErrLocked)
		before := snapshot(t, w.dir)
		if _, err := Run(context.Background(), w.dir, w.opts()); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("Run: %v; want ErrLocked", err)
		}
		assertSnapshot(t, w.dir, before)
	})
}

// TestRun_LeftoverRetireFailureIsCounted: a re-run's retire of the crashed
// run's plaintext counts toward the cap like the in-run retire.
func TestRun_LeftoverRetireFailureIsCounted(t *testing.T) {
	w, _ := swappedWorkspace(t, Files[0])
	setHook(t, func(at stage, name string) error {
		if at == stageRetire && name == Files[0] {
			return errors.New("retire failed")
		}
		return nil
	})
	res, err := w.run()
	if err == nil || res.Failures != 1 {
		t.Fatalf("Run = %+v, %v; want one counted failure", res, err)
	}
	hook = nil
	if n := w.failures(); n != 1 {
		t.Errorf("counter %d, want 1", n)
	}
	if s, err := dbfile.Classify(w.path(Files[0] + SuffixEncrypting)); err != nil || s != dbfile.Plaintext {
		t.Errorf("the plaintext at the temp: %v, %v", s, err)
	}
}

func setBetweenKeyFileStats(t *testing.T, fn func(dir string)) {
	t.Helper()
	prev := betweenKeyFileStats
	betweenKeyFileStats = fn
	t.Cleanup(func() { betweenKeyFileStats = prev })
}

// TestKeyFiles_PromotionBetweenTheReads: an opener promoting the pending
// key (one rename, pending → dbkey.json) between keyFiles' two reads never
// makes both read absent.
func TestKeyFiles_PromotionBetweenTheReads(t *testing.T) {
	dir := t.TempDir()
	writeSidecar(t, dir, dbkey.PendingFile, "00112233445566778899aabbccddeeff", dbkey.KindMac)
	setBetweenKeyFileStats(t, func(dir string) {
		if err := os.Rename(filepath.Join(dir, dbkey.PendingFile), filepath.Join(dir, dbkey.SidecarFile)); err != nil {
			t.Errorf("promote: %v", err)
		}
	})
	sidecar, pending, err := keyFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !sidecar && !pending {
		t.Error("neither key file read as present across a promotion")
	}
}

// TestRun_NoKeyFilesProofWaitsForAPromotion: "neither key file" is read
// again under dbkey.lock before it rolls a swapped file back, so a
// promotion under way (both names empty for a moment, under that lock) is
// waited for, and the key it commits retires the plaintext: no rollback,
// no export again.
func TestRun_NoKeyFilesProofWaitsForAPromotion(t *testing.T) {
	w, id := swappedWorkspace(t, Files[0])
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
	reading := make(chan struct{})
	var once sync.Once
	setBetweenKeyFileStats(t, func(string) { once.Do(func() { close(reading) }) })
	var log stageLog
	log.record(t)
	done := make(chan error, 1)
	go func() {
		_, err := w.run()
		done <- err
	}()
	<-reading
	// Long enough for a run that reads without the lock to find neither
	// file and roll back.
	time.Sleep(300 * time.Millisecond)
	writeFile(t, w.path(dbkey.SidecarFile), string(pending))
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	hook = nil
	for _, e := range log {
		if e.at == stageExported && e.name == Files[0] {
			t.Fatalf("watchtower.db exported again: it was rolled back (%v)", log)
		}
	}
	if n := log.leftoverRetires(); n != 1 {
		t.Errorf("%d retires of the crashed run's plaintext, want 1 (%v)", n, log)
	}
	if got := w.sidecar().KeyID; got != id {
		t.Errorf("key %s, want %s", got, id)
	}
	if n := w.seCreated(); n != 1 {
		t.Errorf("%d SE keys, want 1", n)
	}
	for _, f := range Files {
		w.assertState(f, dbfile.Encrypted)
	}
	w.assertNoLeftovers()
	w.assertRowsIntact()
}

// TestRun_RollbackRefusedWhileTheFileIsOpen: a process that keyed the
// encrypted file before its key went (a hook, an MCP server, a --force
// daemon caching the key) still has it open, so the rollback's -shm lock
// is held: in_use, nothing changed, nothing counted. Once it exits the
// rollback runs, and the plaintext comes back.
func TestRun_RollbackRefusedWhileTheFileIsOpen(t *testing.T) {
	w, _ := swappedWorkspace(t, Files[0])
	key, err := w.store.LoadPending(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperKeyEnv, hex.EncodeToString(key))
	clear(key)
	h := startHelper(t, "keyed-holder", w.path(Files[0]))
	if line := h.waitLine(t); line != "ready" {
		t.Fatalf("helper: %q", line)
	}
	// The key is gone: no key file names it.
	if err := os.Remove(w.path(dbkey.PendingFile)); err != nil {
		t.Fatal(err)
	}
	w.restart()
	before := snapshot(t, w.dir)
	res, err := w.run()
	if !errors.Is(err, ErrInUse) || res.Skipped != "in_use" {
		t.Fatalf("Run = %+v, %v; want in_use", res, err)
	}
	assertSnapshot(t, w.dir, before)
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertState(Files[0]+SuffixEncrypting, dbfile.Plaintext)
	if w.failures() != 0 {
		t.Error("counted")
	}

	_ = h.stdin.Close()
	if err := h.wait(t, 10*time.Second); err != nil {
		t.Fatalf("helper: %v (stderr %q)", err, h.stderr.String())
	}
	w.mustRun()
	for _, f := range Files {
		w.assertState(f, dbfile.Encrypted)
	}
	w.assertNoLeftovers()
	w.assertRowsIntact()
}

// TestRun_RollbackHoldsTheSHMLockThroughTheProof: the rollback's -shm lock
// is taken before its proof and released once the swap back is done.
func TestRun_RollbackHoldsTheSHMLockThroughTheProof(t *testing.T) {
	w, _ := swappedWorkspace(t, Files[0])
	if err := os.Remove(w.path(dbkey.PendingFile)); err != nil {
		t.Fatal(err)
	}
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
	setHook(t, func(at stage, name string) error {
		if name != Files[0] {
			return nil
		}
		if _, ok := seen[at]; !ok && (at == stageRollbackProve || at == stageDeleteMode) {
			seen[at] = probe()
		}
		return nil
	})
	w.mustRun()
	if seen[stageRollbackProve] != "held" || seen[stageDeleteMode] != "free" {
		t.Errorf("lock at the proof, then at the fresh run: %v; want held, then free", seen)
	}
}

// TestRun_RetireNotBlockedByAnOpener: the -shm lock is the rollback's
// alone. With a key that opens the swapped file, a process holding it open
// (an opener that promoted the pending key) does not stop the retire.
func TestRun_RetireNotBlockedByAnOpener(t *testing.T) {
	w, id := swappedWorkspace(t, Files[0])
	key, err := w.store.LoadPending(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperKeyEnv, hex.EncodeToString(key))
	clear(key)
	h := startHelper(t, "keyed-holder", w.path(Files[0]))
	if line := h.waitLine(t); line != "ready" {
		t.Fatalf("helper: %q", line)
	}
	w.mustRun()
	if got := w.sidecar().KeyID; got != id {
		t.Errorf("key %s, want %s", got, id)
	}
	for _, f := range Files {
		w.assertState(f, dbfile.Encrypted)
	}
	w.assertNoLeftovers()
}
