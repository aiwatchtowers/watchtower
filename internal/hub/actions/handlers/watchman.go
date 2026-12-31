package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"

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
	// Draft asks the model for a goal and criteria for targetID, or for the
	// session itself when it is 0; it writes nothing (nil = not supported).
	Draft func(ctx context.Context, targetID, sessionID int64) (goal string, criteria []string, err error)
	// DraftFrom asks the model for a goal and criteria from src: the draft
	// before a session exists; it writes nothing (nil = not supported).
	DraftFrom watchmangoal.DraftFunc
	// prepared (tests) runs when a change that needs a grant is prepared,
	// right before its grant is read again and it is written.
	prepared func()
	// pluginWait (tests) is watchmanStartPluginWait; 0 = that.
	pluginWait time.Duration
}

// takeBacks counts the Take backs accepted per session in this process. A
// hand-over or an undo remembers the count it was accepted at and compares it
// inside its write transaction (watchmanDeps).
type takeBacks struct {
	mu sync.Mutex
	n  map[int64]uint64
}

func (t *takeBacks) add(sessionID int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n == nil {
		t.n = map[int64]uint64{}
	}
	t.n[sessionID]++
}

func (t *takeBacks) of(sessionID int64) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n[sessionID]
}

// watchmanRefusal carries an outcome out of watchmangoal's write.
type watchmanRefusal struct{ o actions.Outcome }

func (r *watchmanRefusal) Error() string { return r.o.Message }

// originPhone is who writes: armed_by 'phone', updated_by 'owner_phone'.
const originPhone = "owner_phone"

const (
	watchmanNotSupportedMsg       = "This tower can't hand sessions to Watchman from the phone"
	watchmanNotPermittedLead      = "This phone is not allowed to hand sessions to Watchman"
	watchmanNoTypingLead          = "This phone is not allowed to change Watchman's goal"
	watchmanTimeoutMsg            = "Your tower is slow to answer — check there whether Watchman has this session"
	watchmanGoalTimeoutMsg        = "Your tower is slow to answer — check there whether the goal was saved"
	watchmanFeedbackTimeoutMsg    = "Your tower is slow to answer — check the decision there"
	watchmanDecisionGoneMsg       = "This decision is no longer on your tower"
	watchmanNotJudgeableMsg       = "Only Watchman's own decisions take an OK or a correction"
	watchmanJudgedMsg             = "You already judged this decision"
	watchmanCorrectionTooLongMsg  = "Your correction is too long — keep it under 4000 characters"
	watchmanFeedbackFailedMsg     = "Your tower could not save your judgement — try again"
	watchmanInstructionTimeoutMsg = "Your tower is slow to answer — check there whether the instruction was saved"
	watchmanThroughTargetMsg      = "This session was handed to Watchman with its target — take the target back on your tower"
	watchmanStillCoveredMsg       = "Watchman still decides here: this session's target was handed over too — take the target back on your tower"
	// The session forms: %d is the session it is covered through.
	watchmanThroughSessionMsg      = "This session was handed to Watchman with session %d — take that session back"
	watchmanStillCoveredSessionMsg = "Watchman still decides here: session %d was handed over too — take that session back"
	watchmanArmedAgainMsg          = "This session was handed to Watchman again right after — take it back again if you mean to"
	watchmanDraftFailedMsg         = "Couldn't draft — write them yourself"
	watchmanDraftTimeoutMsg        = "Your tower is slow to draft — write them yourself or try again"
	watchmanTargetGoneMsg          = "This target no longer exists on your tower"
	watchmanSidecarWarning         = "Your tower could not update Watchman's list of sessions yet — it tries again at its next sync"
	watchmanHooksWarning           = "Your tower could not set up Watchman's git guard for this folder yet — it tries again at its next sync"
	watchmanNoGuardWarning         = "Watchman's git guard can't be installed in this repository"
)

