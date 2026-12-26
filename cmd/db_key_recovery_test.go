package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

var recoveryPhraseShape = regexp.MustCompile(`^[A-Z2-7]{4}(-[A-Z2-7]{4}){5}$`)

// recoveryAnswersDir holds one golden line per `db key recovery … --json`
// answer, which the Desktop and the phone decode (Tasks 14, 15). Rewritten
// with -update.
var recoveryAnswersDir = filepath.Join("testdata", "recovery_answers")

// recoveryVerbs are the commands a recovery run may set flags on.
var recoveryVerbs = []*cobra.Command{dbKeyRecoveryCreateCmd, dbKeyRecoveryUnlockCmd, dbKeyRecoveryForgetCmd}

// runRecovery runs `db key recovery <args>` through Execute with stdin in.
func runRecovery(t *testing.T, in io.Reader, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	if in == nil {
		in = strings.NewReader("")
	}
	return execKeyCLIIn(t, recoveryVerbs, in, append([]string{"db", "key", "recovery"}, args...)...)
}

// recoveryWS is a key workspace with an encrypted watchtower.db under a mac
// key on kc, with a store on kc installed.
type recoveryWS struct {
	keyWorkspace
	kc *dbkeytest.FakeKeychain
}

func newRecoveryWS(t *testing.T) recoveryWS {
	t.Helper()
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	withTestKeyStore(t, dbkey.NewStore(kc))
	return recoveryWS{keyWorkspace: w, kc: kc}
}

// create runs `create --json` and returns the phrase.
func (r recoveryWS) create(t *testing.T) string {
	t.Helper()
	code, stdout, stderr := runRecovery(t, nil, "create", "--json")
	require.Equal(t, 0, code, "stderr %q", stderr)
	line := lastStartFreshLine(t, stdout)
	phrase, _ := line["phrase"].(string)
	require.Regexp(t, recoveryPhraseShape, phrase)
	return phrase
}

// moveToNewMac wipes the Keychain and installs a new store on it (a new
// process on the new Mac: nothing cached).
func (r recoveryWS) moveToNewMac(t *testing.T) {
	t.Helper()
	r.kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(r.kc))
}

// unlock runs `unlock --phrase-stdin --json` with phrase on stdin.
func (r recoveryWS) unlock(t *testing.T, phrase string) (code int, stdout, stderr string) {
	t.Helper()
	return runRecovery(t, strings.NewReader(phrase+"\n"), "unlock", "--phrase-stdin", "--json")
}

func otherPhrase(t *testing.T) string {
	t.Helper()
	p, err := dbkey.NewPhrase(rand.Reader)
	require.NoError(t, err)
	return string(p)
}

// lastLineOf is stdout's last line.
func lastLineOf(stdout string) string {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	return lines[len(lines)-1]
}

func TestDBKeyRecovery_RefusedUnderAgent(t *testing.T) {
	for _, verb := range []string{"create", "unlock", "forget"} {
		t.Run(verb, func(t *testing.T) {
			r := newRecoveryWS(t)
			phrase := r.create(t)
			before := dirContents(t, r.dir)
			t.Setenv("CLAUDECODE", "1")
			args := []string{verb, "--json"}
			if verb == "unlock" {
				args = append(args, "--phrase-stdin")
			}
			in := &recordingReader{r: strings.NewReader(phrase + "\n")}
			code, stdout, stderr := runRecovery(t, in, args...)
			assert.Equal(t, 1, code)
			line := lastStartFreshLine(t, stdout)
			assert.Equal(t, "refused_under_agent", line["error"])
			assert.Contains(t, line["message"], "under an AI agent (CLAUDECODE is set)")
			assert.Contains(t, stderr, "under an AI agent")
			assert.Zero(t, in.reads, "nothing read from stdin")
			assert.Equal(t, before, dirContents(t, r.dir))
		})
	}
}

// recordingReader counts the reads made on it.
type recordingReader struct {
	r     io.Reader
	reads int
}

func (r *recordingReader) Read(p []byte) (int, error) {
	r.reads++
	return r.r.Read(p)
}

