package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// StartForCheckin starts a session on target, a leaf, for a check-in turn, by
// the drive's own path (startForTarget, cause drive) and rules: the target
// must be armed (itself or an ancestor) and free (leafHeld, the claim's own
// look), and the goal, the outermost armed target over it, not landing, not
// held and below its parallel_sessions; the day's cap and the retry rule hold,
// the checkout is unattended. The brief is built here, never taken from the
// caller. It returns the new session, or why nothing started: a
// tools.ValidationError when the drive or runs refuses, any other error for a
// read or a launch that failed.
//
// runs is why the check-in may start nothing now (its turn ended, the target
// left its goal), nil while it may. It is asked again after the host's reads,
// right before the claim (StartReq.Wanted), never inside a transaction. The
// claim's own transaction orders this start and the drive's: the second one
// gets nothing.
func StartForCheckin(ctx context.Context, d TwinDeps, workbenchID, target int64, runs func() error) (int64, error) {
	t := NewTwin(d)
	root, err := d.DB.WatchmanArmedAncestor(target)
	if err != nil {
		return 0, err
	}
	if root == 0 {
		return 0, driveRefusal("target #%d is not handed to Watchman; report it", target)
	}
	goal, err := t.outermostArmed(root)
	if err != nil {
		return 0, err
	}
	if err := t.checkinStartHeld(ctx, workbenchID, goal, target); err != nil {
		return 0, err
	}
	intent, err := t.checkinPlanHeld(ctx, goal, target)
	if err != nil {
		return 0, err
	}
	folderID, err := t.targetFolderID(target)
	if err == nil && folderID == 0 { // the leaf names no folder: the goal's, as the drive
		folderID, err = t.targetFolderID(goal)
	}
	if err != nil {
		return 0, err
	}
	var ended error
	started, sid, err := t.startForTarget(ctx, StartReq{WorkbenchID: workbenchID, TargetID: target, Cause: db.WatchmanStartDrive,
		Brief: fmt.Sprintf("Work on target #%d", target), CapCause: fmt.Sprintf("a check-in's start on #%d", target),
		FolderID: folderID, NextTask: true, Intent: &intent, DriveRoot: goal,
		Wanted: func() bool { ended = runs(); return ended == nil }})
	switch {
	case errors.Is(err, errStartUnwanted):
		// err may also name a claim that could not be dropped.
		log.Printf("watchman: a check-in's start on target %d: %v", target, err)
		return 0, fmt.Errorf("nothing started on target #%d: %w", target, ended)
	case errors.Is(err, errStartStale):
		return 0, driveRefusal("nothing started on target #%d: it moved meanwhile, try again: %v", target, err)
	case errors.Is(err, errNestedCap):
		return 0, driveRefusal("nothing started on target #%d: held by the start limits, #%d had its starts of the day", target, root)
	case started:
		return sid, err // err: the session runs, its record could not be marked
	case err != nil:
		return 0, err
	}
	// The last place may have gone since the look above.
	if err := t.goalFull(ctx, workbenchID, goal, target); err != nil {
		return 0, err
	}
	return 0, driveRefusal("nothing started on target #%d: it is no free task, or held by the start limits or a recent failure", target)
}

