package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// goalBoardFx is a goal handed to Watchman with two tasks under it, next to a
// target of the same board that is not under it (aTarget).
type goalBoardFx struct {
	workbenchFixture
	goal, task, other int64
	reg               *Registry
}

func newGoalBoardFx(t *testing.T) *goalBoardFx {
	t.Helper()
	fx := &goalBoardFx{workbenchFixture: newWorkbenchFixture(t)}
	fx.goal = db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Billing goal")
	under := sql.NullInt64{Int64: fx.goal, Valid: true}
	fx.task = db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Write the parser")
	fx.other = db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Write the docs")
	fx.exec(t, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-10T09:00:00Z', 'desktop')`, fx.goal)
	fx.reg = workbenchRegistry(t, fx.d)
	return fx
}

func (fx *goalBoardFx) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	_, err := fx.d.Exec(q, args...)
	require.NoError(t, err)
}

// checkin is the binding of a check-in's turn in the goal's chat; the owner's
// own turn there has Unattended false.
func (fx *goalBoardFx) checkin() Binding {
	b := goalBinding(fx.d, fx.goal, fx.a)
	b.TurnID = "c1"
	b.TurnGate = func(string, json.RawMessage) error { return nil }
	b.Unattended, b.TurnRunning = true, func() error { return nil }
	return b
}

func (fx *goalBoardFx) call(b Binding, tool string, args map[string]any) (Receipt, error) {
	args["reason"] = "the check-in found it"
	raw, err := json.Marshal(args)
	if err != nil {
		return Receipt{}, err
	}
	return fx.reg.Propose(context.Background(), tool, raw, b)
}

func (fx *goalBoardFx) applied(t *testing.T, b Binding, tool string, args map[string]any) Receipt {
	t.Helper()
	rc, err := fx.call(b, tool, args)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "%+v", rc)
	return rc
}

// refused asserts the call is refused with msg and leaves no row and no change.
func (fx *goalBoardFx) refused(t *testing.T, b Binding, tool string, args map[string]any, msg string) {
	t.Helper()
	board, actions := fx.board(t), countActions(t, fx.d)
	_, err := fx.call(b, tool, args)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr, "%s %v", tool, args)
	assert.Contains(t, verr.Msg, msg)
	assert.Equal(t, board, fx.board(t), "nothing written")
	assert.Equal(t, actions, countActions(t, fx.d), "a refusal leaves no row")
}

// ownerTurn is the binding of the owner's own turn in the goal's chat.
func (fx *goalBoardFx) ownerTurn() Binding {
	b := fx.checkin()
	b.Unattended = false
	return b
}