// watchmanKindGrants is the device grant of every watchman_* action: what gives
// the twin more needs one, taking back needs none.
var watchmanKindGrants = map[string]string{
	"watchman_hand_over":        "permissions",
	"watchman_undo_take_back":   "permissions",
	"watchman_goal_set":         "typing",
	"watchman_goal_edit":        "permissions",
	"watchman_instruction_edit": "permissions",
	"watchman_take_back":        "",
	"watchman_goal_draft":       "",
	// The owner's OK or correction teaches the twin (WATCHMAN-03), as much
	// as a hand-over trusts it.
	"watchman_feedback": "permissions",
	// Both need the start grants too (mayStartWithWatchman).
	"watchman_start":       "permissions",
	"watchman_start_draft": "permissions",
}

// watchmanKinds: a start, a hand-over, an undo and a goal (set or edited) are claimed before they run
// (actions.NonIdempotentKinds), so a hub that stopped half-way never applies
// one twice. A Take back is not: run again it ends in the same state, and an
// unknown outcome must not leave the twin working. Nor are the drafts, which
// write nothing, and a chat's start, which finds the chat it made.
func (h *Handlers) watchmanKinds() map[string]actions.Handler {
	return map[string]actions.Handler{
		"watchman_hand_over":        h.watchmanAction(watchmanTimeoutMsg, h.watchmanHandOver),
		"watchman_take_back":        h.watchmanAction(watchmanTimeoutMsg, h.watchmanTakeBack),
		"watchman_undo_take_back":   h.watchmanAction(watchmanTimeoutMsg, h.watchmanUndoTakeBack),
		"watchman_goal_set":         h.watchmanAction(watchmanGoalTimeoutMsg, h.watchmanGoalSet),
		"watchman_goal_edit":        h.watchmanAction(watchmanGoalTimeoutMsg, h.watchmanGoalEdit),
		"watchman_instruction_edit": h.watchmanAction(watchmanInstructionTimeoutMsg, h.watchmanInstructionEdit),
		"watchman_goal_draft":       h.watchmanAction(watchmanDraftTimeoutMsg, h.watchmanGoalDraft),
		"watchman_feedback":         h.watchmanAction(watchmanFeedbackTimeoutMsg, h.watchmanFeedback),
		"watchman_chat_start":       h.watchmanChatStart,
		"watchman_start":            h.watchmanStart,
		"watchman_start_draft":      h.watchmanStartDraft,
	}
}

// watchmanAction checks the kind's grant as it stands now, not when the
// phone sent the action, then runs work with a late outcome: the preparation
// and the git hooks may take longer than the deadline. What orders it against
// a Take back is read here, before work starts, so in the order the hub
// accepts the actions.
func (h *Handlers) watchmanAction(timeoutMsg string, work func(context.Context, actions.Request, watchmangoal.Deps) actions.Outcome) actions.Handler {
	return func(ctx context.Context, r actions.Request) actions.Outcome {
		if h.d.Watchman == nil {
			return failed(reasonNotSupported, watchmanNotSupportedMsg)
		}
		if o, ok := h.watchmanGrant(r); !ok {
			return o
		}
		deps := h.watchmanDeps(r)
		if sessionID, ok := entityID(r); ok && r.Action.Kind == "watchman_take_back" {
			h.d.Running.takeBacks.add(sessionID)
		}
		return h.withLateOutcome(ctx, r, "watchman", timeoutMsg, func(ctx context.Context) actions.Outcome { return work(ctx, r, deps) })
	}
}

// watchmanGrant is whether r's phone is still linked, under the link r came
// in on, and holds its kind's grant.
func (h *Handlers) watchmanGrant(r actions.Request) (actions.Outcome, bool) {
	grant, known := watchmanKindGrants[r.Action.Kind]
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
	sameLink := r.LinkedAt.IsZero() || r.LinkedAt.UnixMilli() == d.LinkedAt.UnixMilli()
	if known && linked && sameLink && allowed {
		return actions.Outcome{}, true
	}
	step := macTypingAllowStep
	if h.d.ServerHost {
		step = serverAllowSteps(r.Device, grant)
	}
	return failed(reasonNotPermitted, lead+step), false
}

