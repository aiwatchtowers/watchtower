package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/rivo/uniseg"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
	"watchtower/internal/sessionagent"
	"watchtower/internal/workbenchfolders"
)

// SessionStartStopHandlers' values and messages, verbatim.
const (
	// StartBriefLimit is the phone's task description cap for a start
	// without a target, in characters.
	StartBriefLimit         = 4000
	startTimeoutMessage     = "Your tower did not finish this in time — check the session there"
	uploadIDsInvalidMessage = "upload_ids must be a list of upload ids"
	// workbenchUnreadableMessage answers a workbench the tower could not read.
	workbenchUnreadableMessage = "Your tower could not read this workbench — try again"
	// sessionRestartedMessage answers a stop whose session relaunched
	// between the handler's read and its Stop: the new launch keeps running.
	sessionRestartedMessage = "This session restarted on your tower — stop it again if you mean to"
)

// StartRelaunchedMessage answers an open that lost its session to another
// open: whether that one brings the session up is not known here. The
// Desktop's WorkbenchesViewModel.openedElsewhere is the same sentence.
const StartRelaunchedMessage = "This session was opened somewhere else at the same moment. If it does not appear, open it again."

// Start refusals the session port answers with (WorkbenchesViewModel's
// TargetStartError): the target left its board, a start of it is already
// running, its session is being cleaned up, or another open took the session
// (sessionstart.ErrRelaunched). Each refuses before anything is launched.
var (
	ErrStartNotOnBoard = errors.New("handlers: the target is not on a workbench board")
	ErrStartInProgress = errors.New("handlers: a session for this target is being started")
	ErrStartCleaningUp = errors.New("handlers: this session is being cleaned up")
	ErrStartRelaunched = errors.New(StartRelaunchedMessage) //nolint:staticcheck // ST1005: an owner-facing sentence, shown as is
)

// AgentNotFoundError is the port's answer when the agent binary is missing:
// Codex's launch-args found no codex, or the launch exited 127 within the
// port's launch watch (the login shell found no claude). Agent is "claude"
// or "codex".
type AgentNotFoundError struct{ Agent string }

func (e *AgentNotFoundError) Error() string { return e.Agent + " was not found" }

// startStopKinds are SessionStartStopHandlers.kinds.
var startStopKinds = []string{"session_start", "session_stop"}

// sessionStartStop is `session_start` and `session_stop` (mobile POC spec
// §5.2, §6.5) over the session port.
//
// session_start (entity the target id; params {workbench_id, mode,
// plan_first, bring_forward, brief?, upload_ids?, early?}) needs the owner's start grant, typing
// and the phone's own toggle (#565), then re-checks the board scope (§5.2
// rule 3). The brief is the phone's own text only from a device allowed to
// type (PROJ-16), else the work-on prompt (an empty Brief); plan_first is
// the port's to add after either. open_existing answers the target's session
// when it has one. With no entity (#1189) it is New Session: mode new, the
// phone's brief required (1–StartBriefLimit characters after trimming).
// upload_ids? are the phone's images (phone image paste spec), honoured as
// the brief is: only from a device allowed to type; with at least one, New
// Session needs no brief.
// bring_forward true, once the start is applied, tells Deps.BringForward the
// workbench and the session (Desktop brings them forward; a headless host
// has no window and ignores it); false moves nothing on the Mac's screen.
// applied carries {session_id, stage: starting}. early true (#4097) asks for
// that answer as soon as the session's row exists, its launch finished in the
// background (earlyStart); anything else, an older phone build included,
// answers with the launch settled.
//
// session_stop (entity the session id), under the typing grant (as
// session_interrupt), is a host Stop request on a live board session; see
// stopSession (#2577).
func (h *Handlers) sessionStartStop(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withLateOutcome(ctx, r, "session_start_stop", startTimeoutMessage, func(ctx context.Context) actions.Outcome {
		if r.Action.Kind == "session_stop" {
			return h.stopSession(ctx, r)
		}
		return h.startSession(ctx, r)
	})
}

