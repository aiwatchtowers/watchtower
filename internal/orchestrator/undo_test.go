package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// undo runs Undo as the tower command does.
func (fx *toolFx) undo(action int64) (UndoResult, error) {
	fx.t.Helper()
	return Undo(context.Background(), fx.d, fx.fake.deps(), fx.wb, action)
}

func (fx *toolFx) undoneAt(action int64) string {
	fx.t.Helper()
	u, ok := fx.undoJSON(action)
	require.True(fx.t, ok)
	return u.UndoneAt
}

func (fx *toolFx) applied(tool string, args map[string]any) int64 {
	fx.t.Helper()
	rc, err := fx.call(tool, args)
	require.NoError(fx.t, err, tool)
	require.Equal(fx.t, "applied", rc.Status, "%s: %s", tool, rc.Error)
	return rc.ActionID
}

func (fx *toolFx) goal(target int64) watchmangoal.Goal {
	fx.t.Helper()
	g, err := watchmangoal.Get(context.Background(), fx.d, target)
	require.NoError(fx.t, err)
	return g
}

func (fx *toolFx) ownerGoal(target int64, goal string, criteria ...string) {
	fx.t.Helper()
	g, err := watchmangoal.Get(context.Background(), fx.d, target)
	if !errors.Is(err, sql.ErrNoRows) {
		require.NoError(fx.t, err)
	}
	_, err = watchmangoal.Set(context.Background(), fx.d, watchmangoal.SetRequest{TargetID: target, Goal: goal,
		Criteria: criteria, By: "owner_ui", Revision: g.Revision})
	require.NoError(fx.t, err)
}

func (fx *toolFx) ownerTakeBack(session int64) {
	fx.t.Helper()
	hd := fx.fake.deps().HandOver
	hd.DB = fx.d
	_, err := watchmangoal.TakeBack(context.Background(), hd, session, "owner_ui")
	require.NoError(fx.t, err)
}

func (fx *toolFx) instruction(field string) string {
	fx.t.Helper()
	text, err := readInstruction(context.Background(), fx.d, fx.wb, field)
	require.NoError(fx.t, err)
	return text
}

func (fx *toolFx) place(target int64) place {
	fx.t.Helper()
	p, err := readPlace(context.Background(), fx.d, target)
	require.NoError(fx.t, err)
	return p
}

// TestOrchestratorUndo_ChangedSinceRefused: a state the owner changed after
// the action is not undone and nothing is written; undone_at stays NULL. A
// limit has no other change than its removal (already removed, below).
func TestOrchestratorUndo_ChangedSinceRefused(t *testing.T) {
	fx := newToolFx(t)
	ctx := context.Background()
	fx.ready("off")
	fx.setSetting("auto_merge", "all")
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	s2 := newSession(t, fx.d, fx.wb, "web", target)
	fx.ownerGoal(target, "The billing page ships", "the billing tests pass")

	cases := []struct {
		name   string
		act    func() int64
		change func()
		check  func()
		text   string
	}{
		{"setting", func() int64 {
			return fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
		}, func() { fx.setSetting("auto_merge", "off") },
			func() { assert.Equal(t, "off", fx.setting("auto_merge")) }, "Changed since · undo not applied"},
		{"move", func() int64 {
			return fx.applied("move_target", map[string]any{"target_id": target, "status": "in_review"})
		}, func() {
			_, err := fx.d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, target)
			require.NoError(t, err)
		}, func() { assert.Equal(t, "done", fx.place(target).Status) }, "changed after — not undone"},
		{"instructions", func() int64 {
			return fx.applied("set_instructions", map[string]any{"field": "procedure", "text": "1. Spec"})
		}, func() {
			_, err := fx.d.Exec(`UPDATE projects SET target_procedure = 'mine' WHERE id = ?`, fx.wb)
			require.NoError(t, err)
		}, func() { assert.Equal(t, "mine", fx.instruction("procedure")) }, "changed after — not undone"},
		{"board", func() int64 {
			return fx.applied("set_board_columns", map[string]any{"columns": []map[string]any{{"status": "todo", "title": "Backlog"}}})
		}, func() {
			_, err := fx.d.ReplaceBoardColumns(fx.wb, db.BoardColumns{Columns: []db.BoardColumn{{Status: "todo", Title: "Mine"}}, Hidden: []string{}})
			require.NoError(t, err)
		}, func() {
			cols, err := fx.d.GetBoardColumns(fx.wb)
			require.NoError(t, err)
			require.Len(t, cols.Columns, 1)
			assert.Equal(t, "Mine", cols.Columns[0].Title)
		}, "changed after — not undone"},
		{"project goal", func() int64 {
			return fx.applied("set_project_goal", map[string]any{"text": "Ship billing"})
		}, func() {
			tx, err := fx.d.Begin()
			require.NoError(t, err)
			require.NoError(t, db.SetWatchmanInstructionTx(tx, "workbench", fx.wb, "mine"))
			require.NoError(t, tx.Commit())
		}, func() {
			text, err := db.WatchmanInstructionText(fx.d, "workbench", fx.wb)
			require.NoError(t, err)
			assert.Equal(t, "mine", text)
		}, "changed after — not undone"},
		{"hand over", func() int64 { return fx.applied("hand_over", map[string]any{"session_id": s}) },
			func() {
				fx.ownerTakeBack(s)
				arm(t, fx.d, "session", s)
			}, func() { assert.True(t, fx.armed(s)) }, "changed after — not undone"},
		{"take back", func() int64 {
			arm(t, fx.d, "session", s2)
			return fx.applied("take_back", map[string]any{"session_id": s2})
		}, func() {
			arm(t, fx.d, "session", s2)
			fx.fake.now = func() time.Time { return time.Now().Add(time.Second) }
			fx.ownerTakeBack(s2)
			fx.fake.now = nil
		}, func() { assert.False(t, fx.armed(s2)) }, "changed after — not undone"},
		{"goal", func() int64 {
			return fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Invoices render", "criteria": []string{"a PDF opens"}})
		}, func() { fx.ownerGoal(target, "Mine", "my criterion") },
			func() { assert.Equal(t, "Mine", fx.goal(target).Goal) }, "changed after — not undone"},
	}
	for _, c := range cases {
		id := c.act()
		c.change()
		res, err := fx.undo(id)
		require.NoError(t, err, c.name)
		assert.Equal(t, UndoResult{Text: c.text}, res, c.name)
		assert.Empty(t, fx.undoneAt(id), c.name)
		c.check()
	}
	_ = ctx
}

