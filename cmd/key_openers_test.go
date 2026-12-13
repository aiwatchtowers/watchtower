package cmd

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/diagnostics"
)

// TestMCP_KeyErrorsExit1: `watchtower mcp` on a database it cannot unlock
// exits 1 with the sentence on stderr and nothing on stdout, so the MCP
// stream stays clean.
func TestMCP_KeyErrorsExit1(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(t *testing.T, w keyWorkspace)
	}{
		{"locked", keySentenceLocked, func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"key missing", keySentenceKeyMissing, func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Wipe()
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"no key source", keySentenceNoKeySource, func(t *testing.T, w keyWorkspace) {
			w.writeEncrypted(t, devKeyStore(), "watchtower.db")
			withTestKeyStore(t, nil)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			c.setup(t, w)
			code, stdout, stderr := execKeyCLI(t, []*cobra.Command{mcpCmd}, "", "mcp")
			assert.Equal(t, 1, code)
			assert.Equal(t, c.want+"\n", stderr)
			assert.Empty(t, stdout)
		})
	}
}

// TestDBCompact_OpensEncryptedDevWorkspace: db compact, whose own
// PersistentPreRunE replaces the root's, opens an encrypted dev workspace
// through the key source the root's wiring installs.
func TestDBCompact_OpensEncryptedDevWorkspace(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())
	t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }))
	stubDaemonRunningForCompact(t, false)

	db.SetKeySource(nil) // only the wiring installs it
	_, last, code := execDBCompact(t, "--check", "--json")
	require.Equal(t, 0, code, last)
	var check db.CompactCheck
	require.NoError(t, json.Unmarshal([]byte(last), &check), "stdout line %q", last)
	assert.NotEqual(t, "schema_pending", check.Reason, "the encrypted schema was read")

	db.SetKeySource(nil)
	_, last, code = execDBCompact(t, "--force", "--json")
	require.Equal(t, 0, code, last)
	res := decodeCompactResult(t, last)
	assert.Empty(t, res.Error)
	assert.True(t, res.Compacted, "compacted: %s", last)

	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Encrypted, state, "the compacted file is still encrypted")
}

// encryptedDiagInstall is newDiagInstall with its database replaced by an
// encrypted one under store's key.
func encryptedDiagInstall(t *testing.T, store *dbkey.Store) diagInstall {
	t.Helper()
	in := newDiagInstall(t)
	for _, p := range []string{in.dbPath, in.dbPath + "-wal", in.dbPath + "-shm"} {
		require.NoError(t, removeIfExists(p))
	}
	writeEncryptedIn(t, in.ws, store, "watchtower.db")
	return in
}

// TestDiagnostics_OpensEncryptedDevWorkspace: diagnostics, whose own
// PersistentPreRunE replaces the root's, reads an encrypted dev workspace
// through the key source the root's wiring installs.
func TestDiagnostics_OpensEncryptedDevWorkspace(t *testing.T) {
	in := encryptedDiagInstall(t, devKeyStore())
	withTestKeyStore(t, devKeyStore())
	diagSeams(t)
	db.SetKeySource(nil) // only the wiring installs it

	out, code := runDiag(t, diagArgs(in.cfgPath, "")...)
	require.Equal(t, 0, code)
	assert.Regexp(t, regexp.MustCompile(`^Database: schema \d+ · `), lineWith(t, out, diagnostics.LabelDatabase))
	assert.NotContains(t, out, "unknown (database")
}