func (h *Handlers) startSession(ctx context.Context, r actions.Request) actions.Outcome {
	workbenchID, okWB := intParam(r, "workbench_id")
	mode, okMode := stringParam(r, "mode")
	planFirst, okPlan := boolParam(r, "plan_first")
	bringForward, okForward := boolParam(r, "bring_forward")
	if !okWB || !okMode || !okPlan || !okForward {
		return failed(reasonInvalidParams, "session_start needs a workbench_id, mode, plan_first and bring_forward")
	}
	var early *EarlyStart
	var ahead atomic.Bool
	if asked, _ := boolParam(r, "early"); asked {
		var forward *earlyForward
		if bringForward {
			forward = &earlyForward{workbench: workbenchID}
		}
		early = h.earlyStart(func(id int64) error { return h.earlyStarted(r, id) }, forward, &ahead)
	}
	out := h.startOne(ctx, r, workbenchID, mode, planFirst, early)
	if bringForward && !ahead.Load() && h.d.BringForward != nil && out.Status == wire.StatusApplied {
		if id, ok := out.Result["session_id"].(int64); ok {
			h.d.BringForward(workbenchID, id)
		}
	}
	return out
}

// earlyStart is an early start's callbacks. accept is asked at Started; once it
// answers nil, ahead is set: the answer comes before the launch, so forward
// (nil = not asked for) waits for Finished. Finished may come long after the
// hub that took the request stopped, so it goes through Running and never
// through h.
func (h *Handlers) earlyStart(accept func(sessionID int64) error, forward *earlyForward, ahead *atomic.Bool) *EarlyStart {
	running := h.d.Running
	return &EarlyStart{
		Started: func(sessionID int64) error {
			if err := accept(sessionID); err != nil {
				return err
			}
			ahead.Store(true)
			return nil
		},
		Finished: func(sessionID int64, err error) {
			if !ahead.Load() {
				// A reopened session: brought forward at the answer.
				running.earlyFinished(sessionID, nil, err)
				return
			}
			running.earlyFinished(sessionID, forward, err)
		},
	}
}

// earlyStarted is told that r's session exists and its start is about to be
// answered before the launch; an error makes the port finish it first.
func (h *Handlers) earlyStarted(_ actions.Request, _ int64) error { return nil }

// startOne is startSession past the common parameters: a target's start, or
// New Session without one.
func (h *Handlers) startOne(ctx context.Context, r actions.Request, workbenchID int64, mode string, planFirst bool,
	early *EarlyStart) actions.Outcome {
	if r.Action.EntityID == nil {
		return h.startUntargeted(ctx, r, workbenchID, mode, planFirst, early)
	}
	targetID, err := strconv.ParseInt(*r.Action.EntityID, 10, 64)
	if err != nil {
		return failed(reasonInvalidParams, "session_start's entity must be a target id")
	}
	if mode != "new" && mode != "open_existing" {
		return failed(reasonInvalidParams, "mode must be new or open_existing")
	}
	brief := ""
	if !isNull(r, "brief") {
		text, ok := stringParam(r, "brief")
		if !ok {
			return failed(reasonInvalidParams, "brief must be text")
		}
		brief = text
	}
	uploadIDs, ok := startUploadIDs(r)
	if !ok {
		return failed(reasonInvalidParams, uploadIDsInvalidMessage)
	}
	mayStart, typing, err := h.startGrant(r)
	if err != nil {
		return writeFailed("session_start: reading the device", err, grantsUnreadableMessage)
	}
	if !mayStart {
		return failed(reasonDeviceNotAllowed, h.startNotAllowed(startNotAllowedLead, r.Device))
	}
	if refusal := h.startScope(ctx, targetID, workbenchID); refusal != nil {
		return *refusal
	}
	// An edited brief is honoured only from a device allowed to type (spec
	// §6.5); a blank one is no brief: the work-on prompt goes.
	if !typing || strings.TrimSpace(brief) == "" {
		brief = ""
	}
	var images []string
	if typing {
		if images, err = ResolveUploads(h.d.Store, h.d.UploadsDir, r.Device, uploadIDs); err != nil {
			return uploadRefusal(err)
		}
	}
	target := targetID
	o, _ := h.launch(ctx, StartRequest{
		Workbench: workbenchID, Target: &target, Brief: brief, PlanFirst: planFirst, OpenExisting: mode == "open_existing",
		Images: images, Early: early,
	})
	return o
}

