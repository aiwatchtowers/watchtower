package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

var dbEncryptAnswersDir = filepath.Join("testdata", "db_encrypt_answers")

// runDBEncryptCLI runs `db encrypt args…` through Execute.
func runDBEncryptCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return execKeyCLI(t, []*cobra.Command{dbEncryptCmd}, "", append([]string{"db", "encrypt"}, args...)...)
}

// encryptWorkspace is a plaintext watchtower.db under a store on a fresh
// fake Keychain (mac capability), with plenty of free disk and no daemon.
func encryptWorkspace(t *testing.T) (keyWorkspace, *dbkeytest.FakeKeychain) {
	t.Helper()
	w := newKeyWorkspace(t)
	withoutKeySourceDo(t, func() { w.writePlaintext(t) })
	kc := newFakeKeychain()
	withTestKeyStore(t, dbkey.NewStore(kc))
	t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }))
	stubDaemonRunningForCompact(t, false)
	return w, kc
}

// swappedWorkspace is the swapped state of an unfinished encryption with a
// store installed: the key works, or (wipe) is gone from the Keychain.
func swappedWorkspace(t *testing.T, wipe bool) keyWorkspace {
	t.Helper()
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	if wipe {
		kc.Wipe()
	}
	withTestKeyStore(t, dbkey.NewStore(kc))
	plainDir := t.TempDir()
	plain := keyWorkspace{dir: plainDir, dbPath: filepath.Join(plainDir, "watchtower.db")}
	withoutKeySourceDo(t, func() { plain.writePlaintext(t) })
	data, err := os.ReadFile(plain.dbPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.dbPath+dbencrypt.SuffixEncrypting, data, 0o600))
	t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }))
	stubDaemonRunningForCompact(t, false)
	return w
}

// treeContents maps every regular file under root to its content's sha256
// (a directory to "dir").
func treeContents(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	fsys := os.DirFS(root)
	require.NoError(t, fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[path+"/"] = "dir"
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[path] = hex.EncodeToString(sum[:])
		return nil
	}))
	return out
}

func decodeEncryptResult(t *testing.T, line string) dbencrypt.Result {
	t.Helper()
	var res dbencrypt.Result
	require.NoError(t, json.Unmarshal([]byte(line), &res), "line %q", line)
	return res
}

func decodeEncryptCheck(t *testing.T, line string) dbencrypt.Check {
	t.Helper()
	var c dbencrypt.Check
	require.NoError(t, json.Unmarshal([]byte(line), &c), "line %q", line)
	return c
}

func stubEncryptRun(t *testing.T, fn func(ctx context.Context, dir string, opts dbencrypt.Options) (dbencrypt.Result, error)) {
	t.Helper()
	prev := encryptRun
	t.Cleanup(func() { encryptRun = prev })
	encryptRun = fn
}

func stubEncryptCheck(t *testing.T, fn func(dir string, opts dbencrypt.Options) (dbencrypt.Check, error)) {
	t.Helper()
	prev := encryptCheckDir
	t.Cleanup(func() { encryptCheckDir = prev })
	encryptCheckDir = fn
}

func stubEncryptRestore(t *testing.T, fn func(ctx context.Context, dir string, opts dbencrypt.Options) (dbencrypt.RestoreResult, error)) {
	t.Helper()
	prev := encryptRestore
	t.Cleanup(func() { encryptRestore = prev })
	encryptRestore = fn
}

// runReturning is a Run stand-in that prints the phase line and a stray
// line, then returns res and err as Run would: a skip's sentinel sets
// Skipped.
func runReturning(res dbencrypt.Result, err error) func(context.Context, string, dbencrypt.Options) (dbencrypt.Result, error) {
	return func(_ context.Context, _ string, opts dbencrypt.Options) (dbencrypt.Result, error) {
		if opts.Phase != nil {
			opts.Phase("encrypt")
		}
		_, _ = fmt.Fprintln(rootCmd.OutOrStdout(), "a stray line")
		return res, err
	}
}

func TestDBEncrypt_EncryptsThenNotDue(t *testing.T) {
	w, _ := encryptWorkspace(t)

	code, stdout, stderr := runDBEncryptCLI(t, "--check", "--json")
	require.Equal(t, 0, code, stderr)
	c := decodeEncryptCheck(t, lastLineOf(stdout))
	assert.True(t, c.Due)
	assert.Equal(t, "plaintext", c.Reason)
	assert.Equal(t, []string{"watchtower.db"}, c.Files)

	code, stdout, stderr = runDBEncryptCLI(t, "--if-due", "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	res := decodeEncryptResult(t, lastLineOf(stdout))
	assert.True(t, res.Encrypted)
	assert.Equal(t, []string{"watchtower.db"}, res.Files)
	assert.NotEmpty(t, res.KeyID)
	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Encrypted, state)

	code, stdout, stderr = runDBEncryptCLI(t, "--if-due", "--json")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "not_due", decodeEncryptResult(t, lastLineOf(stdout)).Skipped)

	code, stdout, stderr = runDBEncryptCLI(t)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, encryptSentenceNotDue+"\n", stdout)
	code, stdout, _ = runDBEncryptCLI(t, "--check")
	require.Equal(t, 0, code)
	assert.Equal(t, encryptSentenceNotDue+"\n", stdout)
}

func TestDBEncrypt_HumanOutput(t *testing.T) {
	w, _ := encryptWorkspace(t)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)
	code, stdout, stderr := runDBEncryptCLI(t, "--check")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "watchtower.db is due for encryption (plaintext).\n", stdout)

	code, stdout, stderr = runDBEncryptCLI(t)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "Encrypted watchtower.db.\nOlder unencrypted copies of your database are still in its folder: watchtower.db.bak-1. "+
		"Delete them with watchtower db plaintext-copies --delete <name>…\n", stdout)
	assert.NotContains(t, stdout, "phase")
}

// pendingBesideEncrypted is an encrypted watchtower.db whose key sits in
// dbkey.json.pending only (a crash before the sidecar commit).
func pendingBesideEncrypted(t *testing.T) keyWorkspace {
	t.Helper()
	w := newKeyWorkspace(t)
	kc := newFakeKeychain()
	store := dbkey.NewStore(kc)
	p, err := store.Mint(w.dir)
	require.NoError(t, err)
	key := p.Key()
	defer clear(key)
	plain, err := db.Open(filepath.Join(t.TempDir(), "plain.db"))
	require.NoError(t, err)
	defer plain.Close()
	conn, err := plain.Conn(context.Background())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, db.ExportEncrypted(context.Background(), conn, w.dbPath, key))
	require.FileExists(t, filepath.Join(w.dir, dbkey.PendingFile))
	require.NoFileExists(t, filepath.Join(w.dir, dbkey.SidecarFile))
	withTestKeyStore(t, dbkey.NewStore(kc))
	return w
}