// driveRefusal is what the drive's rules answer, not a failure: the check-in's
// row ends dismissed for it, and the next check-in may ask again.
func driveRefusal(format string, args ...any) error {
	return &tools.ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// checkinStartHeld is why a check-in starts nothing on target under goal, in
// words its model can report; the claim reads all but the live runs again.
func (t *Twin) checkinStartHeld(ctx context.Context, workbenchID, goal, target int64) error {
	if landing, err := t.d.DB.WatchmanTargetBusy(goal); err != nil {
		return err
	} else if landing {
		return driveRefusal("nothing started on target #%d: the final merge of #%d is under way", target, goal)
	}
	if held, err := t.d.DB.WatchmanDriveHeld(ctx, goal); err != nil {
		return err
	} else if held {
		return driveRefusal("nothing started on target #%d: its starts wait for the owner", target)
	}
	if t.d.LiveForTarget != nil {
		if live, err := t.d.LiveForTarget(ctx, target, 0); err != nil {
			return fmt.Errorf("reading the live sessions of target #%d: %w", target, err)
		} else if len(live) > 0 {
			return driveRefusal("nothing started on target #%d: session #%d already works on it", target, live[0])
		}
	}
	if err := t.goalFull(ctx, workbenchID, goal, target); err != nil {
		return err
	}
	if held, err := t.leafHeld(ctx, goal, target); err != nil {
		return err
	} else if held {
		return driveRefusal("nothing started on target #%d: a session has it or its group, or its merge or handover is under way or waits for the owner", target)
	}
	return nil
}

// checkinPlanHeld judges target's intent against its plan now, as the pass
// before a drive does (HoldPlanTasks), since the check-in may have written it
// in this turn. It returns the intent judged, for the claim to compare, or why
// nothing starts: the plan's earlier tasks are not finished, or the intent
// changed since the plan was read.
func (t *Twin) checkinPlanHeld(ctx context.Context, goal, target int64) (string, error) {
	leaf, err := t.d.DB.GetTargetByID(int(target))
	if err != nil {
		return "", fmt.Errorf("reading target %d: %w", target, err)
	}
	if _, planned := planOf(leaf.Intent); !planned {
		return leaf.Intent, nil
	}
	checked := map[int64]string{}
	if _, err := t.holdPlanTasksUnder(ctx, target, map[int64]bool{}, checked); err != nil {
		return "", fmt.Errorf("checking the plan of target %d: %w", target, err)
	}
	if held, err := t.d.DB.WatchmanStartHeld(ctx, goal, target); err != nil {
		return "", err
	} else if held {
		return "", driveRefusal("nothing started on target #%d: it waits for the plan's earlier tasks", target)
	}
	if checked[target] != leaf.Intent {
		return "", driveRefusal("nothing started on target #%d: it is no free task, or it moved meanwhile", target)
	}
	return leaf.Intent, nil
}

// goalFull refuses a start on target while goal runs as many sessions as the
// project's parallel_sessions, or more.
func (t *Twin) goalFull(ctx context.Context, workbenchID, goal, target int64) error {
	if t.d.LiveForTarget == nil {
		return nil // the claim counts
	}
	live, err := t.d.LiveForTarget(ctx, goal, 0)
	if err != nil {
		return fmt.Errorf("reading the live sessions of target #%d: %w", goal, err)
	}
	limit, err := t.d.DB.WatchmanParallelSessions(ctx, t.d.DB, workbenchID)
	if err != nil {
		return err //nolint:wrapcheck // names the setting
	}
	if n := len(live); n >= limit {
		word := "sessions"
		if n == 1 {
			word = "session"
		}
		return driveRefusal("nothing started on target #%d: the goal already runs %d %s", target, n, word)
	}
	return nil
}

// CheckinRefusal is why a check-in's restart is not made, in words its line may
// carry: ids and fixed phrases, never another error's text.
type CheckinRefusal string

func (r CheckinRefusal) Error() string { return string(r) }

// CheckinRestartHeld is why a check-in may not restart session now, at the
// place p: asked before the session is stopped, so a refusal stops nothing. nil
// = it may; the claim asks the same again (RestartForCheckin).
func CheckinRestartHeld(ctx context.Context, d TwinDeps, session int64, p StartPlace) error {
	t := NewTwin(d)
	r, err := t.checkinRestartReq(session, p)
	if err != nil {
		return err
	}
	if err := t.checkinRestartHeld(ctx, r); err != nil {
		return err
	}
	switch ok, _, err := t.canStartCarded(ctx, r); {
	case errors.Is(err, errStartStale):
		log.Printf("watchman: a check-in's restart of session %d: %v", session, err)
		return CheckinRefusal("the handed over targets moved meanwhile; try again")
	case err != nil && !errors.Is(err, errNestedCap):
		return err
	case !ok:
		return CheckinRefusal("its starts are held by the start limits or a recent failure")
	}
	return nil
}

// RestartForCheckin starts, for a check-in turn, the session that replaces the
// stopped session, at the place p, by the start path of the stall restart
// (cause restart, Replacing): no room is asked, the day's cap, the retry rule
// and the hold are, and one session is restarted once in
// db.WatchmanRestartAgainAfter, by whoever claims first. runs is
// StartForCheckin's. It returns the new session, or why it does not run: a
// CheckinRefusal, or the start's own error, which a line must not carry. p's
// HandOver may have handed the work to a session that then did not start.
func RestartForCheckin(ctx context.Context, d TwinDeps, session int64, p StartPlace, runs func() error) (int64, error) {
	t := NewTwin(d)
	r, err := t.checkinRestartReq(session, p)
	if err != nil {
		return 0, err
	}
	var ended error
	r.Wanted = func() bool { ended = runs(); return ended == nil }
	started, sid, err := t.startForTarget(ctx, r)
	switch {
	case started:
		if err != nil { // it runs, its claim could not be marked: read as "may have started"
			log.Printf("watchman: a check-in's restart of session %d as %d: %v", session, sid, err)
		}
		return sid, nil
	case errors.Is(err, errStartUnwanted):
		return 0, ended
	case errors.Is(err, errStartStale):
		log.Printf("watchman: a check-in's restart of session %d: %v", session, err)
		if held := t.checkinRestartHeld(ctx, r); held != nil {
			return 0, held
		}
		return 0, CheckinRefusal("the handed over targets moved meanwhile")
	case err != nil && !errors.Is(err, errNestedCap):
		return 0, err
	}
	if held := t.restartOnHold(ctx, r); held != nil { // since the look before the stop
		return 0, held
	}
	return 0, CheckinRefusal("its starts are held by the start limits or a recent failure")
}

// checkinRestartReq is the start path's request for a check-in's restart of
// session at p, under the target, or the session's own arming, that hands the
// session to Watchman.
func (t *Twin) checkinRestartReq(session int64, p StartPlace) (StartReq, error) {
	r := StartReq{WorkbenchID: p.WorkbenchID, TargetID: p.TargetID, Cause: db.WatchmanStartRestart, Brief: p.Brief,
		Dir: p.Dir, Agent: p.Agent, FolderID: p.FolderID, ParentSessionID: p.ParentSessionID, TargetInherited: p.TargetInherited,
		Replacing: session, ArmedBy: session, AskHold: true, HandOver: p.HandOver, BeforeLaunch: p.BeforeLaunch,
		CapCause: fmt.Sprintf("a check-in's restart of #%d", session)}
	root, err := t.armedRoot(r)
	if err != nil {
		return r, err
	}
	if root == 0 {
		return r, CheckinRefusal("it is not handed to Watchman any more")
	}
	r.root, r.DriveRoot = root, root
	if armed, err := t.d.DB.WatchmanArmedAncestor(root); err != nil {
		return r, err //nolint:wrapcheck // WatchmanArmedAncestor names the target
	} else if armed != 0 { // else the session's own arming, with no goal's drive over it
		r.DriveRoot, err = t.outermostArmed(root)
		return r, err
	}
	return r, nil
}

// checkinRestartHeld is the restart's own refusals in words: the holds, and
// another restart of the session, or the one that started it, a moment ago.
func (t *Twin) checkinRestartHeld(ctx context.Context, r StartReq) error {
	if err := t.restartOnHold(ctx, r); err != nil {
		return err
	}
	st, err := t.d.DB.WatchmanStall(r.Replacing)
	if err != nil {
		return err //nolint:wrapcheck // WatchmanStall names the session
	}
	if st != nil && st.LastDelivery == stallRestarting {
		return CheckinRefusal("the stall watch is restarting it already")
	}
	if again, err := t.d.DB.WatchmanRestartedSince(ctx, r.Replacing, t.d.Clock().Add(-db.WatchmanRestartAgainAfter)); err != nil {
		return err
	} else if again {
		return CheckinRefusal(fmt.Sprintf("it was restarted, or started by a restart, less than %d minutes ago", int(db.WatchmanRestartAgainAfter.Minutes())))
	}
	return nil
}

// restartOnHold refuses a restart whose target a plan or a plugin stop holds.
func (t *Twin) restartOnHold(ctx context.Context, r StartReq) error {
	held, err := t.d.DB.WatchmanStartHeld(ctx, r.DriveRoot, r.TargetID)
	if err != nil {
		return err
	}
	if held {
		return CheckinRefusal("its target's starts wait for the owner or for the plan's earlier tasks")
	}
	return nil
}

// outermostArmed is the topmost armed target over root, an armed target
// itself: the goal whose drive covers it (db.WatchmanArmedTargets). A loop in
// the ancestry ends the walk: WatchmanArmedAncestor answers 0 for it.
func (t *Twin) outermostArmed(root int64) (int64, error) {
	for {
		tg, err := t.d.DB.GetTargetByID(int(root))
		if err != nil {
			return 0, fmt.Errorf("reading target %d: %w", root, err)
		}
		if !tg.ParentID.Valid {
			return root, nil
		}
		up, err := t.d.DB.WatchmanArmedAncestor(tg.ParentID.Int64)
		if err != nil {
			return 0, err
		}
		if up == 0 {
			return root, nil
		}
		root = up
	}
}
