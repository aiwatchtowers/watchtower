package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// neutralSessionsPrev is the goose version before 00232_terminal_sessions_agent_neutral.
const neutralSessionsPrev = 231

// neutralSessionCols is every terminal_sessions column but the session id,
// the same on both sides of 00232.
const neutralSessionCols = `id, project_id, kind, title, title_source, target_id, folder_path, created_at,
	last_active_at, agent_state, agent_state_at, finish_summary, agent_error, agent_tool_run,
	worktree_branch, workbench_folder_id, parent_session_id`

// seedSessionsV231 plants the pre-00232 shape: a workbench with a claude, a
// codex (no id yet) and a shell row, a sub-session, a target link and an ask
// pointing at them, one ledger switch, and a deleted row above them all so
// the AUTOINCREMENT mark is past the highest live id.
func seedSessionsV231(t *testing.T, raw *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/code/app')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id, agent_state, agent_state_at)
			VALUES (10, 1, 'claude', 'One', '/tmp/code/app', 'u-10', 'waiting', '2026-12-01T00:00:00.000Z')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path)
			VALUES (11, 1, 'codex', 'Two', '/tmp/code/app'), (12, NULL, 'shell', 'Terminal', '/tmp')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id, parent_session_id)
			VALUES (13, 1, 'claude', 'Sub', '/tmp/code/app', 'u-13', 10)`,
		`UPDATE terminal_sessions SET claude_session_id = 'u-10b' WHERE id = 10`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id)
			VALUES (40, 1, 'claude', 'Gone', '/tmp/code/app', 'u-40')`,
		`DELETE FROM terminal_sessions WHERE id = 40`,
		`INSERT INTO targets (id, text, level, custom_label, period_start, period_end, source_type, project_id)
			VALUES (20, 'feature', 'custom', 'project', '2026-11-01', '2026-11-01', 'chat', 1)`,
		`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at) VALUES (10, 20, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`,
		`INSERT INTO owner_asks (id, project_id, session_id, kind, title) VALUES (30, 1, 11, 'question', 'Which?')`,
	} {
		tcExec(t, raw, q)
	}
}

func dumpSessions(t *testing.T, raw *sql.DB, idCol string) []string {
	t.Helper()
	return dumpSQLRows(t, raw, `SELECT `+neutralSessionCols+`, `+idCol+` FROM terminal_sessions ORDER BY id`)
}

func dumpSQLRows(t *testing.T, raw *sql.DB, q string) []string {
	t.Helper()
	rows, err := raw.Query(q)
	require.NoError(t, err)
	defer rows.Close()
	names, err := rows.Columns()
	require.NoError(t, err)
	var out []string
	for rows.Next() {
		vals := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		var b strings.Builder
		for i, v := range vals {
			if i > 0 {
				b.WriteString("|")
			}
			switch x := v.(type) {
			case nil:
				b.WriteString("NULL")
			case []byte:
				b.WriteString(string(x))
			default:
				fmt.Fprint(&b, x)
			}
		}
		out = append(out, b.String())
	}
	require.NoError(t, rows.Err())
	return out
}

// TestTerminalSessionsCompat: 00232 keeps every row, id, link and the
// AUTOINCREMENT mark; the session id moves to agent_session_id; the CHECKs
// that named the agents are gone (the kind is Go's to check); the ledger and
// tombstone triggers follow the renamed column; Down and Up again round-trip
// the rows.
func TestTerminalSessionsCompat(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, neutralSessionsPrev)
	seedSessionsV231(t, raw)
	before := dumpSessions(t, raw, "claude_session_id")
	ledger := dumpSQLRows(t, raw, `SELECT terminal_session_id, agent_session_id FROM terminal_session_agent_sessions ORDER BY 1, 2`)
	tombs := dumpSQLRows(t, raw, `SELECT agent_session_id FROM agent_session_tombstones ORDER BY 1`)

	applyNextMigration(t, raw)

	assert.False(t, tcHasColumn(t, raw, "terminal_sessions", "claude_session_id"))
	assert.Equal(t, before, dumpSessions(t, raw, "agent_session_id"), "rows survive with their session ids")
	assert.Equal(t, ledger, dumpSQLRows(t, raw, `SELECT terminal_session_id, agent_session_id FROM terminal_session_agent_sessions ORDER BY 1, 2`))
	assert.Equal(t, tombs, dumpSQLRows(t, raw, `SELECT agent_session_id FROM agent_session_tombstones ORDER BY 1`))
	assertNoFKViolations(t, raw)
	for _, ix := range []string{"idx_terminal_sessions_project", "idx_terminal_sessions_target", "idx_terminal_sessions_parent"} {
		assert.True(t, tcObjectExists(t, raw, "index", ix), ix)
	}
	for _, tr := range []string{"terminal_session_agent_sessions_ai", "terminal_session_agent_sessions_au", "agent_session_tombstones_bd"} {
		assert.True(t, tcObjectExists(t, raw, "trigger", tr), tr)
	}
	assert.False(t, tcObjectExists(t, raw, "table", "terminal_sessions_new"))
	var links int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM terminal_session_targets WHERE session_id = 10`).Scan(&links))
	assert.Equal(t, 1, links, "a child row keeps its parent")

	// A new row never reuses the deleted row's id.
	res, err := raw.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (1, 'shell', 'T', '/tmp')`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	assert.Equal(t, int64(41), id)

	// The table names no agent: a new harness's kind and a claude row with no
	// id are the kind validator's business, not the schema's.
	tcExec(t, raw, `INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id)
		VALUES (50, 1, 'gemini', 'G', '/tmp', 'g-1')`)
	tcExec(t, raw, `INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path) VALUES (51, 1, 'claude', 'C', '/tmp')`)
	_, err = raw.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (1, '', 'E', '/tmp')`)
	assert.Error(t, err, "an empty kind is still refused")

	// The triggers follow agent_session_id: insert, switch, delete.
	tcExec(t, raw, `UPDATE terminal_sessions SET agent_session_id = 'g-2' WHERE id = 50`)
	assert.Equal(t, []string{"50|g-1", "50|g-2"},
		dumpSQLRows(t, raw, `SELECT terminal_session_id, agent_session_id FROM terminal_session_agent_sessions WHERE terminal_session_id = 50 ORDER BY 2`))
	tcExec(t, raw, `DELETE FROM terminal_sessions WHERE id = 50`)
	assert.Equal(t, []string{"g-1", "g-2"},
		dumpSQLRows(t, raw, `SELECT agent_session_id FROM agent_session_tombstones WHERE agent_session_id LIKE 'g-%' ORDER BY 1`))

	// Down: the rows the old CHECKs refuse go (51, a claude row with no id),
	// the rest come back under claude_session_id; Up again keeps them.
	require.NoError(t, gooseDownTo(raw, "migrations", neutralSessionsPrev))
	assert.True(t, tcHasColumn(t, raw, "terminal_sessions", "claude_session_id"))
	assert.Equal(t, append(append([]string{}, before...), dumpSessions(t, raw, "claude_session_id")[len(before):]...),
		dumpSessions(t, raw, "claude_session_id"))
	var n int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM terminal_sessions WHERE id = 51`).Scan(&n))
	assert.Zero(t, n, "Down deletes a claude row with no id")
	assertNoFKViolations(t, raw)
	applyNextMigration(t, raw)
	assert.True(t, tcHasColumn(t, raw, "terminal_sessions", "agent_session_id"))
	assertNoFKViolations(t, raw)
}