// TestDBEncrypt_CheckWritesNothing: --check leaves the whole install (the
// workspace tree and the config) byte-identical, the pending key beside an
// encrypted file included (it is never promoted).
func TestDBEncrypt_CheckWritesNothing(t *testing.T) {
	cases := map[string]func(t *testing.T) keyWorkspace{
		"plaintext": func(t *testing.T) keyWorkspace { w, _ := encryptWorkspace(t); return w },
		"pending beside encrypted": func(t *testing.T) keyWorkspace {
			w := pendingBesideEncrypted(t)
			t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }))
			return w
		},
		"swapped, key missing": func(t *testing.T) keyWorkspace { return swappedWorkspace(t, true) },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w := setup(t)
			// The config is old, so the root's pre-run would upgrade it.
			cfg, err := os.ReadFile(w.cfgPath)
			require.NoError(t, err)
			cfg = bytes.Replace(cfg, fmt.Appendf(nil, "schema_format: %d", db.CurrentSchemaFormat), []byte("schema_format: 1"), 1)
			require.NoError(t, os.WriteFile(w.cfgPath, cfg, 0o600))
			before := treeContents(t, w.home)

			code, stdout, stderr := runDBEncryptCLI(t, "--check", "--json")
			require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
			assert.True(t, decodeEncryptCheck(t, lastLineOf(stdout)).Due)
			code, _, stderr = runDBEncryptCLI(t, "--check")
			require.Equal(t, 0, code, stderr)

			assert.Equal(t, before, treeContents(t, w.home))
		})
	}
}

func TestDBEncrypt_RefusedWhileDaemonRuns(t *testing.T) {
	for _, args := range [][]string{{"--json"}, {"--if-due", "--json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			w, _ := encryptWorkspace(t)
			stubDaemonRunningForCompact(t, true)
			before := treeContents(t, w.home)

			code, stdout, stderr := runDBEncryptCLI(t, args...)
			assert.Equal(t, 3, code)
			assert.Equal(t, "daemon_running", decodeEncryptResult(t, lastLineOf(stdout)).Skipped)
			assert.Contains(t, stderr, "watchtower sync stop")
			assert.NotContains(t, stdout, "phase")
			assert.Equal(t, before, treeContents(t, w.home), "nothing written")
		})
	}
}

func TestDBEncrypt_ForceOverrides(t *testing.T) {
	w, _ := encryptWorkspace(t)
	stubDaemonRunningForCompact(t, true)
	code, stdout, stderr := runDBEncryptCLI(t, "--force", "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	assert.True(t, decodeEncryptResult(t, lastLineOf(stdout)).Encrypted)
	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Encrypted, state)
}

// cancelOnWrite cancels when the command writes its first line: the phase
// line of a --json run.
type cancelOnWrite struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (c *cancelOnWrite) Write(p []byte) (int, error) {
	c.cancel()
	return c.Buffer.Write(p)
}

// setEncryptFlags sets db encrypt's flag variables for a direct call and
// puts them back when the test ends.
func setEncryptFlags(t *testing.T, flags ...*bool) {
	t.Helper()
	for _, f := range flags {
		prev := *f
		*f = true
		t.Cleanup(func() { *f = prev })
	}
}

// TestDBEncrypt_InterruptExit4: a shutdown (the parent of the shutdown
// context cancelled, as SIGTERM cancels it) after the phase line ends the
// run as interrupted, exit 4, with the file still plaintext; one during the
// --if-due check ends it before the run.
func TestDBEncrypt_InterruptExit4(t *testing.T) {
	t.Run("after the phase line", func(t *testing.T) {
		w, _ := encryptWorkspace(t)
		setEncryptFlags(t, &dbEncryptFlagJSON)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		out := &cancelOnWrite{cancel: cancel}
		cmd := &cobra.Command{}
		cmd.SetContext(ctx)
		cmd.SetOut(out)

		err := runDBEncrypt(cmd, nil)
		var ec *exitCodeError
		require.ErrorAs(t, err, &ec)
		assert.Equal(t, 4, ec.code)
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		require.Len(t, lines, 2, out.String())
		assert.Equal(t, `{"phase":"encrypt"}`, lines[0])
		assert.Equal(t, "interrupted", decodeEncryptResult(t, lines[1]).Skipped)
		state, err := dbfile.Classify(w.dbPath)
		require.NoError(t, err)
		assert.Equal(t, dbfile.Plaintext, state)
	})
	t.Run("during the if-due check", func(t *testing.T) {
		w, _ := encryptWorkspace(t)
		setEncryptFlags(t, &dbEncryptFlagJSON, &dbEncryptFlagIfDue)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		stubEncryptCheck(t, func(dir string, opts dbencrypt.Options) (dbencrypt.Check, error) {
			cancel()
			return dbencrypt.CheckDir(dir, opts)
		})
		before := treeContents(t, w.home)
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetContext(ctx)
		cmd.SetOut(&out)

		err := runDBEncrypt(cmd, nil)
		var ec *exitCodeError
		require.ErrorAs(t, err, &ec)
		assert.Equal(t, 4, ec.code)
		assert.Equal(t, `{"encrypted":false,"skipped":"interrupted"}`, strings.TrimSpace(out.String()))
		assert.Equal(t, before, treeContents(t, w.home))
	})
}

func TestDBEncrypt_PhaseLineOnlyWithJSON(t *testing.T) {
	t.Run("json", func(t *testing.T) {
		encryptWorkspace(t)
		code, stdout, stderr := runDBEncryptCLI(t, "--json")
		require.Equal(t, 0, code, stderr)
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		require.Len(t, lines, 2, stdout)
		assert.Equal(t, `{"phase":"encrypt"}`, lines[0])
		assert.True(t, decodeEncryptResult(t, lines[1]).Encrypted)
	})
	t.Run("human", func(t *testing.T) {
		encryptWorkspace(t)
		code, stdout, stderr := runDBEncryptCLI(t)
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, "Encrypted watchtower.db.\n", stdout)
	})
	t.Run("not due prints no phase", func(t *testing.T) {
		w := newKeyWorkspace(t)
		w.macWorkspace(t)
		withTestKeyStore(t, dbkey.NewStore(newFakeKeychain()))
		code, stdout, _ := runDBEncryptCLI(t, "--if-due", "--json")
		require.Equal(t, 0, code)
		assert.Equal(t, `{"encrypted":false,"skipped":"not_due"}`, strings.TrimSpace(stdout))
	})
}

