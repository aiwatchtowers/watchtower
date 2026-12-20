package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/claude"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

// claudeFindBinary resolves the claude CLI the way every other spawn does
// (claude.FindBinary: PATH, the login shell, the well-known install dirs);
// a bare "claude" is its not-found answer. A seam so no test depends on a
// claude install.
var claudeFindBinary = func() string { return claude.FindBinary("") }

var integrateCmd = &cobra.Command{
	Use:   "integrate",
	Short: "Wire Watchtower into your coding agent",
	Long: `Install Watchtower's MCP server and skill pack into a coding agent.

Nothing installs itself: this command is the only thing that writes to your
agent's configuration, and 'integrate remove' undoes exactly what it wrote.`,
}

var integrateClaudeCodeCmd = &cobra.Command{
	Use:   "claude-code",
	Short: "Register the MCP servers and install the skill pack for Claude Code",
	RunE:  runIntegrateClaudeCode,
}

var integrateCodexCmd = &cobra.Command{
	Use:   "codex --workbench N [--remove]",
	Short: "Set up (or with --remove take out) the codex part of a workbench folder",
	Long: `Installs the workbench skill into the folder's .agents/skills (kept out of git),
removes the Watchtower hooks codex may have imported from Claude Code into the
folder's .codex, and trusts the workbench hooks through codex's own app-server
(an upsert of their hooks.state entries in ~/.codex/config.toml, nothing else).
The MCP server and the hooks themselves are launch flags ('workbench launch-args').
Without a codex binary the trust step is skipped and reported, not failed.

--remove takes out the skill copy, its exclude line and the imported hooks. It
leaves the hook trust in ~/.codex/config.toml: one entry serves every workbench.`,
	Args: cobra.NoArgs,
	RunE: runIntegrateCodex,
}

var integrateStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Report what is installed, missing, or edited",
	RunE:  runIntegrateStatus,
}

var integrateRemoveCmd = &cobra.Command{
	Use:   "remove",
	Short: "Remove the skill pack (and unregister the MCP servers)",
	RunE:  runIntegrateRemove,
}

var (
	integrateScope       string
	integratePath        string
	integrateSkillsOnly  bool
	integrateMCPOnly     bool
	integrateWorkbenchID int64
	integrateJSON        bool
	integrateCodexRemove bool
)

func init() {
	rootCmd.AddCommand(integrateCmd)
	integrateCmd.AddCommand(integrateClaudeCodeCmd, integrateCodexCmd, integrateStatusCmd, integrateRemoveCmd)
	integrateCodexCmd.Flags().Int64Var(&integrateWorkbenchID, workbenchFlag, 0, "the Watchtower workbench whose folder to set up (required)")
	integrateCodexCmd.Flags().BoolVar(&integrateCodexRemove, "remove", false, "take the codex part out of the folder instead")

	for _, c := range []*cobra.Command{integrateClaudeCodeCmd, integrateStatusCmd, integrateRemoveCmd} {
		c.Flags().StringVar(&integrateScope, "scope", "user",
			"where skills live: user (~/.claude/skills) or project (./.claude/skills)")
		c.Flags().StringVar(&integratePath, "path", "",
			"explicit skills directory (overrides --scope)")
	}
	// claude-code and remove must agree on what these mean, so they share one
	// registration loop as well as the resolveMCPScope decision below.
	for _, c := range []*cobra.Command{integrateClaudeCodeCmd, integrateRemoveCmd} {
		c.Flags().BoolVar(&integrateSkillsOnly, "skills-only", false,
			"only touch the skill pack; never touch the MCP registration")
		c.Flags().BoolVar(&integrateMCPOnly, "mcp-only", false,
			"only touch the MCP registration; never touch the skill pack")
	}

	for _, c := range []*cobra.Command{integrateClaudeCodeCmd, integrateStatusCmd, integrateRemoveCmd} {
		c.Flags().Int64Var(&integrateWorkbenchID, workbenchFlag, 0,
			"act on a Watchtower workbench's folder (skill, SessionStart hook, local MCP) instead of the global pack")
	}
	integrateStatusCmd.Flags().BoolVar(&integrateJSON, "json", false, "with --workbench: print the status as JSON")

	// `workbench delete` removes what the install put in the folder (PROJ-02).
	// A package var's initializer runs before any init(), so this replaces
	// cmd/workbench.go's no-op default.
	workbenchRemoveInstall = removeWorkbenchInstall
}

