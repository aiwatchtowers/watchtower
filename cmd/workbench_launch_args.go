package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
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
		"flags (the workbench MCP server, the workbench hooks). \"env\", when present, holds NAME=value\n" +
		"entries the agent must start with, over the login shell's profile. The caller appends the resume id and the\n" +
		"prompt as the agent's module documents. No binary: exit 3 and {\"error\":\"<reason>\"} (the\n" +
		"agent's not_found_reason, e.g. codex_not_found). A bad invocation (missing --json, no\n" +
		"--workbench, an unknown agent, an agent whose argv the Desktop builds from its recipe, or no\n" +
		"--session for an agent that needs it) exits 2 with a message on stderr.\n\n" +
		"An agent whose session id the app chooses (caps.session.app_session_id) also needs --session\n" +
		"<id> and --row N, the row it runs on: its launch files are written for that session, and\n" +
		"its user-level hooks (integrate user-setup). For a session an automation run started pass\n" +
		"--automation-run N, for one background work started --origin background: the agent's own\n" +
		"watchtower calls then carry that origin. A run's own record decides over --origin,\n" +
		"and one that cannot be read is background. Call it before each start and resume, after the\n" +
		"row is saved: cleanup removes the files of a session no row names. \"notice\" is a line for the\n" +
		"owner when the session starts without its hooks; \"never_ran\": true means the agent never\n" +
		"created this session, so start it with its id instead of resuming it.",
	// Opens no database here: --automation-run reads its run on its own.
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
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		if harness.PerSessionLaunch(h) {
			// A login shell this launch asks leads its own process group, so a
			// signal to this one reaches it only through ctx. The other agents'
			// lookups take no ctx: for them the signal must end the process.
			var stop context.CancelFunc
			ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
		}
		out, err := launchArgsFor(ctx, cfg, h)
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
func launchArgsFor(ctx context.Context, cfg *config.Config, h harness.Harness) (launchArgsOutput, error) {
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
		s.SessionID = launchArgsFlagSession
		s.Ran = launchArgsRan(ctx, cfg)
		s.Env = sessionstart.SessionEnv(launchArgsFlagRow, launchArgsFlagRun, launchArgsOrigin(cfg))
		la, notice, err := host.SessionArgs(ctx, h, s)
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

// The values of --origin.
const (
	originOwnerFlag      = "owner"
	originBackgroundFlag = "background"
)

// launchArgsRan asks the row whether the session ran
// (sessionstart.ConversationRan). A database that does not open cannot be
// asked: that counts as a run, and the agent says itself what it lacks.
func launchArgsRan(ctx context.Context, cfg *config.Config) bool {
	database, err := db.OpenExisting(cfg.DBPath(), launchArgsRunBusy)
	if err != nil {
		log.Printf("launch-args: session %d: whether it ran was not read: %s", launchArgsFlagRow, hookErrorText(err))
		return true
	}
	defer database.Close()
	return sessionstart.ConversationRan(ctx, database, launchArgsFlagRow, launchArgsFlagSession)
}

// launchArgsRunBusy bounds the reads of the automation run and of the row.
const launchArgsRunBusy = 2 * time.Second

// launchArgsOrigin is the session's background AI origin (BGAI-01), as a
// start in Go gives it: the run's own (sessionstart.RunOriginEnv), and
// --origin for a session no run started. A run that cannot be read is
// background work and never admitted, whatever --origin says: the caller
// does not know better than the record.
func launchArgsOrigin(cfg *config.Config) []string {
	if launchArgsFlagRun != 0 {
		database, err := db.OpenExisting(cfg.DBPath(), launchArgsRunBusy)
		if err == nil {
			defer database.Close()
			var env []string
			if env, err = sessionstart.RunOriginEnv(context.Background(), database, launchArgsFlagRun); err == nil {
				return env
			}
		}
		return sessionstart.BackgroundOriginEnv()
	}
	if launchArgsFlagOrigin == originBackgroundFlag {
		return sessionstart.BackgroundOriginEnv()
	}
	return nil
}

var (
	launchArgsFlagAgent     string
	launchArgsFlagWorkbench int64
	launchArgsFlagSession   string
	launchArgsFlagRow       int64
	launchArgsFlagRun       int64
	launchArgsFlagOrigin    string
	launchArgsFlagJSON      bool
)

func init() {
	c := workbenchLaunchArgsCmd
	c.Flags().StringVar(&launchArgsFlagAgent, "agent", "", "agent id (an agent with caps.launch_via_cli)")
	c.Flags().Int64Var(&launchArgsFlagWorkbench, "workbench", 0, "workbench id")
	c.Flags().StringVar(&launchArgsFlagSession, "session", "", "the agent session id the start or resume uses (a UUID the caller chose)")
	c.Flags().Int64Var(&launchArgsFlagRow, "row", 0, "the terminal session row it runs on")
	c.Flags().Int64Var(&launchArgsFlagRun, "automation-run", 0, "the automation run that started the session (0: none)")
	c.Flags().StringVar(&launchArgsFlagOrigin, "origin", originOwnerFlag, "who started the session: owner or background")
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
	if launchArgsFlagRow < 0 {
		return usageError("--row must be a terminal session id")
	}
	if harness.PerSessionLaunch(h) {
		if !terminal.IsSessionID(launchArgsFlagSession) {
			return usageError("%s needs --session <uuid>, the agent session id", h.Info().DisplayName)
		}
		if launchArgsFlagRow == 0 {
			return usageError("%s needs --row N, the terminal session it runs on", h.Info().DisplayName)
		}
	}
	if launchArgsFlagRun < 0 {
		return usageError("--automation-run must be an automation run id")
	}
	if o := launchArgsFlagOrigin; o != originOwnerFlag && o != originBackgroundFlag {
		return usageError("--origin must be owner or background, not %q", o)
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
