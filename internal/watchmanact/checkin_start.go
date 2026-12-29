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
	if err := t.checkinStartHeld(ctx, goal, target); err != nil {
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
		FolderID: folderID, NextTask: true, DriveRoot: goal,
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
	return 0, driveRefusal("nothing started on target #%d: it is no free task, or held by the start limits or a recent failure", target)
}

// driveRefusal is what the drive's rules answer, not a failure: the check-in's
// row ends dismissed for it, and the next check-in may ask again.
func driveRefusal(format string, args ...any) error {
	return &tools.ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// checkinStartHeld is why a check-in starts nothing on target under goal, in
// words its model can report; the claim reads all but the live runs again.
func (t *Twin) checkinStartHeld(ctx context.Context, goal, target int64) error {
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
	if held, err := t.leafHeld(ctx, goal, target); err != nil {
		return err
	} else if held {
		return driveRefusal("nothing started on target #%d: a session has it or its group, or its merge or handover is under way or waits for the owner", target)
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
