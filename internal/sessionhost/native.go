package sessionhost

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/harness"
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

// RunWatchedEnv is the variable of a run whose plugin the host watches
// (newPluginWatch). Its value is the run's own token, not a flag: a host built
// before it strips only the two variables above, so one it passed on from
// another run would not match the token it made for this run.
const RunWatchedEnv = "WATCHTOWER_RUN_WATCHED"

// RunID names the run with this environment, "" for one no host started. It is
// no secret, unlike the token it is made from: it may be stored.
func RunID(getenv func(string) string) string {
	token := getenv(RunTokenEnv)
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

// RunWatched reports whether the run with this environment is one its host
// watches: it stops the run if nothing checks its calls any more.
func RunWatched(getenv func(string) string) bool {
	token := getenv(RunTokenEnv)
	return token != "" && getenv(RunWatchedEnv) == token
}

// FeatureNativeLine is the HelloOK feature of a host that sends a line
// through a run's own input channel.
const FeatureNativeLine = "native_line"

// FeatureRouteThread is the HelloOK feature of a host that answers
// RouteThread and keeps a Codex run's empty registration (the relay's, while
// the screen switches threads). A host without it is never asked, and no
// Codex address is registered there: it would refuse the empty one and keep
// the thread the screen just left.
const FeatureRouteThread = "route_thread"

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
	// Revision orders one writer's registrations: codex-run's relay numbers
	// each clear and thread it sends, so one that arrives after a newer one
	// (a retry the host read after the client gave up) never replaces it.
	// The hook sends 0, as it did before; a 0 after a revision is older.
	Revision uint64 `json:"revision,omitempty"`
}

// RouteThreadMsg is the payload of RouteThread: the token of the run whose
// registered conversation is asked for.
type RouteThreadMsg struct {
	RunToken string `json:"run_token"`
}

// RouteThreadReplyMsg answers RouteThread. Thread is "" when the token names
// no live run or the run has no conversation registered; never the token.
type RouteThreadReplyMsg struct {
	Thread string `json:"thread"`
}

// String keeps the token out of a log line.
func (RouteThreadMsg) String() string { return "route thread request" }

// GoString keeps %#v as silent as String.
func (m RouteThreadMsg) GoString() string { return m.String() }

// String names the kind alone: the rest is secret or a path.
func (m RegisterRouteMsg) String() string { return "route " + m.Kind }

// GoString keeps %#v as silent as String.
func (m RegisterRouteMsg) GoString() string { return m.String() }

// complete reports whether m holds what a line to an agent of route kind
// want needs.
func (m RegisterRouteMsg) complete(want string) bool {
	if m.Kind != want || !filepath.IsAbs(m.Socket) {
		return false
	}
	lines, ok := linesOf(m.Kind)
	return ok && lines.LineAddressComplete(m.address())
}

func (m RegisterRouteMsg) address() harness.LineAddress {
	return harness.LineAddress{Socket: m.Socket, Secret: m.Secret, Conversation: m.Conversation, Transcript: m.Transcript}
}

// linesOf is the module whose sessions have the route kind.
func linesOf(kind string) (harness.NativeLines, bool) {
	if kind == "" {
		return nil, false
	}
	for _, h := range harness.With[harness.NativeLines]() {
		if h.Caps().Session.NativeRoute == kind {
			return harness.As[harness.NativeLines](h)
		}
	}
	return nil, false
}

// nativeResult is what became of a line given to a lineRoute.
type nativeResult = harness.LineResult

const (
	nativeSent    = harness.LineSent
	nativeNotSent = harness.LineNotSent
	nativeUnknown = harness.LineUnknown
)

// whyUnknownReason stands for a route that gave no reason (harness.Why…).
const whyUnknownReason = "unknown_reason"

// lineRoute gives one line to a run through its agent's own channel.
type lineRoute = harness.LineRoute

// Why a run's channel is no longer used (nativeState.off).
const (
	// offUnknown: a line may have arrived unconfirmed; its late
	// confirmation turns the channel on again.
	offUnknown = "unknown"
	// offSlow: the channel refused after the paste's time had begun to run
	// out; only a new run has it again.
	offSlow = "slow"
)

// nativeState is a run's own input channel. token, addr and off are guarded
// by session.mu; route, turn and runDone are set before the session is
// published and never change.
type nativeState struct {
	token string            // "" for a shell and once the run is reaped
	addr  *RegisterRouteMsg // the last registration, without its token
	// off: why the channel is no longer used; "" = in use.
	off string
	// route sends through the registered address; nil for an agent without one.
	route lineRoute
	// turn lets one line at a time through, LateConfirmed calls included.
	turn chan struct{}
	// runDone closes when the run is reaped: it ends a route's kept connection.
	runDone chan struct{}
}