// resolveSkillsDir turns --scope/--path into one directory. An explicit path
// always wins; otherwise user scope is the home directory and project scope
// is the current working directory.
func resolveSkillsDir(scope, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	switch scope {
	case "user":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("determining home directory: %w", err)
		}
		return filepath.Join(home, ".claude", "skills"), nil
	case "project":
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("determining working directory: %w", err)
		}
		return filepath.Join(cwd, ".claude", "skills"), nil
	default:
		return "", fmt.Errorf("unknown scope %q: use user or project", scope)
	}
}

func runIntegrateClaudeCode(cmd *cobra.Command, args []string) error {
	if integrateWorkbenchID != 0 {
		return runIntegrateForWorkbench(cmd, runWorkbenchInstall)
	}
	scope, err := resolveMCPScope(integrateScope, integratePath, integrateSkillsOnly, integrateMCPOnly)
	if err != nil {
		return err
	}

	if scope.touchSkills {
		results, err := installPackSkills(scope.dir)
		fmt.Printf("Skills (%s):\n", scope.dir)
		printSkillStatuses(results)
		if err != nil {
			return err
		}
	} else {
		fmt.Println("Skipping skill pack install (--mcp-only).")
	}

	if !scope.touchMCP {
		printMCPSkipReason(integrateSkillsOnly, scope.dir, scope.defaultDir, "registration")
		return nil
	}
	return registerMCPWithClaudeCode()
}

// installPackSkills installs the pack into dir rendered with the owner's
// overlay lines; when they cannot be read (no workspace yet, a database
// error: a warning on stderr) only missing skills are installed and an
// existing copy is kept as it is, so it never loses the owner's lines.
func installPackSkills(dir string) ([]devpack.SkillStatus, error) {
	ov, err := installOverlays()
	if err != nil {
		warnOverlaysUnread(err)
		return devpack.InstallMissing(dir)
	}
	return devpack.Install(dir, ov)
}

func runIntegrateCodex(cmd *cobra.Command, _ []string) error {
	if integrateWorkbenchID <= 0 {
		return usageError("--workbench N is required: the codex part is installed into a workbench folder only")
	}
	if integrateCodexRemove {
		return runIntegrateForWorkbench(cmd, runCodexRemove)
	}
	return runIntegrateForWorkbench(cmd, runCodexInstall)
}

func runIntegrateStatus(cmd *cobra.Command, args []string) error {
	if integrateWorkbenchID != 0 {
		return runIntegrateForWorkbench(cmd, func(ctx context.Context, w io.Writer, p *db.Workbench) error {
			return runWorkbenchStatus(ctx, w, p, integrateJSON)
		})
	}
	dir, err := resolveSkillsDir(integrateScope, integratePath)
	if err != nil {
		return err
	}
	ov, ovErr := installOverlays()
	if ovErr != nil {
		// Status against the plain pack: a copy carrying the owner's lines
		// may read as updated or drifted.
		fmt.Fprintf(os.Stderr, "warning: your pack skill additions could not be read (%v); skills are checked against the plain pack\n", ovErr)
	}
	results, err := devpack.Status(dir, ov)
	fmt.Printf("Skills (%s):\n", dir)
	printSkillStatuses(results)
	if err != nil {
		return err
	}

	bin, err := os.Executable()
	if err == nil {
		fmt.Printf("\nCLI binary: %s\n", bin)
	}
	return nil
}

func runIntegrateRemove(cmd *cobra.Command, args []string) error {
	if integrateWorkbenchID != 0 {
		return runIntegrateForWorkbench(cmd, runWorkbenchRemove)
	}
	scope, err := resolveMCPScope(integrateScope, integratePath, integrateSkillsOnly, integrateMCPOnly)
	if err != nil {
		return err
	}

	if scope.touchSkills {
		results, err := devpack.Remove(scope.dir)
		fmt.Printf("Skills (%s):\n", scope.dir)
		printSkillStatuses(results)
		if err != nil {
			return err
		}
	} else {
		fmt.Println("Skipping skill pack removal (--mcp-only).")
	}

	if !scope.touchMCP {
		printMCPSkipReason(integrateSkillsOnly, scope.dir, scope.defaultDir, "unregistration")
		return nil
	}

	return unregisterMCPWithClaudeCode()
}