// startUntargeted is a start with no target (#1189): New Session with the
// phone's brief as the first message. It is the phone's own text, so it needs
// the typing grant too (the start grant already does); the mode can only be
// new.
func (h *Handlers) startUntargeted(ctx context.Context, r actions.Request, workbenchID int64, mode string, planFirst bool,
	early *EarlyStart) actions.Outcome {
	if mode != "new" {
		return failed(reasonInvalidParams, "a start without a target is always mode new")
	}
	uploadIDs, ok := startUploadIDs(r)
	if !ok {
		return failed(reasonInvalidParams, uploadIDsInvalidMessage)
	}
	raw, ok := stringParam(r, "brief")
	if !ok && (len(uploadIDs) == 0 || !isNull(r, "brief")) {
		return failed(reasonInvalidParams, "a start without a target needs a brief")
	}
	brief := strings.TrimSpace(raw)
	if brief == "" && len(uploadIDs) == 0 {
		return failed(reasonInvalidParams, "The task description is empty")
	}
	if uniseg.GraphemeClusterCount(brief) > StartBriefLimit {
		return failed(reasonInvalidParams, "The task description is longer than "+strconv.Itoa(StartBriefLimit)+" characters")
	}
	mayStart, typing, err := h.startGrant(r)
	if err != nil {
		return writeFailed("session_start: reading the device", err, grantsUnreadableMessage)
	}
	if !mayStart || !typing {
		return failed(reasonDeviceNotAllowed, h.startNotAllowed(startNotAllowedLead, r.Device))
	}
	exists, err := h.workbenchExists(ctx, workbenchID)
	if err != nil {
		return writeFailed("session_start: reading the workbench", err, workbenchUnreadableMessage)
	}
	if !exists {
		return failed(reasonNotFound, "This workbench no longer exists on your tower")
	}
	images, err := ResolveUploads(h.d.Store, h.d.UploadsDir, r.Device, uploadIDs)
	if err != nil {
		return uploadRefusal(err)
	}
	o, id := h.launch(ctx, StartRequest{Workbench: workbenchID, Brief: brief, PlanFirst: planFirst, Images: images, Early: early})
	// Only the Mac's title poll names a session, and only one its window
	// runs: a run the hub started stays "New session · HH:MM" until opened
	// there (#2720). The brief is the owner's first message, so it names the
	// session now, without its transcript; a target's start is named after
	// the target, and one with images only keeps the provisional title.
	if id > 0 && brief != "" && h.d.NameSession != nil {
		h.d.NameSession(id, brief)
	}
	return o
}

// startUploadIDs is the start's upload_ids (none when missing); false when
// they are not a list of strings.
func startUploadIDs(r actions.Request) ([]string, bool) {
	if isNull(r, "upload_ids") {
		return nil, true
	}
	var ids []string
	err := json.Unmarshal(r.Action.Params["upload_ids"], &ids)
	return ids, err == nil
}

// launch starts the session through the port and answers its echo, with
// the started session's id (0 when it did not start).
func (h *Handlers) launch(ctx context.Context, req StartRequest) (actions.Outcome, int64) {
	res, err := h.d.Sessions.Start(ctx, req)
	if err == nil {
		return applied(map[string]any{"session_id": res.SessionID, "stage": "starting"}), res.SessionID
	}
	return startFailed(err), 0
}

// startFailed is the phone's answer to a start the port refused.
func startFailed(err error) actions.Outcome {
	var missing *AgentNotFoundError
	var pending *agentkind.NotLaunchableError
	var refusal *workbenchfolders.Refusal
	switch {
	case errors.As(err, &refusal) && refusal.Code == workbenchfolders.CodeAgentUnguarded:
		return failed(reasonNotSupported, refusal.Detail)
	case errors.As(err, &refusal) && refusal.Code == workbenchfolders.CodeHostOutdated:
		return failed(reasonConflict, refusal.Detail)
	case errors.As(err, &pending):
		return failed(reasonNotSupported, pending.Error())
	case errors.Is(err, harness.ErrUnknown):
		// The tower's default agent is an id this version has no agent for.
		return failed(reasonNotSupported, err.Error())
	case errors.As(err, &missing):
		// A value that is no agent kind of this version is refused as such,
		// never read as another agent's.
		agent, ok := sessionagent.Of(missing.Agent)
		if !ok {
			err := agentkind.Unsupported(missing.Agent)
			if _, launchErr := agentkind.ParseLaunchable(missing.Agent); launchErr != nil {
				err = launchErr // names only the agents a start can run
			}
			return failed(reasonNotSupported, err.Error())
		}
		return failed(agent.NotFoundReason(), agent.NotFoundMessage())
	case errors.Is(err, ErrStartNotOnBoard):
		return failed(reasonNotOnBoard, "That target is not on a workbench board")
	case errors.Is(err, ErrStartInProgress):
		return failed(reasonConflict, "A session for this target is being started on your tower")
	case errors.Is(err, ErrStartCleaningUp):
		return failed(reasonConflict, "This session is being cleaned up on your tower")
	case errors.Is(err, ErrStartRelaunched):
		return failed(reasonConflict, StartRelaunchedMessage)
	}
	return writeFailed("session_start: starting the session", err, "Your tower could not start this session")
}

