package devpack

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serverClaude is a claude CLI fake that keeps any number of local-scope
// servers per folder, resolving a linked worktree to its main checkout like
// the real CLI.
type serverClaude struct {
	mu      sync.Mutex
	servers map[string]map[string][]string // folder -> server -> add args
	calls   [][]string
	missing bool
}

func newServerClaude(t *testing.T) *serverClaude {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	return &serverClaude{servers: map[string]map[string][]string{}}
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
		return nil, nil
	case "remove": // remove --scope local NAME
		server := args[len(args)-1]
		if _, ok := in[server]; !ok {
			return []byte("No local-scoped MCP server found"), ErrCommandExit
		}
		delete(in, server)
		return nil, nil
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
		"/tmp/acme bin/watchtower", "mcp", "--browser"}, f.servers[folder][BrowserMCPServerName],
		"the entry names no workbench: the server takes it from the session")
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
	_, on, err := BrowserRegistered(context.Background(), o)
	require.NoError(t, err)
	assert.True(t, on)
}

// The entry names no workbench, so another workbench's enable at the same
// place replaces it (last wins) and its disable removes it: one entry serves
// every workbench there (fix round 2, items 1-2).
func TestBrowserMCP_OneEntryPerPlaceForEveryWorkbench(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newServerClaude(t)
	a, b := browserOpts(main, f), browserOpts(wt, f)
	b.WorkbenchID = 8

	_, err := RegisterBrowserMCP(context.Background(), a)
	require.NoError(t, err)
	_, err = RegisterBrowserMCP(context.Background(), b)
	require.NoError(t, err)
	assert.Len(t, f.servers[main], 1)
	place, removed, err := UnregisterBrowserMCP(context.Background(), b)
	require.NoError(t, err)
	assert.True(t, removed)
	assert.Equal(t, main, place)
	assert.NotContains(t, f.servers[main], BrowserMCPServerName)
}

func TestBrowserMCP_DisableRemovesOnlyTheBrowserServer(t *testing.T) {
	folder := t.TempDir()
	f := newServerClaude(t)
	f.servers[folder] = map[string][]string{WorkbenchMCPServerName: {"mcp"}, "other": {"mcp"}}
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

// Only the CLI's not-found text is "absent": any other failed `mcp get`
// (a broken config, a crash) is an error that status and uninstall report,
// never a silent "not registered" (fix round 3, item 3). The line must name
// the queried server (fix round 4, item 1).
func TestBrowserMCP_OnlyNotFoundIsAbsent(t *testing.T) {
	folder := t.TempDir()
	for _, tc := range []struct {
		out    string
		absent bool
	}{
		{`No MCP server named "watchtower-browser". Configured servers: none`, true},
		{"No MCP server found with name: watchtower-browser", true},
		{"No MCP server found with name: watchtower-browser\n", true},
		{`No MCP server named "watchtower-workbench".`, false},
		{`No MCP server named "watchtower-browser-old".`, false},
		{"No MCP server found with name: watchtower-browser-old", false},
		{"Error: config file is not valid JSON", false},
		{"", false},
	} {
		var calls [][]string
		o := BrowserOptions{WorkbenchInstallOptions: WorkbenchInstallOptions{WorkbenchID: 1, Folder: folder, Bin: "/tmp/acme/watchtower",
			Run: func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
				calls = append(calls, args)
				return []byte(tc.out), ErrCommandExit
			}}}
		_, on, err := BrowserRegistered(context.Background(), o)
		_, removed, uerr := UnregisterBrowserMCP(context.Background(), o)
		assert.False(t, on, tc.out)
		assert.False(t, removed, tc.out)
		if tc.absent {
			assert.NoError(t, err, tc.out)
			assert.NoError(t, uerr, tc.out)
		} else {
			assert.ErrorIs(t, err, ErrCommandExit, tc.out)
			assert.ErrorIs(t, uerr, ErrCommandExit, tc.out)
		}
		for _, c := range calls {
			assert.NotContains(t, c, "remove", tc.out)
		}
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

	_, _, err = BrowserRegistered(context.Background(), o)
	assert.ErrorIs(t, err, ErrClaudeNotFound)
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
		"/tmp/acme bin/watchtower", "mcp", "--browser", "--workspace", "acme-two", "--config", "/tmp/acme/config.yaml"},
		f.servers[folder][BrowserMCPServerName])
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
