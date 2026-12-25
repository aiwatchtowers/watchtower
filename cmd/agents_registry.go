package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/agentsjson"
)

// `watchtower agents --json`: the harness registry for the Swift side
// (spec 2026-12-13-harness-modules-design "Data to Swift", plan Task 9).
// The parent `agents` command answers it; its subcommands stay the
// analytics verbs.

var flagAgentsListJSON, flagAgentsListSkipAuth bool

// agentsEnv is the tests' seam: the Env the live rows read through.
var agentsEnv = func(cfg *config.Config) harness.Env { return harness.Env{Config: cfg} }

func init() {
	agentsCmd.Long = "Without a subcommand, lists the registered agents (harness modules). --json prints one JSON\n" +
		"document {v, default_agent, default_provider, primary_agent, primary_provider, harnesses[]}:\n" +
		"default_* are the configured defaults, primary_* the first registered session agent and LLM\n" +
		"provider whatever the config says; then each module's descriptive row, roles,\n" +
		"capability rows, setup (whether its binary is found, where, install, login, sign-in state),\n" +
		"session profile, launch recipe, plan-usage row, copy and tool classes. A config that cannot be\n" +
		"read leaves the defaults; nothing opens the database. --skip-auth leaves the sign-in state (auth)\n" +
		"out of the document: that question runs an agent's CLI. Finding a binary may still ask a CLI\n" +
		"its version (OpenCode does, to skip v1)."
	agentsCmd.Args = cobra.NoArgs
	agentsCmd.RunE = runAgentsList
	agentsCmd.Flags().BoolVar(&flagAgentsListJSON, "json", false, "print the registry as JSON")
	agentsCmd.Flags().BoolVar(&flagAgentsListSkipAuth, "skip-auth", false, "with --json, leave out each agent's sign-in state (the binary lookup may still run a CLI's --version)")
	// The registry reads no database: skip the root's schema check for the
	// parent only; the analytics subcommands keep it.
	agentsCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if cmd == agentsCmd {
			return nil
		}
		return ensureSchemaFormat(cmd, args)
	}
}

func runAgentsList(cmd *cobra.Command, _ []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		cfg = nil // the defaults: the Desktop must get a list even with a broken config
	}
	// A login shell of a binary lookup and a sign-in probe (copilot's) lead
	// their own process groups, so a SIGINT/SIGTERM to this CLI (Ctrl-C, the
	// Desktop's runner cancelling the call) reaches them only through the
	// context. The first signal cancels it, a second one ends this CLI. A
	// local context, not cmd.SetContext: the command keeps no cancelled one.
	ctx, stop := notifyShutdownContext(cmd.Context(), silentShutdownLogf)
	defer stop()
	if !flagAgentsListJSON {
		// The plain list shows no sign-in state: no module's probe runs.
		doc := agentsjson.LivePaths(ctx, agentsEnv(cfg))
		if err := ctx.Err(); err != nil {
			return err // lookups cut short read as "not found"
		}
		return printAgentsList(cmd, doc)
	}
	live := agentsLive
	if flagAgentsListSkipAuth {
		live = agentsjson.LivePaths
	}
	doc := live(ctx, agentsEnv(cfg))
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := agentsjson.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
	return err
}

// agentsLive is the tests' seam on the --json document's source.
var agentsLive = agentsjson.Live

func printAgentsList(cmd *cobra.Command, doc agentsjson.Doc) error {
	for _, r := range doc.Harnesses {
		state := "not found"
		if r.Setup.Found != nil && *r.Setup.Found {
			state = r.Setup.Path
		}
		if !r.Roles.Session {
			state = "no session"
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%-8s %-14s %s\n", r.ID, r.DisplayName, state); err != nil {
			return err
		}
	}
	return nil
}