func TestDBKeyRecovery_UnlockReadsStdinOnly(t *testing.T) {
	// No verb has a flag that takes a value: the phrase is never on argv.
	for _, c := range recoveryVerbs {
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			assert.Equal(t, "bool", f.Value.Type(), "%s --%s takes a value", c.Name(), f.Name)
		})
	}
	require.NotNil(t, dbKeyRecoveryUnlockCmd.LocalFlags().Lookup("phrase-stdin"))

	t.Run("phrase-stdin", func(t *testing.T) {
		r := newRecoveryWS(t)
		phrase := r.create(t)
		r.moveToNewMac(t)
		code, stdout, stderr := r.unlock(t, strings.ToLower(phrase))
		require.Equal(t, 0, code, "stderr %q", stderr)
		assert.JSONEq(t, `{"ok":true,"already_unlocked":false}`, lastLineOf(stdout))
	})
	t.Run("CRLF line", func(t *testing.T) {
		r := newRecoveryWS(t)
		phrase := r.create(t)
		r.moveToNewMac(t)
		code, _, stderr := runRecovery(t, strings.NewReader(phrase+"\r\n"), "unlock", "--phrase-stdin")
		require.Equal(t, 0, code, "stderr %q", stderr)
	})
	t.Run("no terminal and no flag", func(t *testing.T) {
		r := newRecoveryWS(t)
		phrase := r.create(t)
		r.moveToNewMac(t)
		before := dirContents(t, r.dir)
		in := &recordingReader{r: strings.NewReader(phrase + "\n")}
		code, stdout, stderr := runRecovery(t, in, "unlock", "--json")
		assert.Equal(t, 1, code)
		assert.Equal(t, "no_terminal", lastStartFreshLine(t, stdout)["error"])
		assert.Contains(t, stderr, recoverySentenceNoTerminal)
		assert.Zero(t, in.reads)
		assert.Equal(t, before, dirContents(t, r.dir))
	})
	t.Run("a long line is not a phrase", func(t *testing.T) {
		r := newRecoveryWS(t)
		r.create(t)
		r.moveToNewMac(t)
		code, stdout, _ := r.unlock(t, strings.Repeat("A", maxPhraseInput+1))
		assert.Equal(t, 1, code)
		assert.Equal(t, "not_a_phrase", lastStartFreshLine(t, stdout)["error"])
	})
}

func TestDBKeyRecovery_ChecksFileBeforePrompt(t *testing.T) {
	cases := map[string]func(t *testing.T, r recoveryWS){
		"recovery_missing": func(*testing.T, recoveryWS) {},
		"recovery_corrupt": func(t *testing.T, r recoveryWS) {
			require.NoError(t, os.WriteFile(filepath.Join(r.dir, dbkey.RecoveryFile), []byte("{"), 0o600))
		},
		"other_key": func(t *testing.T, r recoveryWS) {
			r.create(t)
			path := filepath.Join(r.dir, dbkey.RecoveryFile)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var m map[string]any
			require.NoError(t, json.Unmarshal(data, &m))
			m["key_id"] = "fedcba9876543210fedcba9876543210"
			data, err = json.Marshal(m)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, data, 0o600))
		},
	}
	for code, setup := range cases {
		t.Run(code, func(t *testing.T) {
			r := newRecoveryWS(t)
			setup(t, r)
			r.moveToNewMac(t)
			in := &recordingReader{r: strings.NewReader("ABCD-EFGH-IJKL-MNOP-QRST-UVWX\n")}
			exit, stdout, _ := runRecovery(t, in, "unlock", "--phrase-stdin", "--json")
			assert.Equal(t, 1, exit)
			assert.Equal(t, code, lastStartFreshLine(t, stdout)["error"])
			assert.Zero(t, in.reads, "the phrase was read before the file was checked")
		})
	}
	t.Run("already unlocked reads nothing", func(t *testing.T) {
		r := newRecoveryWS(t)
		r.create(t)
		in := &recordingReader{r: strings.NewReader("x\n")}
		exit, stdout, _ := runRecovery(t, in, "unlock", "--phrase-stdin", "--json")
		assert.Equal(t, 0, exit)
		assert.JSONEq(t, `{"ok":true,"already_unlocked":true}`, lastLineOf(stdout))
		assert.Zero(t, in.reads)
	})
}

