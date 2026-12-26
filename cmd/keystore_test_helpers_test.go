package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/secretstore"
)

// fixedTestKey is the key source of the sign-in store in cmd tests: one key
// for every workspace. Each call returns a new slice, which the caller
// clears.
type fixedTestKey struct{}

func (fixedTestKey) Existing(string) ([]byte, error) {
	return bytes.Repeat([]byte{0x7e}, dbkey.KeyLen), nil
}

func (k fixedTestKey) ForNew(dir string) ([]byte, error) { return k.Existing(dir) }

// withTestKeyStore makes s the process's key store until the test ends: the
// keyStore the root's wiring installs (wireKeySource) and the key source the
// openers use now, and the sign-in store on that source, as in the shipped
// binary. nil means no key source. All are put back in t.Cleanup, which runs
// on a failure too. A test using it never calls t.Parallel(): the key source
// is process-wide.
func withTestKeyStore(t *testing.T, s *dbkey.Store) {
	t.Helper()
	prevStore := keyStore
	keyStore = func() *dbkey.Store { return s }
	var prevSource db.KeySource
	if s != nil {
		prevSource = db.SetKeySource(s)
	} else {
		prevSource = db.SetKeySource(nil)
	}
	prevSecrets := secretBackend
	secretBackend = func() secretstore.Backend { return db.NewSecretBackend(nil) }
	prevBackend := secretstore.SetBackend(secretBackend())
	t.Cleanup(func() {
		keyStore = prevStore
		db.SetKeySource(prevSource)
		secretBackend = prevSecrets
		secretstore.SetBackend(prevBackend)
	})
}

// currentKeySource reads the installed key source without changing it.
func currentKeySource() db.KeySource {
	prev := db.SetKeySource(nil)
	db.SetKeySource(prev)
	return prev
}

// devKeyStore is a store of a build without the entitlement: dev keys.
func devKeyStore() *dbkey.Store { return dbkey.NewStore(dbkeytest.NoEntitlement()) }

// keyTestGroup is the fake Keychain's access group in cmd tests.
const keyTestGroup = "test.group"

// keyWorkspace is a fake install under a temp HOME: a config naming one
// workspace (schema format current, so no command upgrades it first) and the
// workspace folder, with no database yet.
type keyWorkspace struct {
	home, cfgPath, dir, dbPath string
}

const keyWorkspaceName = "keyws"

