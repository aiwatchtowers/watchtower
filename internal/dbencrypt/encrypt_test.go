package dbencrypt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/fsutil"
	"watchtower/internal/sqlcipher"
)

func TestRun_EncryptsBothFiles(t *testing.T) {
	w := plainWorkspace(t)
	var phases []string
	opts := w.opts()
	opts.Phase = func(p string) { phases = append(phases, p) }
	res, err := Run(context.Background(), w.dir, opts)
	if err != nil {
		t.Fatalf("Run: %v (%+v)", err, res)
	}
	for _, name := range Files {
		w.assertState(name, dbfile.Encrypted)
	}
	w.assertNoLeftovers()
	sc := w.sidecar()
	if !res.Encrypted || !slices.Equal(res.Files, Files) || res.KeyID != sc.KeyID || res.Skipped != "" {
		t.Errorf("result %+v, sidecar key %s", res, sc.KeyID)
	}
	if !slices.Equal(phases, []string{"encrypt"}) {
		t.Errorf("phases %v", phases)
	}
	w.restart()
	w.assertRowsIntact()

	d, err := db.OpenExisting(w.path(Files[0]), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var last, goose string
	if err := d.QueryRow(`SELECT value FROM db_maintenance WHERE key = 'last_compacted_version'`).Scan(&last); err != nil {
		t.Fatalf("last_compacted_version: %v", err)
	}
	if err := d.QueryRow(`SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&goose); err != nil {
		t.Fatal(err)
	}
	if last != goose {
		t.Errorf("last_compacted_version %s, goose max %s", last, goose)
	}
	var mode string
	if err := d.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode %q, %v; want wal", mode, err)
	}
	if err := db.VerifyKey(w.path(Files[1]), mustKey(t, w)); err != nil {
		t.Errorf("agentlog.db does not open with the key: %v", err)
	}
}

func mustKey(t *testing.T, w *ws) []byte {
	t.Helper()
	key, err := w.store.Existing(w.dir)
	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	return key
}

func TestRun_PreservesRowids(t *testing.T) {
	w := plainWorkspace(t)
	withoutKeySource(t, func() {
		d, err := db.Open(w.path(Files[0]))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SeedRowidTablesForTest(d); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	})
	snap := func() map[string][]string {
		d, err := db.OpenExisting(w.path(Files[0]), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		s, err := db.RowidSnapshotForTest(d)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snap()
	w.mustRun()
	w.assertState(Files[0], dbfile.Encrypted)
	after := snap()
	for table, rows := range before {
		if len(rows) == 0 {
			t.Fatalf("%s: no rows seeded", table)
		}
		if !slices.Equal(rows, after[table]) {
			t.Errorf("%s rowids changed:\nbefore %v\nafter  %v", table, rows, after[table])
		}
	}
}

// The words index of the recordings has no copy of the text to rebuild from,
// so the export must carry it whole: search, an edit and a delete still work.
func TestEncrypt_KeepsTranscriptsPrefixIndex(t *testing.T) {
	w := plainWorkspace(t)
	exec := func(d *db.DB, stmt string, args ...any) {
		t.Helper()
		if _, err := d.Exec(stmt, args...); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	const insert = `INSERT INTO meeting_transcripts (id, title, transcript_text) VALUES (?, 'Sync', ?)`
	withoutKeySource(t, func() {
		d, err := db.Open(w.path(Files[0]))
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		exec(d, insert, 1001, "meeting launching")
		exec(d, insert, 1002, "meeting pricing")
		exec(d, insert, 1005, "meeting ёлка")
	})
	w.mustRun()
	w.assertState(Files[0], dbfile.Encrypted)

	d, err := db.Open(w.path(Files[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	check := func(step, prefix string, want ...int64) {
		t.Helper()
		rows, err := d.Query(`SELECT rowid FROM transcripts_prefix_fts WHERE transcripts_prefix_fts MATCH ? ORDER BY rowid`,
			`"`+prefix+`"*`)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		defer rows.Close()
		var got []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got = append(got, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q finds %v, want %v", step, prefix, got, want)
		}
	}
	check("search", "meetin", 1001, 1002, 1005)
	check("search", "елк", 1005)
	exec(d, `UPDATE meeting_transcripts SET transcript_text = 'invoicing' WHERE id = 1001`)
	check("edit", "invoici", 1001)
	check("edit", "launchi")
	exec(d, `DELETE FROM meeting_transcripts WHERE id = 1002`)
	check("delete", "pricin")
	check("delete", "meetin", 1005)
}

// encryptedWatchtower builds a workspace whose watchtower.db is encrypted
// by store (a Stage 2 install) beside a plaintext agentlog.db.
func encryptedWatchtower(t *testing.T, kc dbkey.Keychain) *ws {
	t.Helper()
	dir := t.TempDir()
	w := &ws{t: t, dir: dir}
	if fake, ok := kc.(*dbkeytest.FakeKeychain); ok {
		w.kc = fake
	}
	w.install(dbkey.NewStore(kc))
	seedWatchtower(t, w.path(Files[0]))
	withoutKeySource(t, func() { seedAgentlog(t, w.path(Files[1])) })
	w.assertState(Files[0], dbfile.Encrypted)
	w.assertState(Files[1], dbfile.Plaintext)
	t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }))
	w.install(dbkey.NewStore(kc))
	return w
}

func TestRun_KeyOrigin(t *testing.T) {
	t.Run("minted", func(t *testing.T) {
		w := plainWorkspace(t)
		var sawPending, sawSidecar bool
		setHook(t, func(at stage, name string) error {
			if at == stageSwapped && name == Files[0] {
				sawPending, sawSidecar = w.exists(dbkey.PendingFile), w.exists(dbkey.SidecarFile)
			}
			return nil
		})
		w.mustRun()
		if !sawPending || sawSidecar {
			t.Errorf("after the swap: pending %v, sidecar %v; want the key still pending", sawPending, sawSidecar)
		}
		if w.sidecar().Kind != dbkey.KindMac || w.seCreated() != 1 {
			t.Errorf("sidecar %+v, SE keys %d", w.sidecar(), w.seCreated())
		}
	})
	t.Run("mac sidecar, agentlog only", func(t *testing.T) {
		w := encryptedWatchtower(t, dbkeytest.NewFakeKeychain(testGroup))
		before := w.calls("CreateSEKey")
		db0 := snapshot(t, w.dir)[Files[0]]
		res := w.mustRun()
		if !slices.Equal(res.Files, []string{Files[1]}) {
			t.Errorf("files %v", res.Files)
		}
		w.assertState(Files[1], dbfile.Encrypted)
		if w.calls("CreateSEKey") != before {
			t.Error("a key was minted beside an existing sidecar")
		}
		if snapshot(t, w.dir)[Files[0]] != db0 {
			t.Error("watchtower.db was rewritten")
		}
		w.assertNoLeftovers()
	})
	t.Run("dev sidecar", func(t *testing.T) {
		w := encryptedWatchtower(t, dbkeytest.NoEntitlement())
		res := w.mustRun()
		if !slices.Equal(res.Files, []string{Files[1]}) || w.sidecar().Kind != dbkey.KindDev {
			t.Errorf("files %v, sidecar %+v", res.Files, w.sidecar())
		}
		w.assertState(Files[1], dbfile.Encrypted)
		if err := db.VerifyKey(w.path(Files[1]), mustKey(t, w)); err != nil {
			t.Errorf("agentlog.db does not open with the dev key: %v", err)
		}
	})
	noKeychain := func(t *testing.T, kc dbkey.Keychain) {
		w := plainWorkspace(t)
		w.install(dbkey.NewStore(kc))
		before := snapshot(t, w.dir)
		res, err := w.run()
		if !errors.Is(err, ErrNoKeychain) || res.Skipped != "no_keychain" {
			t.Fatalf("Run = %+v, %v; want ErrNoKeychain", res, err)
		}
		assertSnapshot(t, w.dir, before)
	}
	t.Run("dev capability", func(t *testing.T) { noKeychain(t, dbkeytest.NoEntitlement()) })
	t.Run("unsupported", func(t *testing.T) { noKeychain(t, nil) })
	t.Run("sidecar key missing", func(t *testing.T) {
		w := plainWorkspace(t)
		writeSidecar(t, w.dir, dbkey.SidecarFile, "00112233445566778899aabbccddeeff", dbkey.KindMac)
		before := snapshot(t, w.dir)
		_, err := w.run()
		if !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("Run: %v; want ErrKeyMissing", err)
		}
		assertSnapshot(t, w.dir, before)
	})
}

func writeSidecar(t *testing.T, dir, name, id string, kind dbkey.Kind) {
	t.Helper()
	data := []byte(`{"format":` + strconv.Itoa(dbkey.SidecarFormat) + `,"key_id":"` + id + `","kind":"` + string(kind) + `","created_at":"2026-12-01T00:00:00Z"}`)
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRun_CrashStates(t *testing.T) {
	stops := []stage{stageExported, stageVerified, stageSwapped, stageCommit, stageZeroed, stageUnlinked}
	for _, name := range Files {
		for _, at := range stops {
			if at == stageCommit && name != Files[0] {
				continue // only the first file commits the key
			}
			t.Run(name+"/"+string(at), func(t *testing.T) {
				w := plainWorkspace(t)
				w.crashAt(at, name)
				var firstID string
				if w.exists(dbkey.SidecarFile) {
					firstID = w.sidecar().KeyID
				} else {
					firstID = w.pendingSidecar().KeyID
				}
				w.restart()
				w.mustRun()
				for _, f := range Files {
					w.assertState(f, dbfile.Encrypted)
				}
				w.assertNoLeftovers()
				if got := w.sidecar().KeyID; got != firstID {
					t.Errorf("key %s, want the first key %s", got, firstID)
				}
				if n := w.seCreated(); n != 1 {
					t.Errorf("%d SE keys created, want 1", n)
				}
				w.assertRowsIntact()
			})
		}
	}
}

func TestRun_RetireWithSidecarCommittedEarly(t *testing.T) {
	w := plainWorkspace(t)
	setHook(t, func(at stage, name string) error {
		if at == stageSwapped && name == Files[0] {
			// Another process opens the database: it promotes the pending key.
			key, err := dbkey.NewStore(w.kc).Existing(w.dir)
			if err != nil {
				t.Errorf("another opener: %v", err)
			}
			clear(key)
			if !w.exists(dbkey.SidecarFile) {
				t.Error("the other opener did not commit")
			}
		}
		return nil
	})
	res := w.mustRun()
	if !slices.Equal(res.Files, Files) {
		t.Errorf("files %v", res.Files)
	}
	w.assertNoLeftovers()
}

func TestRun_NoEncryptingWALLeft(t *testing.T) {
	check := func(t *testing.T, w *ws) {
		t.Helper()
		matches, err := filepath.Glob(filepath.Join(w.dir, "*"+SuffixEncrypting+"-*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) > 0 {
			t.Errorf("left: %v", matches)
		}
	}
	t.Run("after the run", func(t *testing.T) {
		w := plainWorkspace(t)
		w.mustRun()
		check(t, w)
	})
	t.Run("after a crash at the swap", func(t *testing.T) {
		w := plainWorkspace(t)
		w.crashAt(stageSwapped, Files[0])
		check(t, w)
	})
}

func TestRun_Disk(t *testing.T) {
	t.Run("not enough free", func(t *testing.T) {
		w := plainWorkspace(t)
		t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1024, nil }))
		before := snapshot(t, w.dir)
		res, err := w.run()
		if !errors.Is(err, ErrDisk) || res.Skipped != "disk" {
			t.Fatalf("Run = %+v, %v; want ErrDisk", res, err)
		}
		assertSnapshot(t, w.dir, before)
		if len(w.kc.Calls()) != 0 {
			t.Errorf("Keychain called: %v", w.kc.Calls())
		}
	})
	t.Run("SQLITE_FULL in the export", func(t *testing.T) {
		w := plainWorkspace(t)
		setHook(t, func(at stage, name string) error {
			if at == stageExported {
				return sqlcipher.Error{Code: sqlcipher.ErrFull}
			}
			return nil
		})
		res, err := w.run()
		if !errors.Is(err, ErrDisk) || res.Skipped != "disk" {
			t.Fatalf("Run = %+v, %v; want ErrDisk", res, err)
		}
		assertNotExist(t, w.path(Files[0]+SuffixEncrypting))
		w.assertState(Files[0], dbfile.Plaintext)
		assertWAL(t, w.path(Files[0]))
		if w.failures() != 0 {
			t.Error("a full disk was counted")
		}
	})
}

// corruptCopy overwrites the copy's second page.
func corruptCopy(t *testing.T, w *ws, name string) {
	t.Helper()
	f, err := os.OpenFile(w.path(name+SuffixEncrypting), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	junk := make([]byte, 4096)
	for i := range junk {
		junk[i] = byte(i * 7)
	}
	if _, err := f.WriteAt(junk, 4096); err != nil {
		t.Fatal(err)
	}
}

func corruptingHook(t *testing.T, w *ws) {
	t.Helper()
	setHook(t, func(at stage, name string) error {
		if at == stageExported && name == Files[0] {
			corruptCopy(t, w, name)
		}
		return nil
	})
}

func TestRun_VerifyFailureNoSwap(t *testing.T) {
	w := plainWorkspace(t)
	corruptingHook(t, w)
	res, err := w.run()
	if err == nil || res.Error == "" || res.Skipped != "" {
		t.Fatalf("Run = %+v, %v; want a failure", res, err)
	}
	w.assertState(Files[0], dbfile.Plaintext)
	assertNotExist(t, w.path(Files[0]+SuffixEncrypting))
	assertWAL(t, w.path(Files[0]))
	if res.Failures != 1 || w.failures() != 1 || res.GaveUp {
		t.Errorf("failures: result %d, counter %d, gave up %v", res.Failures, w.failures(), res.GaveUp)
	}
	w.restart()
	w.assertRowsIntact()
}

func TestRun_FailureCapGivesUp(t *testing.T) {
	w := plainWorkspace(t)
	corruptingHook(t, w)
	for i := 1; i <= db.EncryptMaxFailures; i++ {
		res, err := w.run()
		if err == nil || res.Failures != i || res.GaveUp != (i == db.EncryptMaxFailures) {
			t.Fatalf("run %d: %+v, %v", i, res, err)
		}
	}
	hook = nil
	c, err := CheckDir(w.dir, w.opts())
	if err != nil || c.Due || c.Skipped != "gave_up" || c.Failures != db.EncryptMaxFailures {
		t.Fatalf("CheckDir = %+v, %v; want gave_up", c, err)
	}
	if res, err := w.run(); !errors.Is(err, ErrGaveUp) || res.Skipped != "gave_up" {
		t.Fatalf("Run = %+v, %v; want ErrGaveUp", res, err)
	}
	next := w.opts()
	next.Version = "1.1.0"
	if c, err := CheckDir(w.dir, next); err != nil || !c.Due || c.Skipped != "" {
		t.Fatalf("a new version: CheckDir = %+v, %v; want due", c, err)
	}
	force := w.opts()
	force.Force = true
	if res, err := Run(context.Background(), w.dir, force); err != nil || !res.Encrypted {
		t.Fatalf("Force: %+v, %v", res, err)
	}
	w.assertState(Files[0], dbfile.Encrypted)
}

func TestRun_NotCountedFailures(t *testing.T) {
	cases := map[string]func(t *testing.T, w *ws) error{
		"busy": func(t *testing.T, w *ws) error {
			unlock, ok, err := fsutil.TryLockFile(w.path(LockFile))
			if err != nil || !ok {
				t.Fatalf("lock: %v %v", ok, err)
			}
			defer unlock()
			_, err = w.run()
			return err
		},
		"in use": func(t *testing.T, w *ws) error {
			d, err := db.OpenExisting(w.path(Files[0]), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			tx, err := d.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM messages`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			_, err = w.run()
			return err
		},
		"disk": func(t *testing.T, w *ws) error {
			t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1, nil }))
			_, err := w.run()
			return err
		},
		"interrupted": func(t *testing.T, w *ws) error {
			ctx, cancel := context.WithCancel(context.Background())
			setHook(t, func(at stage, name string) error {
				if at == stageExported {
					cancel()
				}
				return nil
			})
			_, err := Run(ctx, w.dir, w.opts())
			return err
		},
		"unsupported": func(t *testing.T, w *ws) error {
			swapUnsupported(t, false)
			_, err := w.run()
			return err
		},
		"locked": func(t *testing.T, w *ws) error {
			w.kc.Fail("CreateSEKey", dbkey.ErrLocked)
			_, err := w.run()
			return err
		},
	}
	want := map[string]error{"busy": ErrBusy, "in use": ErrInUse, "disk": ErrDisk,
		"interrupted": ErrInterrupted, "unsupported": ErrUnsupportedFS, "locked": dbkey.ErrLocked}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			w := plainWorkspace(t)
			if err := run(t, w); !errors.Is(err, want[name]) {
				t.Fatalf("Run: %v; want %v", err, want[name])
			}
			if n := w.failures(); n != 0 {
				t.Errorf("counted: %d", n)
			}
			w.assertState(Files[0], dbfile.Plaintext)
			assertWAL(t, w.path(Files[0]))
		})
	}
}