// undone asserts the write is refused by its result, in its transaction: the
// row fails with msg, closed, and nothing stays, no history either.
func (fx *goalBoardFx) undone(t *testing.T, b Binding, tool string, args map[string]any, msg string) {
	t.Helper()
	moves := func() (n int) {
		require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM target_status_history`).Scan(&n))
		return n
	}
	board, history := fx.board(t), moves()
	rc, err := fx.call(b, tool, args)
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status, "%s %v", tool, args)
	assert.Contains(t, rc.Error, msg)
	fx.closed(t, rc)
	assert.Equal(t, board, fx.board(t), "nothing written")
	assert.Equal(t, history, moves(), "no move recorded")
}

// closed asserts a refused call's row waits on nobody: no Inbox card, no Retry.
func (fx *goalBoardFx) closed(t *testing.T, rc Receipt) {
	t.Helper()
	row, err := fx.d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.NotEmpty(t, row.DismissedAt, "a refusal is no card: %s", row.Error)
}

// board is every target's fields a board write may change.
func (fx *goalBoardFx) board(t *testing.T) string {
	t.Helper()
	var got string
	require.NoError(t, fx.d.QueryRow(`SELECT group_concat(id || '|' || COALESCE(parent_id, 0) || '|' || status || '|' || text || '|' ||
		intent || '|' || priority || '|' || blocked_who || '|' || blocked_step || '|' || COALESCE(board_column_id, 0), char(10)) FROM (SELECT * FROM targets ORDER BY id)`).Scan(&got))
	return got
}

func (fx *goalBoardFx) target(t *testing.T, id int64) *db.Target {
	t.Helper()
	got, err := fx.d.GetTargetByID(int(id))
	require.NoError(t, err)
	return got
}

// drag puts a target in a column as the owner does on the board.
func (fx *goalBoardFx) drag(t *testing.T, id int64, status string, column int64) {
	t.Helper()
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		return fx.d.SetTargetColumnTx(tx, id, status, &column, db.ActorOwner)
	}))
}

func item(text string, more map[string]any) map[string]any {
	it := map[string]any{"text": text}
	for k, v := range more {
		it[k] = v
	}
	return map[string]any{"items": []any{it}}
}

var blockedStep = map[string]any{"who": "owner", "step": "Sign in to the test account", "why": "the run needs it"}

// TestWatchmanCreateTargets_OutsideSubtreeRefused: a goal chat adds nothing to
// a target that is not under its goal, on its own board or on another, in a
// check-in or in the owner's turn; one bad item refuses the batch.
func TestWatchmanCreateTargets_OutsideSubtreeRefused(t *testing.T) {
	fx := newGoalBoardFx(t)
	owner := fx.checkin()
	owner.Unattended = false
	for _, b := range []Binding{fx.checkin(), owner} {
		fx.refused(t, b, "create_targets", item("Extra", map[string]any{"parent_id": fx.aTarget}),
			fmt.Sprintf("target #%d is not under this goal", fx.aTarget))
		fx.refused(t, b, "create_targets", item("Extra", map[string]any{"parent_id": fx.bTarget}), "")
	}
	fx.refused(t, fx.checkin(), "create_targets", map[string]any{"items": []any{
		map[string]any{"text": "Fine", "parent_id": fx.task}, map[string]any{"text": "Not", "parent_id": fx.aTarget},
	}}, "is not under this goal")

	noGoal := fx.checkin()
	noGoal.ContextID = "0"
	noGoal.WorkbenchIDFunc = func() (int64, error) { return fx.a, nil }
	_, err := fx.call(noGoal, "create_targets", item("Extra", nil))
	require.Error(t, err, "a goal chat with no goal writes nothing")
}

// TestWatchmanCreateTargets_DefaultsToTheGoal: an item that names no parent
// goes under the goal, one that names a task under it goes there, a child of
// the batch under its item; nothing says it can leave the goal.
func TestWatchmanCreateTargets_DefaultsToTheGoal(t *testing.T) {
	fx := newGoalBoardFx(t)
	rc := fx.applied(t, fx.checkin(), "create_targets", map[string]any{"items": []any{
		map[string]any{"key": "a", "text": "Add the export"},
		map[string]any{"text": "Test the export", "parent_key": "a"},
		map[string]any{"text": "Parse dates", "parent_id": fx.other},
	}})
	out := rc.Result.(map[string]any)
	created := createdIDs(t, out)
	require.Len(t, created, 3)
	assert.Equal(t, fx.goal, fx.target(t, created[0]).ParentID.Int64)
	assert.Equal(t, created[0], fx.target(t, created[1]).ParentID.Int64)
	assert.Equal(t, fx.other, fx.target(t, created[2]).ParentID.Int64)
	assert.NotContains(t, out, "note")

	history, err := fx.d.GetTargetStatusHistory(created[0], 0)
	require.NoError(t, err)
	assert.Equal(t, db.ActorAgent, history[0].Actor, "never recorded as the owner's")
}

// TestWatchmanUpdateTarget_DoneAndDismissedRefused: a task is finished by its
// session or its merge, never by Watchman's word: not by status, by column, by
// full progress, nor in the owner's turn in the goal chat.
func TestWatchmanUpdateTarget_DoneAndDismissedRefused(t *testing.T) {
	fx := newGoalBoardFx(t)
	const msg = "Watchman cannot finish a task"
	owner := fx.checkin()
	owner.Unattended = false
	for _, b := range []Binding{fx.checkin(), owner} {
		for _, status := range []string{"done", "dismissed"} {
			fx.refused(t, b, "update_target", map[string]any{"target_id": fx.task, "status": status}, msg)
		}
		fx.refused(t, b, "update_target", map[string]any{"target_id": fx.task, "column": db.BoardStatusLabels["done"]}, msg)
		fx.refused(t, b, "update_target", map[string]any{"target_id": fx.task, "progress": 1.0}, msg)
	}
}

// TestWatchmanUpdateTarget_BlockedTodoPriorityTextAllowed: within the goal a
// check-in holds a task, frees it again and rewords it; the status history
// has each move once and none as the owner's.
func TestWatchmanUpdateTarget_BlockedTodoPriorityTextAllowed(t *testing.T) {
	fx := newGoalBoardFx(t)
	b := fx.checkin()
	fx.applied(t, b, "update_target", map[string]any{"target_id": fx.task, "status": "blocked",
		"blocked": map[string]any{"who": "task", "target_id": fx.other, "step": "Finish the docs", "why": "the parser follows them"}})
	assert.Equal(t, "blocked", fx.target(t, fx.task).Status)
	fx.applied(t, b, "update_target", map[string]any{"target_id": fx.task, "status": "todo"})
	fx.applied(t, b, "update_target", map[string]any{"target_id": fx.task, "priority": "high", "text": "Write the date parser",
		"intent": "Dates in the export"})
	got := fx.target(t, fx.task)
	assert.Equal(t, []string{"todo", "high", "Write the date parser", "Dates in the export"},
		[]string{got.Status, got.Priority, got.Text, got.Intent})

	history, err := fx.d.GetTargetStatusHistory(fx.task, 0)
	require.NoError(t, err)
	var moves []string
	for _, h := range history[1:] {
		moves = append(moves, h.ToStatus+" "+h.Actor)
	}
	assert.Equal(t, []string{"blocked agent", "todo agent"}, moves)
}

// TestWatchmanUpdateTarget_MoveOutsideRefused: a goal chat changes no target
// outside its goal and moves none out of it, the top level included; the
// owner's turn moves within the goal, a check-in moves nothing at all.
func TestWatchmanUpdateTarget_MoveOutsideRefused(t *testing.T) {
	fx := newGoalBoardFx(t)
	owner := fx.ownerTurn()
	for _, b := range []Binding{fx.checkin(), owner} {
		fx.refused(t, b, "update_target", map[string]any{"target_id": fx.aTarget, "priority": "high"},
			fmt.Sprintf("target #%d is not under this goal", fx.aTarget))
	}
	for _, parent := range []int64{fx.aTarget, 0, fx.other} {
		fx.refused(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, "parent_id": parent},
			"a check-in moves no target; the owner or a session does")
	}
	fx.refused(t, owner, "update_target", map[string]any{"target_id": fx.task, "parent_id": fx.aTarget},
		fmt.Sprintf("target #%d is not under this goal", fx.aTarget))
	fx.refused(t, owner, "update_target", map[string]any{"target_id": fx.task, "parent_id": 0}, "stays under this goal")
	fx.refused(t, owner, "update_target", map[string]any{"target_id": fx.goal, "parent_id": 0}, "stays under this goal")
	fx.applied(t, owner, "update_target", map[string]any{"target_id": fx.task, "parent_id": fx.other})
	assert.Equal(t, fx.other, fx.target(t, fx.task).ParentID.Int64)
}

// TestWatchmanUpdateTarget_CheckinFields: a check-in writes a task's words,
// its priority, todo and blocked, and no other field; every field of the tool
// is on one side.
func TestWatchmanUpdateTarget_CheckinFields(t *testing.T) {
	fx := newGoalBoardFx(t)
	refused := map[string]any{"status": "in_review", "column": db.BoardStatusLabels["todo"], "progress": 0.5, "parent_id": fx.other,
		"add_images": []string{fakeImage(t, "shot.png", "x")}, "remove_image_ids": []int64{1}, "branch": "feature/x", "pr": "12", "folder": "docs"}
	for field, v := range refused {
		t.Run(field, func(t *testing.T) {
			fx.refused(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, field: v}, "a check-in")
		})
	}
	for _, field := range []string{"branch", "pr"} {
		t.Run(field+" cleared", func(t *testing.T) {
			fx.refused(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, field: ""}, "a check-in")
		})
	}
	t.Run("in_progress", func(t *testing.T) {
		fx.refused(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, "status": "in_progress"},
			"a check-in sets a task to todo or blocked only")
	})
	t.Run("beside an allowed field", func(t *testing.T) {
		fx.refused(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, "priority": "high", "pr": "12"}, "a check-in")
	})
	allowed := []string{"target_id", "reason", "blocked", "text", "intent", "priority"}
	for field := range updateTargetSchema().Properties {
		_, no := refused[field]
		assert.NotEqual(t, no, slices.Contains(allowed, field), "decide what a check-in may do with %s", field)
	}
}

// TestWatchmanUpdateTarget_GoalBranchStands: the goal is under its own chat,
// yet a check-in neither clears nor changes its branch, PR or folder: a goal
// with no branch counts as reached before its branch has landed.
func TestWatchmanUpdateTarget_GoalBranchStands(t *testing.T) {
	fx := newGoalBoardFx(t)
	fx.exec(t, `UPDATE targets SET branch = 'feature/billing', pr = '12' WHERE id = ?`, fx.goal)
	links := func() string { g := fx.target(t, fx.goal); return g.Branch + "|" + g.PR }
	before := links()
	for _, args := range []map[string]any{{"branch": ""}, {"branch": "feature/x"}, {"pr": ""}, {"pr": "13"}, {"folder": "docs"}} {
		args["target_id"] = fx.goal
		fx.refused(t, fx.checkin(), "update_target", args, "a check-in does not change")
		assert.Equal(t, before, links())
	}
	fx.applied(t, fx.ownerTurn(), "update_target", map[string]any{"target_id": fx.goal, "branch": ""})
	assert.Empty(t, fx.target(t, fx.goal).Branch, "the owner's own turn may")
}

// TestWatchmanCreateTargets_CheckinAttachesNoImage: a check-in's new targets
// carry no image, and the refusal comes before any file is copied; the
// owner's turn attaches one.
func TestWatchmanCreateTargets_CheckinAttachesNoImage(t *testing.T) {
	fx := newGoalBoardFx(t)
	reg, store := imageRegistry(t, fx.d)
	fx.reg = reg
	args := func() map[string]any {
		return item("Parse dates", map[string]any{"images": []string{fakeImage(t, "shot.png", "x")}})
	}
	fx.refused(t, fx.checkin(), "create_targets", args(), "a check-in attaches no images")
	assert.Empty(t, storedFiles(t, store, fx.a))
	fx.applied(t, fx.ownerTurn(), "create_targets", args())
	assert.Len(t, storedFiles(t, store, fx.a), 1)
}

// TestWatchmanBoard_OwnerMoveAboveStands: the rollup of a check-in's write
// (PROJ-05) changes no target above it whose last move is the owner's; a
// target he did not move follows, and his own turn is not held.
func TestWatchmanBoard_OwnerMoveAboveStands(t *testing.T) {
	const msg = "which the owner moved last"
	under := func(fx *goalBoardFx, text string) int64 {
		return db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.task, Valid: true}, text)
	}
	t.Run("a leaf he started", func(t *testing.T) {
		fx := newGoalBoardFx(t)
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), "in_progress"))
		create := item("Parse dates", map[string]any{"parent_id": fx.task})
		fx.undone(t, fx.checkin(), "create_targets", create, msg)
		fx.applied(t, fx.ownerTurn(), "create_targets", create)
		assert.Equal(t, "todo", fx.target(t, fx.task).Status)
	})
	t.Run("a leaf he blocked", func(t *testing.T) {
		fx := newGoalBoardFx(t)
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), "blocked"))
		fx.exec(t, `UPDATE targets SET blocked_who = 'outside', blocked_step = 'Wait for the bank', blocked_why = 'the key', blocked_plan_line = 'plan 3' WHERE id = ?`, fx.task)
		block := func() (got string) {
			require.NoError(t, fx.d.QueryRow(`SELECT status || '|' || blocked_who || '|' || blocked_step || '|' || blocked_why || '|' || blocked_plan_line
				FROM targets WHERE id = ?`, fx.task).Scan(&got))
			return got
		}
		before := block()
		fx.undone(t, fx.checkin(), "create_targets", item("Parse dates", map[string]any{"parent_id": fx.task}), msg)
		assert.Equal(t, before, block())
	})
	t.Run("a parent he closed over an open child", func(t *testing.T) {
		fx := newGoalBoardFx(t)
		child := under(fx, "Parse dates")
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), "done"))
		fx.undone(t, fx.checkin(), "update_target", map[string]any{"target_id": child, "status": "blocked", "blocked": blockedStep}, msg)
		assert.Equal(t, "done", fx.target(t, fx.task).Status)
		fx.applied(t, fx.checkin(), "update_target", map[string]any{"target_id": child, "priority": "high"})
	})
	t.Run("two levels up", func(t *testing.T) {
		fx := newGoalBoardFx(t)
		child := under(fx, "Parse dates")
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.goal), "in_review"))
		fx.undone(t, fx.checkin(), "update_target", map[string]any{"target_id": child, "status": "blocked", "blocked": blockedStep},
			fmt.Sprintf("target #%d, %s", fx.goal, msg))
	})
	t.Run("not his", func(t *testing.T) {
		fx := newGoalBoardFx(t)
		child := under(fx, "Parse dates")
		fx.applied(t, fx.checkin(), "update_target", map[string]any{"target_id": child, "status": "blocked", "blocked": blockedStep})
		assert.Equal(t, "blocked", fx.target(t, fx.task).Status)
	})
}

// TestWatchmanUpdateTarget_MoveFinishesNothing: the last open child does not
// leave a parent, nor a closed one join an empty one, when that would close
// the parent; the check-in's move is refused before, the owner's by its
// result. A parent that was closed already is no news.
func TestWatchmanUpdateTarget_MoveFinishesNothing(t *testing.T) {
	for _, closed := range []string{"done", "dismissed"} {
		t.Run(closed, func(t *testing.T) {
			fx := newGoalBoardFx(t)
			under := sql.NullInt64{Int64: fx.task, Valid: true}
			first, last := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "First"), db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Last")
			require.NoError(t, fx.d.UpdateTargetStatus(int(first), closed))
			require.NotEqual(t, closed, fx.target(t, fx.task).Status)
			move := func(id int64) map[string]any { return map[string]any{"target_id": id, "parent_id": fx.other} }
			fx.refused(t, fx.checkin(), "update_target", move(last), "a check-in moves no target")
			fx.undone(t, fx.ownerTurn(), "update_target", move(last), fmt.Sprintf("would make target #%d %s", fx.task, closed))
			fx.undone(t, fx.ownerTurn(), "update_target", move(first), fmt.Sprintf("would make target #%d %s", fx.other, closed))

			require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), closed))
			fx.applied(t, fx.ownerTurn(), "update_target", move(last))
		})
	}
}

// TestWatchmanUpdateTarget_ClosedAndReopenedAboveRefused: a call that closes a
// parent and opens it again before it ends has closed it: the history would
// say done, and the parent's block would be gone.
func TestWatchmanUpdateTarget_ClosedAndReopenedAboveRefused(t *testing.T) {
	fx := newGoalBoardFx(t)
	db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.goal, Valid: true}, "Keeps the goal open")
	require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), "done"))
	require.NoError(t, fx.d.UpdateTargetStatus(int(fx.other), "blocked"))
	fx.exec(t, `UPDATE targets SET blocked_who = 'outside', blocked_step = 'Wait for the bank', blocked_why = 'the key' WHERE id = ?`, fx.other)
	fx.undone(t, fx.ownerTurn(), "update_target", map[string]any{"target_id": fx.task, "parent_id": fx.other, "status": "todo"},
		fmt.Sprintf("would make target #%d done", fx.other))
}

// TestWatchmanBoard_RefusalIsNoCard: a write refused as it ran does not wait
// on the owner, and no Retry runs it again: a Retry is not a check-in's, so it
// would pass what the check-in was refused.
func TestWatchmanBoard_RefusalIsNoCard(t *testing.T) {
	fx := newGoalBoardFx(t)
	require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), "in_progress"))
	rc, err := fx.call(fx.checkin(), "create_targets", item("Parse dates", map[string]any{"parent_id": fx.task}))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	before := fx.board(t)

	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE id = ? AND `+db.AwaitingOwnerClause(), rc.ActionID).Scan(&n))
	assert.Zero(t, n, "it does not wait on the owner")
	_, err = fx.reg.Apply(context.Background(), rc.ActionID)
	require.ErrorIs(t, err, ErrBadTransition)
	assert.Equal(t, before, fx.board(t))
}