// claudeMCPServer is one MCP server `integrate claude-code` registers with
// Claude Code: its name there and the `watchtower` arguments it runs.
type claudeMCPServer struct {
	name string
	args []string
}

// claudeMCPServers are the servers `integrate claude-code` registers and
// `integrate remove` takes out: the read-only one and the personal targets
// one (`mcp --targets`, whose changes wait for the owner's Approve).
var claudeMCPServers = []claudeMCPServer{
	{name: "watchtower", args: []string{"mcp"}},
	{name: "watchtower-targets", args: []string{"mcp", "--targets"}},
}

// unregisterMCPWithClaudeCode removes every claudeMCPServers entry from
// Claude Code. The skill pack removal already happened; a missing claude CLI
// or a failed removal is reported with the command to run, not failed.
func unregisterMCPWithClaudeCode() error {
	claudeBin := claudeFindBinary()
	if _, err := exec.LookPath(claudeBin); err != nil {
		fmt.Println("\nclaude CLI not found — remove the MCP servers yourself with:")
		for _, srv := range claudeMCPServers {
			fmt.Printf("  claude mcp remove %s\n", srv.name)
		}
		return nil //nolint:nilerr // a missing claude CLI is reported, not a failure
	}
	for _, srv := range claudeMCPServers {
		out, err := exec.Command(claudeBin, "mcp", "remove", srv.name).CombinedOutput()
		if err != nil && mcpServerNotRegistered(out) {
			// An install from before watchtower-targets existed has only
			// the plain server: nothing to remove is not a failure.
			fmt.Printf("\nMCP server %s was not registered.\n", srv.name)
			continue
		}
		if err != nil {
			fmt.Printf("\nCould not unregister the MCP server %s (%v). Remove it with:\n", srv.name, err)
			fmt.Printf("  claude mcp remove %s\n", srv.name)
			fmt.Printf("%s\n", out)
			continue
		}
		fmt.Printf("\nMCP server %s unregistered.\n", srv.name)
	}
	return nil
}

// shouldTouchMCP decides whether "integrate claude-code" should also
// register, or "integrate remove" should also unregister, the global MCP
// server — the shared rule resolveMCPScope applies to both. Skill-pack
// install/removal is scoped by --path/--scope, but MCP registration is
// global, so by default we only touch it when the resolved skills directory
// is the real default location — an explicitly narrowed target (a scratch
// --path, a non-default --scope) must not silently reach outside itself.
// --skills-only/--mcp-only override the default explicitly, in either
// direction.
func shouldTouchMCP(skillsOnly, mcpOnly bool, resolvedDir, defaultDir string) bool {
	if skillsOnly {
		return false
	}
	if mcpOnly {
		return true
	}
	return resolvedDir == defaultDir
}

// mcpScope is the shared decision "integrate claude-code" and "integrate
// remove" must agree on: which directory to act on, and whether this
// invocation should touch the skill pack, the global MCP registration, or
// both. Both subcommands route through resolveMCPScope so they cannot
// quietly drift apart on how --path/--scope/--skills-only/--mcp-only combine
// — a user should never have to remember a different rule for install vs.
// remove.
type mcpScope struct {
	dir, defaultDir       string
	touchSkills, touchMCP bool
}

func resolveMCPScope(scope, explicitPath string, skillsOnly, mcpOnly bool) (mcpScope, error) {
	if skillsOnly && mcpOnly {
		return mcpScope{}, fmt.Errorf("--skills-only and --mcp-only are mutually exclusive")
	}
	dir, err := resolveSkillsDir(scope, explicitPath)
	if err != nil {
		return mcpScope{}, err
	}
	defaultDir, err := resolveSkillsDir("user", "")
	if err != nil {
		return mcpScope{}, err
	}
	return mcpScope{
		dir:         dir,
		defaultDir:  defaultDir,
		touchSkills: !mcpOnly,
		touchMCP:    shouldTouchMCP(skillsOnly, mcpOnly, dir, defaultDir),
	}, nil
}

