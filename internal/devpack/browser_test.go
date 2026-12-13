package devpack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serverClaude is a claude CLI fake that keeps any number of local-scope
// servers per folder, resolving a linked worktree to its main checkout like
// the real CLI, and writes them to the Claude config the seam points at.
type serverClaude struct {
	mu      sync.Mutex
	servers map[string]map[string][]string // folder -> server -> add args
	calls   [][]string
	missing bool
	config  string
}

// newServerClaude points the config seam at a temp file the fake keeps in
// step; unreadable leaves the seam at "" (the config cannot be read).
func newServerClaude(t *testing.T) *serverClaude {
	t.Helper()
	f := &serverClaude{servers: map[string]map[string][]string{}, config: filepath.Join(t.TempDir(), "claude.json")}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(f.config))
	prev := claudeConfigPath
	claudeConfigPath = func() string { return f.config }
	t.Cleanup(func() { claudeConfigPath = prev })
	f.save(t)
	return f
}

// unreadableClaudeConfig makes the Claude config unreadable to the code
// under test (newServerClaude's cleanup restores the seam).
func unreadableClaudeConfig() {
	claudeConfigPath = func() string { return "" }
}

func (f *serverClaude) save(t *testing.T) {
	t.Helper()
	require.NoError(t, f.write())
}

// write stores the servers as the real CLI does: projects[folder].mcpServers[name] = {command, args}.
func (f *serverClaude) write() error {
	projects := map[string]any{}
	for dir, in := range f.servers {
		servers := map[string]any{}
		for name, add := range in {
			sep := slices.Index(add, "--")
			entry := map[string]any{"type": "stdio"}
			if sep >= 0 && sep+1 < len(add) {
				entry["command"], entry["args"] = add[sep+1], add[sep+2:]
			}
			servers[name] = entry
		}
		projects[dir] = map[string]any{"mcpServers": servers}
	}
	b, err := json.Marshal(map[string]any{"projects": projects})
	if err != nil {
		return err
	}
	return os.WriteFile(f.config, b, 0o600)
}

func (f *serverClaude) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{dir, name}, args...))
	if f.missing {
		return nil, fmt.Errorf("exec: %q: %w", name, exec.ErrNotFound)
	}
	if main, linked := MainCheckout(dir); linked {
		dir = main
	}
	if len(args) >= 2 && args[0] == "--setting-sources" && args[1] == "project,local" {
		args = args[2:]
	} else if len(args) > 1 && args[1] == "get" {
		return nil, fmt.Errorf("mcp get without --setting-sources project,local: %v", args)
	}
	if name != "claude" || len(args) < 3 || args[0] != "mcp" {
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
	in := f.servers[dir]
	switch args[1] {
	case "get":
		if _, ok := in[args[2]]; ok {
			return []byte(args[2] + ":\n  Scope: Local config"), nil
		}
		return []byte("No MCP server found with name: " + args[2]), ErrCommandExit
	case "add": // add --scope local NAME -- ...
		server := args[4]
		if _, ok := in[server]; ok {
			return []byte("MCP server " + server + " already exists in local config"), ErrCommandExit
		}
		if in == nil {
			in = map[string][]string{}
			f.servers[dir] = in
		}
		in[server] = args
		return nil, f.write()
	case "remove": // remove --scope local NAME
		server := args[len(args)-1]
		if _, ok := in[server]; !ok {
			return []byte("No local-scoped MCP server found"), ErrCommandExit
		}
		delete(in, server)
		return nil, f.write()
	}
	return nil, fmt.Errorf("unexpected command %v", args)
}

func (f *serverClaude) adds() int {
	n := 0
	for _, c := range f.calls {
		if slices.Contains(c, "add") {
			n++
		}
	}
	return n
}

func browserOpts(folder string, f *serverClaude) BrowserOptions {
	return BrowserOptions{WorkbenchInstallOptions: WorkbenchInstallOptions{WorkbenchID: 7, Folder: folder, Bin: "/tmp/acme bin/watchtower", Run: f.run}}
}

