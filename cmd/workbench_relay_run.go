package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/harness"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

// relaySocketDir is a seam: no test touches this Mac's real socket folder.
var relaySocketDir = sessionhost.OwnSocketDir

// newRelayRunCmd is `workbench <verb> -- <launch line>` of a harness whose
// session screen runs behind a relay (harness.ScreenRelay); route is that
// harness's Caps.Session.NativeRoute, the kind the relay registers.
func newRelayRunCmd(spec harness.ScreenRelaySpec, route string) *cobra.Command {
	// The hidden guard mode's process: the relay starts itself as `workbench
	// <verb> --<guard flag> <pid>` with its pipe on fd 3.
	var guardPid int
	c := &cobra.Command{
		Use:   spec.Verb + " " + spec.Use,
		Short: spec.Short,
		Long:  spec.Long,
		// A terminal's launcher: reads no config and opens no database.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed(spec.GuardFlag) {
				return runRelayGuard(spec, guardPid, args)
			}
			if cmd.ArgsLenAtDash() != 0 || len(args) == 0 {
				return usageError("usage: watchtower workbench %s", cmd.Use)
			}
			dir, err := relaySocketDir()
			if err != nil {
				fmt.Fprintln(os.Stderr, err) // the relay runs the plain line then
			}
			opts := harness.ScreenRelayOptions{SocketDir: dir, Register: relayRegister(os.Getenv, route), Log: relayLog(spec.Verb, dir)}
			if code := spec.Run(cmd.Context(), args, opts); code != 0 {
				return &exitCodeError{code: code, err: errQuietExit}
			}
			return nil
		},
	}
	c.Flags().IntVar(&guardPid, spec.GuardFlag, 0, "")
	_ = c.Flags().MarkHidden(spec.GuardFlag) // it is defined just above
	return c
}

// relayLogMax is the size at which a relay's log rotates.
const relayLogMax = 1 << 20

// relayLog appends each line, stamped with the time and this process, to
// <verb>.log in dir (nothing may print under the screen), opened at the
// first line. Best effort: a line that cannot be written is dropped. nil
// without a folder.
func relayLog(verb, dir string) func(string) {
	if dir == "" {
		return nil
	}
	var mu sync.Mutex
	var f *rotatingFile
	return func(line string) {
		mu.Lock()
		defer mu.Unlock()
		if f == nil {
			var err error
			if f, err = newRotatingFile(filepath.Join(dir, verb+".log"), relayLogMax); err != nil {
				f = nil
				return
			}
			f.shared = true // other relay processes write the same file
		}
		_, _ = fmt.Fprintf(f, "%s %s %d: %s\n", time.Now().UTC().Format(time.RFC3339), verb, os.Getpid(), line)
	}
}

// relayRegister is a relay's registration: the conversation the screen
// shows ("" while it switches) at socket, for the run the session host
// launched, with the relay's revision and route kind. nil outside such a run. The relay
// sends a failed one again; a host that has no such channel (no
// FeatureRouteThread) or no longer knows the run takes none, so that is no
// failure: nothing is native there. Any other refusal of the host is for
// good (harness.ErrRelayRefused): sent again, it is refused again.
func relayRegister(getenv func(string) string, route string) func(ctx context.Context, socket, thread string, revision uint64) error {
	token, host := getenv(sessionhost.RunTokenEnv), getenv(sessionhost.RunHostSocketEnv)
	if token == "" || host == "" {
		return nil
	}
	d := sessionstart.Dialer(dialSessionHost)
	return func(ctx context.Context, socket, thread string, revision uint64) error {
		err := d.RegisterRoute(ctx, sessionhost.RegisterRouteMsg{
			RunToken: token, Kind: route, Socket: socket, Conversation: thread,
			Revision: revision,
		}, host, registerRouteWait)
		var refused *sessionhost.HostError
		switch {
		case errors.Is(err, sessionhost.ErrFeatureMissing), errors.As(err, &refused) && refused.Code == sessionhost.ErrorUnknownRun:
			return nil
		case refused != nil:
			return fmt.Errorf("%w: %s", harness.ErrRelayRefused, refused.Code)
		}
		return err //nolint:wrapcheck // the relay only retries it
	}
}

// runRelayGuard is the guard: it ends process pid once the relay that
// started it is gone. Its stdout is the relay's, for "ready" alone.
func runRelayGuard(spec harness.ScreenRelaySpec, pid int, args []string) error {
	// Only the relay's pipe: the end of anything else would signal the pid.
	// Checked before an *os.File owns fd 3, which may be another's then.
	var st syscall.Stat_t
	if err := syscall.Fstat(3, &st); len(args) != 0 || pid <= 0 || err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return usageError("usage: watchtower workbench %s --%s <app-server pid>, with %[1]s's pipe on fd 3", spec.Verb, spec.GuardFlag)
	}
	if code := spec.Guard(pid, os.NewFile(3, spec.Verb)); code != 0 {
		return &exitCodeError{code: code, err: errQuietExit}
	}
	return nil
}

// addRelayRunCmds adds the relay command of every registered harness that
// has one. It runs at init for the modules this package already imports (so
// the command tree is whole before Execute) and again from Execute, when
// main has registered every module; a command already there stays.
func addRelayRunCmds() {
	for _, h := range harness.With[harness.ScreenRelay]() {
		r, _ := harness.As[harness.ScreenRelay](h)
		spec := r.ScreenRelay()
		if slices.ContainsFunc(workbenchCmd.Commands(), func(c *cobra.Command) bool { return c.Name() == spec.Verb }) {
			continue
		}
		workbenchCmd.AddCommand(newRelayRunCmd(spec, h.Caps().Session.NativeRoute))
	}
}

func init() { addRelayRunCmds() }
