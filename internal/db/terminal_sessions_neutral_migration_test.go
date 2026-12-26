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

// neutralSessionsPrev is the goose version before 00262_terminal_sessions_agent_neutral.
const neutralSessionsPrev = 261

// neutralSessionCols is every terminal_sessions column but the session id,
// the same on both sides of 00262.
const neutralSessionCols = `id, project_id, kind, title, title_source, target_id, folder_path, created_at,
	last_active_at, agent_state, agent_state_at, finish_summary, agent_error, agent_tool_run,
	worktree_branch, workbench_folder_id, parent_session_id, launch_gen`

// seedSessionsV261 plants the pre-00262 shape: a workbench with a claude, a
// codex (no id yet) and a shell row, a sub-session, a target link and an ask
// pointing at them, one ledger switch, and a deleted row above them all so
// the AUTOINCREMENT mark is past the highest live id.
func seedSessionsV261(t *testing.T, raw *sql.DB) {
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

// TestTerminalSessionsCompat: 00262 keeps every row, id, link and the
// AUTOINCREMENT mark; the session id moves to agent_session_id; the CHECKs
// that named the agents are gone (the kind is Go's to check); the ledger and
// tombstone triggers follow the renamed column; Down and Up again round-trip
// the rows.
func TestTerminalSessionsCompat(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, neutralSessionsPrev)
	seedSessionsV261(t, raw)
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

// TestMigration00262_FailsWhole: the rebuild's last statement fails after
// the copy, the drop and the rename ran (a trigger name planted on another
// table collides). Open returns the error and no handle, the file keeps the
// old table with every row, and once the plant is gone the next Open — the
// restart — runs the migration to the end.
func TestMigration00262_FailsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	tcExec(t, raw, "PRAGMA foreign_keys=ON")
	require.NoError(t, gooseUpTo(raw, "migrations", neutralSessionsPrev))
	seedSessionsV261(t, raw)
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
	RegisterKindValidator(func(kind, _ string) error {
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

// TestTerminalSessionsOldBinarySQL: a process built before 00262 — the
// session host an updated app adopts, with its rollout watch — keeps
// working on the migrated table. Its SQL, frozen here as it was, reads and
// filters on claude_session_id, which 00262 keeps as a read-only alias of
// agent_session_id. Writing the alias is refused, so an old binary can never
// store a session id the current code would not see; table_info does not
// list it, so column checks see the neutral table.
func TestTerminalSessionsOldBinarySQL(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, neutralSessionsPrev)
	seedSessionsV261(t, raw)
	applyNextMigration(t, raw)
	assert.False(t, tcHasColumn(t, raw, "terminal_sessions", "claude_session_id"), "table_info hides the alias")

	// The watch's row read (GetCodexWatchRow before 00262).
	var sid sql.NullString
	require.NoError(t, raw.QueryRow(`SELECT project_id, kind, agent_state, agent_state_at, finished_at IS NOT NULL,
		agent_failed_at IS NOT NULL, claude_session_id, agent_transcript_path, agent_watch_issue
		FROM terminal_sessions WHERE id = 10`).Scan(new(sql.NullInt64), new(string), new(sql.NullString),
		new(sql.NullString), new(bool), new(bool), &sid, new(sql.NullString), new(sql.NullString)))
	assert.Equal(t, "u-10b", sid.String)

	// The watch's guarded writes filter on the alias (SetAgentWatchIssue and
	// the failed-turn write before 00262).
	tcExec(t, raw, `UPDATE terminal_sessions SET agent_state = 'working' WHERE id = 10`)
	res, err := raw.Exec(`UPDATE terminal_sessions SET agent_watch_issue = 'missing', agent_watch_issue_at = '2026-12-01T00:00:00.000Z'
		WHERE id = 10 AND kind IN ('claude', 'codex') AND agent_state = 'working' AND finished_at IS NULL
		  AND agent_failed_at IS NULL AND agent_watch_issue IS NOT 'missing'
		  AND claude_session_id IS 'u-10b' AND agent_transcript_path IS NULL`)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	res, err = raw.Exec(`UPDATE terminal_sessions SET agent_failed_at = '2026-12-01T00:00:01.000Z', agent_error = 'boom'
		WHERE id = 10 AND project_id = 1 AND kind IN ('claude', 'codex') AND claude_session_id = 'u-10b'`)
	require.NoError(t, err)
	n, err = res.RowsAffected()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	// An old id write fails loudly and changes nothing.
	_, err = raw.Exec(`UPDATE terminal_sessions SET claude_session_id = 'stale' WHERE id = 10`)
	require.Error(t, err)
	_, err = raw.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (1, 'claude', 'Old', '/tmp', 'u-old')`)
	require.Error(t, err)
	require.NoError(t, raw.QueryRow(`SELECT agent_session_id FROM terminal_sessions WHERE id = 10`).Scan(&sid))
	assert.Equal(t, "u-10b", sid.String)
}

// seedNeutralDoomed plants, on the 00262 table, the rows the 00261 CHECKs
// refuse — 50 (a kind the old table did not know, with a ledger entry) and
// 51 (a claude row with no id) — and a link of every action kind to them:
// a CASCADE child (a target link), SET NULL children (an ask, a message)
// and a sub-session.
func seedNeutralDoomed(t *testing.T, raw *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id)
			VALUES (50, 1, 'gemini', 'G', '/tmp', 'g-1')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path) VALUES (51, 1, 'claude', 'C', '/tmp')`,
		`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, parent_session_id)
			VALUES (52, 1, 'shell', 'Child', '/tmp', 51)`,
		`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at) VALUES (50, 20, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`,
		`INSERT INTO owner_asks (id, project_id, session_id, kind, title) VALUES (31, 1, 51, 'question', 'Gone?')`,
		`INSERT INTO session_messages (id, workbench_id, from_session_id, to_session_id, kind, text) VALUES (1, 1, 50, 10, 'message', 'hi')`,
		// The agent bus (00236): a post SET NULLs, a cursor, a claim and a wake CASCADE.
		`INSERT INTO channel_posts (id, workbench_id, channel, from_session_id, text) VALUES (1, 1, 'c', 50, 'p'), (2, 1, 'c', 10, 'q')`,
		`INSERT INTO channel_cursors (session_id, channel, last_id) VALUES (50, 'c', 1), (10, 'c', 2)`,
		`INSERT INTO session_claims (workbench_id, key, session_id) VALUES (1, 'gone', 51), (1, 'kept', 10)`,
		`INSERT INTO session_wakes (id, session_id, workbench_id, state) VALUES (1, 50, 1, 'waking'), (2, 10, 1, 'waking')`,
	} {
		tcExec(t, raw, q)
	}
}

// neutralDownLinks is every link the doomed rows carry, for comparing
// before and after a Down.
func neutralDownLinks(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	var out []string
	for _, q := range []string{
		`SELECT 'target', session_id, target_id FROM terminal_session_targets ORDER BY 2, 3`,
		`SELECT 'ask', id, session_id FROM owner_asks ORDER BY 2`,
		`SELECT 'message', id, from_session_id, to_session_id FROM session_messages ORDER BY 2`,
		`SELECT 'parent', id, parent_session_id FROM terminal_sessions ORDER BY 2`,
		`SELECT 'ledger', terminal_session_id, agent_session_id FROM terminal_session_agent_sessions ORDER BY 2, 3`,
		`SELECT 'post', id, from_session_id FROM channel_posts ORDER BY 2`,
		`SELECT 'cursor', session_id FROM channel_cursors ORDER BY 2`,
		`SELECT 'claim', key, session_id FROM session_claims ORDER BY 2`,
		`SELECT 'wake', id, session_id FROM session_wakes ORDER BY 2`,
		`SELECT 'tomb', agent_session_id FROM agent_session_tombstones ORDER BY 2`,
	} {
		out = append(out, dumpSQLRows(t, raw, q)...)
	}
	return out
}

// TestMigration00262DownDropsWithActions: the Down deletes the rows the old
// CHECKs refuse inside its transaction, with foreign keys off, and does by
// hand what ON DELETE would: a CASCADE child goes, a SET NULL reference and
// a sub-session's parent are cleared, the ledger entry goes and its id is
// tombstoned. Every other row and link is kept.
func TestMigration00262DownDropsWithActions(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, neutralSessionsPrev)
	seedSessionsV261(t, raw)
	applyNextMigration(t, raw)
	seedNeutralDoomed(t, raw)

	require.NoError(t, gooseDownTo(raw, "migrations", neutralSessionsPrev))

	assert.Equal(t, []string{"10", "11", "12", "13", "52"},
		dumpSQLRows(t, raw, `SELECT id FROM terminal_sessions ORDER BY id`))
	links := neutralDownLinks(t, raw)
	assert.Contains(t, links, "target|10|20")
	assert.NotContains(t, links, "target|50|20", "a CASCADE child goes")
	assert.Contains(t, links, "ask|31|NULL", "a SET NULL reference is cleared")
	assert.Contains(t, links, "ask|30|11")
	assert.Contains(t, links, "message|1|NULL|10")
	assert.Contains(t, links, "parent|52|NULL", "a sub-session loses its deleted parent")
	assert.Contains(t, links, "parent|13|10")
	assert.NotContains(t, links, "ledger|50|g-1")
	assert.Contains(t, links, "post|1|NULL")
	assert.Contains(t, links, "post|2|10")
	assert.Contains(t, links, "cursor|10")
	assert.NotContains(t, links, "cursor|50")
	assert.Contains(t, links, "claim|kept|10")
	assert.NotContains(t, links, "claim|gone|51")
	assert.Contains(t, links, "wake|2|10")
	assert.NotContains(t, links, "wake|1|50")
	assert.Contains(t, links, "tomb|g-1", "a deleted row's id is tombstoned")
	assertNoFKViolations(t, raw)
	assert.False(t, tcObjectExists(t, raw, "table", "terminal_sessions_old"))
}

