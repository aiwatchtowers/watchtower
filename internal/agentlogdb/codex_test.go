package agentlogdb

import (
	"fmt"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// Migration 00003: a codex file and session are accepted; their events keep
// the session cascade.
func TestAgentlog04_CodexRowsAccepted(t *testing.T) {
	d := openTestDB(t)
	pid := int64(1)
	applied, err := d.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/c/rollout-a.jsonl", Agent: "codex", ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []AgentLogSession{{SessionUUID: "cx-1", Agent: "codex", ProjectID: &pid, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/c/rollout-a.jsonl", StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:01:00Z", Model: "gpt-test"}},
		Events: []AgentLogEvent{{SessionUUID: "cx-1", Key: "api_call:codex:1.0.1.0.2/1.0.1.0.2", Kind: "api_call",
			TS: "2026-11-01T10:00:30Z", SrcPath: "/c/rollout-a.jsonl"}},
	})
	require.NoError(t, err)
	require.True(t, applied)
	model, cwd, err := d.CodexResumeState("cx-1")
	require.NoError(t, err)
	assert.Equal(t, "gpt-test", model)
	assert.Equal(t, "/w", cwd)
	model, cwd, err = d.CodexResumeState("absent")
	require.NoError(t, err)
	assert.Empty(t, model)
	assert.Empty(t, cwd)
	_, err = d.Exec(`DELETE FROM agent_log_sessions WHERE session_uuid = 'cx-1'`)
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events`).Scan(&n))
	assert.Zero(t, n, "the cascade from sessions to events survives the rebuild")
}

// migrationsUpTo is agentlog.db's migrations 00001 … version n: a file
// opened with it stops at version n.
func migrationsUpTo(t *testing.T, n int) fstest.MapFS {
	t.Helper()
	entries, err := migrationsFS.ReadDir("migrations")
	require.NoError(t, err)
	out := fstest.MapFS{}
	for _, e := range entries {
		var v int
		_, err := fmt.Sscanf(e.Name(), "%05d_", &v)
		require.NoError(t, err, e.Name())
		if v > n {
			continue
		}
		b, err := migrationsFS.ReadFile("migrations/" + e.Name())
		require.NoError(t, err)
		out[e.Name()] = &fstest.MapFile{Data: b}
	}
	require.Len(t, out, n, "migrations 00001 … %05d", n)
	return out
}

// Migration 00003 on a populated version-2 file: every row and child row
// stays with its fields, the index is recreated, codex is accepted and any
// other agent refused, foreign keys check clean, the cascade and the totals
// view still work. (agentlog.db has no triggers and no schema golden; the
// child tables reference agent_log_sessions by name, so the rebuild keeps them.)
func TestMigration00003_UpgradeKeepsRowsAndCascade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	raw, err := db.OpenSidecar(path, migrationsUpTo(t, 2))
	require.NoError(t, err)
	// The v2 rows go in as plain SQL: ApplyAgentLogBatch writes the columns
	// of the current schema, which a version-2 file does not have yet.
	for _, q := range []string{
		`INSERT INTO agent_log_files (path, agent, read_offset, parser_version) VALUES ('/t/s1.jsonl', 'claude', 10, 4)`,
		`INSERT INTO agent_log_sessions (session_uuid, agent, project_id, folder_path, home_cwd, source_path, started_at, ended_at, model)
			VALUES ('s1', 'claude', 7, '/w', '/w', '/t/s1.jsonl', '2026-11-01T10:00:00Z', '2026-11-01T10:01:00Z', 'm')`,
		`INSERT INTO agent_log_events (session_uuid, key, kind, ts, output_tokens, src_path, src_offset)
			VALUES ('s1', 'm1:r1', 'api_call', '2026-11-01T10:00:30Z', 5, '/t/s1.jsonl', 0)`,
		`INSERT INTO agent_log_context_parts (session_uuid, part, bytes) VALUES ('s1', 'system', 100)`,
		`INSERT INTO agent_log_skill_listing (session_uuid, skill, bytes) VALUES ('s1', 'x', 10)`,
		`INSERT INTO agent_log_subagents (session_uuid, agent_id, agent_type, depth) VALUES ('s1', 'a1', 'general-purpose', 1)`,
	} {
		_, err = raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())

	// Pinned at version 3 (owner, ask #2577): 00006 drops the CHECK this
	// test proves, so the file is opened with 00001–00003 only.
	raw3, err := db.OpenSidecar(path, migrationsUpTo(t, 3))
	require.NoError(t, err)
	d := &DB{raw3}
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
	// The migrated claude rows keep every field.
	// (Plain SQL: GetAgentLogFile reads the columns of the current schema.)
	var fileAgent string
	var readOffset, parserVersion int64
	require.NoError(t, d.QueryRow(`SELECT agent, read_offset, parser_version FROM agent_log_files WHERE path = '/t/s1.jsonl'`).
		Scan(&fileAgent, &readOffset, &parserVersion))
	assert.Equal(t, "claude", fileAgent)
	assert.Equal(t, int64(10), readOffset)
	assert.Equal(t, int64(4), parserVersion)
	var agent, folder, home, src, started, ended, model string
	var project int64
	require.NoError(t, d.QueryRow(`SELECT agent, project_id, folder_path, home_cwd, source_path, started_at, ended_at, model
		FROM agent_log_sessions WHERE session_uuid = 's1'`).Scan(&agent, &project, &folder, &home, &src, &started, &ended, &model))
	assert.Equal(t, []any{"claude", int64(7), "/w", "/w", "/t/s1.jsonl", "2026-11-01T10:00:00Z", "2026-11-01T10:01:00Z", "m"},
		[]any{agent, project, folder, home, src, started, ended, model})
	var key, kind, ts string
	var evOut int64
	require.NoError(t, d.QueryRow(`SELECT key, kind, ts, output_tokens FROM agent_log_events WHERE session_uuid = 's1'`).Scan(&key, &kind, &ts, &evOut))
	assert.Equal(t, []any{"m1:r1", "api_call", "2026-11-01T10:00:30Z", int64(5)}, []any{key, kind, ts, evOut})
	var idx int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_agent_log_sessions_project'`).Scan(&idx))
	assert.Equal(t, 1, idx, "the sessions index is recreated")

	// The widened CHECK: codex is accepted, any other agent is refused.
	_, err = d.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/t/c.jsonl', 'codex')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO agent_log_sessions (session_uuid, agent, folder_path, home_cwd, source_path, started_at, ended_at)
		VALUES ('c1', 'codex', '/w', '/w', '/t/c.jsonl', '', '')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/t/g.jsonl', 'gemini')`)
	require.ErrorContains(t, err, "CHECK constraint failed")
	_, err = d.Exec(`INSERT INTO agent_log_sessions (session_uuid, agent, folder_path, home_cwd, source_path, started_at, ended_at)
		VALUES ('g1', 'gemini', '/w', '/w', '/t/g.jsonl', '', '')`)
	require.ErrorContains(t, err, "CHECK constraint failed")
	_, err = d.Exec(`DELETE FROM agent_log_sessions WHERE session_uuid = 'c1'`)
	require.NoError(t, err)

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