// TestOrchestratorUndo_TwoAtOnce: two undos of one action at once write once.
func TestOrchestratorUndo_TwoAtOnce(t *testing.T) {
	fx := newToolFx(t)
	fx.setSetting("auto_merge", "all")
	id := fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "off"})
	results := make([]UndoResult, 2)
	var wg sync.WaitGroup
	deps := fx.fake.deps()
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := Undo(context.Background(), fx.d, deps, fx.wb, id)
			assert.NoError(t, err)
			results[i] = res
		}()
	}
	wg.Wait()
	assert.ElementsMatch(t, []UndoResult{{Applied: true, Text: "Undone"}, {Text: "already undone"}}, results)
	assert.Equal(t, "all", fx.setting("auto_merge"))

	s := newSession(t, fx.d, fx.wb, "billing", 0)
	fx.ready("off")
	id = fx.applied("hand_over", map[string]any{"session_id": s, "goal": "Ship", "criteria": []string{"tests pass"}})
	res, err := fx.undo(id)
	require.NoError(t, err)
	assert.True(t, res.Applied)
	res, err = fx.undo(id)
	require.NoError(t, err)
	assert.Equal(t, UndoResult{Text: "already undone"}, res)
}

// nonTx are the four undos that run a self-committing function, with how
// each is set up, reverted by the owner, and read back.
type nonTxCase struct {
	tool    string
	act     func(fx *toolFx) int64
	revert  func(fx *toolFx) // the owner's own revert
	undone  func(fx *toolFx) bool
	already string
}

func nonTxCases(t *testing.T) []nonTxCase {
	return []nonTxCase{
		{"hand_over", func(fx *toolFx) int64 {
			s := newSession(t, fx.d, fx.wb, "billing", 0)
			fx.ready("off")
			return fx.applied("hand_over", map[string]any{"session_id": s, "goal": "Ship", "criteria": []string{"tests pass"}})
		}, func(fx *toolFx) { fx.ownerTakeBack(lastSession(fx)) },
			func(fx *toolFx) bool { return !fx.armed(lastSession(fx)) }, "already back as it was"},
		{"take_back", func(fx *toolFx) int64 {
			s := newSession(t, fx.d, fx.wb, "billing", 0)
			arm(t, fx.d, "session", s)
			return fx.applied("take_back", map[string]any{"session_id": s})
		}, func(fx *toolFx) { arm(t, fx.d, "session", lastSession(fx)) },
			func(fx *toolFx) bool { return fx.armed(lastSession(fx)) }, "already back as it was"},
		{"set_goal", func(fx *toolFx) int64 {
			target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
			fx.ownerGoal(target, "Ship billing", "tests pass")
			return fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Invoices render", "criteria": []string{"a PDF opens"}})
		}, func(fx *toolFx) { fx.ownerGoal(lastTarget(fx), "Ship billing", "tests pass") },
			func(fx *toolFx) bool { return fx.goal(lastTarget(fx)).Goal == "Ship billing" }, "already back as it was"},
		{"add_hard_limit", func(fx *toolFx) int64 {
			return fx.applied("add_hard_limit", map[string]any{"kind": "command", "pattern": "git push --force"})
		}, func(fx *toolFx) {
			l := fx.limits()
			require.Len(t, l, 1)
			_, err := watchmanact.RemoveOwnerLimit(context.Background(), fx.fake.workspace, fx.d, l[0].ID)
			require.NoError(t, err)
		}, func(fx *toolFx) bool { return len(fx.limits()) == 0 }, "already removed"},
	}
}

