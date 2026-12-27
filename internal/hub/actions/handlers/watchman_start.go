package handlers

import (
	"cmp"
	"context"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/watchmangoal"
)

// Starting a session for Watchman from the phone (#3675): the launch of
// session_start and the hand-over of watchman_hand_over in one action, and
// the draft of its goal before the session exists.

// watchmanStartRequest is a watchman_start's params, checked.
type watchmanStartRequest struct {
	workbench int64
	target    *int64
	brief     string
	uploads   []string
	// handOver has no SessionID yet.
	handOver watchmangoal.HandOverRequest
}

// watchmanStart is `watchman_start` (entity: the target, or none; params
// {workbench_id, brief, upload_ids?, goal, criteria, revision, auto_merge?,
// reviews?, drafted_from?, drafted_criteria?}). It starts a new session and
// hands it to Watchman. It needs the start grants and `permissions`.
//
// Everything that can refuse is checked before the launch; the hand-over
// checks it again in its own write. A failed answer without a session_id
// started nothing; one with it kept the session, which then runs without
// Watchman, or ended (session_not_running). Held {session_id} comes at the launch (withStartedSession); the
// end is applied {session_id, target_id, warning?}.
func (h *Handlers) watchmanStart(ctx context.Context, r actions.Request) actions.Outcome {
	if h.d.Watchman == nil {
		return failed(reasonNotSupported, watchmanNotSupportedMsg)
	}
	return h.withStartedSession(ctx, r,
		func(ctx context.Context, launched func(int64)) actions.Outcome {
			if refusal := h.mayStartWithWatchman(r); refusal != nil {
				return *refusal
			}
			req, refusal := watchmanStartParams(r)
			if refusal != nil {
				return *refusal
			}
			if refusal := h.watchmanStartPreflight(ctx, req); refusal != nil {
				return *refusal
			}
			images, err := ResolveUploads(h.d.Store, h.d.UploadsDir, r.Device, req.uploads)
			if err != nil {
				return uploadRefusal(err)
			}
			o, sessionID := h.launch(ctx, StartRequest{Workbench: req.workbench, Target: req.target, Brief: req.brief, Images: images, ForWatchman: true})
			if sessionID == 0 {
				return o
			}
			// Read as soon as the launch returns: the session's row exists
			// already, so a Take back may name it from here on, before the
			// phone's answer too.
			deps := h.refuseTakenBack(h.watchmanDeps(r), sessionID)
			if h.d.NudgeSlices != nil {
				h.d.NudgeSlices(nudgeNames(r.Action.Kind))
			}
			launched(sessionID)
			if req.target == nil && req.brief != "" && h.d.NameSession != nil {
				h.d.NameSession(sessionID, req.brief)
			}
			if refusal := h.awaitHookPlugin(ctx, deps, sessionID); refusal != nil {
				return *refusal
			}
			handOver := req.handOver
			handOver.SessionID = sessionID
			o = h.handOverSession(ctx, r, deps, handOver)
			// The phone's sheet is closed: it needs the target only.
			delete(o.Result, "target_created")
			delete(o.Result, "revision")
			return o
		})
}

const (
	// watchmanStartPluginWait is how long the new session's plugin may stay
	// silent, from the first look that sees the run's mark: past the 20 s its
	// session host gives a covered one, plus the agent's own start. A login
	// profile or a worktree's setup command (`npm install`) runs before the
	// mark and does not count.
	watchmanStartPluginWait = 30 * time.Second
	// watchmanStartPluginCap ends the wait of a run that never marks itself.
	watchmanStartPluginCap = 30 * time.Minute
	// watchmanStartPluginPoll is the time between two looks.
	watchmanStartPluginPoll = 250 * time.Millisecond

	watchmanStartEndedMsg = "The session ended before Watchman could take it"
)

