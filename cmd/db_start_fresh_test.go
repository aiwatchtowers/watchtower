package cmd

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbkey"
	"watchtower/internal/sqlcipher"
)

// startFreshStamp is the set-aside stamp startFreshNow gives in these tests.
const startFreshStamp = "20261212T100000Z"

// startFreshSeams pins the stamp and says whether the daemon runs.
func startFreshSeams(t *testing.T, daemonRunning bool) {
	t.Helper()
	prevNow, prevRunning := startFreshNow, daemonRunningForStartFresh
	t.Cleanup(func() { startFreshNow, daemonRunningForStartFresh = prevNow, prevRunning })
	startFreshNow = func() time.Time { return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) }
	daemonRunningForStartFresh = func(*config.Config) bool { return daemonRunning }
}

// runStartFresh runs `db start-fresh [--json]` through Execute.
func runStartFresh(t *testing.T, jsonOut bool) (code int, stdout, stderr string) {
	t.Helper()
	args := []string{"db", "start-fresh"}
	if jsonOut {
		args = append(args, "--json")
	}
	return execKeyCLI(t, []*cobra.Command{dbStartFreshCmd}, "", args...)
}

// lastStartFreshLine decodes stdout's last line.
func lastStartFreshLine(t *testing.T, stdout string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &m), "stdout %q", stdout)
	return m
}

