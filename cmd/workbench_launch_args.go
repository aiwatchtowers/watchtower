package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
	"watchtower/internal/providers"
	"watchtower/internal/sessionstart"
)

// codexFindBinary is the codex lookup the integrate, terminal and worktree
// paths share (their tests' seam); launch-args resolves through the module.
var codexFindBinary = func() (string, error) { return codex.FindBinary(""), nil }

// launchArgsOverrides is the tests' seam: a module's binary lookup in place
// of the real one (harness.Env.Overrides).
var launchArgsOverrides map[harness.ID]harness.Override

// agentNotFoundReason is the not-found answer of a module that names no
// reason of its own (the Kit accepts it next to the per-agent values).
const agentNotFoundReason = "agent_not_found"

var workbenchLaunchArgsCmd = &cobra.Command{
	Use:   "launch-args --agent <id> --workbench N [--row N] --json",
	Short: "Print how to launch an agent in a workbench terminal (agents the Desktop asks the CLI for)",
	Long: "Prints one JSON object {\"binary\", \"path_prepend\", \"args\"} for an agent whose launch the\n" +
		"Desktop asks the CLI for (caps.launch_via_cli in `watchtower agents --json`): the agent's binary\n" +
		"(its configured path, else the lookup), its directory to put in front of PATH, and the launch\n" +
		"flags (the workbench MCP server, the workbench hooks). The caller appends the session id and the\n" +
		"prompt: behind \"session_flag\" and \"prompt_flag\" when present, else `resume <id>` and `-- <prompt>`.\n" +
		"An agent whose sessions need files of their own needs --row N, the terminal session: its files\n" +
		"are written and \"env\" lists the NAME=value entries its process starts with; when they cannot be\n" +
		"written, exit 1 and {\"error\":\"prepare_failed\"}. No binary: exit 3 and {\"error\":\"<reason>\"} (the\n" +
		"agent's not_found_reason, e.g. codex_not_found). A bad invocation (missing --json, no\n" +
		"--workbench, an unknown agent, or an agent whose argv the Desktop builds from its recipe)\n" +
		"exits 2 with a message on stderr.",
	// Opens the database only for an agent with files to prepare.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Args:              cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := checkLaunchArgsFlags(); err != nil {
			return err
		}
		// The agent kind is its provider: a forbidden one is refused (#608).
		if err := providers.Allowed(launchArgsFlagAgent); err != nil {
			return err
		}
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		bin, err := workbenchExecutable()
		if err != nil {
			return fmt.Errorf("determining the watchtower binary path: %w", err)
		}
		h, _ := harness.Lookup(harness.ID(launchArgsFlagAgent)) // checkLaunchArgsFlags found it
		la, err := cliLaunchArgs(h.ID(), harness.Env{Config: cfg, Overrides: launchArgsOverrides}, bin, launchArgsFlagWorkbench)
		if errors.Is(err, harness.ErrBinaryNotFound) {
			if werr := writeJSON(cmd.OutOrStdout(), map[string]string{"error": notFoundReason(h)}); werr != nil {
				return werr
			}
			return &exitCodeError{code: 3, err: err}
		}
		if err != nil {
			return err
		}
		if _, ok := harness.As[harness.SessionPreparer](h); ok {
			la.Env, err = prepareLaunchRow(cmd.Context(), cfg, bin, string(h.ID()), launchArgsFlagWorkbench, launchArgsFlagRow)
			if err != nil {
				if werr := writeJSON(cmd.OutOrStdout(), map[string]string{"error": "prepare_failed"}); werr != nil {
					return werr
				}
				return &exitCodeError{code: 1, err: err}
			}
		}
		return writeJSON(cmd.OutOrStdout(), la)
	},
}

// launchArgsBusy is how long the row's read or write waits for another process's lock.
const launchArgsBusy = 5 * time.Second