// TestMigration00262DownFailsWhole: the Down's rename fails after the
// doomed rows were deleted (a planted view names agent_session_id, which the
// old table lacks). Every row and link survives, the doomed ones included;
// once the plant is gone the Down — the restart — runs to the end.
func TestMigration00262DownFailsWhole(t *testing.T) {
	t.Parallel()
	// A file, not :memory: — the driver drops a connection a failed
	// migration leaves inside its transaction, and with it an in-memory
	// database.
	raw, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	tcExec(t, raw, "PRAGMA foreign_keys=ON")
	require.NoError(t, gooseUpTo(raw, "migrations", neutralSessionsPrev))
	seedSessionsV261(t, raw)
	applyNextMigration(t, raw)
	seedNeutralDoomed(t, raw)
	rows := dumpSessions(t, raw, "agent_session_id")
	links := neutralDownLinks(t, raw)
	tcExec(t, raw, `CREATE VIEW planted_sessions AS SELECT agent_session_id FROM terminal_sessions`)

	require.Error(t, gooseDownTo(raw, "migrations", neutralSessionsPrev))

	assert.True(t, tcHasColumn(t, raw, "terminal_sessions", "agent_session_id"), "the 00262 table is kept")
	assert.Equal(t, rows, dumpSessions(t, raw, "agent_session_id"), "every row kept")
	assert.Equal(t, links, neutralDownLinks(t, raw), "every link kept")
	assert.False(t, tcObjectExists(t, raw, "table", "terminal_sessions_old"))
	assertNoFKViolations(t, raw)

	tcExec(t, raw, `DROP VIEW planted_sessions`)
	require.NoError(t, gooseDownTo(raw, "migrations", neutralSessionsPrev))
	assert.True(t, tcHasColumn(t, raw, "terminal_sessions", "claude_session_id"))
	assertNoFKViolations(t, raw)
}

