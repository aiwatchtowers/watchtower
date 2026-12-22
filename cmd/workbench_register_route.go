package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/codexrun"
	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

// The variables that name a run's own input channel. Claude Code sets its
// two in its hooks' environment.
const (
	claudeSocketEnv = "CLAUDE_CODE_MESSAGING_SOCKET"
	claudeTokenEnv  = "CLAUDE_CODE_MESSAGING_TOKEN"
)

// registerRouteWait bounds a registration, the dial and the host's answer
// together: the brief waits for it.
const registerRouteWait = time.Second

// dialSessionHost is a seam for tests.
var dialSessionHost = sessionhost.Dial

// sessionStart is what a SessionStart hook recorded on its row.
type sessionStart struct {
	ev hookEvent
	// own: the row is on the event's conversation now. False for a nested
	// run, which inherits the row's variables and its run token.
	own bool
}

// rowOnConversation reads whether row rowID stores sessionID, after the
// hook's writes: a lost or failed move answers no.
func rowOnConversation(database *db.DB, rowID int64, sessionID string) (bool, error) {
	row, err := database.GetTerminalSession(rowID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the row's conversation: %w", err)
	}
	return sessionID != "" && row.ClaudeSessionID.String == sessionID, nil
}

// registerStart gives the session host the channel of a start of the row's
// own conversation. Best effort: a failure is one stderr line with a code
// alone, since the error may quote what the host answered.
func registerStart(stderr io.Writer, agent agentkind.Kind, start sessionStart) {
	if !start.own {
		return
	}
	// The brief prints after this whatever happens here.
	defer func() {
		if recover() != nil {
			routeNotRegistered(stderr, "internal_error")
		}
	}()
	if err := registerRoute(context.Background(), string(agent), start.ev, os.Getenv); err != nil {
		routeNotRegistered(stderr, routeFailureCode(err))
	}
}

func routeNotRegistered(stderr io.Writer, code string) {
	fmt.Fprintf(stderr, "watchtower: workbench brief: input channel not registered: %s\n", code)
}

// registerRoute tells the session host the address of the input channel of
// the run this hook belongs to. Without a channel, or without the token
// and the socket of the host that launched the run, it does nothing. It never
// starts a host.
func registerRoute(ctx context.Context, agent string, ev hookEvent, getenv func(string) string) error {
	m := sessionhost.RegisterRouteMsg{
		RunToken:     getenv(sessionhost.RunTokenEnv),
		Kind:         sessionagent.CapsOf(agent).NativeRoute,
		Conversation: ev.SessionID,
	}
	switch m.Kind {
	case sessionagent.RouteClaudeSocket:
		m.Socket, m.Secret = getenv(claudeSocketEnv), getenv(claudeTokenEnv)
		m.Transcript = absTranscriptPath(ev.TranscriptPath)
		if m.Secret == "" {
			return nil
		}
	case sessionagent.RouteCodexAppServer:
		m.Socket = getenv(codexrun.SocketEnv)
	}
	socket := getenv(sessionhost.RunHostSocketEnv)
	if m.RunToken == "" || m.Socket == "" || socket == "" {
		return nil
	}
	return sessionstart.Dialer(dialSessionHost).With(ctx, socket, registerRouteWait, func(ctx context.Context, c *sessionhost.Client) error {
		if m.Kind == sessionagent.RouteCodexAppServer && c.Supports(sessionhost.FeatureRouteThread) {
			// codex-run's relay is the run's only writer (P1): it names the
			// thread the screen shows, which this hook cannot know. An
			// older host takes the hook's registration, as before.
			return nil
		}
		return c.RegisterRoute(ctx, m) //nolint:wrapcheck // names the operation already
	})
}

// routeFailureCode is all a failed registration says.
func routeFailureCode(err error) string {
	var refused *sessionhost.HostError
	switch {
	case errors.As(err, &refused):
		if refused.Code == sessionhost.ErrorUnknownRun || refused.Code == sessionhost.ErrorBadRoute {
			return refused.Code
		}
		return sessionhost.ErrorRouteRefused
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "host_timeout"
	case errors.Is(err, sessionhost.ErrFeatureMissing):
		return "host_too_old"
	}
	return "host_unreachable"
}