// swapUnsupported makes swapFiles fail as a disk without an atomic swap;
// probeOK lets the probe's swap through.
func swapUnsupported(t *testing.T, probeOK bool) {
	t.Helper()
	prev := swapFiles
	swapFiles = func(a, b string) error {
		if probeOK && filepath.Base(a) == probeNames[0] {
			return prev(a, b)
		}
		return fsutil.ErrSwapUnsupported
	}
	t.Cleanup(func() { swapFiles = prev })
}

func TestRun_InterruptDuringExport(t *testing.T) {
	w := plainWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setHook(t, func(at stage, name string) error {
		if at == stageExported {
			cancel()
		}
		return nil
	})
	res, err := Run(ctx, w.dir, w.opts())
	if !errors.Is(err, ErrInterrupted) || res.Skipped != "interrupted" || res.Encrypted {
		t.Fatalf("Run = %+v, %v; want ErrInterrupted", res, err)
	}
	w.assertState(Files[0], dbfile.Plaintext)
	assertNotExist(t, w.path(Files[0]+SuffixEncrypting))
	assertWAL(t, w.path(Files[0]))
}

func TestRun_InterruptAfterSwapIsHeld(t *testing.T) {
	w := plainWorkspace(t)
	agentlog := snapshot(t, w.dir)[Files[1]]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setHook(t, func(at stage, name string) error {
		if at == stageSwapped {
			cancel()
		}
		return nil
	})
	res, err := Run(ctx, w.dir, w.opts())
	if !errors.Is(err, ErrInterrupted) || res.Skipped != "interrupted" {
		t.Fatalf("Run = %+v, %v; want ErrInterrupted", res, err)
	}
	if !slices.Equal(res.Files, []string{Files[0]}) || res.KeyID == "" || res.KeyID != w.sidecar().KeyID {
		t.Errorf("result %+v", res)
	}
	w.assertState(Files[0], dbfile.Encrypted)
	assertNotExist(t, w.path(Files[0]+SuffixEncrypting))
	assertNotExist(t, w.path(dbkey.PendingFile))
	if snapshot(t, w.dir)[Files[1]] != agentlog {
		t.Error("agentlog.db changed")
	}
	if c, err := CheckDir(w.dir, w.opts()); err != nil || !c.Due || !slices.Equal(c.Files, []string{Files[1]}) {
		t.Errorf("CheckDir = %+v, %v; want agentlog.db due", c, err)
	}
}