// TestWatchmanBoard_OwnerColumnStands: the owner's drag to a column of the
// same status leaves no move in the history, so a check-in changes no status
// of a task that stands in a column, by its own write or by the rollup.
func TestWatchmanBoard_OwnerColumnStands(t *testing.T) {
	const msg = "stands in a column of the board"
	setup := func(t *testing.T, status, column string) (*goalBoardFx, func()) {
		fx := newGoalBoardFx(t)
		cols := seedColumns(t, fx.d, fx.a)
		fx.exec(t, `UPDATE targets SET status = ?, status_actor = 'agent' WHERE id = ?`, status, fx.task)
		fx.drag(t, fx.task, status, cols[column])
		return fx, func() {
			t.Helper()
			got, stored := targetColumn(t, fx.d, fx.task)
			assert.Equal(t, status, got)
			assert.Equal(t, cols[column], stored.Int64)
		}
	}
	t.Run("status", func(t *testing.T) {
		fx, stands := setup(t, "in_progress", "Code")
		todo := map[string]any{"target_id": fx.task, "status": "todo"}
		fx.refused(t, fx.checkin(), "update_target", todo, msg)
		fx.refused(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, "status": "blocked", "blocked": blockedStep}, msg)
		fx.applied(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, "priority": "high"})
		stands()
		fx.applied(t, fx.ownerTurn(), "update_target", todo)
	})
	t.Run("rollup", func(t *testing.T) {
		fx, stands := setup(t, "in_progress", "Code")
		create := item("Parse dates", map[string]any{"parent_id": fx.task})
		fx.undone(t, fx.checkin(), "create_targets", create, msg)
		stands()
		fx.applied(t, fx.ownerTurn(), "create_targets", create)
	})
	t.Run("rollup that keeps the status", func(t *testing.T) {
		fx, stands := setup(t, "todo", "Ready")
		fx.applied(t, fx.checkin(), "create_targets", item("Parse dates", map[string]any{"parent_id": fx.task}))
		stands()
	})
}

