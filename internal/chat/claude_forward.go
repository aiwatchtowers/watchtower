package chat

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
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

// forwardRejected reports whether the exited, swept child p is a CLI older
// than forwardHelpersFlag that refused to start with it, and remembers its
// binary. Such a CLI prints nothing on stdout; any other early exit is the
// turn's own failure.
func forwardRejected(p *claudeProc) bool {
	if p == nil || !p.forwards || p.spoke.Load() {
		return false
	}
	waitClosed(p.errDone, 500*time.Millisecond)
	if !strings.Contains(p.stderr.String(), "unknown option '"+forwardHelpersFlag+"'") {
		return false
	}
	noForwardFlag.add(p.binary)
	return true
}

// replaceRefusing waits for p's end and, when p refused forwardHelpersFlag
// with no message sent to it, starts its replacement at once: the warm start
// and the connector list do not wait for the first message. A turn that got
// to p first starts its own (attemptTurn).
func (b *claudeBackend) replaceRefusing(p *claudeProc) {
	<-p.exited
	sweep(p)
	waitClosed(p.outDone, exitedOutputWait) // its first line, if any, is read
	waitClosed(p.errDone, 500*time.Millisecond)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.proc != p || p.served || !forwardRejected(p) {
		return
	}
	if _, err := b.spawnLocked(); err != nil {
		// The next message tries again and reports it.
		fmt.Fprintf(b.warn(), "chat: restarting claude without %s: %v\n", forwardHelpersFlag, err)
	}
}
