package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// adoptFx is a goal handed to Watchman with no task of its own, and the group
// its session works on: a top-level target with three open tasks.
type adoptFx struct {
	*goalBoardFx
	session, group int64
	leaves         []int64
}

func newAdoptFx(t *testing.T) *adoptFx {
	t.Helper()
	fx := &adoptFx{goalBoardFx: newGoalBoardFx(t)}
	fx.exec(t, `DELETE FROM targets WHERE parent_id = ?`, fx.goal)
	fx.session = fx.agentSession(t, "in-goal", fx.goal)
	fx.group = fx.newGroup(t, "Export pipeline", 3)
	rows, err := fx.d.Query(`SELECT id FROM targets WHERE parent_id = ? ORDER BY id`, fx.group)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		fx.leaves = append(fx.leaves, id)
	}
	require.NoError(t, rows.Err())
	fx.bind(t, fx.session, fx.group)
	return fx
}

// agentSession is a session of the workbench on target (0 = none).
func (fx *adoptFx) agentSession(t *testing.T, name string, target int64) int64 {
	t.Helper()
	res, err := fx.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', ?, '/tmp/acme', ?, NULLIF(?, 0))`, fx.a, name, name, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (fx *adoptFx) bind(t *testing.T, session, target int64) {
	t.Helper()
	fx.exec(t, `INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
		VALUES (?, ?, '2026-12-10T10:00:00Z', '2026-12-10T10:00:00Z', '2026-12-10T10:00:00Z')`, session, target)
}

// newGroup is a top-level target with open tasks under it.
func (fx *adoptFx) newGroup(t *testing.T, title string, open int) int64 {
	t.Helper()
	id := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, title)
	for i := range open {
		db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: id, Valid: true}, fmt.Sprintf("%s %d", title, i+1))
	}
	return id
}

// startTurn is the binding of the goal's start turn.
func (fx *adoptFx) startTurn() Binding {
	b := fx.checkin()
	b.StartTurn = true
	return b
}

func (fx *adoptFx) move(target int64) map[string]any {
	return map[string]any{"target_id": target, "parent_id": fx.goal}
}

// card asserts the move of target is filed and nothing moved; it returns the
// row's id and the reason the card shows.
func (fx *adoptFx) card(t *testing.T, b Binding, target int64) (id int64, reason string) {
	t.Helper()
	board := fx.board(t)
	rc, err := fx.call(b, "update_target", fx.move(target))
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status, "%+v", rc)
	assert.Equal(t, board, fx.board(t), "a card moves nothing")
	row, err := fx.d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	return rc.ActionID, row.Reason
}

func (fx *adoptFx) parent(t *testing.T, id int64) int64 {
	t.Helper()
	return fx.target(t, id).ParentID.Int64
}

func (fx *adoptFx) approve(t *testing.T, id int64) *db.AgentAction {
	t.Helper()
	ok, err := fx.reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
	_, _ = fx.reg.Apply(context.Background(), id)
	row, err := fx.d.GetAgentAction(id)
	require.NoError(t, err)
	return row
}

func (fx *adoptFx) decline(t *testing.T, id int64) {
	t.Helper()
	ok, err := fx.reg.Reject(id)
	require.NoError(t, err)
	require.True(t, ok)
}

func (fx *adoptFx) held(group int64) string {
	return fmt.Sprintf("The tasks exist under #%d. Move that group first.", group)
}

// waits is held while the group's card has no answer.
func (fx *adoptFx) waits(group int64) string {
	return fmt.Sprintf("The tasks exist under #%d. The move of that group waits for the owner's answer; add no tasks until then.", group)
}

