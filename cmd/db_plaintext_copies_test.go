package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var plaintextCopiesAnswersDir = filepath.Join("testdata", "plaintext_copies_answers")

// writeSQLiteCopy writes name in dir as a file with SQLite's header and
// size bytes in all.
func writeSQLiteCopy(t *testing.T, dir, name string, size int) {
	t.Helper()
	data := make([]byte, size)
	copy(data, "SQLite format 3\x00")
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
}

// runPlaintextCopies runs `db plaintext-copies args…` through Execute.
func runPlaintextCopies(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return execKeyCLI(t, []*cobra.Command{dbPlaintextCopiesCmd}, "", append([]string{"db", "plaintext-copies"}, args...)...)
}

func TestDBPlaintextCopies_ListAndDelete(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-2", 8192)
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, "watchtower.db.bak-2-wal"), make([]byte, 100), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, "notes.txt"), []byte("not a database"), 0o600))

	code, stdout, stderr := runPlaintextCopies(t, "--json")
	require.Equal(t, 0, code, stderr)
	assert.JSONEq(t, `{"copies":[{"name":"watchtower.db.bak-1","bytes":4096},{"name":"watchtower.db.bak-2","bytes":8292}]}`, lastLineOf(stdout))

	code, stdout, stderr = runPlaintextCopies(t)
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "watchtower.db.bak-1")
	assert.Contains(t, stdout, "watchtower.db.bak-2")

	code, stdout, stderr = runPlaintextCopies(t, "--delete", "watchtower.db.bak-2", "--json")
	require.Equal(t, 0, code, stderr)
	assert.JSONEq(t, `{"ok":true,"deleted":["watchtower.db.bak-2"]}`, lastLineOf(stdout))
	for _, name := range []string{"watchtower.db.bak-2", "watchtower.db.bak-2-wal"} {
		_, err := os.Lstat(filepath.Join(w.dir, name))
		assert.ErrorIs(t, err, os.ErrNotExist, name)
	}
	for _, name := range []string{"watchtower.db", "watchtower.db.bak-1", "notes.txt"} {
		_, err := os.Lstat(filepath.Join(w.dir, name))
		assert.NoError(t, err, name)
	}

	code, stdout, stderr = runPlaintextCopies(t, "--delete", "watchtower.db.bak-1")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "watchtower.db.bak-1")

	code, stdout, stderr = runPlaintextCopies(t, "--json")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, `{"copies":[]}`, lastLineOf(stdout))
}

// TestDBPlaintextCopies_DeleteRefusedUnderAgent: under each of
// refuseUnderAgent's markers the delete refuses and deletes nothing; the
// list stays open.
func TestDBPlaintextCopies_DeleteRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			w := newKeyWorkspace(t)
			writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)
			before := dirContents(t, w.dir)
			t.Setenv(marker, "1")

			code, stdout, stderr := runPlaintextCopies(t, "--delete", "watchtower.db.bak-1", "--json")
			assert.Equal(t, 1, code)
			var line map[string]any
			require.NoError(t, json.Unmarshal([]byte(lastLineOf(stdout)), &line), stdout)
			assert.Equal(t, false, line["ok"])
			assert.Equal(t, "refused_under_agent", line["error"])
			assert.Contains(t, line["message"], marker+" is set")
			assert.Contains(t, stderr, "under an AI agent")
			assert.Equal(t, before, dirContents(t, w.dir), "nothing deleted")

			code, stdout, _ = runPlaintextCopies(t, "--json")
			assert.Equal(t, 0, code)
			assert.Contains(t, stdout, "watchtower.db.bak-1")
		})
	}
}

// TestDBPlaintextCopies_NotACopySentence: a named file that is not a
// plaintext copy deletes nothing, with spec §9's sentence.
func TestDBPlaintextCopies_NotACopySentence(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, "notes.txt"), []byte("not a database"), 0o600))
	before := dirContents(t, w.dir)

	for _, name := range []string{"notes.txt", "watchtower.db", "../watchtower.db.bak-1", "gone.db"} {
		code, stdout, stderr := runPlaintextCopies(t, "--delete", "watchtower.db.bak-1", name, "--json")
		assert.Equal(t, 1, code, name)
		want := name + " is not a plaintext copy of the database any more; nothing was deleted."
		assert.JSONEq(t, `{"ok":false,"error":"not_a_copy","message":`+jsonString(t, want)+`}`, lastLineOf(stdout), name)
		assert.Contains(t, stderr, want)
		assert.Equal(t, before, dirContents(t, w.dir), "nothing deleted (%s)", name)
	}
}