func TestDBKeyRecovery_PhraseNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevFlags := log.Writer(), log.Flags()
	prevSlog := slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		log.SetOutput(prevLog)
		log.SetFlags(prevFlags)
		slog.SetDefault(prevSlog)
	})

	r := newRecoveryWS(t)
	code, createOut, createErr := runRecovery(t, nil, "create")
	require.Equal(t, 0, code, "stderr %q", createErr)
	phrase := strings.SplitN(createOut, "\n", 2)[0]
	require.Regexp(t, recoveryPhraseShape, phrase)
	assert.Contains(t, createOut, recoveryCreatedText)

	r.moveToNewMac(t)
	wrong := otherPhrase(t)
	code, wrongOut, wrongErr := r.unlock(t, wrong)
	require.Equal(t, 1, code)
	assert.Equal(t, "wrong_phrase", lastStartFreshLine(t, wrongOut)["error"])
	code, okOut, okErr := runRecovery(t, strings.NewReader(phrase+"\n"), "unlock", "--phrase-stdin")
	require.Equal(t, 0, code, "stderr %q", okErr)
	assert.Contains(t, okOut, recoveryUnlockedText)

	forms := func(p string) []string {
		norm := strings.ReplaceAll(p, "-", "")
		return []string{p, norm, strings.ToLower(p), strings.ToLower(norm)}
	}
	elsewhere := map[string]string{
		"logs": logs.String(), "create stderr": createErr,
		"wrong unlock stdout": wrongOut, "wrong unlock stderr": wrongErr,
		"unlock stdout": okOut, "unlock stderr": okErr,
	}
	for where, text := range elsewhere {
		for _, s := range append(forms(phrase), forms(wrong)...) {
			assert.NotContains(t, text, s, "a phrase in %s", where)
		}
	}
	// No file Watchtower wrote under HOME holds it either.
	require.NoError(t, filepath.WalkDir(r.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // G122: a read-only scan of the test's own temp HOME
		if err != nil {
			return err
		}
		for _, s := range append(forms(phrase), forms(wrong)...) {
			assert.NotContains(t, string(data), s, "a phrase in %s", path)
		}
		return nil
	}))
}

