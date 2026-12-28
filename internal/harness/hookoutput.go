package harness

// ToolDenier is a session agent whose pre-tool hook denies a tool with its
// own stdout JSON. A module without it takes Claude Code's
// hookSpecificOutput shape, which Codex reads too.
type ToolDenier interface {
	// ToolDenial is the hook's whole stdout denying the tool with reason.
	ToolDenial(reason string) []byte
}

// StopContinuer is a session agent whose Stop hook sends the turn back with
// its own stdout JSON. A module without it takes Claude Code's
// {"decision":"block"}, which Codex reads too.
type StopContinuer interface {
	// StopContinuation is the hook's whole stdout sending the turn back with
	// reason.
	StopContinuation(reason string) []byte
}

// BriefInjector is a session agent that takes the workbench's brief from the
// stdout of its session-state hook, at the events that name the terminal's
// conversation (Event.MovesRow): it has no brief hook of its own, and no
// SessionStart after a resume. The hook gives each run the brief once.
type BriefInjector interface {
	// InjectBrief is the hook's whole stdout handing the model brief; for ""
	// it hands over nothing.
	InjectBrief(brief string) []byte
}

// StopMessageReader is a session agent whose Stop event does not carry the
// turn's last message: the Stop hook reads it from the transcript, for the
// ask guard.
type StopMessageReader interface {
	// StopMessage is the text the turn that just ended closes with, "" for
	// none.
	StopMessage(transcriptPath string) (string, error)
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
