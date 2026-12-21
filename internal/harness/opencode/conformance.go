package opencode

const noSessionRow = "the module has no session row in the transport suite until its launch, hooks and feed land"

// unsupported are the conformance cells OpenCode cannot pass, with why.
var unsupported = map[string]string{
	"setup/auth/signed_in":                  "the sign-in state comes from the CLI's own answer, which the suite's silent stand-in binary does not give (TestOpenCodeAuthStatus covers it)",
	"setup/auth/signed_out":                 "the sign-in state comes from the CLI's own answer, which the suite's silent stand-in binary does not give (TestOpenCodeAuthStatus covers it)",
	"session/session-analytics":             noSessionRow,
	"session/session-compressed-transcript": noSessionRow,
	"session/session-failure":               noSessionRow,
	"session/session-foreign-id":            noSessionRow,
	"session/session-idle-notice":           noSessionRow,
	"session/session-interrupt":             noSessionRow,
	"session/session-midturn-line":          noSessionRow,
	"session/session-not-watched":           noSessionRow,
	"session/session-older-event":           noSessionRow,
	"session/session-permission":            noSessionRow,
	"session/session-phone-refusals":        noSessionRow,
	"session/session-prompt":                noSessionRow,
	"session/session-start-sources":         noSessionRow,
	"session/session-stop":                  noSessionRow,
	"session/session-subagent-feed":         noSessionRow,
	"session/session-subagents":             noSessionRow,
	"session/session-tool":                  noSessionRow,
	"session/session-transcript":            noSessionRow,
	"session/session-unreadable-rollout":    noSessionRow,
}
