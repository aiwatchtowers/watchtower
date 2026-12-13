package devpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// BrowserMCPServerName is the name the agent browser's MCP server
// (`watchtower mcp --browser --workbench N`) is registered under. It is a
// second server next to WorkbenchMCPServerName, registered only by
// `watchtower browser enable` and never by InstallWorkbench.
const BrowserMCPServerName = "watchtower-browser"

func (o WorkbenchInstallOptions) browserAddArgs() []string {
	return []string{"mcp", "add", "--scope", "local", BrowserMCPServerName, "--",
		o.Bin, "mcp", "--browser", "--workbench", strconv.FormatInt(o.WorkbenchID, 10)}
}

// browserFolder is where the browser server's registration lives: a folder
// in a linked worktree shares its main checkout's local scope (as for
// registerWorkbenchMCP), unless a relative CLAUDE_CONFIG_DIR makes that
// unknowable.
func (o WorkbenchInstallOptions) browserFolder() WorkbenchInstallOptions {
	if main, linked := MainCheckout(o.Folder); linked && !relativeClaudeConfigDir() {
		o.Folder = main
	}
	return o
}

// RegisterBrowserMCP (re)registers the browser server in the folder's local
// scope and returns the folder the registration went to (the main checkout
// for a linked worktree). An existing registration is replaced, so enabling
// twice leaves one entry and a moved binary is picked up.
func RegisterBrowserMCP(ctx context.Context, o WorkbenchInstallOptions) (string, error) {
	if err := o.validate(); err != nil {
		return "", err
	}
	o = o.browserFolder()
	if _, err := removeMCPRegistration(ctx, o, BrowserMCPServerName); err != nil {
		return o.Folder, browserManual(err, browserAddCommand(o))
	}
	if out, err := o.Run(ctx, o.Folder, "claude", o.browserAddArgs()...); err != nil {
		return o.Folder, browserManual(fmt.Errorf("claude mcp add: %w: %s", err, bytes.TrimSpace(out)), browserAddCommand(o))
	}
	return o.Folder, nil
}

// UnregisterBrowserMCP removes the browser server's registration, and only
// that one; removed is false when there was none.
func UnregisterBrowserMCP(ctx context.Context, o WorkbenchInstallOptions) (bool, error) {
	if err := o.validate(); err != nil {
		return false, err
	}
	o = o.browserFolder()
	removed, err := removeMCPRegistration(ctx, o, BrowserMCPServerName)
	if err != nil {
		return false, browserManual(err, mcpRemoveCommand(o, BrowserMCPServerName))
	}
	return removed, nil
}

// BrowserMCPRegistered reports whether the folder (its main checkout for a
// linked worktree) has the browser server registered.
func BrowserMCPRegistered(ctx context.Context, o WorkbenchInstallOptions) (bool, error) {
	if err := o.validate(); err != nil {
		return false, err
	}
	return mcpRegistered(ctx, o.browserFolder(), BrowserMCPServerName)
}

// browserManual adds the command to run by hand to a missing claude CLI
// (a failed remove already names its own).
func browserManual(err error, command string) error {
	if errors.Is(err, ErrClaudeNotFound) {
		return fmt.Errorf("%w — run it yourself: %s", err, command)
	}
	return err
}

func browserAddCommand(o WorkbenchInstallOptions) string {
	args := o.browserAddArgs()
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return "cd " + shellQuote(o.Folder) + " && claude " + strings.Join(quoted, " ")
}