func TestDBKeyRecovery_JSONGoldens(t *testing.T) {
	type answer struct {
		name string
		// line produces the --json line; shapeOnly compares keys, order and
		// types (the line holds a phrase and a time).
		line      func(t *testing.T) string
		shapeOnly bool
	}
	cliLine := func(setup func(t *testing.T) (in io.Reader, args []string), wantCode int) func(t *testing.T) string {
		return func(t *testing.T) string {
			in, args := setup(t)
			code, stdout, stderr := runRecovery(t, in, args...)
			require.Equal(t, wantCode, code, "stdout %q stderr %q", stdout, stderr)
			return lastLineOf(stdout)
		}
	}
	movedWith := func(t *testing.T, edit func(t *testing.T, r recoveryWS) string) (io.Reader, []string) {
		r := newRecoveryWS(t)
		phrase := r.create(t)
		r.moveToNewMac(t)
		if edit != nil {
			phrase = edit(t, r)
		}
		return strings.NewReader(phrase + "\n"), []string{"unlock", "--phrase-stdin", "--json"}
	}
	createOn := func(t *testing.T, setup func(t *testing.T, w keyWorkspace)) (io.Reader, []string) {
		w := newKeyWorkspace(t)
		setup(t, w)
		return nil, []string{"create", "--json"}
	}
	direct := func(err error) func(t *testing.T) string {
		return func(t *testing.T) string {
			var out bytes.Buffer
			prev := dbKeyRecoveryFlagJSON
			dbKeyRecoveryFlagJSON = true
			defer func() { dbKeyRecoveryFlagJSON = prev }()
			require.Error(t, recoveryFail(&out, err, t.TempDir()))
			return lastLineOf(out.String())
		}
	}
	answers := []answer{
		{name: "create", shapeOnly: true, line: cliLine(func(t *testing.T) (io.Reader, []string) {
			newRecoveryWS(t)
			return nil, []string{"create", "--json"}
		}, 0)},
		{name: "unlock", line: cliLine(func(t *testing.T) (io.Reader, []string) { return movedWith(t, nil) }, 0)},
		{name: "unlock_already", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			r := newRecoveryWS(t)
			r.create(t)
			return strings.NewReader("x\n"), []string{"unlock", "--phrase-stdin", "--json"}
		}, 0)},
		{name: "forget", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			newRecoveryWS(t).create(t)
			return nil, []string{"forget", "--json"}
		}, 0)},
		{name: "forget_absent", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			newRecoveryWS(t)
			return nil, []string{"forget", "--json"}
		}, 0)},
		{name: "not_a_phrase", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return movedWith(t, func(*testing.T, recoveryWS) string { return "hello" })
		}, 1)},
		{name: "wrong_phrase", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return movedWith(t, func(t *testing.T, _ recoveryWS) string { return otherPhrase(t) })
		}, 1)},
		{name: "recovery_missing", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return movedWith(t, func(t *testing.T, r recoveryWS) string {
				require.NoError(t, os.Remove(filepath.Join(r.dir, dbkey.RecoveryFile)))
				return "x"
			})
		}, 1)},
		{name: "recovery_corrupt", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return movedWith(t, func(t *testing.T, r recoveryWS) string {
				require.NoError(t, os.WriteFile(filepath.Join(r.dir, dbkey.RecoveryFile), []byte("{}"), 0o600))
				return "x"
			})
		}, 1)},
		{name: "other_key", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return movedWith(t, func(t *testing.T, r recoveryWS) string {
				sc, err := dbkey.ReadSidecar(r.dir)
				require.NoError(t, err)
				sc.KeyID = "fedcba9876543210fedcba9876543210"
				data, err := json.Marshal(sc)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(r.dir, dbkey.SidecarFile), data, 0o600))
				return "x"
			})
		}, 1)},
		{name: "not_needed_dev", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return createOn(t, func(t *testing.T, w keyWorkspace) {
				w.writeEncrypted(t, devKeyStore(), "watchtower.db")
				withTestKeyStore(t, devKeyStore())
			})
		}, 1)},
		{name: "not_needed_plaintext", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return createOn(t, func(t *testing.T, w keyWorkspace) {
				w.writePlaintext(t)
				withTestKeyStore(t, dbkey.NewStore(newFakeKeychain()))
			})
		}, 1)},
		{name: "key_missing", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return createOn(t, func(t *testing.T, w keyWorkspace) {
				kc := w.macWorkspace(t)
				kc.Wipe()
				withTestKeyStore(t, dbkey.NewStore(kc))
			})
		}, 1)},
		{name: "locked", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return createOn(t, func(t *testing.T, w keyWorkspace) {
				kc := w.macWorkspace(t)
				kc.Fail("GetWrapped", dbkey.ErrLocked)
				withTestKeyStore(t, dbkey.NewStore(kc))
			})
		}, 1)},
		{name: "no_entitlement", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return createOn(t, func(t *testing.T, w keyWorkspace) {
				w.macWorkspace(t)
				withTestKeyStore(t, devKeyStore())
			})
		}, 1)},
		{name: "keychain", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			return createOn(t, func(t *testing.T, w keyWorkspace) {
				kc := w.macWorkspace(t)
				kc.Fail("GetWrapped", &dbkey.OSStatusError{Op: "get", Status: -26276})
				withTestKeyStore(t, dbkey.NewStore(kc))
			})
		}, 1)},
		{name: "refused_under_agent", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			newRecoveryWS(t)
			t.Setenv("CLAUDECODE", "1")
			return nil, []string{"create", "--json"}
		}, 1)},
		{name: "no_terminal", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			_, _ = movedWith(t, nil)
			return strings.NewReader(""), []string{"unlock", "--json"}
		}, 1)},
		{name: "failed", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			stubVerifyRecoveredKey(t, errors.New("database is locked"))
			return movedWith(t, nil)
		}, 1)},
		{name: "wrong_key", line: cliLine(func(t *testing.T) (io.Reader, []string) {
			// The key loads, but watchtower.db is another key's database.
			r := newRecoveryWS(t)
			r.create(t)
			replaceWithOtherKeyDB(t, r.dbPath)
			return strings.NewReader("x\n"), []string{"unlock", "--phrase-stdin", "--json"}
		}, 1)},
		{name: "sidecar_corrupt", line: direct(dbkey.ErrSidecarCorrupt)},
		{name: "key_file_exposed", line: direct(dbkey.ErrKeyFileExposed)},
		{name: "busy", line: direct(dbkey.ErrCreateBusy)},
		{name: "no_key_source", line: direct(db.ErrNoKeySource)},
	}
	for _, a := range answers {
		t.Run(a.name, func(t *testing.T) {
			got := a.line(t)
			path := filepath.Join(recoveryAnswersDir, a.name+".json")
			if *updateSessionReportGolden {
				if a.shapeOnly {
					got = goldenCreateLine(t, got)
				}
				require.NoError(t, os.MkdirAll(recoveryAnswersDir, 0o755))
				require.NoError(t, os.WriteFile(path, []byte(got+"\n"), 0o644))
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err, "golden %s (rewrite with -update)", path)
			want := strings.TrimSpace(string(data))
			if a.shapeOnly {
				assert.Equal(t, jsonShape(t, want), jsonShape(t, got))
				return
			}
			assert.Equal(t, want, got)
		})
	}
}

