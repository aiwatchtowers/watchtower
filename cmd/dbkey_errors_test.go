package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

// loadKeyErrorSentences reads cmd/testdata/dbkey/key_error_sentences.json, the
// file the Desktop's test reads too.
func loadKeyErrorSentences(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "dbkey", "key_error_sentences.json"))
	require.NoError(t, err)
	var m map[string]string
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

// The Desktop shows the same words (DatabaseManagerOrphanTests.assertOrphan).
func TestExplainKeyError_OrphanOriginal(t *testing.T) {
	msg, ok := explainKeyError(fmt.Errorf("opening database: %w", &db.OrphanTempError{Path: "/x/watchtower.db"}))
	assert.True(t, ok)
	assert.Equal(t, "Watchtower found watchtower.db.encrypting, an unencrypted copy of its database, "+
		"but watchtower.db is missing or empty, so it changed nothing. "+
		"If you moved watchtower.db, stop Watchtower, then put that same file back, with its -wal and -shm if you moved them, not an older copy: Watchtower could then delete watchtower.db.encrypting. "+
		"If you do not have it, stop Watchtower, move watchtower.db-wal and watchtower.db-shm out of the folder if they are there, "+
		"then rename watchtower.db.encrypting to watchtower.db.", msg)
}

// TestExplainKeyError_EachSentinel: every named key failure, wrapped as an
// opener wraps it, gives its one sentence, equal to its entry in
// cmd/testdata/dbkey/key_error_sentences.json; ErrNoKeySource has its own, never
// the key-missing one; an unknown error, a missing file included, is no key
// failure at all.
func TestExplainKeyError_EachSentinel(t *testing.T) {
	sentences := loadKeyErrorSentences(t)
	assert.Equal(t, sentences, keyErrorSentences, "the code and the testdata file hold the same sentences")

	// An unreadable dbkey.json, as the real store returns it (a raw I/O
	// error): a directory in its place.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "watchtower.db"), []byte("not a sqlite header, encrypted"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, dbkey.SidecarFile), 0o700))
	_, unreadable := dbkey.NewStore(dbkeytest.NewFakeKeychain(keyTestGroup)).Existing(dir)
	require.Error(t, unreadable)
	require.NotErrorIs(t, unreadable, dbkey.ErrSidecarCorrupt, "the store's raw I/O error, which cmd must classify")
	require.NotErrorIs(t, unreadable, dbkey.ErrKeyMissing)

	// A key-file workspace without its dbkey.dev, as the real store returns it.
	dir = t.TempDir()
	key, err := dbkey.NewStore(nil).ForNew(dir)
	require.NoError(t, err)
	clear(key)
	require.NoError(t, os.Remove(filepath.Join(dir, dbkey.DevKeyFile)))
	_, keyFileMissing := dbkey.NewStore(nil).Existing(dir)
	require.ErrorIs(t, keyFileMissing, dbkey.ErrKeyMissing)

	// One whose dbkey.dev others can read.
	dir = t.TempDir()
	key, err = dbkey.NewStore(nil).ForNew(dir)
	require.NoError(t, err)
	clear(key)
	require.NoError(t, os.Chmod(filepath.Join(dir, dbkey.DevKeyFile), 0o644))
	_, keyFileExposed := dbkey.NewStore(nil).Existing(dir)
	require.Error(t, keyFileExposed)

	wrap := func(err error) error {
		return fmt.Errorf("opening database: opening database /x/watchtower.db: %w", err)
	}
	cases := []struct {
		name, sentinel, code string
		err                  error
		want                 string
	}{
		{"locked", "ErrLocked", "locked", dbkey.ErrLocked, ""},
		{"key missing", "ErrKeyMissing", "key_missing", dbkey.ErrKeyMissing, ""},
		{"key file missing", "ErrKeyFileMissing", "key_missing", keyFileMissing, ""},
		{"key file exposed", "ErrKeyFileExposed", "key_file_exposed", keyFileExposed, ""},
		{"key missing over a damaged sidecar", "ErrKeyMissing", "key_missing",
			fmt.Errorf("%w: %w", dbkey.ErrKeyMissing, dbkey.ErrSidecarCorrupt), ""},
		{"unwrap rejected", "ErrKeyMissing", "key_missing",
			fmt.Errorf("%w: unwrap: %w", dbkey.ErrKeyMissing, dbkey.ErrUnwrapRejected), ""},
		{"wrong key", "ErrWrongKey", "wrong_key", fmt.Errorf("%w (%w)", db.ErrWrongKey, errors.New("file is not a database")), ""},
		{"no entitlement", "ErrNoEntitlement", "no_entitlement", dbkey.ErrNoEntitlement, ""},
		{"keychain status", "ErrKeychain", "keychain", &dbkey.OSStatusError{Op: "get", Status: -26276},
			strings.Replace(sentences["ErrKeychain"], "<n>", "-26276", 1)},
		{"sidecar corrupt", "ErrSidecarCorrupt", "sidecar_corrupt", dbkey.ErrSidecarCorrupt, ""},
		{"sidecar unreadable", "ErrSidecarCorrupt", "sidecar_corrupt", unreadable, ""},
		{"create busy", "ErrCreateBusy", "create_busy", dbkey.ErrCreateBusy, ""},
		{"no key source", "ErrNoKeySource", "no_key_source", db.ErrNoKeySource, ""},
		{"damaged", "ErrDatabaseDamaged", "damaged", fmt.Errorf("%w (%w)", db.ErrDatabaseDamaged, errors.New("file is not a database")), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.want
			if want == "" {
				want = sentences[c.sentinel]
			}
			require.NotEmpty(t, want)
			msg, ok := explainKeyError(wrap(c.err))
			require.True(t, ok)
			assert.Equal(t, want, msg)
			ke, ok := classifyKeyError(wrap(c.err))
			require.True(t, ok)
			assert.Equal(t, c.code, ke.code)
		})
	}

	msg, ok := explainKeyError(wrap(db.ErrNoKeySource))
	require.True(t, ok)
	assert.NotEqual(t, sentences["ErrKeyMissing"], msg, "no key source is not a missing key")

	for _, err := range []error{
		errors.New("disk I/O error"),
		wrap(fs.ErrNotExist),
		wrap(&fs.PathError{Op: "open", Path: "/x/watchtower.db", Err: fs.ErrPermission}),
		nil,
	} {
		_, ok := explainKeyError(err)
		assert.False(t, ok, "%v is no key failure", err)
	}
}