func TestRun_Busy(t *testing.T) {
	w := plainWorkspace(t)
	setHook(t, func(at stage, name string) error {
		if at != stageExported || name != Files[0] {
			return nil
		}
		before := snapshot(t, w.dir)
		res, err := Run(context.Background(), w.dir, w.opts())
		if !errors.Is(err, ErrBusy) || res.Skipped != "busy" {
			t.Errorf("second Run = %+v, %v; want ErrBusy", res, err)
		}
		assertSnapshot(t, w.dir, before)
		return nil
	})
	w.mustRun()
}

func TestRun_UnsupportedFS(t *testing.T) {
	t.Run("at the probe", func(t *testing.T) {
		w := plainWorkspace(t)
		swapUnsupported(t, false)
		before := snapshot(t, w.dir)
		res, err := w.run()
		if !errors.Is(err, ErrUnsupportedFS) || res.Skipped != "unsupported_fs" {
			t.Fatalf("Run = %+v, %v; want ErrUnsupportedFS", res, err)
		}
		if calls := w.kc.Calls(); len(calls) != 0 {
			t.Errorf("Keychain called: %v", calls)
		}
		assertSnapshot(t, w.dir, before)
		assertWAL(t, w.path(Files[0]))
		if w.failures() != 0 {
			t.Error("counted")
		}
	})
	t.Run("at the swap", func(t *testing.T) {
		w := plainWorkspace(t)
		swapUnsupported(t, true)
		res, err := w.run()
		if !errors.Is(err, ErrUnsupportedFS) || res.Skipped != "unsupported_fs" {
			t.Fatalf("Run = %+v, %v; want ErrUnsupportedFS", res, err)
		}
		w.assertState(Files[0], dbfile.Plaintext)
		assertWAL(t, w.path(Files[0]))
		w.assertNoLeftovers()
		if w.calls("DeleteSEKey") != 1 || w.calls("DeleteWrapped") != 1 {
			t.Errorf("the minted key was not dropped: %v", w.kc.Calls())
		}
		if w.failures() != 0 {
			t.Error("counted")
		}
	})
}

