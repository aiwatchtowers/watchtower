package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/harness"
)

// workbenchHookCmd is the generic hook command (spec 2026-12-13-harness-
// modules §P3): `workbench hook --agent <id> <event>` runs event (a
// harness.Hook* name) for the harness module id. The per-verb commands an
// older install runs (`workbench session-state --workbench N`, `workbench
// ask-guard --agent codex --stop`, …) stay registered as its aliases: each
// finds its module through the modules' LegacyHookCommands and calls the
// same handler, so their behaviour is unchanged.
//
// Only the stop hook of a HookPlugin agent has an exit code: its plugin, not
// the agent, reads it (errStopNotRecorded). Any other hook never fails: an
// unknown agent or event, a flag that does not parse, or an event the agent
// cannot serve is one stderr line and exit 0, before stdin is read. An empty --agent is the configured
// default agent (P1); any other id, whitespace included, must be a module.
var workbenchHookCmd = &cobra.Command{
	Use:   "hook <event>",
	Short: "Run a workbench hook for a session agent (installed by the workbench setup)",
	Long: "Runs one workbench hook for the session agent --agent names (the configured default\n" +
		"when empty): " + strings.Join(harness.HookEvents(), ", ") + ".\n" +
		"An agent whose hooks are installed into the folder takes --workbench N; an agent whose\n" +
		"hooks arrive with its launch flags finds its row through WATCHTOWER_TERMINAL_SESSION_ID.\n" +
		"It exits 0, and a hook it cannot run is one line on stderr; only a stop hook a plugin of\n" +
		"ours runs exits 1 when it neither ended nor blocked the turn.",
	Hidden:            true,
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Args:              cobra.ArbitraryArgs,
	RunE:              runWorkbenchHook,
}

var (
	workbenchHookFlagAgent     string
	workbenchHookFlagWorkbench string
)

func init() {
	workbenchHookCmd.Flags().StringVar(&workbenchHookFlagAgent, hookAgentFlag, "", "the session agent (a harness module id; empty = the configured default)")
	workbenchHookCmd.Flags().StringVar(&workbenchHookFlagWorkbench, workbenchFlag, "", "workbench id (an agent whose hooks are installed into the folder)")
	// A flag that does not parse (an unknown one, a trailing --agent with no
	// value) runs no handler: cobra returns this func's nil before RunE, so
	// the hook exits 0 without reading stdin or picking the default agent.
	workbenchHookCmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		fmt.Fprintf(c.ErrOrStderr(), "watchtower: workbench hook skipped: %s\n", briefClip(err.Error(), 120))
		return nil
	})
	workbenchCmd.AddCommand(workbenchHookCmd)
}

// hookCall is one hook run: the module it runs for and the workbench a
// folder hook names ("" for a launch hook).
type hookCall struct {
	cmd       *cobra.Command
	h         harness.Harness
	workbench string
	// failed is set by a stop hook that neither ended nor blocked the turn.
	// Only runWorkbenchHook reads it, for an agent whose plugin waits for it.
	failed *bool
}

