package handlers

import (
	"context"
	"errors"

	"watchtower/internal/askanswer"
)

// The delivery types live with the one answer path (askanswer); the
// handlers keep their names.
const (
	DeliverSubmitted   = askanswer.DeliverSubmitted
	DeliverTyped       = askanswer.DeliverTyped
	DeliverHeld        = askanswer.DeliverHeld
	DeliverNoSession   = askanswer.DeliverNoSession
	DeliverNoPasteMode = askanswer.DeliverNoPasteMode
	DeliverUnknown     = askanswer.DeliverUnknown
)

type (
	// DeliverRequest is askanswer.DeliverRequest: every phone line sets
	// HoldIfPromptText, so the host never pastes beside the owner's draft,
	// a pending Return or a line left typed.
	DeliverRequest = askanswer.DeliverRequest
	CheckAnswer    = askanswer.CheckAnswer
	DeliverResult  = askanswer.DeliverResult
	LiveRun        = askanswer.LiveRun
)

// StartRequest starts an agent session on a workbench (Task 3/15). Brief ""
// is the work-on prompt; PlanFirst follows the brief (or that prompt) with
// TerminalLaunch.planFirstSuffix; OpenExisting answers (and resumes) the
// target's session when it has one, sending neither. Refusals:
// ErrStartNotOnBoard, ErrStartInProgress, ErrStartCleaningUp,
// ErrStartRelaunched, *AgentNotFoundError. Title "" is the target's text (else a provisional
// title); AutomationRunID (0 = none) is the automation run whose session()
// step starts it — stored on the row and carried by every launch.
// FolderID is the workbench folder the session starts for (0 = the home
// folder); ParentSessionID the session starting it as a sub-session (0 =
// none; multi-folder workbench, spec 2026-11-18 §6.4–6.5).
type StartRequest struct {
	Workbench           int64
	Target              *int64
	Agent, Place, Brief string
	// BriefByOthers: somebody else than the owner wrote Brief (an agent, an
	// automation, the Watchman chat). The row keeps the first prompt's hash then,
	// so nobody takes it for the owner's words.
	BriefByOthers           bool
	Title                   string
	AutomationRunID         int64
	PlanFirst, OpenExisting bool
	FolderID                int64
	ParentSessionID         int64
	// TargetInherited: Target is the parent session's, taken because the
	// sub-session was started without one (terminal_sessions.target_inherited).
	TargetInherited bool
	// Restart: the session replaces a stopped one and goes on with its task,
	// so it keeps Target as its own when the parent has none to pass on any
	// more. Only the restart paths set it.
	Restart bool
	// Dir, when set, is an existing directory the session starts in as it
	// is — no worktree is made (a stall restart keeps the stalled session's).
	Dir string
	// Images are the paths of the phone's images, named on the first
	// prompt's last line (not sent when OpenExisting resumes a session).
	Images []string
	// ForWatchman: the session is handed to Watchman right after the launch.
	// The start of an agent Watchman cannot take is refused, a
	// *workbenchfolders.Refusal with CodeAgentUnguarded, before any row.
	ForWatchman bool
	// Early asks for the answer before the start is over (nil = after it, as
	// every start is answered by default). SessionPort.Start alone reads it.
	Early *EarlyStart
}

// EarlyStart is what a caller that is answered early hears of the start's
// background part. A new session is answered with its row in Starting…: it is
// placed and launched after the answer. A reopened session is answered once
// the session host holds its launch, and only the launch watch is left. An
// answer that leaves nothing to do (a refusal, a session that runs already)
// calls neither. Both functions are set; they may be called from any goroutine.
type EarlyStart struct {
	// Started is called for a new session only, after its row is written and
	// before anything is placed. An error makes the call finish the start
	// itself, as one that is not early; Finished is not called then.
	Started func(sessionID int64) error
	// Finished is called once when the background part ended, with its error;
	// the reason is on the row by then, unless the error is ErrStartNotSettled.
	Finished func(sessionID int64, err error)
}

// ErrStartNotSettled is in EarlyStart.Finished's error when the start was
// interrupted or its reason could not be recorded; the row may carry neither a
// run result nor a reason — keep it recoverable.
var ErrStartNotSettled = errors.New("the start ended without a recorded outcome")

// StopWait is how long a session port's Close may wait for its background
// work: the bound of a hub's stop on its other waits (stopRunningWait).
const StopWait = stopRunningWait

// StartResult is the started row and its state.
type StartResult struct {
	SessionID int64
	State     string
}

// SessionPort is the hub's way into session-host (the real wiring is Task
// 15). The hub holds its own dedicated Client, so Deliver blocks for the pause
// plus up to 5 s of re-check; a text that is empty after the host's cleaning
// comes back as an error (not delivered).
type SessionPort interface {
	// Live and Deliver: askanswer.Sessions.
	askanswer.Sessions
	// Interrupt writes one Esc through InputTo.
	Interrupt(ctx context.Context, sessionID int64, run uint64) error
	// Start answers once the launch was checked, or earlier with r.Early.
	Start(ctx context.Context, r StartRequest) (StartResult, error)
	// Stop is a host Stop request: its Exit carries requested: true.
	Stop(ctx context.Context, sessionID int64) error
	// StopLaunch is Stop for the one launch the caller observed (LiveRun.Run):
	// a run that is gone or relaunched since is ErrRunChanged, nothing
	// stopped.
	StopLaunch(ctx context.Context, sessionID int64, launch uint64) error
}

// ErrRunChanged is StopLaunch's answer for a session whose live run is not
// the launch the caller observed (gone, or relaunched since): nothing is
// stopped.
var ErrRunChanged = errors.New("the session's run changed since it was observed")

// LaunchForgetter is a SessionPort that can drop an exited launch's record
// from the session host (sessionhost Forget). session_close uses it when a
// stop ran out of time before its own Forget: an exited record left on the
// host keeps the host from going idle. A launch still running, or gone, is
// left as it is.
type LaunchForgetter interface {
	ForgetLaunch(ctx context.Context, sessionID int64, launch uint64) error
}

// SessionFolderRemover is a SessionPort that removes a deleted session's
// own folder (sessionstart.RemoveSessionDirs: the agent's config, which may
// hold provider keys). session_close calls it after its delete committed; a
// session still running keeps its folder.
type SessionFolderRemover interface {
	RemoveSessionFolder(ctx context.Context, sessionID int64) error
}

// InterruptedStartFailer is a SessionPort that writes why a new session's early
// start ended when the process that was finishing it stopped
// (sessionstart.Port): the reason goes on the session's row, unless a live run
// or a state already speaks for it. nil = nothing is left to say; an error =
// not known or not written, ask again. Only for the first start of a session.
type InterruptedStartFailer interface {
	FailInterruptedStart(ctx context.Context, sessionID int64) error
}

// Hostless marks the SessionPort of a tower with no session host (the hub's
// noSessionHost): nothing is live there because nothing can run, so a stop
// is refused session_not_running rather than applied.
type Hostless interface{ Hostless() }
