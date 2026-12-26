package agentlogdb

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// openUpTo opens path at an earlier version: a test of one migration's Down
// steps over that migration only, whatever came after it.
func openUpTo(t *testing.T, path string, version int) *DB {
	t.Helper()
	d, err := db.OpenSidecar(path, migrationsUpTo(t, version))
	require.NoError(t, err)
	return &DB{d}
}

// Migration 00006 on a populated version-5 file: the agent CHECK on
// agent_log_files and agent_log_sessions is gone (spec
// 2026-12-13-harness-modules-design, Database §4: the tables name no
// harness), every row and child row stays, the sessions index and the
// totals view are recreated, foreign keys check clean and the cascade from
// sessions still fires.
func TestMigration00006_AgentOpenKeepsRowsAndCascade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	raw, err := db.OpenSidecar(path, migrationsUpTo(t, 5))
	require.NoError(t, err)
	old := &DB{raw}
	pid := int64(7)
	_, err = old.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/t/s1.jsonl", Agent: "codex", ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []AgentLogSession{{SessionUUID: "s1", Agent: "codex", ProjectID: &pid, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/t/s1.jsonl", StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:01:00Z", Model: "m"}},
		Events: []AgentLogEvent{{SessionUUID: "s1", Key: "m1:r1", Kind: "api_call", TS: "2026-11-01T10:00:30Z",
			OutputTokens: 5, SrcPath: "/t/s1.jsonl"}},
		ContextParts: []AgentContextPart{{SessionUUID: "s1", Part: "system", Bytes: 100}},
		SkillListing: []AgentSkillListed{{SessionUUID: "s1", Skill: "x", Bytes: 10}},
		Subagents:    []AgentSubagent{{SessionUUID: "s1", AgentID: "a1", AgentType: "general-purpose", Depth: 1}},
	})
	require.NoError(t, err)
	require.NoError(t, old.Close())

	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	count := func(table string) int {
		t.Helper()
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
		return n
	}
	children := []string{"agent_log_events", "agent_log_context_parts", "agent_log_skill_listing", "agent_log_subagents"}
	for _, table := range append([]string{"agent_log_files", "agent_log_sessions"}, children...) {
		assert.Equal(t, 1, count(table), table)
	}
	f, err := d.GetAgentLogFile("/t/s1.jsonl")
	require.NoError(t, err)
	require.NotNil(t, f)
	assert.Equal(t, []any{"codex", int64(10), 4}, []any{f.Agent, f.ReadOffset, f.ParserVersion})
	var agent, folder, home, src, started, ended, model string
	var project int64
	require.NoError(t, d.QueryRow(`SELECT agent, project_id, folder_path, home_cwd, source_path, started_at, ended_at, model
		FROM agent_log_sessions WHERE session_uuid = 's1'`).Scan(&agent, &project, &folder, &home, &src, &started, &ended, &model))
	assert.Equal(t, []any{"codex", int64(7), "/w", "/w", "/t/s1.jsonl", "2026-11-01T10:00:00Z", "2026-11-01T10:01:00Z", "m"},
		[]any{agent, project, folder, home, src, started, ended, model})
	var idx int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_agent_log_sessions_project'`).Scan(&idx))
	assert.Equal(t, 1, idx, "the sessions index is recreated")

	// Any harness's rows are stored: the tables name none.
	_, err = d.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/t/g.jsonl", Agent: "another-harness", ReadOffset: 1, ParserVersion: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{{SessionUUID: "g1", Agent: "another-harness", FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/t/g.jsonl", StartedAt: "2026-11-02T10:00:00Z", EndedAt: "2026-11-02T10:01:00Z"}},
	})
	require.NoError(t, err)
	g, err := d.GetAgentLogFile("/t/g.jsonl")
	require.NoError(t, err)
	require.NotNil(t, g)
	assert.Equal(t, "another-harness", g.Agent)
	// NOT NULL stays.
	_, err = d.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/t/n.jsonl', NULL)`)
	require.ErrorContains(t, err, "NOT NULL constraint failed")

	var out int64
	require.NoError(t, d.QueryRow(`SELECT output_tokens FROM agent_log_session_totals WHERE session_uuid = 's1'`).Scan(&out))
	assert.Equal(t, int64(5), out)
	var dangling int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&dangling))
	assert.Zero(t, dangling, "no dangling child row")
	_, err = d.Exec(`DELETE FROM agent_log_sessions WHERE session_uuid = 's1'`)
	require.NoError(t, err)
	for _, table := range children {
		assert.Zero(t, count(table), "%s cascades from the rebuilt sessions table", table)
	}
}

// The rename fails after the copy and the drop ran (a planted view still
// names the dropped table, so SQLite refuses the rename): Open returns the
// error, the old table with its CHECK and its rows is back, and once the
// plant is gone the next Open — the restart — runs 00006 to the end.
func TestMigration00006_FailsWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	raw, err := db.OpenSidecar(path, migrationsUpTo(t, 5))
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO agent_log_files (path, agent, read_offset) VALUES ('/t/a.jsonl', 'claude', 3)`)
	require.NoError(t, err)
	_, err = raw.Exec(`CREATE VIEW planted AS SELECT agent FROM agent_log_files`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	_, err = Open(path)
	require.Error(t, err)

	raw, err = db.OpenSidecar(path, migrationsUpTo(t, 5))
	require.NoError(t, err)
	var offset int64
	require.NoError(t, raw.QueryRow(`SELECT read_offset FROM agent_log_files WHERE path = '/t/a.jsonl'`).Scan(&offset))
	assert.Equal(t, int64(3), offset, "the row is kept")
	var leftovers int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE '%\_new' ESCAPE '\'`).Scan(&leftovers))
	assert.Zero(t, leftovers, "no half-built table")
	_, err = raw.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/t/g.jsonl', 'another-harness')`)
	require.ErrorContains(t, err, "CHECK constraint failed", "the old CHECK is still in force")
	_, err = raw.Exec(`DROP VIEW planted`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/t/g.jsonl', 'another-harness')`)
	require.NoError(t, err)
}