// replaceWithOtherKeyDB replaces dbPath by a database under another key.
func replaceWithOtherKeyDB(t *testing.T, dbPath string) {
	t.Helper()
	other := t.TempDir()
	writeEncryptedIn(t, other, dbkey.NewStore(newFakeKeychain()), "watchtower.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(dbPath + suffix)
		data, err := os.ReadFile(filepath.Join(other, "watchtower.db"+suffix))
		if err == nil {
			require.NoError(t, os.WriteFile(dbPath+suffix, data, 0o600))
		}
	}
}

// TestDBKeyRecovery_PrecheckWrongKey: a key that loads but does not open
// watchtower.db answers wrong_key before any phrase is read, never "already
// unlocked", and writes nothing.
func TestDBKeyRecovery_PrecheckWrongKey(t *testing.T) {
	r := newRecoveryWS(t)
	r.create(t)
	replaceWithOtherKeyDB(t, r.dbPath)
	before, calls := dirContents(t, r.dir), len(r.kc.Calls())
	code, stdout, stderr := runRecovery(t, strings.NewReader(""), "unlock", "--json")
	assert.Equal(t, 1, code)
	line := lastStartFreshLine(t, stdout)
	assert.Equal(t, "wrong_key", line["error"], "stderr %q", stderr)
	assert.NotContains(t, line["message"], "recovery unlock")
	assert.Equal(t, before, dirContents(t, r.dir), "nothing written")
	for _, call := range r.kc.Calls()[calls:] {
		for _, write := range []string{"CreateSEKey", "AddWrapped", "DeleteSEKey", "DeleteWrapped"} {
			assert.False(t, strings.HasPrefix(call, write), "Keychain write %s", call)
		}
	}
}

// stubVerifyRecoveredKey makes the unlock's key check fail with err until
// the test ends.
func stubVerifyRecoveredKey(t *testing.T, err error) {
	t.Helper()
	prev := verifyRecoveredKey
	verifyRecoveredKey = func(string, []byte) error { return err }
	t.Cleanup(func() { verifyRecoveredKey = prev })
}

// TestDBKeyRecovery_VerifyFailures: only a key that does not open
// watchtower.db is other_key; I/O, busy or a missing database answer failed
// (never a sentence that leads to Start fresh), and nothing is written.
func TestDBKeyRecovery_VerifyFailures(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, r recoveryWS)
		code  string
	}{
		"wrong key": {func(t *testing.T, r recoveryWS) {
			replaceWithOtherKeyDB(t, r.dbPath)
		}, "other_key"},
		"busy": {func(t *testing.T, _ recoveryWS) {
			stubVerifyRecoveredKey(t, errors.New("database is locked"))
		}, "failed"},
		"no watchtower.db": {func(t *testing.T, r recoveryWS) {
			for _, suffix := range []string{"", "-wal", "-shm"} {
				require.NoError(t, os.RemoveAll(r.dbPath+suffix))
			}
		}, "failed"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRecoveryWS(t)
			phrase := r.create(t)
			r.moveToNewMac(t)
			c.setup(t, r)
			before, calls := dirContents(t, r.dir), len(r.kc.Calls())
			code, stdout, stderr := r.unlock(t, phrase)
			assert.Equal(t, 1, code)
			line := lastStartFreshLine(t, stdout)
			assert.Equal(t, c.code, line["error"], "stderr %q", stderr)
			if c.code == "failed" {
				assert.NotContains(t, line["message"], "start fresh")
				assert.NotContains(t, line["message"], "different Watchtower database")
			}
			assert.Equal(t, before, dirContents(t, r.dir), "nothing written")
			for _, call := range r.kc.Calls()[calls:] {
				for _, write := range []string{"CreateSEKey", "AddWrapped", "DeleteSEKey", "DeleteWrapped"} {
					assert.False(t, strings.HasPrefix(call, write), "Keychain write %s", call)
				}
			}
		})
	}
}

