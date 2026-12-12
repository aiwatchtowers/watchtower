package dbshell

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSplit_Statements(t *testing.T) {
	cases := []struct {
		name  string
		src   string
		stmts []string
		rest  string
	}{
		{"one", "SELECT 1;", []string{"SELECT 1;"}, ""},
		{"two on a line", "SELECT 1; SELECT 2;\n", []string{"SELECT 1;", "SELECT 2;"}, ""},
		{"semicolon in a string", "SELECT 'a;b';", []string{"SELECT 'a;b';"}, ""},
		{"doubled quote", "SELECT 'it''s;';", []string{"SELECT 'it''s;';"}, ""},
		{"quoted identifiers", "SELECT \"a;\", `b;`, [c;] FROM t;", []string{"SELECT \"a;\", `b;`, [c;] FROM t;"}, ""},
		{"line comment", "SELECT 1 -- not here;\n;", []string{"SELECT 1 -- not here;\n;"}, ""},
		{"block comment", "SELECT /* ; */ 1;", []string{"SELECT /* ; */ 1;"}, ""},
		{"comments only", "-- note\n/* more */\n", nil, ""},
		{"empty statements", ";;  ;\n", nil, ""},
		{"trailing statement without a semicolon", "SELECT 1; SELECT 2", []string{"SELECT 1;"}, " SELECT 2"},
		{"open string", "SELECT 'a;", nil, "SELECT 'a;"},
		{"open block comment", "SELECT 1; /* ;", []string{"SELECT 1;"}, " /* ;"},
		{
			"trigger body",
			"CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO u VALUES (1); UPDATE u SET x = 2; END; SELECT 3;",
			[]string{
				"CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO u VALUES (1); UPDATE u SET x = 2; END;",
				"SELECT 3;",
			},
			"",
		},
		{
			"temp trigger, lower case",
			"create temporary trigger tr after delete on t begin delete from u; end;",
			[]string{"create temporary trigger tr after delete on t begin delete from u; end;"},
			"",
		},
		{"trigger not yet ended", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT 1;", nil,
			"CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT 1;"},
		{"end as a column is not a trigger", "SELECT end FROM t;", []string{"SELECT end FROM t;"}, ""},
		{"create table is not a trigger", "CREATE TABLE t (a); SELECT 1;", []string{"CREATE TABLE t (a);", "SELECT 1;"}, ""},
		{"transaction begin is not a trigger", "BEGIN; INSERT INTO t VALUES (1); COMMIT;",
			[]string{"BEGIN;", "INSERT INTO t VALUES (1);", "COMMIT;"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stmts, rest := Split(c.src)
			assert.Equal(t, c.stmts, stmts)
			assert.Equal(t, c.rest, rest)
		})
	}
}

// A statement fed line by line, as the interactive shell does, ends where
// the whole text would.
func TestSplit_LineByLine(t *testing.T) {
	pending := ""
	var got []string
	for _, line := range []string{"SELECT\n", "  'x;\n", "y'\n", "; SELECT 2;\n"} {
		stmts, rest := Split(pending + line)
		got = append(got, stmts...)
		pending = rest
	}
	assert.Equal(t, []string{"SELECT\n  'x;\ny'\n;", "SELECT 2;"}, got)
	assert.Empty(t, pending)
}

func TestSetsQueryOnly(t *testing.T) {
	for _, s := range []string{
		"PRAGMA query_only = 0;",
		"pragma QUERY_ONLY=false",
		"PRAGMA main.query_only = OFF;",
		"PRAGMA /* x */ \"query_only\" = 0;",
		"PRAGMA 'query_only' = 0;",
		"PRAGMA [query_only](0);",
		"SELECT 1; PRAGMA `query_only` = 0;",
	} {
		assert.True(t, SetsQueryOnly(s), s)
	}
	for _, s := range []string{
		"SELECT 'query_only';",
		"PRAGMA table_info('t');",
		"SELECT 1 -- PRAGMA query_only = 0\n;",
		"SELECT '/* PRAGMA query_only = 0 */';",
	} {
		assert.False(t, SetsQueryOnly(s), s)
	}
}
