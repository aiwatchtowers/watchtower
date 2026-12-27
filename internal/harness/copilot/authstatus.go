package copilot

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"

	"watchtower/internal/harness"
)

// The Copilot CLI has no status command (spec 2026-12-13-copilot-harness
// -design, "Facet by facet"), so the sign-in state is read from a call
// that needs the sign-in: listing the account's remote sessions. C0
// capture 0.5 (testdata/capture-1.0.125/CAPTURE.md): signed in, it exits
// 0; offline, it exits 1 after about 5 s; a signed-out answer could not be
// produced, so no exit reads as signed out until a capture shows one.

// probeArgs is the probe's argv after the binary. No --no-auto-update:
// whether the CLI updates itself is the owner's setting.
var probeArgs = []string{"sessions", "list", "--remote", "--json"}

// probeTimeout bounds the probe; past it the probe's process group is
// killed and the state is unknown. Tests shorten it.
var probeTimeout = 10 * time.Second

// probeAuth runs the probe: exit 0 is signed in; any other exit, a probe
// that does not start, times out or is cancelled with ctx is unknown,
// never signed in by guess. The child's output is discarded unread, so
// none of it reaches the state, a log or an error; its environment is
// the caller's, untouched (the token variables are never read or
// stripped). It runs in its own process group, killed whole on timeout and
// on cancel, so no child of a hung CLI outlives it.
func probeAuth(ctx context.Context, bin string) harness.AuthState {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, probeArgs...)
	// A neutral folder: the probe reads nothing from the caller's.
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		// Best effort: a child forked as the group was killed escapes that
		// kill; the group lives on while it does, so its id still names
		// it. ESRCH (the group already gone) is the usual answer, ignored.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil || ctx.Err() != nil {
		return harness.AuthUnknown
	}
	return harness.AuthSignedIn
}