// watchmanDeps is what r's write runs on. For the kinds that need a grant the
// grant is read again right before the write (not inside it: the sidecar is
// another database, and the write lock must not wait for it), and a session
// taken back since r was accepted is refused inside it. A Take back counts
// itself before it asks for the write lock, so either the check sees it, or
// the check came first and the Take back's transaction waits for this commit
// and removes the row.
func (h *Handlers) watchmanDeps(r actions.Request) watchmangoal.Deps {
	w := h.d.Watchman
	deps := watchmangoal.Deps{
		DB:         h.d.DB,
		ArmedRoots: func(ctx context.Context) (map[string]bool, error) { return watchmanact.ArmedRoots(ctx, h.d.DB) },
		PlanHolds:  func(ctx context.Context, root int64) (int, error) { return watchmanact.SetPlanHolds(ctx, h.d.DB, root) },
		Sync: func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
			return watchmanact.SyncArming(ctx, w.Workspace, h.d.DB, before, w.Nudge)
		},
	}
	if watchmanKindGrants[r.Action.Kind] == "" {
		return deps
	}
	deps.BeforeWrite = func() error {
		if w.prepared != nil {
			w.prepared()
		}
		if o, ok := h.watchmanGrant(r); !ok {
			return &watchmanRefusal{o}
		}
		return nil
	}
	switch r.Action.Kind {
	case "watchman_goal_set", "watchman_feedback", "watchman_start", "watchman_start_draft":
		// Their entity is no session.
	default:
		if sessionID, ok := entityID(r); ok {
			return h.refuseTakenBack(deps, sessionID)
		}
	}
	return deps
}

// refuseTakenBack makes the write refuse a session taken back from now on.
func (h *Handlers) refuseTakenBack(deps watchmangoal.Deps, sessionID int64) watchmangoal.Deps {
	accepted := h.d.Running.takeBacks.of(sessionID)
	deps.InWrite = func() error {
		if h.d.Running.takeBacks.of(sessionID) != accepted {
			return watchmangoal.ErrTakenBack
		}
		return nil
	}
	return deps
}

// watchmanHandOver is `watchman_hand_over` (entity: the session; params
// {target_id, goal, criteria, revision, instruction?, auto_merge?, reviews?,
// only_armed?, drafted_from?, drafted_criteria?}, the first and the revision as the slice gave them, 0 = none;
// reviews is who approves by document type, for the choices the project lacks).
// only_armed is an edit of a session Watchman has: one taken back since is
// refused, never armed again. Result {target_id, target_created, revision,
// warning?}.
func (h *Handlers) watchmanHandOver(ctx context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
	sessionID, ok := entityID(r)
	targetID, okTarget := intParam(r, "target_id")
	goal, criteria, revision, okGoal := goalParams(r)
	instruction, okInstruction := optionalString(r, "instruction")
	autoMerge, okMerge := optionalString(r, "auto_merge")
	reviews, okReviews := optionalStrings(r, "reviews")
	onlyArmed, okArmed := boolParam(r, "only_armed")
	okArmed = okArmed || isNull(r, "only_armed")
	draftedFrom, okDrafted := draftedFromParam(r)
	draftedCriteria, okDraftedCriteria := draftedCriteriaParam(r)
	if !ok || !okTarget || !okGoal || !okInstruction || !okMerge || !okReviews || !okArmed || !okDrafted || !okDraftedCriteria {
		return failed(reasonInvalidParams, "watchman_hand_over needs a session id, target_id, goal, criteria and revision")
	}
	req := watchmangoal.HandOverRequest{SessionID: sessionID, TargetID: targetID, Goal: goal, Criteria: criteria,
		Instruction: instruction, AutoMerge: autoMerge, Reviews: reviews, Origin: originPhone, Revision: revision, OnlyArmed: onlyArmed,
		DraftedFrom: draftedFrom, DraftedCriteria: draftedCriteria}
	if err := req.Validate(); err != nil {
		return failed(reasonInvalidParams, sentence(err))
	}
	return h.handOverSession(ctx, r, deps, req)
}

// handOverSession writes a checked hand-over and answers it; r is the action
// it is part of. deps carries the Take back count, which the caller reads: a
// hand-over's as it is accepted, a start's as its session is launched.
func (h *Handlers) handOverSession(ctx context.Context, r actions.Request, deps watchmangoal.Deps, req watchmangoal.HandOverRequest) actions.Outcome {
	res, err := watchmangoal.HandOver(ctx, deps, req)
	if err != nil {
		return watchmanFailure(r.Action.Kind, err, sessionGoneMessage, "Your tower could not hand this session to Watchman — try again")
	}
	if res.TurnedOn.Watchman && h.d.Watchman.WakeLearner != nil {
		h.d.Watchman.WakeLearner()
	}
	return applied(withWarning(map[string]any{"target_id": res.TargetID, "target_created": res.TargetCreated, "revision": res.Goal.Revision},
		armedWarning(res.Sync, req.SessionID)))
}

