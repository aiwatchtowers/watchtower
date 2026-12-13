package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
)

// ---- session links -----------------------------------------------------

// linkSession records that this terminal session's agent wrote to targetIDs
// (spec 2026-10-03-workbench-session-report Part 3, PROJ-14): the session is
// the one terminalSessionOf resolves for the binding's workbench, and with no
// session nothing is recorded. Called only after the tool's own write
// succeeded; a failure never fails or undoes it — see reportLinkFailure. stamp
// also moves the link's status_at (a status-changing write: update_target that
// changed the status, create_targets); other writes leave it as it was.
func linkSession(d *db.DB, b Binding, sessionEnv func() string, out map[string]any, stamp bool, targetIDs ...int64) {
	if len(targetIDs) == 0 {
		return
	}
	session, err := terminalSessionOf(d, b.WorkbenchID, sessionEnv)
	if err == nil && session.Valid {
		err = linkTargets(d, session.Int64, stamp, targetIDs)
	}
	reportLinkFailure(out, err)
}

// linkTargets upserts one (session, target) link per target, stopping at the
// first failure; stamp also moves status_at.
func linkTargets(d *db.DB, sessionID int64, stamp bool, targetIDs []int64) error {
	link := d.LinkSessionTarget
	if stamp {
		link = d.LinkSessionTargetStatus
	}
	for _, id := range targetIDs {
		if err := link(sessionID, id); err != nil {
			return err
		}
	}
	return nil
}

// reportLinkFailure turns a failed link write into one stderr line and the
// result's session_link_warning; a nil err changes nothing.
func reportLinkFailure(out map[string]any, err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "watchtower: recording the session's target link: %v\n", err)
	out["session_link_warning"] = "the write is done, but this session's report may not list its target: " + err.Error()
}

// ---- finish_session ----------------------------------------------------

const (
	maxFinishSummaryRunes = 600
	maxFinishSummaryLines = 4
	// finishedAtLayout is db's agent_state_at form, the one finished_at is
	// stored in.
	finishedAtLayout = "2006-01-02T15:04:05.000Z"
)

type finishSessionArgs struct {
	Summary  string `json:"summary" jsonschema:"your last word to the owner, 2-3 lines and at most 4 (600 characters): what was done, the PRs and their state, what is left"`
	TargetID int64  `json:"target_id,omitempty" jsonschema:"the workbench target this session worked on, if one"`
	// HandoverAskID passes the finish gates (spec 2026-10-24-finish-whole-ticket).
	HandoverAskID int64  `json:"handover_ask_id,omitempty" jsonschema:"an ask_owner of this session about the ticket that says what is left and why (open leaves, coverage the AI overview does not see); passes the finish check"`
	Reason        string `json:"reason" jsonschema:"one sentence: why the session is finished"`
}

// errNoTerminalSession refuses finish_session outside a Watchtower terminal
// session: an external terminal has no session to mark.
var errNoTerminalSession = &ValidationError{Msg: "finish_session needs a Watchtower terminal session"}

// NewFinishSession marks this terminal session finished with the agent's
// summary; a sub-session's summary is also queued to its parent (spec
// 2026-11-18 §6.6 "Finish"). sessionEnv returns the terminal session env
// (TerminalSessionEnv); wake asks the daemon to run the Watchman twin after an
// armed session's finish queued its review (nil = none); msgs reaches the
// daemon that delivers the parent's message.
func NewFinishSession(sessionEnv func() string, wake func(), msgs SessionDeps) *Tool {
	return &Tool{
		Name: "finish_session",
		Description: "Mark this terminal session finished once the work it was started for is done or handed to the " +
			"owner, with a short summary the owner reads in the Watchtower app (what was done, the PRs, what is " +
			"left). The work is the whole ticket the session was started for: with the finish check on, it is " +
			"refused while the ticket has open leaves or the reviewer's AI overview of your changes is missing or " +
			"sees work not done — unless handover_ask_id names an ask that tells the owner why. Open asks may " +
			"stay open. Calling it again replaces the summary. Applied immediately.",
		InputSchema: mustSchema[finishSessionArgs]("finish_session"),
		Access:      AccessWrite,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a finishSessionArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			_, err := finishSummary(a.Summary)
			return err
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a finishSessionArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			session, err := scopeFinishSession(ctx, d, b, a, sessionEnv)
			if err != nil {
				return err
			}
			p, err := workbenchOf(ctx, d, b)
			if err != nil {
				return err
			}
			return checkFinishGates(ctx, d, p, session, a, wake)
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a finishSessionArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding finish_session args: %w", err)
			}
			return finishSession(ctx, d, call.Binding, a, sessionEnv, wake, msgs)
		},
	}
}

// finishSummary is summary trimmed: 1-600 runes, at most 4 lines.
func finishSummary(summary string) (string, error) {
	s := strings.TrimSpace(summary)
	switch {
	case s == "":
		return "", &ValidationError{Msg: "summary: required"}
	case utf8.RuneCountInString(s) > maxFinishSummaryRunes:
		return "", &ValidationError{Msg: fmt.Sprintf("summary: at most %d characters", maxFinishSummaryRunes)}
	case strings.Count(s, "\n") >= maxFinishSummaryLines:
		return "", &ValidationError{Msg: fmt.Sprintf("summary: at most %d lines", maxFinishSummaryLines)}
	}
	return s, nil
}