// dirContents maps each file name in dir to its content's sha256.
func dirContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	out := map[string]string{}
	for _, e := range entries {
		if e.IsDir() {
			out[e.Name()] = "dir"
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		out[e.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

// TestStartFresh_SetAsideKeepsItsWAL: a row only in watchtower.db's WAL is
// still there when the set-aside main file is opened with the old key, since
// its WAL is set aside as <main>.unreadable-<stamp>-wal (SQLite's pairing).
func TestStartFresh_SetAsideKeepsItsWAL(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := newFakeKeychain()
	store := dbkey.NewStore(kc)
	w.writeEncrypted(t, store, "watchtower.db")
	key, err := store.Existing(w.dir)
	require.NoError(t, err)

	// A commit that stays in the WAL: no checkpoint on commit or close.
	keyFn := func() ([]byte, error) { return bytes.Clone(key), nil }
	writer := sql.OpenDB(&sqlcipher.Connector{Path: "file:" + w.dbPath, Params: "mode=rw", Key: keyFn, NoCheckpointOnClose: true})
	_, err = writer.Exec(`CREATE TABLE wal_only (v TEXT); INSERT INTO wal_only VALUES ('kept')`)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.FileExists(t, w.dbPath+"-wal")

	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	startFreshSeams(t, false)
	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)

	setAside := filepath.Join(w.dir, "watchtower.db.unreadable-"+startFreshStamp)
	require.FileExists(t, setAside+"-wal")
	reader := sql.OpenDB(&sqlcipher.Connector{Path: "file:" + setAside, Params: "mode=rw", Key: keyFn})
	defer func() { _ = reader.Close() }()
	var v string
	require.NoError(t, reader.QueryRow(`SELECT v FROM wal_only`).Scan(&v))
	assert.Equal(t, "kept", v)
}

// keyMissingWorkspace is a mac workspace whose key is gone from the
// Keychain (a new Mac), with a store on that Keychain installed.
func keyMissingWorkspace(t *testing.T) keyWorkspace {
	t.Helper()
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	return w
}

// TestStartFresh_SetsAsideOnKeyMissing: with the key missing, a key that
// does not open the file, or a damaged file, every database file and key file present is
// renamed to <name>.unreadable-<stamp>; the result line names them, no
// paths.
func TestStartFresh_SetsAsideOnKeyMissing(t *testing.T) {
	t.Run("key missing", func(t *testing.T) {
		w := newKeyWorkspace(t)
		kc := newFakeKeychain()
		w.writeEncrypted(t, dbkey.NewStore(kc), "watchtower.db", "agentlog.db")
		for _, name := range []string{"watchtower.db-wal", "watchtower.db-shm", "agentlog.db-wal"} {
			require.NoError(t, os.WriteFile(filepath.Join(w.dir, name), []byte(name), 0o600))
		}
		kc.Wipe()
		withTestKeyStore(t, dbkey.NewStore(kc))
		startFreshSeams(t, false)

		code, stdout, _ := runStartFresh(t, true)
		require.Equal(t, 0, code, stdout)
		line := lastStartFreshLine(t, stdout)
		assert.Equal(t, true, line["ok"])
		var names []string
		for _, n := range line["set_aside"].([]any) {
			names = append(names, n.(string))
		}
		assert.Equal(t, []string{
			"agentlog.db.unreadable-" + startFreshStamp, "agentlog.db.unreadable-" + startFreshStamp + "-wal",
			"dbkey.json.unreadable-" + startFreshStamp, "watchtower.db.unreadable-" + startFreshStamp + "-wal",
			"watchtower.db.unreadable-" + startFreshStamp + "-shm", "watchtower.db.unreadable-" + startFreshStamp,
		}, names, "watchtower.db last")
		assert.NotContains(t, stdout, w.dir, "names only, no paths")
		for _, gone := range []string{"watchtower.db", "agentlog.db", dbkey.SidecarFile} {
			assert.NoFileExists(t, filepath.Join(w.dir, gone))
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		w := newKeyWorkspace(t)
		kc := w.macWorkspace(t)
		// Another database's encrypted file in its place.
		otherDir := t.TempDir()
		writeEncryptedIn(t, otherDir, devKeyStore(), "watchtower.db")
		data, err := os.ReadFile(filepath.Join(otherDir, "watchtower.db"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(w.dbPath, data, 0o600))
		withTestKeyStore(t, dbkey.NewStore(kc))
		startFreshSeams(t, false)

		code, stdout, stderr := runStartFresh(t, false)
		require.Equal(t, 0, code, stderr)
		assert.Contains(t, stdout, "watchtower.db.unreadable-"+startFreshStamp)
		assert.FileExists(t, filepath.Join(w.dir, "watchtower.db.unreadable-"+startFreshStamp))
		assert.NoFileExists(t, w.dbPath)
	})
	t.Run("damaged", func(t *testing.T) {
		// The workspace's own key, over a file cut short of one page (spec
		// §8.1, O15): the key screen offers Start fresh for it.
		w := newKeyWorkspace(t)
		kc := w.macWorkspace(t)
		for _, name := range []string{"watchtower.db-wal", "watchtower.db-shm"} {
			require.NoError(t, os.RemoveAll(filepath.Join(w.dir, name)))
		}
		require.NoError(t, os.Truncate(w.dbPath, 2000))
		withTestKeyStore(t, dbkey.NewStore(kc))
		startFreshSeams(t, false)

		code, stdout, stderr := runStartFresh(t, false)
		require.Equal(t, 0, code, stderr)
		assert.Contains(t, stdout, "watchtower.db.unreadable-"+startFreshStamp)
		assert.FileExists(t, filepath.Join(w.dir, "watchtower.db.unreadable-"+startFreshStamp))
		assert.NoFileExists(t, w.dbPath)
	})
}

// startFreshRefusal is a workspace start-fresh must refuse, with its code
// and sentence.
type startFreshRefusal struct {
	name, code, msg string
	daemon          bool
	setup           func(t *testing.T) keyWorkspace
}

func startFreshRefusals() []startFreshRefusal {
	return []startFreshRefusal{
		{name: "healthy", code: "not_needed", msg: startFreshNotNeeded, setup: func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			kc := w.macWorkspace(t)
			withTestKeyStore(t, dbkey.NewStore(kc))
			return w
		}},
		{name: "plaintext", code: "not_needed", msg: startFreshNotNeeded, setup: func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			w.writePlaintext(t)
			withTestKeyStore(t, dbkey.NewStore(newFakeKeychain()))
			return w
		}},
		{name: "absent", code: "not_needed", msg: startFreshNotNeeded, setup: func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			withTestKeyStore(t, dbkey.NewStore(newFakeKeychain()))
			return w
		}},
		{name: "locked", code: "locked", msg: keySentenceLocked, setup: func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			kc := w.macWorkspace(t)
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
			return w
		}},
		{name: "wrong build", code: "no_entitlement", msg: keySentenceNoEntitlement, setup: func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			w.macWorkspace(t)
			withTestKeyStore(t, devKeyStore())
			return w
		}},
		{name: "keychain error", code: "keychain", msg: "Watchtower couldn't read its database key. (OSStatus -26276)",
			setup: func(t *testing.T) keyWorkspace {
				w := newKeyWorkspace(t)
				kc := w.macWorkspace(t)
				kc.Fail("GetWrapped", &dbkey.OSStatusError{Op: "get", Status: -26276})
				withTestKeyStore(t, dbkey.NewStore(kc))
				return w
			}},
		{name: "no key source", code: "no_key_source", msg: keySentenceNoKeySource, setup: func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			w.macWorkspace(t)
			withTestKeyStore(t, nil)
			return w
		}},
		{name: "key file exposed", code: "key_file_exposed", msg: keySentenceKeyFileExposed, setup: func(t *testing.T) keyWorkspace {
			w := keyFileWorkspace(t, true)
			w.chmodKeyFile(t, 0o644)
			return w
		}},
		{name: "daemon running", code: "daemon_running", msg: startFreshDaemonRunning, daemon: true, setup: keyMissingWorkspace},
		{name: "under an agent", code: "refused_under_agent",
			msg: "refusing to start fresh under an AI agent (CLAUDECODE is set): the owner decides in Watchtower Desktop (or runs this from a plain Terminal)",
			setup: func(t *testing.T) keyWorkspace {
				w := keyMissingWorkspace(t)
				t.Setenv("CLAUDECODE", "1")
				return w
			}},
	}
}

