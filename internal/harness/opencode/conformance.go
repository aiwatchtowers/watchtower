package opencode

// unsupported are the conformance cells OpenCode cannot pass, with why.
var unsupported = map[string]string{
	"setup/auth/signed_in":                  "the sign-in state comes from the CLI's own answer, which the suite's silent stand-in binary does not give (TestOpenCodeAuthStatus covers it)",
	"setup/auth/signed_out":                 "the sign-in state comes from the CLI's own answer, which the suite's silent stand-in binary does not give (TestOpenCodeAuthStatus covers it)",
	"session/session-analytics":             "no analytics importer for OpenCode yet (analytics is false until plan task A1)",
	"session/session-compressed-transcript": "OpenCode's event log is never compressed (no compressed_transcript capability)",
	"session/session-failure":               "a failed turn runs the Stop guard and ends as any other turn, with no agent_failed_at (no failure_signal capability)",
	"session/session-idle-notice":           "no OpenCode event reports an idle prompt (no idle_signal capability)",
	"session/session-interrupt":             "interrupt_signal is none: the plugin reports session.execution.interrupted as idle, read from OpenCode's event schema, and no live capture shows the event",
	"session/session-midturn-line":          "Watchtower's own lines wait until idle: no capture shows that every form OpenCode opens mid-turn reaches the plugin (no elicitation capability)",
	"session/session-not-watched":           "the plugin's hooks report the state, no transcript watch (no transcript_watch capability)",
	"session/session-permission":            "a permission prompt is a state only: no process holds it for an answer (no permission_wait capability, spec P4)",
	"session/session-phone-refusals":        "no permission_wait capability, so the phone can neither answer a prompt nor interrupt",
	"session/session-start-sources":         "no SessionStart hook: the app chooses the session id, and a conversation the owner switches to in the TUI is not followed",
	"session/session-subagents":             "no subagent start or stop hook: the plugin itself keeps the session working while a child runs",
	"session/session-unreadable-rollout":    "the plugin's hooks report the state, no transcript watch (no transcript_watch capability)",
}