func (c hookCall) ctx() context.Context {
	if ctx := c.cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func (c hookCall) caps() harness.SessionCaps { return c.h.Caps().Session }

// hookHandlers is every generic hook. A launch-hook agent's (LaunchHooks)
// hook finds its row through the terminal env var; a folder agent's names
// its workbench.
var hookHandlers = map[string]func(c hookCall){
	harness.HookBrief: func(c hookCall) {
		if c.caps().LaunchHooks {
			runCodexBrief(c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr())
			return
		}
		runFolderBrief(c)
	},
	harness.HookCheck: func(c hookCall) {
		if c.caps().LaunchHooks {
			runCodexStopHook(c.ctx(), c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), false)
			return
		}
		runStopHook(c.ctx(), c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), c.workbench)
	},
	harness.HookAskGuardStop: func(c hookCall) {
		if c.caps().LaunchHooks {
			ended := runCodexStopHook(c.ctx(), c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), true)
			if !ended && c.failed != nil {
				*c.failed = true
			}
			return
		}
		runAskGuardStop(c.ctx(), c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), c.workbench)
	},
	harness.HookAskGuardPreToolUse: func(c hookCall) {
		if c.caps().LaunchHooks {
			runCodexAskGuardHook(c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout())
			return
		}
		runAskGuardHook(c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.workbench)
	},
	harness.HookWatchmanGuard: func(c hookCall) {
		runWatchmanGuard(c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), c.h, defaultWatchmanGuardDeps())
	},
	harness.HookPermissionWait: func(c hookCall) {
		ctx, stop := signal.NotifyContext(c.ctx(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		runPermissionWaitHook(ctx, c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), c.workbench)
	},
	harness.HookPermissionEvaluate: func(c hookCall) {
		runPermissionEvaluate(c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), defaultWatchmanGuardDeps())
	},
	harness.HookSessionState: func(c hookCall) {
		if c.caps().LaunchHooks {
			runCodexSessionStateHook(c.h, c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr())
			return
		}
		runSessionStateHook(c.h, c.cmd.InOrStdin(), c.cmd.ErrOrStderr(), c.workbench)
	},
	harness.HookOutsideTouch: func(c hookCall) {
		runOutsideTouchHook(c.cmd.InOrStdin(), c.cmd.OutOrStdout(), c.cmd.ErrOrStderr(), c.workbench)
	},
}

// runWorkbenchHook is `workbench hook --agent <id> <event>`. Every refusal
// is one stderr line and exit 0: a hook never blocks the agent's turn.
func runWorkbenchHook(cmd *cobra.Command, args []string) error {
	stderr := cmd.ErrOrStderr()
	h, err := hookAgentModule(workbenchHookFlagAgent)
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: workbench hook skipped: %s\n", hookErrorText(err))
		return nil
	}
	if hookUnderForeignAgent(h) {
		return nil // another agent's session fired h's hook (P4): silent
	}
	event := ""
	if len(args) > 0 {
		event = args[0]
	}
	run, ok := hookHandlers[event]
	if !ok {
		fmt.Fprintf(stderr, "watchtower: workbench hook skipped: unknown event %q\n", briefClip(event, 40))
		return nil
	}
	if h.Caps().Session.LaunchHooks && cmd.Flags().Changed(workbenchFlag) {
		fmt.Fprintf(stderr, "watchtower: workbench hook skipped: %s hooks find their row through %s, not --%s\n",
			h.ID(), terminalSessionEnv, workbenchFlag)
		return nil
	}
	if why := hookUnserved(h, event); why != "" {
		fmt.Fprintf(stderr, "watchtower: workbench hook skipped: %s\n", why)
		return nil
	}
	failed := false
	run(hookCall{cmd: cmd, h: h, workbench: workbenchHookFlagWorkbench, failed: &failed})
	if failed && h.Caps().HookPlugin {
		cmd.SilenceErrors, cmd.SilenceUsage = true, true // stderr has the reason
		return errStopNotRecorded
	}
	return nil
}

// errStopNotRecorded is exit 1, never 2: 2 is a refusal the plugin sends
// back to the agent.
var errStopNotRecorded = &exitCodeError{code: 1, err: errors.New("the turn's end was not recorded")}

// hookUnserved says why module h cannot run event, "" when it can: a
// permission prompt is held only by a PermissionWait agent, a permission
// question is asked only by a HookPlugin agent's plugin, and the
// outside-touch count is a folder hook's (it names the workbench), so a
// launch-hook agent has none.
func hookUnserved(h harness.Harness, event string) string {
	caps := h.Caps().Session
	switch {
	case event == harness.HookPermissionWait && !caps.PermissionWait:
		return string(h.ID()) + " cannot hold a permission prompt"
	case event == harness.HookPermissionEvaluate && !h.Caps().HookPlugin:
		return string(h.ID()) + " asks no permission question of a hook"
	case event == harness.HookOutsideTouch && caps.LaunchHooks:
		return string(h.ID()) + " hooks have no " + event + " event (it is a folder hook's)"
	}
	return ""
}