// draftedFromParam reads the optional drafted_from: absent or null = 0, a
// malformed one is not ok.
func draftedFromParam(r actions.Request) (int64, bool) {
	draftedFrom, ok := intParam(r, "drafted_from")
	_, sent := r.Action.Params["drafted_from"]
	return draftedFrom, ok || !sent || isNull(r, "drafted_from")
}

// draftedCriteriaParam reads the optional drafted_criteria (the criteria the
// draft wrote): absent or null = nil, which marks every new criterion as an
// older phone did; a malformed one is not ok.
func draftedCriteriaParam(r actions.Request) ([]string, bool) {
	raw, sent := r.Action.Params["drafted_criteria"]
	if !sent || isNull(r, "drafted_criteria") {
		return nil, true
	}
	var v []string
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	return v, true
}

// watchmanGoalEdit is `watchman_goal_edit` (entity: the session; params
// {target_id, goal, criteria, revision, auto_merge?, drafted_from?, drafted_criteria?}): the goal of a session
// Watchman has. It is a kind of its own, not a flag on a hand-over, so a hub
// that does not know it refuses it instead of arming the session again. A
// session without an arming row of its own by the write is taken_back.
// Result as a hand-over's.
func (h *Handlers) watchmanGoalEdit(ctx context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
	sessionID, ok := entityID(r)
	targetID, okTarget := intParam(r, "target_id")
	goal, criteria, revision, okGoal := goalParams(r)
	autoMerge, okMerge := optionalString(r, "auto_merge")
	draftedFrom, okDrafted := draftedFromParam(r)
	draftedCriteria, okDraftedCriteria := draftedCriteriaParam(r)
	_, instruction := r.Action.Params["instruction"]
	if !ok || !okTarget || !okGoal || !okMerge || !okDrafted || !okDraftedCriteria || instruction {
		return failed(reasonInvalidParams, "watchman_goal_edit needs a session id, target_id, goal, criteria and revision, and no instruction")
	}
	req := watchmangoal.HandOverRequest{SessionID: sessionID, TargetID: targetID, Goal: goal, Criteria: criteria,
		AutoMerge: autoMerge, Origin: originPhone, Revision: revision, OnlyArmed: true, DraftedFrom: draftedFrom,
		DraftedCriteria: draftedCriteria}
	if err := req.Validate(); err != nil {
		return failed(reasonInvalidParams, sentence(err))
	}
	res, err := watchmangoal.HandOver(ctx, deps, req)
	if err != nil {
		return watchmanFailure("watchman_goal_edit", err, sessionGoneMessage, "Your tower could not save the goal — try again")
	}
	return applied(withWarning(map[string]any{"target_id": res.TargetID, "target_created": res.TargetCreated, "revision": res.Goal.Revision},
		armedWarning(res.Sync, sessionID)))
}

// watchmanInstructionEdit is `watchman_instruction_edit` (entity: the
// session; params {instruction}, "" = none, null is invalid_params). It writes the session's
// instruction and nothing else: the goal's revision, reached_at and judge
// stay. A session without an arming row of its own by the write is
// taken_back. Result {}.
func (h *Handlers) watchmanInstructionEdit(_ context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
	sessionID, ok := entityID(r)
	// stringParam reads a JSON null as "": here clearing is only "", so a
	// null (a client bug) never clears the instruction.
	text, okText := stringParam(r, "instruction")
	if !ok || !okText || isNull(r, "instruction") {
		return failed(reasonInvalidParams, "watchman_instruction_edit needs a session id and an instruction")
	}
	if err := watchmangoal.ValidInstruction(text); err != nil {
		return failed(reasonInvalidParams, sentence(err))
	}
	if err := watchmangoal.SetSessionInstruction(deps, sessionID, text); err != nil {
		return watchmanFailure("watchman_instruction_edit", err, sessionGoneMessage, "Your tower could not save the instruction — try again")
	}
	return applied(nil)
}

