package harness

import (
	"context"
	"net"
	"time"
)

// LineSendLimit is the longest a LineRoute's Send may take. The session
// host's own limit (sessionhost.HostLongestNative) is built on it.
const LineSendLimit = 15 * time.Second

// NativeLines is a module whose sessions take a line through a channel of
// their own, past the terminal prompt (SessionCaps.NativeRoute names it).
type NativeLines interface {
	// LineAddressComplete reports whether a run's registered address holds
	// all its route needs. The host has already checked the socket's path.
	LineAddressComplete(a LineAddress) bool
	// NewLineRoute is one run's route.
	NewLineRoute(env LineRouteEnv) LineRoute
}

// LineAddress is the address of a run's own input channel.
type LineAddress struct {
	Socket       string
	Secret       string
	Conversation string
	Transcript   string
}

// String says nothing of the address: it holds a secret and paths.
func (LineAddress) String() string { return "line address" }

// GoString keeps %#v as silent as String.
func (a LineAddress) GoString() string { return a.String() }

// LineRouteEnv is what a session host gives a run's route.
type LineRouteEnv struct {
	// Address is the run's registered address now, false when it has none.
	Address func() (LineAddress, bool)
	// Dial connects to a unix socket proved to be this user's own.
	// resolveLink follows one symbolic link.
	Dial func(ctx context.Context, path string, resolveLink bool) (net.Conn, error)
	// RunDone closes when the run is reaped.
	RunDone <-chan struct{}
}

// LineResult is what became of a line given to a LineRoute.
type LineResult int

const (
	LineSent    LineResult = iota // the agent has the line
	LineNotSent                   // it certainly has not
	LineUnknown                   // it may have: never sent again
)

// Why a line given to a LineRoute was certainly not sent: a code for the
// log, never text or a secret.
const (
	WhyNoAddress    = "no_address"    // the address names no socket or no transcript
	WhyDialRefused  = "dial_refused"  // the agent's socket did not answer
	WhyAuthRefused  = "auth_refused"  // the agent did not take the messaging token in time
	WhyNoTranscript = "no_transcript" // the transcript could not be read, so no line could be confirmed
	WhyNotWritten   = "not_written"   // not one byte of the line went out
	WhyChannelOver  = "channel_over"  // the connection was over before the line went out
	WhyTurnRefused  = "turn_refused"  // the agent answered the line with a refusal
)

// LineRoute gives one line to a run through its agent's own channel. Its
// caller makes one call at a time, and no Send while a line is unconfirmed.
type LineRoute interface {
	// Send writes text to the address to, the one the caller checked: its
	// socket, secret and conversation, never a later registration's. why is
	// the reason code (WhyDialRefused …) of a LineNotSent, "" otherwise.
	Send(ctx context.Context, to LineAddress, text string) (res LineResult, why string)
	// LateConfirmed reports, once, that the line of a Send that ended
	// LineUnknown has reached the agent after all.
	LateConfirmed() bool
}