// TestDBEncrypt_NotRefusedUnderAgent: the step deletes nothing, so an agent
// may run it; a plaintext copy beside the database stays.
func TestDBEncrypt_NotRefusedUnderAgent(t *testing.T) {
	w, _ := encryptWorkspace(t)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)
	t.Setenv("CLAUDECODE", "1")
	code, stdout, stderr := runDBEncryptCLI(t, "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	res := decodeEncryptResult(t, lastLineOf(stdout))
	assert.True(t, res.Encrypted)
	assert.Equal(t, []dbencrypt.Copy{{Name: "watchtower.db.bak-1", Bytes: 4096}}, res.PlaintextCopies)
	assert.FileExists(t, filepath.Join(w.dir, "watchtower.db.bak-1"))
}

// F40: the manual command keeps an unencrypted .encrypting file beside an
// unencrypted database, --force included. Every form gives the one sentence
// and changes nothing; with one file left the encryption runs.
func TestDBEncrypt_TwoUnencryptedDatabases(t *testing.T) {
	for _, name := range dbencrypt.Files {
		t.Run(name, func(t *testing.T) {
			w, _ := encryptWorkspace(t)
			if name != "watchtower.db" {
				writeSQLiteCopy(t, w.dir, name, 4096)
			}
			w.secondPlaintext(t, name)
			before := dirContents(t, w.dir)
			for _, args := range [][]string{nil, {"--force"}, {"--check"}, {"--json"}, {"--if-due", "--json"}, {"--check", "--json"}} {
				code, stdout, stderr := runDBEncryptCLI(t, args...)
				assert.Equal(t, 1, code, "%q", args)
				assert.Contains(t, stderr, twoPlaintextText(name), "%q", args)
				if slices.Contains(args, "--json") {
					res := decodeEncryptResult(t, lastLineOf(stdout))
					assert.Equal(t, twoPlaintextText(name), res.Error, "%q", args)
					assert.Zero(t, res.Failures, "%q", args)
				}
				after := dirContents(t, w.dir)
				delete(after, dbkey.LockFile)
				delete(after, dbencrypt.LockFile)
				assert.Equal(t, before, after, "%q", args)
			}
			if name == "watchtower.db" {
				w.moveAway(t, name+".encrypting")
				code, _, stderr := runDBEncryptCLI(t)
				assert.Equal(t, 0, code, stderr)
			}
		})
	}
}

// TestDBEncrypt_ExitCodes: each outcome's exit and skipped (Decision 10);
// the result line is the last stdout line, after a stray line.
func TestDBEncrypt_ExitCodes(t *testing.T) {
	rows := []struct {
		name     string
		res      dbencrypt.Result
		err      error
		wantCode int
		skipped  string
		errText  string
	}{
		{"encrypted", dbencrypt.Result{Encrypted: true, Files: []string{"watchtower.db"}}, nil, 0, "", ""},
		{"not_due", dbencrypt.Result{Skipped: "not_due"}, nil, 0, "not_due", ""},
		{"restored", dbencrypt.Result{Skipped: "restored"}, nil, 0, "restored", ""},
		{"no_keychain", dbencrypt.Result{Skipped: "no_keychain"}, dbencrypt.ErrNoKeychain, 0, "no_keychain", ""},
		{"gave_up", dbencrypt.Result{Skipped: "gave_up", Failures: 3}, dbencrypt.ErrGaveUp, 1, "gave_up", ""},
		{"disk", dbencrypt.Result{Skipped: "disk"}, fmt.Errorf("%w: it needs 10 bytes, 1 available", dbencrypt.ErrDisk), 2, "disk", ""},
		{"interrupted", dbencrypt.Result{Skipped: "interrupted"}, dbencrypt.ErrInterrupted, 4, "interrupted", ""},
		{"in_use", dbencrypt.Result{Skipped: "in_use"}, dbencrypt.ErrInUse, 5, "in_use", ""},
		{"busy", dbencrypt.Result{Skipped: "busy"}, dbencrypt.ErrBusy, 6, "busy", ""},
		{"unsupported_fs", dbencrypt.Result{Skipped: "unsupported_fs"}, dbencrypt.ErrUnsupportedFS, 7, "unsupported_fs", ""},
		{"key_missing", dbencrypt.Result{}, fmt.Errorf("%w: watchtower.db is encrypted and no key file names its key", dbkey.ErrKeyMissing), 1, "", keySentenceKeyMissing},
		{"locked", dbencrypt.Result{}, dbkey.ErrLocked, 1, "", keySentenceLocked},
		{"orphan_temp", dbencrypt.Result{}, fmt.Errorf("%w: x.encrypting is plaintext", dbencrypt.ErrOrphanTemp), 1, "", encryptSentenceOrphanTemp},
		{"two_plaintext", dbencrypt.Result{}, &dbencrypt.TwoPlaintextError{Name: "agentlog.db"}, 1, "", twoPlaintextText("agentlog.db")},
		{"restore_unfinished", dbencrypt.Result{}, dbencrypt.ErrRestoreUnfinished, 1, "", encryptSentenceRestoreUnfinished},
		{"failed", dbencrypt.Result{Error: "export: disk I/O error", Failures: 1}, errors.New("export: disk I/O error"), 1, "", "export: disk I/O error"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			encryptWorkspace(t)
			stubEncryptRun(t, runReturning(r.res, r.err))
			code, stdout, stderr := runDBEncryptCLI(t, "--json")
			assert.Equal(t, r.wantCode, code, "stdout %q stderr %q", stdout, stderr)
			lines := strings.Split(strings.TrimSpace(stdout), "\n")
			require.Len(t, lines, 3, stdout)
			assert.Equal(t, `{"phase":"encrypt"}`, lines[0])
			assert.Equal(t, "a stray line", lines[1])
			res := decodeEncryptResult(t, lines[2])
			assert.Equal(t, r.skipped, res.Skipped)
			assert.Equal(t, r.errText, res.Error)
			if r.wantCode != 0 {
				assert.NotEmpty(t, strings.TrimSpace(stderr), "a non-zero exit explains itself on stderr")
			}
		})
	}
	t.Run("daemon_running", func(t *testing.T) {
		encryptWorkspace(t)
		stubDaemonRunningForCompact(t, true)
		code, stdout, _ := runDBEncryptCLI(t, "--json")
		assert.Equal(t, 3, code)
		assert.Equal(t, "daemon_running", decodeEncryptResult(t, lastLineOf(stdout)).Skipped)
	})
	t.Run("flag misuse", func(t *testing.T) {
		w, _ := encryptWorkspace(t)
		before := treeContents(t, w.home)
		for _, args := range [][]string{{"--check", "--if-due"}, {"--check", "--force"}} {
			code, stdout, _ := runDBEncryptCLI(t, append(args, "--json")...)
			assert.Equal(t, 1, code, args)
			assert.Equal(t, "--check takes neither --if-due nor --force", decodeEncryptResult(t, lastLineOf(stdout)).Error)
		}
		assert.Equal(t, before, treeContents(t, w.home))
	})
	// --if-due ends with the check's skip when the check says not due.
	for _, c := range []struct {
		skipped  string
		wantCode int
	}{{"no_keychain", 0}, {"restored", 0}, {"gave_up", 1}, {"", 0}} {
		t.Run("if-due check "+c.skipped, func(t *testing.T) {
			encryptWorkspace(t)
			stubEncryptCheck(t, func(string, dbencrypt.Options) (dbencrypt.Check, error) {
				return dbencrypt.Check{Skipped: c.skipped, Files: []string{}}, nil
			})
			stubEncryptRun(t, func(context.Context, string, dbencrypt.Options) (dbencrypt.Result, error) {
				t.Fatal("ran although the check said not due")
				return dbencrypt.Result{}, nil
			})
			code, stdout, _ := runDBEncryptCLI(t, "--if-due", "--json")
			assert.Equal(t, c.wantCode, code)
			want := c.skipped
			if want == "" {
				want = "not_due"
			}
			assert.Equal(t, want, decodeEncryptResult(t, lastLineOf(stdout)).Skipped)
		})
	}
	t.Run("if-due force runs past gave_up", func(t *testing.T) {
		encryptWorkspace(t)
		stubEncryptCheck(t, func(string, dbencrypt.Options) (dbencrypt.Check, error) {
			return dbencrypt.Check{Skipped: "gave_up", Failures: 3, Files: []string{}}, nil
		})
		var forced bool
		stubEncryptRun(t, func(_ context.Context, _ string, opts dbencrypt.Options) (dbencrypt.Result, error) {
			forced = opts.Force
			return dbencrypt.Result{Encrypted: true, Files: []string{"watchtower.db"}}, nil
		})
		code, _, stderr := runDBEncryptCLI(t, "--if-due", "--force", "--json")
		assert.Equal(t, 0, code, stderr)
		assert.True(t, forced)
	})
}

