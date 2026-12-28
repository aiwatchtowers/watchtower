package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness/codex"
	"watchtower/internal/workbenchgit"
)

var workbenchWorktreeCmd = &cobra.Command{
	Use:   "worktree",
	Short: "Create and restore session worktrees (parallel agent sessions)",
	Long: "A session worktree is <repository>/.claude/worktrees/<name> on branch wt/<name>,\n" +
		"cut from the workbench folder's HEAD, with the .worktreeinclude paths cloned in and\n" +
		"the workbench integration installed. Removal is `workbench cleanup` (PROJ-18); forget\n" +
		"only unregisters a removed worktree's MCP entry. Every command exits 0 once the\n" +
		"workbench and its folder resolve.",
}

var (
	workbenchWorktreeFlagName   string
	workbenchWorktreeFlagPath   string
	workbenchWorktreeFlagBranch string
	workbenchWorktreeFlagAgent  string
)

func init() {
	create := &cobra.Command{Use: "create", Short: "Create a session worktree", Args: cobra.NoArgs, RunE: runWorkbenchWorktreeCreate}
	ensure := &cobra.Command{Use: "ensure", Short: "Put a removed session worktree back from its branch", Args: cobra.NoArgs, RunE: runWorkbenchWorktreeEnsure}
	forget := &cobra.Command{Use: "forget", Short: "Unregister a removed session worktree's MCP entry (no git write)", Args: cobra.NoArgs, RunE: runWorkbenchWorktreeForget}
	for _, c := range []*cobra.Command{create, ensure, forget} {
		c.Flags().Int64Var(&workbenchGitFlagWorkbench, workbenchFlag, 0, "workbench id")
		c.Flags().BoolVar(&workbenchGitFlagJSON, "json", false, "output JSON")
		workbenchWorktreeCmd.AddCommand(c)
	}
	create.Flags().StringVar(&workbenchWorktreeFlagName, "name", "", "the worktree's name (lowercase letters, digits, dashes)")
	for _, c := range []*cobra.Command{ensure, forget} {
		c.Flags().StringVar(&workbenchWorktreeFlagPath, "path", "", "the worktree's top level")
	}
	ensure.Flags().StringVar(&workbenchWorktreeFlagBranch, "branch", "", "its wt/… branch")
	for _, c := range []*cobra.Command{create, ensure} {
		c.Flags().StringVar(&workbenchWorktreeFlagAgent, "agent", "",
			"the agent the worktree is for ("+agentkind.LaunchChoices("or")+"): codex's part (its skill and hook trust) is installed for codex and for an empty value, claude's always")
	}
	workbenchCmd.AddCommand(workbenchWorktreeCmd)
}

// worktreeEnvelope is a create/ensure result plus the integration install's
// failure: the worktree is usable without it, but its session would lack
// the hooks and board tools, so the Desktop shows it.
type worktreeEnvelope struct {
	workbenchgit.WorktreeResult
	IntegrationError string `json:"integration_error"`
}

// worktreeTarget is workbenchGitTarget for commands that take no --folder:
// the main workbench folder, or the envelope's refusal when it cannot be read.
func worktreeTarget(ctx context.Context) (id int64, o workbenchgit.Options, refused, detail string, err error) {
	id, o, folder, resolveErr, err := workbenchGitTarget(ctx)
	if err != nil {
		return 0, o, "", "", err
	}
	refused, detail = workbenchgit.FolderRefusal(folder, resolveErr)
	return id, o, refused, detail, nil
}

// worktreeAgent is --agent: "" (every integration — a hand-run command; the
// Desktop always names its session's agent) or an agent kind. Any other
// value — a newer version's kind, or one this version cannot launch yet
// (agentkind.ParseLaunchable) — is refused before anything is made or
// installed, never treated as "".
func worktreeAgent() (agentkind.Kind, error) {
	if workbenchWorktreeFlagAgent == "" {
		return "", nil
	}
	k, err := agentkind.ParseLaunchable(workbenchWorktreeFlagAgent)
	if err != nil {
		return "", fmt.Errorf("--agent: %w", err)
	}
	return k, nil
}

func runWorkbenchWorktreeCreate(cmd *cobra.Command, _ []string) error {
	agent, err := worktreeAgent()
	if err != nil {
		return err
	}
	ctx, cancel := workbenchGitContext(cmd, workbenchGitWriteBudget)
	defer cancel()
	id, o, refused, detail, err := worktreeTarget(ctx)
	if err != nil {
		return err
	}
	var res workbenchgit.WorktreeResult
	switch taken, takenErr := heldWorktreeBranches(ctx); {
	case refused != "":
		res.Refused, res.RefusedDetail = refused, detail
	case takenErr != nil:
		// Without the held names a cleaned-up session's name could be
		// handed out again, so no worktree is made.
		res.Error = takenErr.Error()
	default:
		res = workbenchgit.CreateWorktree(ctx, o, workbenchgit.WorktreeRequest{Slug: workbenchWorktreeFlagName, Taken: taken})
	}
	return writeWorktreeEnvelope(ctx, cmd, id, res, agent)
}

// heldWorktreeBranches is every worktree branch a session row still holds,
// in any workbench: a repository can back more than one.
func heldWorktreeBranches(ctx context.Context) ([]string, error) {
	_, database, err := openJiraCmdDB()
	if err != nil {
		return nil, err
	}
	defer database.Close()
	return database.HeldWorktreeBranches(ctx)
}

