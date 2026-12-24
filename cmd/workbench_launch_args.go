package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
	"watchtower/internal/providers"
	"watchtower/internal/sessionstart"
	"watchtower/internal/terminal"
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
	Use:   "launch-args --agent <id> --workbench N --json",
	Short: "Print how to launch an agent in a workbench terminal (agents the Desktop asks the CLI for)",
	Long: "Prints one JSON object {\"binary\", \"path_prepend\", \"args\"} for an agent whose launch the\n" +
		"Desktop asks the CLI for (caps.launch_via_cli in `watchtower agents --json`): the agent's binary\n" +
		"(its configured path, else the lookup), its directory to put in front of PATH, and the launch\n" +
		"flags (the workbench MCP server, the workbench hooks). The caller appends the resume id and the\n" +
		"prompt as the agent's module documents. No binary: exit 3 and {\"error\":\"<reason>\"} (the\n" +
		"agent's not_found_reason, e.g. codex_not_found). A bad invocation (missing --json, no\n" +
		"--workbench, an unknown agent, an agent whose argv the Desktop builds from its recipe, or no\n" +
		"--session for an agent that needs it) exits 2 with a message on stderr.\n\n" +
		"An agent whose session id the app chooses (caps.session.app_session_id) also needs --session\n" +
		"<id>, and --row N for the row it runs on: its launch files are written for that session, and\n" +
		"its user-level hooks (integrate user-setup). Call it before each start and resume, after the\n" +
		"row is saved: cleanup removes the files of a session no row names. \"notice\" is a line for the\n" +
		"owner when the session starts without its hooks.",
	// Opens no database: only the config is read.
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
		h, _ := harness.Lookup(harness.ID(launchArgsFlagAgent)) // checkLaunchArgsFlags found it
		out, err := launchArgsFor(cfg, h)
		if errors.Is(err, harness.ErrBinaryNotFound) {
			if werr := writeJSON(cmd.OutOrStdout(), map[string]string{"error": notFoundReason(h)}); werr != nil {
				return werr
			}
			return &exitCodeError{code: 3, err: err}
		}
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), out)
	},
}

// launchArgsOutput is the verb's JSON: the launch, and a line for the owner
// when a part of the setup did not go in.
type launchArgsOutput struct {
	harness.LaunchArgs
	Notice string `json:"notice,omitempty"`
}

// launchArgsFor makes h's launch: with its session's files and its hooks
// (sessionstart.LaunchHost, as a start in Go does) for an agent whose flags
// are made per session, else the flags alone.
func launchArgsFor(cfg *config.Config, h harness.Harness) (launchArgsOutput, error) {
	s := harness.SessionLaunch{WorkbenchID: launchArgsFlagWorkbench}
	if harness.PerSessionLaunch(h) {
		if flagWorkspace != "" {
			cfg.ActiveWorkspace = flagWorkspace
		}
		if err := cfg.ValidateWorkspace(); err != nil {
			return launchArgsOutput{}, err
		}
		host, err := sessionLaunchHost(cfg)
		if err != nil {
			return launchArgsOutput{}, err
		}
		s.SessionID, s.Env = launchArgsFlagSession, sessionstart.SessionEnv(launchArgsFlagRow, 0, nil)
		la, notice, err := host.SessionArgs(h, s)
		return launchArgsOutput{LaunchArgs: la, Notice: notice}, err //nolint:wrapcheck // ErrBinaryNotFound is matched
	}
	var err error
	if s.CLI, err = workbenchExecutable(); err != nil {
		return launchArgsOutput{}, fmt.Errorf("determining the watchtower binary path: %w", err)
	}
	launcher, _ := harness.As[harness.CLILauncher](h)
	la, err := launcher.CLILaunchArgs(harness.Env{Config: cfg, Overrides: launchArgsOverrides}, s)
	return launchArgsOutput{LaunchArgs: la}, err //nolint:wrapcheck // ErrBinaryNotFound is matched
}

var (
	launchArgsFlagAgent     string
	launchArgsFlagWorkbench int64
	launchArgsFlagSession   string
	launchArgsFlagRow       int64
	launchArgsFlagJSON      bool
)

func init() {
	c := workbenchLaunchArgsCmd
	c.Flags().StringVar(&launchArgsFlagAgent, "agent", "", "agent id (an agent with caps.launch_via_cli)")
	c.Flags().Int64Var(&launchArgsFlagWorkbench, "workbench", 0, "workbench id")
	c.Flags().StringVar(&launchArgsFlagSession, "session", "", "the agent session id the start or resume uses (a UUID the caller chose)")
	c.Flags().Int64Var(&launchArgsFlagRow, "row", 0, "the terminal session row it runs on")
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
	if harness.PerSessionLaunch(h) && !terminal.IsSessionID(launchArgsFlagSession) {
		return usageError("%s needs --session <uuid>, the agent session id", h.Info().DisplayName)
	}
	if launchArgsFlagRow < 0 {
		return usageError("--row must be a terminal session id")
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
