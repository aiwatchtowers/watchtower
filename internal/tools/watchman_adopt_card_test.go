package tools

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// What happens to the card of a group's move between its filing and the
// owner's answer.

func (fx *adoptFx) put(t *testing.T, target, parent int64) {
	t.Helper()
	fx.exec(t, `UPDATE targets SET parent_id = NULLIF(?, 0) WHERE id = ?`, parent, target)
}

func (fx *adoptFx) under(t *testing.T, parent int64, title string) int64 {
	t.Helper()
	return db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: parent, Valid: parent != 0}, title)
}

func (fx *adoptFx) status(t *testing.T, id int64) string {
	t.Helper()
	return fx.target(t, id).Status
}

// underAParentItCloses puts the group beside a finished task under a parent
// that is the last open task of its own parent.
func (fx *adoptFx) underAParentItCloses(t *testing.T) (parent, above int64) {
	t.Helper()
	above = fx.under(t, 0, "Platform")
	parent = fx.under(t, above, "Infra")
	fx.put(t, fx.group, parent)
	fx.exec(t, `UPDATE targets SET status = 'done' WHERE id = ?`, fx.under(t, parent, "Finished"))
	return parent, above
}

// stays asserts that approving id moves nothing: the row fails with msg, closed.
func (fx *adoptFx) stays(t *testing.T, id int64, msg string) {
	t.Helper()
	board := fx.board(t)
	row := fx.approve(t, id)
	require.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, msg)
	assert.NotEmpty(t, row.DismissedAt, "it waits on nobody")
	assert.Equal(t, board, fx.board(t), "nothing written")
}

// TestWatchmanAdoptCard_NamesTheParentItCloses: the group is the last open task
// of its parent. The card says that the move closes the parent, and the owner's
// yes closes it; Watchman alone still finishes nothing.
func TestWatchmanAdoptCard_NamesTheParentItCloses(t *testing.T) {
	t.Run("the card, then the owner's yes", func(t *testing.T) {
		fx := newAdoptFx(t)
		parent, above := fx.underAParentItCloses(t)
		id, reason := fx.card(t, fx.startTurn(), fx.group)
		assert.Contains(t, reason, fmt.Sprintf(`The move also closes #%d "Infra" and #%d "Platform": no open task is left there.`, parent, above))
		row := fx.approve(t, id)
		require.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, fx.goal, fx.parent(t, fx.group))
		assert.Equal(t, "done", fx.status(t, parent))
		assert.Equal(t, "done", fx.status(t, above))
	})
	t.Run("a turn closes nothing by itself", func(t *testing.T) {
		fx := newAdoptFx(t)
		parent, above := fx.underAParentItCloses(t)
		a := updateTargetArgs{TargetID: fx.group, ParentID: &fx.goal, filedParent: &parent}
		board := fx.board(t)
		for _, b := range []Binding{fx.startTurn(), fx.ownerTurn()} {
			err := fx.d.WithTx(func(tx *sql.Tx) error {
				closable, err := adoptionMayClose(t.Context(), tx, b, a)
				require.NoError(t, err)
				return withGoalRollup(t.Context(), tx, b, fx.group, closable, func() error {
					return fx.d.MoveWorkbenchTargetTx(tx, fx.a, fx.group, sql.NullInt64{Int64: fx.goal, Valid: true})
				})
			})
			assert.ErrorContains(t, err, fmt.Sprintf("this would make target #%d done; Watchman cannot finish a task", above))
			assert.Equal(t, board, fx.board(t))
		}
	})
	t.Run("a parent with open tasks is not named", func(t *testing.T) {
		fx := newAdoptFx(t)
		parent, _ := fx.underAParentItCloses(t)
		fx.under(t, parent, "Open")
		_, reason := fx.card(t, fx.startTurn(), fx.group)
		assert.NotContains(t, reason, "closes")
	})
	t.Run("the goal itself is never closed by it", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.underAParentItCloses(t)
		fx.exec(t, `UPDATE targets SET status = 'done' WHERE id = ?`, fx.group) // closed over its open tasks
		id, _ := fx.card(t, fx.startTurn(), fx.group)
		fx.stays(t, id, fmt.Sprintf("this would make target #%d done; Watchman cannot finish a task", fx.goal))
	})
}

// TestWatchmanAdoptCard_HoldOutlivesTheList: a card that waits keeps new tasks
// out, and its yes moves the group, whatever other groups came since.
func TestWatchmanAdoptCard_HoldOutlivesTheList(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *adoptFx){
		"its parent became a group": func(t *testing.T, fx *adoptFx) { fx.bind(t, fx.session, fx.aTarget) },
		"it ranks fourth": func(t *testing.T, fx *adoptFx) {
			for i := range 3 {
				fx.bind(t, fx.session, fx.newGroup(t, fmt.Sprintf("Large %d", i), 5))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newAdoptFx(t)
			fx.under(t, fx.goal, "Own") // no group is clean
			fx.put(t, fx.group, fx.aTarget)
			id, _ := fx.card(t, fx.checkin(), fx.group)
			change(t, fx)
			for _, b := range []Binding{fx.startTurn(), fx.checkin()} {
				fx.refused(t, b, "update_target", fx.move(fx.group), "already waits for the owner")
			}
			fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.held(fx.group))
			row := fx.approve(t, id)
			require.Equal(t, "applied", row.Status, row.Error)
			assert.Equal(t, fx.goal, fx.parent(t, fx.group))
			fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
		})
	}
}