func runWorkbenchWorktreeEnsure(cmd *cobra.Command, _ []string) error {
	agent, err := worktreeAgent()
	if err != nil {
		return err
	}
	ctx, cancel := workbenchGitContext(cmd, workbenchGitWriteBudget)
	defer cancel()
	id, o, refused, detail, err := worktreeTarget(ctx)
	if err != nil {
		return err
	}
	var res workbenchgit.WorktreeResult
	if refused != "" {
		res.Refused, res.RefusedDetail = refused, detail
	} else {
		res = workbenchgit.EnsureWorktree(ctx, o, workbenchWorktreeFlagPath, workbenchWorktreeFlagBranch)
	}
	return writeWorktreeEnvelope(ctx, cmd, id, res, agent)
}

type worktreeForgetResult struct {
	WorkbenchID int64  `json:"workbench_id"`
	Forgot      bool   `json:"forgot"`
	Error       string `json:"error"`
	// MCP says why no registration was removed: in a linked worktree it is
	// the main checkout's, which the main folder's own install owns.
	MCP string `json:"mcp,omitempty"`
}

func runWorkbenchWorktreeForget(cmd *cobra.Command, _ []string) error {
	ctx, cancel := workbenchGitContext(cmd, workbenchGitWriteBudget)
	defer cancel()
	id, o, refused, detail, err := worktreeTarget(ctx)
	if err != nil {
		return err
	}
	res := worktreeForgetResult{WorkbenchID: id}
	if refused != "" {
		res.Error = refused + ": " + detail
		return writeJSON(cmd.OutOrStdout(), res)
	}
	// ReadStatus is the only git call here, and it only reads.
	top := workbenchgit.ReadStatus(ctx, o).TopLevel
	root := filepath.Join(top, ".claude", "worktrees")
	if top == "" || filepath.Dir(filepath.Clean(workbenchWorktreeFlagPath)) != root {
		res.Error = "not a session worktree: " + workbenchWorktreeFlagPath
		return writeJSON(cmd.OutOrStdout(), res)
	}
	// The path is a session worktree, linked by construction, and the Desktop
	// forgets it after the directory is gone: its registration is the main
	// checkout's (Claude keys a linked worktree's local scope there), which
	// the main folder's own install owns. Nothing is unregistered.
	res.Forgot = true
	res.MCP = "kept: the registration is the main checkout's"
	return writeJSON(cmd.OutOrStdout(), res)
}

// installWorktreeIntegration is `integrate claude-code` (and codex's skill
// and hook trust, when codex is found and the worktree is for codex or no
// named agent — that step starts codex's app-server) for the worktree folder, under the
// same workbench id.
func installWorktreeIntegration(ctx context.Context, id int64, folder string, agent agentkind.Kind) error {
	// Only a worktree git just made (create, or ensure re-adding it) gets
	// here: its registration is the add alone unless one is left over.
	return installIntegration(ctx, id, folder, agent, true)
}

// installIntegration is installWorktreeIntegration for any place: newFolder
// says it was just made (devpack's NewFolder); an existing place (the
// launch backstop's reinstall) takes the full registration path.
func installIntegration(ctx context.Context, id int64, folder string, agent agentkind.Kind, newFolder bool) error {
	claudeErr, codexErr := installIntegrationParts(ctx, id, folder, agent, newFolder)
	return errors.Join(claudeErr, codexErr, installWorktreeAgents(ctx, id, folder, agent))
}

// installWorktreeAgents is installFolderAgents in workbench id's worktree
// folder.
func installWorktreeAgents(ctx context.Context, id int64, folder string, agent agentkind.Kind) error {
	o, err := workbenchSetupOptions(&db.Workbench{ID: id, FolderPath: folder})
	if err != nil {
		return err
	}
	cfg, err := config.Load(flagConfig)
	if err != nil {
		cfg = nil // the CLI is then looked for without a configured path
	}
	return installFolderAgents(ctx, o, agent, cfg)
}

// installIntegrationParts is installIntegration with the Claude install's
// failure and codex's (skill copy, hook trust) apart. The agents with files of
// their own in the folder are not in it: a spare is prepared with it, and what
// they change in a tracked file would keep the spare from being ready.
func installIntegrationParts(ctx context.Context, id int64, folder string, agent agentkind.Kind, newFolder bool) (claudeErr, codexErr error) {
	o, err := workbenchSetupOptions(&db.Workbench{ID: id, FolderPath: folder})
	if err != nil {
		return err, nil
	}
	o.NewFolder = newFolder
	_, claudeErr = devpack.InstallWorkbench(ctx, o)
	cfg, cfgErr := config.Load(flagConfig)
	if cfgErr != nil {
		cfg = &config.Config{}
	}
	// Codex's launch hooks need their trust step in the new folder; a
	// worktree for another agent skips it (that agent's own setup is its
	// start's, sessionstart.LaunchHost), one for no named agent gets it.
	if codex.FoundFor(string(agent), cfg, codexFindBinary) {
		ctx, cancel := codexShutdownContext(ctx)
		defer cancel()
		_, codexErr = codex.InstallCodex(ctx, o, codexAppServerFor(ctx, cfg, o))
	}
	return claudeErr, codexErr //nolint:wrapcheck // devpack's own errors
}

func writeWorktreeEnvelope(ctx context.Context, cmd *cobra.Command, id int64, res workbenchgit.WorktreeResult, agent agentkind.Kind) error {
	res.WorkbenchID = id
	env := worktreeEnvelope{WorktreeResult: res}
	if res.Created && res.Cwd != "" {
		if err := installWorktreeIntegration(ctx, id, res.Cwd, agent); err != nil {
			env.IntegrationError = err.Error()
		}
	}
	if workbenchGitFlagJSON {
		return writeJSON(cmd.OutOrStdout(), env)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "path: %s\nbranch: %s\ncreated: %t\n", res.Path, res.Branch, res.Created)
	if env.IntegrationError != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "integration error: %s\n", env.IntegrationError)
	}
	return nil
}
