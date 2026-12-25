package harness

// ToolDenier is a session agent whose pre-tool hook denies a tool with its
// own stdout JSON. A module without it takes Claude Code's
// hookSpecificOutput shape, which Codex reads too.
type ToolDenier interface {
	// ToolDenial is the hook's whole stdout denying the tool with reason.
	ToolDenial(reason string) []byte
}

// ForeignHookRunner is a session agent that also runs another agent's
// folder hooks: GitHub Copilot CLI runs a trusted folder's Claude Code
// hooks (.claude/settings.json). Its launch sets
// sessionagent.ForeignHookRowEnv to its row id; another module's hook that
// sees it equal to WATCHTOWER_TERMINAL_SESSION_ID runs under this agent's
// session and does nothing (spec P4). The module's own hooks run.
type ForeignHookRunner interface {
	RunsForeignHooks()
}

// StopTranscriptReporter is a session agent whose transcript path comes with
// its Stop event, not with SessionStart (GitHub Copilot CLI). The Stop hook
// stores it then, for the row's own conversation only.
type StopTranscriptReporter interface {
	StopReportsTranscript()
}