// TestWatchmanUpdateTarget_ParentsOldColumnIgnored: the board does not show
// the column a parent kept from when it was a leaf, so it holds no status.
func TestWatchmanUpdateTarget_ParentsOldColumnIgnored(t *testing.T) {
	fx := newGoalBoardFx(t)
	cols := seedColumns(t, fx.d, fx.a)
	child := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.task, Valid: true}, "Parse dates")
	fx.exec(t, `UPDATE targets SET status = 'in_progress', status_actor = 'agent' WHERE id = ?`, child)
	fx.exec(t, `UPDATE targets SET board_column_id = ? WHERE id = ?`, cols["Code"], fx.task)
	status, stored := targetColumn(t, fx.d, fx.task)
	require.Equal(t, "in_progress", status)
	require.Equal(t, cols["Code"], stored.Int64, "the column is still stored")
	fx.applied(t, fx.checkin(), "update_target", map[string]any{"target_id": fx.task, "status": "todo"})
	assert.Equal(t, "todo", fx.target(t, fx.task).Status)
}

// TestWatchmanUpdateTarget_ClosedStaysClosedAbove: a parent that was done
// already and follows the rollup to dismissed is not finished by the call.
func TestWatchmanUpdateTarget_ClosedStaysClosedAbove(t *testing.T) {
	fx := newGoalBoardFx(t)
	under := sql.NullInt64{Int64: fx.task, Valid: true}
	finished, dropped := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Finished"), db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Dropped")
	db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.other, Valid: true}, "Keeps the docs open")
	require.NoError(t, fx.d.UpdateTargetStatus(int(dropped), "dismissed"))
	require.NoError(t, fx.d.UpdateTargetStatus(int(finished), "done"))
	require.Equal(t, "done", fx.target(t, fx.task).Status)
	fx.applied(t, fx.ownerTurn(), "update_target", map[string]any{"target_id": finished, "parent_id": fx.other})
	assert.Equal(t, "dismissed", fx.target(t, fx.task).Status)
}

