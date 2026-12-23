package sessionagent

import "watchtower/internal/harness"

// Caps is what a Workbench session's agent offers; the type lives in
// internal/harness (harness.Caps.Session), where every module's row is
// declared.
type Caps = harness.SessionCaps

// PhoneCaps is the row's phone slice (harness.PhoneCaps).
type PhoneCaps = harness.PhoneCaps

// Signal values of Caps.FailureSignal and Caps.InterruptSignal.
const (
	SignalHook = harness.SignalHook
	SignalPull = harness.SignalPull
	SignalNone = harness.SignalNone
)

// The kinds of Caps.NativeRoute.
const (
	RouteMessagingSocket = harness.RouteMessagingSocket
	RouteAppServer       = harness.RouteAppServer
)

// CapsOf is the row of the stored kind s (terminal_sessions.kind); a kind
// that is not an agent offers nothing.
func CapsOf(s string) Caps {
	a, ok := For(Kind(s))
	if !ok {
		return Caps{}
	}
	return a.Caps()
}