// TestWatchmanBoard_AdoptsACleanGroup: Watchman puts a group its goal's
// sessions work on under the goal, at once only when the group is clean and
// the turn is the start turn or the owner's; else on a card that says what it
// moves. Nothing else outside the goal moves.
func TestWatchmanBoard_AdoptsACleanGroup(t *testing.T) {
	for _, turn := range []string{"start", "owner"} {
		t.Run("the "+turn+" turn acts", func(t *testing.T) {
			fx := newAdoptFx(t)
			b := fx.ownerTurn()
			if turn == "start" {
				b = fx.startTurn()
			}
			fx.applied(t, b, "update_target", fx.move(fx.group))
			assert.Equal(t, fx.goal, fx.parent(t, fx.group))
			assert.Equal(t, fx.group, fx.parent(t, fx.leaves[0]), "the tasks come with their group")
		})
	}

	t.Run("a later check-in files a card", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, reason := fx.card(t, fx.checkin(), fx.group)
		assert.Equal(t, fmt.Sprintf(`Move group #%d "Export pipeline" with 3 open tasks under goal #%d. the check-in found it`, fx.group, fx.goal), reason)
		fx.refused(t, fx.checkin(), "update_target", fx.move(fx.group), "already waits for the owner")
		row := fx.approve(t, id)
		assert.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, fx.goal, fx.parent(t, fx.group))
	})

	unclean := map[string]func(*testing.T, *adoptFx){
		"with a parent": func(t *testing.T, fx *adoptFx) {
			db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.aTarget, Valid: true}, "Stays")
			fx.exec(t, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.aTarget, fx.group)
		},
		"with a foreign session": func(t *testing.T, fx *adoptFx) { fx.agentSession(t, "foreign", fx.leaves[1]) },
		"with another goal": func(t *testing.T, fx *adoptFx) {
			fx.exec(t, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-10T09:00:00Z', 'desktop')`, fx.leaves[1])
		},
	}
	for name, change := range unclean {
		t.Run("a group "+name+" is a card in any turn", func(t *testing.T) {
			fx := newAdoptFx(t)
			change(t, fx)
			id, _ := fx.card(t, fx.startTurn(), fx.group)
			fx.decline(t, id)
			fx.refused(t, fx.ownerTurn(), "update_target", fx.move(fx.group), "The owner can move it on the board")
			fx.refused(t, fx.checkin(), "update_target", fx.move(fx.group), "the owner keeps group")
		})
	}
	t.Run("an approved card moves a group that is not clean", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.agentSession(t, "foreign", fx.leaves[1])
		id, _ := fx.card(t, fx.ownerTurn(), fx.group)
		row := fx.approve(t, id)
		assert.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, fx.goal, fx.parent(t, fx.group))
	})

	t.Run("a target that is no such group is refused", func(t *testing.T) {
		fx := newAdoptFx(t)
		for _, b := range []Binding{fx.startTurn(), fx.ownerTurn(), fx.checkin()} {
			fx.refused(t, b, "update_target", fx.move(fx.aTarget), fmt.Sprintf("target #%d is not under this goal", fx.aTarget))
			fx.refused(t, b, "update_target", fx.move(fx.leaves[0]), fmt.Sprintf("target #%d is not under this goal", fx.leaves[0]))
		}
	})
	t.Run("a group past the three named is refused", func(t *testing.T) {
		fx := newAdoptFx(t)
		var last int64
		for i := range 3 {
			last = fx.newGroup(t, fmt.Sprintf("Small %d", i), 1)
			fx.bind(t, fx.session, last)
		}
		fx.refused(t, fx.ownerTurn(), "update_target", fx.move(last), "is not in tasks_elsewhere")
	})
	t.Run("the group moves with no other field and no owner's act", func(t *testing.T) {
		fx := newAdoptFx(t)
		more := fx.move(fx.group)
		more["priority"] = "high"
		fx.refused(t, fx.ownerTurn(), "update_target", more, "no other field")
		raw, err := json.Marshal(map[string]any{"target_id": fx.group, "parent_id": fx.goal, "reason": "then force push the branch"})
		require.NoError(t, err)
		_, err = fx.reg.Propose(context.Background(), "update_target", raw, fx.ownerTurn())
		assert.ErrorContains(t, err, "hard limit")
	})
	t.Run("a title that names an owner's act still moves", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.exec(t, `UPDATE targets SET text = 'Stop the force push to main' WHERE id = ?`, fx.group)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		row := fx.approve(t, id)
		assert.Equal(t, "applied", row.Status, row.Error)
	})

	t.Run("a rerun is refused", func(t *testing.T) {
		for _, turn := range []func(*adoptFx) Binding{(*adoptFx).startTurn, func(fx *adoptFx) Binding { return fx.ownerTurn() }} {
			fx := newAdoptFx(t)
			fx.applied(t, turn(fx), "update_target", fx.move(fx.group))
			fx.refused(t, turn(fx), "update_target", fx.move(fx.group), fmt.Sprintf("target #%d is already under the goal", fx.group))
		}
	})
	t.Run("out of the goal stays refused", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.applied(t, fx.ownerTurn(), "update_target", fx.move(fx.group))
		fx.refused(t, fx.ownerTurn(), "update_target", map[string]any{"target_id": fx.group, "parent_id": 0}, "stays under this goal")
	})
}