// awaitHookPlugin waits for the plugin of ours that runs sessionID's hooks to
// report, not at all for an agent without one. It is nil when the hand-over
// can go on, also after watchmanStartPluginWait or a Take back: the hand-over
// asks for both again in its own write and refuses. The refusal is a run that
// ended meanwhile; a look at the host that failed says nothing.
func (h *Handlers) awaitHookPlugin(ctx context.Context, deps watchmangoal.Deps, sessionID int64) *actions.Outcome {
	wait := cmp.Or(h.d.Watchman.pluginWait, watchmanStartPluginWait)
	began := time.Now()
	t := time.NewTicker(min(wait, watchmanStartPluginPoll))
	defer t.Stop()
	var since time.Time // the run's mark is seen, or cannot be read, since then
	for {
		if _, silent, err := db.SilentHookPlugin(ctx, h.d.DB, sessionID); err == nil && !silent {
			return nil
		}
		if deps.InWrite() != nil {
			return nil
		}
		if run, live, err := h.closeHostLive(ctx, sessionID); err == nil && (!live || run.Exited) {
			o := failed(reasonSessionNotRunning, watchmanStartEndedMsg)
			return &o
		}
		mark, err := h.d.DB.SessionRunMark(ctx, sessionID)
		switch {
		case err == nil && mark == "":
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
			if err != nil {
				log.Printf("hub handlers: %s", failureClass("waiting for a started session's plugin", err))
			}
		}
		if !since.IsZero() && time.Since(since) >= wait || since.IsZero() && time.Since(began) >= watchmanStartPluginCap {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// mayStartWithWatchman is nil when r's phone may start sessions and hand them
// to Watchman, each refused in its own words.
func (h *Handlers) mayStartWithWatchman(r actions.Request) *actions.Outcome {
	mayStart, _, err := h.startGrant(r) // typing is part of mayStart
	if err != nil {
		o := writeFailed("watchman_start: reading the device", err, grantsUnreadableMessage)
		return &o
	}
	if !mayStart {
		o := failed(reasonDeviceNotAllowed, h.startNotAllowed(startNotAllowedLead, r.Device))
		return &o
	}
	if o, ok := h.watchmanGrant(r); !ok {
		return &o
	}
	return nil
}

// startTarget is the request's target: nil without an entity.
func startTarget(r actions.Request) (target *int64, ok bool) {
	if r.Action.EntityID == nil {
		return nil, true
	}
	id, ok := entityID(r)
	if !ok || id <= 0 {
		return nil, false
	}
	return &id, true
}

// typedText is params[name] trimmed, "" when it is missing or null; refusal
// is a text that is none, is longer than StartBriefLimit characters, or is
// missing while required.
func typedText(r actions.Request, name string, required bool) (text string, refusal *actions.Outcome) {
	refuse := func(msg string) (string, *actions.Outcome) {
		o := failed(reasonInvalidParams, msg)
		return "", &o
	}
	raw, ok := stringParam(r, name)
	if !ok && !isNull(r, name) {
		return refuse(name + " must be text")
	}
	text = strings.TrimSpace(raw)
	if text == "" && required {
		return refuse("The task description is empty")
	}
	if uniseg.GraphemeClusterCount(text) > StartBriefLimit {
		return refuse("The task description is longer than " + strconv.Itoa(StartBriefLimit) + " characters")
	}
	return text, nil
}

func watchmanStartParams(r actions.Request) (watchmanStartRequest, *actions.Outcome) {
	refuse := func(msg string) (watchmanStartRequest, *actions.Outcome) {
		o := failed(reasonInvalidParams, msg)
		return watchmanStartRequest{}, &o
	}
	target, ok := startTarget(r)
	if !ok {
		return refuse("watchman_start's entity must be a target id")
	}
	workbenchID, okWorkbench := intParam(r, "workbench_id")
	goal, criteria, revision, okGoal := goalParams(r)
	autoMerge, okMerge := optionalString(r, "auto_merge")
	reviews, okReviews := optionalStrings(r, "reviews")
	draftedFrom, okDrafted := draftedFromParam(r)
	draftedCriteria, okDraftedCriteria := draftedCriteriaParam(r)
	if !okWorkbench || !okGoal || !okMerge || !okReviews || !okDrafted || !okDraftedCriteria {
		return refuse("watchman_start needs a workbench_id, goal, criteria and revision")
	}
	uploads, ok := startUploadIDs(r)
	if !ok {
		return refuse(uploadIDsInvalidMessage)
	}
	brief, refusal := typedText(r, "brief", target == nil && len(uploads) == 0)
	if refusal != nil {
		return watchmanStartRequest{}, refusal
	}
	req := watchmanStartRequest{workbench: workbenchID, target: target, brief: brief, uploads: uploads,
		handOver: watchmangoal.HandOverRequest{Goal: goal, Criteria: criteria, Revision: revision, AutoMerge: autoMerge,
			Reviews: reviews, Origin: originPhone, DraftedFrom: draftedFrom, DraftedCriteria: draftedCriteria}}
	if target != nil {
		req.handOver.TargetID = *target
	}
	// Preflight does not see drafted_from: checked whole, here, so that the
	// hand-over cannot refuse it after the launch.
	if err := req.handOver.Validate(); err != nil {
		return refuse(sentence(err))
	}
	return req, nil
}

// watchmanStartPreflight is nil when a session started now could be handed
// over. It writes nothing.
func (h *Handlers) watchmanStartPreflight(ctx context.Context, req watchmanStartRequest) *actions.Outcome {
	if refusal := h.startPlace(ctx, req.workbench, req.target); refusal != nil {
		return refusal
	}
	g := req.handOver
	err := watchmangoal.Preflight(ctx, h.d.DB, watchmangoal.PreflightRequest{WorkbenchID: req.workbench, TargetID: g.TargetID,
		Goal: g.Goal, Criteria: g.Criteria, Revision: g.Revision, AutoMerge: g.AutoMerge, Reviews: g.Reviews})
	if err == nil {
		return nil
	}
	o := watchmanFailure("watchman_start: checking the hand-over", err, watchmanTargetGoneMsg,
		"Your tower could not check this start — try again")
	return &o
}

// startPlace is nil when the workbench exists and the target, if any, is on
// its board: session_start's own refusals.
func (h *Handlers) startPlace(ctx context.Context, workbenchID int64, target *int64) *actions.Outcome {
	if target != nil {
		return h.startScope(ctx, *target, workbenchID)
	}
	exists, err := h.workbenchExists(ctx, workbenchID)
	if err != nil {
		o := writeFailed("watchman_start: reading the workbench", err, workbenchUnreadableMessage)
		return &o
	}
	if !exists {
		o := failed(reasonNotFound, "This workbench no longer exists on your tower")
		return &o
	}
	return nil
}

// watchmanStartDraft is `watchman_start_draft` (entity: the target, or none;
// params {workbench_id, text?, redraft?}): the goal and criteria for the
// start form, under watchman_start's grants. It writes nothing, so a replay
// runs it again. Result {goal, criteria, revision, stored, reached, clipped};
// a reached goal without redraft is {reached: true, revision} only.
func (h *Handlers) watchmanStartDraft(ctx context.Context, r actions.Request) actions.Outcome {
	if h.d.Watchman == nil || h.d.Watchman.DraftFrom == nil {
		return failed(reasonNotSupported, watchmanNotSupportedMsg)
	}
	return h.withLateOutcome(ctx, r, "watchman_start_draft", watchmanDraftTimeoutMsg, func(ctx context.Context) actions.Outcome {
		if refusal := h.mayStartWithWatchman(r); refusal != nil {
			return *refusal
		}
		target, okTarget := startTarget(r)
		workbenchID, okWorkbench := intParam(r, "workbench_id")
		redraft, okRedraft := boolParam(r, "redraft")
		if !okTarget || !okWorkbench || !(okRedraft || isNull(r, "redraft")) {
			return failed(reasonInvalidParams, "watchman_start_draft needs a workbench_id, and a target id or a text")
		}
		req := watchmangoal.StartDraftRequest{WorkbenchID: workbenchID, Redraft: redraft}
		if target != nil {
			req.TargetID = *target // its own text is drafted from
		} else {
			text, refusal := typedText(r, "text", true)
			if refusal != nil {
				return *refusal
			}
			req.Text = text
		}
		if refusal := h.startPlace(ctx, workbenchID, target); refusal != nil {
			return *refusal
		}
		d, err := watchmangoal.DraftForStart(ctx, h.d.DB, h.d.Watchman.DraftFrom, req)
		if err != nil {
			return watchmanFailure("watchman_start_draft", err, watchmanTargetGoneMsg, watchmanDraftFailedMsg)
		}
		if d.Reached {
			return applied(map[string]any{"reached": true, "revision": d.Revision})
		}
		return applied(map[string]any{"goal": d.Goal, "criteria": d.Criteria, "revision": d.Revision,
			"stored": d.Stored, "reached": false, "clipped": d.Clipped})
	})
}