func TestBrowserMCP_RegistersInThePlainFolder(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)

	got, err := RegisterBrowserMCP(context.Background(), browserOpts(folder, f))
	require.NoError(t, err)
	assert.Equal(t, folder, got)
	assert.Equal(t, []string{"mcp", "add", "--scope", "local", BrowserMCPServerName, "--",
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--workbench", "7"}, f.servers[folder][BrowserMCPServerName])
}

func TestBrowserMCP_LinkedWorktreeRegistersInTheMainCheckout(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newServerClaude(t)

	got, err := RegisterBrowserMCP(context.Background(), browserOpts(wt, f))
	require.NoError(t, err)
	assert.Equal(t, main, got, "a linked worktree shares the main checkout's local scope")
	for _, c := range f.calls {
		assert.Equal(t, main, c[0], "every claude call runs in the main checkout: %v", c)
	}
	assert.Contains(t, f.servers[main], BrowserMCPServerName)
}

func TestBrowserMCP_EnableTwiceKeepsOneRegistration(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)
	o := browserOpts(folder, f)

	_, err := RegisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)
	o.Bin = "/tmp/acme moved/watchtower" // a moved binary is picked up
	_, err = RegisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)

	assert.Len(t, f.servers[folder], 1)
	assert.Equal(t, "/tmp/acme moved/watchtower", f.servers[folder][BrowserMCPServerName][6])
	assert.Equal(t, 2, f.adds())
	b, err := ReadBrowserBinding(context.Background(), o)
	require.NoError(t, err)
	assert.True(t, b.serves(o))
}

func TestBrowserMCP_DisableRemovesOnlyTheBrowserServer(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)
	f.servers[folder] = map[string][]string{WorkbenchMCPServerName: {"mcp"}, "other": {"mcp"}}
	f.save(t)
	o := browserOpts(folder, f)
	_, err := RegisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)

	_, removed, err := UnregisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)
	assert.True(t, removed)
	assert.NotContains(t, f.servers[folder], BrowserMCPServerName)
	assert.Contains(t, f.servers[folder], WorkbenchMCPServerName)
	assert.Contains(t, f.servers[folder], "other")
}

func TestBrowserMCP_DisableWhenAbsentIsNoOp(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)

	_, removed, err := UnregisterBrowserMCP(context.Background(), browserOpts(folder, f))
	require.NoError(t, err)
	assert.False(t, removed)
	for _, c := range f.calls {
		assert.NotContains(t, c, "remove", "nothing to remove: %v", c)
	}
}

func TestBrowserMCP_ClaudeMissingNamesTheManualCommand(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)
	o := browserOpts(folder, f)
	_, err := RegisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)
	f.missing = true

	_, err = RegisterBrowserMCP(context.Background(), o)
	require.ErrorIs(t, err, ErrClaudeNotFound)
	assert.Contains(t, err.Error(), "mcp add --scope local "+BrowserMCPServerName)

	_, _, err = UnregisterBrowserMCP(context.Background(), o)
	require.ErrorIs(t, err, ErrClaudeNotFound)
	assert.Contains(t, err.Error(), "claude mcp remove --scope local "+BrowserMCPServerName)

	unreadableClaudeConfig()
	_, err = ReadBrowserBinding(context.Background(), o)
	assert.True(t, errors.Is(err, ErrClaudeNotFound))
}

func TestBrowserMCP_RefusesBadOptions(t *testing.T) {
	f := newServerClaude(t)
	o := browserOpts("relative/folder", f)
	_, err := RegisterBrowserMCP(context.Background(), o)
	require.Error(t, err)
	assert.Empty(t, f.calls)
}

// The saved command carries the workspace and the non-default config the CLI
// resolved, so the server opens the same database (fix round 1, item 4).
func TestBrowserMCP_CarriesWorkspaceAndConfig(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)
	o := browserOpts(folder, f)
	o.Workspace, o.Config = "acme-two", "/tmp/acme/config.yaml"

	_, err := RegisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)
	assert.Equal(t, []string{"mcp", "add", "--scope", "local", BrowserMCPServerName, "--",
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--workbench", "7", "--workspace", "acme-two", "--config", "/tmp/acme/config.yaml"},
		f.servers[folder][BrowserMCPServerName])
	b, err := ReadBrowserBinding(context.Background(), o)
	require.NoError(t, err)
	assert.Equal(t, BrowserBinding{Place: folder, Registered: true, Known: true, WorkbenchID: 7, Workspace: "acme-two", Config: "/tmp/acme/config.yaml"}, b)
}

