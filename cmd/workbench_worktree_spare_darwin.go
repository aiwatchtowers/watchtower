package cmd

import (
	"log"

	"golang.org/x/sys/unix"
)

// setBackgroundPriority puts this process in macOS's background band
// (PRIO_DARWIN_BG: lowest CPU and I/O priority, the way Time Machine runs)
// or takes it out again; the git children it starts meanwhile inherit it. A
// refusal is logged and the prep goes on at the priority it has.
func setBackgroundPriority(on bool) {
	prio := 0
	if on {
		prio = unix.PRIO_DARWIN_BG
	}
	if err := unix.Setpriority(unix.PRIO_DARWIN_PROCESS, 0, prio); err != nil {
		log.Printf("spare worktree: the background priority change was refused: %v", err)
	}
}
