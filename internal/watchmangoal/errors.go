package watchmangoal

import (
	"context"
	"errors"
	"fmt"

	"watchtower/internal/agentkind"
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
	// ErrUnguarded: a session of an agent whose tool calls nothing checks
	// against the hard limits yet (agentkind.Descriptor.Unguarded).
	ErrUnguarded = errors.New("Watchman cannot take this agent's sessions yet") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrSilentAgent: a session whose hooks a plugin of ours runs, and that
	// plugin did not report since the launch, or the session host is of a build
	// that does not watch the plugin (the mark, terminal_sessions.hook_plugin_at,
	// is missing either way). It comes as a SilentAgentError.
	ErrSilentAgent = errors.New("can't enforce Watchman's limits")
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

// SilentAgentError is ErrSilentAgent with the agent's name.
type SilentAgentError struct{ Agent agentkind.Kind }

func (e *SilentAgentError) Error() string {
	return e.Agent.DisplayName() + " " + ErrSilentAgent.Error() +
		" in this session: its Watchtower plugin did not report, or a terminal host from before an update runs it." +
		" Restart the session (after an update, Watchtower's terminal host first), then hand it over"
}

func (e *SilentAgentError) Unwrap() error { return ErrSilentAgent }

// Enforced refuses, with a SilentAgentError, a session Watchman's limits
// would not hold in: its plugin has not reported since the launch.
func Enforced(ctx context.Context, q db.Querier, sessionID int64) error {
	kind, silent, err := db.SilentHookPlugin(ctx, q, sessionID)
	if err != nil {
		return err
	}
	if silent {
		return &SilentAgentError{Agent: kind}
	}
	return nil
}

// TargetEnforced is Enforced for every session arming target would cover
// (db.WatchmanSessionsTargetWouldCover); the refusal names the first one it finds.
func TargetEnforced(ctx context.Context, q db.Querier, target int64) error {
	covered, err := db.WatchmanSessionsTargetWouldCover(ctx, q, target)
	if err != nil {
		return err //nolint:wrapcheck // wrapped in db
	}
	for _, s := range covered {
		if err := Enforced(ctx, q, s.SessionID); err != nil {
			return fmt.Errorf("session %d: %w", s.SessionID, err)
		}
	}
	return nil
}

// ErrNoArmingSync means the caller did not wire the arming effects; nothing
// was written.
var ErrNoArmingSync = errors.New("watchman: arming effects not wired")

// CoveredError is ErrNotArmed for a session something else still covers, which
// a session's Take back leaves alone: Target is the oldest-armed target, 0
// when By, the session it is covered through, does.
type CoveredError struct{ Session, Target, By int64 }

func (e *CoveredError) Error() string {
	if e.Target == 0 {
		return fmt.Sprintf("session %d %s on its own: session %d covers it", e.Session, ErrNotArmed, e.By)
	}
	return fmt.Sprintf("session %d %s on its own: armed target %d covers it", e.Session, ErrNotArmed, e.Target)
}

func (e *CoveredError) Unwrap() error { return ErrNotArmed }