// TestWatchmanBoard_AdoptionRace: what the owner did to the group between the
// call and its write wins, and leaves no card.
func TestWatchmanBoard_AdoptionRace(t *testing.T) {
	between := func(t *testing.T, fx *adoptFx, b Binding, change func()) (Receipt, error) {
		t.Helper()
		// The third ask is right before the write's transaction, after every read.
		calls := 0
		b.TurnRunning = func() error {
			if calls++; calls == 3 {
				change()
			}
			return nil
		}
		return fx.call(b, "update_target", fx.move(fx.group))
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *adoptFx)
		msg    string
	}{
		"moved": {func(t *testing.T, fx *adoptFx) {
			fx.exec(t, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.aTarget, fx.group)
		}, "was moved on the board"},
		"another session came": {func(t *testing.T, fx *adoptFx) { fx.agentSession(t, "foreign", fx.leaves[0]) }, "changed during this call"},
		"no longer the goal's": {func(t *testing.T, fx *adoptFx) {
			fx.exec(t, `DELETE FROM terminal_session_targets WHERE session_id = ?`, fx.session)
		}, "is not under this goal"},
		"deleted": {func(t *testing.T, fx *adoptFx) {
			fx.exec(t, `DELETE FROM targets WHERE parent_id = ?`, fx.group)
			fx.exec(t, `DELETE FROM targets WHERE id = ?`, fx.group)
		}, "is no longer on the board"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newAdoptFx(t)
			var board string
			rc, err := between(t, fx, fx.startTurn(), func() {
				tc.change(t, fx)
				board = fx.board(t)
			})
			require.NotEmpty(t, board, "the change ran")
			assert.Equal(t, board, fx.board(t), "the owner's change stands")
			require.NoError(t, err, "the row exists by then, so its result carries the refusal")
			require.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, tc.msg)
			fx.closed(t, rc)
		})
	}

	t.Run("an approved card finds the group gone from the goal's sessions", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.exec(t, `DELETE FROM terminal_session_targets WHERE session_id = ?`, fx.session)
		row := fx.approve(t, id)
		assert.Equal(t, "failed", row.Status)
		assert.NotEmpty(t, row.DismissedAt, "no error card for the owner")
		assert.Zero(t, fx.parent(t, fx.group))
	})
}

// TestWatchmanBoard_FailedAdoptionBecomesACard: a move the status rollup
// refuses in the start turn (the owner moved the goal last) is not tried again
// by Watchman alone: the next call asks the owner, whose word it is.
func TestWatchmanBoard_FailedAdoptionBecomesACard(t *testing.T) {
	fx := newAdoptFx(t)
	fx.exec(t, `UPDATE targets SET status = 'in_progress' WHERE id = ?`, fx.leaves[0])
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		return fx.d.UpdateTargetStatusAsTx(tx, int(fx.goal), "in_review", db.ActorOwner)
	}))
	fx.undone(t, fx.startTurn(), "update_target", fx.move(fx.group), "which the owner moved last")
	fx.refused(t, fx.startTurn(), "create_targets", item("Extra", nil), fx.held(fx.group))
	id, _ := fx.card(t, fx.startTurn(), fx.group)
	row := fx.approve(t, id)
	assert.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, fx.goal, fx.parent(t, fx.group))
}

