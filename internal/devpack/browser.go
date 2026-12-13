package devpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// BrowserMCPServerName is the name the agent browser's MCP server
// (`watchtower mcp --browser`) is registered under. It is a second server
// next to WorkbenchMCPServerName, registered only by `watchtower browser
// enable` and never by InstallWorkbench. The entry names no workbench: the
// server takes it from the terminal session it runs in, so one entry at a
// place serves every workbench whose sessions run there.
const BrowserMCPServerName = "watchtower-browser"

// BrowserOptions is a folder's install options plus what the saved command
// carries so the server opens the database the CLI resolved: the workspace
// and the config file, each only when it differs from the default ("" leaves
// it out). WorkbenchID is only the caller's; the entry does not carry it.
type BrowserOptions struct {
	WorkbenchInstallOptions
	Workspace string
	Config    string
}

func (o BrowserOptions) browserAddArgs() []string {
	args := []string{"mcp", "add", "--scope", "local", BrowserMCPServerName, "--", o.Bin, "mcp", "--browser"}
	if o.Workspace != "" {
		args = append(args, "--workspace", o.Workspace)
	}
	if o.Config != "" {
		args = append(args, "--config", o.Config)
	}
	return args
}

// BrowserPlace is where folder's browser registration lives: a folder in a
// linked worktree shares its main checkout's local scope (as for
// registerWorkbenchMCP), unless a relative CLAUDE_CONFIG_DIR makes that
// unknowable. Folders with the same place share one registration.
func BrowserPlace(folder string) string {
	if main, linked := MainCheckout(folder); linked && !relativeClaudeConfigDir() {
		return main
	}
	return folder
}

func (o BrowserOptions) atPlace() BrowserOptions {
	o.Folder = BrowserPlace(o.Folder)
	return o
}

// BrowserRegistered reports whether the folder's place has the browser
// registered (`claude mcp get`), and the place.
func BrowserRegistered(ctx context.Context, o BrowserOptions) (place string, on bool, err error) {
	if err := o.validate(); err != nil {
		return "", false, err
	}
	o = o.atPlace()
	on, err = mcpGet(ctx, o.WorkbenchInstallOptions, BrowserMCPServerName, true)
	if err != nil {
		return o.Folder, false, browserManual(err, "cd "+shellQuote(o.Folder)+" && claude mcp get "+BrowserMCPServerName)
	}
	return o.Folder, on, nil
}

// RegisterBrowserMCP (re)registers the browser server in the folder's place
// and returns the place: a present entry is removed, then added, so enabling
// twice leaves one entry and a moved binary, workspace or config is picked
// up (the last enable at a place wins).
func RegisterBrowserMCP(ctx context.Context, o BrowserOptions) (string, error) {
	if err := o.validate(); err != nil {
		return "", err
	}
	o = o.atPlace()
	if _, err := removeMCPRegistration(ctx, o.WorkbenchInstallOptions, BrowserMCPServerName, true); err != nil {
		return o.Folder, browserManual(err, browserAddCommand(o))
	}
	if out, err := o.Run(ctx, o.Folder, "claude", o.browserAddArgs()...); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			err = ErrClaudeNotFound
		} else {
			err = fmt.Errorf("claude mcp add: %w: %s", err, bytes.TrimSpace(out))
		}
		return o.Folder, browserManual(err, browserAddCommand(o))
	}
	return o.Folder, nil
}

// UnregisterBrowserMCP removes the browser registration in the folder's
// place; removed is false when there was none. The entry serves every
// workbench at that place, so this turns the browser off for all of them.
func UnregisterBrowserMCP(ctx context.Context, o BrowserOptions) (place string, removed bool, err error) {
	if err := o.validate(); err != nil {
		return "", false, err
	}
	o = o.atPlace()
	removed, err = removeMCPRegistration(ctx, o.WorkbenchInstallOptions, BrowserMCPServerName, true)
	if err != nil {
		return o.Folder, false, browserManual(err, mcpRemoveCommand(o.WorkbenchInstallOptions, BrowserMCPServerName))
	}
	return o.Folder, removed, nil
}

// browserManual adds the command to run by hand to a missing claude CLI
// (a failed remove already names its own).
func browserManual(err error, command string) error {
	if errors.Is(err, ErrClaudeNotFound) {
		return fmt.Errorf("%w — run it yourself: %s", err, command)
	}
	return err
}

func browserAddCommand(o BrowserOptions) string {
	args := o.browserAddArgs()
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return "cd " + shellQuote(o.Folder) + " && claude " + strings.Join(quoted, " ")
}
