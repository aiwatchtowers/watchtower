package sessionstart

import (
	"context"
	"time"

	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
)

// Dialer opens a client of the session host listening at socket:
// sessionhost.Dial, or a fake in tests.
type Dialer func(ctx context.Context, socket string) (*sessionhost.Client, error)

// With runs fn on a client of the host at hostSocket, the dial and fn
// together bounded by wait, and closes the client after it. It never starts
// a host.
func (d Dialer) With(ctx context.Context, hostSocket string, wait time.Duration, fn func(context.Context, *sessionhost.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	c, err := d(ctx, hostSocket)
	if err != nil {
		return err //nolint:wrapcheck // names the session host already
	}
	defer func() { _ = c.Close() }()
	return fn(ctx, c)
}

// RegisterRoute gives the host at hostSocket the address of the input
// channel of the run m.RunToken names, within wait.
//
// A Codex app-server address is codex-run's relay's to write (P1): it names
// the thread the screen shows, "" while the screen switches. A host that does
// not announce FeatureRouteThread would refuse that "" and keep the thread
// the screen left, and it is the one the hook registers on as before; there
// RegisterRoute sends nothing and answers sessionhost.ErrFeatureMissing.
func (d Dialer) RegisterRoute(ctx context.Context, m sessionhost.RegisterRouteMsg, hostSocket string, wait time.Duration) error {
	return d.With(ctx, hostSocket, wait, func(ctx context.Context, c *sessionhost.Client) error {
		if m.Kind == sessionagent.RouteCodexAppServer && !c.Supports(sessionhost.FeatureRouteThread) {
			return sessionhost.ErrFeatureMissing
		}
		return c.RegisterRoute(ctx, m) //nolint:wrapcheck // names the operation already
	})
}

// RouteThread reads the conversation registered for the live run runToken
// names on the host at hostSocket, within wait: "" when none is.
func (d Dialer) RouteThread(ctx context.Context, runToken, hostSocket string, wait time.Duration) (string, error) {
	var thread string
	err := d.With(ctx, hostSocket, wait, func(ctx context.Context, c *sessionhost.Client) error {
		var err error
		thread, err = c.RouteThread(ctx, runToken)
		return err //nolint:wrapcheck // names the operation already
	})
	return thread, err
}

// RegisterRoute is Dialer.RegisterRoute through sessionhost.Dial.
func RegisterRoute(ctx context.Context, m sessionhost.RegisterRouteMsg, hostSocket string, wait time.Duration) error {
	return Dialer(sessionhost.Dial).RegisterRoute(ctx, m, hostSocket, wait)
}