// TestDBPlaintextCopies_FlagMisuse: names without --delete, or --delete
// without names, exit 1 with nothing deleted.
func TestDBPlaintextCopies_FlagMisuse(t *testing.T) {
	w := newKeyWorkspace(t)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)
	before := dirContents(t, w.dir)
	for _, args := range [][]string{{"watchtower.db.bak-1", "--json"}, {"--delete", "--json"}} {
		code, stdout, _ := runPlaintextCopies(t, args...)
		assert.Equal(t, 1, code, args)
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(lastLineOf(stdout)), &line), stdout)
		assert.Equal(t, "failed", line["error"], args)
	}
	assert.Equal(t, before, dirContents(t, w.dir))
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	require.NoError(t, err)
	return string(b)
}

// TestDBPlaintextCopies_Goldens: each answer's --json line equals its golden
// in testdata/plaintext_copies_answers (the Desktop decodes them); -update
// rewrites them.
func TestDBPlaintextCopies_Goldens(t *testing.T) {
	answers := []struct {
		name     string
		wantCode int
		args     []string
		setup    func(t *testing.T, w keyWorkspace)
	}{
		{"list", 0, nil, func(t *testing.T, w keyWorkspace) {
			writeSQLiteCopy(t, w.dir, "watchtower.db.bak-20260101", 586<<10)
			writeSQLiteCopy(t, w.dir, "watchtower.db.old", 4096)
		}},
		{"list_empty", 0, nil, func(*testing.T, keyWorkspace) {}},
		{"deleted", 0, []string{"--delete", "watchtower.db.bak-20260101", "watchtower.db.old"}, func(t *testing.T, w keyWorkspace) {
			writeSQLiteCopy(t, w.dir, "watchtower.db.bak-20260101", 586<<10)
			writeSQLiteCopy(t, w.dir, "watchtower.db.old", 4096)
		}},
		{"not_a_copy", 1, []string{"--delete", "watchtower.db.old"}, func(t *testing.T, w keyWorkspace) {
			require.NoError(t, os.WriteFile(filepath.Join(w.dir, "watchtower.db.old"), []byte("text"), 0o600))
		}},
		{"refused_under_agent", 1, []string{"--delete", "watchtower.db.old"}, func(t *testing.T, w keyWorkspace) {
			writeSQLiteCopy(t, w.dir, "watchtower.db.old", 4096)
			t.Setenv("CLAUDECODE", "1")
		}},
		{"failed", 1, []string{"--delete", "watchtower.db.old"}, func(t *testing.T, w keyWorkspace) {
			writeSQLiteCopy(t, w.dir, "watchtower.db.old", 4096)
			prev := plaintextCopiesDelete
			t.Cleanup(func() { plaintextCopiesDelete = prev })
			plaintextCopiesDelete = func(string, []string) error {
				return errors.New("dbencrypt: remove watchtower.db.old: operation not permitted")
			}
		}},
	}
	for _, a := range answers {
		t.Run(a.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			w.writePlaintext(t)
			a.setup(t, w)
			code, stdout, stderr := runPlaintextCopies(t, append(a.args, "--json")...)
			require.Equal(t, a.wantCode, code, "stdout %q stderr %q", stdout, stderr)
			got := lastLineOf(stdout)
			assert.NotContains(t, got, w.home, "no local path in a golden")
			path := filepath.Join(plaintextCopiesAnswersDir, a.name+".json")
			if *updateSessionReportGolden {
				require.NoError(t, os.MkdirAll(plaintextCopiesAnswersDir, 0o755))
				require.NoError(t, os.WriteFile(path, []byte(got+"\n"), 0o644))
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err, "golden %s (rewrite with -update)", path)
			assert.Equal(t, strings.TrimSpace(string(data)), got)
		})
	}
}
