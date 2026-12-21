package devpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// BrowserMCPServerName is the name the agent browser's first engine
// registered its MCP server under (`watchtower mcp --browser`, up to
// v0.34). Nothing registers it any more: the agent browser is a skill and an
// allow line (browser_permission.go), and the entry an older install left can
// only fail to start, so it is taken out (UnregisterBrowserMCP).
const BrowserMCPServerName = "watchtower-browser"

// BrowserPlace is the folder the agent browser keys folder by: a folder in a
// linked worktree is its main checkout (whose local scope Claude Code shares
// with it), unless a relative CLAUDE_CONFIG_DIR makes that unknowable.
func BrowserPlace(folder string) string {
	if main, linked := MainCheckout(folder); linked && !relativeClaudeConfigDir() {
		return main
	}
	return folder
}

// UnregisterBrowserMCP removes the first engine's registration from the
// folder's place. removed is false when there is none, or when the entry of
// that name is not ours (isOurBrowserEntry): that one stays. The old entry
// served every workbench at the place; none can use it now, so it goes
// whoever else is there.
func UnregisterBrowserMCP(ctx context.Context, o WorkbenchInstallOptions) (place string, removed bool, err error) {
	if err := o.validate(); err != nil {
		return "", false, err
	}
	o.Folder = BrowserPlace(o.Folder)
	out, on, err := mcpGet(ctx, o, BrowserMCPServerName, true)
	if err == nil && on && isOurBrowserEntry(out) {
		err = mcpRemove(ctx, o, BrowserMCPServerName)
		removed = err == nil
	}
	if errors.Is(err, ErrClaudeNotFound) { // a failed remove names its own command
		err = fmt.Errorf("%w — run it yourself: %s", err, mcpRemoveCommand(o, BrowserMCPServerName))
	}
	return o.Folder, removed, err
}

// isOurBrowserEntry reports whether `claude mcp get`'s answer out describes
// the entry the first engine wrote, whichever watchtower binary wrote it: in
// the local scope, an absolute path with the basename "watchtower" run with
// `mcp --browser`. Output of another shape is not ours, so a doubt keeps the
// entry.
func isOurBrowserEntry(out []byte) bool {
	field := func(name string) string {
		for _, line := range strings.Split(string(bytes.TrimSpace(out)), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), name+": "); ok {
				return v
			}
		}
		return ""
	}
	bin, args := field("Command"), field("Args")
	return strings.HasPrefix(field("Scope"), "Local") &&
		filepath.IsAbs(bin) && filepath.Base(bin) == "watchtower" &&
		(args == "mcp --browser" || strings.HasPrefix(args, "mcp --browser "))
}
