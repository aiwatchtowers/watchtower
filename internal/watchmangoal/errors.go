package watchmangoal

import "errors"

// The refusals, worded as the owner reads them in the sheet and the toast.
var (
	// ErrStale: the goal was written since the caller read it.
	ErrStale = errors.New("Changed elsewhere — reload")
	// ErrEmpty: no goal, or no criterion.
	ErrEmpty = errors.New("Hand over needs a goal and a criterion")
	// ErrDuplicateCriterion is wrapped with the repeated line.
	ErrDuplicateCriterion = errors.New("Criterion repeats")
	// ErrSessionNotAgent: a plain shell, or a terminal on no workbench.
	ErrSessionNotAgent = errors.New("Not an agent session")
	ErrSessionFinished = errors.New("The session is finished")
	// ErrTooLateToUndo: the Take back is older than db.WatchmanTakebackKeep,
	// or its copy is gone.
	ErrTooLateToUndo = errors.New("Too late to undo")
	ErrAlreadyArmed  = errors.New("Already with Watchman")
)

// ErrNoArmingSync: the caller did not wire the arming effects; nothing was
// written.
var ErrNoArmingSync = errors.New("watchman: arming effects not wired")