// goldenCreateLine is a create line with fixed sample values, so the golden
// does not change on every -update.
func goldenCreateLine(t *testing.T, line string) string {
	t.Helper()
	var l recoveryCreateLine
	require.NoError(t, json.Unmarshal([]byte(line), &l))
	l.Phrase, l.CreatedAt = "ABCD-EFGH-IJKL-MNOP-QRST-UVWX", "2026-12-12T10:00:00Z"
	data, err := json.Marshal(l)
	require.NoError(t, err)
	return string(data)
}

// jsonShape is an object's keys in order with their JSON types.
func jsonShape(t *testing.T, line string) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(line))
	tok, err := dec.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('{'), tok)
	var shape []string
	for dec.More() {
		key, err := dec.Token()
		require.NoError(t, err)
		var v any
		require.NoError(t, dec.Decode(&v))
		kind := "null"
		switch v.(type) {
		case bool:
			kind = "bool"
		case string:
			kind = "string"
		case float64:
			kind = "number"
		}
		shape = append(shape, key.(string)+":"+kind)
	}
	return shape
}

// TestDBKeyRecovery_UnlockEndToEnd: workspace init makes an encrypted
// database under a mac key, create seals it, the Keychain is wiped (a new
// Mac), and unlock with the phrase lets the database open with its rows.
func TestDBKeyRecovery_UnlockEndToEnd(t *testing.T) {
	for _, name := range agentEnvMarkers {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
	home, configPath := workspaceInitHome(t)
	dir := filepath.Join(home, ".local", "share", "watchtower", "default")
	dbPath := filepath.Join(dir, "watchtower.db")
	db.LeaveTestFileUnseeded(dbPath)
	db.LeaveTestFileUnseeded(filepath.Join(dir, "agentlog.db"))
	kc := newFakeKeychain()
	withTestKeyStore(t, dbkey.NewStore(kc))

	_, _, err := runRootCmd(t, []*cobra.Command{workspaceInitCmd}, "workspace", "init", "--json", "--config", configPath)
	require.NoError(t, err)
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	require.True(t, d.Keyed())
	_, err = d.ExecContext(context.Background(), `CREATE TABLE recovery_probe (v TEXT); INSERT INTO recovery_probe VALUES ('moved')`)
	require.NoError(t, err)
	require.NoError(t, d.Close())

	code, stdout, stderr := runRecovery(t, nil, "create", "--json")
	require.Equal(t, 0, code, "stderr %q", stderr)
	phrase, _ := lastStartFreshLine(t, stdout)["phrase"].(string)
	require.Regexp(t, recoveryPhraseShape, phrase)

	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	_, err = db.OpenExisting(dbPath, 0)
	require.ErrorIs(t, err, dbkey.ErrKeyMissing, "the new Mac has no key")

	code, stdout, stderr = runRecovery(t, strings.NewReader(phrase+"\n"), "unlock", "--phrase-stdin", "--json")
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	assert.JSONEq(t, `{"ok":true,"already_unlocked":false}`, lastLineOf(stdout))

	d, err = db.OpenExisting(dbPath, 0)
	require.NoError(t, err)
	defer d.Close()
	var v string
	require.NoError(t, d.QueryRowContext(context.Background(), `SELECT v FROM recovery_probe`).Scan(&v))
	assert.Equal(t, "moved", v)
	sc, err := dbkey.ReadSidecar(dir)
	require.NoError(t, err)
	assert.NotEmpty(t, sc.RestoredAt)
	assert.FileExists(t, filepath.Join(dir, dbkey.RecoveryFile), "the recovery file stays")
}

// statusRecoveryUnreadableGolden is `db key status --json` with a recovery
// file that exists but cannot be read, its key id and creation time
// replaced by placeholders. Rewritten with -update.
var statusRecoveryUnreadableGolden = filepath.Join("testdata", "dbkey", "status_recovery_unreadable.json")

// TestDBKeyStatus_JSONRecoveryUnreadable: a recovery file that cannot be read
// reports recovery "unreadable" (spec §8.1 Stage 3 additions, O16 m10) and
// the text line "couldn't read the recovery file", never "damaged".
func TestDBKeyStatus_JSONRecoveryUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000-mode file")
	}
	r := newRecoveryWS(t)
	r.create(t)
	recoveryPath := filepath.Join(r.dir, dbkey.RecoveryFile)
	require.NoError(t, os.Chmod(recoveryPath, 0))
	t.Cleanup(func() { _ = os.Chmod(recoveryPath, 0o600) })

	assert.Contains(t, runDBKeyStatusCLI(t, false), "Recovery phrase: couldn't read the recovery file\n")
	out := strings.TrimSpace(runDBKeyStatusCLI(t, true))
	sc, err := dbkey.ReadSidecar(r.dir)
	require.NoError(t, err)
	got := strings.NewReplacer(sc.KeyID, "<key_id>", sc.CreatedAt, "<created_at>").Replace(out)
	if *updateSessionReportGolden {
		require.NoError(t, os.MkdirAll(filepath.Dir(statusRecoveryUnreadableGolden), 0o755))
		require.NoError(t, os.WriteFile(statusRecoveryUnreadableGolden, []byte(got+"\n"), 0o644))
	}
	want, err := os.ReadFile(statusRecoveryUnreadableGolden)
	require.NoError(t, err, "golden %s (rewrite with -update)", statusRecoveryUnreadableGolden)
	assert.Equal(t, strings.TrimSpace(string(want)), got)
	assert.Equal(t, "unreadable", decodeKeyStatus(t, out).Recovery)
}

