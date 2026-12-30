package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/textutil"
)

// Watchman puts a group of tasks that its goal's sessions work on under
// another target (db.WatchmanGroups) under the goal, with update_target's
// parent_id (spec 2026-12-29-watchman-manager-design §5.1, D26). It acts when
// the group is Clean and the turn may (mayAdoptNow); else the call is a card.
// The owner's Approve runs with no turn, so what it may move is only checked
// to be a group of the goal still.

// adoptTitleMax cuts the group's title on the card.
const adoptTitleMax = 80

// mayAdoptNow reports whether b's turn moves a Clean group without a card: the
// owner's own turn, and the goal's start turn (Binding.StartTurn). A later
// check-in asks.
func mayAdoptNow(b Binding) bool { return !b.Unattended || b.StartTurn }

// adoptsNow reports whether b moves g in this call. A move that failed in a
// turn of Watchman's own is not tried again without the owner.
func adoptsNow(b Binding, g *db.WatchmanGroup) bool {
	return g.Clean && mayAdoptNow(b) && (!b.Unattended || g.Move != db.GroupMoveFailed)
}

// adopts reports whether the call puts a target that is not under the goal
// right under it.
func adopts(ctx context.Context, q db.Querier, b Binding, a updateTargetArgs) (bool, error) {
	if b.Surface != SurfaceWatchman || b.GoalTargetID <= 0 || a.ParentID == nil || *a.ParentID != b.GoalTargetID {
		return false, nil
	}
	in, err := db.InTicketSubtreeOn(ctx, q, b.WorkbenchID, b.GoalTargetID, a.TargetID)
	return !in, err //nolint:wrapcheck // names both targets
}

// checkNotAdopted refuses the move of a target that stands right under the goal
// already, as a rerun of its adoption asks.
func checkNotAdopted(b Binding, t *db.Target, a updateTargetArgs) error {
	if a.ParentID == nil || *a.ParentID != b.GoalTargetID || t.ParentID.Int64 != b.GoalTargetID {
		return nil
	}
	a.ParentID = nil
	if !nothingToUpdate(a) {
		return nil
	}
	return &ValidationError{Msg: fmt.Sprintf("target #%d is already under the goal", t.ID)}
}

// goalGroup is target as a group of the goal, nil when it is none; named says
// it is among those the goal's data names.
func goalGroup(ctx context.Context, q db.Querier, b Binding, target int64) (g *db.WatchmanGroup, named bool, err error) {
	groups, err := db.WatchmanGroups(ctx, q, b.GoalTargetID)
	if err != nil {
		return nil, false, err //nolint:wrapcheck // names the goal
	}
	for i := range groups {
		if groups[i].ID == target {
			return &groups[i], i < db.MaxWatchmanGroups, nil
		}
	}
	return nil, false, nil
}

// checkAdoption is checkGoalUpdate for a group's move: the group is the goal's
// at this moment, moves alone, and nobody changed it since it was read. The
// reason is not judged here (normalizeAdoption did, before it put the group's
// title there). A refusal is permanent: no Retry of the row makes it pass.
func checkAdoption(ctx context.Context, q db.Querier, b Binding, t *db.Target, column sql.NullInt64, a updateTargetArgs) error {
	if err := goalWrites(ctx, q, b); err != nil {
		return err
	}
	g, _, err := goalGroup(ctx, q, b, a.TargetID)
	if err != nil {
		return err
	}
	if g == nil {
		return Permanent(&ValidationError{Msg: fmt.Sprintf("target #%d is not under this goal, and it is no group in tasks_elsewhere", a.TargetID)})
	}
	a.ParentID = nil
	if !nothingToUpdate(a) {
		return Permanent(&ValidationError{Msg: "a group moves under the goal with parent_id and no other field"})
	}
	if err := goalParent(ctx, q, b, b.GoalTargetID); err != nil {
		return err
	}
	return Permanent(unchangedSince(ctx, q, t, column))
}