// watchmanTakeBack is `watchman_take_back` (entity: the session). It reads no
// revision: taking back is never refused as stale. A session that is not with
// Watchman any more is applied; one armed only through its target or its
// parent session is refused, as this Take back would not release it. The
// warning names the sessions released with it. Result {taken_at?, warning?}:
// taken_at names this Take back in its undo, and is missing when there was
// nothing to take back.
func (h *Handlers) watchmanTakeBack(ctx context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "watchman_take_back needs a session id")
	}
	res, err := watchmangoal.TakeBack(ctx, deps, sessionID, originPhone)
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
	a, covered := armings[sessionID]
	throughSession := a.SessionID != 0
	var result map[string]any
	if !notArmed {
		result = map[string]any{"taken_at": res.TakenAt.UTC().Format(time.RFC3339Nano)}
	}
	var warning string
	switch {
	case covered && a.OwnRow(): // handed over again since the write
		warning = watchmanArmedAgainMsg
	case covered && notArmed && throughSession:
		return conflict("through_target", fmt.Sprintf(watchmanThroughSessionMsg, a.SessionID))
	case covered && notArmed:
		return conflict("through_target", watchmanThroughTargetMsg)
	case covered && throughSession:
		warning = fmt.Sprintf(watchmanStillCoveredSessionMsg, a.SessionID)
	case covered:
		warning = watchmanStillCoveredMsg
	case res.Sync.SidecarError != "":
		warning = watchmanSidecarWarning
	}
	return applied(withWarning(result, joinLines(warning, watchmangoal.ReleasedLine(res.Released))))
}

// joinLines is the non-empty lines, one under the other.
func joinLines(lines ...string) string {
	return strings.Join(slices.DeleteFunc(lines, func(s string) bool { return s == "" }), "\n")
}

// watchmanUndoTakeBack is `watchman_undo_take_back` (entity: the session;
// params {taken_at}, the Take back's own: a newer one is stale). A session
// with an arming row of its own again is applied. Result {warning?}.
func (h *Handlers) watchmanUndoTakeBack(ctx context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
	sessionID, ok := entityID(r)
	raw, _ := stringParam(r, "taken_at")
	takenAt, err := time.Parse(time.RFC3339Nano, raw)
	if !ok || err != nil || takenAt.IsZero() {
		return failed(reasonInvalidParams, "watchman_undo_take_back needs a session id and taken_at")
	}
	res, err := watchmangoal.UndoTakeBack(ctx, deps, sessionID, takenAt)
	if errors.Is(err, watchmangoal.ErrTooLateToUndo) || errors.Is(err, watchmangoal.ErrAlreadyArmed) {
		armings, rerr := db.WatchmanSessionArmings(ctx, h.d.DB)
		if rerr != nil {
			return writeFailed("watchman_undo_take_back: reading the arming", rerr, sessionUnreadableMessage)
		}
		if a, armed := armings[sessionID]; armed && a.OwnRow() {
			return applied(nil)
		}
	}
	if err != nil {
		return watchmanFailure("watchman_undo_take_back", err, sessionGoneMessage, "Your tower could not undo the Take back — try again")
	}
	return applied(withWarning(nil, joinLines(armedWarning(res.SyncResult, sessionID), watchmangoal.RestoredLine(res.Restored))))
}

// watchmanGoalSet is `watchman_goal_set` (entity: the target; params {goal,
// criteria, revision}). Result {revision}.
func (h *Handlers) watchmanGoalSet(ctx context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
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
	if err := deps.BeforeWrite(); err != nil {
		return watchmanFailure("watchman_goal_set", err, watchmanTargetGoneMsg, unsaved)
	}
	g, err := watchmangoal.Set(ctx, h.d.DB, watchmangoal.SetRequest{TargetID: targetID, Goal: goal, Criteria: criteria, By: originPhone, Revision: revision})
	if err != nil {
		return watchmanFailure("watchman_goal_set", err, watchmanTargetGoneMsg, unsaved)
	}
	return applied(map[string]any{"revision": g.Revision})
}