// TestWatchmanAdoptCard_TheOwnersMoveWins: the owner moved the target on the
// board after the card was filed, so his later yes moves nothing.
func TestWatchmanAdoptCard_TheOwnersMoveWins(t *testing.T) {
	t.Run("to another target", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.put(t, fx.group, fx.aTarget)
		fx.stays(t, id, fmt.Sprintf("group #%d was moved on the board after this was asked; it stays where it is", fx.group))
	})
	t.Run("under a task of the goal", func(t *testing.T) {
		fx := newAdoptFx(t)
		sub := fx.under(t, fx.goal, "Subtask")
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.put(t, fx.group, sub)
		fx.stays(t, id, "was moved on the board")
	})
	t.Run("with the parent, which went under the goal", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.put(t, fx.group, fx.aTarget)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.put(t, fx.aTarget, fx.goal)
		fx.stays(t, id, fmt.Sprintf("group #%d is under the goal already", fx.group))
	})
	t.Run("out of the goal, before a move inside it was approved", func(t *testing.T) {
		fx := newAdoptFx(t)
		require.NoError(t, fx.reg.SetTrust("update_target", SurfaceWatchman, TrustAsk))
		task := fx.under(t, fx.under(t, fx.goal, "Subtask"), "Deep")
		id, _ := fx.card(t, fx.ownerTurn(), task)
		fx.put(t, task, 0)
		fx.bind(t, fx.session, task)
		fx.stays(t, id, "was moved on the board")
	})
	t.Run("the model cannot name the old parent", func(t *testing.T) {
		fx := newAdoptFx(t)
		args := fx.move(fx.group)
		args[filedParentKey] = 0
		fx.refused(t, fx.ownerTurn(), "update_target", args, filedParentKey)
	})
}

// TestWatchmanAdoptCard_TheOwnersTurnSettlesIt: the owner asks in the chat for
// a move whose card waits. The group moves and the card closes in one
// transaction, or neither does.
func TestWatchmanAdoptCard_TheOwnersTurnSettlesIt(t *testing.T) {
	status := func(t *testing.T, fx *adoptFx, id int64) *db.AgentAction {
		t.Helper()
		row, err := fx.d.GetAgentAction(id)
		require.NoError(t, err)
		return row
	}
	t.Run("a clean group", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		var told []string
		fx.d.SetApprovalHook(func(ref string) {
			told = append(told, ref+" "+status(t, fx, id).Status)
		})
		fx.applied(t, fx.ownerTurn(), "update_target", fx.move(fx.group))
		assert.Equal(t, fx.goal, fx.parent(t, fx.group))
		row := status(t, fx, id)
		assert.Equal(t, "failed", row.Status)
		assert.NotEmpty(t, row.DismissedAt)
		assert.Equal(t, fmt.Sprintf("group #%d moved under the goal in another call; this card is closed", fx.group), row.Error)
		assert.Contains(t, told, db.ActionRef(id)+" failed", "the Inbox hears of it after the commit")
	})
	for name, trigger := range map[string]string{
		"the move fails":   `CREATE TRIGGER no_move BEFORE UPDATE OF parent_id ON targets BEGIN SELECT RAISE(ABORT, 'no'); END`,
		"the settle fails": `CREATE TRIGGER no_settle BEFORE UPDATE OF status ON agent_actions WHEN OLD.status = 'pending' BEGIN SELECT RAISE(ABORT, 'no'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			fx := newAdoptFx(t)
			id, _ := fx.card(t, fx.checkin(), fx.group)
			fx.exec(t, trigger)
			rc, err := fx.call(fx.ownerTurn(), "update_target", fx.move(fx.group))
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Zero(t, fx.parent(t, fx.group))
			assert.Equal(t, "pending", status(t, fx, id).Status, "the card still asks")
			fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.held(fx.group))
		})
	}
	t.Run("a card approved but not run yet finds the group moved", func(t *testing.T) {
		fx := newAdoptFx(t)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		ok, err := fx.reg.Approve(t.Context(), id, nil)
		require.NoError(t, err)
		require.True(t, ok)
		fx.applied(t, fx.ownerTurn(), "update_target", fx.move(fx.group))
		_, _ = fx.reg.Apply(t.Context(), id)
		row := status(t, fx, id)
		assert.Equal(t, "failed", row.Status)
		assert.NotEmpty(t, row.DismissedAt)
		assert.Contains(t, row.Error, "was moved on the board")
		assert.Equal(t, fx.goal, fx.parent(t, fx.group))
	})
	t.Run("one that is not clean waits for the card", func(t *testing.T) {
		fx := newAdoptFx(t)
		fx.agentSession(t, "foreign", fx.leaves[1])
		fx.card(t, fx.checkin(), fx.group)
		fx.refused(t, fx.ownerTurn(), "update_target", fx.move(fx.group), "already waits for the owner")
	})
	t.Run("a turn that would only ask files no second card", func(t *testing.T) {
		fx := newAdoptFx(t)
		require.NoError(t, fx.reg.SetTrust("update_target", SurfaceWatchman, TrustAsk))
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.refused(t, fx.ownerTurn(), "update_target", fx.move(fx.group), "already waits for the owner")
		// After his no he may be asked again, because he asked for it himself.
		fx.decline(t, id)
		second, _ := fx.card(t, fx.ownerTurn(), fx.group)
		row := fx.approve(t, second)
		assert.Equal(t, "applied", row.Status, row.Error)
	})
}
