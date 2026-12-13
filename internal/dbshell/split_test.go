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

func TestCheck_Statements(t *testing.T) {
	everywhere := map[string]error{
		"PRAGMA rekey = 'abc';":                  ErrKeyPragma,
		"pragma HEXREKEY = \"x'00'\";":           ErrKeyPragma,
		"PRAGMA main.rekey = 'abc';":             ErrKeyPragma,
		"PRAGMA /* x */ 'rekey' = 'abc';":        ErrKeyPragma,
		"PRAGMA [textrekey]('abc');":             ErrKeyPragma,
		"PRAGMA key = 'abc';":                    ErrKeyPragma,
		"PRAGMA hexkey;":                         ErrKeyPragma,
		"PRAGMA cipher_migrate;":                 ErrKeyPragma,
		"PRAGMA main.cipher_compatibility = 3;":  ErrKeyPragma,
		"PRAGMA cipher_settings;":                ErrKeyPragma,
		"PRAGMA kdf_iter = 1;":                   ErrKeyPragma,
		"SELECT * FROM pragma_cipher_settings;":  ErrKeyPragma,
		"SELECT 1; PRAGMA `rekey` = 'x';":        ErrKeyPragma,
		"SELECT sqlcipher_export('p');":          ErrPlaintextExport,
		"SELECT \"SQLCIPHER_EXPORT\"('p');":      ErrPlaintextExport,
		"ATTACH 'plain.db' AS p KEY '';":         ErrPlaintextExport,
		"attach database 'x.db' as p key x'00';": ErrPlaintextExport,
	}
	for stmt, want := range everywhere {
		for _, ro := range []bool{false, true} {
			assert.ErrorIs(t, Check(stmt, ro), want, "%s (read-only %v)", stmt, ro)
		}
	}

	readOnly := []string{
		"PRAGMA query_only = 0;",
		"pragma QUERY_ONLY=false",
		"PRAGMA main.query_only = OFF;",
		"PRAGMA /* x */ \"query_only\" = 0;",
		"PRAGMA 'query_only' = 0;",
		"PRAGMA [query_only](0);",
		"SELECT 1; PRAGMA `query_only` = 0;",
		"VACUUM;",
		"PRAGMA journal_mode=DELETE;",
		"PRAGMA main.journal_mode = 'delete';",
		"PRAGMA locking_mode(EXCLUSIVE);",
		"VACUUM INTO 'copy.db';",
		"ATTACH 'other.db' AS o;",
		"attach database 'file:x.db?mode=rwc' as o;",
	}
	for _, stmt := range readOnly {
		assert.ErrorIs(t, Check(stmt, true), ErrReadOnly, stmt)
		assert.NoError(t, Check(stmt, false), stmt)
	}

	for _, stmt := range []string{
		"SELECT key, value FROM settings;",
		"SELECT 'rekey', 'sqlcipher_export', 'query_only';",
		"PRAGMA table_info('t');",
		"PRAGMA journal_mode;",
		"PRAGMA main.locking_mode;",
		"SELECT 1 -- PRAGMA rekey = 'x'\n;",
		"SELECT '/* PRAGMA query_only = 0 */';",
		"CREATE TABLE kv (key TEXT, cipher TEXT);",
	} {
		for _, ro := range []bool{false, true} {
			assert.NoError(t, Check(stmt, ro), "%s (read-only %v)", stmt, ro)
		}
	}
}