func lastSession(fx *toolFx) int64 {
	return int64(fx.count(`SELECT MAX(id) FROM terminal_sessions`))
}

func lastTarget(fx *toolFx) int64 {
	return int64(fx.count(`SELECT MAX(id) FROM targets`))
}

// TestOrchestratorUndo_CrashMidwayCanBeRepeated: a crash before the function
// leaves undone_at NULL and the repeat undoes; a crash after it leaves the
// state back and the repeat only claims, with the "already" text the
// owner's own revert gets too.
func TestOrchestratorUndo_CrashMidwayCanBeRepeated(t *testing.T) {
	for _, c := range nonTxCases(t) {
		t.Run(c.tool, func(t *testing.T) {
			fx := newToolFx(t)
			id := c.act(fx)
			crashAt(t, "undo.before")
			_, err := fx.undo(id)
			require.Error(t, err)
			assert.Empty(t, fx.undoneAt(id))
			assert.False(t, c.undone(fx))
			faultAt = nil
			res, err := fx.undo(id)
			require.NoError(t, err)
			assert.Equal(t, UndoResult{Applied: true, Text: "Undone"}, res)
			assert.True(t, c.undone(fx))
			assert.NotEmpty(t, fx.undoneAt(id))

			fx = newToolFx(t)
			id = c.act(fx)
			crashAt(t, "undo.after")
			_, err = fx.undo(id)
			require.Error(t, err)
			assert.True(t, c.undone(fx), "the function committed")
			assert.Empty(t, fx.undoneAt(id))
			faultAt = nil
			res, err = fx.undo(id)
			require.NoError(t, err)
			assert.Equal(t, UndoResult{Text: c.already}, res)
			assert.NotEmpty(t, fx.undoneAt(id))

			fx = newToolFx(t)
			id = c.act(fx)
			c.revert(fx)
			res, err = fx.undo(id)
			require.NoError(t, err)
			assert.Equal(t, UndoResult{Text: c.already}, res, "the owner's revert reads the same")
			assert.NotEmpty(t, fx.undoneAt(id))
		})
	}
}

// TestOrchestratorUndo_TakeBackTooLate: an undo at the keep's end restores
// the arming; past it — also when the wait for the apply lock used the time
// up — nothing is written and the session stays taken back.
func TestOrchestratorUndo_TakeBackTooLate(t *testing.T) {
	fx := newToolFx(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	clock := base
	fx.fake.now = func() time.Time { return clock }
	takeBack := func() int64 {
		s := newSession(t, fx.d, fx.wb, "billing", 0)
		arm(t, fx.d, "session", s)
		clock = base
		return fx.applied("take_back", map[string]any{"session_id": s})
	}

	id := takeBack()
	clock = base.Add(db.WatchmanTakebackKeep)
	res, err := fx.undo(id)
	require.NoError(t, err)
	assert.Equal(t, UndoResult{Applied: true, Text: "Undone"}, res)
	assert.True(t, fx.armed(lastSession(fx)))

	id = takeBack()
	clock = base.Add(db.WatchmanTakebackKeep + time.Second)
	res, err = fx.undo(id)
	require.NoError(t, err)
	assert.Equal(t, UndoResult{Text: "Too late to undo. Hand the session over again."}, res)
	assert.False(t, fx.armed(lastSession(fx)))
	assert.Empty(t, fx.undoneAt(id))

	// In time when asked; the wait for the lock used the time up.
	id = takeBack()
	clock = base.Add(10 * time.Second)
	fx.fake.beforeWrite = func() error {
		clock = base.Add(db.WatchmanTakebackKeep + time.Second)
		return nil
	}
	rc, err := fx.call("undo", map[string]any{"action_id": id})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, Refusal{Code: RefusedUndo, Line: "Too late to undo. Hand the session over again."}, refusalOf(t, rc))
	assert.False(t, fx.armed(lastSession(fx)))
	assert.Empty(t, fx.undoneAt(id))
}

