package chat

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// forwardHelpersFlag makes the CLI print its helpers' messages.
	forwardHelpersFlag = "--forward-subagent-text"
	// noBackgroundTasksEnv, set to 1, keeps every helper inside its turn.
	noBackgroundTasksEnv = "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"
)

// cliBinary is a claude executable as it was at a spawn: an update changes
// its modification time (a link is followed to its version's file).
type cliBinary struct {
	path    string
	modTime time.Time
}

// statCLI finds the binary as the spawn will; a missing one keeps its name
// and the spawn reports it.
func statCLI(name string) cliBinary {
	b := cliBinary{path: name}
	if path, err := exec.LookPath(name); err == nil {
		b.path = path
	}
	if info, err := os.Stat(b.path); err == nil {
		b.modTime = info.ModTime()
	}
	return b
}

// cliMemory remembers, for this process's life, the binaries that refused
// forwardHelpersFlag: one modification time per path.
type cliMemory struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

var noForwardFlag = cliMemory{seen: map[string]time.Time{}}

func (m *cliMemory) add(b cliBinary) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen[b.path] = b.modTime
}

func (m *cliMemory) has(b cliBinary) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	modTime, ok := m.seen[b.path]
	return ok && modTime.Equal(b.modTime)
}

// forwarding is what a child got of forwardHelpersFlag and how it took it.
type forwarding struct {
	forwards bool        // the child got the flag
	binary   cliBinary   // the CLI it runs
	spoke    atomic.Bool // set at its first stdout line
	stderr   *boundedBuffer
	errDone  chan struct{} // closed when stderr reaches EOF
}

// refused reports whether the exited, swept child is a CLI older than
// forwardHelpersFlag that refused to start with it, and remembers its binary.
// Such a CLI prints nothing on stdout; any other early exit is the turn's own
// failure.
func (f *forwarding) refused() bool {
	if !f.forwards || f.spoke.Load() {
		return false
	}
	waitClosed(f.errDone, forwardStderrWait)
	if !strings.Contains(f.stderr.String(), "unknown option '"+forwardHelpersFlag+"'") {
		return false
	}
	noForwardFlag.add(f.binary)
	return true
}

// forwardStderrWait bounds the wait for an exited child's stderr.
const forwardStderrWait = 500 * time.Millisecond
