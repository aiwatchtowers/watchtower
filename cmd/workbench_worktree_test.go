package cmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/gitbin"
	"watchtower/internal/harness/harnesstest"
)

// worktreeFixture is a git workbench folder with its row, the fake claude
// CLI recording every call, and a fixed watchtower binary path.
type worktreeFixture struct {
	folder string
	id     int64
	idArg  string
	mu     sync.Mutex
	calls  []string
}

func newWorktreeFixture(t *testing.T) *worktreeFixture {
	t.Helper()
	database := writeActionsConfig(t)
	folder := gitBranchRepo(t)
	id, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	f := &worktreeFixture{folder: folder, id: id, idArg: strconv.FormatInt(id, 10)}
	fake := useFakeWorkbenchClaude(t)
	prevRun := workbenchCommandRunner
	workbenchCommandRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		f.mu.Lock()
		f.calls = append(f.calls, dir+" :: "+name+" "+strings.Join(args, " "))
		f.mu.Unlock()
		return fake.run(ctx, dir, name, args...)
	}
	t.Cleanup(func() { workbenchCommandRunner = prevRun })
	prevExe := workbenchExecutable
	workbenchExecutable = func() (string, error) { return "/usr/local/bin/watchtower", nil }
	t.Cleanup(func() { workbenchExecutable = prevExe })
	return f
}

func (f *worktreeFixture) joinedCalls() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func runWorktree(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := runWorkbench(t, append([]string{"worktree"}, args...)...)
	resetSetFlags(workbenchWorktreeCmd.Commands()...)
	return stdout, err
}

func (f *worktreeFixture) create(t *testing.T, name string) worktreeEnvelope {
	t.Helper()
	out, err := runWorktree(t, "create", "--workbench", f.idArg, "--name", name, "--json")
	require.NoError(t, err, out)
	var env worktreeEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	return env
}

func readExclude(t *testing.T, folder string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(folder, ".git", "info", "exclude"))
	require.NoError(t, err)
	return string(b)
}

func TestWorkbenchWorktree_CreateInstallsTheIntegration(t *testing.T) {
	f := newWorktreeFixture(t)
	created := f.create(t, "s1")
	require.True(t, created.Created, "%+v", created)
	assert.Empty(t, created.IntegrationError)
	assert.Equal(t, f.id, created.WorkbenchID)
	assert.FileExists(t, filepath.Join(created.Cwd, ".claude", "settings.local.json"), "hooks and the cleanup permission installed in the worktree")
	assert.DirExists(t, filepath.Join(created.Cwd, ".claude", "skills", "watchtower-workbench"))
	// The registration lives under the main checkout, so the add runs there.
	assert.Contains(t, f.joinedCalls(), f.folder+" :: claude mcp add --scope local watchtower-workbench")
}

func TestWorkbenchWorktree_EnvelopeKeys(t *testing.T) {
	f := newWorktreeFixture(t)
	out, err := runWorktree(t, "create", "--workbench", f.idArg, "--name", "keys", "--json")
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	assert.Equal(t, sorted("workbench_id", "created", "path", "cwd", "branch", "base", "base_branch", "base_dirty",
		"included", "include_warnings", "refused", "refused_detail", "error", "warning", "integration_error"), keysOf(m))

	out, err = runWorktree(t, "forget", "--workbench", f.idArg, "--path", f.folder, "--json")
	require.NoError(t, err)
	m = nil
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	assert.Equal(t, sorted("workbench_id", "forgot", "error"), keysOf(m))
}

func TestWorkbenchWorktree_EnsureReinstallsAndReportsTheCwd(t *testing.T) {
	f := newWorktreeFixture(t)
	c := f.create(t, "s2")
	require.True(t, c.Created)
	bin, ok := gitbin.Locate()
	require.True(t, ok)
	rm := exec.Command(bin, "worktree", "remove", "--force", c.Path)
	rm.Dir = f.folder
	rmOut, rmErr := rm.CombinedOutput()
	require.NoError(t, rmErr, string(rmOut))
	require.NoDirExists(t, c.Path)

	out, err := runWorktree(t, "ensure", "--workbench", f.idArg, "--path", c.Path, "--branch", c.Branch, "--json")
	require.NoError(t, err, out)
	var e worktreeEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &e), out)
	require.True(t, e.Created, "%s", out)
	assert.Equal(t, c.Cwd, e.Cwd)
	assert.Empty(t, e.IntegrationError)
	assert.FileExists(t, filepath.Join(c.Cwd, ".claude", "settings.local.json"))
}

