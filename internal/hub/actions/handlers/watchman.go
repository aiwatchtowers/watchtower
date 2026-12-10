package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// Handing a session to Watchman from the phone (Watchman mode spec §7). The
// writes are watchmangoal's, the same the CLI and the Mac use; what follows
// them outside the database (the sidecar, the git hooks, the daemon's
// wake-up) is watchmanact.SyncArming, after the commit.

// WatchmanDeps is what the watchman_* kinds run on besides the database.
type WatchmanDeps struct {
	// Workspace is the folder of the sidecar and the git hooks.
	Workspace string
	// Nudge asks the daemon for a cycle after an arming change; WakeLearner
	// starts the learning of a workbench Watchman was just turned on for
	// (both nil = the daemon's next cycle does it).
	Nudge, WakeLearner func()
}

// originPhone is who writes: armed_by 'phone', updated_by 'owner_phone'.
const originPhone = "owner_phone"

const (
	watchmanNotSupportedMsg  = "This tower can't hand sessions to Watchman from the phone"
	watchmanNotPermittedLead = "This phone is not allowed to hand sessions to Watchman"
	watchmanNoTypingLead     = "This phone is not allowed to change Watchman's goal"
	watchmanTimeoutMsg       = "Your tower is slow to answer — check there whether Watchman has this session"
	watchmanGoalTimeoutMsg   = "Your tower is slow to answer — check there whether the goal was saved"
	watchmanThroughTargetMsg = "This session was handed to Watchman with its target — take the target back on your tower"
	watchmanStillCoveredMsg  = "Watchman still decides here: this session's target was handed over too — take the target back on your tower"
	watchmanTargetGoneMsg    = "This target no longer exists on your tower"
	watchmanSidecarWarning   = "Your tower could not update Watchman's list of sessions yet — it tries again at its next sync"
	watchmanHooksWarning     = "Your tower could not set up Watchman's git guard for this folder yet — it tries again at its next sync"
	watchmanNoGuardWarning   = "Watchman's git guard can't be installed in this repository"
)

// watchmanGrants is the device grant of every watchman_* action: what gives
// the twin more needs one, taking back needs none.
var watchmanGrants = map[string]string{
	"watchman_hand_over":      "permissions",
	"watchman_undo_take_back": "permissions",
	"watchman_goal_set":       "typing",
	"watchman_take_back":      "",
	"watchman_goal_draft":     "",
}

// watchmanKinds: a hand-over, an undo and a goal are claimed before they run
// (actions.NonIdempotentKinds), so a hub that stopped half-way never applies
// one twice. A Take back is not: run again it ends in the same state, and an
// unknown outcome must not leave the twin working.
func (h *Handlers) watchmanKinds() map[string]actions.Handler {
	return map[string]actions.Handler{
		"watchman_hand_over":      h.watchmanAction(watchmanTimeoutMsg, h.watchmanHandOver),
		"watchman_take_back":      h.watchmanAction(watchmanTimeoutMsg, h.watchmanTakeBack),
		"watchman_undo_take_back": h.watchmanAction(watchmanTimeoutMsg, h.watchmanUndoTakeBack),
		"watchman_goal_set":       h.watchmanAction(watchmanGoalTimeoutMsg, h.watchmanGoalSet),
	}
}

// watchmanAction checks the kind's grant as it stands now, not when the
// phone sent the action, then runs work with a late outcome: the git hooks
// may take longer than the deadline.
func (h *Handlers) watchmanAction(timeoutMsg string, work func(context.Context, actions.Request) actions.Outcome) actions.Handler {
	return func(ctx context.Context, r actions.Request) actions.Outcome {
		if h.d.Watchman == nil {
			return failed(reasonNotSupported, watchmanNotSupportedMsg)
		}
		if o, ok := h.watchmanGrant(r); !ok {
			return o
		}
		return h.withLateOutcome(ctx, r, "watchman", timeoutMsg, func(ctx context.Context) actions.Outcome { return work(ctx, r) })
	}
}

func (h *Handlers) watchmanGrant(r actions.Request) (actions.Outcome, bool) {
	grant, known := watchmanGrants[r.Action.Kind]
	if known && grant == "" {
		return actions.Outcome{}, true
	}
	d, linked, err := h.d.Store.Device(r.Device.String())
	if err != nil {
		return writeFailed("watchman: reading the device", err, grantsUnreadableMessage), false
	}
	allowed, lead := d.PermissionsAllowed, watchmanNotPermittedLead
	if grant == "typing" {
		allowed, lead = d.TypingAllowed, watchmanNoTypingLead
	}
	if known && linked && allowed {
		return actions.Outcome{}, true
	}
	step := macTypingAllowStep
	if h.d.ServerHost {
		step = serverAllowSteps(r.Device, grant)
	}
	return failed(reasonNotPermitted, lead+step), false
}