// jsonTags are the JSON keys of v's struct type.
func jsonTags(v any) []string {
	var keys []string
	rt := reflect.TypeOf(v)
	for i := range rt.NumField() {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		keys = append(keys, name)
	}
	slices.Sort(keys)
	return keys
}

// TestDBEncrypt_WireKeys: the keys the Desktop decodes. --check prints every
// Check key (a real check and each check golden); every result golden's keys
// are Result keys, and together they carry every one.
func TestDBEncrypt_WireKeys(t *testing.T) {
	encryptWorkspace(t)
	code, stdout, stderr := runDBEncryptCLI(t, "--check", "--json")
	require.Equal(t, 0, code, stderr)
	checkKeys := jsonTags(dbencrypt.Check{})
	assert.Equal(t, checkKeys, jsonKeys(t, lastLineOf(stdout)))
	assert.Equal(t, []string{"db_bytes", "disk_ok", "due", "failures", "files", "free_disk_bytes", "needs_disk_bytes",
		"reason", "restore_offered", "skipped", "swapped", "wal_bytes"}, checkKeys)

	code, stdout, stderr = runDBEncryptCLI(t, "--json")
	require.Equal(t, 0, code, stderr)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	assert.Equal(t, []string{"phase"}, jsonKeys(t, lines[0]))
	resultKeys := jsonTags(dbencrypt.Result{})
	assert.Subset(t, resultKeys, jsonKeys(t, lines[len(lines)-1]))

	entries, err := os.ReadDir(dbEncryptAnswersDir)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		data, err := os.ReadFile(filepath.Join(dbEncryptAnswersDir, name))
		require.NoError(t, err)
		keys := jsonKeys(t, strings.TrimSpace(string(data)))
		switch {
		case slices.Contains(keys, "restored"):
			continue // --restore-plaintext's lines (TestDBEncryptRestore_Goldens)
		case slices.Contains(keys, "due"):
			assert.True(t, strings.HasPrefix(name, "check_"), name)
			assert.Equal(t, checkKeys, keys, name)
			continue
		}
		// A result line; check_failed is --check's failure, printed as one.
		assert.Subset(t, resultKeys, keys, name)
		for _, k := range keys {
			seen[k] = true
		}
	}
	for _, k := range resultKeys {
		if k == "reason" {
			continue // dbencrypt.Run never fills Result.Reason
		}
		assert.True(t, seen[k], "no result golden carries %q", k)
	}
}

// encryptGoldenCheck is a stand-in check of the goldens.
func encryptGoldenCheck(c dbencrypt.Check) func(*testing.T) {
	return func(t *testing.T) {
		stubEncryptCheck(t, func(string, dbencrypt.Options) (dbencrypt.Check, error) { return c, nil })
	}
}

// encryptGoldenRun is a stand-in run of the goldens.
func encryptGoldenRun(res dbencrypt.Result, err error) func(*testing.T) {
	return func(t *testing.T) { stubEncryptRun(t, runReturning(res, err)) }
}

var goldenCopies = []dbencrypt.Copy{{Name: "watchtower.db.bak-20260101", Bytes: 600064}}