func TestSPARE08_ForgetInLinkedWorktreeKeepsMainRegistration(t *testing.T) {
	f := newWorktreeFixture(t)
	_, _, err := runRootCmd(t, []*cobra.Command{integrateClaudeCodeCmd}, "integrate", "claude-code", "--workbench", f.idArg)
	require.NoError(t, err)
	before := readExclude(t, f.folder)
	c := f.create(t, "s3")
	require.True(t, c.Created)
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	// Forgetting a session whose directory is still there removes nothing.
	out, err := runWorktree(t, "forget", "--workbench", f.idArg, "--path", c.Path, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"forgot": true`)
	assert.DirExists(t, c.Path, "forget never removes the worktree")
	assert.Empty(t, f.joinedCalls(), "forget runs no claude call")
	// The Desktop forgets a session after its directory is removed.
	bin, ok := gitbin.Locate()
	require.True(t, ok)
	rm := exec.Command(bin, "worktree", "remove", "--force", c.Path)
	rm.Dir = f.folder
	rmOut, rmErr := rm.CombinedOutput()
	require.NoError(t, rmErr, string(rmOut))
	require.NoDirExists(t, c.Path)
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()

	out, err = runWorktree(t, "forget", "--workbench", f.idArg, "--path", c.Path, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"forgot": true`)
	assert.Empty(t, f.joinedCalls(), "forget runs no claude call")
	assert.Contains(t, out, `"mcp": "kept: the registration is the main checkout's"`)
	assert.NotContains(t, f.joinedCalls(), "mcp remove", "the registration is the main checkout's")
	after := readExclude(t, f.folder)
	for line := range strings.SplitSeq(strings.TrimSpace(before), "\n") {
		assert.Contains(t, after, line, "a line the main folder needs survives")
	}
	// The main checkout is still registered: its own `mcp get` answers yes.
	_, err = workbenchCommandRunner(context.Background(), f.folder, "claude", "mcp", "get", "watchtower-workbench")
	assert.NoError(t, err, "the main checkout's registration survives the forget")
}