// scopeFinishSession refuses a target_id outside the workbench and a call
// from no terminal session of it; otherwise it returns the session id.
func scopeFinishSession(ctx context.Context, d *db.DB, b Binding, a finishSessionArgs, sessionEnv func() string) (int64, error) {
	p, err := workbenchOf(ctx, d, b)
	if err != nil {
		return 0, err
	}
	if a.TargetID != 0 {
		_, err := targetInWorkbench(d, p.ID, a.TargetID)
		if errors.Is(err, db.ErrNotInWorkbench) {
			return 0, &ValidationError{Msg: fmt.Sprintf("target_id: no target with id %d in this workbench", a.TargetID),
				Err: db.ErrNotInWorkbench}
		}
		if err != nil {
			return 0, err
		}
	}
	session, err := terminalSessionOf(d, p.ID, sessionEnv)
	if err != nil {
		return 0, err
	}
	if !session.Valid {
		return 0, errNoTerminalSession
	}
	return session.Int64, nil
}

// finishSession stores finished_at and the summary on the session (a repeat
// call overwrites both), then links target_id best-effort, and reports the
// session's open asks — a finished session may still wait on the owner. A
// failed count after the write is an error; the agent's retry rewrites the
// same finish.
func finishSession(ctx context.Context, d *db.DB, b Binding, a finishSessionArgs, sessionEnv func() string, wake func(), msgs SessionDeps) (any, error) {
	summary, err := finishSummary(a.Summary)
	if err != nil {
		return nil, err
	}
	sessionID, err := scopeFinishSession(ctx, d, b, a, sessionEnv)
	if err != nil {
		return nil, err
	}
	at := time.Now().UTC()
	// The finish and the settling of a Watchman handover held by the gate
	// are one write: the handover is released only when the finish lands.
	released, err := d.FinishTerminalSessionSettling(sessionID, summary, at, a.HandoverAskID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return nil, errNoTerminalSession // the session row went since Scope ran
	}
	if err != nil {
		return nil, err
	}
	if released && wake != nil {
		wake()
	}
	out := map[string]any{"session_id": sessionID, "finished_at": at.Format(finishedAtLayout)}
	if a.HandoverAskID != 0 {
		out["handover_ask_id"] = a.HandoverAskID
	}
	if a.TargetID != 0 {
		reportLinkFailure(out, linkTargets(d, sessionID, false, []int64{a.TargetID}))
	}
	// A failed release leaves the claims to the daemon's 24 h stale sweep.
	if err := agentbus.ReleaseAll(ctx, d, sessionID); err != nil {
		fmt.Fprintf(os.Stderr, "watchtower: releasing session %d's claims: %v\n", sessionID, err)
		out["claims_warning"] = "the session is finished, but its claims were not released and stay until they go stale: " + err.Error()
	}
	tellParentOfFinish(ctx, d, sessionID, summary, msgs, out)
	open, err := d.ListOwnerAsks(b.WorkbenchID, db.OwnerAskFilter{Statuses: []string{"open"}, SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	out["open_asks"] = len(open)
	reportDecisions(ctx, d, sessionID, out)
	reportChannelHint(ctx, d, b.WorkbenchID, sessionID, out)
	return out, nil
}

// reportChannelHint adds channels_hint — the unread-channels line, counts
// only (spec 2026-12-13 §4.2) — when the session has unread posts in its home
// channels. The finish is already stored, so a failed count only drops the
// key (logged), never fails the call.
func reportChannelHint(ctx context.Context, d *db.DB, workbenchID, sessionID int64, out map[string]any) {
	line, err := agentbus.HintLine(ctx, d, workbenchID, sessionID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "watchtower: counting session %d's unread channels: %v\n", sessionID, err)
		return
	}
	if line != "" {
		out["channels_hint"] = line
	}
}

// reportDecisions adds the session's decision counts and, when there are
// none, a hint to record them. The finish is already stored, so a failed
// count only drops the keys (logged), never fails the call.
func reportDecisions(ctx context.Context, d *db.DB, sessionID int64, out map[string]any) {
	c, err := d.CountSessionDecisions(ctx, sessionID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "watchtower: counting session %d's decisions: %v\n", sessionID, err)
		return
	}
	out["decisions"] = map[string]int{"total": c.Total, "owner": c.Owner, "watchman": c.Watchman, "agent": c.Agent}
	if c.Total == 0 {
		out["decisions_hint"] = "No decisions recorded in this session — if you chose anything for the owner, record it with record_decision."
	}
}

// tellParentOfFinish queues sub-session sessionID's finish line to its
// parent (spec 2026-11-18 §6.6 "Finish"): result parent_message_id, plus the
// daemon_not_running warning when no daemon runs to deliver it. A session
// with no parent tells no one; a parent deleted meanwhile drops the line
// (logged, never re-routed up the chain). The finish itself is already
// stored, so a failure here is a warning, never an error.
func tellParentOfFinish(ctx context.Context, d *db.DB, sessionID int64, summary string, msgs SessionDeps, out map[string]any) {
	child, ok, err := sessionmsg.LoadSession(ctx, d, sessionID)
	if err != nil || !ok || !child.ParentSessionID.Valid {
		reportParentFailure(out, err)
		return
	}
	id, queued, err := sessionmsg.QueueFinished(ctx, d, child, summary)
	if err != nil {
		reportParentFailure(out, err)
		return
	}
	if !queued {
		fmt.Fprintf(os.Stderr, "watchtower: session %d's parent #%d is gone; its finish line was dropped\n",
			sessionID, child.ParentSessionID.Int64)
		return
	}
	out["parent_message_id"] = id
	msgs.queued(out)
}

// reportParentFailure turns a failed parent message into one stderr line
// and the result's parent_message_warning; nil changes nothing.
func reportParentFailure(out map[string]any, err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "watchtower: telling the parent session of the finish: %v\n", err)
	out["parent_message_warning"] = "the finish is stored, but the parent session was not told: " + err.Error()
}
