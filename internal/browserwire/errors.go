package browserwire

// Error codes (spec §3). CodeNoDesktop is the client's own (the dial or
// the peer check failed); the rest come from the Desktop or, for timeout,
// closed and failed, also from the client.
const (
	CodeNoDesktop    = "no_desktop"
	CodeBadHello     = "bad_hello"
	CodeUnknownKey   = "unknown_key"
	CodeOff          = "off"
	CodeNoGrant      = "no_grant"
	CodeOutsideGrant = "outside_grant"
	CodeOwnerWheel   = "owner_wheel"
	CodeTimeout      = "timeout"
	CodeCrashed      = "crashed"
	CodeClosed       = "closed"
	CodeBadArgs      = "bad_args"
	CodeFailed       = "failed"
)

// The client's own messages (spec §14).
const (
	// MsgNoDesktop is F1: nothing serves the socket.
	MsgNoDesktop = "The agent browser runs inside the Watchtower app. Open Watchtower and try again."
	// MsgClosed is F2: the socket ended while a call waited.
	MsgClosed = "Watchtower closed during the call; the page is gone."
	// MsgSandboxBlocked is F12: the dial was refused with EPERM.
	MsgSandboxBlocked = "the Codex sandbox blocked the connection to Watchtower"
)

// Error is a refused or failed hello or call; Code is one of the Code*
// constants.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// NotRun: the command never started, so nothing changed. It tells a
	// timeout with a known outcome from the others (BROWSER-03); the Desktop
	// sets it on its own timeouts, Call on a line it never sent.
	NotRun bool `json:"not_run,omitempty"`
	// Cause is why the client itself failed, where a caller tells causes
	// apart: ownerconfirm.ErrCheckDidNotFinish says nothing about the peer.
	Cause error `json:"-"`
}

// WithMessage is e saying msg instead; everything else stays.
func (e *Error) WithMessage(msg string) *Error {
	o := *e
	o.Message = msg
	return &o
}

func (e *Error) Unwrap() error { return e.Cause }

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}