func TestWorkbenchWorktree_ForgetRefusesAPathOutsideTheWorktreesDir(t *testing.T) {
	f := newWorktreeFixture(t)
	out, err := runWorktree(t, "forget", "--workbench", f.idArg, "--path", f.folder, "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"forgot": false`)
	assert.Contains(t, out, "not a session worktree")
	assert.Empty(t, f.joinedCalls())
}

func TestWorkbenchWorktree_UnknownWorkbenchExitsNonZero(t *testing.T) {
	writeActionsConfig(t)
	_, err := runWorktree(t, "create", "--workbench", "999", "--name", "x", "--json")
	require.Error(t, err)
}

func TestWorkbenchWorktree_CreateSkipsANameASessionRowHolds(t *testing.T) {
	f := newWorktreeFixture(t)
	_, database, err := openJiraCmdDB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	// A row of another workbench still names wt/held; its worktree and
	// branch were cleaned up, so only the row keeps the name taken.
	_, err = database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, created_at, worktree_branch, worktree_base)
		VALUES (?, 'claude', 'gone', '/nowhere', 'uuid-gone', '2026-10-14T00:00:00Z', 'wt/held', 'abc')`, other)
	require.NoError(t, err)

	created := f.create(t, "held")
	require.True(t, created.Created, "%+v", created)
	assert.Equal(t, "wt/held-2", created.Branch)
	assert.Equal(t, filepath.Join(f.folder, ".claude", "worktrees", "held-2"), created.Path)
}

// A worktree for a claude session skips codex's install, which starts
// codex's app-server; one for codex, or for no named agent, still gets it.
func TestWorkbenchWorktree_AgentClaudeSkipsTheCodexInstall(t *testing.T) {
	f := newWorktreeFixture(t)
	codexFake := useFakeCmdCodex(t)
	out, err := runWorktree(t, "create", "--workbench", f.idArg, "--name", "cl", "--agent", "claude", "--json")
	require.NoError(t, err, out)
	var env worktreeEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	require.True(t, env.Created, out)
	assert.Empty(t, env.IntegrationError)
	assert.Nil(t, codexFake.ctx, "codex's app-server must not start for a claude worktree")
	assert.FileExists(t, filepath.Join(env.Cwd, ".claude", "settings.local.json"))

	out, err = runWorktree(t, "create", "--workbench", f.idArg, "--name", "cx", "--agent", "codex", "--json")
	require.NoError(t, err, out)
	assert.NotNil(t, codexFake.ctx, "a codex worktree gets codex's install")

	codexFake.ctx = nil
	out, err = runWorktree(t, "create", "--workbench", f.idArg, "--name", "both", "--json")
	require.NoError(t, err, out)
	assert.NotNil(t, codexFake.ctx, "no named agent installs both")

	_, err = runWorktree(t, "create", "--workbench", f.idArg, "--name", "bad", "--agent", "gpt", "--json")
	require.Error(t, err)
}

// An --agent value that is no agent kind of this version (a newer Desktop's
// kind) is refused with agentkind's not-supported text before anything is
// made or installed: never the "installs both" of an empty value (A7b).
func TestWorkbenchWorktree_UnknownAgentIsRefusedAsNotSupported(t *testing.T) {
	f := newWorktreeFixture(t)
	codexFake := useFakeCmdCodex(t)
	path := filepath.Join(f.folder, ".claude", "worktrees", "newer")
	for _, sub := range [][]string{
		{"create", "--workbench", f.idArg, "--name", "newer"},
		{"ensure", "--workbench", f.idArg, "--path", path, "--branch", "wt/newer"},
	} {
		out, err := runWorktree(t, append(sub, "--agent", "gemini", "--json")...)
		require.Error(t, err, out)
		assert.Contains(t, err.Error(), "--agent")
		assert.Contains(t, err.Error(), `agent kind "gemini" is not supported by this version`)
		assert.Empty(t, out, "no envelope: nothing ran")
	}
	assert.NoDirExists(t, path)
	assert.Nil(t, codexFake.ctx, "no integration install for an unsupported agent")
}

// A registered kind this version cannot launch yet (harness.LaunchPending) is
// refused the same way, before anything is made: never codex's trust
// install, which an agent with launch hooks would otherwise get.
func TestWorkbenchWorktree_NotLaunchableAgentIsRefused(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	f := newWorktreeFixture(t)
	codexFake := useFakeCmdCodex(t)
	path := filepath.Join(f.folder, ".claude", "worktrees", "pending")
	for _, sub := range [][]string{
		{"create", "--workbench", f.idArg, "--name", "pending"},
		{"ensure", "--workbench", f.idArg, "--path", path, "--branch", "wt/pending"},
	} {
		out, err := runWorktree(t, append(sub, "--agent", pending, "--json")...)
		require.Error(t, err, out)
		assert.Contains(t, err.Error(), "--agent")
		assert.Contains(t, err.Error(), "not available yet in this version")
		assert.Empty(t, out, "no envelope: nothing ran")
	}
	assert.NoDirExists(t, path)
	assert.Nil(t, codexFake.ctx, "no integration install for an agent not launchable yet")
}

// Copilot's launch hooks are its user-level file, written at each start:
// its worktree gets the shared integration and no Codex trust install.
func TestWorkbenchWorktree_CopilotSkipsTheCodexInstall(t *testing.T) {
	f := newWorktreeFixture(t)
	codexFake := useFakeCmdCodex(t)
	out, err := runWorktree(t, "create", "--workbench", f.idArg, "--name", "example", "--agent", "copilot", "--json")
	require.NoError(t, err, out)
	assert.Nil(t, codexFake.ctx)
}
