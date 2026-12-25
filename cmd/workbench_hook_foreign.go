package cmd

import (
	"os"

	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/tools"
)

// hookUnderForeignAgent says module h's hook was started inside a session
// of another agent that runs foreign hooks, so it must do nothing (spec
// P4): GitHub Copilot CLI runs a trusted folder's Claude Code hooks
// (`.claude/settings.json`, C0 capture 0.3) in its own session, with the
// env var of its own row. That agent's launch sets
// sessionagent.ForeignHookRowEnv to its row id; the hook is foreign when
// the marker is non-empty and equal to WATCHTOWER_TERMINAL_SESSION_ID. Only
// the env is read — no database read, so it adds no wait to any hook — and
// a hook of the runner's own module always runs. The owner's own Claude
// Code (no row, or a row no such agent launched) carries no matching
// marker and runs exactly as today; so does a process that carries
// Copilot's own COPILOT_CLI alone.
//
// Writers: in a Copilot session the copilot hook handlers are the only
// writers of its row's state; a Claude Code hook fired there writes
// nothing, so it can never win a race against them.
func hookUnderForeignAgent(h harness.Harness) bool {
	if _, runner := harness.As[harness.ForeignHookRunner](h); runner {
		return false
	}
	row := os.Getenv(sessionagent.ForeignHookRowEnv)
	return row != "" && row == os.Getenv(tools.TerminalSessionEnv)
}
