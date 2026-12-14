package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slackLivePrev is the goose version before 00233_slack_live_status_any_provider.
const slackLivePrev = 232

func seedSlackLiveV232(t *testing.T, raw *sql.DB) {
	t.Helper()
	tcExec(t, raw, `INSERT INTO slack_live_status (team_id, provider, status, error_class, connector_id, checked_at) VALUES
		('', 'claude', 'ok', '', '', '2026-12-01T08:00:00.000000000Z'),
		('T1', 'codex', 'needs_admin', 'admin', 'A1', '2026-12-01T09:00:00.000000000Z')`)
}

const slackLiveDump = `SELECT team_id, provider, status, error_class, connector_id, checked_at FROM slack_live_status ORDER BY 1, 2`

// 00233 keeps every verdict, lets a provider beyond claude and codex in,
// still refuses an empty one and the bad statuses, and Down drops only the
// rows the old CHECK cannot hold.
func TestMigration00233_SlackLiveAnyProvider(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, slackLivePrev)
	seedSlackLiveV232(t, raw)
	before := dumpSQLRows(t, raw, slackLiveDump)
	_, err := raw.Exec(`INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('', 'gemini', 'ok', 'x')`)
	require.Error(t, err, "the old CHECK refuses a third provider")

	applyNextMigration(t, raw)
	assert.Equal(t, before, dumpSQLRows(t, raw, slackLiveDump))
	tcExec(t, raw, `INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('', 'gemini', 'ok', 'x')`)
	_, err = raw.Exec(`INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('', '', 'ok', 'x')`)
	assert.Error(t, err, "an empty provider is refused")
	_, err = raw.Exec(`INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('T9', 'claude', 'maybe', 'x')`)
	assert.Error(t, err, "the status CHECK stays")
	_, err = raw.Exec(`INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('', 'claude', 'ok', 'y')`)
	assert.Error(t, err, "the primary key stays")
	assert.False(t, tcObjectExists(t, raw, "table", "slack_live_status_new"))

	require.NoError(t, gooseDownTo(raw, "migrations", slackLivePrev))
	assert.Equal(t, before, dumpSQLRows(t, raw, slackLiveDump), "Down drops the gemini row only")
	applyNextMigration(t, raw)
	assert.Equal(t, before, dumpSQLRows(t, raw, slackLiveDump))
}

// The rename fails after the copy and the drop ran (a planted view still
// names the dropped table, so SQLite refuses the rename): Open returns the
// error and no handle, the old table and its rows are back, and once the
// plant is gone the next Open — the restart — runs 00233 to the end.
func TestMigration00233_FailsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", slackLivePrev))
	seedSlackLiveV232(t, raw)
	before := dumpSQLRows(t, raw, slackLiveDump)
	tcExec(t, raw, `CREATE VIEW planted AS SELECT provider FROM slack_live_status`)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.Error(t, err)
	require.Nil(t, d)

	raw, err = sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	assert.Equal(t, before, dumpSQLRows(t, raw, slackLiveDump), "every row kept")
	assert.False(t, tcObjectExists(t, raw, "table", "slack_live_status_new"))
	_, err = raw.Exec(`INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('', 'gemini', 'ok', 'x')`)
	require.Error(t, err, "the old CHECK is still in force")

	tcExec(t, raw, `DROP VIEW planted`)
	require.NoError(t, raw.Close())
	d, err = Open(path)
	require.NoError(t, err)
	defer d.Close()
	_, err = d.Exec(`INSERT INTO slack_live_status (team_id, provider, status, checked_at) VALUES ('', 'gemini', 'ok', 'x')`)
	require.NoError(t, err)
}
