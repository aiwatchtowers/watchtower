package copilot

import (
	"strings"

	"watchtower/internal/sessionagent"
)

// launchSpec is one start of Copilot's TUI (spec "Launch"): the app picks
// the session id, so a new start and a resume name the same id.
type launchSpec struct {
	Binary    string
	SessionID string
	Resume    bool
	// MCPConfig is the session's MCP file (writeMCPConfig); "" for none.
	MCPConfig string
	// Model is the session's model id; "" keeps Copilot's own choice.
	Model string
	// AllowAll is --allow-all, used only where Claude gets
	// --dangerously-skip-permissions.
	AllowAll bool
	// AllowTools and DenyTools are the session's approval rules.
	AllowTools, DenyTools []string
}

// launchArgv is the start's argv: `copilot --session-id <id>` (a resume:
// `--resume <id>`), the MCP file, the model and the approval rules, in that
// order. --allow-all replaces the per-tool rules.
func launchArgv(s launchSpec) []string {
	argv := []string{s.Binary}
	if s.Resume {
		argv = append(argv, "--resume", s.SessionID)
	} else {
		argv = append(argv, "--session-id", s.SessionID)
	}
	return append(argv, launchFlags(s)...)
}

// launchFlags is launchArgv after the session id: what CLILaunchArgs
// answers, since LaunchCommand writes the id flag itself.
func launchFlags(s launchSpec) []string {
	var argv []string
	if s.MCPConfig != "" {
		argv = append(argv, "--additional-mcp-config", "@"+s.MCPConfig)
	}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	if s.AllowAll {
		return append(argv, "--allow-all")
	}
	for _, t := range s.AllowTools {
		argv = append(argv, "--allow-tool", t)
	}
	for _, t := range s.DenyTools {
		argv = append(argv, "--deny-tool", t)
	}
	return argv
}

// launchLoginCommand is the login shell's command: /bin/sh reads the script
// from sessionagent.LaunchScriptEnv, so only /bin/sh parses values.
const launchLoginCommand = `exec /bin/sh -c 'eval "$` + sessionagent.LaunchScriptEnv + `"'`

// terminalSessionEnv is the row id the session host starts every agent
// with (tools.TerminalSessionEnv).
const terminalSessionEnv = "WATCHTOWER_TERMINAL_SESSION_ID"

// LaunchCommand runs copilot as its launcher resolved it (s.Binary: the
// binary, its directory for PATH, and the flags after the session id — the
// MCP file, the model, the approval rules); with none there is no binary
// and the start exits 127 ("GitHub Copilot CLI was not found"). The script
// is `<binary> --session-id '<id>' <flags…> [--interactive="$PROMPT"]` (a
// resume: `--resume '<id>'` and no prompt), every value single-quoted,
// under sessionagent.ForeignHookRowEnv set to the row id. The
// prompt goes in as the option's own value, so one starting with "-" is no
// flag.
func (adapter) LaunchCommand(s sessionagent.Start) sessionagent.LaunchCommand {
	var prompt *string
	if !s.Resume {
		prompt = s.Prompt
	}
	if s.Binary == nil {
		return sessionagent.LaunchCommand{Command: "exit 127", Prompt: prompt}
	}
	argv := append(launchArgv(launchSpec{Binary: s.Binary.Binary, SessionID: s.SessionID, Resume: s.Resume}), s.Binary.Args...)
	// ForeignHookRowEnv takes the row id the session was started with: the
	// Claude Code hooks Copilot runs from the folder then do nothing (P4).
	words := []string{"exec", "env", "-u", sessionagent.FirstPromptEnv, "-u", sessionagent.LaunchScriptEnv,
		sessionagent.ForeignHookRowEnv + `="$` + terminalSessionEnv + `"`}
	// The launcher's own variables (COPILOT_HOME), after the login shell's
	// profile so they win over it.
	for _, kv := range s.Binary.Env {
		words = append(words, sessionagent.ShellQuote(kv))
	}
	for _, a := range argv {
		words = append(words, sessionagent.ShellQuote(a))
	}
	if prompt != nil {
		words = append(words, `"--interactive=$`+sessionagent.FirstPromptEnv+`"`)
	}
	path := ""
	if s.Binary.PathPrepend != "" {
		path = "PATH=" + sessionagent.ShellQuote(s.Binary.PathPrepend) + `:"$PATH" `
	}
	return sessionagent.LaunchCommand{
		Command: launchLoginCommand,
		// Also in the host's own environment of the run, which the feed reads
		// the home from (HomeOf).
		Env:    append([]string{sessionagent.LaunchScriptEnv + "=" + path + strings.Join(words, " ")}, s.Binary.Env...),
		Prompt: prompt,
		Runs:   true,
	}
}