// The Down (dev and tests only) drops the rows of an agent the old CHECK
// refuses, with their child rows, keeps claude's and codex's, and puts the
// CHECK back.
func TestMigration00006_Down(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	d := openUpTo(t, path, 6)
	for _, agent := range []string{"claude", "codex", "another-harness"} {
		_, err := d.ApplyAgentLogBatch(AgentLogBatch{
			File: AgentLogFile{Path: "/t/" + agent, Agent: agent, ReadOffset: 1, ParserVersion: 1}, ExpectOffset: -1,
			Sessions: []AgentLogSession{{SessionUUID: agent, Agent: agent, FolderPath: "/w", HomeCWD: "/w",
				SourcePath: "/t/" + agent, StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:01:00Z"}},
			Events: []AgentLogEvent{{SessionUUID: agent, Key: "k:" + agent, Kind: "api_call", TS: "2026-11-01T10:00:30Z",
				SrcPath: "/t/" + agent}},
			ContextParts: []AgentContextPart{{SessionUUID: agent, Part: "system", Bytes: 100}},
			SkillListing: []AgentSkillListed{{SessionUUID: agent, Skill: "x", Bytes: 10}},
			Subagents:    []AgentSubagent{{SessionUUID: agent, AgentID: "a1", AgentType: "general-purpose", Depth: 1}},
		})
		require.NoError(t, err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, d.DB, migrationsUpTo(t, 6), goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 5)
	require.NoError(t, err)

	agents := func(table string) []string {
		t.Helper()
		rows, err := d.Query(`SELECT agent FROM ` + table + ` ORDER BY agent`)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var a string
			require.NoError(t, rows.Scan(&a))
			out = append(out, a)
		}
		require.NoError(t, rows.Err())
		return out
	}
	assert.Equal(t, []string{"claude", "codex"}, agents("agent_log_files"))
	assert.Equal(t, []string{"claude", "codex"}, agents("agent_log_sessions"))
	for _, table := range []string{"agent_log_events", "agent_log_context_parts", "agent_log_skill_listing", "agent_log_subagents"} {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
		assert.Equal(t, 2, n, "%s: the dropped session's rows go with it", table)
	}
	var dangling int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&dangling))
	assert.Zero(t, dangling, "no dangling child row")
	var idx, views int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_agent_log_sessions_project'`).Scan(&idx))
	assert.Equal(t, 1, idx, "the sessions index is recreated")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_session_totals`).Scan(&views))
	assert.Equal(t, 2, views, "the totals view is recreated")
	_, err = d.Exec(`DELETE FROM agent_log_sessions WHERE session_uuid = 'claude'`)
	require.NoError(t, err)
	var events int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events`).Scan(&events))
	assert.Equal(t, 1, events, "the cascade from the rebuilt sessions table fires")
	_, err = d.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/t/g', 'another-harness')`)
	require.ErrorContains(t, err, "CHECK constraint failed")
	require.NoError(t, d.Close())
}

// A Down that fails part-way (a planted agent_log_sessions_old table makes
// the rebuild's CREATE fail) loses no row: the deletes ran in the same
// transaction and roll back with it.
func TestMigration00006_DownFailsWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	d := openUpTo(t, path, 6)
	t.Cleanup(func() { _ = d.Close() })
	_, err := d.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/t/g", Agent: "another-harness", ReadOffset: 1, ParserVersion: 1}, ExpectOffset: -1,
		Sessions: []AgentLogSession{{SessionUUID: "g1", Agent: "another-harness", FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/t/g", StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:01:00Z"}},
		Events:       []AgentLogEvent{{SessionUUID: "g1", Key: "k:g1", Kind: "api_call", TS: "2026-11-01T10:00:30Z", SrcPath: "/t/g"}},
		ContextParts: []AgentContextPart{{SessionUUID: "g1", Part: "system", Bytes: 100}},
		SkillListing: []AgentSkillListed{{SessionUUID: "g1", Skill: "x", Bytes: 10}},
		Subagents:    []AgentSubagent{{SessionUUID: "g1", AgentID: "a1", AgentType: "general-purpose", Depth: 1}},
	})
	require.NoError(t, err)
	_, err = d.Exec(`CREATE TABLE agent_log_sessions_old (x INTEGER)`)
	require.NoError(t, err)

	p, err := goose.NewProvider(goose.DialectSQLite3, d.DB, migrationsUpTo(t, 6), goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 5)
	require.Error(t, err)

	for _, table := range []string{"agent_log_files", "agent_log_sessions", "agent_log_events",
		"agent_log_context_parts", "agent_log_skill_listing", "agent_log_subagents"} {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
		assert.Equal(t, 1, n, "%s keeps its row", table)
	}
	var version int64
	require.NoError(t, d.QueryRow(`SELECT MAX(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&version))
	assert.Equal(t, int64(6), version)
}