// watchmanGoalDraft is `watchman_goal_draft` (entity: the session): a goal and
// criteria for the hand-over sheet. It writes nothing. Result {target_id, goal,
// criteria}: target_id is what it was drafted for (0 = the session alone); a
// session that moved to another target since is refused by the hand-over.
func (h *Handlers) watchmanGoalDraft(ctx context.Context, r actions.Request, _ watchmangoal.Deps) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "watchman_goal_draft needs a session id")
	}
	if h.d.Watchman.Draft == nil {
		return failed(reasonNotSupported, watchmanNotSupportedMsg)
	}
	targetID, err := watchmangoal.SessionTarget(ctx, h.d.DB, sessionID)
	if err != nil {
		return watchmanFailure("watchman_goal_draft: reading the session", err, sessionGoneMessage, sessionUnreadableMessage)
	}
	goal, criteria, err := h.d.Watchman.Draft(ctx, targetID, sessionID)
	if err != nil {
		return watchmanFailure("watchman_goal_draft", err, sessionGoneMessage, watchmanDraftFailedMsg)
	}
	return applied(map[string]any{"target_id": targetID, "goal": goal, "criteria": criteria})
}

// watchmanFeedback is `watchman_feedback` (entity: the Watchman item a
// decision line tells of; params {verdict: "ok" | "corrected", text?}): the
// owner's OK or correction, written by db.WatchmanItemFeedback on the
// Desktop journal's predicate, so the first judgement wins wherever it was
// made. The same verdict again is applied (a retry of a lost echo); another
// one is conflict "judged" with the stored {feedback, feedback_text}; an item
// that is no twin decision is conflict "not_judgeable"; a deleted one is
// not_found. Result {feedback, feedback_text}.
func (h *Handlers) watchmanFeedback(ctx context.Context, r actions.Request, deps watchmangoal.Deps) actions.Outcome {
	itemID, ok := entityID(r)
	verdict, okVerdict := stringParam(r, "verdict")
	text, okText := stringParam(r, "text")
	_, sentText := r.Action.Params["text"]
	okText = okText || !sentText
	if !ok || !okVerdict || !okText || verdict != "ok" && verdict != "corrected" {
		return failed(reasonInvalidParams, `watchman_feedback needs an item id and a verdict, "ok" or "corrected"`)
	}
	if verdict == "corrected" && strings.TrimSpace(text) == "" {
		return failed(reasonInvalidParams, "Write what Watchman should have done")
	}
	if verdict == "corrected" && (len(text) > watchmanCorrectionBytes || uniseg.GraphemeClusterCount(strings.TrimSpace(text)) > MaxInputLength) {
		return failed(reasonInvalidParams, watchmanCorrectionTooLongMsg)
	}
	if verdict == "ok" {
		text = ""
	}
	if err := deps.BeforeWrite(); err != nil {
		return watchmanFailure("watchman_feedback", err, watchmanDecisionGoneMsg, watchmanFeedbackFailedMsg)
	}
	res, err := h.d.DB.WatchmanItemFeedback(ctx, itemID, verdict, text, r.Device.String(), time.Now())
	if err != nil {
		return writeFailed("watchman_feedback", err, watchmanFeedbackFailedMsg)
	}
	stored := map[string]any{"feedback": res.Feedback, "feedback_text": clipEchoText(res.Text)}
	switch {
	case res.Gone:
		return failed(reasonNotFound, watchmanDecisionGoneMsg)
	case res.Wrote || res.Feedback == verdict && res.Text == strings.TrimSpace(text):
		return applied(stored)
	case res.Feedback != "":
		o := conflict("judged", watchmanJudgedMsg)
		maps.Copy(o.Result, stored)
		return o
	default:
		return conflict("not_judgeable", watchmanNotJudgeableMsg)
	}
}

// A correction is a session line's length (MaxInputLength characters) and
// at most watchmanCorrectionBytes; the text a result echoes back is clipped to
// watchmanEchoTextBytes on its own, a Mac correction having no cap.
const (
	watchmanCorrectionBytes = 4 * MaxInputLength
	watchmanEchoTextBytes   = 4 * MaxInputLength
)

