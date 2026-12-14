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
// hooks (.claude/settings.json). HookProcessEnv is an env var it sets in
// every process it starts, hooks included; another module's hook that sees
// it set is running under this agent and does nothing (spec P4).
type ForeignHookRunner interface {
	HookProcessEnv() string
}