// checkStartFreshRefused runs r and checks exit 1, its --json line (or its
// stderr sentence) and that the workspace folder is untouched.
func checkStartFreshRefused(t *testing.T, r startFreshRefusal, jsonOut bool) {
	t.Helper()
	w := r.setup(t)
	startFreshSeams(t, r.daemon)
	before := dirContents(t, w.dir)
	code, stdout, stderr := runStartFresh(t, jsonOut)
	assert.Equal(t, 1, code)
	assert.Equal(t, r.msg+"\n", stderr)
	if jsonOut {
		line := lastStartFreshLine(t, stdout)
		assert.Equal(t, map[string]any{"ok": false, "error": r.code, "message": r.msg}, line)
	} else {
		assert.Empty(t, stdout)
	}
	assert.Equal(t, before, dirContents(t, w.dir), "nothing set aside")
}

// TestStartFresh_RefusesHealthyLockedOrWrongBuild: a database that opens
// (or is plaintext, or absent), a locked key and a build without the
// entitlement are never set aside.
func TestStartFresh_RefusesHealthyLockedOrWrongBuild(t *testing.T) {
	for _, r := range startFreshRefusals() {
		switch r.code {
		case "not_needed", "locked", "no_entitlement":
			t.Run(r.name, func(t *testing.T) { checkStartFreshRefused(t, r, false) })
		}
	}
}

// TestStartFresh_RefusesNoKeySource: an encrypted workspace met with no key
// source installed is never set aside (not a missing key).
func TestStartFresh_RefusesNoKeySource(t *testing.T) {
	for _, r := range startFreshRefusals() {
		if r.code == "no_key_source" {
			checkStartFreshRefused(t, r, false)
		}
	}
}

// TestStartFresh_RefusedUnderAgent: every agent marker refuses it, before
// anything is read.
func TestStartFresh_RefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			w := keyMissingWorkspace(t)
			startFreshSeams(t, false)
			t.Setenv(marker, "1")
			before := dirContents(t, w.dir)
			code, stdout, _ := runStartFresh(t, true)
			assert.Equal(t, 1, code)
			line := lastStartFreshLine(t, stdout)
			assert.Equal(t, "refused_under_agent", line["error"])
			assert.Contains(t, line["message"], "under an AI agent ("+marker+" is set)")
			assert.Equal(t, before, dirContents(t, w.dir))
		})
	}
}

// TestStartFresh_RefusedWhileDaemonRuns: a live daemon pid refuses it.
func TestStartFresh_RefusedWhileDaemonRuns(t *testing.T) {
	for _, r := range startFreshRefusals() {
		if r.code == "daemon_running" {
			checkStartFreshRefused(t, r, true)
		}
	}
}

// TestStartFresh_JSONErrorLine: every refusal's --json line decodes with
// ok:false, its code and its sentence.
func TestStartFresh_JSONErrorLine(t *testing.T) {
	codes := map[string]bool{}
	for _, r := range startFreshRefusals() {
		codes[r.code] = true
		t.Run(r.name, func(t *testing.T) { checkStartFreshRefused(t, r, true) })
	}
	got := make([]string, 0, len(codes))
	for c := range codes {
		got = append(got, c)
	}
	sort.Strings(got)
	assert.Equal(t, []string{"daemon_running", "key_file_exposed", "keychain", "locked", "no_entitlement", "no_key_source",
		"not_needed", "refused_under_agent"}, got)
}