func TestRun_LockedAtMintThenRetry(t *testing.T) {
	w := plainWorkspace(t)
	w.kc.FailNext("CreateSEKey", dbkey.ErrLocked)
	db0 := snapshot(t, w.dir)
	res, err := w.run()
	if !errors.Is(err, dbkey.ErrLocked) || res.Skipped != "" {
		t.Fatalf("Run = %+v, %v; want ErrLocked", res, err)
	}
	after := snapshot(t, w.dir)
	if _, ok := after[dbkey.PendingFile]; !ok {
		t.Error("no pending file left")
	}
	delete(after, dbkey.PendingFile)
	if len(after) != len(db0) {
		t.Errorf("files: %v, want %v plus the pending file", after, db0)
	}
	for name, sum := range db0 {
		if after[name] != sum {
			t.Errorf("%s changed", name)
		}
	}

	w.restart()
	w.mustRun()
	if n := w.seCreated(); n != 1 {
		t.Errorf("%d SE keys, want 1", n)
	}
	for _, name := range Files {
		w.assertState(name, dbfile.Encrypted)
	}
	w.assertNoLeftovers()
}

func TestRun_OrphanTempNeverTouched(t *testing.T) {
	w := plainWorkspace(t)
	if err := os.Rename(w.path(Files[1]), w.path(Files[1]+SuffixEncrypting)); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, w.dir)
	res, err := w.run()
	if !errors.Is(err, ErrOrphanTemp) || res.Error == "" || res.Encrypted {
		t.Fatalf("Run = %+v, %v; want ErrOrphanTemp", res, err)
	}
	assertSnapshot(t, w.dir, before)
	if _, err := CheckDir(w.dir, w.opts()); !errors.Is(err, ErrOrphanTemp) {
		t.Errorf("CheckDir: %v; want ErrOrphanTemp", err)
	}
}

