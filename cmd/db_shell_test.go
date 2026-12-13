package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
)

// execDBShell runs `watchtower db shell args…` with stdin.
func execDBShell(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return execKeyCLI(t, []*cobra.Command{dbShellCmd}, stdin, append([]string{"db", "shell"}, args...)...)
}

// tableExists opens path (through the installed key source) and reports
// whether it has table name.
func tableExists(t *testing.T, path, name string) bool {
	t.Helper()
	d, err := db.OpenExisting(path, dbShellBusy)
	require.NoError(t, err)
	defer d.Close()
	var n int
	require.NoError(t, d.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = ?`, name).Scan(&n))
	return n == 1
}

func TestDBShell_CommandJSON(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())

	code, stdout, stderr := execDBShell(t, "", "--json", "-c",
		"SELECT 1 AS one, 'x;y' AS s, NULL AS n; SELECT count(*) AS tables FROM sqlite_schema WHERE name = 'messages'")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, `[{"one":1,"s":"x;y","n":null}]`+"\n"+`[{"tables":1}]`+"\n", stdout,
		"one array per statement, the last one without its ;")

	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Encrypted, state)
}

func TestDBShell_ReadOnlyRefusesWrite(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	withTestKeyStore(t, devKeyStore())

	code, _, stderr := execDBShell(t, "", "-c", "CREATE TABLE zz_shell (a);")
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "db shell is read-only: rerun with --write to change the database",
		"the owner's sentence first")
	assert.Contains(t, stderr, "attempt to write a readonly database", "then SQLite's own error")
	assert.False(t, tableExists(t, w.dbPath, "zz_shell"))

	// query_only cannot be lifted from inside the read-only shell, however
	// it is spelled.
	for _, sql := range []string{
		"PRAGMA query_only = 0; CREATE TABLE zz_shell (a);",
		"PRAGMA main.'query_only' = OFF; CREATE TABLE zz_shell (a);",
	} {
		code, _, stderr = execDBShell(t, "", "-c", sql)
		assert.Equal(t, 1, code, sql)
		assert.Contains(t, stderr, "db shell is read-only", sql)
		assert.False(t, tableExists(t, w.dbPath, "zz_shell"), sql)
	}
}

func TestDBShell_WriteRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			w := newKeyWorkspace(t)
			w.writePlaintext(t)
			withTestKeyStore(t, devKeyStore())
			t.Setenv(marker, "1")

			code, stdout, stderr := execDBShell(t, "", "--write", "-c", "CREATE TABLE zz_shell (a);")
			assert.Equal(t, 1, code)
			assert.Contains(t, stderr, "refusing to write with db shell under an AI agent")
			assert.Empty(t, stdout)
			assert.False(t, tableExists(t, w.dbPath, "zz_shell"))

			// Read-only use stays open to an agent.
			code, stdout, stderr = execDBShell(t, "", "--tsv", "-c", "SELECT 7 AS n;")
			require.Equal(t, 0, code, stderr)
			assert.Equal(t, "n\n7\n", stdout)
		})
	}
}

func TestDBShell_WriteAllowedPlainTerminal(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())

	code, _, stderr := execDBShell(t, "", "--write", "-c",
		"CREATE TABLE zz_shell (a); INSERT INTO zz_shell VALUES (1);")
	require.Equal(t, 0, code, stderr)
	assert.True(t, tableExists(t, w.dbPath, "zz_shell"))
	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Encrypted, state, "the write went through the key")
}

func TestDBShell_FileWithSidecar(t *testing.T) {
	newKeyWorkspace(t)
	dir := t.TempDir()
	writeEncryptedIn(t, dir, devKeyStore(), "copy.db")
	withTestKeyStore(t, devKeyStore())

	code, stdout, stderr := execDBShell(t, "", "--tsv", "--file", filepath.Join(dir, "copy.db"),
		"-c", "SELECT count(*) AS n FROM sqlite_schema WHERE name = 'messages';")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "n\n1\n", stdout)
}

func TestDBShell_FilePlaintext(t *testing.T) {
	newKeyWorkspace(t)
	withTestKeyStore(t, devKeyStore())
	path := filepath.Join(t.TempDir(), "plain.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	require.NoError(t, d.Close())

	code, stdout, stderr := execDBShell(t, "", "--tsv", "--file", path,
		"-c", "SELECT count(*) AS n FROM sqlite_schema WHERE name = 'messages';")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "n\n1\n", stdout)
	_, err = os.Stat(filepath.Join(filepath.Dir(path), "dbkey.json"))
	assert.ErrorIs(t, err, os.ErrNotExist, "a plaintext file gets no key")
}

func TestDBShell_FileEncryptedWithoutSidecarRefused(t *testing.T) {
	newKeyWorkspace(t)
	src := t.TempDir()
	writeEncryptedIn(t, src, devKeyStore(), "copy.db")
	withTestKeyStore(t, devKeyStore())
	lone := filepath.Join(t.TempDir(), "copy.db")
	copyFile(t, filepath.Join(src, "copy.db"), lone)

	code, stdout, stderr := execDBShell(t, "", "--file", lone, "-c", "SELECT 1;")
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "this file is encrypted and has no dbkey.json beside it")
	assert.Contains(t, stderr, "db key recovery unlock")
	entries, err := os.ReadDir(filepath.Dir(lone))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing was created beside the copy")
}

func TestDBShell_FileMissing(t *testing.T) {
	newKeyWorkspace(t)
	withTestKeyStore(t, devKeyStore())
	path := filepath.Join(t.TempDir(), "none.db")
	code, _, stderr := execDBShell(t, "", "--file", path, "-c", "SELECT 1;")
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "no database at")
	_, err := os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist, "the shell never creates a database")
}

func TestDBShell_ScriptFromStdinExitCode(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	withTestKeyStore(t, devKeyStore())

	script := "SELECT 1 AS a;\nSELECT nope FROM zz_nowhere;\nSELECT 2 AS b;\n"
	code, stdout, stderr := execDBShell(t, script, "--tsv")
	assert.Equal(t, 1, code)
	assert.Equal(t, "a\n1\n", stdout, "the script stops at its first error")
	assert.Contains(t, stderr, "no such table: zz_nowhere")

	// Dot-commands, a statement over several lines, .quit ending the run.
	script = ".mode json\nSELECT\n  3 AS c\n;\n.timer on\nSELECT 4 AS d\n;\n.quit\nSELECT 5 AS e;\n"
	code, stdout, stderr = execDBShell(t, script)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, `[{"c":3}]`+"\n"+`[{"d":4}]`+"\n", stdout)
	assert.Contains(t, stderr, "Run Time: ")

	// A last statement without ; runs at the end of the input.
	code, stdout, stderr = execDBShell(t, "SELECT 6 AS f", "--tsv")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "f\n6\n", stdout)

	code, _, stderr = execDBShell(t, ".frobnicate\n", "--tsv")
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, `unknown command ".frobnicate"`)
}

func TestDBShell_DotTablesAndSchema(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	withTestKeyStore(t, devKeyStore())

	code, stdout, stderr := execDBShell(t, ".tables\n")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "messages\n")
	assert.NotContains(t, stdout, "sqlite_")

	code, stdout, stderr = execDBShell(t, ".schema messages\n")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "CREATE TABLE")
	assert.Contains(t, stdout, "messages")
}

func TestDBShell_InteractiveKeepsGoing(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	withTestKeyStore(t, devKeyStore())
	prev := dbShellInteractive
	dbShellInteractive = func(io.Reader) bool { return true }
	t.Cleanup(func() { dbShellInteractive = prev })

	code, stdout, stderr := execDBShell(t, "SELECT nope FROM zz_nowhere;\nSELECT\n8 AS g;\n.bogus\n", "--tsv")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "Error: no such table: zz_nowhere")
	assert.Contains(t, stderr, `Error: unknown command ".bogus"`)
	prompts := shellPrompt + shellPrompt + shellContinuing
	assert.Equal(t, prompts+"g\n8\n"+shellPrompt+shellPrompt+"\n", stdout)
}

// A statement whose own run and the read-only post-check both fail shows
// the statement's error, with the post-check's after it.
func TestDBShell_StatementErrorComesFirst(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	withTestKeyStore(t, devKeyStore())
	d, err := db.OpenReadOnly(w.dbPath, dbShellBusy)
	require.NoError(t, err)
	defer d.Close()
	conn, err := d.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	s := &shellSession{conn: conn, out: io.Discard, errOut: io.Discard, readOnly: true}
	err = s.exec(t.Context(), "SELECT 1;")
	require.Error(t, err)
	assert.Regexp(t, `^sql: connection is already closed; then checking the read-only handle: `, err.Error())
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(to, data, 0o600))
}

// shellFileState is a file's content hash and modification time.
type shellFileState struct {
	sha   string
	mtime time.Time
}

func shellFileStateOf(t *testing.T, path string) shellFileState {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	return shellFileState{sha: hex.EncodeToString(sum[:]), mtime: fi.ModTime()}
}

// The key's pragmas are refused with and without --write: a re-key would
// leave a database no key and no recovery phrase opens.
func TestDBShell_KeyPragmasRefusedInEveryMode(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())

	for _, sql := range []string{
		"PRAGMA rekey = 'abc';",
		"PRAGMA main.'REKEY' = 'abc';",
		`PRAGMA hexrekey = "x'` + "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff" + `'";`,
		"PRAGMA cipher_migrate;",
	} {
		for _, mode := range [][]string{nil, {"--write"}} {
			before := shellFileStateOf(t, w.dbPath)
			code, _, stderr := execDBShell(t, "", append(mode, "-c", sql)...)
			assert.Equal(t, 1, code, "%s %v", sql, mode)
			assert.Contains(t, stderr, "never runs the database key's pragmas", "%s %v", sql, mode)
			assert.Equal(t, before, shellFileStateOf(t, w.dbPath), "%s %v: the file is unchanged", sql, mode)
			assert.True(t, tableExists(t, w.dbPath, "messages"), "%s %v: still opens with its key", sql, mode)
		}
	}
}

// Without --write nothing reaches the file: not journal_mode (a header
// change), not a new file through ATTACH or VACUUM INTO.
func TestDBShell_ReadOnlyLeavesTheFileAlone(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	withTestKeyStore(t, devKeyStore())
	header := func() []byte {
		data, err := os.ReadFile(w.dbPath)
		require.NoError(t, err)
		return data[18:20]
	}
	require.Equal(t, []byte{2, 2}, header(), "the workspace database is in WAL mode")
	before := shellFileStateOf(t, w.dbPath)

	for _, sql := range []string{
		"PRAGMA journal_mode=DELETE;",
		"PRAGMA locking_mode=EXCLUSIVE; PRAGMA journal_mode=DELETE;",
		"PRAGMA user_version=99;",
		"PRAGMA wal_checkpoint(TRUNCATE);",
	} {
		_, _, stderr := execDBShell(t, "", "-c", sql)
		assert.NotContains(t, stderr, "disk I/O error", sql)
		assert.Equal(t, []byte{2, 2}, header(), sql)
		assert.Equal(t, before, shellFileStateOf(t, w.dbPath), sql)
	}

	dir := t.TempDir()
	for name, sql := range map[string]string{
		"att.db":    "ATTACH '" + filepath.Join(dir, "att.db") + "' AS a;",
		"att2.db":   "ATTACH 'file:" + filepath.Join(dir, "att2.db") + "?mode=rwc' AS a;",
		"att3.db":   "ATTACH '" + filepath.Join(dir, "att3.db") + "' AS a; CREATE TABLE a.t (x);",
		"vacuum.db": "VACUUM INTO '" + filepath.Join(dir, "vacuum.db") + "';",
	} {
		code, _, _ := execDBShell(t, "", "-c", sql)
		assert.Equal(t, 1, code, sql)
		_, err := os.Stat(filepath.Join(dir, name))
		assert.ErrorIs(t, err, os.ErrNotExist, "%s: no file created", sql)
	}
	assert.Equal(t, before, shellFileStateOf(t, w.dbPath))
}

// No unencrypted copy, even with --write.
func TestDBShell_PlaintextExportRefused(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())
	plain := filepath.Join(t.TempDir(), "plain.db")

	for _, sql := range []string{
		"ATTACH '" + plain + "' AS p KEY '';",
		"ATTACH '" + plain + "' AS p KEY ''; SELECT sqlcipher_export('p');",
		"SELECT sqlcipher_export('main');",
	} {
		before := shellFileStateOf(t, w.dbPath)
		code, _, stderr := execDBShell(t, "", "--write", "-c", sql)
		assert.Equal(t, 1, code, sql)
		assert.Contains(t, stderr, "never exports the database unencrypted", sql)
		_, err := os.Stat(plain)
		assert.ErrorIs(t, err, os.ErrNotExist, "%s: no plaintext file", sql)
		assert.Equal(t, before, shellFileStateOf(t, w.dbPath), sql)
	}
}

// --file on a copy made on this Mac, keyed by a mac key: the installed key
// source reads the dbkey.json beside the copy and unwraps its key.
func TestDBShell_FileWithMacSidecar(t *testing.T) {
	newKeyWorkspace(t)
	kc := newFakeKeychain()
	dir := t.TempDir()
	writeEncryptedIn(t, dir, dbkey.NewStore(kc), "copy.db")
	sc, err := dbkey.ReadSidecar(dir)
	require.NoError(t, err)
	require.Equal(t, dbkey.KindMac, sc.Kind)
	withTestKeyStore(t, dbkey.NewStore(kc))

	code, stdout, stderr := execDBShell(t, "", "--tsv", "--file", filepath.Join(dir, "copy.db"),
		"-c", "SELECT count(*) AS n FROM sqlite_schema WHERE name = 'messages';")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "n\n1\n", stdout)
}
