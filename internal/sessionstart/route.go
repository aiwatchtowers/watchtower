package sessionstart

import (
	"context"
	"errors"
	"os"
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

// RowRuns reports whether the host at hostSocket has a live run of row of the
// workspace at dbPath. No host, and one that does not answer within wait, is
// a no: only the host's own answer to a launch is final.
func (d Dialer) RowRuns(ctx context.Context, hostSocket, dbPath string, row int64, wait time.Duration) bool {
	runs := false
	err := d.With(ctx, hostSocket, wait, func(ctx context.Context, c *sessionhost.Client) error {
		list, err := c.List(ctx)
		info, ok := findRun(list, sessionhost.Scope(dbPath), row)
		runs = ok && !info.Exited
		return err //nolint:wrapcheck // dropped below
	})
	return err == nil && runs
}

// RegisterRoute gives the host at hostSocket the address of the input
// channel of the run m.RunToken names, within wait.
//
// A Codex app-server address is codex-run's relay's to write (P1): it names
// the thread the screen shows, "" while the screen switches, and the hook
// never registers one. A host that does not announce FeatureRouteThread would
// refuse that "" and keep the thread the screen left, so it gets no Codex
// address at all and pastes every line: RegisterRoute sends nothing there and
// answers sessionhost.ErrFeatureMissing.
func (d Dialer) RegisterRoute(ctx context.Context, m sessionhost.RegisterRouteMsg, hostSocket string, wait time.Duration) error {
	return d.With(ctx, hostSocket, wait, func(ctx context.Context, c *sessionhost.Client) error {
		if m.Kind == sessionagent.RouteAppServer && !c.Supports(sessionhost.FeatureRouteThread) {
			return sessionhost.ErrFeatureMissing
		}
		return c.RegisterRoute(ctx, m) //nolint:wrapcheck // names the operation already
	})
}

// routeThreadPoll is the pause between two reads of RouteThread's wait.
const routeThreadPoll = 50 * time.Millisecond

// RouteThread reads the conversation registered for the live run runToken
// names on the host at hostSocket: "" when none is. A non-empty want waits
// for that conversation, reading again until it is registered or wait is up,
// and then answers the last one read; the conversation of another run is
// never taken for it. The error is the first read's, or the host's.
func (d Dialer) RouteThread(ctx context.Context, runToken, want, hostSocket string, wait time.Duration) (string, error) {
	var thread string
	read := false
	err := d.With(ctx, hostSocket, wait, func(ctx context.Context, c *sessionhost.Client) error {
		for {
			got, err := c.RouteThread(ctx, runToken)
			if err != nil {
				return err //nolint:wrapcheck // names the operation already
			}
			thread, read = got, true
			if want == "" || got == want {
				return nil
			}
			t := time.NewTimer(routeThreadPoll)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil
			case <-t.C:
			}
		}
	})
	if read && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)) {
		err = nil // the wait is up: the last one read stands
	}
	return thread, err
}

// RegisterRoute is Dialer.RegisterRoute through sessionhost.Dial.
func RegisterRoute(ctx context.Context, m sessionhost.RegisterRouteMsg, hostSocket string, wait time.Duration) error {
	return Dialer(sessionhost.Dial).RegisterRoute(ctx, m, hostSocket, wait)
}