// TestOrchestratorUndo_OwnerHandedOverAgain: the owner hands the session
// over again between the undo's compare and its take-back: refused, the
// owner's arming stays.
func TestOrchestratorUndo_OwnerHandedOverAgain(t *testing.T) {
	fx := newToolFx(t)
	fx.ready("off")
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	id := fx.applied("hand_over", map[string]any{"session_id": s, "goal": "Ship", "criteria": []string{"tests pass"}})
	fx.fake.beforeWrite = func() error {
		fx.fake.beforeWrite = nil
		fx.ownerTakeBack(s)
		exec(t, fx.d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, ?, 'desktop')`,
			s, "2026-12-10T09:00:00Z")
		return nil
	}
	rc, err := fx.call("undo", map[string]any{"action_id": id})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, Refusal{Code: RefusedUndo, Line: "changed after — not undone"}, refusalOf(t, rc))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ? AND armed_by = 'desktop'`, s))
	assert.Empty(t, fx.undoneAt(id))
}

// TestOrchestratorUndo_OtherConversation: another chat's action, and an
// action of another project, is not found.
func TestOrchestratorUndo_OtherConversation(t *testing.T) {
	fx := newToolFx(t)
	id := fx.applied("set_project_goal", map[string]any{"text": "Ship billing"})
	other := exec(t, fx.d, `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 0, 0)`)
	_, err := fx.d.Exec(`UPDATE agent_actions SET conversation_id = ? WHERE id = ?`, other, id)
	require.NoError(t, err)
	_, err = fx.call("undo", map[string]any{"action_id": id})
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("there is no undoable action #%d in this project", id))

	wb2 := newWorkbench(t, fx.d)
	_, err = fx.d.Exec(`UPDATE agent_actions SET conversation_id = ?, context_id = ? WHERE id = ?`, fx.conv, fmt.Sprint(wb2), id)
	require.NoError(t, err)
	_, err = fx.call("undo", map[string]any{"action_id": id})
	require.Error(t, err)
	_, err = fx.undo(id)
	require.Error(t, err)
	text, err := db.WatchmanInstructionText(fx.d, "workbench", fx.wb)
	require.NoError(t, err)
	assert.Equal(t, "Ship billing", text)
}

// TestOrchestratorUndo_LooseningFromChatNeedsConfirm: undoing a tightening
// loosens, so the chat's undo waits for the owner's Confirm.
func TestOrchestratorUndo_LooseningFromChatNeedsConfirm(t *testing.T) {
	fx := newToolFx(t)
	fx.setSetting("auto_merge", "all")
	id := fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
	rc, err := fx.call("undo", map[string]any{"action_id": id})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))
	// The pending undo carries the change it makes, under the Confirm hash: a
	// phone shows it after the undone row left its record window.
	var args string
	require.NoError(t, fx.d.QueryRow(`SELECT args_json FROM agent_actions WHERE id = ?`, rc.ActionID).Scan(&args))
	assert.JSONEq(t, fmt.Sprintf(`{"action_id":%d,"reason":%q,"setting":{"key":"auto_merge","from":"umbrella","value":"all"}}`, id, reasonOfArgs(t, args)), args)
	row := fx.approve(rc.ActionID)
	assert.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, "all", fx.setting("auto_merge"))

	// Undoing a loosening tightens: at once.
	fx.setSetting("auto_merge", "off")
	id = fx.approve(func() int64 {
		rc, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
		require.NoError(t, err)
		return rc.ActionID
	}()).ID
	rc, err = fx.call("undo", map[string]any{"action_id": id})
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, "off", fx.setting("auto_merge"))
}