func TestDBKeyStatus_RecoveryLines(t *testing.T) {
	today := time.Now().UTC().Format(time.DateOnly)
	r := newRecoveryWS(t)
	assert.Contains(t, runDBKeyStatusCLI(t, false), "Recovery phrase: not set up\n")
	st := decodeKeyStatus(t, runDBKeyStatusCLI(t, true))
	assert.Equal(t, "absent", st.Recovery)
	assert.Empty(t, st.RecoveryCreatedAt)
	assert.Empty(t, st.RestoredAt)
	assert.Contains(t, runDBKeyStatusCLI(t, true), `"restored_at":""`, "the key is always there")

	phrase := r.create(t)
	assert.Contains(t, runDBKeyStatusCLI(t, false), "Recovery phrase: set up "+today+"\n")
	st = decodeKeyStatus(t, runDBKeyStatusCLI(t, true))
	assert.Equal(t, "ready", st.Recovery)
	assert.NotEmpty(t, st.RecoveryCreatedAt)

	r.moveToNewMac(t)
	code, _, stderr := r.unlock(t, phrase)
	require.Equal(t, 0, code, "stderr %q", stderr)
	text := runDBKeyStatusCLI(t, false)
	assert.Contains(t, text, ", restored on this Mac "+today+" from a recovery phrase\n")
	st = decodeKeyStatus(t, runDBKeyStatusCLI(t, true))
	assert.NotEmpty(t, st.RestoredAt)
	for _, out := range []string{text, runDBKeyStatusCLI(t, true)} {
		assert.NotContains(t, out, phrase)
		assert.NotContains(t, out, strings.ReplaceAll(phrase, "-", ""))
	}

	recoveryPath := filepath.Join(r.dir, dbkey.RecoveryFile)
	good, err := os.ReadFile(recoveryPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(recoveryPath, []byte("{"), 0o600))
	assert.Contains(t, runDBKeyStatusCLI(t, false), "Recovery phrase: damaged\n")
	assert.Equal(t, "corrupt", decodeKeyStatus(t, runDBKeyStatusCLI(t, true)).Recovery)

	var m map[string]any
	require.NoError(t, json.Unmarshal(good, &m))
	m["key_id"] = "fedcba9876543210fedcba9876543210"
	other, err := json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(recoveryPath, other, 0o600))
	assert.Contains(t, runDBKeyStatusCLI(t, false), "Recovery phrase: belongs to another database\n")
	assert.Equal(t, "other_key", decodeKeyStatus(t, runDBKeyStatusCLI(t, true)).Recovery)

	// A dev workspace shows no recovery line.
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, devKeyStore())
	assert.NotContains(t, runDBKeyStatusCLI(t, false), "Recovery phrase")
}
