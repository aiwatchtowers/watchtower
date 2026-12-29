package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// browserTablesSchema lists the two browser tables with every index and
// trigger they carry.
const browserTablesSchema = `SELECT type, name, sql FROM sqlite_master
	WHERE tbl_name IN ('browser_grants','browser_audit') ORDER BY type, name`

// TestMigration00277_ConnectRows: the rebuild keeps every grant and audit row
// and the id high-water mark, accepts a connect run's granted row (neither
// ask nor card), refuses an undecided one and still refuses a session's
// without an ask; Down drops the connect rows and their index only and gives
// back the schema it found.
func TestMigration00277_ConnectRows(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 276)
	const grantCols = `id, ask_id, action_id, instance_key, instance_id, domains, granted_domains, signin_domains,
		cookie_source, created_at, granted_at, ended_at`
	const auditCols = `id, session_id, conversation_id, ask_id, tool, host, bytes_out, ok, created_at`
	const grants = `SELECT ` + grantCols + ` FROM browser_grants ORDER BY id`
	const audit = `SELECT ` + auditCols + ` FROM browser_audit ORDER BY id`

	tcExec(t, raw, `PRAGMA foreign_keys = OFF`) // the grants' asks and card are not seeded
	tcExec(t, raw, `INSERT INTO browser_grants (`+grantCols+`) VALUES
		(4, 41, NULL, 'session:3', 'inst-a', '["example.com"]', '["example.com"]', '["login.example.com"]', 'chrome',
			'2026-12-18T10:00:00.000000000Z', '2026-12-18T10:01:00.000000000Z', NULL),
		(6, NULL, 51, 'chat:5', 'inst-b', '["example.org"]', '', '', '',
			'2026-12-18T11:00:00.000000000Z', '', '2026-12-18T12:00:00.000000000Z'),
		(9, 42, NULL, 'session:3', 'inst-c', '["example.org"]', '', '', '', '2026-12-18T13:00:00.000000000Z', '', NULL)`)
	tcExec(t, raw, `DELETE FROM browser_grants WHERE id = 9`) // a used id is never given again
	tcExec(t, raw, `INSERT INTO browser_audit (`+auditCols+`) VALUES
		(1, 3, NULL, 41, 'open', 'example.com', 12, 1, '2026-12-18T10:02:00.000000000Z'),
		(2, 0, 5, NULL, 'read', 'example.org', 0, NULL, '2026-12-18T11:02:00.000000000Z')`)
	schemaBefore, grantsBefore, auditBefore := mfDump(t, raw, browserTablesSchema), mfDump(t, raw, grants), mfDump(t, raw, audit)
	require.Len(t, grantsBefore, 2)
	require.Len(t, auditBefore, 2)

	applyNextMigration(t, raw)

	assert.Equal(t, grantsBefore, mfDump(t, raw, grants))
	assert.Equal(t, auditBefore, mfDump(t, raw, audit))
	assert.Zero(t, mfCount(t, raw, `SELECT COUNT(connect_run) FROM browser_audit`))
	assert.Equal(t, 1, mfCount(t, raw, `PRAGMA foreign_keys`), "foreign keys are back on")
	tcExec(t, raw, `PRAGMA foreign_keys = OFF`) // only the CHECKs may refuse below

	const stamp = "2026-12-29T10:00:00.000000000Z"
	insertAt := func(key string, ask, action any, grantedAt string) error {
		_, err := raw.Exec(`INSERT INTO browser_grants (ask_id, action_id, instance_key, instance_id, domains, created_at, granted_at)
			VALUES (?, ?, ?, 'inst-d', '["example.com"]', ?, ?)`, ask, action, key, stamp, grantedAt)
		return err
	}
	insert := func(key string, ask, action any) error { return insertAt(key, ask, action, stamp) }
	require.ErrorContains(t, insertAt("connect:7", nil, nil, ""), "CHECK constraint failed", "an undecided connect row")
	require.NoError(t, insert("connect:7", nil, nil))
	assert.Equal(t, 10, mfCount(t, raw, `SELECT id FROM browser_grants WHERE instance_key = 'connect:7'`), "the id sequence goes on")
	for _, c := range []struct {
		what, key   string
		ask, action any
	}{
		{"a connect row with an ask", "connect:7", 1, nil},
		{"a connect row with a card", "connect:7", nil, 1},
		{"a session row with neither", "session:3", nil, nil},
		{"a chat row with neither", "chat:5", nil, nil},
		{"a session row with both", "session:3", 1, 1},
		{"a connect key with no number", "connect:x", nil, nil},
		{"a key of no known kind", "workbench:1", 1, nil},
	} {
		require.ErrorContains(t, insert(c.key, c.ask, c.action), "CHECK constraint failed", c.what)
	}
	tcExec(t, raw, `INSERT INTO browser_audit (session_id, tool, created_at, connect_run)
		VALUES (0, 'open', '2026-12-29T10:00:00.000000000Z', 7)`)

	const connectIndex = `SELECT COUNT(*) FROM sqlite_master WHERE name = 'idx_browser_audit_connect'`
	assert.Equal(t, 1, mfCount(t, raw, connectIndex))

	require.NoError(t, gooseDownTo(raw, "migrations", 276))
	assert.Zero(t, mfCount(t, raw, connectIndex))
	assert.Equal(t, grantsBefore, mfDump(t, raw, grants), "Down drops the connect grant only")
	assert.Equal(t, auditBefore, mfDump(t, raw, audit), "Down drops the connect call only")
	assert.Equal(t, schemaBefore, mfDump(t, raw, browserTablesSchema), "Down gives back the tables and indexes")
	tcExec(t, raw, `PRAGMA foreign_keys = OFF`)
	require.NoError(t, insert("session:3", 43, nil))
	assert.Equal(t, 11, mfCount(t, raw, `SELECT id FROM browser_grants WHERE ask_id = 43`), "the id sequence survives Down")
}