// TestOrchestratorUndo_CrashBeforeUndoRowKeepsChange: a crash after a
// self-committing write and before its undo row keeps the change; the row is
// settled interrupted, the feed names where to revert by hand, and there is
// no undo.
func TestOrchestratorUndo_CrashBeforeUndoRowKeepsChange(t *testing.T) {
	places := map[string]string{
		"hand_over":      "the session's Watchman switch",
		"take_back":      "the session's Watchman switch",
		"set_goal":       "the target's goal",
		"add_hard_limit": "Project setup → Watchman → Limits",
	}
	for _, c := range nonTxCases(t) {
		t.Run(c.tool, func(t *testing.T) {
			fx := newToolFx(t)
			id := c.act(fx)
			_, err := fx.d.Exec(`DELETE FROM orchestrator_undo WHERE action_id = ?`, id)
			require.NoError(t, err)
			_, err = fx.d.Exec(`UPDATE agent_actions SET status = 'executing', result_json = '' WHERE id = ?`, id)
			require.NoError(t, err)
			n, err := SettleInterrupted(context.Background(), fx.d, filepath.Dir(fx.file))
			require.NoError(t, err)
			assert.Equal(t, 1, n)
			assert.False(t, c.undone(fx), "the change stays")
			row := fx.action(id)
			assert.Equal(t, "failed", row.Status)
			assert.Equal(t, InterruptedReason, row.Error)

			entries, err := Feed(context.Background(), fx.d, fx.wb, time.Time{})
			require.NoError(t, err)
			var line string
			for _, e := range entries {
				if e.Action != nil && e.Action.ActionID == id {
					line = e.Action.Interrupted
				}
			}
			assert.Contains(t, line, places[c.tool])
			_, err = fx.undo(id)
			require.Error(t, err)
		})
	}
}

var _ = json.Marshal

// TestOrchestratorUndo_BoardColumnReplacedPutsCardsBack: a chat edit that
// deletes the newest column (whose cards drop to the status's first
// column) and adds another never gives the new column the deleted one's
// id, so its undo brings the column back with its cards.
func TestOrchestratorUndo_BoardColumnReplacedPutsCardsBack(t *testing.T) {
	fx := newToolFx(t)
	_, err := fx.d.ReplaceBoardColumns(fx.wb, db.BoardColumns{Columns: []db.BoardColumn{
		{Status: "todo", Title: "Backlog"}, {Status: "todo", Title: "Ready"}}})
	require.NoError(t, err)
	cols, err := fx.d.GetBoardColumns(fx.wb)
	require.NoError(t, err)
	ready := cols.Columns[1].ID
	card := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	exec(t, fx.d, `UPDATE targets SET board_column_id = ? WHERE id = ?`, ready, card)

	id := fx.applied("set_board_columns", map[string]any{"columns": []map[string]any{
		{"id": cols.Columns[0].ID, "status": "todo", "title": "Backlog"},
		{"status": "in_review", "title": "Checks"}}})
	after, err := fx.d.GetBoardColumns(fx.wb)
	require.NoError(t, err)
	for _, c := range after.Columns {
		assert.NotEqual(t, ready, c.ID, "the deleted column's id is not reused")
	}
	res, err := fx.undo(id)
	require.NoError(t, err)
	require.True(t, res.Applied, res.Text)
	var col int64
	require.NoError(t, fx.d.QueryRow(`SELECT COALESCE(board_column_id, 0) FROM targets WHERE id = ?`, card).Scan(&col))
	assert.Equal(t, ready, col, "the card is back in Ready")
}

