package cmd

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// runDaemonStartOnce starts the daemon on a cancelled context over the
// config file at configPath (initialised as a workspace first, then
// extended with extra) and returns its log.
func runDaemonStartOnce(t *testing.T, extra string) (configPath, logged string, err error) {
	t.Helper()
	_, configPath = workspaceInitHome(t)
	_, err = initWorkspace(configPath, "", "default", false)
	require.NoError(t, err)
	f, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(extra)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { database.Close() })

	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = runSyncDaemon(ctx, cfg, database, log.New(&buf, "", 0), nil)
	return configPath, buf.String(), err
}

func readConfigText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// TestDaemonStartMigratesAgentPaths: a daemon start copies claude_path /
// codex_path into agents.<id>.path and keeps the legacy keys (P3).
func TestDaemonStartMigratesAgentPaths(t *testing.T) {
	configPath, _, err := runDaemonStartOnce(t, "claude_path: /opt/legacy/claude\n")
	require.NoError(t, err)

	assert.Contains(t, readConfigText(t, configPath), "claude_path: /opt/legacy/claude", "the legacy key stays")
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	assert.Equal(t, "/opt/legacy/claude", cfg.AgentPath("claude"))
	migrated, err := config.MigrateAgentPaths(configPath)
	require.NoError(t, err)
	assert.False(t, migrated, "agents.claude.path is on disk: nothing left to copy")
}

// TestDaemonStartLeavesNewAgentPathAlone: with both keys present the new
// one is untouched and the legacy one kept.
func TestDaemonStartLeavesNewAgentPathAlone(t *testing.T) {
	configPath, _, err := runDaemonStartOnce(t, "claude_path: /opt/old\nagents:\n  claude:\n    path: /opt/new\n")
	require.NoError(t, err)

	var onDisk struct {
		ClaudePath string `yaml:"claude_path"`
		Agents     map[string]struct {
			Path string `yaml:"path"`
		} `yaml:"agents"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(readConfigText(t, configPath)), &onDisk))
	assert.Equal(t, "/opt/new", onDisk.Agents["claude"].Path)
	assert.Equal(t, "/opt/old", onDisk.ClaudePath)
}

// TestDaemonStartsWhenAgentPathMigrationFails: a failed migration is
// logged and the daemon still starts.
func TestDaemonStartsWhenAgentPathMigrationFails(t *testing.T) {
	prev := migrateAgentPathsFn
	t.Cleanup(func() { migrateAgentPathsFn = prev })
	migrateAgentPathsFn = func(string) (bool, error) { return false, errors.New("disk full") }

	_, logged, err := runDaemonStartOnce(t, "claude_path: /opt/legacy/claude\n")

	require.NoError(t, err, "the daemon starts anyway")
	assert.True(t, strings.Contains(logged, "agent path migration failed: disk full"), logged)
}