// TestWatchmanUpdateTarget_NoOpenTaskUnderDismissed: a dropped task moved under
// a finished one and opened by the same call would turn that parent from done
// to dismissed, which no later change derives again (PROJ-05), and stay open
// under it. The call is undone, whether or not the goal follows the parent; the
// move alone goes through.
func TestWatchmanUpdateTarget_NoOpenTaskUnderDismissed(t *testing.T) {
	for _, goal := range []string{"done", "in_progress"} {
		t.Run("goal "+goal, func(t *testing.T) {
			fx := newGoalBoardFx(t)
			if goal != "done" {
				db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.goal, Valid: true}, "Keeps the goal open")
			}
			parent, dropped := fx.other, fx.task
			require.NoError(t, fx.d.UpdateTargetStatus(int(parent), "done"))
			require.NoError(t, fx.d.UpdateTargetStatus(int(dropped), "dismissed"))
			require.Equal(t, goal, fx.target(t, fx.goal).Status)

			fx.undone(t, fx.ownerTurn(), "update_target", map[string]any{"target_id": dropped, "parent_id": parent, "status": "todo"},
				"dismissed over an open task")

			assert.Equal(t, goal, fx.target(t, fx.goal).Status)
			assert.Equal(t, "done", fx.target(t, parent).Status)
			got := fx.target(t, dropped)
			assert.Equal(t, "dismissed", got.Status)
			assert.Equal(t, fx.goal, got.ParentID.Int64)

			fx.applied(t, fx.ownerTurn(), "update_target", map[string]any{"target_id": dropped, "parent_id": parent})
			assert.Equal(t, "dismissed", fx.target(t, parent).Status)
		})
	}
}

