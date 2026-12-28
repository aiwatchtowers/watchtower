package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
	"watchtower/internal/providers"
	"watchtower/internal/sessionhost"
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
	Use:   "launch-args --agent <id> --workbench N [--row N] --json",
	Short: "Print how to launch an agent in a workbench terminal (agents the Desktop asks the CLI for)",
	Long: "Prints one JSON object {\"binary\", \"path_prepend\", \"args\"} for an agent whose launch the\n" +
		"Desktop asks the CLI for (caps.launch_via_cli in `watchtower agents --json`): the agent's binary\n" +
		"(its configured path, else the lookup), its directory to put in front of PATH, and the launch\n" +
		"flags (the workbench MCP server, the workbench hooks). \"env\", when present, holds NAME=value\n" +
		"entries the agent must start with, over the login shell's profile. The caller adds the session\n" +
		"id and the prompt: behind \"session_flag\" and \"prompt_flag\" when present; for an agent that\n" +
		"needs --session (below) `--session-id <id>`, or `--resume <id>` and no prompt, in front of the\n" +
		"args and `--interactive=<prompt>` behind them; else `resume <id>` and `-- <prompt>` behind\n" +
		"them. No binary: exit 3 and {\"error\":\"<reason>\"} (the agent's\n" +
		"not_found_reason, e.g. codex_not_found). A bad invocation (missing --json, no\n" +
		"--workbench, an unknown agent, an agent whose argv the Desktop builds from its recipe, or no\n" +
		"--session or --row for an agent that needs it) exits 2 with a message on stderr.\n\n" +
		"An agent whose sessions need files of their own (launch_pending in `watchtower agents --json`)\n" +
		"needs --row N, the terminal session: its files are written with the id the row holds and \"env\"\n" +
		"has their entries too; when they cannot be written, exit 1 and {\"error\":\"prepare_failed\"}.\n" +
		"\"hold_prompt\": true: store the first prompt in the row's held_prompt and leave it out of the\n" +
		"args; the session host (it must offer plugin_watch) types it once Watchtower's plugin answered.\n\n" +
		"Any other agent whose session id the app chooses (caps.session.app_session_id) needs --session\n" +
		"<id> and --row N, the row it runs on: its launch files are written for that session, and\n" +
		"its user-level hooks (integrate user-setup). For a session an automation run started pass\n" +
		"--automation-run N, for one background work started --origin background: the agent's own\n" +
		"watchtower calls then carry that origin. A run's own record decides over --origin,\n" +
		"and one that cannot be read is background. Call it before each start and resume, after the\n" +
		"row is saved: cleanup removes the files of a session no row names. \"notice\" is a line for the\n" +
		"owner when the session starts without its hooks; \"never_ran\": true means the agent never\n" +
		"created this session, so start it with its id instead of resuming it.",
	// Opens no database here: --automation-run reads its run on its own, and
	// so does --row for an agent with files to prepare.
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
		if flagWorkspace != "" {
			cfg.ActiveWorkspace = flagWorkspace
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
		if _, ok := harness.As[harness.SessionPreparer](h); ok {
			env, hold, err := prepareLaunchRow(ctx, cfg, string(h.ID()), launchArgsFlagWorkbench, launchArgsFlagRow)
			if err != nil {
				if werr := writeJSON(cmd.OutOrStdout(), map[string]string{"error": "prepare_failed"}); werr != nil {
					return werr
				}
				return &exitCodeError{code: 1, err: err}
			}
			out.Env, out.HoldPrompt = append(out.Env, env...), hold
		}
		return writeJSON(cmd.OutOrStdout(), out)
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
	return launcher.CLILaunchArgs(e, harness.SessionLaunch{CLI: bin, MCPArgs: configScopeArgs(), WorkbenchID: workbenchID}) //nolint:wrapcheck // its not-found error is matched
}

