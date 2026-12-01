package devpack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Claude Code keys the `local` MCP scope of a linked git worktree under the
// MAIN checkout's path, so a registration made from a worktree is the main
// checkout's. These helpers tell whether a folder is inside a linked
// worktree and read, never write, Claude's config to see whether the main
// checkout already holds this install's registration.

// claudeConfigPath is Claude Code's private config file; a test seam.
var claudeConfigPath = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude.json")
}

// MainCheckout reports whether folder lies in a linked git worktree and, when
// it does, the same place in the main checkout (the common git dir's parent,
// plus folder's path below the worktree top). It reads files only: a linked
// worktree's `.git` is a file naming its admin dir, and that dir's
// `commondir` names the repository's. A plain checkout, a submodule, a bare
// repository or anything unreadable reports linked=false, so the caller keeps
// its ordinary behaviour.
func MainCheckout(folder string) (main string, linked bool) {
	top := folder
	for {
		if _, err := os.Lstat(filepath.Join(top, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(top)
		if parent == top {
			return "", false
		}
		top = parent
	}
	adminDir, ok := linkedAdminDir(filepath.Join(top, ".git"), top)
	if !ok {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(adminDir, "commondir"))
	if err != nil {
		return "", false
	}
	common := strings.TrimSpace(string(b))
	if !filepath.IsAbs(common) {
		common = filepath.Join(adminDir, common)
	}
	common = filepath.Clean(common)
	if filepath.Base(common) != ".git" {
		return "", false
	}
	rel, err := filepath.Rel(top, folder)
	if err != nil {
		return "", false
	}
	return filepath.Join(filepath.Dir(common), rel), true
}

// linkedAdminDir returns the admin dir a worktree's `.git` file points at;
// ok is false when `.git` is a directory or not a gitdir pointer.
func linkedAdminDir(gitPath, top string) (string, bool) {
	b, err := os.ReadFile(gitPath)
	if err != nil {
		return "", false
	}
	dir, found := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !found {
		return "", false
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(top, dir)
	}
	return filepath.Clean(dir), true
}

// mcpRegisteredInConfig reads projects[project].mcpServers[watchtower-workbench]
// from the Claude config. ok is false on any read or shape error; found is
// false when the file is well-formed and holds no such server.
func mcpRegisteredInConfig(configPath, project string) (args []string, command string, found, ok bool) {
	if configPath == "" {
		return nil, "", false, false
	}
	b, err := os.ReadFile(configPath)
	if err != nil {
		return nil, "", false, false
	}
	var cfg struct {
		Projects map[string]struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, "", false, false
	}
	srv, has := cfg.Projects[project].MCPServers[WorkbenchMCPServerName]
	if !has {
		return nil, "", false, true
	}
	return srv.Args, srv.Command, true, true
}

// mainRegistrationMatches reports whether the main checkout already holds
// exactly this install's registration (same command and args).
func (o WorkbenchInstallOptions) mainRegistrationMatches(main string) bool {
	args, command, found, ok := mcpRegisteredInConfig(claudeConfigPath(), main)
	if !ok || !found {
		return false
	}
	want := o.mcpAddArgs() // mcp add --scope local NAME -- <bin> <args...>
	sep := slices.Index(want, "--")
	return command == want[sep+1] && slices.Equal(args, want[sep+2:])
}

// registerInLinkedWorktree is the registration for a folder inside a linked
// worktree: nothing when the main checkout holds exactly this install's
// entry, otherwise one `claude mcp add` run in the main checkout (where the
// registration lives). handled is false when folder is not in a linked
// worktree.
func registerInLinkedWorktree(ctx context.Context, o WorkbenchInstallOptions) (registered, handled bool, err error) {
	main, linked := MainCheckout(o.Folder)
	if !linked {
		return false, false, nil
	}
	if o.mainRegistrationMatches(main) {
		return true, true, nil
	}
	if _, addErr := o.Run(ctx, main, "claude", o.mcpAddArgs()...); addErr != nil {
		return false, false, nil // today's path reports it, with the full get/remove retry
	}
	return true, true, nil
}