// TestOrchestratorTools_BoardDescriptionDiff: an edit of a column's
// description (or nothing but its status' layout) names what changed, not
// "Backlog → Backlog".
func TestOrchestratorTools_BoardDescriptionDiff(t *testing.T) {
	fx := newToolFx(t)
	_, err := fx.d.ReplaceBoardColumns(fx.wb, db.BoardColumns{Columns: []db.BoardColumn{{Status: "todo", Title: "Backlog"}}})
	require.NoError(t, err)
	cols, err := fx.d.GetBoardColumns(fx.wb)
	require.NoError(t, err)
	rc, err := fx.call("set_board_columns", map[string]any{"columns": []map[string]any{
		{"id": cols.Columns[0].ID, "status": "todo", "title": "Backlog", "description": "Ideas the owner has not approved"}}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, "Board columns: Backlog's description: Ideas the owner has not approved", setupOf(t, rc).Diff)
}

// TestOrchestratorTools_ProjectGoalChecked: the project goal is checked as
// a Watchman instruction (no NUL, size) before it is stored.
func TestOrchestratorTools_ProjectGoalChecked(t *testing.T) {
	fx := newToolFx(t)
	_, err := fx.call("set_project_goal", map[string]any{"text": "ship\x00it"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NUL")
	_, err = fx.call("set_project_goal", map[string]any{"text": strings.Repeat("x", db.WatchmanInstructionMaxBytes+1)})
	require.Error(t, err)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE tool = 'set_project_goal'`))
	id := fx.applied("set_project_goal", map[string]any{"text": ""})
	assert.NotZero(t, id, "empty still clears")
}

// TestOrchestratorUndo_FirstGoalCleared: the undo of a target's first goal
// takes the goal and its criteria away while it is still at the revision
// the action left; a second undo answers already undone.
func TestOrchestratorUndo_FirstGoalCleared(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
	res, err := fx.undo(id)
	require.NoError(t, err)
	assert.True(t, res.Applied, res.Text)
	_, err = watchmangoal.Get(context.Background(), fx.d, target)
	require.ErrorIs(t, err, sql.ErrNoRows, "no goal again")
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_criteria WHERE target_id = ?`, target))
}

// TestOrchestratorUndo_FirstGoalClearRemovesItsFiles: the undo of a first
// goal deletes the goal's chat and names it to ChatsGone after its commit,
// so cmd removes the chat's file folder at once (#3014 F1). An undo that
// writes nothing (the goal changed since) names none.
func TestOrchestratorUndo_FirstGoalClearRemovesItsFiles(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
	var conv int64
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = watchmangoal.ConversationFor(tx, target)
		return err
	}))

	res, err := fx.undo(id)
	require.NoError(t, err)
	require.True(t, res.Applied, res.Text)
	assert.Equal(t, [][]int64{{conv}}, fx.fake.chatsGone)
	assert.Equal(t, []bool{false}, fx.fake.goneLive, "named after the commit")

	other := newTarget(t, fx.d, fx.wb, "feature/refunds", "todo")
	changed := fx.applied("set_goal", map[string]any{"target_id": other, "goal": "Ship refunds", "criteria": []string{"tests pass"}})
	fx.ownerGoal(other, "Ship refunds v2", "tests pass")
	res, err = fx.undo(changed)
	require.NoError(t, err)
	require.False(t, res.Applied)
	assert.Len(t, fx.fake.chatsGone, 1, "a refused undo names no chat")
}

// TestOrchestratorUndo_FirstGoalChangedKept: an owner edit after the
// action's first goal keeps that goal; the undo answers changed since.
func TestOrchestratorUndo_FirstGoalChangedKept(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
	fx.ownerGoal(target, "Ship billing v2", "tests pass")
	res, err := fx.undo(id)
	require.NoError(t, err)
	assert.False(t, res.Applied)
	assert.Equal(t, "Ship billing v2", fx.goal(target).Goal)
}

// TestOrchestratorUndo_GoalTargetMovedRefused: a target moved to another
// workbench between the undo's read and its write is not written.
func TestOrchestratorUndo_GoalTargetMovedRefused(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	fx.ownerGoal(target, "Ship billing", "tests pass")
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing fast", "criteria": []string{"tests pass"}})
	other, err := fx.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	fx.fake.beforeWrite = func() error {
		_, err := fx.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, target)
		return err
	}
	_, err = fx.undo(id)
	require.Error(t, err)
	assert.Equal(t, "Ship billing fast", fx.goal(target).Goal, "nothing written")
	assert.Empty(t, fx.undoneAt(id))
}

// TestOrchestratorUndo_ClearedGoalKeepsRevisions: a goal set again after
// the undo cleared the first one carries on the revision sequence, so an
// editor or judge holding the cleared goal's revision is stale.
func TestOrchestratorUndo_ClearedGoalKeepsRevisions(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
	cleared := fx.goal(target).Revision
	res, err := fx.undo(id)
	require.NoError(t, err)
	require.True(t, res.Applied, res.Text)
	fx.ownerGoal(target, "Ship billing v2", "tests pass")
	assert.Greater(t, fx.goal(target).Revision, cleared)
	_, err = watchmangoal.Set(context.Background(), fx.d, watchmangoal.SetRequest{TargetID: target, Goal: "stale",
		Criteria: []string{"x"}, By: "owner_ui", Revision: cleared})
	require.ErrorIs(t, err, watchmangoal.ErrStale)
}

// TestOrchestratorUndo_FirstGoalArmedRefused: a first goal whose target, or
// a session on it, was handed to the Watchman after the action is not
// taken away: the hand-over would run without a goal.
func TestOrchestratorUndo_FirstGoalArmedRefused(t *testing.T) {
	for _, scope := range []string{"target", "session"} {
		t.Run(scope, func(t *testing.T) {
			fx := newToolFx(t)
			target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
			ref := target
			if scope == "session" {
				ref = newSession(t, fx.d, fx.wb, "billing", target)
			}
			id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
			_, err := fx.d.ArmWatchman(db.WatchmanArming{Scope: scope, RefID: ref, ArmedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), ArmedBy: "desktop"})
			require.NoError(t, err)
			res, err := fx.undo(id)
			require.NoError(t, err)
			assert.False(t, res.Applied)
			assert.Contains(t, res.Text, "Watchman")
			named := fmt.Sprintf("#%d is with", target)
			if scope == "session" {
				named = fmt.Sprintf("session #%d is with", ref)
			}
			assert.Contains(t, res.Text, named, "names what to take back")
			assert.Equal(t, "Ship billing", fx.goal(target).Goal)
			assert.Empty(t, fx.undoneAt(id))
		})
	}
}