// clipEchoText is s within MaxInputLength characters and
// watchmanEchoTextBytes, cut on a character, with an ellipsis when cut.
func clipEchoText(s string) string {
	if len(s) <= watchmanEchoTextBytes && uniseg.GraphemeClusterCount(s) <= MaxInputLength {
		return s
	}
	var b strings.Builder
	g := uniseg.NewGraphemes(s)
	for n := 0; n < MaxInputLength-1 && g.Next(); n++ {
		if b.Len()+len(g.Str())+len("…") > watchmanEchoTextBytes {
			break
		}
		b.WriteString(g.Str())
	}
	return b.String() + "…"
}

// watchmanChatStart is `watchman_chat_start` (entity: the session; params
// {target_id} as the slice gave it): the target's Watchman chat, made when
// there is none. Result {conversation_id}: its turns, Stop and feed are
// tune_turn, tune_cancel and tune_feed_request, behind the same chat grant.
func (h *Handlers) watchmanChatStart(ctx context.Context, r actions.Request) actions.Outcome {
	return h.tuneAction(ctx, "watchman_chat_start", r, func(ctx context.Context, _ *ChatDeps) actions.Outcome {
		sessionID, ok := entityID(r)
		targetID, okTarget := intParam(r, "target_id")
		if !ok || !okTarget || targetID <= 0 {
			return failed(reasonInvalidParams, "watchman_chat_start needs a session id and its target_id")
		}
		conv, err := watchmangoal.OpenChat(ctx, h.d.DB, sessionID, targetID)
		if err != nil {
			return watchmanFailure("watchman_chat_start", err, sessionGoneMessage, chatWriteFailedMessage)
		}
		return applied(map[string]any{"conversation_id": conv})
	})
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

// optionalStrings is params[name], an object of strings: nil when it is
// missing or null; ok is false when it is anything else.
func optionalStrings(r actions.Request, name string) (v map[string]string, ok bool) {
	if isNull(r, name) {
		return nil, true
	}
	return v, json.Unmarshal(r.Action.Params[name], &v) == nil
}

// watchmanFailure is the echo of a refused write: watchmangoal's refusals in
// their own words with result.code, a missing row as not_found with gone,
// anything else as write_failed with msg.
func watchmanFailure(step string, err error, gone, msg string) actions.Outcome {
	var refusal *watchmanRefusal
	if errors.As(err, &refusal) {
		return refusal.o
	}
	for _, c := range []struct {
		err  error
		code string
	}{
		{watchmangoal.ErrStale, "stale"},
		{watchmangoal.ErrTakenBack, "taken_back"},
		{watchmangoal.ErrSessionFinished, "finished"},
		{watchmangoal.ErrSessionNotAgent, "not_agent"},
		{watchmangoal.ErrUnguarded, "not_agent"},
		{watchmangoal.ErrTooLateToUndo, "too_late"},
		{watchmangoal.ErrAlreadyArmed, "already_armed"},
		{watchmangoal.ErrAutoMergeUnset, "merge_unset"},
		{watchmangoal.ErrReviewsUnset, "reviews_unset"},
		{watchmangoal.ErrReviewsChanged, "reviews_changed"},
		{watchmangoal.ErrWatchmanWorking, "watchman_working"},
		{watchmangoal.ErrGoalReached, "goal_reached"},
	} {
		if errors.Is(err, c.err) {
			return conflict(c.code, c.err.Error())
		}
	}
	var silent *watchmangoal.SilentAgentError
	if errors.As(err, &silent) { // not_agent: the phone's code for a session Watchman can't take
		return conflict("not_agent", silent.Error())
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

// armedWarning is what the owner should know about sessionID's hand-over that
// stands; "" = nothing. The effects cover every armed session: another one's
// hooks are not this one's. Fixed sentences: the details are paths and error texts.
func armedWarning(s watchmangoal.SyncResult, sessionID int64) string {
	var lines []string
	if s.SidecarError != "" {
		lines = append(lines, watchmanSidecarWarning)
	}
	if s.HooksUnknown || s.Hooks[sessionID] == watchmangoal.HooksFailed {
		lines = append(lines, watchmanHooksWarning)
	}
	if s.Hooks[sessionID] == watchmangoal.HooksUnsupported {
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
