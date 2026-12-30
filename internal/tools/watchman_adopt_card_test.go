package tools

import (
	"database/sql"
	"fmt"
	"maps"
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
		a := updateTargetArgs{TargetID: fx.group, ParentID: &fx.goal, filed: &filedGroup{Parent: parent, Above: []int64{parent, above}, Closes: []int64{parent, above}}}
		board := fx.board(t)
		for _, b := range []Binding{fx.startTurn(), fx.ownerTurn()} {
			err := fx.d.WithTx(func(tx *sql.Tx) error {
				return withGoalRollup(t.Context(), tx, b, fx.group, adoptionMayClose(b, a), func() error {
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
		id, _ := fx.card(t, fx.startTurn(), fx.group)
		fx.exec(t, `UPDATE targets SET status = 'done' WHERE id = ?`, fx.group) // closed over its open tasks
		fx.stays(t, id, fmt.Sprintf("this would make target #%d done; Watchman cannot finish a task", fx.goal))
	})
	for name, parented := range map[string]bool{"a top-level group": false, "a group with a parent": true} {
		t.Run("no card asks for a move that closes the goal: "+name, func(t *testing.T) {
			fx := newAdoptFx(t)
			if parented {
				fx.underAParentItCloses(t)
			}
			fx.exec(t, `UPDATE targets SET status = 'done' WHERE id = ?`, fx.group)
			for _, b := range []Binding{fx.startTurn(), fx.checkin(), fx.ownerTurn()} {
				fx.refused(t, b, "update_target", fx.move(fx.group),
					fmt.Sprintf("group #%d is marked done over its open tasks, so its move would close the goal", fx.group))
			}
			fx.under(t, fx.goal, "Own") // the goal stays open
			fx.card(t, fx.checkin(), fx.group)
		})
	}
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
			fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.waits(fx.group))
			row := fx.approve(t, id)
			require.Equal(t, "applied", row.Status, row.Error)
			assert.Equal(t, fx.goal, fx.parent(t, fx.group))
			fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
		})
	}
}

// TestWatchmanAdoptCard_TheOnlyBoundTaskIsSplit: a session on one task of the
// group splits it, so that task is the session's group from now on. The card
// asks for its parent, which still has the work inside.
func TestWatchmanAdoptCard_TheOnlyBoundTaskIsSplit(t *testing.T) {
	split := func(t *testing.T) (fx *adoptFx, id int64) {
		t.Helper()
		fx = newAdoptFx(t)
		fx.exec(t, `DELETE FROM terminal_session_targets`)
		fx.bind(t, fx.session, fx.leaves[0])
		id, _ = fx.card(t, fx.checkin(), fx.group)
		fx.under(t, fx.leaves[0], "Part")
		return fx, id
	}
	t.Run("the yes", func(t *testing.T) {
		fx, id := split(t)
		fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.waits(fx.group))
		fx.refused(t, fx.checkin(), "update_target", fx.move(fx.group), "already waits for the owner")
		row := fx.approve(t, id)
		require.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, fx.goal, fx.parent(t, fx.group))
		fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
	})
	t.Run("the no", func(t *testing.T) {
		fx, id := split(t)
		fx.decline(t, id)
		fx.refused(t, fx.checkin(), "update_target", fx.move(fx.group), "is not in tasks_elsewhere")
		fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
	})
	t.Run("the session left", func(t *testing.T) {
		fx, id := split(t)
		fx.exec(t, `DELETE FROM terminal_session_targets`)
		fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
		fx.stays(t, id, "it is no group in tasks_elsewhere")
	})
}