// TestForNewOnLinuxReplacesAMacSidecar_NoEntitlementSentence: a Mac's
// encrypted folder where there is no Keychain. The command answers
// no_entitlement and its sentence, which offers neither the recovery phrase
// nor Start Fresh, as an unentitled Mac build does.
func TestForNewOnLinuxReplacesAMacSidecar_NoEntitlementSentence(t *testing.T) {
	for _, pendingOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("pending only %v", pendingOnly), func(t *testing.T) {
			w := newKeyWorkspace(t)
			w.macWorkspace(t)
			if pendingOnly {
				require.NoError(t, os.Rename(filepath.Join(w.dir, dbkey.SidecarFile), filepath.Join(w.dir, dbkey.PendingFile)))
			}
			linux := dbkey.NewStore(nil)
			withTestKeyStore(t, linux)
			_, forNew := linux.ForNew(w.dir)
			_, open := db.OpenExisting(w.dbPath, 0)
			for what, err := range map[string]error{"ForNew": forNew, "open": open} {
				require.Error(t, err, what)
				ke, ok := classifyKeyError(fmt.Errorf("opening database: %w", err))
				require.True(t, ok, what)
				assert.Equal(t, "no_entitlement", ke.code, what)
				assert.Equal(t, keySentenceNoEntitlement, ke.msg, what)
			}
		})
	}
}

// TestPrintFinalError_KeyErrorSentence: the root's error printer shows a key
// failure as its sentence alone, in a terminal and in the detached daemon
// (whose stderr is daemon.log); other errors print as before.
func TestPrintFinalError_KeyErrorSentence(t *testing.T) {
	for _, detached := range []bool{false, true} {
		var buf bytes.Buffer
		printFinalError(&buf, fmt.Errorf("opening database: %w", dbkey.ErrLocked), detached)
		assert.Equal(t, keySentenceLocked+"\n", buf.String())
		buf.Reset()
		printFinalError(&buf, errors.New("boom"), detached)
		assert.Equal(t, "boom\n", buf.String())
	}
}

// TestRoot_InstallsKeySource: the root's wiring installs the key store for a
// command that runs the root's PersistentPreRunE, and for one whose own
// no-op PersistentPreRunE replaces it (cobra.OnInitialize runs for both).
func TestRoot_InstallsKeySource(t *testing.T) {
	s := devKeyStore()
	withTestKeyStore(t, s)

	db.SetKeySource(nil)
	_, _, err := runRootCmd(t, nil, "version")
	require.NoError(t, err)
	assert.Same(t, s, currentKeySource(), "a root command")

	// workbench session-state has its own no-op PersistentPreRunE; with no
	// terminal session variable it returns at once.
	t.Setenv(terminalSessionEnv, "")
	require.NoError(t, os.Unsetenv(terminalSessionEnv))
	db.SetKeySource(nil)
	_, _, err = runRootCmd(t, []*cobra.Command{workbenchSessionStateCmd}, "workbench", "session-state", "--workbench", "1")
	require.NoError(t, err)
	assert.Same(t, s, currentKeySource(), "a command replacing the root's PersistentPreRunE")

	// No store: no key source.
	withTestKeyStore(t, nil)
	db.SetKeySource(s)
	_, _, err = runRootCmd(t, nil, "version")
	require.NoError(t, err)
	assert.Nil(t, currentKeySource())
}