func (h *Handlers) watchmanDeps() watchmangoal.Deps {
	w := h.d.Watchman
	return watchmangoal.Deps{
		DB:         h.d.DB,
		ArmedRoots: func(ctx context.Context) (map[string]bool, error) { return watchmanact.ArmedRoots(ctx, h.d.DB) },
		Sync: func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
			return watchmanact.SyncArming(ctx, w.Workspace, h.d.DB, before, w.Nudge)
		},
	}
}

// watchmanHandOver is `watchman_hand_over` (entity: the session; params
// {target_id, goal, criteria, revision, instruction?, auto_merge?}, the first
// and the revision as the slice gave them, 0 = none). Result {target_id,
// target_created, revision, warning?}.
func (h *Handlers) watchmanHandOver(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	targetID, okTarget := intParam(r, "target_id")
	goal, criteria, revision, okGoal := goalParams(r)
	instruction, okInstruction := optionalString(r, "instruction")
	autoMerge, okMerge := optionalString(r, "auto_merge")
	if !ok || !okTarget || !okGoal || !okInstruction || !okMerge {
		return failed(reasonInvalidParams, "watchman_hand_over needs a session id, target_id, goal, criteria and revision")
	}
	req := watchmangoal.HandOverRequest{SessionID: sessionID, TargetID: targetID, Goal: goal, Criteria: criteria,
		Instruction: instruction, AutoMerge: autoMerge, Origin: originPhone, Revision: revision}
	if err := req.Validate(); err != nil {
		return failed(reasonInvalidParams, sentence(err))
	}
	res, err := watchmangoal.HandOver(ctx, h.watchmanDeps(), req)
	if err != nil {
		return watchmanFailure("watchman_hand_over", err, sessionGoneMessage, "Your tower could not hand this session to Watchman — try again")
	}
	if res.TurnedOn.Watchman && h.d.Watchman.WakeLearner != nil {
		h.d.Watchman.WakeLearner()
	}
	return applied(withWarning(map[string]any{"target_id": res.TargetID, "target_created": res.TargetCreated, "revision": res.Goal.Revision},
		armedWarning(res.Sync)))
}

// watchmanTakeBack is `watchman_take_back` (entity: the session). It reads no
// revision: taking back is never refused as stale. A session that is not with
// Watchman any more is applied; one armed only through its target is refused,
// as the phone cannot take the target back. Result {warning?}.
func (h *Handlers) watchmanTakeBack(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "watchman_take_back needs a session id")
	}
	res, err := watchmangoal.TakeBack(ctx, h.watchmanDeps(), sessionID, originPhone)
	notArmed := errors.Is(err, watchmangoal.ErrNotArmed)
	if err != nil && !notArmed {
		return watchmanFailure("watchman_take_back", err, sessionGoneMessage, "Your tower could not take this session back — try again")
	}
	armings, err := db.WatchmanSessionArmings(ctx, h.d.DB)
	if err != nil {
		if notArmed {
			return writeFailed("watchman_take_back: reading the arming", err, sessionUnreadableMessage)
		}
		log.Printf("hub handlers: %s", failureClass("watchman_take_back: reading what still covers the session", err))
	}
	_, covered := armings[sessionID]
	switch {
	case notArmed && covered:
		return conflict("through_target", watchmanThroughTargetMsg)
	case covered:
		return applied(withWarning(nil, watchmanStillCoveredMsg))
	case res.Sync.SidecarError != "":
		return applied(withWarning(nil, watchmanSidecarWarning))
	}
	return applied(nil)
}

// watchmanUndoTakeBack is `watchman_undo_take_back` (entity: the session). A
// session with an arming row of its own again is applied. Result {warning?}.
func (h *Handlers) watchmanUndoTakeBack(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "watchman_undo_take_back needs a session id")
	}
	res, err := watchmangoal.UndoTakeBack(ctx, h.watchmanDeps(), sessionID)
	if errors.Is(err, watchmangoal.ErrTooLateToUndo) || errors.Is(err, watchmangoal.ErrAlreadyArmed) {
		armings, rerr := db.WatchmanSessionArmings(ctx, h.d.DB)
		if rerr != nil {
			return writeFailed("watchman_undo_take_back: reading the arming", rerr, sessionUnreadableMessage)
		}
		if a, armed := armings[sessionID]; armed && a.TargetID == 0 {
			return applied(nil)
		}
	}
	if err != nil {
		return watchmanFailure("watchman_undo_take_back", err, sessionGoneMessage, "Your tower could not undo the Take back — try again")
	}
	return applied(withWarning(nil, armedWarning(res)))
}

