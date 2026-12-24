package harness

import (
	"context"
	"errors"
	"os"
)

// ErrRelayRefused is a ScreenRelayOptions.Register failure that repeats: the
// session host refused the registration for good.
var ErrRelayRefused = errors.New("the session host refused the registration")

// ScreenRelay is a harness whose session screen Watchtower starts behind a
// relay of its own, so the session host has a channel into it: the
// session's launch line is `<watchtower> workbench <Verb> -- <line>`.
type ScreenRelay interface {
	ScreenRelay() ScreenRelaySpec
}

// ScreenRelaySpec is the `workbench <Verb>` command of a harness's relay.
type ScreenRelaySpec struct {
	Verb string
	// Use is the command's argument line after the verb; Short and Long are
	// its help.
	Use, Short, Long string
	// Active reports whether a hook's environment is a relayed run's.
	Active func(getenv func(string) string) bool
	// Run runs the launch line on this process's terminal and returns the
	// screen's exit code.
	Run func(ctx context.Context, line []string, o ScreenRelayOptions) (exitCode int)
	// GuardFlag is the hidden flag (no dashes) of the guard mode, `workbench
	// <Verb> --<GuardFlag> <pid>` with the relay's pipe on fd 3; Guard ends
	// process pid once the relay is gone.
	GuardFlag string
	Guard     func(pid int, pipe *os.File) (exitCode int)
}

// ScreenRelayOptions is what the host gives ScreenRelaySpec.Run.
type ScreenRelayOptions struct {
	// SocketDir is the owner's private folder for the relay's sockets; empty
	// means there is none.
	SocketDir string
	// Register gives the session host the conversation the screen shows (""
	// while it switches) at socket, for this run; nil registers nothing. A
	// failed one is sent again unless it wraps ErrRelayRefused.
	Register func(ctx context.Context, socket, conversation string, revision uint64) error
	// Log takes the relay's own lines; it must not print under the screen.
	Log func(line string)
}
