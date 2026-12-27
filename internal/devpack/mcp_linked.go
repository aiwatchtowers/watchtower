package devpack

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
// it does, the repository's main folder: the root, also for a folder below
// the worktree's top. It reads files only: a linked worktree's `.git` is a
// file naming its admin dir, and that dir's `commondir` names the
// repository's, which must name it back (pointsBack, adminOf). A plain
// checkout, a submodule, a bare repository, a forged link or anything
// unreadable reports linked=false, so the caller keeps its ordinary
// behaviour.
func MainCheckout(folder string) (main string, linked bool) {
	main, err := mainCheckout(folder)
	return main, err == nil && main != ""
}

// WorktreeOf reports whether folder lies in a linked worktree of the
// repository whose main folder is main. An error means that it could not be
// looked at, so false is not known.
func WorktreeOf(folder, main string) (bool, error) {
	got, err := mainCheckout(folder)
	if err != nil || got == "" {
		return false, err
	}
	return sameFile(got, main)
}

// mainCheckout is MainCheckout, "" for a folder that is certainly in no
// linked worktree and an error for one that could not be looked at.
func mainCheckout(folder string) (string, error) {
	top := folder
	for {
		_, err := os.Lstat(filepath.Join(top, ".git"))
		if err == nil {
			break
		}
		if !notThere(err) {
			return "", err //nolint:wrapcheck // the callers only tell it from none
		}
		parent := filepath.Dir(top)
		if parent == top {
			return "", nil
		}
		top = parent
	}
	adminDir, err := linkedAdminDir(filepath.Join(top, ".git"), top)
	if err != nil || adminDir == "" {
		return "", err
	}
	common, err := readLine(filepath.Join(adminDir, "commondir"))
	if err != nil || common == "" {
		return "", err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(adminDir, common)
	}
	common = filepath.Clean(common)
	if filepath.Base(common) != ".git" {
		return "", nil
	}
	if ok, err := pointsBack(adminDir, top); err != nil || !ok {
		return "", err
	}
	if ok, err := adminOf(adminDir, common); err != nil || !ok {
		return "", err
	}
	return filepath.Dir(common), nil
}

// adminOf reports whether adminDir is an admin dir git keeps in the common
// dir (`<common>/worktrees/<name>`). Any folder can hold a `commondir` and a
// `gitdir` file; only the repository's own list makes a checkout its worktree.
func adminOf(adminDir, common string) (bool, error) {
	return sameFile(filepath.Dir(adminDir), filepath.Join(common, "worktrees"))
}

// pointsBack reports whether the admin dir's `gitdir` file names top's `.git`:
// a copied worktree folder keeps a pointer to the original and is not linked.
func pointsBack(adminDir, top string) (bool, error) {
	got, err := readLine(filepath.Join(adminDir, "gitdir"))
	if err != nil || got == "" {
		return false, err
	}
	if !filepath.IsAbs(got) { // worktree.useRelativePaths: relative to the admin dir
		got = adminDir + string(filepath.Separator) + got // uncleaned: a symlink before ".." resolves as the OS does
	}
	return sameFile(got, filepath.Join(top, ".git"))
}

// linkedAdminDir returns the admin dir a worktree's `.git` file points at, ""
// when `.git` is a directory or not a gitdir pointer.
func linkedAdminDir(gitPath, top string) (string, error) {
	line, err := readLine(gitPath)
	if err != nil {
		return "", err
	}
	dir, found := strings.CutPrefix(line, "gitdir:")
	if !found {
		return "", nil
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(top, dir)
	}
	return filepath.Clean(dir), nil
}

// readLine is path's text without the space around it, "" for a path that is
// not there or is no regular file. Opened without blocking and checked once
// open: a FIFO would hold the caller, and the trust lock with it, for ever.
func readLine(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if notThere(err) {
			return "", nil
		}
		return "", err //nolint:wrapcheck // the callers only tell it from none
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err //nolint:wrapcheck // as above
	}
	if !info.Mode().IsRegular() {
		return "", nil
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err //nolint:wrapcheck // as above
	}
	return strings.TrimSpace(string(b)), nil
}

// sameFile reports whether both paths are one file; one that is not there is
// not.
func sameFile(a, b string) (bool, error) {
	ai, aErr := os.Stat(a)
	bi, bErr := os.Stat(b)
	if notThere(aErr) || notThere(bErr) {
		return false, nil
	}
	if err := errors.Join(aErr, bErr); err != nil {
		return false, err
	}
	return os.SameFile(ai, bi), nil
}

// notThere says that a look failed because the path certainly does not exist.
func notThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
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
