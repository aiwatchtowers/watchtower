package db

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sdecWrite matches every statement form that changes or removes a
// session_decisions row (docs/inventory/workbench.md SDEC-02). Case-folded,
// any whitespace between the words, an optional quote around the table.
var sdecWrite = regexp.MustCompile("(?is)(?:\\bUPDATE(?:\\s+OR\\s+\\w+)?|\\bDELETE\\s+FROM|\\bREPLACE\\s+INTO|\\bINSERT\\s+OR\\s+REPLACE\\s+INTO)\\s+" + sdecTable +
	"|\\bINSERT\\s+(?:OR\\s+\\w+\\s+)?INTO\\s+" + sdecTable + "[^;`]*?\\bDO\\s+UPDATE\\b")

// sdecTable is the table with an optional schema qualifier (main., temp.) and
// quote around either part.
const sdecTable = "(?:[\"`\\[]?\\w+[\"`\\]]?\\s*\\.\\s*)?[\"`\\[]?session_decisions\\b"

// SDEC-02: the decisions journal is append-only. No source names an UPDATE,
// DELETE or REPLACE of session_decisions — no file is exempt: the folder
// merge re-keys through mergeTables' generic UPDATE loop and never names the
// table in SQL (its op is pinned by workbenchfolders'
// TestSDEC02_MergeRekeysSessionDecisions). A row leaves the table only with
// its workbench (ON DELETE CASCADE). The migrations are not scanned (a
// rebuild is a migration's business); SQL assembled from parts at run time is
// outside what a text scan sees, so a write is one literal statement.
func TestSDEC02_SessionDecisionsAreAppendOnly(t *testing.T) {
	scanned := 0
	scan := func(root string, keep func(path string) bool) {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "migrations" || d.Name() == ".build" || d.Name() == "node_modules" ||
					d.Name() == "DerivedData" || d.Name() == "SourcePackages" {
					return filepath.SkipDir
				}
				return nil
			}
			if !keep(path) {
				return nil
			}
			src, err := os.ReadFile(path) //nolint:gosec // test reads the repo's own sources
			require.NoError(t, err)
			scanned++
			for _, m := range sdecWrite.FindAllStringIndex(string(src), -1) {
				line := 1 + strings.Count(string(src[:m[0]]), "\n")
				t.Errorf("%s:%d writes session_decisions: the journal is append-only (SDEC-02), a row leaves only "+
					"with its workbench\n%s", path, line, src[m[0]:m[1]])
			}
			return nil
		})
		require.NoError(t, err, root)
	}
	for _, root := range []string{"../../internal", "../../cmd"} {
		scan(root, func(p string) bool {
			return (strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go")) || strings.HasSuffix(p, ".sql")
		})
	}
	for _, root := range []string{"../../WatchtowerDesktop/Sources", "../../WatchtowerKit/Sources", "../../WatchtowerMobile"} {
		scan(root, func(p string) bool { return strings.HasSuffix(p, ".swift") })
	}
	assert.Greater(t, scanned, 100, "the scan walked the sources")
}

// The pattern catches each write form, and not a read or an insert.
func TestSDEC02_GuardPatternCatchesEveryWriteForm(t *testing.T) {
	for _, bad := range []string{
		"UPDATE session_decisions SET why = ''",
		"update  session_decisions set why = ''",
		"UPDATE OR IGNORE session_decisions SET why = ''",
		"DELETE FROM session_decisions WHERE id = 1",
		"DELETE\n\tFROM session_decisions",
		"REPLACE INTO session_decisions (id) VALUES (1)",
		"INSERT OR REPLACE INTO session_decisions (id) VALUES (1)",
		"UPDATE \"session_decisions\" SET why = ''",
		"UPDATE main.session_decisions SET why = ''",
		"DELETE FROM main . session_decisions",
		"INSERT INTO session_decisions (session_id, decision) VALUES (1, 'x') ON CONFLICT(session_id, decision) DO UPDATE SET why = 'y'",
		"INSERT INTO main.session_decisions (session_id, decision) VALUES (1, 'x')\n ON CONFLICT DO UPDATE SET why = 'y'",
	} {
		assert.True(t, sdecWrite.MatchString(bad), bad)
	}
	for _, ok := range []string{
		"INSERT INTO session_decisions (id) VALUES (1) ON CONFLICT(session_id, decision) DO NOTHING",
		"SELECT * FROM session_decisions",
		"UPDATE session_decisions_other SET x = 1",
	} {
		assert.False(t, sdecWrite.MatchString(ok), ok)
	}
}