// startGrant reads the request's device's grants: mayStart is
// HubSyncState.mayStartSessions (the owner's start grant, typing and the
// phone's own toggle), typing its typing grant. A device not linked may do
// neither; err is grants that could not be read.
func (h *Handlers) startGrant(r actions.Request) (mayStart, typing bool, err error) {
	d, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil || !linked {
		return false, false, err
	}
	return d.StartSessionsGranted && d.TypingAllowed && d.StartSessionsAllowed, d.TypingAllowed, nil
}

// startScope is nil when the target is on workbenchID's board (§5.2 rule 3).
func (h *Handlers) startScope(ctx context.Context, targetID, workbenchID int64) *actions.Outcome {
	exists, err := h.workbenchExists(ctx, workbenchID)
	if err != nil {
		o := writeFailed("session_start: reading the workbench", err, workbenchUnreadableMessage)
		return &o
	}
	if !exists {
		o := failed(reasonNotFound, "This workbench no longer exists on your tower")
		return &o
	}
	var project sql.NullInt64
	err = h.d.DB.QueryRowContext(ctx, `SELECT project_id FROM targets WHERE id = ?`, targetID).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		o := failed(reasonNotFound, "This target no longer exists on your tower")
		return &o
	}
	if err != nil {
		o := writeFailed("session_start: reading the target", err, "Your tower could not read this target — try again")
		return &o
	}
	if !project.Valid || project.Int64 != workbenchID {
		o := failed(reasonNotOnBoard, "That target is not on this workbench's board")
		return &o
	}
	return nil
}

func (h *Handlers) workbenchExists(ctx context.Context, workbenchID int64) (bool, error) {
	var one int
	err := h.d.DB.QueryRowContext(ctx, `SELECT 1 FROM projects WHERE id = ?`, workbenchID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// stopSession is a host Stop request (SIGHUP to the process group, then
// SIGKILL after the grace; its Exit carries requested: true) on a live board
// session, under the typing grant (as session_interrupt: whoever may type
// Esc into a session may stop it). A board session only: the phone sees the
// agent sessions of a workbench and nothing else. The Stop is bound to the
// launch the handler read (StopLaunch), so a session that relaunched since is
// never stopped in its place. A session that has already ended answers
// applied with no Stop sent (the outcome the phone asked for holds: a stop
// racing the session's own exit, or a retry of one that worked); only a
// tower with no session host, where nothing can run, answers
// session_not_running (#2577).
func (h *Handlers) stopSession(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "session_stop needs a session id")
	}
	device, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("session_stop: reading the device", err, grantsUnreadableMessage)
	}
	if !linked || !device.TypingAllowed {
		return failed(reasonDeviceNotAllowed, h.withServerAllowStep(stopNotAllowedLead, r.Device, "typing"))
	}
	_, onBoard, err := h.boardSession(ctx, sessionID)
	if err != nil {
		return writeFailed("session_stop: reading the session", err, sessionUnreadableMessage)
	}
	if !onBoard {
		return failed(reasonNotFound, sessionGoneMessage)
	}
	if _, hostless := h.d.Sessions.(Hostless); hostless {
		return failed(reasonSessionNotRunning, notRunningMessage)
	}
	live, running, err := h.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		return writeFailed("session_stop: reaching the session host", err, sessionHostUnreachableMessage)
	}
	if !running || live.Exited {
		return applied(nil)
	}
	err = h.d.Sessions.StopLaunch(ctx, sessionID, live.Run)
	if errors.Is(err, ErrRunChanged) {
		return h.stopAfterRunChanged(ctx, sessionID)
	}
	if err != nil {
		return writeFailed("session_stop: stopping the session", err, "Your tower could not stop this session — check it there")
	}
	return applied(nil)
}

// stopAfterRunChanged answers a stop whose launch ended or was replaced
// before the Stop reached it: ended with nothing running now is applied; a
// new launch is the owner's to stop again, never stopped in the old one's
// place.
func (h *Handlers) stopAfterRunChanged(ctx context.Context, sessionID int64) actions.Outcome {
	live, running, err := h.d.Sessions.Live(ctx, sessionID)
	if err != nil {
		return writeFailed("session_stop: reaching the session host", err, sessionHostUnreachableMessage)
	}
	if !running || live.Exited {
		return applied(nil)
	}
	return failed(reasonConflict, sessionRestartedMessage)
}

// boolParam is params[name] when it is a JSON boolean.
func boolParam(r actions.Request, name string) (bool, bool) {
	raw, ok := r.Action.Params[name]
	if !ok || string(raw) == "null" {
		return false, false
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, false
	}
	return v, true
}
