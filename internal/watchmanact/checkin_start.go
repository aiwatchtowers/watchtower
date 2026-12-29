package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"watchtower/internal/db"
)

// StartForCheckin starts the next session on target for a check-in turn, by
// the drive's own path (startForTarget, cause drive): the target must be armed
// (itself or an ancestor), the drive not held on it or on the armed target, no
// session may be live under the armed target, the day's cap and the retry rule
// hold, the checkout is unattended. The brief is built here, never taken from
// the caller. It returns the new session, or why nothing started.
func StartForCheckin(ctx context.Context, d TwinDeps, workbenchID, target int64) (int64, error) {
	t := NewTwin(d)
	root, err := d.DB.WatchmanArmedAncestor(target)
	if err != nil {
		return 0, err
	}
	if root == 0 {
		return 0, fmt.Errorf("target #%d is not handed to Watchman; report it", target)
	}
	if busy, err := d.DB.WatchmanTargetBusy(target); err != nil {
		return 0, err
	} else if busy {
		return 0, fmt.Errorf("nothing started on target #%d: its merge or handover is under way or waits for the owner", target)
	}
	// The drive asks the hold of the armed target, so a stop held on one leaf
	// holds its siblings too.
	for _, id := range slices.Compact([]int64{target, root}) {
		if held, err := d.DB.WatchmanDriveHeld(ctx, id); err != nil {
			return 0, err
		} else if held {
			return 0, fmt.Errorf("nothing started on target #%d: its starts wait for the owner", target)
		}
	}
	if d.LiveForTarget != nil {
		if sid, live, err := d.LiveForTarget(ctx, root, 0); err != nil {
			return 0, fmt.Errorf("reading the live session of target #%d: %w", root, err)
		} else if live {
			return 0, fmt.Errorf("nothing started on target #%d: session #%d already works under #%d", target, sid, root)
		}
	}
	folderID, err := t.targetFolderID(target)
	if err != nil {
		return 0, err
	}
	started, sid, err := t.startForTarget(ctx, StartReq{WorkbenchID: workbenchID, TargetID: target, Cause: db.WatchmanStartDrive,
		Brief: fmt.Sprintf("Work on target #%d", target), CapCause: fmt.Sprintf("a check-in's start on #%d", target),
		FolderID: folderID, NextTask: true})
	switch {
	case errors.Is(err, errStartStale):
		return 0, fmt.Errorf("nothing started on target #%d: it moved meanwhile, try again: %w", target, err)
	case started:
		return sid, err // err: the session runs, its record could not be marked
	case err != nil:
		return 0, err
	}
	return 0, fmt.Errorf("nothing started on target #%d: held by the start limits or a recent failure", target)
}