// watchmanGoalSet is `watchman_goal_set` (entity: the target; params {goal,
// criteria, revision}). Result {revision}.
func (h *Handlers) watchmanGoalSet(ctx context.Context, r actions.Request) actions.Outcome {
	targetID, ok := entityID(r)
	goal, criteria, revision, okGoal := goalParams(r)
	if !ok || !okGoal {
		return failed(reasonInvalidParams, "watchman_goal_set needs a target id, goal, criteria and revision")
	}
	if err := (watchmangoal.HandOverRequest{Goal: goal, Criteria: criteria, Origin: originPhone}).Validate(); err != nil {
		return failed(reasonInvalidParams, sentence(err))
	}
	const unsaved = "Your tower could not save the goal — try again"
	var workbench sql.NullInt64
	if err := h.d.DB.QueryRowContext(ctx, `SELECT project_id FROM targets WHERE id = ?`, targetID).Scan(&workbench); err != nil {
		return watchmanFailure("watchman_goal_set: reading the target", err, watchmanTargetGoneMsg, unsaved)
	}
	if !workbench.Valid {
		return failed(reasonNotOnBoard, "That target is not on a workbench's board")
	}
	g, err := watchmangoal.Set(ctx, h.d.DB, watchmangoal.SetRequest{TargetID: targetID, Goal: goal, Criteria: criteria, By: originPhone, Revision: revision})
	if err != nil {
		return watchmanFailure("watchman_goal_set", err, watchmanTargetGoneMsg, unsaved)
	}
	return applied(map[string]any{"revision": g.Revision})
}

// goalParams are the goal, the criteria and the revision the phone read (0 or
// null = it read no goal, which a stored one refuses as stale).
func goalParams(r actions.Request) (goal string, criteria []string, revision int, ok bool) {
	goal, okGoal := stringParam(r, "goal")
	rev, okRevision := intParam(r, "revision")
	if !okGoal || !okRevision {
		return "", nil, 0, false
	}
	if err := json.Unmarshal(r.Action.Params["criteria"], &criteria); err != nil {
		return "", nil, 0, false
	}
	return goal, criteria, int(rev), true
}

// optionalString is params[name]: nil when it is missing or null; ok is false
// when it is no string.
func optionalString(r actions.Request, name string) (v *string, ok bool) {
	if isNull(r, name) {
		return nil, true
	}
	s, ok := stringParam(r, name)
	return &s, ok
}

// watchmanFailure is the echo of a refused write: watchmangoal's refusals in
// their own words with result.code, a missing row as not_found with gone,
// anything else as write_failed with msg.
func watchmanFailure(step string, err error, gone, msg string) actions.Outcome {
	for _, c := range []struct {
		err  error
		code string
	}{
		{watchmangoal.ErrStale, "stale"},
		{watchmangoal.ErrSessionFinished, "finished"},
		{watchmangoal.ErrSessionNotAgent, "not_agent"},
		{watchmangoal.ErrTooLateToUndo, "too_late"},
		{watchmangoal.ErrAlreadyArmed, "already_armed"},
	} {
		if errors.Is(err, c.err) {
			return conflict(c.code, c.err.Error())
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return failed(reasonNotFound, gone)
	}
	return writeFailed(step, err, msg)
}

func conflict(code, message string) actions.Outcome {
	o := failed(reasonConflict, message)
	o.Result = map[string]any{"code": code}
	return o
}

// armedWarning is what the owner should know about a hand-over that stands;
// "" = nothing. Fixed sentences: the details are paths and error texts.
func armedWarning(s watchmangoal.SyncResult) string {
	var lines []string
	if s.SidecarError != "" {
		lines = append(lines, watchmanSidecarWarning)
	}
	if s.HooksFailed {
		lines = append(lines, watchmanHooksWarning)
	}
	if s.HooksWarning != "" {
		lines = append(lines, watchmanNoGuardWarning)
	}
	return strings.Join(lines, "\n")
}

func withWarning(result map[string]any, warning string) map[string]any {
	if warning == "" {
		return result
	}
	if result == nil {
		result = map[string]any{}
	}
	result["warning"] = warning
	return result
}

// sentence is err's text with a capital letter; only for the refusals of the
// phone's own parameters.
func sentence(err error) string {
	s := err.Error()
	first, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(first)) + s[n:]
}
