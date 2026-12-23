//go:build !darwin

package codexrun

import (
	"net"
	"os"
)

// GuardSupported tells whether this system has the guard. It is built on
// kqueue, so only macOS has it: elsewhere codex-run runs plain Codex, as
// nothing would end its app-server after a kill of codex-run.
func GuardSupported() bool { return false }

// Guard is not built here: it watches nothing and returns 1.
func Guard(int, *os.File, GuardOptions) int { return 1 }

// childOf is not known here: codex-run runs plain Codex.
func childOf(int, int) bool { return false }

// peerPid is not known here: codex-run runs plain Codex.
func peerPid(net.Conn) int { return 0 }
