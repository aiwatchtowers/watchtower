package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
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

// repoWorkbench is testWorkbench in a repository git can read: a file it
// cannot answer for is kept.
func repoWorkbench(t *testing.T) *db.Workbench {
	t.Helper()
	p := testWorkbench(t)
	out, err := exec.Command("git", "init", "-q", p.FolderPath).CombinedOutput()
	require.NoError(t, err, string(out))
	return p
}

// `integrate agy --workbench N` sets the folder up, twice the same, and
// --remove takes it out; a file it cannot read stays and the command fails.
func TestIntegrateAgy(t *testing.T) {
	useFakeWorkbenchClaude(t)
	p := repoWorkbench(t)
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
	assert.NoDirExists(t, filepath.Dir(hooks), "the skills went with the folder's only agent")

	require.NoError(t, os.MkdirAll(filepath.Dir(hooks), 0o755))
	require.NoError(t, os.WriteFile(hooks, []byte("{"), 0o644))
	out, err = run(false)
	require.ErrorIs(t, err, devpack.ErrMalformedSettings)
	assert.Contains(t, out, "needs repair")
	assert.Equal(t, []string{"integrate", "agy", "--workbench", "7"}, integrateRepairArgv("agy", 7))
	assert.Error(t, func() error { _, _, err := runRootCmd(t, nil, "integrate", "agy"); return err }(), "--workbench is required")
}

// A folder that holds all of the agent's files is set up, in both forms of
// the status; before that it is not.
func TestIntegrateStatus_FolderAgentSetUp(t *testing.T) {
	useFakeWorkbenchClaude(t)
	useCopilotBinary(t, "/opt/acme/bin/copilot")
	p := repoWorkbench(t)
	h, err := harness.Lookup("agy")
	require.NoError(t, err)
	var out bytes.Buffer
	part := func() harness.WorkbenchPart {
		t.Helper()
		out.Reset()
		require.NoError(t, runWorkbenchStatus(context.Background(), &out, p, true))
		var st workbenchStatusJSON
		require.NoError(t, json.Unmarshal(out.Bytes(), &st))
		i := slices.IndexFunc(st.Agents, func(a harness.WorkbenchPart) bool { return a.ID == "agy" })
		require.GreaterOrEqual(t, i, 0)
		return st.Agents[i]
	}
	assert.Equal(t, harness.PartNotSetUp, part().State)
	require.NoError(t, folderAgentStep(h, false)(context.Background(), &out, p))
	set := part()
	assert.Equal(t, harness.PartReady, set.State)
	assert.Equal(t, integrateRepairArgv("agy", p.ID), set.RepairArgv)

	out.Reset()
	require.NoError(t, runWorkbenchStatus(context.Background(), &out, p, false))
	assert.Contains(t, out.String(), "Antigravity CLI: skill on · hooks on · MCP on")
}

// Resync installs the agent where its CLI is or where it was set up before,
// and a workbench's deletion takes it out.
func TestResync_FolderAgents(t *testing.T) {
	useFakeWorkbenchClaude(t)
	p := repoWorkbench(t)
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

// The skills in .agents/skills go with the last agent of the folder that
// reads them, in either order of removal, and a resync without Codex on this
// Mac does not take them for its part.
func TestIntegrateRemove_SharedSkillsStayForTheLastAgent(t *testing.T) {
	useFakeWorkbenchClaude(t)
	useFakeCmdCodex(t)
	h, err := harness.Lookup("agy")
	require.NoError(t, err)
	type step struct {
		name string
		run  workbenchIntegrateFunc
	}
	agyIn, agyOut := step{"agy", folderAgentStep(h, false)}, step{"agy --remove", folderAgentStep(h, true)}
	codexIn, codexOut := step{"codex", runCodexInstall}, step{"codex --remove", runCodexRemove}
	resync := step{"resync", func(ctx context.Context, _ io.Writer, p *db.Workbench) error {
		prev := codexFindBinary
		codexFindBinary = func() (string, error) { return "", errors.New("none") }
		defer func() { codexFindBinary = prev }()
		return resyncCodex(ctx, p, &workbenchResyncJSON{})
	}}
	for _, c := range []struct {
		steps []step
		left  bool
	}{
		{[]step{codexIn, codexOut}, false},
		{[]step{agyIn, codexIn, codexOut}, true},
		{[]step{agyIn, codexIn, codexOut, agyOut}, false},
		{[]step{codexIn, agyIn, codexOut, agyIn, agyOut}, false},
		{[]step{codexIn, agyIn, agyOut}, true},
		{[]step{agyIn, codexIn, agyOut}, true},
		{[]step{agyIn, codexIn, agyOut, codexOut}, false},
		{[]step{agyIn, resync, agyOut}, false},
	} {
		var names []string
		for _, s := range c.steps {
			names = append(names, s.name)
		}
		t.Run(strings.Join(names, ", "), func(t *testing.T) {
			p := repoWorkbench(t)
			var out bytes.Buffer
			for _, s := range c.steps {
				require.NoError(t, s.run(context.Background(), &out, p), s.name)
			}
			for _, name := range []string{devpack.WorkbenchSkillName, devpack.BrowserSkillName} {
				path := filepath.Join(p.FolderPath, ".agents", "skills", name, "SKILL.md")
				if c.left {
					assert.FileExists(t, path)
				} else {
					assert.NoFileExists(t, path)
				}
			}
			if !c.left {
				left, _ := filepath.Glob(filepath.Join(p.FolderPath, ".agents", "*"))
				assert.NoDirExists(t, filepath.Join(p.FolderPath, ".agents"), "left: %v", left)
			}
		})
	}
}