// TestMigration00262DownLegacyAgentLog: agent_log_sessions (a 00116
// leftover, analytics moved to agentlog.db in #849) may hold a row pointing
// at a session the Down deletes, or the table may be gone. Neither aborts
// the Down: the legacy row keeps its dangling id (dead data the Down cannot
// clear without naming a table that may not exist), and every other link is
// still checked.
func TestMigration00262DownLegacyAgentLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup string
	}{
		{"legacy row", `INSERT INTO agent_log_sessions (session_uuid, agent, folder_path, home_cwd, terminal_session_id,
			source_path, started_at, ended_at) VALUES ('u-1', 'claude', '/tmp', '/tmp', 50, '/tmp/u-1.jsonl', 'a', 'b')`},
		{"table gone", `DROP VIEW agent_log_session_totals; DROP TABLE agent_log_events; DROP TABLE agent_log_sessions`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := openRawDBAtVersion(t, neutralSessionsPrev)
			seedSessionsV261(t, raw)
			applyNextMigration(t, raw)
			seedNeutralDoomed(t, raw)
			tcExec(t, raw, tc.setup)

			require.NoError(t, gooseDownTo(raw, "migrations", neutralSessionsPrev))

			assert.Equal(t, []string{"10", "11", "12", "13", "52"},
				dumpSQLRows(t, raw, `SELECT id FROM terminal_sessions ORDER BY id`))
			assert.Contains(t, neutralDownLinks(t, raw), "ask|31|NULL", "the other actions still ran")
			if tcObjectExists(t, raw, "table", "agent_log_sessions") {
				assert.Equal(t, []string{"u-1|50"},
					dumpSQLRows(t, raw, `SELECT session_uuid, terminal_session_id FROM agent_log_sessions`))
			}
		})
	}
}

// TestCreateTerminalSessionPassesTheSessionID: the validator sees the row's
// agent session id ("" when none), so a harness whose id the app chooses
// can refuse a row without it — the rule the old CHECK held for claude —
// and nothing is written.
func TestCreateTerminalSessionPassesTheSessionID(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	errNoID := errors.New("needs its session id")
	var seen []string
	RegisterKindValidator(func(kind, agentSessionID string) error {
		seen = append(seen, kind+"|"+agentSessionID)
		if kind == "appid" && agentSessionID == "" {
			return errNoID
		}
		return nil
	})
	t.Cleanup(func() { RegisterKindValidator(testKindValidator) })
	_, err := d.CreateTerminalSession(context.Background(),
		NewTerminalSession{WorkbenchID: pid, Kind: "appid", Title: "T", FolderPath: "/tmp/acme"})
	require.ErrorIs(t, err, errNoID)
	_, err = d.CreateTerminalSession(context.Background(),
		NewTerminalSession{WorkbenchID: pid, Kind: "appid", Title: "T", FolderPath: "/tmp/acme", AgentSessionID: "a-1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"appid|", "appid|a-1"}, seen)
	assert.Equal(t, []string{"a-1"}, dumpSQLRows(t, d.DB, `SELECT agent_session_id FROM terminal_sessions`))
}