// newKeyWorkspace makes the install, clears the agent markers and points
// flagConfig at its config until the test ends.
func newKeyWorkspace(t *testing.T) keyWorkspace {
	t.Helper()
	// The suite may itself run under an agent: start-fresh refuses there.
	// Unset, not empty (an empty terminal session id is a malformed caller).
	for _, name := range agentEnvMarkers {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	w := keyWorkspace{home: home, cfgPath: filepath.Join(home, ".config", "watchtower", "config.yaml")}
	w.dir = filepath.Join(home, ".local", "share", "watchtower", keyWorkspaceName)
	w.dbPath = filepath.Join(w.dir, "watchtower.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(w.cfgPath), 0o700))
	require.NoError(t, os.MkdirAll(w.dir, 0o700))
	body := fmt.Sprintf("active_workspace: %s\ndb:\n  schema_format: %d\n", keyWorkspaceName, db.CurrentSchemaFormat)
	require.NoError(t, os.WriteFile(w.cfgPath, []byte(body), 0o600))
	old := flagConfig
	flagConfig = w.cfgPath
	t.Cleanup(func() { flagConfig = old })
	return w
}

// writeEncrypted writes each of names (in w.dir) as an encrypted copy of
// the migrated template, under store's key for the workspace (minted when it
// has none): the encrypted file built explicitly, without running goose.
func (w keyWorkspace) writeEncrypted(t *testing.T, store *dbkey.Store, names ...string) {
	t.Helper()
	writeEncryptedIn(t, w.dir, store, names...)
}

// writeEncryptedIn is writeEncrypted for any directory.
func writeEncryptedIn(t *testing.T, dir string, store *dbkey.Store, names ...string) {
	t.Helper()
	key, err := store.ForNew(dir)
	require.NoError(t, err)
	require.Len(t, key, dbkey.KeyLen, "the store gives the workspace a key")
	defer clear(key)
	plain, err := db.Open(filepath.Join(t.TempDir(), "plain.db"))
	require.NoError(t, err)
	defer plain.Close()
	ctx := context.Background()
	conn, err := plain.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	for _, name := range names {
		require.NoError(t, db.ExportEncrypted(ctx, conn, filepath.Join(dir, name), key))
	}
	// One open through the store puts the file in WAL mode, as every
	// database Watchtower made is (the export writes a rollback journal).
	prev := db.SetKeySource(store)
	defer db.SetKeySource(prev)
	for _, name := range names {
		d, err := db.Open(filepath.Join(dir, name))
		require.NoError(t, err)
		require.True(t, d.Keyed())
		require.NoError(t, d.Close())
	}
}

// newFakeKeychain is an empty fake Keychain in the test group.
func newFakeKeychain() *dbkeytest.FakeKeychain { return dbkeytest.NewFakeKeychain(keyTestGroup) }

// writePlaintext writes w's watchtower.db as a plaintext migrated database.
func (w keyWorkspace) writePlaintext(t *testing.T) {
	t.Helper()
	d, err := db.Open(w.dbPath)
	require.NoError(t, err)
	require.False(t, d.Keyed())
	require.NoError(t, d.Close())
}

// macWorkspace is w with an encrypted watchtower.db under a mac key on a
// fresh fake Keychain; it returns that Keychain. The store that made it is
// dropped: a test reads the workspace through a new store (no cached key).
func (w keyWorkspace) macWorkspace(t *testing.T) *dbkeytest.FakeKeychain {
	t.Helper()
	kc := newFakeKeychain()
	w.writeEncrypted(t, dbkey.NewStore(kc), "watchtower.db")
	return kc
}

// execKeyCLI runs the root command as main does (Execute) with stdin and
// returns its exit code, stdout (the command's writer and os.Stdout) and
// stderr (os.Stderr, where Execute prints the final error). Every flag the
// run set on cmds and the root is reset afterwards.
func execKeyCLI(t *testing.T, cmds []*cobra.Command, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return execKeyCLIIn(t, cmds, strings.NewReader(stdin), args...)
}

// execKeyCLIIn is execKeyCLI reading stdin from in.
func execKeyCLIIn(t *testing.T, cmds []*cobra.Command, in io.Reader, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	require.NoError(t, err)
	errR, errW, err := os.Pipe()
	require.NoError(t, err)
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	restored := false
	restore := func() {
		if !restored {
			os.Stdout, os.Stderr = origOut, origErr
			restored = true
		}
	}
	t.Cleanup(restore)
	drain := func(r io.Reader) chan string {
		ch := make(chan string, 1)
		go func() {
			b, _ := io.ReadAll(r)
			ch <- string(b)
		}()
		return ch
	}
	outCh, errCh := drain(outR), drain(errR)

	var cmdOut, cmdErr bytes.Buffer
	rootCmd.SetIn(in)
	rootCmd.SetOut(&cmdOut)
	rootCmd.SetErr(&cmdErr)
	cfgPath, ws := flagConfig, flagWorkspace
	rootCmd.SetArgs(append(args, "--config", cfgPath))
	code = Execute()
	flagConfig, flagWorkspace = cfgPath, ws
	rootCmd.SetArgs(nil)
	rootCmd.SetIn(nil)
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	resetSetFlags(append(cmds, rootCmd)...)
	restore()
	require.NoError(t, outW.Close())
	require.NoError(t, errW.Close())
	stdout, stderr = cmdOut.String()+<-outCh, cmdErr.String()+<-errCh
	return code, stdout, stderr
}