// cliLaunchArgs is agent id's launch as its module resolves it;
// harness.ErrBinaryNotFound when it has no binary or is not launched this
// way.
func cliLaunchArgs(id harness.ID, e harness.Env, bin string, workbenchID int64) (harness.LaunchArgs, error) {
	h, err := harness.Lookup(id)
	if err != nil {
		return harness.LaunchArgs{}, err //nolint:wrapcheck // names the id
	}
	launcher, ok := harness.As[harness.CLILauncher](h)
	if !ok {
		return harness.LaunchArgs{}, harness.ErrBinaryNotFound
	}
	return launcher.CLILaunchArgs(e, bin, workbenchID) //nolint:wrapcheck // its not-found error is matched
}

// prepareLaunchRow writes the files of terminal session rowID before the
// Desktop starts it, with the session id the row holds: the Desktop stored
// it before it asked. Its one write marks the new run (StartHookPluginRun).
func prepareLaunchRow(ctx context.Context, cfg *config.Config, bin, agent string, workbenchID, rowID int64) ([]string, error) {
	database, err := db.OpenExistingRW(cfg.DBPath(), launchArgsBusy)
	if err != nil {
		return nil, fmt.Errorf("opening the database: %w", err)
	}
	defer database.Close()
	row, err := database.GetTerminalSession(rowID)
	if err != nil {
		return nil, fmt.Errorf("reading terminal session %d: %w", rowID, err)
	}
	if row.Kind != agent || row.WorkbenchID.Int64 != workbenchID {
		return nil, fmt.Errorf("terminal session %d is not a %s session of workbench %d", rowID, agent, workbenchID)
	}
	env, err := sessionstart.PrepareSession(ctx, agent, row.FolderPath, harness.PrepareInput{Workspace: filepath.Dir(cfg.DBPath()), Row: rowID,
		SessionID: row.AgentSessionID.String, HookBinary: bin, LoginEnv: loginShellEnv}, workbenchID)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	return env, database.StartHookPluginRun(rowID, time.Now()) //nolint:wrapcheck // says what failed
}

var (
	launchArgsFlagAgent     string
	launchArgsFlagWorkbench int64
	launchArgsFlagRow       int64
	launchArgsFlagJSON      bool
)

func init() {
	c := workbenchLaunchArgsCmd
	c.Flags().StringVar(&launchArgsFlagAgent, "agent", "", "agent id (an agent with caps.launch_via_cli)")
	c.Flags().Int64Var(&launchArgsFlagWorkbench, "workbench", 0, "workbench id")
	c.Flags().Int64Var(&launchArgsFlagRow, "row", 0, "terminal session row (an agent with session files of its own)")
	c.Flags().BoolVar(&launchArgsFlagJSON, "json", false, "print JSON (the only output format)")
	workbenchCmd.AddCommand(c)
}

func checkLaunchArgsFlags() error {
	if !launchArgsFlagJSON {
		return usageError("launch-args prints JSON only: pass --json")
	}
	if launchArgsFlagWorkbench <= 0 {
		return usageError("--workbench N is required")
	}
	h, err := harness.Lookup(harness.ID(launchArgsFlagAgent))
	if err != nil {
		return usageError("unknown --agent %q", launchArgsFlagAgent)
	}
	if _, ok := harness.As[harness.CLILauncher](h); !ok || !h.Caps().LaunchViaCLI {
		return usageError("launch-args supports agents the Desktop asks the CLI for; it builds the %s argv itself", h.Info().DisplayName)
	}
	if _, ok := harness.As[harness.SessionPreparer](h); ok && launchArgsFlagRow <= 0 {
		return usageError("--row N is required for %s", h.Info().DisplayName)
	}
	return nil
}

// notFoundReason is h's not-found answer: its module's reason, else the
// generic one.
func notFoundReason(h harness.Harness) string {
	if p, ok := harness.As[harness.Presenter](h); ok && p.Presentation().Copy.NotFoundReason != "" {
		return p.Presentation().Copy.NotFoundReason
	}
	return agentNotFoundReason
}
