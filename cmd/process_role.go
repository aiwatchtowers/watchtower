package cmd

import (
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/harness"

	"github.com/spf13/cobra"
)

// hookCommands are the subcommands Claude Code and Codex hooks run (the
// hook specs in internal/devpack): their DB work is timed against an
// agent's hook budget, so lock metrics name them apart from the CLI.
var hookCommands = map[string]bool{
	"workbench brief":           true,
	"workbench check":           true,
	"workbench ask-guard":       true,
	"workbench session-state":   true,
	"workbench watchman-guard":  true,
	"workbench outside-touch":   true,
	"workbench permission-wait": true,
}

// genericHookCommand is the generic hook command's path (workbench_hook.go):
// its role names the event it runs, as the per-verb commands' roles do.
const genericHookCommand = "workbench hook"

// roleFor names this process in lock-metrics events from its arguments,
// resolving the command the way cobra's Execute will. It runs before
// Execute rather than in the root's PersistentPreRunE because the hook
// subcommands replace that with a no-op.
func roleFor(args []string) string {
	c, _, err := rootCmd.Find(args)
	if err != nil {
		return processRole("", args)
	}
	return processRole(strings.TrimSpace(strings.TrimPrefix(c.CommandPath(), rootCmd.Name())), args)
}

// processRole maps a command path below the root ("" for the root itself)
// and the raw args to a role: "daemon" (sync --daemon), "mcp",
// "hook:<subcommand>", "cli:browser" (every `browser` verb),
// "cli:<command path>", or "cli" for the root.
func processRole(path string, args []string) string {
	switch {
	case path == "sync" && daemonFlag(args):
		return "daemon"
	case path == "mcp":
		return "mcp"
	case hookCommands[path]:
		return "hook:" + path[strings.LastIndexByte(path, ' ')+1:]
	case path == genericHookCommand:
		return "hook:" + genericHookVerb(args)
	case path == "browser", strings.HasPrefix(path, "browser "):
		return "cli:browser"
	case path == "":
		return "cli"
	}
	return "cli:" + path
}

// genericHookVerb is the per-verb command's name of the event a generic
// hook's args run, so both forms of one hook share a role: the event is the
// positional arg after "workbench hook", read the way cobra reads it (the
// value of every value-taking flag, the root's persistent ones included,
// skipped), the two ask guard events as "ask-guard" like `workbench
// ask-guard`. Args with no known event are "hook" (the command refuses
// them).
func genericHookVerb(args []string) string {
	pos := positionalArgs(workbenchHookCmd, args)
	if len(pos) < 3 {
		return "hook"
	}
	switch ev := pos[2]; {
	case ev == harness.HookAskGuardStop, ev == harness.HookAskGuardPreToolUse:
		return "ask-guard"
	case slices.Contains(harness.HookEvents(), ev):
		return ev
	}
	return "hook"
}

// positionalArgs is args without the flags c (or a parent) defines and
// their values: "--name v", "--name=v", "-n v"; everything after "--" is
// positional. A flag c does not know takes no value (cobra refuses it
// anyway).
func positionalArgs(c *cobra.Command, args []string) []string {
	takesValue := func(name string, short bool) bool {
		f := c.Flags().Lookup(name)
		if short {
			f = c.Flags().ShorthandLookup(name)
		}
		if f == nil {
			if short {
				f = c.InheritedFlags().ShorthandLookup(name)
			} else {
				f = c.InheritedFlags().Lookup(name)
			}
		}
		return f != nil && f.NoOptDefVal == ""
	}
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return append(out, args[i+1:]...)
		case strings.HasPrefix(a, "--"):
			if !strings.Contains(a, "=") && takesValue(a[2:], false) {
				i++
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if len(a) == 2 && takesValue(a[1:], true) {
				i++
			}
		default:
			out = append(out, a)
		}
	}
	return out
}

// daemonFlag reports whether args set --daemon.
func daemonFlag(args []string) bool { return boolFlag(args, "--daemon") }

// boolFlag reports whether args set the bool flag name ("--daemon"), the
// last occurrence winning as pflag does; args after "--" are positional.
func boolFlag(args []string, name string) bool {
	on := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == name {
			on = true
		} else if v, ok := strings.CutPrefix(a, name+"="); ok {
			b, err := strconv.ParseBool(v)
			on = err == nil && b
		}
	}
	return on
}

// flagValue returns the last value args give the flag name ("--surface"),
// as "--surface x" or "--surface=x"; "" when unset.
func flagValue(args []string, name string) string {
	v := ""
	for i, a := range args {
		if a == "--" {
			break
		}
		if a == name && i+1 < len(args) {
			v = args[i+1]
		} else if s, ok := strings.CutPrefix(a, name+"="); ok {
			v = s
		}
	}
	return v
}

// surfaceFor is the ledger surface (llm_calls.surface) of a process's calls
// that name none in their context: the AI chat commands and chat MCP
// servers are "chat", workbench and browser commands, the workbench and browser MCP
// servers and the agent hooks are "workbench", and everything else — the daemon, an
// automation's agent() server, other commands — is "watchtower".
func surfaceFor(role string, args []string) string {
	switch {
	case role == "cli:ai session", role == "cli:ai query":
		return "chat"
	case role == "mcp":
		if w := flagValue(args, "--workbench"); w != "" && w != "0" {
			return "workbench"
		}
		if boolFlag(args, "--chat") {
			if flagValue(args, "--surface") == "automation" {
				return "watchtower"
			}
			return "chat"
		}
	case role == "cli:browser", strings.HasPrefix(role, "cli:workbench"), strings.HasPrefix(role, "cli:terminal"),
		strings.HasPrefix(role, "hook:"):
		return "workbench"
	}
	return "watchtower"
}