// hookAgentModule is the session agent module of the hook's --agent: the
// configured default when raw is empty (a config that fails to load gives
// harness.DefaultID), an error for an unknown id (harness.ErrUnknown; a
// whitespace-only id is one, never the default — HARNESS-02) or a module
// that runs no workbench session.
func hookAgentModule(raw string) (harness.Harness, error) {
	id := harness.ID(raw)
	var cfg *config.Config
	if id == "" {
		cfg, _ = config.Load(flagConfig) // best effort: the default id without it
	}
	h, err := harness.Resolve(id, cfg)
	if err != nil {
		return nil, err // names the id: "harness: unknown id: unknown agent \"x\""
	}
	if _, ok := harness.As[harness.SessionAgent](h); !ok {
		return nil, fmt.Errorf("--%s %q runs no workbench session", hookAgentFlag, briefClip(raw, 40))
	}
	return h, nil
}

// legacyHookModule is the module an older hook command line runs for (the
// alias path): verb is the command's name (`session-state`, `ask-guard`,
// …). Without --agent it is the module whose LegacyHookCommands carry
// `workbench <verb> --workbench`; with `--agent X` it is X when X carries
// `workbench <verb> --agent X`. Nothing else is accepted, so the command a
// line names keeps deciding the module, as before the generic command.
func legacyHookModule(cmd *cobra.Command, verb, raw string) (harness.Harness, error) {
	fs := cmd.Flags()
	byAgent, byWorkbench := legacyHookForms(verb)
	if !fs.Changed(hookAgentFlag) {
		if byWorkbench == nil {
			return nil, fmt.Errorf("no module installs `workbench %s --%s`", verb, workbenchFlag)
		}
		return byWorkbench, nil
	}
	h, ok := byAgent[raw]
	if !ok {
		ids := make([]string, 0, len(byAgent))
		for id := range byAgent {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return nil, fmt.Errorf("unsupported --%s %q (only %s)", hookAgentFlag, briefClip(raw, 40), strings.Join(ids, ", "))
	}
	if fs.Changed(workbenchFlag) {
		return nil, errAgentWithWorkbench
	}
	return h, nil
}

// legacyHookForms reads the registered session modules' LegacyHookCommands
// for verb: the modules declaring `workbench <verb> --agent <id>` by id, and
// the one declaring `workbench <verb> --workbench` (nil for none; a second
// one is a programming error the module tests catch).
func legacyHookForms(verb string) (byAgent map[string]harness.Harness, byWorkbench harness.Harness) {
	byAgent = map[string]harness.Harness{}
	prefix := "workbench " + verb + " "
	for _, h := range harness.With[harness.SessionAgent]() {
		sa, _ := harness.As[harness.SessionAgent](h)
		for _, l := range sa.LegacyHookCommands() {
			if !strings.HasPrefix(l.Command, prefix) {
				continue
			}
			switch rest := strings.TrimPrefix(l.Command, prefix); {
			case rest == "--"+hookAgentFlag+" "+string(h.ID()) ||
				strings.HasPrefix(rest, "--"+hookAgentFlag+" "+string(h.ID())+" "):
				byAgent[string(h.ID())] = h
			case strings.HasPrefix(rest, "--"+workbenchFlag+" ") && byWorkbench == nil:
				byWorkbench = h
			}
		}
	}
	return byAgent, byWorkbench
}

// runLegacyHook is an alias command's run: its module (legacyHookModule),
// then the generic handler of event. A refused flag is one stderr line
// prefixed with what (each command's own words since before the generic
// command) and exit 0. A hook fired inside another registered agent's
// session does nothing (hookUnderForeignAgent, P4).
func runLegacyHook(cmd *cobra.Command, verb, rawAgent, workbench, event, what string) {
	h, err := legacyHookModule(cmd, verb, rawAgent)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "watchtower: %s: %s\n", what, hookErrorText(err))
		return
	}
	if hookUnderForeignAgent(h) {
		return
	}
	if why := hookUnserved(h, event); why != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "watchtower: %s: %s\n", what, why)
		return
	}
	hookHandlers[event](hookCall{cmd: cmd, h: h, workbench: workbench})
}

// errNoSessionAgent is parseHookEvent's error for a module without the
// SessionAgent facet.
var errNoSessionAgent = errors.New("runs no workbench session")
