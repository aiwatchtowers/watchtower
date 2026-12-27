package devpack

import (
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

// ClaudeUserConfigPath is the config file the claude CLI reads and writes:
// CLAUDE_CONFIG_DIR/.claude.json, else ~/.claude.json; "" when neither can
// be identified.
func ClaudeUserConfigPath() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, ".claude.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude.json")
}

// relativeClaudeConfigDir reports a CLAUDE_CONFIG_DIR that is relative: claude
// resolves it against its own cwd, so the folder's registration cannot be
// told to be the main checkout's.
func relativeClaudeConfigDir() bool {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	return dir != "" && !filepath.IsAbs(dir)
}

// claudeConfigPath is the seam tests point at a temp file. The file cannot be
// identified (so the fast path is skipped) for a relative CLAUDE_CONFIG_DIR,
// or when a non-empty legacy `.config.json` in the config dir may be the one
// claude uses instead.
var claudeConfigPath = func() string {
	if relativeClaudeConfigDir() {
		return ""
	}
	path := ClaudeUserConfigPath()
	if path == "" {
		return ""
	}
	legacy := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".config.json")
	if os.Getenv("CLAUDE_CONFIG_DIR") == "" {
		home, _ := os.UserHomeDir()
		legacy = filepath.Join(home, ".claude", ".config.json")
	}
	if info, err := os.Stat(legacy); err == nil && info.Size() > 0 {
		return ""
	}
	return path
}

// MainCheckout reports whether folder lies in a linked git worktree and, when
// it does, the same place in the main checkout (the common git dir's parent,
// plus folder's path below the worktree top). It reads files only: a linked
// worktree's `.git` is a file naming its admin dir, and that dir's
// `commondir` names the repository's, which must name it back (pointsBack,
// adminOf). A plain checkout, a submodule, a bare repository, a forged link or
// anything unreadable reports linked=false, so the caller keeps its ordinary
// behaviour.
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
	if !pointsBack(adminDir, top) || !adminOf(adminDir, common) {
		return "", false
	}
	return filepath.Dir(common), true
}

// adminOf reports whether adminDir is an admin dir git keeps in the common
// dir (`<common>/worktrees/<name>`). Any folder can hold a `commondir` and a
// `gitdir` file; only the repository's own list makes a checkout its worktree.
func adminOf(adminDir, common string) bool {
	a, aErr := os.Stat(filepath.Dir(adminDir))
	w, wErr := os.Stat(filepath.Join(common, "worktrees"))
	return aErr == nil && wErr == nil && os.SameFile(a, w)
}

// pointsBack reports whether the admin dir's `gitdir` file names top's `.git`:
// a copied worktree folder keeps a pointer to the original and is not linked.
func pointsBack(adminDir, top string) bool {
	b, err := os.ReadFile(filepath.Join(adminDir, "gitdir"))
	if err != nil {
		return false
	}
	got := strings.TrimSpace(string(b))
	if !filepath.IsAbs(got) { // worktree.useRelativePaths: relative to the admin dir
		got = adminDir + string(filepath.Separator) + got // uncleaned: a symlink before ".." resolves as the OS does
	}
	a, aErr := os.Stat(got)
	w, wErr := os.Stat(filepath.Join(top, ".git"))
	return aErr == nil && wErr == nil && os.SameFile(a, w)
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
// false when the file is well-formed and holds no such server. legacy reports
// the pre-rename server under the same key.
func mcpRegisteredInConfig(configPath, project string) (args []string, command string, found, legacy, ok bool) {
	if configPath == "" {
		return nil, "", false, false, false
	}
	b, err := os.ReadFile(configPath)
	if err != nil {
		return nil, "", false, false, false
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
		return nil, "", false, false, false
	}
	servers := cfg.Projects[project].MCPServers
	_, legacy = servers[LegacyMCPServerName]
	srv, has := servers[WorkbenchMCPServerName]
	return srv.Args, srv.Command, has, legacy, true
}

// mainRegistrationState is what Claude's config says about the main checkout.
type mainRegistrationState struct {
	readable bool // the config was read and had the expected shape
	entry    bool // a server named like ours is there
	legacy   bool // the pre-rename server is there
	exact    bool // our entry has exactly this install's command and args, and no legacy server
}

func (o WorkbenchInstallOptions) mainRegistration(main string) mainRegistrationState {
	args, command, found, legacy, ok := mcpRegisteredInConfig(claudeConfigPath(), main)
	if !ok {
		return mainRegistrationState{}
	}
	want := o.mcpAddArgs() // mcp add --scope local NAME -- <bin> <args...>
	sep := slices.Index(want, "--")
	return mainRegistrationState{
		readable: true, entry: found, legacy: legacy,
		exact: found && !legacy && command == want[sep+1] && slices.Equal(args, want[sep+2:]),
	}
}
