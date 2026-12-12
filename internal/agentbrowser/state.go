package agentbrowser

import (
	"fmt"
	"os/exec"

	"watchtower/internal/fsutil"
)

// stateHandoff is how one child start receives the storage state (cookies,
// local storage): its --storage-state path and what to do around the start.
type stateHandoff struct {
	path string
	// attach runs on the built command before it starts (adds the pipe).
	attach func(cmd *exec.Cmd) error
	// started runs after the start, whether it succeeded or not (closes
	// the parent's copy of the pipe's read end).
	started func()
	// release runs once the child is gone (removes a temp file and drops
	// its hold).
	release func()
}

// newStateHandoff prepares state for one start: nothing for an empty state,
// else an inherited pipe (/dev/fd/N, never on disk) or, with useFile, a
// 0600 temp file held from the stale-temp sweep until release. A hold that
// cannot be taken is logged (the file still works, unshielded).
func (s *Session) newStateHandoff(state []byte, useFile bool) (stateHandoff, error) {
	noop := func() {}
	if len(state) == 0 {
		return stateHandoff{attach: func(*exec.Cmd) error { return nil }, started: noop, release: noop}, nil
	}
	if !useFile {
		closeReadEnd := noop
		return stateHandoff{
			path: fsutil.PayloadPath(0),
			attach: func(cmd *exec.Cmd) error {
				if len(cmd.ExtraFiles) != 0 {
					return fmt.Errorf("storage state pipe: the command already has %d extra files", len(cmd.ExtraFiles))
				}
				_, cleanup, err := fsutil.AttachPayloads(cmd, string(state))
				if err != nil {
					return fmt.Errorf("storage state pipe: %w", err)
				}
				closeReadEnd = cleanup
				return nil
			},
			started: func() { closeReadEnd() },
			release: noop,
		}, nil
	}
	path, err := fsutil.WritePrivateTemp(fsutil.BrowserStateTempPrefix+"*.json", string(state))
	if err != nil {
		return stateHandoff{}, fmt.Errorf("storage state file: %w", err)
	}
	release, err := fsutil.HoldTempFile(path)
	if err != nil {
		s.logf("storage state file not shielded from the sweep: %v", err)
	}
	return stateHandoff{
		path:    path,
		attach:  func(*exec.Cmd) error { return nil },
		started: noop,
		release: release,
	}, nil
}