// TestWatchmanUpdateTarget_HardLimitTextRefused: no text either tool writes may
// name an act that is the owner's.
func TestWatchmanUpdateTarget_HardLimitTextRefused(t *testing.T) {
	fx := newGoalBoardFx(t)
	b := fx.checkin()
	const bad = "git push --force to the branch"
	step := func(k string) map[string]any {
		s := map[string]any{"who": "owner", "step": "Sign in", "why": "needed"}
		s[k] = bad
		return map[string]any{"target_id": fx.task, "status": "blocked", "blocked": s}
	}
	for _, args := range []map[string]any{
		{"target_id": fx.task, "text": bad}, {"target_id": fx.task, "intent": bad}, step("step"), step("why"),
	} {
		fx.refused(t, b, "update_target", args, "hard limit: a force push; this is the owner's")
	}
	fx.refused(t, b, "create_targets", item(bad, nil), "hard limit")
	fx.refused(t, b, "create_targets", item("Extra", map[string]any{"intent": bad}), "hard limit")
	raw, err := json.Marshal(map[string]any{"target_id": fx.task, "priority": "high", "reason": bad})
	require.NoError(t, err)
	_, err = fx.reg.Propose(context.Background(), "update_target", raw, b)
	require.ErrorContains(t, err, "hard limit")
}