func TestRun_FindCopiesErrorKeepsTheRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	w := plainWorkspace(t)
	locked := w.path("unreadable.bin")
	if err := os.WriteFile(locked, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := FindCopies(w.dir); err == nil {
		t.Fatal("FindCopies reads the 0000 file; the test needs it to fail")
	}
	res := w.mustRun()
	if !res.Encrypted || res.PlaintextCopies != nil {
		t.Errorf("result %+v", res)
	}
}

func TestRun_ListsPlaintextCopies(t *testing.T) {
	w := plainWorkspace(t)
	data, err := os.ReadFile(w.path(Files[1]))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.path("watchtower-backup.db"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	res := w.mustRun()
	if len(res.PlaintextCopies) != 1 || res.PlaintextCopies[0].Name != "watchtower-backup.db" {
		t.Errorf("copies %+v", res.PlaintextCopies)
	}
}

func TestRun_NotDueAndRestored(t *testing.T) {
	w := plainWorkspace(t)
	w.mustRun()
	res, err := w.run()
	if err != nil || res.Skipped != "not_due" || res.Encrypted {
		t.Fatalf("second Run = %+v, %v; want not_due", res, err)
	}

	r := plainWorkspace(t)
	writeMarker(t, r.dir, `{"state":"restored","version":"`+testVersion+`","stamp":"20261201T000000Z"}`)
	before := snapshot(t, r.dir)
	if res, err := r.run(); err != nil || res.Skipped != "restored" {
		t.Fatalf("Run under a restored marker = %+v, %v", res, err)
	}
	assertSnapshot(t, r.dir, before)
}

// TestRun_RestoringMarkerIsTheRestoresToFinish: under a "restoring" marker
// Run hands the files to the restore's resume and never retires, rolls back
// or encrypts on its own. With the key gone the resume finishes the restore
// (skipped "restored"); with a key that opens the file again it gives the
// restore up and the run retires the plaintext as §6.3 does.
func TestRun_RestoringMarkerIsTheRestoresToFinish(t *testing.T) {
	marker := `{"state":"restoring","version":"` + testVersion + `","stamp":"20261201T000000Z"}`
	t.Run("key gone", func(t *testing.T) {
		w := plainWorkspace(t)
		w.crashAt(stageSwapped, Files[0])
		writeMarker(t, w.dir, marker)
		w.kc.Wipe()
		w.restart()
		res, err := w.run()
		if err != nil || res.Skipped != "restored" || res.Encrypted {
			t.Fatalf("Run = %+v, %v; want skipped restored", res, err)
		}
		w.assertState(Files[0], dbfile.Plaintext)
		w.assertState(dbkey.SetAsideName(Files[0], "20261201T000000Z"), dbfile.Encrypted)
	})
	t.Run("key works", func(t *testing.T) {
		w := plainWorkspace(t)
		w.crashAt(stageSwapped, Files[0])
		writeMarker(t, w.dir, marker)
		w.restart()
		res, err := w.run()
		if err != nil || !slices.Contains(res.Files, Files[0]) {
			t.Fatalf("Run = %+v, %v; want watchtower.db retired", res, err)
		}
		assertNotExist(t, w.path(RestoreMarker))
		w.assertNoLeftovers()
		w.assertRowsIntact()
	})
	// A resume that cannot finish returns its error and changes nothing
	// but giving the encrypted file back the -wal a crash left set aside;
	// the plaintext at the temp stays as it was.
	const stamp = "20261201T000000Z"
	walAside := dbkey.SetAsideName(Files[0]+"-wal", stamp)
	for name, tc := range map[string]struct {
		setup func(w *ws)
		want  string
	}{
		"key unavailable": {
			setup: func(w *ws) { w.kc.Fail("GetWrapped", dbkey.ErrLocked) },
			want:  ErrKeyUnavailable.Error(),
		},
		"set-aside name taken": {
			setup: func(w *ws) {
				w.kc.Wipe()
				if err := os.WriteFile(w.path(dbkey.SetAsideName(Files[0], stamp)), []byte("taken"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: dbkey.SetAsideName(Files[0], stamp) + " already exists",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := plainWorkspace(t)
			w.crashAt(stageSwapped, Files[0])
			writeMarker(t, w.dir, marker)
			if err := os.WriteFile(w.path(walAside), []byte("encrypted wal"), 0o600); err != nil {
				t.Fatal(err)
			}
			w.restart()
			tc.setup(w)
			want := snapshot(t, w.dir)
			want[Files[0]+"-wal"] = want[walAside]
			delete(want, walAside)
			_, err := w.run()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run: %v; want %q", err, tc.want)
			}
			assertSnapshot(t, w.dir, want)
			w.assertState(Files[0]+SuffixEncrypting, dbfile.Plaintext)
			if m, err := ReadRestore(w.dir); err != nil || m == nil || m.State != RestoreRestoring {
				t.Errorf("marker %+v, %v; want restoring", m, err)
			}
		})
	}
}

func TestRun_NeverMintsBesideAnEncryptedFile(t *testing.T) {
	w := encryptedWatchtower(t, dbkeytest.NewFakeKeychain(testGroup))
	if err := os.Remove(w.path(dbkey.SidecarFile)); err != nil {
		t.Fatal(err)
	}
	w.restart()
	before := snapshot(t, w.dir)
	created := w.seCreated()
	opts := w.opts()
	opts.Force = true // past the counter read, which fails on its own
	_, err := Run(context.Background(), w.dir, opts)
	if !errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("Run: %v; want ErrKeyMissing", err)
	}
	if w.seCreated() != created {
		t.Error("minted a key beside an encrypted database")
	}
	assertSnapshot(t, w.dir, before)
}

// TestRun_SourceWALRestoredAfterAbort: every abort after the switch to
// DELETE sets WAL back on the plaintext source (R11) and removes the copy.
func TestRun_SourceWALRestoredAfterAbort(t *testing.T) {
	aborts := map[string]func(t *testing.T, w *ws) context.Context{
		"export error": func(t *testing.T, _ *ws) context.Context {
			setHook(t, func(at stage, _ string) error {
				if at == stageExported {
					return errors.New("export failed")
				}
				return nil
			})
			return context.Background()
		},
		"verification error": func(t *testing.T, w *ws) context.Context {
			corruptingHook(t, w)
			return context.Background()
		},
		"after verification": func(t *testing.T, _ *ws) context.Context {
			setHook(t, func(at stage, _ string) error {
				if at == stageVerified {
					return errors.New("late failure")
				}
				return nil
			})
			return context.Background()
		},
		"full disk": func(t *testing.T, _ *ws) context.Context {
			setHook(t, func(at stage, _ string) error {
				if at == stageExported {
					return sqlcipher.Error{Code: sqlcipher.ErrFull}
				}
				return nil
			})
			return context.Background()
		},
		"interrupt": func(t *testing.T, _ *ws) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			setHook(t, func(at stage, _ string) error {
				if at == stageDeleteMode {
					cancel()
				}
				return nil
			})
			return ctx
		},
		"unsupported at the swap": func(t *testing.T, _ *ws) context.Context {
			swapUnsupported(t, true)
			return context.Background()
		},
	}
	for name, setup := range aborts {
		t.Run(name, func(t *testing.T) {
			w := plainWorkspace(t)
			ctx := setup(t, w)
			if _, err := Run(ctx, w.dir, w.opts()); err == nil {
				t.Fatal("Run: nil error")
			}
			w.assertState(Files[0], dbfile.Plaintext)
			assertWAL(t, w.path(Files[0]))
			// The copy goes; a minted key stays pending, for the next run
			// to resume (spec §6.6).
			for _, p := range withCompanions(Files[0] + SuffixEncrypting) {
				assertNotExist(t, w.path(p))
			}
			w.restart()
			w.assertRowsIntact()
		})
	}
}

