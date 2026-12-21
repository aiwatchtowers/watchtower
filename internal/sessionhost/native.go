package sessionhost

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/sessionagent"
)

// RunTokenEnv is the variable of an agent run that proves a RegisterRoute
// comes from inside it. The host makes the token at launch and keeps it in
// memory only.
const RunTokenEnv = "WATCHTOWER_RUN_TOKEN"

// RunHostSocketEnv is the variable beside the token that names the socket of
// the host that made it: the one host the run registers at. Not SocketEnv,
// which would make every CLI call in the session choose this host.
const RunHostSocketEnv = "WATCHTOWER_RUN_HOST_SOCKET"

// FeatureNativeLine is the HelloOK feature of a host that sends a line
// through a run's own input channel.
const FeatureNativeLine = "native_line"

// The codes of a refused RegisterRoute. They are its whole answer, so no
// value of the request comes back in an error text.
const (
	// ErrorUnknownRun: no live run holds the token.
	ErrorUnknownRun = "unknown_run"
	// ErrorBadRoute: not an address of the run's agent.
	ErrorBadRoute = "bad_route"
	// ErrorRouteRefused: Client.RegisterRoute's code for any other refusal.
	ErrorRouteRefused = "host_refused"
)

// RegisterRouteMsg is the payload of RegisterRoute: the address of a run's
// own input channel, sent by its SessionStart hook.
type RegisterRouteMsg struct {
	RunToken string `json:"run_token"`
	Kind     string `json:"kind"` // sessionagent.Caps.NativeRoute
	Socket   string `json:"socket"`
	Secret   string `json:"secret,omitempty"`
	// Conversation is the id the run's SessionStart hook reported. A line for
	// another conversation must not go to this address.
	Conversation string `json:"conversation"`
	Transcript   string `json:"transcript,omitempty"`
}

// String names the kind alone: the rest is secret or a path.
func (m RegisterRouteMsg) String() string { return "route " + m.Kind }

// GoString keeps %#v as silent as String.
func (m RegisterRouteMsg) GoString() string { return m.String() }

// complete reports whether m holds what a line to an agent of route kind
// want needs.
func (m RegisterRouteMsg) complete(want string) bool {
	if m.Kind != want || m.Conversation == "" || !filepath.IsAbs(m.Socket) {
		return false
	}
	switch m.Kind {
	case sessionagent.RouteClaudeSocket:
		return m.Secret != "" && filepath.IsAbs(m.Transcript)
	case sessionagent.RouteCodexAppServer:
		return true
	default:
		return false
	}
}

// nativeResult is what became of a line given to a lineRoute.
type nativeResult int //nolint:unused // Task 2 (#3436) returns it

//nolint:unused // Task 2 (#3436) returns them
const (
	nativeSent    nativeResult = iota // the agent has the line
	nativeNotSent                     // it certainly has not
	nativeUnknown                     // it may have: never sent again
)

// lineRoute gives one line to a run through its agent's own channel.
type lineRoute interface { //nolint:unused // Task 2 (#3436) implements it
	Send(ctx context.Context, text string) nativeResult
}

// nativeState is a run's own input channel. Guarded by session.mu.
type nativeState struct {
	token string            // "" for a shell and once the run is reaped
	addr  *RegisterRouteMsg // the last registration, without its token
	// off: why the channel is no longer used; "" = in use.
	off string //nolint:unused // Task 4 (#3436) sets it
	// turn lets one line at a time through.
	turn chan struct{} //nolint:unused // Task 4 (#3436) takes it
}

// newRunToken is a fresh 256-bit token in hex.
func newRunToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: it ends the process instead
	return hex.EncodeToString(b)
}

// childEnv is a launch's environment with token and this host's socket as its
// only RunTokenEnv and RunHostSocketEnv: the app may itself have started inside
// a session, whose values must not pass on. A shell (no token) gets neither.
func childEnv(env []string, token, hostSocket string) []string {
	// Never nil: exec would make the child inherit the host's environment.
	out := slices.DeleteFunc(append([]string{}, env...), func(e string) bool {
		return strings.HasPrefix(e, RunTokenEnv+"=") || strings.HasPrefix(e, RunHostSocketEnv+"=")
	})
	if token != "" {
		out = append(out, RunTokenEnv+"="+token, RunHostSocketEnv+"="+hostSocket)
	}
	return out
}

// routeAddress is the run's registered address; false when it has none.
func (s *session) routeAddress() (RegisterRouteMsg, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.native.addr == nil {
		return RegisterRouteMsg{}, false
	}
	return *s.native.addr, true
}

// setRoute stores m when s is the live run m's token names. A later
// registration (a /clear starts another conversation) replaces the whole
// address; a refused one leaves the earlier address in place.
func (s *session) setRoute(m RegisterRouteMsg) (code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Two empty strings compare equal, and a run without a token has "".
	if s.native.token == "" || subtle.ConstantTimeCompare([]byte(s.native.token), []byte(m.RunToken)) != 1 {
		return ErrorUnknownRun
	}
	if !m.complete(sessionagent.CapsOf(s.agent).NativeRoute) {
		return ErrorBadRoute
	}
	// An agent keeps its socket for as long as it runs, so another one is
	// that of an agent it started itself, which inherits the token.
	if s.native.addr != nil && s.native.addr.Socket != m.Socket {
		return ErrorBadRoute
	}
	m.RunToken = ""
	s.native.addr = &m
	return ""
}

// registerRoute stores the address of the run a token names, or answers with
// a code alone.
func (s *Server) registerRoute(c *conn, p []byte) {
	var m RegisterRouteMsg
	if err := json.Unmarshal(p, &m); err != nil {
		refuseRoute(c, ErrorBadRoute) // err may quote the payload
		return
	}
	if code := s.storeRoute(m); code != "" {
		refuseRoute(c, code)
		return
	}
	c.send(RouteRegistered, nil)
}

func (s *Server) storeRoute(m RegisterRouteMsg) (code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.sessions {
		if code := sess.setRoute(m); code != ErrorUnknownRun {
			return code
		}
	}
	return ErrorUnknownRun
}

func refuseRoute(c *conn, code string) {
	c.send(Error, encode(ErrorMsg{Message: code, Code: code}))
}