// TestOrchestratorUndo_BoardColumnIDTakenRefused: a deleted column whose id
// another workbench's new column took is refused by name, not with a raw
// PRIMARY KEY error, and nothing is written.
func TestOrchestratorUndo_BoardColumnIDTakenRefused(t *testing.T) {
	fx := newToolFx(t)
	_, err := fx.d.ReplaceBoardColumns(fx.wb, db.BoardColumns{Columns: []db.BoardColumn{
		{Status: "todo", Title: "Backlog"}, {Status: "todo", Title: "Ready"}}})
	require.NoError(t, err)
	cols, err := fx.d.GetBoardColumns(fx.wb)
	require.NoError(t, err)
	ready := cols.Columns[1].ID
	id := fx.applied("set_board_columns", map[string]any{"columns": []map[string]any{
		{"id": cols.Columns[0].ID, "status": "todo", "title": "Backlog"}}})
	other, err := fx.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	_, err = fx.d.ReplaceBoardColumns(other, db.BoardColumns{Columns: []db.BoardColumn{{Status: "todo", Title: "Inbox"}}})
	require.NoError(t, err)
	require.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM workbench_board_columns WHERE id = ? AND project_id = ?`, ready, other),
		"the scenario: the other board took the id")
	_, err = fx.undo(id)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "UNIQUE")
	assert.Contains(t, err.Error(), "another board")
	assert.Empty(t, fx.undoneAt(id))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM workbench_board_columns WHERE project_id = ?`, fx.wb))
}

// TestOrchestratorUndo_FirstGoalFinishedArmingIgnored: an arming row left
// by a finished session with nothing left for the twin (one upkeep prunes,
// PruneWatchmanArming) does not hold the goal.
func TestOrchestratorUndo_FirstGoalFinishedArmingIgnored(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
	_, err := fx.d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: s, ArmedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), ArmedBy: "desktop"})
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-10T09:05:00Z' WHERE id = ?`, s)
	require.NoError(t, err)
	res, err := fx.undo(id)
	require.NoError(t, err)
	assert.True(t, res.Applied, res.Text)
}

// TestOrchestratorUndo_FirstGoalFinishedWithWorkRefused: a finished session
// armed directly whose hand-over is still queued, or whose merge is still
// open, keeps its arming row (PruneWatchmanArming keeps it: the twin still
// decides there, and records the outcome in the goal's chat), so the goal
// stays.
func TestOrchestratorUndo_FirstGoalFinishedWithWorkRefused(t *testing.T) {
	for _, kind := range []string{"handover", "merge"} {
		t.Run(kind, func(t *testing.T) {
			fx := newToolFx(t)
			target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
			s := newSession(t, fx.d, fx.wb, "billing", target)
			id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
			_, err := fx.d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: s, ArmedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), ArmedBy: "desktop"})
			require.NoError(t, err)
			if kind == "merge" {
				mergeItem(t, fx, s, target)
			} else {
				handoverItem(t, fx, s, newTarget(t, fx.d, fx.wb, "feature/billing-ui", "todo"), "open", "queued", "")
			}
			_, err = fx.d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-10T09:05:00Z' WHERE id = ?`, s)
			require.NoError(t, err)
			res, err := fx.undo(id)
			require.NoError(t, err)
			assert.False(t, res.Applied)
			assert.Contains(t, res.Text, fmt.Sprintf("session #%d is with", s))
			assert.Equal(t, "Ship billing", fx.goal(target).Goal)
			assert.Empty(t, fx.undoneAt(id))
			n, err := fx.d.PruneWatchmanArming()
			require.NoError(t, err)
			assert.Zero(t, n, "the scenario: upkeep keeps the row too")
		})
	}
}