// TestStartFresh_NeverDeletes: every byte in the folder before is still
// there after, each moved file under its new name; other files stay.
func TestStartFresh_NeverDeletes(t *testing.T) {
	w := keyMissingWorkspace(t)
	startFreshSeams(t, false)
	for name, body := range map[string]string{
		"watchtower.db-wal": "wal", "watchtower.db-shm": "shm", dbkey.RecoveryFile: "recovery",
		"watchtower.log": "log", "daemon.log": "", "dbkey.json.stale-20261101T000000Z": `{"key_id":"x"}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(w.dir, name), []byte(body), 0o600))
	}
	before := dirContents(t, w.dir)
	code, _, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, stderr)
	after := dirContents(t, w.dir)
	require.Len(t, after, len(before), "no file removed or added")
	for name, sum := range before {
		if moved, ok := after[dbkey.SetAsideName(name, startFreshStamp)]; ok {
			assert.Equal(t, sum, moved, "%s moved intact", name)
			assert.NotContains(t, after, name)
			continue
		}
		assert.Equal(t, sum, after[name], "%s untouched", name)
	}
	for _, kept := range []string{"watchtower.log", "daemon.log", "dbkey.json.stale-20261101T000000Z"} {
		assert.Contains(t, after, kept)
	}
}

// TestStartFresh_RefusesToOverwriteASetAsideName: a name already taken by
// an earlier set-aside stops the run; nothing is overwritten.
func TestStartFresh_RefusesToOverwriteASetAsideName(t *testing.T) {
	w := keyMissingWorkspace(t)
	startFreshSeams(t, false)
	taken := filepath.Join(w.dir, "watchtower.db.unreadable-"+startFreshStamp)
	require.NoError(t, os.WriteFile(taken, []byte("earlier"), 0o600))
	code, stdout, _ := runStartFresh(t, true)
	assert.Equal(t, 1, code)
	assert.Equal(t, "failed", lastStartFreshLine(t, stdout)["error"])
	data, err := os.ReadFile(taken)
	require.NoError(t, err)
	assert.Equal(t, "earlier", string(data))
	assert.FileExists(t, w.dbPath)
}

// TestStartFresh_SetsAsideRecoveryFile: the recovery file goes with the
// database it opens.
func TestStartFresh_SetsAsideRecoveryFile(t *testing.T) {
	w := keyMissingWorkspace(t)
	startFreshSeams(t, false)
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbkey.RecoveryFile), []byte("sealed"), 0o600))
	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, `"dbkey.recovery.unreadable-`+startFreshStamp+`"`)
	data, err := os.ReadFile(filepath.Join(w.dir, dbkey.RecoveryFile+".unreadable-"+startFreshStamp))
	require.NoError(t, err)
	assert.Equal(t, "sealed", string(data))
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.RecoveryFile))
}

// TestStartFresh_SetsAsideDevKeyFile: a dev workspace whose dbkey.dev does
// not open the file (wrong key) sets the dev key file aside with it.
func TestStartFresh_SetsAsideDevKeyFile(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	other := make([]byte, dbkey.KeyLen)
	_, err := rand.Read(other)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbkey.DevKeyFile), other, 0o600))
	withTestKeyStore(t, devKeyStore())
	startFreshSeams(t, false)

	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, `"dbkey.dev.unreadable-`+startFreshStamp+`"`)
	data, err := os.ReadFile(filepath.Join(w.dir, dbkey.DevKeyFile+".unreadable-"+startFreshStamp))
	require.NoError(t, err)
	assert.Equal(t, other, data)
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.DevKeyFile))
}

// TestStartFresh_HoldsTheKeyLockAcrossRenames: a creating open's ForNew in
// the same workspace waits until every file is set aside, then mints a new
// key whose sidecar stays (never renamed away mid-way).
func TestStartFresh_HoldsTheKeyLockAcrossRenames(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	startFreshSeams(t, false)

	minted := make(chan error, 1)
	returnedEarly := false
	prev := startFreshLockedHook
	t.Cleanup(func() { startFreshLockedHook = prev })
	startFreshLockedHook = func() {
		go func() {
			key, err := dbkey.NewStore(kc).ForNew(w.dir)
			clear(key)
			minted <- err
		}()
		select {
		case <-minted:
			returnedEarly = true
		case <-time.After(300 * time.Millisecond):
		}
	}

	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, stderr)
	require.False(t, returnedEarly, "ForNew ran while start-fresh held the lock")
	select {
	case err := <-minted:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("ForNew never got the lock")
	}
	assert.Contains(t, stdout, `"dbkey.json.unreadable-`+startFreshStamp+`"`)
	sc, err := dbkey.ReadSidecar(w.dir)
	require.NoError(t, err, "the new key's sidecar is in place")
	assert.Equal(t, dbkey.KindMac, sc.Kind)
}

// fullStartFreshWorkspace is a key-missing workspace holding every file
// Start fresh sets aside.
func fullStartFreshWorkspace(t *testing.T) keyWorkspace {
	t.Helper()
	w := newKeyWorkspace(t)
	kc := newFakeKeychain()
	w.writeEncrypted(t, dbkey.NewStore(kc), "watchtower.db", "agentlog.db")
	for _, name := range []string{
		"watchtower.db-wal", "watchtower.db-shm", "agentlog.db-wal", "agentlog.db-shm",
		dbkey.PendingFile, dbkey.RecoveryFile, dbkey.DevKeyFile,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(w.dir, name), []byte(name), 0o600))
	}
	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	return w
}

// stubStartFreshRename swaps the rename seam for fn.
func stubStartFreshRename(t *testing.T, fn func(from, to string) error) {
	t.Helper()
	prev := startFreshRename
	t.Cleanup(func() { startFreshRename = prev })
	startFreshRename = fn
}

// TestStartFresh_SetsAsideWatchtowerDBLast: every other file is renamed
// before watchtower.db, so the workspace reads as needing Start fresh until
// the very last rename.
func TestStartFresh_SetsAsideWatchtowerDBLast(t *testing.T) {
	fullStartFreshWorkspace(t)
	startFreshSeams(t, false)
	var order []string
	stubStartFreshRename(t, func(from, to string) error {
		order = append(order, filepath.Base(from))
		return os.Rename(from, to)
	})

	code, _, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, stderr)
	require.Len(t, order, len(startFreshFiles), "every file present was renamed")
	assert.Equal(t, "watchtower.db", order[len(order)-1])
}

// TestStartFresh_ResumesAfterAPartWayFailure: a rename failing part-way
// leaves watchtower.db in place and reports failed; a second run is not
// refused as not_needed and sets aside the rest.
func TestStartFresh_ResumesAfterAPartWayFailure(t *testing.T) {
	w := fullStartFreshWorkspace(t)
	startFreshSeams(t, false)
	stubStartFreshRename(t, func(from, to string) error {
		if filepath.Base(from) == dbkey.RecoveryFile {
			return errors.New("no space left on device")
		}
		return os.Rename(from, to)
	})

	code, stdout, _ := runStartFresh(t, true)
	require.Equal(t, 1, code, stdout)
	line := lastStartFreshLine(t, stdout)
	assert.Equal(t, "failed", line["error"])
	assert.Contains(t, line["message"], "dbkey.json.unreadable-"+startFreshStamp, "names what was set aside")
	assert.FileExists(t, w.dbPath, "watchtower.db stays until the last rename")
	assert.FileExists(t, filepath.Join(w.dir, dbkey.RecoveryFile))
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.SidecarFile))

	// The re-run comes later: it reuses the first run's stamp, so every file
	// lands under one stamp.
	advanceStartFreshClock(t)
	stubStartFreshRename(t, os.Rename)
	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	assert.Equal(t, true, lastStartFreshLine(t, stdout)["ok"])
	for _, name := range startFreshFiles {
		assert.NoFileExists(t, filepath.Join(w.dir, name))
		assert.FileExists(t, filepath.Join(w.dir, dbkey.SetAsideName(name, startFreshStamp)))
	}
}

// advanceStartFreshClock moves startFreshNow an hour past startFreshStamp.
func advanceStartFreshClock(t *testing.T) {
	t.Helper()
	startFreshNow = func() time.Time { return time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC) }
}

// TestStartFresh_ResumeKeepsTheWALWithItsDatabase: a run stopped after
// watchtower.db's -wal was set aside and before watchtower.db itself is
// finished later under the same stamp, so the set-aside main file opens with
// its WAL and a row that lives only there.
func TestStartFresh_ResumeKeepsTheWALWithItsDatabase(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := newFakeKeychain()
	store := dbkey.NewStore(kc)
	w.writeEncrypted(t, store, "watchtower.db")
	key, err := store.Existing(w.dir)
	require.NoError(t, err)
	keyFn := func() ([]byte, error) { return bytes.Clone(key), nil }
	writer := sql.OpenDB(&sqlcipher.Connector{Path: "file:" + w.dbPath, Params: "mode=rw", Key: keyFn, NoCheckpointOnClose: true})
	_, err = writer.Exec(`CREATE TABLE wal_only (v TEXT); INSERT INTO wal_only VALUES ('kept')`)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.FileExists(t, w.dbPath+"-wal")

	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	startFreshSeams(t, false)
	stubStartFreshRename(t, func(from, to string) error {
		if filepath.Base(from) == "watchtower.db" {
			return errors.New("interrupted")
		}
		return os.Rename(from, to)
	})
	code, stdout, _ := runStartFresh(t, true)
	require.Equal(t, 1, code, stdout)
	require.FileExists(t, filepath.Join(w.dir, "watchtower.db.unreadable-"+startFreshStamp+"-wal"))

	advanceStartFreshClock(t)
	stubStartFreshRename(t, os.Rename)
	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)

	setAside := filepath.Join(w.dir, "watchtower.db.unreadable-"+startFreshStamp)
	require.FileExists(t, setAside)
	require.FileExists(t, setAside+"-wal")
	matches, err := filepath.Glob(filepath.Join(w.dir, "watchtower.db.unreadable-*"))
	require.NoError(t, err)
	for _, m := range matches {
		assert.Contains(t, filepath.Base(m), startFreshStamp, "one stamp for the database and its companions")
	}
	reader := sql.OpenDB(&sqlcipher.Connector{Path: "file:" + setAside, Params: "mode=rw", Key: keyFn})
	defer func() { _ = reader.Close() }()
	var v string
	require.NoError(t, reader.QueryRow(`SELECT v FROM wal_only`).Scan(&v))
	assert.Equal(t, "kept", v)
}

// TestStartFresh_StampSkipsAFinishedOrCollidingSetAside: an earlier
// finished set-aside (its watchtower.db.unreadable-S present), or one whose
// names a file still in place would meet, is not resumed: the run takes a
// new stamp and overwrites nothing.
func TestStartFresh_StampSkipsAFinishedOrCollidingSetAside(t *testing.T) {
	const finished, colliding = "20261101T000000Z", "20261102T000000Z"
	w := fullStartFreshWorkspace(t)
	startFreshSeams(t, false)
	for _, name := range []string{
		"watchtower.db.unreadable-" + finished, "watchtower.db.unreadable-" + finished + "-wal",
		"agentlog.db.unreadable-" + colliding, // agentlog.db is still in place
	} {
		require.NoError(t, os.WriteFile(filepath.Join(w.dir, name), []byte("earlier"), 0o600))
	}
	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	for _, name := range startFreshFiles {
		assert.FileExists(t, filepath.Join(w.dir, dbkey.SetAsideName(name, startFreshStamp)))
	}
}

// TestStartFresh_SetsAsidePendingSidecar: a pending sidecar whose key still
// loads goes with the database, so the next creating open mints a clean key
// instead of promoting the old pending one.
func TestStartFresh_SetsAsidePendingSidecar(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	startFreshSeams(t, false)
	// A pending key with live Keychain items, as a creation that crashed
	// before its commit leaves it.
	otherDir := t.TempDir()
	p, err := dbkey.NewStore(kc).Mint(otherDir)
	require.NoError(t, err)
	pendingID := p.Sidecar().KeyID
	pending, err := os.ReadFile(filepath.Join(otherDir, dbkey.PendingFile))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbkey.PendingFile), pending, 0o600))

	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, `"dbkey.json.pending.unreadable-`+startFreshStamp+`"`)
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.PendingFile))
	setAside, err := os.ReadFile(filepath.Join(w.dir, dbkey.PendingFile+".unreadable-"+startFreshStamp))
	require.NoError(t, err)
	assert.Equal(t, pending, setAside)

	key, err := dbkey.NewStore(kc).ForNew(w.dir)
	require.NoError(t, err)
	clear(key)
	sc, err := dbkey.ReadSidecar(w.dir)
	require.NoError(t, err)
	assert.NotEqual(t, pendingID, sc.KeyID, "a clean key, not the old pending one")
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.PendingFile))
}

// startFreshAnswersDir holds one golden line per `db start-fresh --json`
// outcome, which the Desktop decodes (StartFreshAnswerDecodingTests).
// Rewritten with -update.
var startFreshAnswersDir = filepath.Join("testdata", "start_fresh_answers")

// stubStartFreshLock swaps the key-lock seam for fn.
func stubStartFreshLock(t *testing.T, fn func(s *dbkey.Store, dir string) (func(), error)) {
	t.Helper()
	prev := startFreshLock
	t.Cleanup(func() { startFreshLock = prev })
	startFreshLock = fn
}

// TestStartFresh_Goldens: each outcome's --json line equals its golden in
// testdata/start_fresh_answers. A new outcome adds a row here and its file
// (-update).
func TestStartFresh_Goldens(t *testing.T) {
	refusal := func(code string) func(t *testing.T) (keyWorkspace, bool) {
		return func(t *testing.T) (keyWorkspace, bool) {
			for _, r := range startFreshRefusals() {
				if r.code == code {
					return r.setup(t), r.daemon
				}
			}
			t.Fatalf("no refusal with code %s", code)
			return keyWorkspace{}, false
		}
	}
	answers := []struct {
		name     string
		wantCode int
		setup    func(t *testing.T) (keyWorkspace, bool)
	}{
		{"set_aside", 0, func(t *testing.T) (keyWorkspace, bool) { return fullStartFreshWorkspace(t), false }},
		{"refused_under_agent", 1, refusal("refused_under_agent")},
		{"daemon_running", 1, refusal("daemon_running")},
		{"not_needed", 1, refusal("not_needed")},
		{"locked", 1, refusal("locked")},
		{"no_entitlement", 1, refusal("no_entitlement")},
		{"keychain", 1, refusal("keychain")},
		{"sidecar_corrupt", 1, func(t *testing.T) (keyWorkspace, bool) {
			w := newKeyWorkspace(t)
			kc := w.macWorkspace(t)
			require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbkey.SidecarFile), []byte("{not json"), 0o600))
			withTestKeyStore(t, dbkey.NewStore(kc))
			return w, false
		}},
		{"create_busy", 1, func(t *testing.T) (keyWorkspace, bool) {
			stubStartFreshLock(t, func(*dbkey.Store, string) (func(), error) {
				return nil, fmt.Errorf("%w: %s held for 10s", dbkey.ErrCreateBusy, dbkey.LockFile)
			})
			return keyMissingWorkspace(t), false
		}},
		{"key_file_exposed", 1, refusal("key_file_exposed")},
		{"no_key_source", 1, refusal("no_key_source")},
		{"failed", 1, func(t *testing.T) (keyWorkspace, bool) {
			stubStartFreshRename(t, func(string, string) error { return errors.New("no space left on device") })
			return keyMissingWorkspace(t), false
		}},
		{"encryption_unfinished", 1, func(t *testing.T) (keyWorkspace, bool) { return swappedKeyMissingWorkspace(t), false }},
	}
	for _, a := range answers {
		t.Run(a.name, func(t *testing.T) {
			_, daemonRunning := a.setup(t)
			startFreshSeams(t, daemonRunning)
			code, stdout, stderr := runStartFresh(t, true)
			require.Equal(t, a.wantCode, code, "stdout %q stderr %q", stdout, stderr)
			got := lastLineOf(stdout)
			path := filepath.Join(startFreshAnswersDir, a.name+".json")
			if *updateSessionReportGolden {
				require.NoError(t, os.MkdirAll(startFreshAnswersDir, 0o755))
				require.NoError(t, os.WriteFile(path, []byte(got+"\n"), 0o644))
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err, "golden %s (rewrite with -update)", path)
			assert.Equal(t, strings.TrimSpace(string(data)), got)
		})
	}
}

// swappedKeyMissingWorkspace is the swapped state of an unfinished
// encryption (spec §6.3): an encrypted watchtower.db beside its plaintext
// original at watchtower.db.encrypting, the key gone from the Keychain.
func swappedKeyMissingWorkspace(t *testing.T) keyWorkspace {
	t.Helper()
	w := keyMissingWorkspace(t)
	plainDir := t.TempDir()
	plain := keyWorkspace{dir: plainDir, dbPath: filepath.Join(plainDir, "watchtower.db")}
	withoutKeySourceDo(t, func() { plain.writePlaintext(t) })
	data, err := os.ReadFile(plain.dbPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.dbPath+dbencrypt.SuffixEncrypting, data, 0o600))
	return w
}

// withoutKeySourceDo runs fn with no key source installed, so the files it
// creates stay plaintext.
func withoutKeySourceDo(t *testing.T, fn func()) {
	t.Helper()
	prev := db.SetKeySource(nil)
	defer db.SetKeySource(prev)
	fn()
}

// TestStartFresh_RefusesSwappedState: an unfinished encryption (an encrypted
// watchtower.db beside its plaintext original), key missing, is never key
// loss: start-fresh answers encryption_unfinished, names the restore, and
// renames nothing. The check runs again under the key lock.
func TestStartFresh_RefusesSwappedState(t *testing.T) {
	t.Run("before the lock", func(t *testing.T) {
		w := swappedKeyMissingWorkspace(t)
		startFreshSeams(t, false)
		before := dirContents(t, w.dir)

		code, stdout, stderr := runStartFresh(t, true)
		assert.Equal(t, 1, code)
		line := lastStartFreshLine(t, stdout)
		assert.Equal(t, "encryption_unfinished", line["error"])
		assert.Equal(t, startFreshEncryptionUnfinished, line["message"])
		assert.Contains(t, line["message"], "watchtower db encrypt --restore-plaintext")
		assert.Contains(t, stderr, "watchtower db encrypt --restore-plaintext")
		assert.Equal(t, before, dirContents(t, w.dir), "nothing renamed")
	})
	t.Run("under the lock", func(t *testing.T) {
		w := keyMissingWorkspace(t)
		startFreshSeams(t, false)
		plainDir := t.TempDir()
		plain := keyWorkspace{dir: plainDir, dbPath: filepath.Join(plainDir, "watchtower.db")}
		withoutKeySourceDo(t, func() { plain.writePlaintext(t) })
		data, err := os.ReadFile(plain.dbPath)
		require.NoError(t, err)
		// The swap lands between the first check and the lock.
		stubStartFreshLock(t, func(s *dbkey.Store, dir string) (func(), error) {
			require.NoError(t, os.WriteFile(w.dbPath+dbencrypt.SuffixEncrypting, data, 0o600))
			return s.Lock(dir)
		})

		code, stdout, _ := runStartFresh(t, true)
		assert.Equal(t, 1, code)
		assert.Equal(t, "encryption_unfinished", lastStartFreshLine(t, stdout)["error"])
		assert.FileExists(t, w.dbPath, "nothing renamed")
		assert.FileExists(t, filepath.Join(w.dir, dbkey.SidecarFile))
	})
}

// TestStartFresh_InspectErrorRenamesNothing: a state the encryption step's
// Inspect cannot read (a torn restore marker, a plaintext temp beside no
// database) answers failed and renames nothing: a guess could set aside
// the only good copy.
func TestStartFresh_InspectErrorRenamesNothing(t *testing.T) {
	cases := map[string]func(t *testing.T, w keyWorkspace){
		"torn restore marker": func(t *testing.T, w keyWorkspace) {
			require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbencrypt.RestoreMarker), []byte(`{"state":"rest`), 0o600))
		},
		"orphan temp": func(t *testing.T, w keyWorkspace) {
			plainDir := t.TempDir()
			plain := keyWorkspace{dir: plainDir, dbPath: filepath.Join(plainDir, "agentlog.db")}
			withoutKeySourceDo(t, func() { plain.writePlaintext(t) })
			data, err := os.ReadFile(plain.dbPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(w.dir, "agentlog.db"+dbencrypt.SuffixEncrypting), data, 0o600))
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w := keyMissingWorkspace(t)
			setup(t, w)
			startFreshSeams(t, false)
			before := dirContents(t, w.dir)

			code, stdout, _ := runStartFresh(t, true)
			assert.Equal(t, 1, code)
			assert.Equal(t, "failed", lastStartFreshLine(t, stdout)["error"])
			assert.Equal(t, before, dirContents(t, w.dir), "nothing renamed")
		})
	}
}