// Migration 00004 on a populated version-3 file: the event keeps its fields
// and reads as no thinking kept and no inserts.
func TestMigration00004_OldRowsReadAsUnmeasured(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	v3 := fstest.MapFS{}
	for _, name := range []string{"00001_init.sql", "00002_v2_facts.sql", "00003_codex_agent.sql"} {
		b, err := migrationsFS.ReadFile("migrations/" + name)
		require.NoError(t, err)
		v3[name] = &fstest.MapFile{Data: b}
	}
	raw, err := db.OpenSidecar(path, v3)
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO agent_log_sessions (session_uuid, agent, folder_path, home_cwd, source_path, started_at, ended_at)
			VALUES ('s1', 'claude', '/w', '/w', '/t/s1.jsonl', '2026-11-01T10:00:00Z', '2026-11-01T10:01:00Z')`,
		`INSERT INTO agent_log_events (session_uuid, key, kind, ts, output_tokens, thinking_tokens, src_path, src_offset)
			VALUES ('s1', 'm1:r1', 'api_call', '2026-11-01T10:00:30Z', 5, 2, '/t/s1.jsonl', 0)`,
		`INSERT INTO agent_log_files (path, agent, size, mtime, read_offset, parser_version, scanned_at)
			VALUES ('/t/s1.jsonl', 'claude', 10, 'm', 10, 4, '2026-11-01T10:02:00Z')`,
	} {
		_, err = raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	evs, err := d.AgentReportEvents([]string{"s1"})
	require.NoError(t, err)
	require.Len(t, evs, 1)
	assert.Equal(t, int64(5), evs[0].OutputTokens)
	assert.Equal(t, int64(2), evs[0].ThinkingTokens)
	assert.False(t, evs[0].ThinkingKept)
	assert.Nil(t, evs[0].Inserts)
	f, err := d.GetAgentLogFile("/t/s1.jsonl")
	require.NoError(t, err)
	assert.Equal(t, int64(10), f.ReadOffset)
	assert.Empty(t, f.Carry, "an old file row carries nothing")
}