// TestMigration00232_FailsWhole: the rebuild's last statement fails after
// the copy, the drop and the rename ran (a trigger name planted on another
// table collides). Open returns the error and no handle, the file keeps the
// old table with every row, and once the plant is gone the next Open — the
// restart — runs the migration to the end.
func TestMigration00232_FailsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	tcExec(t, raw, "PRAGMA foreign_keys=ON")
	require.NoError(t, gooseUpTo(raw, "migrations", neutralSessionsPrev))
	seedSessionsV231(t, raw)
	before := dumpSessions(t, raw, "claude_session_id")
	tcExec(t, raw, `DROP TRIGGER agent_session_tombstones_bd`)
	tcExec(t, raw, `CREATE TABLE planted(a)`)
	tcExec(t, raw, `CREATE TRIGGER agent_session_tombstones_bd BEFORE DELETE ON planted BEGIN SELECT 1; END`)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.Error(t, err)
	require.Nil(t, d)
	assert.Contains(t, err.Error(), "agent_session_tombstones_bd")

	raw, err = sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	assert.True(t, tcHasColumn(t, raw, "terminal_sessions", "claude_session_id"), "the old table is kept")
	assert.Equal(t, before, dumpSessions(t, raw, "claude_session_id"), "every row kept")
	assert.False(t, tcObjectExists(t, raw, "table", "terminal_sessions_new"))
	assertNoFKViolations(t, raw)

	tcExec(t, raw, `DROP TABLE planted`)
	require.NoError(t, raw.Close())
	d, err = Open(path)
	require.NoError(t, err)
	defer d.Close()
	var got string
	require.NoError(t, d.QueryRow(`SELECT agent_session_id FROM terminal_sessions WHERE id = 10`).Scan(&got))
	assert.Equal(t, "u-10b", got)
}

// TestCreateTerminalSessionWithoutValidatorRefused: with no kind validator
// registered (a process that never imported internal/harness/all) every
// insert is refused, never let through unchecked.
func TestCreateTerminalSessionWithoutValidatorRefused(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	RegisterKindValidator(nil)
	t.Cleanup(func() { RegisterKindValidator(testKindValidator) })
	_, err := d.CreateTerminalSession(context.Background(),
		NewTerminalSession{WorkbenchID: pid, Kind: "shell", Title: "T", FolderPath: "/tmp/acme"})
	require.ErrorIs(t, err, ErrKindValidatorMissing)
	var n int
	require.NoError(t, d.QueryRow(`SELECT count(*) FROM terminal_sessions`).Scan(&n))
	assert.Zero(t, n)
}

// TestCreateTerminalSessionRejectsUnknownKind: the registered validator's
// refusal comes back wrapped and nothing is written; a kind it accepts is.
func TestCreateTerminalSessionRejectsUnknownKind(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	errUnknown := errors.New("no such harness")
	RegisterKindValidator(func(kind string) error {
		if kind == "shell" {
			return nil
		}
		return errUnknown
	})
	t.Cleanup(func() { RegisterKindValidator(testKindValidator) })
	_, err := d.CreateTerminalSession(context.Background(),
		NewTerminalSession{WorkbenchID: pid, Kind: "gemini", Title: "T", FolderPath: "/tmp/acme", AgentSessionID: "g-1"})
	require.ErrorIs(t, err, errUnknown)
	assert.Contains(t, err.Error(), `"gemini"`)
	id, err := d.CreateTerminalSession(context.Background(),
		NewTerminalSession{WorkbenchID: pid, Kind: "shell", Title: "T", FolderPath: "/tmp/acme"})
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT count(*) FROM terminal_sessions`).Scan(&n))
	assert.Equal(t, 1, n)
	assert.NotZero(t, id)
}