// TestWatchmanUpdateTarget_OwnerMoveStands: a check-in changes neither the
// status nor the block of a task whose last move is the owner's, and puts no
// block back that he took away; the words and the priority stay open to it,
// and the owner's own turn in the chat is not held.
func TestWatchmanUpdateTarget_OwnerMoveStands(t *testing.T) {
	fx := newGoalBoardFx(t)
	b := fx.checkin()
	block := map[string]any{"target_id": fx.task, "status": "blocked", "blocked": blockedStep}
	fx.applied(t, b, "update_target", block)
	require.NoError(t, fx.d.UpdateTargetStatus(int(fx.task), "todo"))
	const msg = "the owner moved target"
	fx.refused(t, b, "update_target", block, msg)
	fx.refused(t, b, "update_target", map[string]any{"target_id": fx.task, "status": "todo"}, msg)
	fx.applied(t, b, "update_target", map[string]any{"target_id": fx.task, "priority": "high"})

	// The owner frees a task and its session moves on: still no new block.
	fx.exec(t, `UPDATE targets SET status = 'in_progress', status_actor = 'agent' WHERE id = ?`, fx.task)
	fx.refused(t, b, "update_target", block, "the owner took the block off target")
	fx.applied(t, b, "update_target", map[string]any{"target_id": fx.task, "status": "todo"})

	require.NoError(t, fx.d.UpdateTargetStatus(int(fx.other), "done"))
	fx.refused(t, b, "create_targets", item("More docs", map[string]any{"parent_id": fx.other}), "is done")

	fx.applied(t, fx.ownerTurn(), "update_target", block)
}

