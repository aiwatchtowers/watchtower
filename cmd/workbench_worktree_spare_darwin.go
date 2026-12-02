package cmd

import (
	"log"

	"golang.org/x/sys/unix"
)

// lowerToBackgroundPriority puts this process in macOS's background band
// (PRIO_DARWIN_BG: lowest CPU and I/O priority, the way Time Machine runs);
// the git and claude children it starts inherit it. A refusal is logged and
// the prep goes on at its own priority.
func lowerToBackgroundPriority() {
	if err := unix.Setpriority(unix.PRIO_DARWIN_PROCESS, 0, unix.PRIO_DARWIN_BG); err != nil {
		log.Printf("spare worktree: the background priority was refused: %v", err)
	}
}
