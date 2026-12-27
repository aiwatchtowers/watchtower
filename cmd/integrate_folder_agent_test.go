package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

const agyHooksFile = ".agents/hooks.json"

func useFolderAgents(t *testing.T, found bool) {
	t.Helper()
	prev := folderAgentFound
	folderAgentFound = func(harness.Harness, *config.Config) bool { return found }
	t.Cleanup(func() { folderAgentFound = prev })
}

// `integrate agy --workbench N` sets the folder up, twice the same, and
// --remove takes it out; a file it cannot read stays and the command fails.
func TestIntegrateAgy(t *testing.T) {
	useFakeWorkbenchClaude(t)
	p := testWorkbench(t)
	h, err := harness.Lookup("agy")
	require.NoError(t, err)
	hooks := filepath.Join(p.FolderPath, agyHooksFile)
	run := func(remove bool) (string, error) {
		var out bytes.Buffer
		err := folderAgentStep(h, remove)(context.Background(), &out, p)
		return out.String(), err
	}
	out, err := run(false)
	require.NoError(t, err)
	assert.Contains(t, out, agyHooksFile+": installed")
	assert.FileExists(t, hooks)
	out, err = run(false)
	require.NoError(t, err)
	assert.Contains(t, out, agyHooksFile+": unchanged")
	_, err = run(true)
	require.NoError(t, err)
	assert.NoFileExists(t, hooks)

	require.NoError(t, os.WriteFile(hooks, []byte("{"), 0o644))
	out, err = run(false)
	require.ErrorIs(t, err, devpack.ErrMalformedSettings)
	assert.Contains(t, out, "needs repair")
	assert.Equal(t, []string{"integrate", "agy", "--workbench", "7"}, integrateRepairArgv("agy", 7))
	assert.Error(t, func() error { _, _, err := runRootCmd(t, nil, "integrate", "agy"); return err }(), "--workbench is required")
}

// While the agent cannot be started its row is not set up, whatever the
// folder holds: the same words as before, and no argv.
func TestIntegrateStatus_FolderAgentPending(t *testing.T) {
	useFakeWorkbenchClaude(t)
	useCopilotBinary(t, "/opt/acme/bin/copilot")
	p := testWorkbench(t)
	h, err := harness.Lookup("agy")
	require.NoError(t, err)
	if _, pending := harness.As[harness.LaunchPending](h); !pending {
		t.Skip("agy starts now")
	}
	var out bytes.Buffer
	require.NoError(t, folderAgentStep(h, false)(context.Background(), &out, p))
	out.Reset()
	require.NoError(t, runWorkbenchStatus(context.Background(), &out, p, true))
	var st workbenchStatusJSON
	require.NoError(t, json.Unmarshal(out.Bytes(), &st))
	i := slices.IndexFunc(st.Agents, func(a harness.WorkbenchPart) bool { return a.ID == "agy" })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, harness.PartNotSetUp, st.Agents[i].State)
	assert.Empty(t, st.Agents[i].RepairArgv)

	out.Reset()
	require.NoError(t, runWorkbenchStatus(context.Background(), &out, p, false))
	assert.Contains(t, out.String(), "Antigravity CLI: skill on · hooks on · MCP on")
}

// Resync installs the agent where its CLI is or where it was set up before,
// and a workbench's deletion takes it out.
func TestResync_FolderAgents(t *testing.T) {
	useFakeWorkbenchClaude(t)
	p := testWorkbench(t)
	hooks := filepath.Join(p.FolderPath, agyHooksFile)
	ctx := context.Background()

	var res workbenchResyncJSON
	useFolderAgents(t, false)
	require.NoError(t, resyncFolderAgents(ctx, p, &res))
	assert.Empty(t, res.FolderAgents)
	assert.NoFileExists(t, hooks)

	useFolderAgents(t, true)
	require.NoError(t, resyncFolderAgents(ctx, p, &res))
	assert.Equal(t, []resyncFolderAgentJSON{{ID: "agy", OK: true}}, res.FolderAgents)
	assert.FileExists(t, hooks)

	useFolderAgents(t, false)
	require.NoError(t, os.WriteFile(filepath.Join(p.FolderPath, ".agents", "mcp_config.json"), []byte("{"), 0o644))
	res = workbenchResyncJSON{IntegrationOK: true, IndexOK: true}
	require.Error(t, resyncFolderAgents(ctx, p, &res), "set up before: refreshed without the CLI")
	require.Len(t, res.FolderAgents, 1)
	assert.Contains(t, res.FolderAgents[0].Error, "needs repair")
	assert.True(t, res.failed())

	require.NoError(t, os.Remove(filepath.Join(p.FolderPath, ".agents", "mcp_config.json")))
	require.NoError(t, removeWorkbenchInstall(ctx, nil, p))
	assert.NoDirExists(t, filepath.Join(p.FolderPath, ".agents"))
}

// A new worktree has the files for its own agent, and for no named one when
// the CLI is there; another agent's has none.
func TestWorktreeInstall_FolderAgents(t *testing.T) {
	for name, tc := range map[string]struct {
		agent       agentkind.Kind
		found, want bool
	}{
		"its own":                 {"agy", false, true},
		"no named agent":          {"", true, true},
		"no named agent, no CLI":  {"", false, false},
		"another agent's":         {agentkind.Claude, true, false},
		"another folder agent's":  {agentkind.Codex, true, false},
		"one set up at its start": {"copilot", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorktreeFixture(t)
			useFolderAgents(t, tc.found)
			hooks := filepath.Join(f.folder, agyHooksFile)
			require.NoError(t, installWorktreeFiles(t.Context(), f.id, f.folder, tc.agent))
			assert.Equal(t, tc.want, devpack.Exists(hooks), "the claim's install")
			_ = os.Remove(hooks)
			require.NoError(t, installIntegration(t.Context(), f.id, f.folder, tc.agent, false))
			assert.Equal(t, tc.want, devpack.Exists(hooks), "the whole install")
		})
	}
}

// The prep of a spare worktree leaves these files to the claim.
func TestSparePrep_LeavesFolderAgentsToTheClaim(t *testing.T) {
	f := newWorktreeFixture(t)
	useFolderAgents(t, true)
	_, _ = installIntegrationParts(t.Context(), f.id, f.folder, "", true)
	assert.NoFileExists(t, filepath.Join(f.folder, agyHooksFile))
}
