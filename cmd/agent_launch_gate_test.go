package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/harnesstest"
)

// An agent whose session launch is not built yet (harness.LaunchPending, a
// fake one): the default agent and the MCP agent flag refuse it as not
// available yet, while the registry still knows the kind.

func TestConfigSet_DefaultAgentRefusesAnAgentUntilLaunchable(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\n"), 0o600))
	oldFlagConfig := flagConfig
	flagConfig = configPath
	defer func() { flagConfig = oldFlagConfig }()
	configSetCmd.SetOut(new(bytes.Buffer))

	err := configSetCmd.RunE(configSetCmd, []string{"workbench.default_agent", pending})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be claude, codex, opencode, agy or copilot")
	assert.Contains(t, err.Error(), "Pending Agent sessions are not available yet")
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "default_agent", "nothing was written")
}

func TestMCPAgentFlagRefusesAnAgentUntilLaunchable(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	resetMCPFlags(t)
	t.Setenv("WATCHTOWER_TERMINAL_SESSION_ID", "")
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	pid, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)

	mcpFlagWorkbench = pid
	mcpFlagAgent = pending
	_, err = mcpModeOptions(cfg, database, "", nil)
	assert.ErrorContains(t, err, "--agent must be claude, codex, opencode, agy or copilot")
	assert.ErrorContains(t, err, "Pending Agent sessions are not available yet")
}
