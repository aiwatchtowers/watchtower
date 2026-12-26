package watchmangoal

import (
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// The refusals, worded as the owner reads them in the sheet and the toast.
var (
	// ErrStale: the goal was written since the caller read it.
	ErrStale = errors.New("Changed elsewhere — reload") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrEmpty: no goal, or no criterion.
	ErrEmpty = errors.New("Hand over needs a goal and a criterion") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrDuplicateCriterion is wrapped with the repeated line.
	ErrDuplicateCriterion = errors.New("Criterion repeats")
	// ErrSessionNotAgent: a plain shell, or a terminal on no workbench.
	ErrSessionNotAgent = errors.New("Not an agent session")    //nolint:staticcheck // ST1005: shown to the owner as is
	ErrSessionFinished = errors.New("The session is finished") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrTakenBack: the owner took the session back after the hand-over began.
	ErrTakenBack = errors.New("This session was taken back after this — hand it over again if you mean to") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrTooLateToUndo: the Take back is older than db.WatchmanTakebackKeep,
	// or its copy is gone.
	ErrTooLateToUndo = errors.New("Too late to undo")      //nolint:staticcheck // ST1005: shown to the owner as is
	ErrAlreadyArmed  = errors.New("Already with Watchman") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrNotArmed: a Take back of a session without an arming row of its own.
	// It is wrapped with the session's id.
	ErrNotArmed = errors.New("was not handed to Watchman")
	// ErrReviewsUnset and ErrReviewsChanged: a new hand-over on a project
	// whose review choices are missing, or are not the ones given.
	ErrReviewsUnset, ErrReviewsChanged = db.ErrReviewsUnset, db.ErrReviewsChanged
	// ErrAutoMergeUnset: a new hand-over on a project that has not chosen
	// who merges, without AutoMerge.
	ErrAutoMergeUnset = db.ErrAutoMergeUnset
	// ErrWatchmanWorking: a start on a target Watchman already has an
	// unfinished session of.
	ErrWatchmanWorking = errors.New("Watchman already works on this task") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrGoalReached: a start whose every criterion is already met.
	ErrGoalReached = errors.New("This goal is reached. Write a new one.") //nolint:staticcheck // ST1005: shown to the owner as is
)

// ErrNoArmingSync means the caller did not wire the arming effects; nothing
// was written.
var ErrNoArmingSync = errors.New("watchman: arming effects not wired")

// CoveredError is ErrNotArmed for a session an armed target still covers:
// Target is the oldest-armed one, which a session's Take back leaves alone.
type CoveredError struct{ Session, Target int64 }

func (e *CoveredError) Error() string {
	return fmt.Sprintf("session %d %s on its own: armed target %d covers it", e.Session, ErrNotArmed, e.Target)
}

func (e *CoveredError) Unwrap() error { return ErrNotArmed }
