package agy

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"watchtower/internal/harness"
)

// probeArgs is the sign-in probe's argv after the binary
// (testdata/l0/login_status_*.txt: exit 0 signed in, exit 1 signed out).
var probeArgs = []string{"login", "--status"}

// authStatusTimeout bounds the probe; past it the probe's process group is
// killed and the state is unknown. Tests shorten it.
var authStatusTimeout = 5 * time.Second

// withProbeTimeout is ctx bounded by authStatusTimeout. A test replaces it
// to let the deadline pass at a moment it chooses.
var withProbeTimeout = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, authStatusTimeout)
}

// probeAuth runs the probe and reads its exit code only: 0 is signed in, 1
// is signed out; any other exit, a signal, a probe that does not start,
// times out or is cancelled with ctx is unknown. The child's output is
// discarded unread, because it names the owner's account: none of it reaches
// the state, a log or an error.
func probeAuth(ctx context.Context, bin string) harness.AuthState {
	ctx, cancel := withProbeTimeout(ctx)
	defer cancel()
	err := runGroup(ctx, exec.CommandContext(ctx, bin, probeArgs...))
	if ctx.Err() != nil {
		return harness.AuthUnknown
	}
	if err == nil {
		return harness.AuthSignedIn
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return harness.AuthSignedOut
	}
	return harness.AuthUnknown
}