// TestWatchmanBoard_ChangeDuringTheCall: what the owner does between the
// call's checks and its write wins: nothing is written, the row fails.
func TestWatchmanBoard_ChangeDuringTheCall(t *testing.T) {
	block := func(fx *goalBoardFx) (string, map[string]any) {
		return "update_target", map[string]any{"target_id": fx.task, "status": "blocked", "blocked": blockedStep}
	}
	reword := func(fx *goalBoardFx) (string, map[string]any) {
		return "update_target", map[string]any{"target_id": fx.task, "intent": "Dates"}
	}
	create := func(fx *goalBoardFx) (string, map[string]any) {
		return "create_targets", item("Extra", map[string]any{"parent_id": fx.task})
	}
	outside := func(fx *goalBoardFx) error {
		_, err := fx.d.Exec(`UPDATE targets SET parent_id = NULL WHERE id = ?`, fx.task)
		return err
	}
	drag := func(fx *goalBoardFx) error {
		cols := seedColumns(t, fx.d, fx.a)
		fx.drag(t, fx.task, "todo", cols["Ready"])
		return nil
	}
	for name, tc := range map[string]struct {
		call   func(fx *goalBoardFx) (string, map[string]any)
		change func(fx *goalBoardFx) error
		msg    string
	}{
		"the owner starts it":            {block, func(fx *goalBoardFx) error { return fx.d.UpdateTargetStatus(int(fx.task), "in_progress") }, "the owner moved target"},
		"the owner drags it, block":      {block, drag, "stands in a column of the board"},
		"the owner drags it, reword":     {reword, drag, "changed during this call; read it again"},
		"the owner takes it out, update": {reword, outside, "is not under this goal"},
		"the owner takes it out, create": {create, outside, "is not under this goal"},
		"taken back":                     {create, func(fx *goalBoardFx) error { _, err := fx.d.Exec(`DELETE FROM watchman_arming`); return err }, "is not handed to Watchman; report it"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalBoardFx(t)
			tool, args := tc.call(fx)
			b := fx.checkin()
			// The turn is asked last right before the write.
			asked, before := 0, ""
			b.TurnRunning = func() error {
				if asked++; asked == 3 {
					if err := tc.change(fx); err != nil {
						return err
					}
					before = fx.board(t)
				}
				return nil
			}
			rc, err := fx.call(b, tool, args)
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, tc.msg)
			fx.closed(t, rc)
			assert.Equal(t, before, fx.board(t))
		})
	}
	t.Run("the turn ends", func(t *testing.T) {
		for _, call := range []func(fx *goalBoardFx) (string, map[string]any){reword, create} {
			fx := newGoalBoardFx(t)
			tool, args := call(fx)
			before, asked, b := fx.board(t), 0, fx.checkin()
			b.TurnRunning = func() error {
				if asked++; asked == 3 {
					return errors.New("it was stopped")
				}
				return nil
			}
			rc, err := fx.call(b, tool, args)
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, "this check-in has ended")
			fx.closed(t, rc)
			assert.Equal(t, before, fx.board(t))
		}
	})
}

// TestWatchmanUpdateTarget_ReadAgainInTheWrite: the words the owner wrote
// after the call read the task are not written over.
func TestWatchmanUpdateTarget_ReadAgainInTheWrite(t *testing.T) {
	fx := newGoalBoardFx(t)
	read := fx.target(t, fx.task)
	fx.exec(t, `UPDATE targets SET text = 'Write the CSV parser' WHERE id = ?`, fx.task)
	b := fx.checkin()
	b.WorkbenchID, b.GoalTargetID = fx.a, fx.goal
	err := checkGoalUpdate(context.Background(), fx.d, b, read, sql.NullInt64{}, updateTargetArgs{TargetID: fx.task, Intent: "Dates"}, nil)
	require.ErrorContains(t, err, "changed during this call; read it again")
}

// TestCreateTargets_SessionSurfaceUnchanged: a workbench session and a chat
// that is no goal chat keep both tools as they were.
func TestCreateTargets_SessionSurfaceUnchanged(t *testing.T) {
	fx := newGoalBoardFx(t)
	out := mustApply(t, fx.reg, fx.a, "create_targets", `{"items":[{"text":"Top"},{"text":"Push to main","parent_id":`+
		fmt.Sprint(fx.aTarget)+`}],"reason":"plan"}`)
	assert.False(t, fx.target(t, createdIDs(t, out)[0]).ParentID.Valid)
	mustApply(t, fx.reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"parent_id":0,"reason":"r"}`, fx.task))
	mustApply(t, fx.reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"status":"done","reason":"r"}`, fx.aTarget))

	require.NoError(t, fx.reg.SetTrust("update_target", "main", TrustExecute))
	chat := Binding{Surface: "main", ConversationID: 1, WorkbenchIDFunc: func() (int64, error) { return fx.a, nil }}
	fx.applied(t, chat, "update_target", map[string]any{"target_id": fx.task, "status": "done"})
}
