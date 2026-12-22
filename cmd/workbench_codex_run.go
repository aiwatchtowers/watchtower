package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/codexrun"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

// codexSocketDir is a seam: no test touches this Mac's real socket folder.
var codexSocketDir = sessionhost.OwnSocketDir

// codexRunGuardPid is the hidden guard mode's app-server: codex-run starts
// itself as `workbench codex-run --codex-run-guard <pid>` with its pipe on
// fd 3 (codexrun.Guard).
var codexRunGuardPid int

var workbenchCodexRunCmd = &cobra.Command{
	Use:   "codex-run -- <codex> [args...]",
	Short: "Run Codex in this terminal behind its app-server",
	Long: "Starts a Codex app-server on a private socket and the normal Codex screen connected to it, so the\n" +
		"session host can hand the session a message without its prompt. Everything after the first `--` is\n" +
		"the Codex launch line. When the app-server does not start, that line runs as it is. The exit code\n" +
		"is Codex's; 1 when the app-server ends under a running screen.",
	// A terminal's launcher: reads no config and opens no database.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE: func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed(codexRunGuardFlag) {
			return runCodexGuard(args)
		}
		if cmd.ArgsLenAtDash() != 0 || len(args) == 0 {
			return usageError("usage: watchtower workbench %s", cmd.Use)
		}
		dir, err := codexSocketDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, err) // codexrun runs plain Codex then
		}
		opts := codexrun.Options{SocketDir: dir, Register: codexRunRegister(os.Getenv), Log: codexRunLog(dir)}
		if code := codexrun.Run(cmd.Context(), args, opts); code != 0 {
			return &exitCodeError{code: code, err: errQuietExit}
		}
		return nil
	},
}

// codexRunLogName is the file in the socket folder that takes codex-run's
// lines about its relay's gate: nothing may print under the screen.
const codexRunLogName = "codex-run.log"

// codexRunLogMax is the size at which codexRunLogName rotates.
const codexRunLogMax = 1 << 20

// codexRunLog appends each line, stamped with the time and this process,
// to codexRunLogName in dir, opened at the first line. Best effort: a line
// that cannot be written is dropped. nil without a folder.
func codexRunLog(dir string) func(string) {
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
			if f, err = newRotatingFile(filepath.Join(dir, codexRunLogName), codexRunLogMax); err != nil {
				f = nil
				return
			}
			f.shared = true // other codex-run processes write the same file
		}
		_, _ = fmt.Fprintf(f, "%s codex-run %d: %s\n", time.Now().UTC().Format(time.RFC3339), os.Getpid(), line)
	}
}

var codexRunGuardFlag = strings.TrimPrefix(codexrun.GuardArg, "--")

// codexRunRegister is codex-run's relay's registration: the thread the screen
// shows ("" while it switches) at socket, for the run the session host
// launched, with the relay's revision. nil outside such a run. The relay
// sends a failed one again; a host that has no Codex channel (no
// FeatureRouteThread) or no longer knows the run takes none, so that is no
// failure: nothing is native there. Any other refusal of the host is for
// good (codexrun.ErrRefused): sent again, it is refused again.
func codexRunRegister(getenv func(string) string) func(ctx context.Context, socket, thread string, revision uint64) error {
	token, host := getenv(sessionhost.RunTokenEnv), getenv(sessionhost.RunHostSocketEnv)
	if token == "" || host == "" {
		return nil
	}
	d := sessionstart.Dialer(dialSessionHost)
	return func(ctx context.Context, socket, thread string, revision uint64) error {
		err := d.RegisterRoute(ctx, sessionhost.RegisterRouteMsg{
			RunToken: token, Kind: sessionagent.RouteCodexAppServer, Socket: socket, Conversation: thread,
			Revision: revision,
		}, host, registerRouteWait)
		var refused *sessionhost.HostError
		switch {
		case errors.Is(err, sessionhost.ErrFeatureMissing), errors.As(err, &refused) && refused.Code == sessionhost.ErrorUnknownRun:
			return nil
		case refused != nil:
			return fmt.Errorf("%w: %s", codexrun.ErrRefused, refused.Code)
		}
		return err //nolint:wrapcheck // the relay only retries it
	}
}

// runCodexGuard is the guard: it ends the app-server once the codex-run that
// started it is gone. Its stdout is codex-run's, for "ready" alone.
func runCodexGuard(args []string) error {
	// Only codex-run's pipe: the end of anything else would signal the pid.
	// Checked before an *os.File owns fd 3, which may be another's then.
	var st syscall.Stat_t
	if err := syscall.Fstat(3, &st); len(args) != 0 || codexRunGuardPid <= 0 || err != nil || uint32(st.Mode)&syscall.S_IFMT != syscall.S_IFIFO {
		return usageError("usage: watchtower workbench codex-run %s <app-server pid>, with codex-run's pipe on fd 3", codexrun.GuardArg)
	}
	if code := codexrun.Guard(codexRunGuardPid, os.NewFile(3, "codex-run"), codexrun.GuardOptions{}); code != 0 {
		return &exitCodeError{code: code, err: errQuietExit}
	}
	return nil
}

func init() {
	workbenchCodexRunCmd.Flags().IntVar(&codexRunGuardPid, codexRunGuardFlag, 0, "")
	_ = workbenchCodexRunCmd.Flags().MarkHidden(codexRunGuardFlag) // it is defined just above
	workbenchCmd.AddCommand(workbenchCodexRunCmd)
}