// TestDiagnostics_KeyErrorIsAnOpenFailure: a key the database cannot be
// opened with reads as an unreadable database named by its key error code
// (DIAG-01's closed vocabulary), in the text and in --json's text, and no
// path or key sentence leaks.
func TestDiagnostics_KeyErrorIsAnOpenFailure(t *testing.T) {
	cases := []struct {
		name  string
		want  string
		setup func(t *testing.T) diagInstall
	}{
		{"locked", diagnostics.DatabaseKeyLocked, func(t *testing.T) diagInstall {
			kc := newFakeKeychain()
			in := encryptedDiagInstall(t, dbkey.NewStore(kc))
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
			return in
		}},
		{"key missing", diagnostics.DatabaseKeyMissing, func(t *testing.T) diagInstall {
			kc := newFakeKeychain()
			in := encryptedDiagInstall(t, dbkey.NewStore(kc))
			kc.Wipe()
			withTestKeyStore(t, dbkey.NewStore(kc))
			return in
		}},
		{"no entitlement", diagnostics.DatabaseKeyNoEntitlement, func(t *testing.T) diagInstall {
			in := encryptedDiagInstall(t, dbkey.NewStore(newFakeKeychain()))
			withTestKeyStore(t, devKeyStore())
			return in
		}},
		{"no key source", diagnostics.DatabaseKeyNoKeySource, func(t *testing.T) diagInstall {
			in := encryptedDiagInstall(t, devKeyStore())
			withTestKeyStore(t, nil)
			return in
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := c.setup(t)
			diagSeams(t)
			for _, jsonOut := range []bool{false, true} {
				args := diagArgs(in.cfgPath, "")
				if jsonOut {
					args = append(args, "--json")
				}
				out, code := runDiag(t, args...)
				require.Equal(t, 0, code)
				if !jsonOut {
					assert.True(t, strings.HasPrefix(lineWith(t, out, diagnostics.LabelDatabase),
						"Database: schema "+c.want+" · "), out)
					assert.Equal(t, "Sources: "+c.want, lineWith(t, out, diagnostics.LabelSources))
				} else {
					text, _ := lastJSON(t, out)["text"].(string)
					assert.Contains(t, text, "Sources: "+c.want, out)
				}
				for _, leak := range []string{in.home, in.ws, "/Users/", "dbkey", "keychain", diagWorkspace} {
					assert.NotContains(t, out, leak)
				}
				for name, sentence := range keyErrorSentences {
					assert.NotContains(t, out, strings.TrimSuffix(sentence, " (OSStatus <n>)"), name)
				}
			}
		})
	}
}

// TestWorkspaceInit_NewWorkspaceEncryptedDev: with a dev store (a build
// without the entitlement) and unseeded files, `workspace init` creates the
// workspace's database dev-keyed: encrypted file, sidecar kind dev, dbkey.dev
// at 0600.
func TestWorkspaceInit_NewWorkspaceEncryptedDev(t *testing.T) {
	home, configPath := workspaceInitHome(t)
	dir := filepath.Join(home, ".local", "share", "watchtower", "default")
	db.LeaveTestFileUnseeded(filepath.Join(dir, "watchtower.db"))
	db.LeaveTestFileUnseeded(filepath.Join(dir, "agentlog.db"))
	withTestKeyStore(t, devKeyStore())

	_, _, err := runRootCmd(t, []*cobra.Command{workspaceInitCmd}, "workspace", "init", "--json", "--config", configPath)
	require.NoError(t, err)

	state, err := dbfile.Classify(filepath.Join(dir, "watchtower.db"))
	require.NoError(t, err)
	assert.Equal(t, dbfile.Encrypted, state)
	sc, err := dbkey.ReadSidecar(dir)
	require.NoError(t, err)
	assert.Equal(t, dbkey.KindDev, sc.Kind)
	info, err := os.Stat(filepath.Join(dir, dbkey.DevKeyFile))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())

	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	d, err := db.OpenExisting(cfg.DBPath(), 0)
	require.NoError(t, err, "the new workspace opens through the store")
	assert.True(t, d.Keyed())
	require.NoError(t, d.Close())
}

// TestDBMigrate_NoWorkspaceCreatesNothing: on a fresh config, db migrate
// creates no key and no database file.
func TestDBMigrate_NoWorkspaceCreatesNothing(t *testing.T) {
	home, configPath := workspaceInitHome(t)
	withTestKeyStore(t, devKeyStore())

	_, _, err := runRootCmd(t, []*cobra.Command{dbMigrateCmd}, "db", "migrate", "--config", configPath)
	require.Error(t, err)
	require.NoError(t, filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if strings.HasPrefix(name, "dbkey") || strings.HasSuffix(name, ".db") {
			t.Errorf("created %s", path)
		}
		return nil
	}))
}
