package devpack

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oldEntry is what `claude mcp get watchtower-browser` prints for a stdio
// server in scope, run as command with args (claude 2.1.352).
func oldEntry(scope, command, args string) string {
	return "watchtower-browser:\n  Scope: " + scope + "\n  Status: ✘ Failed to connect\n  Type: stdio\n" +
		"  Command: " + command + "\n  Args: " + args + "\n\n" +
		"To remove this server, run: claude mcp remove watchtower-browser -s local\n"
}

const localScope = "Local config (private to you in this project)"

// getClaude is a claude CLI whose `mcp get` answers out with getErr and whose
// `mcp remove` answers removeErr.
type getClaude struct {
	out               string
	getErr, removeErr error
	dirs              []string
	removes           [][]string
}

func (f *getClaude) run(_ context.Context, dir, _ string, args ...string) ([]byte, error) {
	f.dirs = append(f.dirs, dir)
	if slices.Contains(args, "remove") {
		f.removes = append(f.removes, args)
		return nil, f.removeErr
	}
	return []byte(f.out), f.getErr
}

func (f *getClaude) unregister(folder string) (string, bool, error) {
	return UnregisterBrowserMCP(context.Background(), WorkbenchInstallOptions{WorkbenchID: 7, Folder: folder,
		Bin: "/tmp/acme bin/watchtower", Run: f.run})
}

// The entry the first engine wrote goes, whichever watchtower binary wrote
// it and whatever workspace and config it carries; only that server is named.
func TestUnregisterBrowserMCP_TakesOurEntry(t *testing.T) {
	folder := t.TempDir()
	for _, out := range []string{
		oldEntry(localScope, "/tmp/acme bin/watchtower", "mcp --browser"),
		oldEntry(localScope, "/opt/old/watchtower", "mcp --browser --workspace acme --config /tmp/a b/config.yaml"),
	} {
		f := &getClaude{out: out}
		place, removed, err := f.unregister(folder)
		require.NoError(t, err)
		assert.Equal(t, folder, place)
		assert.True(t, removed, out)
		assert.Equal(t, [][]string{{"mcp", "remove", "--scope", "local", BrowserMCPServerName}}, f.removes)
	}
}

// A foreign server of the same name stays, and so does one whose
// description is not understood.
func TestUnregisterBrowserMCP_ForeignEntryStays(t *testing.T) {
	ours, args := "/opt/acme/watchtower", "mcp --browser"
	for name, out := range map[string]string{
		"another binary":    oldEntry(localScope, "/opt/acme/acme-browser", args),
		"a bare name":       oldEntry(localScope, "watchtower", args),
		"other arguments":   oldEntry(localScope, ours, "mcp --workbench 3"),
		"a longer flag":     oldEntry(localScope, ours, "mcp --browser-x"),
		"the project scope": oldEntry("Project config (shared via .mcp.json)", ours, args),
		"a url":             "watchtower-browser:\n  Scope: " + localScope + "\n  Type: http\n  URL: https://example.com/mcp\n",
		"unknown output":    "watchtower-browser is fine",
		"no output":         "",
	} {
		f := &getClaude{out: out}
		_, removed, err := f.unregister(t.TempDir())
		require.NoError(t, err, name)
		assert.False(t, removed, name)
		assert.Empty(t, f.removes, name)
	}
}

// A linked worktree's entry is its main checkout's.
func TestUnregisterBrowserMCP_LinkedWorktreeUsesTheMainCheckout(t *testing.T) {
	main, wt := linkedWorktree(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	f := &getClaude{out: oldEntry(localScope, "/opt/acme/watchtower", "mcp --browser")}
	place, removed, err := f.unregister(wt)
	require.NoError(t, err)
	assert.Equal(t, main, place)
	assert.True(t, removed)
	assert.Equal(t, []string{main, main}, f.dirs)
}

// Only the CLI's not-found text for this very name is "absent": any other
// failed `mcp get` (a broken config, a crash) is an error.
func TestUnregisterBrowserMCP_OnlyNotFoundIsAbsent(t *testing.T) {
	for out, absent := range map[string]bool{
		`No MCP server named "watchtower-browser". Configured servers: none`: true,
		"No MCP server found with name: watchtower-browser":                  true,
		"No MCP server found with name: watchtower-browser\n":                true,
		`No MCP server named "watchtower-workbench".`:                        false,
		`No MCP server named "watchtower-browser-old".`:                      false,
		"No MCP server found with name: watchtower-browser-old":              false,
		"Error: config file is not valid JSON":                               false,
		"":                                                                   false,
	} {
		f := &getClaude{out: out, getErr: ErrCommandExit}
		_, removed, err := f.unregister(t.TempDir())
		assert.False(t, removed, out)
		assert.Empty(t, f.removes, out)
		if absent {
			assert.NoError(t, err, out)
		} else {
			assert.ErrorIs(t, err, ErrCommandExit, out)
		}
	}
}

// No claude CLI, a failed remove and bad options are errors; the first two
// name the command to run by hand.
func TestUnregisterBrowserMCP_Failures(t *testing.T) {
	const byHand = "claude mcp remove --scope local " + BrowserMCPServerName
	f := &getClaude{getErr: fmt.Errorf("exec: %w", exec.ErrNotFound)}
	_, removed, err := f.unregister(t.TempDir())
	require.ErrorIs(t, err, ErrClaudeNotFound)
	assert.ErrorContains(t, err, byHand)
	assert.False(t, removed)

	f = &getClaude{out: oldEntry(localScope, "/opt/acme/watchtower", "mcp --browser"), removeErr: ErrCommandExit}
	_, removed, err = f.unregister(t.TempDir())
	require.ErrorIs(t, err, ErrCommandExit)
	assert.ErrorContains(t, err, byHand)
	assert.False(t, removed)

	f = &getClaude{}
	_, _, err = f.unregister("relative/folder")
	require.Error(t, err)
	assert.Empty(t, f.dirs)
}

// A relative CLAUDE_CONFIG_DIR makes the main checkout's scope unknowable:
// every folder is its own place.
func TestBrowserPlace_RelativeConfigDirKeepsFolders(t *testing.T) {
	main, wt := linkedWorktree(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/acme-claude")
	assert.Equal(t, main, BrowserPlace(wt))
	t.Setenv("CLAUDE_CONFIG_DIR", "acme-claude")
	assert.Equal(t, wt, BrowserPlace(wt))
}
