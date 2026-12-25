package agentlogdb

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// Migration 00007 on a populated version-6 file adds reported_nano_aiu as
// NULL to every stored session and keeps the rows; its Down drops the
// column and keeps them too.
func TestMigration00007_SessionNanoAIU(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	raw, err := db.OpenSidecar(path, migrationsUpTo(t, 6))
	require.NoError(t, err)
	old := &DB{raw}
	_, err = old.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/t/s1.jsonl", Agent: "another-harness", ReadOffset: 10, ParserVersion: 3}, ExpectOffset: -1,
		Sessions: []AgentLogSession{{SessionUUID: "s1", Agent: "another-harness", FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/t/s1.jsonl", StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:01:00Z"}}})
	require.NoError(t, err)
	require.NoError(t, old.Close())

	d := openUpTo(t, path, 7) // at 7: a later migration is not this Down's
	t.Cleanup(func() { _ = d.Close() })
	var aiu sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT reported_nano_aiu FROM agent_log_sessions WHERE session_uuid = 's1'`).Scan(&aiu))
	assert.False(t, aiu.Valid, "a stored session has no reported total")

	p, err := goose.NewProvider(goose.DialectSQLite3, d.DB, migrationsUpTo(t, 7), goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 6)
	require.NoError(t, err)
	var n, cols int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_sessions`).Scan(&n))
	assert.Equal(t, 1, n, "Down keeps the rows")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('agent_log_sessions') WHERE name = 'reported_nano_aiu'`).Scan(&cols))
	assert.Zero(t, cols, "Down drops the column")
}
