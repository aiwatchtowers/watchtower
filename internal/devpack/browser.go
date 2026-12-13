package devpack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// BrowserMCPServerName is the name the agent browser's MCP server
// (`watchtower mcp --browser --workbench N`) is registered under. It is a
// second server next to WorkbenchMCPServerName, registered only by
// `watchtower browser enable` and never by InstallWorkbench.
const BrowserMCPServerName = "watchtower-browser"

// BrowserOptions is a folder's install options plus what the saved command
// carries so the server opens the database the CLI resolved: the workspace,
// and the config file when it is not the default one ("" leaves it out).
type BrowserOptions struct {
	WorkbenchInstallOptions
	Workspace string
	Config    string
}

func (o BrowserOptions) browserAddArgs() []string {
	args := []string{"mcp", "add", "--scope", "local", BrowserMCPServerName, "--",
		o.Bin, "mcp", "--browser", "--workbench", strconv.FormatInt(o.WorkbenchID, 10)}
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

// BrowserBinding is the browser registration saved in a place. Known: the
// Claude config was read and the entry is a `watchtower mcp --browser`
// command, so WorkbenchID, Workspace and Config are what it runs with.
type BrowserBinding struct {
	Place       string
	Registered  bool
	Known       bool
	WorkbenchID int64
	Workspace   string
	Config      string
}

// serves reports whether the binding is exactly o's: the same workbench, in
// the same workspace and config.
func (b BrowserBinding) serves(o BrowserOptions) bool {
	return b.Registered && b.Known && b.WorkbenchID == o.WorkbenchID && b.Workspace == o.Workspace && b.Config == o.Config
}

// BrowserBoundError refuses to touch a place's registration that is not
// this workbench's, or cannot be told to be.
type BrowserBoundError struct {
	Binding BrowserBinding
	Remove  string // the command to remove it by hand
}

func (e *BrowserBoundError) Error() string {
	b := e.Binding
	if !b.Known {
		return fmt.Sprintf("%s in %s cannot be told to be this workbench's (the Claude config cannot be read, or the entry was not made by `watchtower browser enable`); remove it yourself first: %s",
			BrowserMCPServerName, b.Place, e.Remove)
	}
	where := ""
	if b.Workspace != "" {
		where = fmt.Sprintf(" in workspace %q", b.Workspace)
	}
	return fmt.Sprintf("%s in %s serves workbench %d%s; one main checkout holds one browser registration — run `watchtower browser disable --workbench %d` first",
		BrowserMCPServerName, b.Place, b.WorkbenchID, where, b.WorkbenchID)
}

// ReadBrowserBinding reads the registration in o's place: from the Claude
// config when it can be read, else only whether `claude mcp get` finds one
// (Known false).
func ReadBrowserBinding(ctx context.Context, o BrowserOptions) (BrowserBinding, error) {
	if err := o.validate(); err != nil {
		return BrowserBinding{}, err
	}
	o = o.atPlace()
	b := BrowserBinding{Place: o.Folder}
	if args, found, ok := mcpServerInConfig(claudeConfigPath(), o.Folder, BrowserMCPServerName); ok {
		b.Registered = found
		if found {
			b.WorkbenchID, b.Workspace, b.Config, b.Known = parseBrowserArgs(args)
		}
		return b, nil
	}
	on, err := mcpRegistered(ctx, o.WorkbenchInstallOptions, BrowserMCPServerName)
	if err != nil {
		return b, browserManual(err, "cd "+shellQuote(o.Folder)+" && claude mcp get "+BrowserMCPServerName)
	}
	b.Registered = on
	return b, nil
}

// RegisterBrowserMCP (re)registers the browser server in the folder's place
// and returns the place. Its own registration is replaced, so enabling twice
// leaves one entry and a moved binary is picked up; another workbench's (or
// one it cannot read) is refused with a *BrowserBoundError, never replaced.
func RegisterBrowserMCP(ctx context.Context, o BrowserOptions) (string, error) {
	b, err := ReadBrowserBinding(ctx, o)
	if err != nil {
		return b.Place, err
	}
	o = o.atPlace()
	if b.Registered && !b.serves(o) {
		return o.Folder, &BrowserBoundError{Binding: b, Remove: mcpRemoveCommand(o.WorkbenchInstallOptions, BrowserMCPServerName)}
	}
	if b.Registered {
		if _, err := removeMCPRegistration(ctx, o.WorkbenchInstallOptions, BrowserMCPServerName); err != nil {
			return o.Folder, browserManual(err, browserAddCommand(o))
		}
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
// place when it is o's; removed is false when there was none or it is
// another workbench's (the binding says whose). One it cannot read is
// refused with a *BrowserBoundError.
func UnregisterBrowserMCP(ctx context.Context, o BrowserOptions) (b BrowserBinding, removed bool, err error) {
	b, err = ReadBrowserBinding(ctx, o)
	if err != nil || !b.Registered {
		return b, false, err
	}
	o = o.atPlace()
	if !b.Known {
		return b, false, &BrowserBoundError{Binding: b, Remove: mcpRemoveCommand(o.WorkbenchInstallOptions, BrowserMCPServerName)}
	}
	if !b.serves(o) {
		return b, false, nil
	}
	removed, err = removeMCPRegistration(ctx, o.WorkbenchInstallOptions, BrowserMCPServerName)
	if err != nil {
		return b, false, browserManual(err, mcpRemoveCommand(o.WorkbenchInstallOptions, BrowserMCPServerName))
	}
	return b, removed, nil
}

// RemoveBrowserForFolder is the uninstall path's part (PROJ-02): the folder
// leaves the workbench, so its place's browser registration goes when it is
// this workbench's and no other folder of the workbench (others) in the
// same place still has the workbench installed. Another workbench's entry,
// or one it cannot read, stays.
func RemoveBrowserForFolder(ctx context.Context, o BrowserOptions, others []string) error {
	if err := o.validate(); err != nil {
		return err
	}
	place := BrowserPlace(o.Folder)
	for _, other := range others {
		if other == o.Folder || BrowserPlace(other) != place {
			continue
		}
		if browserStillNeeded(other, o.WorkbenchID) {
			return nil
		}
	}
	_, _, err := UnregisterBrowserMCP(ctx, o)
	var bound *BrowserBoundError
	if errors.As(err, &bound) {
		return nil
	}
	return err
}

// browserStillNeeded reports whether folder still has workbench id
// installed; a folder whose settings cannot be read counts as needing it,
// so the shared entry is kept rather than taken from under it.
func browserStillNeeded(folder string, id int64) bool {
	installed, err := HasSessionStartHook(folder, id)
	return err != nil || installed
}

// parseBrowserArgs reads the workbench, workspace and config off a saved
// `watchtower mcp --browser` argument list; ok is false for anything else.
func parseBrowserArgs(args []string) (wb int64, workspace, config string, ok bool) {
	if !slices.Contains(args, "--browser") {
		return 0, "", "", false
	}
	for i := 0; i < len(args); i++ {
		name, val, inline := strings.Cut(args[i], "=")
		if name != "--workbench" && name != "--workspace" && name != "--config" {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				return 0, "", "", false
			}
			i++
			val = args[i]
		}
		switch name {
		case "--workbench":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return 0, "", "", false
			}
			wb = n
		case "--workspace":
			workspace = val
		case "--config":
			config = val
		}
	}
	return wb, workspace, config, wb > 0
}

// mcpServerInConfig reads projects[project].mcpServers[server] from the
// Claude config. ok is false on any read or shape error; found is false
// when the file is well-formed and holds no such server.
func mcpServerInConfig(configPath, project, server string) (args []string, found, ok bool) {
	if configPath == "" {
		return nil, false, false
	}
	b, err := os.ReadFile(configPath)
	if err != nil {
		return nil, false, false
	}
	var cfg struct {
		Projects map[string]struct {
			MCPServers map[string]struct {
				Args []string `json:"args"`
			} `json:"mcpServers"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, false, false
	}
	srv, found := cfg.Projects[project].MCPServers[server]
	return srv.Args, found, true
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