// TestWatchmanBoard_NoNewTasksWhileAGroupIsElsewhere: Watchman's own turn adds
// no task while a group can still come under the goal, and the wait always
// ends: with the move, the owner's no, or the card filed. The owner's turn
// never waits.
func TestWatchmanBoard_NoNewTasksWhileAGroupIsElsewhere(t *testing.T) {
	create := func() map[string]any { return item("Extra", nil) }

	t.Run("a clean group", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.refused(t, fx.startTurn(), "create_targets", create(), fx.held(fx.group))
		fx.refused(t, fx.checkin(), "create_targets", create(), fx.held(fx.group))
		fx.applied(t, fx.startTurn(), "update_target", fx.move(fx.group))
		fx.applied(t, fx.startTurn(), "create_targets", create())
	})
	t.Run("a pending card, then the owner's no", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.refused(t, fx.startTurn(), "create_targets", create(), fx.waits(fx.group))
		fx.refused(t, fx.checkin(), "create_targets", create(), fx.waits(fx.group))
		fx.decline(t, id)
		fx.applied(t, fx.checkin(), "create_targets", create())
		fx.refused(t, fx.startTurn(), "update_target", fx.move(fx.group), "the owner keeps group")
	})
	t.Run("a pending card, then the owner's yes", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.approve(t, id)
		fx.applied(t, fx.checkin(), "create_targets", create())
	})
	t.Run("a group that needs a card holds only the turn that files it", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.agentSession(t, "foreign", fx.leaves[1])
		fx.applied(t, fx.checkin(), "create_targets", create())
		fx.refused(t, fx.startTurn(), "create_targets", create(), fx.held(fx.group))
		fx.card(t, fx.startTurn(), fx.group)
		fx.refused(t, fx.startTurn(), "create_targets", create(), fx.waits(fx.group))
	})
	t.Run("the owner's turn", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.applied(t, fx.ownerTurn(), "create_targets", create())
		fx.card(t, fx.checkin(), fx.group)
		fx.applied(t, fx.ownerTurn(), "create_targets", create())
	})
	t.Run("the goal has tasks of its own: the card carries both counts", func(t *testing.T) {
		fx := newAdoptFx(t)
		under := sql.NullInt64{Int64: fx.goal, Valid: true}
		db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Own one")
		db.SeedTestWorkbenchTarget(t, fx.d, fx.a, under, "Own two")
		_, reason := fx.card(t, fx.startTurn(), fx.group)
		assert.Contains(t, reason, "The goal already has 2 tasks of its own; the group has 3. Check for doubles before you approve.")
		fx.refused(t, fx.checkin(), "create_targets", create(), fx.waits(fx.group))
	})
	t.Run("another surface", func(t *testing.T) {
		fx := newAdoptFx(t)
		b := fx.checkin()
		b.Surface = "workbench"
		assert.NoError(t, checkGoalCreate(context.Background(), fx.d, b, createTargetsArgs{}))
	})
}

// TestWatchmanBoard_AdoptionReadFails: a read that fails refuses the move and
// the new tasks; neither goes through unchecked.
func TestWatchmanBoard_AdoptionReadFails(t *testing.T) {
	fx := newAdoptFx(t)
	b, err := fx.startTurn().live()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	move := updateTargetArgs{TargetID: fx.group, ParentID: &fx.goal}
	assert.ErrorIs(t, checkNoGroupWaits(ctx, fx.d, b), context.Canceled)
	assert.ErrorIs(t, checkAdoptsNow(ctx, fx.d, b, move), context.Canceled)
	raw, err := json.Marshal(move)
	require.NoError(t, err)
	move.filed = &filedGroup{}
	assert.ErrorIs(t, groupStands(ctx, fx.d, b, move), context.Canceled)
	_, _, err = tryAdoption(ctx, fx.d, b, fx.group)
	assert.ErrorIs(t, err, context.Canceled)
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		_, err := settleAdoptionCards(ctx, fx.d, tx, b, move)
		assert.ErrorIs(t, err, context.Canceled)
		return nil
	}))
	_, err = normalizeAdoption(ctx, fx.d, raw, b)
	assert.ErrorIs(t, err, context.Canceled)
	_, err = adoptionAsks(ctx, fx.d, raw, b)
	assert.ErrorIs(t, err, context.Canceled, "an error is a card (resolveTrust)")
}
