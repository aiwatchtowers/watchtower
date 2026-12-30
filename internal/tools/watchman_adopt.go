package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/textutil"
)

// Watchman puts a group of tasks that its goal's sessions work on under
// another target (db.WatchmanGroups) under the goal, with update_target's
// parent_id (spec 2026-12-29-watchman-manager-design §5.1, D26). It acts when
// the group is Clean and the turn may (mayAdoptNow); else the call is a card.
// The owner's Approve runs with no turn, so what it may move is only checked
// to be a group of the goal still, at the place it had when the card was filed.
//
// Who writes the same rows, and who wins:
//   - the owner's move of the group on the board, or of a target above it, at
//     any time after the card was filed: it wins, the approved move is refused
//     for good (groupStands);
//   - the owner's edits, and sessions that finish tasks beside the group, so the
//     move would close more than the card named: they win, the approved move is
//     refused and new tasks still wait, so Watchman files a card that names it
//     (db.GroupMoveStale);
//   - the owner's yes to the card, and his own turn that moves the group: the
//     first commit wins. The turn closes a card still pending in its own
//     transaction (settleAdoptionCards); a card approved before that finds the
//     group at another place and is refused.

// adoptTitleMax cuts the group's title on the card.
const adoptTitleMax = 80

// The arguments normalizeAdoption adds to a group's move (filedGroup). The model
// cannot send them: Validate knows no such field, and runs before. The first one
// also marks the row as a group's move (db.groupMoveSQL).
const (
	filedParentKey = "group_parent_id"
	filedAboveKey  = "group_above"
	filedClosesKey = "group_closes"
)

// filedGroup is a group's place when its move was asked, and what the card says
// about it.
type filedGroup struct {
	Parent int64   // 0 = top level
	Above  []int64 // the targets above the group, its parent first
	Closes []int64 // the targets the card says the move closes
}

// filedGroupOf is the group's place in a move's arguments, nil in any other call.
func filedGroupOf(raw json.RawMessage) *filedGroup {
	var args struct {
		Parent *int64  `json:"group_parent_id"`
		Above  []int64 `json:"group_above"`
		Closes []int64 `json:"group_closes"`
	}
	if json.Unmarshal(raw, &args) != nil || args.Parent == nil { // the caller has decoded raw
		return nil
	}
	return &filedGroup{Parent: *args.Parent, Above: args.Above, Closes: args.Closes}
}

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

// groupsReader is groupsWith, or db.WatchmanGroupMoves where the
// group's Move matters.
type groupsReader func(context.Context, db.Querier, int64) ([]db.WatchmanGroup, error)

// groupsWith is db.WatchmanGroups with target asked for: a move that was filed
// may find that its target is no group by itself any more.
func groupsWith(target int64) groupsReader {
	return func(ctx context.Context, q db.Querier, goal int64) ([]db.WatchmanGroup, error) {
		return db.WatchmanGroups(ctx, q, goal, target)
	}
}

// goalGroup is target as a group of the goal, an unlisted one too, nil when it is
// none; named says it is among those the goal's data names.
func goalGroup(ctx context.Context, q db.Querier, read groupsReader, b Binding, target int64) (g *db.WatchmanGroup, named bool, err error) {
	groups, err := read(ctx, q, b.GoalTargetID)
	if err != nil {
		return nil, false, err
	}
	is := func(g db.WatchmanGroup) bool { return g.ID == target }
	i := slices.IndexFunc(groups, is)
	if i < 0 {
		return nil, false, nil
	}
	return &groups[i], slices.ContainsFunc(db.NamedWatchmanGroups(groups), is), nil
}

func movedMeanwhile(group int64) error {
	return Permanent(&ValidationError{Msg: fmt.Sprintf("group #%d was moved on the board after this was asked; it stays where it is", group)})
}

