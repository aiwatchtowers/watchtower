package cmd

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
)

// TestTuningDeps_ReadTheToolsOwnDatabase: the tuning report reads go
// through the database the tool runs on — `mcp --db-path` opens another file
// than the workspace's — and the agent analytics beside it, so a session
// list_sessions resolved there is found (codex-2 P2).
func TestTuningDeps_ReadTheToolsOwnDatabase(t *testing.T) {
	writeActionsConfig(t) // the workspace's own database, which holds neither the workbench nor its session
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "other.db")
	other, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	wb, err := other.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	al, err := agentlogdb.Open(agentlogdb.PathFor(path))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	const src = "/w/rollout-cx1.jsonl"
	_, err = al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: src, Agent: "codex", ReadOffset: 10, ParserVersion: agentlog.ParserVersion}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: "cx1", Agent: "codex", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: src, StartedAt: "2026-10-01T11:00:00.000Z", EndedAt: "2026-10-01T11:00:05.000Z", Model: "gpt-test"}},
	})
	require.NoError(t, err)

	deps := tuningDeps(cfg)
	det, err := deps.AgentSession(context.Background(), other, wb, "cx1")
	require.NoError(t, err)
	require.Equal(t, "cx1", det.(*agentreport.SessionDetail).Session.UUID)
	ov, err := deps.AgentReport(context.Background(), other, wb, 0, "")
	require.NoError(t, err)
	require.Len(t, ov.(*agentreport.Overview).Sessions, 1)
}