// TestRun_SwapErrorAfterTheExchangeKeepsBothFiles: the exchange happened
// and only the directory fsync failed. Unless the name still holds the
// source's inode, nothing is removed: the temp may be the only plaintext.
func TestRun_SwapErrorAfterTheExchangeKeepsBothFiles(t *testing.T) {
	cases := []struct {
		name                string
		exchanged, statFail bool
	}{
		{"another inode", true, false},
		{"stat fails", true, true},
		// Nothing was exchanged, but the stat cannot prove it: both files
		// stay all the same, and the next run cleans the copy.
		{"no exchange, stat fails", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := plainWorkspace(t)
			prevSwap, prevStat := swapFiles, statFile
			t.Cleanup(func() { swapFiles, statFile = prevSwap, prevStat })
			swapFiles = func(a, b string) error {
				if filepath.Base(a) == probeNames[0] {
					return prevSwap(a, b)
				}
				if tc.exchanged {
					if err := prevSwap(a, b); err != nil {
						t.Fatalf("the real exchange: %v", err)
					}
					return errors.New("fsutil: sync directory: input/output error")
				}
				return errors.New("fsutil: swap: input/output error")
			}
			if tc.statFail {
				statFile = func(p string) (os.FileInfo, error) {
					if filepath.Base(p) == Files[0] {
						return nil, errors.New("stat: input/output error")
					}
					return prevStat(p)
				}
			}
			res, err := w.run()
			if err == nil || res.Skipped != "" || res.Failures != 1 {
				t.Fatalf("Run = %+v, %v; want a counted failure", res, err)
			}
			main, temp := dbfile.Encrypted, dbfile.Plaintext
			if !tc.exchanged {
				main, temp = dbfile.Plaintext, dbfile.Encrypted
			}
			w.assertState(Files[0], main)
			if s, err := dbfile.Classify(w.path(Files[0] + SuffixEncrypting)); err != nil || s != temp {
				t.Fatalf("the temp is %v, %v; want %v", s, err, temp)
			}
			swapFiles, statFile = prevSwap, prevStat
			w.restart()
			w.mustRun()
			for _, f := range Files {
				w.assertState(f, dbfile.Encrypted)
			}
			w.assertNoLeftovers()
			w.assertRowsIntact()
		})
	}
}