// prepareLaunchRow writes the files of terminal session rowID before the
// Desktop starts it, with the session id the row holds: the Desktop stored
// it before it asked. The row is only read: whether this launch gets to run is
// the session host's answer, and the run marks itself (workbench run-started)
// or its first hook does.
// hold: the caller stores the first prompt on the row instead of passing it.
func prepareLaunchRow(ctx context.Context, cfg *config.Config, agent string, workbenchID, rowID int64) (env []string, hold bool, err error) {
	bin, err := workbenchExecutable()
	if err != nil {
		return nil, false, fmt.Errorf("determining the watchtower binary path: %w", err)
	}
	database, err := db.OpenExistingRW(cfg.DBPath(), launchArgsBusy)
	if err != nil {
		return nil, false, fmt.Errorf("opening the database: %w", err)
	}
	defer database.Close()
	row, err := database.GetTerminalSession(rowID)
	if err != nil {
		return nil, false, fmt.Errorf("reading terminal session %d: %w", rowID, err)
	}
	if row.Kind != agent || row.WorkbenchID.Int64 != workbenchID {
		return nil, false, fmt.Errorf("terminal session %d is not a %s session of workbench %d", rowID, agent, workbenchID)
	}
	// The caller learns from the host that the row runs already; the brief of
	// that run stays.
	brief := ""
	if !launchRowRuns(ctx, cfg, rowID) {
		brief = launchBrief(cfg)(ctx, database, sessionstart.BriefRequest{Workbench: workbenchID, Row: rowID, Agent: agent})()
	}
	env, err = sessionstart.PrepareSession(ctx, agent, row.FolderPath, harness.PrepareInput{Workspace: filepath.Dir(cfg.DBPath()), DBPath: cfg.DBPath(),
		Row: rowID, SessionID: row.AgentSessionID.String, HookBinary: bin, LoginEnv: loginShellEnv, Brief: brief}, workbenchID)
	if err != nil {
		return nil, false, err //nolint:wrapcheck // says what failed
	}
	if hold, err = sessionstart.HoldsPrompt(database, agent, rowID); err != nil {
		return nil, false, err //nolint:wrapcheck // says what failed
	}
	return env, hold, nil
}

// launchRowRunsWait bounds the question whether the row runs, the dial and
// the answer together.
const launchRowRunsWait = time.Second

// launchRowRuns asks the session host whether it runs rowID, without starting
// one. A host elsewhere than sessionhost.DefaultSocket is not found: a no.
func launchRowRuns(ctx context.Context, cfg *config.Config, rowID int64) bool {
	socket, err := sessionhost.DefaultSocket()
	return err == nil && sessionstart.Dialer(dialSessionHost).RowRuns(ctx, socket, cfg.DBPath(), rowID, launchRowRunsWait)
}

// launchArgsOutput is the verb's JSON: the launch, and a line for the owner
// when a part of the setup did not go in.
type launchArgsOutput struct {
	harness.LaunchArgs
	Notice string `json:"notice,omitempty"`
	// HoldPrompt: the first prompt is no launch argument. The caller stores it
	// in the row's held_prompt and launches only on a session host with
	// sessionhost.FeaturePluginWatch, which types it.
	HoldPrompt bool `json:"hold_prompt,omitempty"`
}

// launchArgsFor makes h's launch: with its session's files and its hooks
// (sessionstart.LaunchHost, as a start in Go does) for an agent whose flags
// are made per session, else the flags alone.
func launchArgsFor(ctx context.Context, cfg *config.Config, h harness.Harness) (launchArgsOutput, error) {
	if harness.PerSessionLaunch(h) {
		if err := cfg.ValidateWorkspace(); err != nil {
			return launchArgsOutput{}, err
		}
		host, err := sessionLaunchHost(cfg)
		if err != nil {
			return launchArgsOutput{}, err
		}
		s := harness.SessionLaunch{WorkbenchID: launchArgsFlagWorkbench, SessionID: launchArgsFlagSession, Ran: launchArgsRan(ctx, cfg),
			Env: sessionstart.SessionEnv(launchArgsFlagRow, launchArgsFlagRun, launchArgsOrigin(cfg))}
		la, notice, err := host.SessionArgs(ctx, h, s)
		return launchArgsOutput{LaunchArgs: la, Notice: notice}, err //nolint:wrapcheck // ErrBinaryNotFound is matched
	}
	bin, err := workbenchExecutable()
	if err != nil {
		return launchArgsOutput{}, fmt.Errorf("determining the watchtower binary path: %w", err)
	}
	la, err := cliLaunchArgs(h.ID(), harness.Env{Config: cfg, Overrides: launchArgsOverrides}, bin, launchArgsFlagWorkbench)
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
	c.Flags().Int64Var(&launchArgsFlagRow, "row", 0, "the terminal session row it runs on (an agent with session files of its own)")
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
	if _, ok := harness.As[harness.SessionPreparer](h); ok && launchArgsFlagRow == 0 {
		return usageError("--row N is required for %s", h.Info().DisplayName)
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