// checkAdoptsNow runs in the write's transaction: a move a turn makes without
// the owner needs a group that is Clean at that moment, not only at the
// proposal. An approved card has no turn (TurnRunning) and passes.
func checkAdoptsNow(ctx context.Context, q db.Querier, b Binding, a updateTargetArgs) error {
	if b.TurnRunning == nil {
		return nil
	}
	if move, err := adopts(ctx, q, b, a); err != nil || !move {
		return err
	}
	g, _, err := goalGroup(ctx, q, b, a.TargetID)
	if err != nil || g == nil { // checkAdoption refuses what is no group
		return err
	}
	if !g.Clean || !mayAdoptNow(b) {
		return Permanent(&ValidationError{Msg: fmt.Sprintf("group #%d changed during this call; its move needs the owner's card", g.ID)})
	}
	return nil
}

// normalizeAdoption is update_target's NormalizeBound: for a group's move it
// refuses what no card may ask either (a group the data does not name, a move
// that waits for the owner, one the owner declined) and puts the group, its
// tasks and the goal's own into the reason, which is what a card shows.
func normalizeAdoption(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) (json.RawMessage, error) {
	var a updateTargetArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, &ValidationError{Msg: "invalid arguments"}
	}
	if move, err := adopts(ctx, d, b, a); err != nil || !move {
		return raw, err
	}
	if err := CheckHardLimit(a.Reason); err != nil {
		return nil, err
	}
	g, named, err := goalGroup(ctx, d, b, a.TargetID)
	if err != nil {
		return nil, err
	}
	if g == nil || !named {
		return nil, &ValidationError{Msg: fmt.Sprintf("target #%d is not in tasks_elsewhere; only those groups move under the goal", a.TargetID)}
	}
	switch {
	case g.Move == db.GroupMoveWaiting:
		return nil, &ValidationError{Msg: fmt.Sprintf("the move of group #%d already waits for the owner's answer", g.ID)}
	case g.Move == db.GroupMoveSettled && (b.Unattended || !adoptsNow(b, g)):
		return nil, &ValidationError{Msg: fmt.Sprintf("the owner keeps group #%d where it is; it is not asked again, and new tasks may go under the goal", g.ID)}
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, &ValidationError{Msg: "invalid arguments"}
	}
	if args["reason"], err = json.Marshal(adoptReason(b.GoalTargetID, *g, a.Reason)); err != nil {
		return nil, fmt.Errorf("encoding the reason: %w", err)
	}
	return json.Marshal(args)
}

// adoptReason is what the owner reads on the card, the model's own words last.
func adoptReason(goal int64, g db.WatchmanGroup, why string) string {
	title := textutil.Truncate(strings.Join(strings.Fields(g.Title), " "), adoptTitleMax, "…")
	s := fmt.Sprintf("Move group #%d %q with %s under goal #%d. ", g.ID, title, tasks(g.OpenLeaves, "open "), goal)
	if g.OwnTasks > 0 {
		s += fmt.Sprintf("The goal already has %s of its own; the group has %d. Check for doubles before you approve. ", tasks(g.OwnTasks, ""), g.OpenLeaves)
	}
	return s + strings.TrimSpace(why)
}

func tasks(n int, kind string) string {
	if n == 1 {
		return "1 " + kind + "task"
	}
	return fmt.Sprintf("%d %stasks", n, kind)
}

// adoptionAsks is update_target's AskFirst: a group's move this turn may not
// make by itself is a card whatever the trust says.
func adoptionAsks(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) (bool, error) {
	var a updateTargetArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return false, fmt.Errorf("decoding update_target args: %w", err)
	}
	if move, err := adopts(ctx, d, b, a); err != nil || !move {
		return false, err
	}
	g, _, err := goalGroup(ctx, d, b, a.TargetID)
	return g == nil || !adoptsNow(b, g), err
}

// checkNoGroupWaits refuses new tasks of Watchman's own turn while a group of
// the goal's tasks can still come under it: the plan would be made twice. The
// owner's turn is never refused.
func checkNoGroupWaits(ctx context.Context, q db.Querier, b Binding) error {
	if !b.Unattended {
		return nil
	}
	group, err := db.WatchmanGroupHolds(ctx, q, b.GoalTargetID, b.StartTurn)
	if err != nil {
		return err //nolint:wrapcheck // names the goal
	}
	if group != 0 {
		return &ValidationError{Msg: fmt.Sprintf("The tasks exist under #%d. Move that group first.", group)}
	}
	return nil
}