// TestRun_InterruptWhileTakingTheSource: a SIGTERM before the export (while
// the source is checkpointed, switched and locked) is an interrupt too.
func TestRun_InterruptWhileTakingTheSource(t *testing.T) {
	w := plainWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setHook(t, func(at stage, _ string) error {
		if at == stageDeleteMode {
			cancel()
		}
		return nil
	})
	res, err := Run(ctx, w.dir, w.opts())
	if !errors.Is(err, ErrInterrupted) || res.Skipped != "interrupted" || res.Error != "" {
		t.Fatalf("Run = %+v, %v; want ErrInterrupted", res, err)
	}
	w.assertState(Files[0], dbfile.Plaintext)
	assertWAL(t, w.path(Files[0]))
	if w.failures() != 0 {
		t.Error("counted")
	}
}

// TestRun_BackToWALBeforeTheLockIsInUse: another process switches the file
// back to WAL between the switch to DELETE and the exclusive lock; the run
// must not export under a WAL it does not hold alone.
func TestRun_BackToWALBeforeTheLockIsInUse(t *testing.T) {
	w := plainWorkspace(t)
	setHook(t, func(at stage, name string) error {
		if at != stageDeleteMode || name != Files[0] {
			return nil
		}
		other := openPrivate(w.path(name), "mode=rw", nil)
		defer other.Close()
		var mode string
		if err := other.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("the other connection: %q, %v", mode, err)
		}
		return nil
	})
	res, err := w.run()
	if !errors.Is(err, ErrInUse) || res.Skipped != "in_use" {
		t.Fatalf("Run = %+v, %v; want ErrInUse", res, err)
	}
	w.assertState(Files[0], dbfile.Plaintext)
	assertWAL(t, w.path(Files[0]))
	assertNotExist(t, w.path(Files[0]+SuffixEncrypting))
	if w.failures() != 0 {
		t.Error("counted")
	}
	hook = nil
	w.restart()
	w.assertRowsIntact()
}