// TestWatchmanAdoptCard_ClosesOnlyWhatItNamed: after the card was filed the
// board changed, so the move would close one target more. The yes to the old
// card moves nothing, new tasks still wait, and a new card names the target.
func TestWatchmanAdoptCard_ClosesOnlyWhatItNamed(t *testing.T) {
	fx := newAdoptFx(t)
	above := fx.under(t, 0, "Platform")
	parent := fx.under(t, above, "Infra")
	fx.under(t, above, "Stays open")
	sibling := fx.under(t, parent, "Sibling")
	fx.put(t, fx.group, parent)
	fx.under(t, fx.goal, "Own") // the hold is the card's, not a clean group's
	first, reason := fx.card(t, fx.checkin(), fx.group)
	require.NotContains(t, reason, "closes")
	fx.exec(t, `UPDATE targets SET status = 'done' WHERE id = ?`, sibling)

	fx.stays(t, first, "the board changed since this card was filed")
	assert.NotEqual(t, "done", fx.status(t, parent))
	for _, b := range []Binding{fx.startTurn(), fx.checkin()} {
		fx.refused(t, b, "create_targets", item("Extra", nil), fx.held(fx.group))
	}
	second, reason := fx.card(t, fx.checkin(), fx.group)
	assert.Contains(t, reason, fmt.Sprintf(`The move also closes #%d "Infra": no open task is left there.`, parent))
	fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.waits(fx.group))
	row := fx.approve(t, second)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, fx.goal, fx.parent(t, fx.group))
	assert.Equal(t, "done", fx.status(t, parent))
	fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))

	t.Run("the group is not named any more", func(t *testing.T) {
		fx := newAdoptFx(t)
		parent := fx.under(t, 0, "Infra")
		sibling := fx.under(t, parent, "Sibling")
		fx.put(t, fx.group, parent)
		fx.exec(t, `DELETE FROM terminal_session_targets`)
		fx.bind(t, fx.session, fx.leaves[0])
		first, _ := fx.card(t, fx.checkin(), fx.group)
		fx.under(t, fx.leaves[0], "Part")
		fx.exec(t, `UPDATE targets SET status = 'done' WHERE id = ?`, sibling)
		fx.stays(t, first, "the board changed since this card was filed")
		fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.held(fx.group))
		second, _ := fx.card(t, fx.checkin(), fx.group)
		fx.decline(t, second)
		fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
	})
}

// TestWatchmanAdoptCard_AnOrdinaryEditIsNoMove: a card that edits a task inside
// the goal and names the goal as its parent asks for no group. When the owner
// takes the task out, that card holds no new tasks and no move closes it.
func TestWatchmanAdoptCard_AnOrdinaryEditIsNoMove(t *testing.T) {
	fx := newAdoptFx(t)
	fx.put(t, fx.group, fx.under(t, fx.goal, "Subtask"))
	require.NoError(t, fx.reg.SetTrust("update_target", SurfaceWatchman, TrustAsk))
	args := fx.move(fx.group)
	args["text"] = "Renamed"
	edit, err := fx.call(fx.ownerTurn(), "update_target", args)
	require.NoError(t, err)
	require.Equal(t, "pending", edit.Status)
	require.NoError(t, fx.reg.SetTrust("update_target", SurfaceWatchman, TrustExecute))
	fx.put(t, fx.group, 0)

	fx.agentSession(t, "foreign", fx.leaves[1]) // not clean: only a card would hold
	fx.applied(t, fx.checkin(), "create_targets", item("Extra", nil))
	id, _ := fx.card(t, fx.checkin(), fx.group)
	row := fx.approve(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	still, err := fx.d.GetAgentAction(edit.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "pending", still.Status, "its rename still asks")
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
	t.Run("with the parent, to another branch", func(t *testing.T) {
		fx := newAdoptFx(t)
		infra := fx.under(t, 0, "Infra")
		fx.put(t, fx.group, infra)
		id, _ := fx.card(t, fx.checkin(), fx.group)
		fx.put(t, infra, fx.under(t, 0, "Next quarter"))
		fx.stays(t, id, "was moved on the board")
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
		for key, v := range map[string]any{filedParentKey: 0, filedAboveKey: []int64{}, filedClosesKey: []int64{fx.goal}} {
			args := maps.Clone(args)
			args[key] = v
			fx.refused(t, fx.ownerTurn(), "update_target", args, key)
		}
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
		"the move fails":   `CREATE TRIGGER no_move BEFORE UPDATE OF parent_id ON targets WHEN EXISTS (SELECT 1 FROM agent_actions WHERE status = 'executing') BEGIN SELECT RAISE(ABORT, 'no'); END`,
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
			fx.refused(t, fx.checkin(), "create_targets", item("Extra", nil), fx.waits(fx.group))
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