// TestDBEncrypt_Goldens: what `db encrypt [--check|--if-due] --json` prints
// for each outcome (the last line), as the Desktop decodes it; -update
// rewrites the files.
func TestDBEncrypt_Goldens(t *testing.T) {
	dueCheck := dbencrypt.Check{Due: true, Reason: "plaintext", Files: []string{"watchtower.db", "agentlog.db"},
		DBBytes: 1 << 30, WALBytes: 4 << 20, FreeDiskBytes: 100 << 30, NeedsDiskBytes: 2 * (1<<30 + 4<<20), DiskOK: true}
	leftover := dbencrypt.Check{Due: true, Reason: "leftover", Files: []string{"watchtower.db"}, FreeDiskBytes: 100 << 30, DiskOK: true}
	swappedOffered := leftover
	swappedOffered.Swapped, swappedOffered.RestoreOffered = true, true
	swappedUnavailable := leftover
	swappedUnavailable.Swapped = true
	done := dbencrypt.Result{Encrypted: true, Files: []string{"watchtower.db", "agentlog.db"}, KeyID: "k-0123456789abcdef",
		Bytes: 1<<30 + 4<<20, DurationMS: 42000}
	withCopies := done
	withCopies.PlaintextCopies = goldenCopies
	rows := []struct {
		name     string
		args     []string
		wantCode int
		setup    func(t *testing.T)
	}{
		{"check_due", []string{"--check"}, 0, encryptGoldenCheck(dueCheck)},
		{"check_not_due", []string{"--check"}, 0, encryptGoldenCheck(dbencrypt.Check{Files: []string{}, DiskOK: true})},
		{"check_no_keychain", []string{"--check"}, 0, encryptGoldenCheck(dbencrypt.Check{Reason: "plaintext", Files: []string{"watchtower.db"},
			DBBytes: 1 << 20, FreeDiskBytes: 100 << 30, NeedsDiskBytes: 2 << 20, DiskOK: true, Skipped: "no_keychain"})},
		{"check_gave_up", []string{"--check"}, 0, encryptGoldenCheck(dbencrypt.Check{Reason: "plaintext", Files: []string{"watchtower.db"},
			DBBytes: 1 << 20, FreeDiskBytes: 100 << 30, NeedsDiskBytes: 2 << 20, DiskOK: true, Skipped: "gave_up", Failures: 3})},
		{"check_restored", []string{"--check"}, 0, encryptGoldenCheck(dbencrypt.Check{Files: []string{}, Skipped: "restored"})},
		{"check_swapped_restore_offered", []string{"--check"}, 0, encryptGoldenCheck(swappedOffered)},
		{"check_swapped_key_unavailable", []string{"--check"}, 0, encryptGoldenCheck(swappedUnavailable)},
		{"encrypted", nil, 0, encryptGoldenRun(done, nil)},
		{"encrypted_with_copies", nil, 0, encryptGoldenRun(withCopies, nil)},
		{"check_failed", []string{"--check"}, 1, func(t *testing.T) {
			stubEncryptCheck(t, func(string, dbencrypt.Options) (dbencrypt.Check, error) {
				return dbencrypt.Check{Files: []string{}},
					fmt.Errorf("%w: watchtower.db.encrypting is plaintext and watchtower.db is missing or empty", dbencrypt.ErrOrphanTemp)
			})
		}},
		{"not_due", []string{"--if-due"}, 0, encryptGoldenCheck(dbencrypt.Check{Files: []string{}, DiskOK: true})},
		{"skipped_gave_up", []string{"--if-due"}, 1, encryptGoldenCheck(dbencrypt.Check{Skipped: "gave_up", Failures: 3, Files: []string{}})},
		{"skipped_gave_up_run", nil, 1, encryptGoldenRun(dbencrypt.Result{Skipped: "gave_up", Failures: 3}, dbencrypt.ErrGaveUp)},
		{"skipped_restored", []string{"--if-due"}, 0, encryptGoldenCheck(dbencrypt.Check{Files: []string{}, Skipped: "restored"})},
		{"restore_finished_by_if_due", []string{"--if-due"}, 0, func(t *testing.T) {
			restoring := leftover
			restoring.Swapped = true
			encryptGoldenCheck(restoring)(t)
			encryptGoldenRun(dbencrypt.Result{Skipped: "restored", DurationMS: 120}, nil)(t)
		}},
		{"no_keychain", nil, 0, encryptGoldenRun(dbencrypt.Result{Skipped: "no_keychain", DurationMS: 3},
			fmt.Errorf("%w: %w", dbencrypt.ErrNoKeychain, dbkey.ErrUnsupported))},
		{"disk", nil, 2, encryptGoldenRun(dbencrypt.Result{Skipped: "disk", DurationMS: 5},
			fmt.Errorf("%w: it needs 2155872256 bytes, 1048576 available", dbencrypt.ErrDisk))},
		{"daemon_running", nil, 3, func(t *testing.T) { stubDaemonRunningForCompact(t, true) }},
		{"interrupted", nil, 4, encryptGoldenRun(dbencrypt.Result{Skipped: "interrupted", DurationMS: 15000}, dbencrypt.ErrInterrupted)},
		{"interrupted_after_watchtower", nil, 4, encryptGoldenRun(dbencrypt.Result{Encrypted: true, Files: []string{"watchtower.db"},
			KeyID: "k-0123456789abcdef", Skipped: "interrupted", Bytes: 1 << 30, DurationMS: 31000, PlaintextCopies: goldenCopies},
			fmt.Errorf("%w after watchtower.db", dbencrypt.ErrInterrupted))},
		{"in_use", nil, 5, encryptGoldenRun(dbencrypt.Result{Skipped: "in_use", DurationMS: 2000}, dbencrypt.ErrInUse)},
		{"busy", nil, 6, encryptGoldenRun(dbencrypt.Result{Skipped: "busy"}, dbencrypt.ErrBusy)},
		{"unsupported_fs", nil, 7, encryptGoldenRun(dbencrypt.Result{Skipped: "unsupported_fs", DurationMS: 1}, dbencrypt.ErrUnsupportedFS)},
		{"failed", nil, 1, encryptGoldenRun(dbencrypt.Result{Error: "dbencrypt: export watchtower.db: disk I/O error", Bytes: 0,
			DurationMS: 8000, Failures: 1, Reason: ""}, errors.New("dbencrypt: export watchtower.db: disk I/O error"))},
		{"gave_up", nil, 1, encryptGoldenRun(dbencrypt.Result{Error: "dbencrypt: verify watchtower.db: row counts differ",
			DurationMS: 9000, Failures: 3, GaveUp: true}, errors.New("dbencrypt: verify watchtower.db: row counts differ"))},
		{"key_missing", nil, 1, encryptGoldenRun(dbencrypt.Result{DurationMS: 4},
			fmt.Errorf("%w: watchtower.db is encrypted and no key file names its key", dbkey.ErrKeyMissing))},
		{"locked", nil, 1, encryptGoldenRun(dbencrypt.Result{DurationMS: 4}, dbkey.ErrLocked)},
		{"orphan_temp", nil, 1, encryptGoldenRun(dbencrypt.Result{DurationMS: 1},
			fmt.Errorf("%w: watchtower.db.encrypting is plaintext and watchtower.db is missing or empty", dbencrypt.ErrOrphanTemp))},
		{"two_plaintext", nil, 1, encryptGoldenRun(dbencrypt.Result{DurationMS: 1}, &dbencrypt.TwoPlaintextError{Name: "watchtower.db"})},
		{"check_two_plaintext", []string{"--check"}, 1, func(t *testing.T) {
			stubEncryptCheck(t, func(string, dbencrypt.Options) (dbencrypt.Check, error) {
				return dbencrypt.Check{Files: []string{}}, &dbencrypt.TwoPlaintextError{Name: "watchtower.db"}
			})
		}},
		{"unfinished_restore", nil, 1, encryptGoldenRun(dbencrypt.Result{DurationMS: 1}, dbencrypt.ErrRestoreUnfinished)},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			w, _ := encryptWorkspace(t)
			r.setup(t)
			code, stdout, stderr := runDBEncryptCLI(t, append(r.args, "--json")...)
			require.Equal(t, r.wantCode, code, "stdout %q stderr %q", stdout, stderr)
			assertGolden(t, dbEncryptAnswersDir, r.name, lastLineOf(stdout), w)
		})
	}
}

