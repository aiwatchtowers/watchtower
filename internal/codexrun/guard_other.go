//go:build !darwin

package codexrun

import "os"

// GuardSupported tells whether this system has the guard. It is built on
// kqueue, so only macOS has it: elsewhere codex-run runs plain Codex, as
// nothing would end its app-server after a kill of codex-run.
func GuardSupported() bool { return false }

// Guard is not built here: it watches nothing and returns 1.
func Guard(int, *os.File, GuardOptions) int { return 1 }