// groupStands refuses the move of a group that is not where it was when the
// move was asked, wherever it or a target above it went: the board's move wins
// over it for good.
func groupStands(ctx context.Context, q db.Querier, b Binding, a updateTargetArgs) error {
	now, err := placeOf(ctx, q, a.TargetID)
	if err != nil {
		return err
	}
	if now.Parent != a.filed.Parent {
		return movedMeanwhile(a.TargetID)
	}
	in, err := db.InTicketSubtreeOn(ctx, q, b.WorkbenchID, b.GoalTargetID, a.TargetID)
	if err != nil {
		return err //nolint:wrapcheck // names both targets
	}
	if in {
		return Permanent(&ValidationError{Msg: fmt.Sprintf("group #%d is under the goal already, with the target above it", a.TargetID)})
	}
	if !slices.Equal(now.Above, a.filed.Above) {
		return movedMeanwhile(a.TargetID)
	}
	return nil
}

// chainTarget is a target, or one of those above it.
type chainTarget struct {
	id    int64
	title string
	open  bool // not done or dismissed
}

// boardDepthMax ends the walk over a damaged chain that is a ring.
const boardDepthMax = 1000

// chainOf is target and the targets above it, target first; empty when it is
// not on the board.
func chainOf(ctx context.Context, q db.Querier, target int64) (chain []chainTarget, err error) {
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE up(id, depth) AS (
			SELECT ?, 0
			UNION
			SELECT t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL AND up.depth < ?
		) SELECT t.id, t.text, t.status NOT IN ('done', 'dismissed') FROM up JOIN targets t ON t.id = up.id
		ORDER BY up.depth`, target, boardDepthMax)
	if err != nil {
		return nil, fmt.Errorf("reading what is above target %d: %w", target, err)
	}
	defer rows.Close()
	for rows.Next() {
		var t chainTarget
		if err := rows.Scan(&t.id, &t.title, &t.open); err != nil {
			return nil, fmt.Errorf("reading what is above target %d: %w", target, err)
		}
		chain = append(chain, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading what is above target %d: %w", target, err)
	}
	return chain, nil
}

// placeOf is where group stands now, with nothing in Closes.
func placeOf(ctx context.Context, q db.Querier, group int64) (*filedGroup, error) {
	chain, err := chainOf(ctx, q, group)
	if err != nil {
		return nil, err
	}
	if len(chain) == 0 {
		return nil, Permanent(&ValidationError{Msg: fmt.Sprintf("group #%d is no longer on the board", group)})
	}
	place := &filedGroup{Above: make([]int64, 0, len(chain)-1), Closes: []int64{}}
	for _, t := range chain[1:] {
		place.Above = append(place.Above, t.id)
	}
	if len(place.Above) > 0 {
		place.Parent = place.Above[0]
	}
	return place, nil
}

// adoptionCloses is what a group's move may do by the status rollup to the
// targets the group leaves. The owner's yes closes those his card named; when
// the move would close another one of them, the board changed under the card.
type adoptionCloses struct{ named, above []int64 }

// adoptionMayClose is what the call may close: only the owner's Approve closes
// anything. A move inside a turn (TurnRunning) closes nothing.
func adoptionMayClose(b Binding, a updateTargetArgs) adoptionCloses {
	if b.TurnRunning != nil || a.filed == nil {
		return adoptionCloses{}
	}
	return adoptionCloses{named: a.filed.Closes, above: a.filed.Above}
}

var errTryOnly = errors.New("only tried")

// tryAdoption is the group's place and what its move would close now. It makes
// the move and rolls it back, so the rule stays the rollup's own (PROJ-05). A
// move that would close the goal is refused: the owner's yes to it would be, too.
func tryAdoption(ctx context.Context, d *db.DB, b Binding, group int64) (place *filedGroup, closes []chainTarget, err error) {
	err = d.WithTx(func(tx *sql.Tx) error {
		var err error
		if place, err = placeOf(ctx, tx, group); err != nil {
			return err
		}
		goal, err := chainOf(ctx, tx, b.GoalTargetID)
		if err != nil {
			return err
		}
		left, err := chainOf(ctx, tx, place.Parent)
		if err != nil {
			return err
		}
		if err := d.MoveWorkbenchTargetTx(tx, b.WorkbenchID, group, sql.NullInt64{Int64: b.GoalTargetID, Valid: true}); err != nil {
			return err //nolint:wrapcheck // names the target
		}
		goalCloses, err := closedNow(ctx, tx, b.GoalTargetID, goal)
		if err != nil {
			return err
		}
		if len(goalCloses) > 0 {
			return &ValidationError{Msg: fmt.Sprintf("group #%d is marked done over its open tasks, so its move would close the goal. Only the owner can open the group again, on the board; report it", group)}
		}
		if closes, err = closedNow(ctx, tx, place.Parent, left); err != nil {
			return err
		}
		return errTryOnly
	})
	var refused *ValidationError
	if errors.As(err, &refused) {
		return nil, nil, err
	}
	if !errors.Is(err, errTryOnly) {
		return nil, nil, fmt.Errorf("trying the move of group %d: %w", group, err)
	}
	for _, t := range closes {
		place.Closes = append(place.Closes, t.id)
	}
	return place, closes, nil
}

// closedNow is those of before, target's chain, that were open and are not now.
func closedNow(ctx context.Context, q db.Querier, target int64, before []chainTarget) (closed []chainTarget, err error) {
	after, err := chainOf(ctx, q, target)
	if err != nil {
		return nil, err
	}
	for _, t := range before {
		if t.open && !slices.Contains(after, t) {
			closed = append(closed, t)
		}
	}
	return closed, nil
}

// settleAdoptionCards closes, in the transaction that moved the group, every
// card of the same move that still waits; the caller calls told after the
// commit. The row of this call itself runs already, so it is not among them.
func settleAdoptionCards(ctx context.Context, d *db.DB, tx *sql.Tx, b Binding, a updateTargetArgs) (told func(), err error) {
	if a.filed == nil {
		return func() {}, nil
	}
	ids, err := db.PendingWatchmanGroupMoves(ctx, tx, b.GoalTargetID, a.TargetID)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the goal
	}
	_, told, err = d.SettleAgentActionsTx(tx, ids, []string{"pending"},
		fmt.Sprintf("group #%d moved under the goal in another call; this card is closed", a.TargetID))
	return told, err //nolint:wrapcheck // names the action
}

// checkAdoption is checkGoalUpdate for a group's move: the group is the goal's
// at this moment, moves alone, and nobody changed it since it was read. The
// reason is not judged here (normalizeAdoption did, before it put the group's
// title there). A refusal is permanent: no Retry of the row makes it pass.
func checkAdoption(ctx context.Context, q db.Querier, b Binding, t *db.Target, column sql.NullInt64, a updateTargetArgs) error {
	if err := goalWrites(ctx, q, b); err != nil {
		return err
	}
	g, _, err := goalGroup(ctx, q, groupsWith(a.TargetID), b, a.TargetID)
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
// proposal. An approved card has no turn (TurnRunning) and passes. A move with
// no filed place was asked for a target inside the goal, which the owner took
// out since.
func checkAdoptsNow(ctx context.Context, q db.Querier, b Binding, a updateTargetArgs) error {
	if move, err := adopts(ctx, q, b, a); err != nil || !move {
		return err
	}
	if a.filed == nil {
		return movedMeanwhile(a.TargetID)
	}
	if b.TurnRunning == nil {
		return nil
	}
	g, _, err := goalGroup(ctx, q, groupsWith(a.TargetID), b, a.TargetID)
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
// that waits for the owner, one the owner declined), puts the group, its tasks,
// the goal's own and what the move closes into the reason, which is what a card
// shows, and adds the group's place and what the reason says the move closes
// (filedGroup).
// The owner's own turn may do more: it moves a clean group whose card waits
// (settleAdoptionCards closes the card), and one whose card he declined. When
// update_target needs his approval that second ask is a card again, on purpose:
// he asked for it himself.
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
	g, named, err := goalGroup(ctx, d, db.WatchmanGroupMoves, b, a.TargetID)
	if err != nil {
		return nil, err
	}
	if err := mayAskAdoption(d, b, a.TargetID, g, named); err != nil {
		return nil, err
	}
	place, closes, err := tryAdoption(ctx, d, b, g.ID)
	if err != nil {
		return nil, err
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, &ValidationError{Msg: "invalid arguments"}
	}
	if args["reason"], err = json.Marshal(adoptReason(b.GoalTargetID, *g, closes, a.Reason)); err != nil {
		return nil, fmt.Errorf("encoding the reason: %w", err)
	}
	for key, v := range map[string]any{filedParentKey: place.Parent, filedAboveKey: place.Above, filedClosesKey: place.Closes} {
		if args[key], err = json.Marshal(v); err != nil {
			return nil, fmt.Errorf("encoding the group's place: %w", err)
		}
	}
	return json.Marshal(args)
}

// mayAskAdoption refuses a group's move that this turn may neither make nor
// put on a card. g is nil when target is no group. One whose approved move the
// board outran is asked again, named or not: new tasks wait for it.
func mayAskAdoption(d *db.DB, b Binding, target int64, g *db.WatchmanGroup, named bool) error {
	switch {
	case g != nil && g.Move == db.GroupMoveWaiting:
		now, err := ownerMovesNow(d, b, g)
		if err != nil {
			return err
		}
		if !now {
			return &ValidationError{Msg: fmt.Sprintf("the move of group #%d already waits for the owner's answer", g.ID)}
		}
	case g == nil || !named && g.Move != db.GroupMoveStale:
		return &ValidationError{Msg: fmt.Sprintf("target #%d is not in tasks_elsewhere; only those groups move under the goal", target)}
	case g.Move == db.GroupMoveSettled && b.Unattended:
		return &ValidationError{Msg: fmt.Sprintf("the owner keeps group #%d where it is; it is not asked again, and new tasks may go under the goal", g.ID)}
	case g.Move == db.GroupMoveSettled && !adoptsNow(b, g):
		return &ValidationError{Msg: fmt.Sprintf("the move of group #%d was declined or undone, so no card asks for it again. The owner can move it on the board; new tasks may go under the goal", g.ID)}
	}
	return nil
}

// ownerMovesNow reports whether this call is the owner's own turn and moves g
// at once: a turn whose write is a card (Registry.resolveTrust) would only file
// a second one.
func ownerMovesNow(d *db.DB, b Binding, g *db.WatchmanGroup) (bool, error) {
	if b.Unattended || !adoptsNow(b, g) || b.AskOnly || (b.CardOnly != nil && b.CardOnly("update_target")) {
		return false, nil
	}
	trust, err := d.GetToolTrust("update_target", b.Surface)
	return Trust(trust) == TrustExecute, err //nolint:wrapcheck // names the tool and the surface
}

// adoptReason is what the owner reads on the card, the model's own words last.
func adoptReason(goal int64, g db.WatchmanGroup, closes []chainTarget, why string) string {
	name := func(id int64, title string) string {
		return fmt.Sprintf("#%d %q", id, textutil.Truncate(strings.Join(strings.Fields(title), " "), adoptTitleMax, "…"))
	}
	s := fmt.Sprintf("Move group %s with %s under goal #%d. ", name(g.ID, g.Title), tasks(g.OpenLeaves, "open "), goal)
	if len(closes) > 0 {
		names := make([]string, len(closes))
		for i, t := range closes {
			names[i] = name(t.id, t.title)
		}
		s += "The move also closes " + strings.Join(names, " and ") + ": no open task is left there. "
	}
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
	g, _, err := goalGroup(ctx, d, db.WatchmanGroupMoves, b, a.TargetID)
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
	switch {
	case group == nil:
		return nil
	case group.Move == db.GroupMoveWaiting:
		return &ValidationError{Msg: fmt.Sprintf("The tasks exist under #%d. The move of that group waits for the owner's answer; add no tasks until then.", group.ID)}
	}
	return &ValidationError{Msg: fmt.Sprintf("The tasks exist under #%d. Move that group first.", group.ID)}
}