// assertGolden compares got with dir/name.json (-update rewrites it); a
// golden never carries the test's local paths.
func assertGolden(t *testing.T, dir, name, got string, w keyWorkspace) {
	t.Helper()
	assert.NotContains(t, got, w.home, "no local path in a golden")
	path := filepath.Join(dir, name+".json")
	if *updateSessionReportGolden {
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got+"\n"), 0o644))
	}
	data, err := os.ReadFile(path)
	require.NoError(t, err, "golden %s (rewrite with -update)", path)
	assert.Equal(t, strings.TrimSpace(string(data)), got)
}

// TestDBEncrypt_IfDueFinishesRestore: a "restoring" marker in the swapped
// state, the key gone: --if-due finishes the restore and reports skipped
// restored, exit 0.
func TestDBEncrypt_IfDueFinishesRestore(t *testing.T) {
	w := swappedWorkspace(t, true)
	writeRestoringMarker(t, w.dir)
	code, stdout, stderr := runDBEncryptCLI(t, "--if-due", "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	res := decodeEncryptResult(t, lastLineOf(stdout))
	assert.Equal(t, "restored", res.Skipped)
	assert.False(t, res.Encrypted)
	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Plaintext, state, "the unencrypted copy is back")
}

// TestDBEncrypt_IfDueGiveUpResumeRunsNormally: a "restoring" marker whose
// key works again: the restore is given up and --if-due reports the normal
// run's result (the swap retired), not restore_finished_by_if_due's.
func TestDBEncrypt_IfDueGiveUpResumeRunsNormally(t *testing.T) {
	w := swappedWorkspace(t, false)
	writeRestoringMarker(t, w.dir)
	code, stdout, stderr := runDBEncryptCLI(t, "--if-due", "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	res := decodeEncryptResult(t, lastLineOf(stdout))
	assert.Empty(t, res.Skipped)
	assert.True(t, res.Encrypted)
	assert.Equal(t, []string{"watchtower.db"}, res.Files)
	assert.NoFileExists(t, filepath.Join(w.dir, dbencrypt.RestoreMarker))
	assert.NoFileExists(t, w.dbPath+dbencrypt.SuffixEncrypting)
}

func writeRestoringMarker(t *testing.T, dir string) {
	t.Helper()
	data, err := json.Marshal(dbencrypt.Restore{State: dbencrypt.RestoreRestoring, Version: Version, Stamp: "20261212T100000Z"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, dbencrypt.RestoreMarker), data, 0o600))
}

// runRestoreCLI runs `db encrypt --restore-plaintext args…`.
func runRestoreCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runDBEncryptCLI(t, append([]string{"--restore-plaintext"}, args...)...)
}

// TestDBEncryptRestore_Restores: in the swapped state with the key gone the
// unencrypted copy comes back, the encrypted file is set aside, and the
// check then reads skipped restored.
func TestDBEncryptRestore_Restores(t *testing.T) {
	w := swappedWorkspace(t, true)
	code, stdout, stderr := runRestoreCLI(t, "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	var res dbencrypt.RestoreResult
	require.NoError(t, json.Unmarshal([]byte(lastLineOf(stdout)), &res))
	assert.True(t, res.Restored)
	assert.Equal(t, []string{"watchtower.db"}, res.Files)
	require.NotEmpty(t, res.SetAside)
	assert.True(t, strings.HasPrefix(res.SetAside[0], "watchtower.db.unreadable-"), res.SetAside)
	assert.FileExists(t, filepath.Join(w.dir, res.SetAside[0]))
	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Plaintext, state)

	code, stdout, stderr = runDBEncryptCLI(t, "--check", "--json")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "restored", decodeEncryptCheck(t, lastLineOf(stdout)).Skipped)

	code, stdout, stderr = runRestoreCLI(t, "--json")
	assert.Equal(t, 1, code, stderr)
	assert.JSONEq(t, `{"restored":false,"error":"not_needed","message":"`+restoreSentenceNotNeeded+`"}`, lastLineOf(stdout))
}

func TestDBEncryptRestore_RefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			w := swappedWorkspace(t, true)
			before := treeContents(t, w.home)
			t.Setenv(marker, "1")

			code, stdout, stderr := runRestoreCLI(t, "--json")
			assert.Equal(t, 1, code)
			var line map[string]any
			require.NoError(t, json.Unmarshal([]byte(lastLineOf(stdout)), &line), stdout)
			assert.Equal(t, false, line["restored"])
			assert.Equal(t, "refused_under_agent", line["error"])
			assert.Contains(t, line["message"], marker+" is set")
			assert.Contains(t, stderr, "under an AI agent")
			assert.Equal(t, before, treeContents(t, w.home), "nothing changed")
			assert.NoFileExists(t, filepath.Join(w.dir, dbencrypt.RestoreMarker))
		})
	}
}