// One main checkout holds one browser registration: enabling another
// workbench there is refused naming the bound one, never a silent replace;
// disable for the other workbench leaves it (item 5).
func TestBrowserMCP_AnotherWorkbenchsBindingIsNeverReplacedOrRemoved(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newServerClaude(t)
	first := browserOpts(main, f)
	first.Workspace = "acme"
	_, err := RegisterBrowserMCP(context.Background(), first)
	require.NoError(t, err)
	saved := slices.Clone(f.servers[main][BrowserMCPServerName])

	second := browserOpts(wt, f)
	second.WorkbenchID, second.Workspace = 9, "acme"
	_, err = RegisterBrowserMCP(context.Background(), second)
	var bound *BrowserBoundError
	require.ErrorAs(t, err, &bound)
	assert.Contains(t, err.Error(), "serves workbench 7")
	assert.Contains(t, err.Error(), "browser disable --workbench 7")
	assert.Equal(t, saved, f.servers[main][BrowserMCPServerName], "the bound entry is untouched")

	otherWS := first
	otherWS.Workspace = "acme-two"
	_, err = RegisterBrowserMCP(context.Background(), otherWS)
	require.ErrorAs(t, err, &bound, "the same id in another workspace is another workbench")

	b, removed, err := UnregisterBrowserMCP(context.Background(), second)
	require.NoError(t, err)
	assert.False(t, removed)
	assert.Equal(t, int64(7), b.WorkbenchID, "the binding says whose it is")
	assert.Equal(t, saved, f.servers[main][BrowserMCPServerName])

	_, removed, err = UnregisterBrowserMCP(context.Background(), first)
	require.NoError(t, err)
	assert.True(t, removed)
}

// A registration whose binding cannot be read (unreadable config, or an
// entry made by hand) fails closed: enable and disable refuse and name the
// command to remove it by hand.
func TestBrowserMCP_UnknownBindingFailsClosed(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)
	f.servers[folder] = map[string][]string{BrowserMCPServerName: {"mcp", "add", "--scope", "local", BrowserMCPServerName, "--", "npx", "@playwright/mcp"}}
	f.save(t)
	o := browserOpts(folder, f)

	b, err := ReadBrowserBinding(context.Background(), o)
	require.NoError(t, err)
	assert.True(t, b.Registered)
	assert.False(t, b.Known)
	_, err = RegisterBrowserMCP(context.Background(), o)
	var bound *BrowserBoundError
	require.ErrorAs(t, err, &bound)
	assert.Contains(t, err.Error(), "claude mcp remove --scope local "+BrowserMCPServerName)
	_, _, err = UnregisterBrowserMCP(context.Background(), o)
	require.ErrorAs(t, err, &bound)
	assert.Contains(t, f.servers[folder], BrowserMCPServerName)

	unreadableClaudeConfig()
	b, err = ReadBrowserBinding(context.Background(), o)
	require.NoError(t, err)
	assert.True(t, b.Registered, "claude mcp get still finds it")
	assert.False(t, b.Known)
	_, err = RegisterBrowserMCP(context.Background(), o)
	require.ErrorAs(t, err, &bound)
}

// The uninstall path (PROJ-02) takes out this workbench's binding, keeps
// another workbench's, and keeps a shared one while another folder of the
// workbench in the same place still has the workbench installed (item 6).
func TestBrowserMCP_RemoveForFolder(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newServerClaude(t)
	o := browserOpts(wt, f)
	_, err := RegisterBrowserMCP(context.Background(), o)
	require.NoError(t, err)
	_, err = InstallSessionStartHook(main, testHookCmd, 7)
	require.NoError(t, err)

	require.NoError(t, RemoveBrowserForFolder(context.Background(), o, []string{main, wt}))
	assert.Contains(t, f.servers[main], BrowserMCPServerName, "the main checkout still has the workbench and needs the entry")

	_, err = RemoveSessionStartHook(main, 7)
	require.NoError(t, err)
	require.NoError(t, RemoveBrowserForFolder(context.Background(), o, []string{main, wt}))
	assert.NotContains(t, f.servers[main], BrowserMCPServerName, "no folder there needs it any more")

	other := browserOpts(main, f)
	other.WorkbenchID = 9
	_, err = RegisterBrowserMCP(context.Background(), other)
	require.NoError(t, err)
	require.NoError(t, RemoveBrowserForFolder(context.Background(), o, nil))
	assert.Contains(t, f.servers[main], BrowserMCPServerName, "another workbench's binding stays")
}

// A relative CLAUDE_CONFIG_DIR makes the main checkout's scope unknowable:
// every folder is its own place (item 9).
func TestBrowserPlace_RelativeConfigDirKeepsFolders(t *testing.T) {
	main, wt := linkedWorktree(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/acme-claude")
	assert.Equal(t, main, BrowserPlace(wt))
	t.Setenv("CLAUDE_CONFIG_DIR", "acme-claude")
	assert.Equal(t, wt, BrowserPlace(wt))
}
