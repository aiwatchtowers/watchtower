package sessionagent

import (
	"strings"

	"watchtower/internal/harness"
)

// The environment names an agent's start command reads (TerminalLaunch's
// twins on the Desktop).
const (
	// FirstPromptEnv carries a new session's first prompt; only /bin/sh
	// reads it, and `env -u` drops it before the agent runs.
	FirstPromptEnv = "WATCHTOWER_FIRST_PROMPT"
	// LaunchScriptEnv carries the /bin/sh script a launch-args agent's start
	// runs (harness.Caps.LaunchViaCLI). It carries Codex's name since Codex
	// was the only one.
	LaunchScriptEnv = "WATCHTOWER_CODEX_COMMAND"
	// ForeignHookRowEnv marks the processes of an agent that also runs
	// another agent's folder hooks (harness.ForeignHookRunner: Copilot runs
	// a trusted folder's Claude Code hooks). Its launch sets it to its own
	// row id (the WATCHTOWER_TERMINAL_SESSION_ID it was started with); a
	// foreign hook that sees it equal to that row's id does nothing (P4).
	ForeignHookRowEnv = "WATCHTOWER_FOREIGN_HOOK_ROW"
)

// LaunchArgs is how an agent the CLI resolves (harness.Caps.LaunchViaCLI)
// starts for a workbench terminal session, as `workbench
// launch-args` resolved it: Binary with Args, with PathPrepend put in front
// of PATH so a node shim finds node next to it.
type LaunchArgs = harness.LaunchArgs

// Start is one agent start a workbench terminal launch runs.
type Start struct {
	// SessionID is the id the app chose for a new session (Caps.AppSessionID),
	// or the stored id a resume reopens; "" for a new session of an agent
	// that mints its own. The caller has checked its
	// format (harness.ValidSessionID): it is interpolated into a shell
	// command.
	SessionID string
	// Prompt is a new session's first prompt; nil for none.
	Prompt *string
	Resume bool
	// Binary is `workbench launch-args`' resolution for an agent with
	// harness.Caps.LaunchViaCLI; nil when there is none.
	Binary *LaunchArgs
}

// LaunchCommand is what an agent adds to the owner's login shell for one
// start.
type LaunchCommand struct {
	// Command is the login shell's `-c` command.
	Command string
	// Env is the NAME=value entries the start needs ahead of its prompt.
	Env []string
	// Prompt is the FirstPromptEnv value; nil for a start without one.
	Prompt *string
	// Runs is false when the agent has no binary to run: Command exits 127
	// ("not found") and no setup command runs before it.
	Runs bool
}

// ShellQuote wraps v in POSIX single quotes; each single quote inside is
// written as quote, backslash, quote, quote (the shell idiom for a quote).
func ShellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