func TestDBEncryptRestore_RefusedWhileDaemonRuns(t *testing.T) {
	w := swappedWorkspace(t, true)
	stubDaemonRunningForCompact(t, true)
	before := treeContents(t, w.home)
	code, stdout, stderr := runRestoreCLI(t, "--json")
	assert.Equal(t, 3, code)
	assert.JSONEq(t, `{"restored":false,"error":"daemon_running","message":`+jsonString(t, startFreshDaemonRunning)+`}`, lastLineOf(stdout))
	assert.Contains(t, stderr, "watchtower sync stop")
	assert.Equal(t, before, treeContents(t, w.home))
}

func TestDBEncryptRestore_FlagMisuse(t *testing.T) {
	w := swappedWorkspace(t, true)
	before := treeContents(t, w.home)
	for _, flag := range []string{"--check", "--if-due", "--force"} {
		code, stdout, _ := runRestoreCLI(t, flag, "--json")
		assert.Equal(t, 1, code, flag)
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(lastLineOf(stdout)), &line), stdout)
		assert.Equal(t, "failed", line["error"], flag)
		assert.Contains(t, line["message"], "--restore-plaintext takes none of", flag)
	}
	assert.Equal(t, before, treeContents(t, w.home))
}

// TestDBEncryptRestore_KeyWorksAfterSetAside: a resumed restore that set a
// file aside and then found the other file's key working says what it did,
// with files and set_aside, never "nothing to restore".
func TestDBEncryptRestore_KeyWorksAfterSetAside(t *testing.T) {
	swappedWorkspace(t, true)
	stubEncryptRestore(t, func(context.Context, string, dbencrypt.Options) (dbencrypt.RestoreResult, error) {
		return dbencrypt.RestoreResult{Files: []string{"agentlog.db"}, SetAside: []string{"agentlog.db.unreadable-20261212T100000Z"}},
			fmt.Errorf("%w: watchtower.db", dbencrypt.ErrKeyWorks)
	})
	code, stdout, stderr := runRestoreCLI(t, "--json")
	assert.Equal(t, 1, code)
	var line restoreFailedLine
	require.NoError(t, json.Unmarshal([]byte(lastLineOf(stdout)), &line))
	assert.Equal(t, "key_works", line.Error)
	assert.Equal(t, []string{"agentlog.db"}, line.Files)
	assert.Equal(t, []string{"agentlog.db.unreadable-20261212T100000Z"}, line.SetAside)
	assert.NotContains(t, line.Message, "nothing to restore")
	assert.Contains(t, line.Message, "agentlog.db.unreadable-20261212T100000Z")
	assert.Contains(t, stderr, "agentlog.db.unreadable-20261212T100000Z")
}

func restoreReturning(res dbencrypt.RestoreResult, err error) func(*testing.T) {
	return func(t *testing.T) {
		stubEncryptRestore(t, func(context.Context, string, dbencrypt.Options) (dbencrypt.RestoreResult, error) { return res, err })
	}
}

func TestDBEncryptRestore_Goldens(t *testing.T) {
	none := dbencrypt.RestoreResult{Files: []string{}, SetAside: []string{}}
	rows := []struct {
		name     string
		wantCode int
		setup    func(t *testing.T)
	}{
		{"restored", 0, restoreReturning(dbencrypt.RestoreResult{Restored: true, Files: []string{"watchtower.db"},
			SetAside: []string{"watchtower.db.unreadable-20261212T100000Z", "dbkey.json.unreadable-20261212T100000Z"}}, nil)},
		{"restore_not_needed", 1, func(t *testing.T) {
			// A real workspace with nothing swapped.
			require.NoError(t, os.Remove(filepath.Join(filepath.Dir(currentDBPath(t)), "watchtower.db"+dbencrypt.SuffixEncrypting)))
		}},
		{"restore_copy_damaged", 1, restoreReturning(none, fmt.Errorf("%w: watchtower.db.encrypting", dbencrypt.ErrCopyDamaged))},
		{"restore_busy", 6, restoreReturning(none, dbencrypt.ErrBusy)},
		{"restore_daemon_running", 3, func(t *testing.T) { stubDaemonRunningForCompact(t, true) }},
		{"restore_refused_under_agent", 1, func(t *testing.T) { t.Setenv("CLAUDECODE", "1") }},
		{"restore_key_works", 1, restoreReturning(none, fmt.Errorf("%w: watchtower.db", dbencrypt.ErrKeyWorks))},
		{"restore_key_works_after_set_aside", 1, restoreReturning(dbencrypt.RestoreResult{Files: []string{"agentlog.db"},
			SetAside: []string{"agentlog.db.unreadable-20261212T100000Z"}}, fmt.Errorf("%w: watchtower.db", dbencrypt.ErrKeyWorks))},
		{"restore_key_unavailable", 1, restoreReturning(none, fmt.Errorf("%w: %w", dbencrypt.ErrKeyUnavailable, dbkey.ErrLocked))},
		{"restore_in_use", 5, restoreReturning(none, dbencrypt.ErrInUse)},
		{"restore_orphan_temp", 1, restoreReturning(none,
			fmt.Errorf("%w: agentlog.db.encrypting is plaintext and agentlog.db is missing or empty", dbencrypt.ErrOrphanTemp))},
		{"restore_failed", 1, restoreReturning(none, errors.New("dbencrypt: restore: swap watchtower.db: operation not permitted"))},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			w := swappedWorkspace(t, true)
			r.setup(t)
			code, stdout, stderr := runRestoreCLI(t, "--json")
			require.Equal(t, r.wantCode, code, "stdout %q stderr %q", stdout, stderr)
			assertGolden(t, dbEncryptAnswersDir, r.name, lastLineOf(stdout), w)
		})
	}
}

// currentDBPath is the workspace database flagConfig names.
func currentDBPath(t *testing.T) string {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	return cfg.DBPath()
}

