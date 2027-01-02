package sessionfeed

import "strings"

// What Watchtower itself tells an agent whose permission request it denies
// (cmd's permission-wait hook). They stand here, beside the markers of a
// refusal the owner typed, so that none of them is ever read as his words.
const (
	RefusedFromPhone = "Denied from the owner's phone."
	RefusedAtMac     = "Denied by the owner at the Mac."
	// RefusedByWatchman is the agent's text for a twin's deny that waits for the
	// owner (spec 2026-11-16-watchman-design, verbatim).
	RefusedByWatchman = "Watchman (the owner's twin) denied this — the owner decides it in the morning; continue with other work"
	// RefusedSentBackPrefix opens the one of a request sent back to the agent;
	// what to do instead follows.
	RefusedSentBackPrefix = "Denied. The owner was not asked, so do not wait for an answer. "
)

// IsOwnRefusal reports whether text is one of Watchtower's own refusals.
func IsOwnRefusal(text string) bool {
	text = strings.TrimSpace(text)
	switch text {
	case RefusedFromPhone, RefusedAtMac, RefusedByWatchman:
		return true
	}
	return strings.HasPrefix(text, strings.TrimSpace(RefusedSentBackPrefix))
}