// printMCPSkipReason explains, for either subcommand, why the MCP half was
// not touched: an explicit --skills-only, or a narrowed --path/--scope that
// must not silently reach the global registration on its own. verb is
// "registration" (install) or "unregistration" (remove).
func printMCPSkipReason(skillsOnly bool, dir, defaultDir, verb string) {
	if skillsOnly {
		fmt.Printf("\nSkipping MCP %s (--skills-only).\n", verb)
		return
	}
	fmt.Printf("\nSkipping MCP %s: %s is not the default Claude Code skills location (%s), and the MCP registration is global — narrowing --path/--scope must not reach outside it.\n", verb, dir, defaultDir)
	fmt.Println("Run with --mcp-only (or without --path/--scope) to reach it.")
}

func printSkillStatuses(results []devpack.SkillStatus) {
	for _, r := range results {
		fmt.Printf("  %-26s %s%s\n", r.Name, r.State, skillStateNote(r.State))
	}
}

func skillStateNote(state devpack.State) string {
	switch state {
	case devpack.StateDrifted:
		return "  (left alone — differs from what we ship)"
	case devpack.StateForeign:
		return "  (not ours — left alone)"
	default:
		// Installed/Updated/Unchanged/Missing/Removed carry no extra
		// annotation — the state name in the column already says it.
		return ""
	}
}

// registerMCPWithClaudeCode registers this binary as every claudeMCPServers
// server. When the claude CLI is absent we print the exact commands instead
// of failing: the skills are already installed and useful, and the user may
// be configuring a different client.
func registerMCPWithClaudeCode() error {
	bin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("determining the watchtower binary path: %w", err)
	}
	claudeBin := claudeFindBinary()
	if _, err := exec.LookPath(claudeBin); err != nil {
		// The skills are already installed and useful on their own, and the
		// user may be configuring a different client — report the commands
		// they'd need instead of failing the whole integrate step.
		fmt.Println("\nclaude CLI not found. Register the MCP servers yourself with:")
		for _, srv := range claudeMCPServers {
			fmt.Printf("  %s\n", claudeMCPAddLine(srv, bin))
		}
		return nil //nolint:nilerr // a missing claude CLI is reported, not a failure
	}
	for _, srv := range claudeMCPServers {
		if err := registerOneMCPServer(claudeBin, bin, srv); err != nil {
			return err
		}
	}
	return nil
}

// mcpServerNotRegistered reports whether `claude mcp remove`'s output says
// there is no server of that name (`No MCP server named "…"`; older CLIs:
// "No MCP server found with name: …"), which leaves the server as removed as
// a successful remove would.
func mcpServerNotRegistered(out []byte) bool {
	text := strings.ToLower(string(out))
	return strings.Contains(text, "no mcp server named") || strings.Contains(text, "no mcp server found")
}

// claudeMCPAddLine is the `claude mcp add` command that registers srv.
func claudeMCPAddLine(srv claudeMCPServer, bin string) string {
	return "claude mcp add " + srv.name + " -- " + bin + " " + strings.Join(srv.args, " ")
}

// registerOneMCPServer runs `claude mcp add` for srv.
func registerOneMCPServer(claudeBin, bin string, srv claudeMCPServer) error {
	argv := append([]string{"mcp", "add", srv.name, "--", bin}, srv.args...)
	out, err := exec.Command(claudeBin, argv...).CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// claude mcp add's exit code and output do not distinguish
			// "already registered" from a malformed invocation, a corrupted
			// config, or a permissions problem — so say plainly that this
			// did NOT succeed rather than guessing which one it was. The
			// skill pack install above already succeeded and the message
			// below is actionable, so the command still exits 0 instead of
			// failing the whole invocation over the MCP half alone — but
			// nothing here reads as success.
			fmt.Printf("\nMCP registration of %s did not succeed (%v):\n%s\n", srv.name, err, out)
			fmt.Printf("The most common cause is that %s is already registered. Check with:\n", srv.name)
			fmt.Println("  claude mcp list")
			fmt.Printf("If it is not registered, run:\n  %s\n", claudeMCPAddLine(srv, bin))
			return nil
		}
		return fmt.Errorf("registering the MCP server %s: %w", srv.name, err)
	}
	fmt.Printf("\nMCP server %s registered: %s %s\n", srv.name, bin, strings.Join(srv.args, " "))
	return nil
}
