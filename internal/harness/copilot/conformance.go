package copilot

// notBuiltC4 is why a transport-suite session cell does not run on the
// module yet: the suite's copilot session row lands with the registry rows
// (plan 2026-12-14-copilot-harness, Task C4), which removes these entries.
const notBuiltC4 = "not built yet: Task C4 (the transport suite has no copilot session row)"

// sessionCellsNotBuilt are the conformance session cells waiting on
// Task C4; init merges them into unsupported.
var sessionCellsNotBuilt = []string{
	"session/session-analytics",
	"session/session-compressed-transcript",
	"session/session-failure",
	"session/session-foreign-id",
	"session/session-idle-notice",
	"session/session-interrupt",
	"session/session-midturn-line",
	"session/session-not-watched",
	"session/session-older-event",
	"session/session-permission",
	"session/session-phone-refusals",
	"session/session-prompt",
	"session/session-start-sources",
	"session/session-stop",
	"session/session-subagent-feed",
	"session/session-subagents",
	"session/session-tool",
	"session/session-transcript",
	"session/session-unreadable-rollout",
}

func init() {
	for _, c := range sessionCellsNotBuilt {
		unsupported[c] = notBuiltC4
	}
}