// TestRunSyncDaemon_LogsWhenEncryptionDue (O13 (a)): the daemon's start logs
// one line when the step is due, whatever kind of key the store makes; none
// when not due or with no store.
func TestRunSyncDaemon_LogsWhenEncryptionDue(t *testing.T) {
	setDaemonGOOS(t, "darwin")
	logOnce := func(t *testing.T, dir string, store *dbkey.Store) string {
		t.Helper()
		var buf bytes.Buffer
		logEncryptionDue(log.New(&buf, "", 0), dir, store)
		return buf.String()
	}
	t.Run("due on a mac store", func(t *testing.T) {
		w, kc := encryptWorkspace(t)
		assert.Equal(t, encryptionDueLogLine+"\n", logOnce(t, w.dir, dbkey.NewStore(kc)))
	})
	t.Run("not due", func(t *testing.T) {
		w := newKeyWorkspace(t)
		kc := w.macWorkspace(t)
		withTestKeyStore(t, dbkey.NewStore(kc))
		assert.Empty(t, logOnce(t, w.dir, dbkey.NewStore(kc)))
	})
	t.Run("no store", func(t *testing.T) {
		w, _ := encryptWorkspace(t)
		assert.Empty(t, logOnce(t, w.dir, nil))
	})
	t.Run("capability check fails", func(t *testing.T) {
		w, kc := encryptWorkspace(t)
		kc.Fail("AccessGroup", errors.New("keychain unavailable"))
		got := logOnce(t, w.dir, dbkey.NewStore(kc))
		assert.Equal(t, 1, strings.Count(got, "\n"), "one line: %q", got)
		assert.Contains(t, got, "keychain unavailable")
	})
}

// TestLogEncryptionDueForADevKey: a dev build on a Mac logs the same line
// until the database is encrypted. On Linux the daemon's start encrypts and
// logs its own lines, so this one, which names the app, stays out.
func TestLogEncryptionDueForADevKey(t *testing.T) {
	noKeychain := func() *dbkey.Store { return dbkey.NewStore(nil) }
	for name, tc := range map[string]struct {
		goos  string
		store func() *dbkey.Store
		want  string
	}{
		"darwin, no keychain":    {"darwin", noKeychain, encryptionDueLogLine + "\n"},
		"darwin, no entitlement": {"darwin", devKeyStore, encryptionDueLogLine + "\n"},
		"linux":                  {"linux", noKeychain, ""},
	} {
		t.Run(name, func(t *testing.T) {
			setDaemonGOOS(t, tc.goos)
			store := tc.store
			w, _ := encryptWorkspace(t)
			withTestKeyStore(t, store())
			var buf bytes.Buffer
			logger := log.New(&buf, "", 0)
			logEncryptionDue(logger, w.dir, store())
			assert.Equal(t, tc.want, buf.String())

			code, stdout, stderr := runDBEncryptCLI(t, "--json")
			require.Equal(t, 0, code, "stdout %q, stderr %q", stdout, stderr)
			buf.Reset()
			logEncryptionDue(logger, w.dir, store())
			assert.Empty(t, buf.String(), "encrypted: nothing is due")
		})
	}
}

// TestDBEncrypt_NoKeyStore: a process with no key store encrypts nothing; it
// must never make a key of its own.
func TestDBEncrypt_NoKeyStore(t *testing.T) {
	w, _ := encryptWorkspace(t)
	withTestKeyStore(t, nil)
	code, _, _ := runDBEncryptCLI(t, "--json")
	assert.NotEqual(t, 0, code)
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.SidecarFile))
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.DevKeyFile))
	state, err := dbfile.Classify(w.dbPath)
	require.NoError(t, err)
	assert.Equal(t, dbfile.Plaintext, state)
}

// TestDBEncrypt_DiskSentence: spec §6.5's disk notice, with the sizes the
// run's ErrDisk carries; without them, the plain sentence.
func TestDBEncrypt_DiskSentence(t *testing.T) {
	err := fmt.Errorf("%w: it needs 2155872256 bytes, 1048576 available", dbencrypt.ErrDisk)
	assert.Equal(t, "Watchtower could not encrypt its database: it needs 2.2 GB free, 1.0 MB available.",
		encryptResultSentence(dbencrypt.Result{Skipped: "disk"}, err))
	assert.Equal(t, encryptSentenceDisk,
		encryptResultSentence(dbencrypt.Result{Skipped: "disk"}, fmt.Errorf("%w: database or disk is full", dbencrypt.ErrDisk)))
	assert.Equal(t, encryptSentenceDisk, encryptResultSentence(dbencrypt.Result{Skipped: "disk"}, nil))
}

// TestDBEncryptRestore_SentenceNamesWhatWasSetAside: the set-aside list can
// hold key files too; the sentence never calls them all the encrypted file.
func TestDBEncryptRestore_SentenceNamesWhatWasSetAside(t *testing.T) {
	msg := restoredSentence(dbencrypt.RestoreResult{Restored: true, Files: []string{"watchtower.db"},
		SetAside: []string{"watchtower.db.unreadable-20261212T100000Z", "dbkey.json.unreadable-20261212T100000Z"}})
	assert.Equal(t, "Restored the unencrypted copy of watchtower.db. Set aside, never deleted: "+
		"watchtower.db.unreadable-20261212T100000Z, dbkey.json.unreadable-20261212T100000Z. "+
		"Encryption is not tried again until the next update.", msg)
	assert.NotContains(t, msg, "encrypted file is kept")
}

// TestRunSyncDaemon_CallsLogEncryptionDue pins O13 (a)'s wiring: the
// daemon's start calls logEncryptionDue with its logger and the process's
// key store. runSyncDaemon cannot run in a test, so its body is parsed with
// comments discarded (the TestRunSyncDaemon_CallsTheJiraFeatureKeyMigration
// precedent): a commented-out or moved call reads as missing.
func TestRunSyncDaemon_CallsLogEncryptionDue(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)
	var calls int
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "logEncryptionDue" || len(call.Args) != 3 {
				return true
			}
			logger, _ := call.Args[0].(*ast.Ident)
			store, _ := call.Args[2].(*ast.CallExpr)
			if logger != nil && logger.Name == "logger" && store != nil {
				if id, ok := store.Fun.(*ast.Ident); ok && id.Name == "keyStore" {
					calls++
				}
			}
			return true
		})
	}
	assert.Equal(t, 1, calls, "runSyncDaemon must call logEncryptionDue(logger, <dir>, keyStore()) once")
}

// TestEncryptExitCodes_Golden pins encryptExitCodes to
// testdata/dbencrypt/exit_codes.json (its own directory: every top-level
// testdata/*.json is a Claude hook fixture), which the Desktop's
// DatabaseEncryptionStepTests reads as its exit table (run with -update
// after a table change).
func TestEncryptExitCodes_Golden(t *testing.T) {
	got, err := json.MarshalIndent(encryptExitCodes, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')

	file := filepath.Join("testdata", "dbencrypt", "exit_codes.json")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(file, got, 0o644))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "run with -update to write the golden")
	assert.Equal(t, string(want), string(got), "the exit table golden is stale: run with -update")
}