// TestOrchestratorUndo_FirstGoalFinishedHeldHandoverIgnored: a finished
// session whose only work left is a hand-over still held for a finish it
// can no longer pass (queued, or deciding under a lease) does not hold the
// goal: upkeep closes the held hand-over (CloseStaleWatchmanHandovers, or
// its worker) before it prunes the arming row.
func TestOrchestratorUndo_FirstGoalFinishedHeldHandoverIgnored(t *testing.T) {
	for _, state := range []string{"queued", "deciding"} {
		t.Run(state, func(t *testing.T) {
			fx := newToolFx(t)
			target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
			s := newSession(t, fx.d, fx.wb, "billing", target)
			id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
			arm(t, fx.d, "session", s)
			item, _ := handoverItem(t, fx, s, newTarget(t, fx.d, fx.wb, "feature/billing-ui", "todo"), "open", state, db.WatchmanHandoverHeld)
			exec(t, fx.d, `UPDATE watchman_items SET lease_until = '2026-12-10T09:10:00Z' WHERE id = ? AND state = 'deciding'`, item)
			exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T09:05:00Z' WHERE id = ?`, s)
			res, err := fx.undo(id)
			require.NoError(t, err)
			assert.True(t, res.Applied, res.Text)
			assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals WHERE target_id = ?`, target))
			closed, err := fx.d.CloseStaleWatchmanHandovers(time.Date(2026, 12, 10, 9, 15, 0, 0, time.UTC))
			require.NoError(t, err)
			assert.Equal(t, int64(1), closed, "the scenario: upkeep closes the held hand-over")
			pruned, err := fx.d.PruneWatchmanArming()
			require.NoError(t, err)
			assert.Equal(t, int64(1), pruned, "the scenario: then it prunes the arming row")
		})
	}
}

// TestOrchestratorUndo_FirstGoalHandOverRaceIsChanged: a hand-over that
// rewrites the goal and arms the target between the undo's read and its
// write is "changed since", not "take it back first".
func TestOrchestratorUndo_FirstGoalHandOverRaceIsChanged(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	id := fx.applied("set_goal", map[string]any{"target_id": target, "goal": "Ship billing", "criteria": []string{"tests pass"}})
	fx.fake.beforeWrite = func() error {
		fx.fake.beforeWrite = nil
		fx.ownerGoal(target, "Ship billing v2", "tests pass")
		_, err := fx.d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), ArmedBy: "desktop"})
		return err
	}
	res, err := fx.undo(id)
	require.NoError(t, err)
	assert.False(t, res.Applied)
	assert.Equal(t, undoChangedText, res.Text)
	assert.Equal(t, "Ship billing v2", fx.goal(target).Goal)
}

// TestOrchestratorUndo_FirstGoalArmingQueryUsesIndexes: the first-goal
// undo's arming read runs inside the write transaction, so it reads the
// target's sessions and each one's items by index and never scans the
// whole watchman_items history (or every session).
func TestOrchestratorUndo_FirstGoalArmingQueryUsesIndexes(t *testing.T) {
	fx := newToolFx(t)
	rows, err := fx.d.Query(`EXPLAIN QUERY PLAN `+goalArmingQuery, 1, 1, db.WatchmanStartPending, db.WatchmanStartClaimed)
	require.NoError(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	joined := strings.Join(plan, "\n")
	assert.Contains(t, joined, "idx_watchman_items_session", joined)
	assert.Contains(t, joined, "idx_terminal_sessions_target", joined)
	for _, line := range plan {
		assert.NotRegexp(t, `^SCAN (wi|watchman_items|s|terminal_sessions)\b`, line, joined)
		if strings.HasPrefix(line, "SEARCH wi ") {
			assert.Contains(t, line, "idx_watchman_items_session (session_id=?", joined)
		}
	}
}

func reasonOfArgs(t *testing.T, args string) string {
	t.Helper()
	var a struct {
		Reason string `json:"reason"`
	}
	require.NoError(t, json.Unmarshal([]byte(args), &a))
	return a.Reason
}

// TestOrchestratorUndo_NormalizeRefusesUnreadRow: an undo whose row cannot be
// read is refused at proposal, so no pending undo is saved without the
// setting change a phone must show.
func TestOrchestratorUndo_NormalizeRefusesUnreadRow(t *testing.T) {
	fx := newToolFx(t)
	raw := json.RawMessage(`{"action_id":999,"reason":"back"}`)
	_, err := undoTool(fx.fake.deps()).NormalizeBound(context.Background(), fx.d, raw, tools.Binding{WorkbenchID: fx.wb})
	require.Error(t, err)
}

// TestOrchestratorUndo_SettingNotInSchema: the setting the tower fills in is
// not part of the model's input schema.
func TestOrchestratorUndo_SettingNotInSchema(t *testing.T) {
	fx := newToolFx(t)
	schema := undoTool(fx.fake.deps()).InputSchema
	assert.Contains(t, schema.Properties, "action_id")
	assert.NotContains(t, schema.Properties, "setting")
}