// routeFor is the default Options.newRoute: the route of an agent's kind,
// which dials only a socket of this user.
func routeFor(kind string, address func() (RegisterRouteMsg, bool), runDone <-chan struct{}) lineRoute {
	lines, ok := linesOf(kind)
	if !ok {
		return nil
	}
	return lines.NewLineRoute(harness.LineRouteEnv{
		Address: func() (harness.LineAddress, bool) {
			m, ok := address()
			return m.address(), ok
		},
		Dial: func(ctx context.Context, path string, resolveLink bool) (net.Conn, error) {
			return dialOwnSocket(ctx, path, os.Getuid(), resolveLink)
		},
		RunDone: runDone,
	})
}

// newRunToken is a fresh 256-bit token in hex.
func newRunToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: it ends the process instead
	return hex.EncodeToString(b)
}

// childEnv is a launch's environment with token and this host's socket as its
// only RunTokenEnv and RunHostSocketEnv, and RunWatchedEnv for a watched run:
// the app may itself have started inside a session, whose values must not pass
// on. A shell (no token) gets none.
func childEnv(env []string, token, hostSocket string, watched bool) []string {
	// Never nil: exec would make the child inherit the host's environment.
	out := slices.DeleteFunc(append([]string{}, env...), func(e string) bool {
		return strings.HasPrefix(e, RunTokenEnv+"=") || strings.HasPrefix(e, RunHostSocketEnv+"=") ||
			strings.HasPrefix(e, RunWatchedEnv+"=")
	})
	if token != "" {
		out = append(out, RunTokenEnv+"="+token, RunHostSocketEnv+"="+hostSocket)
		if watched {
			out = append(out, RunWatchedEnv+"="+token)
		}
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
// address; a refused one leaves the earlier address in place. One older than
// the address held (a lower Revision) is taken and dropped: its writer has
// sent a newer one already.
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
	if s.native.addr != nil && m.Revision < s.native.addr.Revision {
		return "" // superseded: answered as taken, so it is not sent again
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

// routeThread answers the conversation registered for the live run a token
// names; "" for any other token or a run with none. A malformed request gets
// "" as well: the answer never says which tokens exist.
func (s *Server) routeThread(c *conn, p []byte) {
	var m RouteThreadMsg
	_ = json.Unmarshal(p, &m) // a bad payload is an empty token: no run has it
	c.send(RouteThreadReply, encode(RouteThreadReplyMsg{Thread: s.threadOf(m.RunToken)}))
}

func (s *Server) threadOf(token string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.sessions {
		if thread, ok := sess.threadFor(token); ok {
			return thread
		}
	}
	return ""
}

// threadFor is the run's registered conversation when token is its own.
func (s *session) threadFor(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.native.token == "" || subtle.ConstantTimeCompare([]byte(s.native.token), []byte(token)) != 1 {
		return "", false
	}
	if s.native.addr == nil {
		return "", true
	}
	return s.native.addr.Conversation, true
}

func refuseRoute(c *conn, code string) {
	c.send(Error, encode(ErrorMsg{Message: code, Code: code}))
}

// channelFor reports whether a line of conversation may take the run's own
// channel (registered for that conversation, not switched off for good),
// whether it waits for the late confirmation of an earlier line, and the
// address it was registered at, read in the same look.
func (s *session) channelFor(conversation string) (usable, unconfirmed bool, addr RegisterRouteMsg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := &s.native
	if n.route == nil || n.addr == nil || conversation == "" || n.addr.Conversation != conversation ||
		s.exited || s.reaped {
		return false, false, RegisterRouteMsg{}
	}
	switch n.off {
	case "":
		return true, false, *n.addr
	case offUnknown:
		return true, true, *n.addr
	default:
		return false, false, RegisterRouteMsg{}
	}
}

// switchOff stops the channel's use for this run. A slow refusal is never
// undone, so it is not replaced.
func (s *session) switchOff(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.native.off != offSlow {
		s.native.off = why
	}
}

// lateConfirmed turns the channel on again when the line that switched it
// off has arrived after all. The caller holds the turn.
func (s *session) lateConfirmed() bool {
	if !s.native.route.LateConfirmed() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.native.off != offUnknown {
		return false
	}
	s.native.off = ""
	return true
}

// deliverNative gives a line to the run's own channel, in the order of the
// spec's section 5 (2026-12-21-native-session-delivery-design.md). done
// false: nothing was written, the line takes the paste. tried: the route
// was given the line and refused it before any byte went out; the paste
// then holds at a permission dialog whatever the request says (spec C4).
func (s *Server) deliverNative(c *conn, sess *session, req DeliverReq, text string,
	replies <-chan DeliverCheckReplyMsg, start time.Time) (out DeliveredMsg, done, tried bool) {
	usable, unconfirmed, _ := sess.channelFor(req.Conversation)
	if !usable {
		return DeliveredMsg{}, false, false
	}
	turn := sess.native.turn
	switch {
	case unconfirmed:
		// Off until its last line shows up: one look, and no wait for it.
		select {
		case turn <- struct{}{}:
		default:
			return DeliveredMsg{}, false, false
		}
	case sess.dialogUp():
		return heldFor(HeldDialog), true, false
	default:
		select {
		case turn <- struct{}{}:
		default:
			select {
			case turn <- struct{}{}:
			case <-s.opts.after(nativeTurnWait):
				return heldFor(HeldNativeBusy), true, false
			}
		}
	}
	defer func() { <-turn }()
	// The line before this one may have switched the channel off meanwhile.
	// chosen is the address of the conversation checked here, read under
	// the same lock: the line is written there or nowhere.
	usable, unconfirmed, chosen := sess.channelFor(req.Conversation)
	if s.opts.chose != nil {
		s.opts.chose()
	}
	if !usable || unconfirmed && !sess.lateConfirmed() {
		return DeliveredMsg{}, false, false
	}
	if sess.dialogUp() {
		return heldFor(HeldDialog), true, false
	}
	reply := s.recheck(c, req.ID, replies)
	switch {
	case !reply.Fresh:
		return heldFor(TypedCheckFailed), true, false
	case !reply.CanSubmit:
		return heldFor(TypedCannotSubmit), true, false
	case reply.AnswersDialog:
		return heldFor(HeldDialog), true, false
	}
	if !s.current(sess, req.Row, req.Run) {
		return DeliveredMsg{Outcome: OutcomeNoSession}, true, false
	}
	// The last look before the route writes: a dialog or another
	// conversation (a /clear re-registered the run) came up during the
	// re-check. The screen is no longer the one checked, so nothing is
	// written, not even the paste.
	if out, ok := sess.stillFor(chosen, req.Conversation); !ok {
		return out, true, false
	}

	res, why := s.sendNative(sess, chosen, text)
	switch res {
	case nativeSent:
		return DeliveredMsg{Outcome: OutcomeSubmitted}, true, false
	case nativeUnknown:
		sess.switchOff(offUnknown)
		s.opts.Logf("session-host: deliver: session %d: native_unknown", req.Row)
		return DeliveredMsg{Outcome: DeliverUnknown}, true, false
	case nativeNotSent: // nothing went out: the paste, while it has time
	}
	if why == "" {
		why = whyUnknownReason
	}
	// A run that ended during the send is gone, not slow: a hold would be
	// tried again.
	if !s.current(sess, req.Row, req.Run) {
		return DeliveredMsg{Outcome: OutcomeNoSession}, true, false
	}
	if s.opts.Now().Sub(start) > nativePasteBy {
		sess.switchOff(offSlow)
		s.opts.Logf("session-host: deliver: session %d: native_slow (%s)", req.Row, why)
		return heldFor(HeldNativeSlow), true, false
	}
	s.opts.Logf("session-host: deliver: session %d: native_not_sent (%s)", req.Row, why)
	return DeliveredMsg{}, false, true
}

// sendNative is the route's Send, ended early by the end of the run. No lock
// is held: it waits on the agent.
func (s *Server) sendNative(sess *session, to RegisterRouteMsg, text string) (nativeResult, string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-sess.native.runDone:
			cancel()
		case <-ctx.Done():
		}
	}()
	return sess.native.route.Send(ctx, to.address(), text)
}

func heldFor(reason string) DeliveredMsg { return DeliveredMsg{Outcome: OutcomeHeld, Reason: reason} }

// stillFor is ok while the run is up, no dialog is up and the run's address
// is chosen, still for conversation; otherwise the answer to give. A
// registration after this look does not matter: Send writes to chosen.
func (s *session) stillFor(chosen RegisterRouteMsg, conversation string) (DeliveredMsg, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.exited || s.reaped:
		return DeliveredMsg{Outcome: OutcomeNoSession}, false
	case s.prompt.dialog:
		return heldFor(HeldDialog), false
	case chosen.Conversation != conversation || s.native.addr == nil ||
		s.native.addr.Conversation != conversation ||
		s.native.addr.Socket != chosen.Socket || s.native.addr.Secret != chosen.Secret:
		return heldFor(TypedCheckFailed), false
	default:
		return DeliveredMsg{}, true
	}
}

// dialogUp reports whether a permission dialog is up (PromptHint).
func (s *session) dialogUp() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prompt.dialog
}

// current reports whether sess is still the live run of row and run.
func (s *Server) current(sess *session, row int64, run string) bool {
	if s.lookup(row, run) != sess {
		return false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return !sess.exited && !sess.reaped
}
