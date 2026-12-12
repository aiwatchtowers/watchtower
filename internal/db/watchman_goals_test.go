package db

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plantGoal writes target id's goal with one criterion and its event.
func plantGoal(t *testing.T, d *DB, target int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'ship it', '2026-12-10T09:00:00Z', 'owner_ui')`, target)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO watchman_criteria (target_id, pos, text) VALUES (?, 0, 'tests pass')`, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, by) VALUES (?, ?, '2026-12-10T09:00:00Z', 'open', 'owner_edit')`, target, id)
	require.NoError(t, err)
}

func TestMigration00224_UpDown(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, wb, "board item")
	plantGoal(t, d, target)
	_, err := d.Exec(`INSERT INTO watchman_takebacks (session_id, scope, ref_id, armed_by, taken_at) VALUES (1, 'session', 1, 'cli', 'x')`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE watchman_goals SET updated_by = 'cli'`)
	require.Error(t, err, "an unknown writer is refused")

	const tables = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'
		AND name IN ('watchman_goals','watchman_criteria','watchman_criterion_events','watchman_takebacks')`
	const chatIndex = `SELECT COUNT(*) FROM sqlite_master WHERE name = 'idx_chat_conversations_watchman_goal'`
	const chatTrigger = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'targets_watchman_chat_ad'`
	assert.Equal(t, 4, countRows(t, d, tables))
	assert.Equal(t, 1, countRows(t, d, chatIndex))
	assert.Equal(t, 1, countRows(t, d, chatTrigger))
	require.NoError(t, gooseDownTo(d.DB, "migrations", 223))
	assert.Zero(t, countRows(t, d, tables))
	assert.Zero(t, countRows(t, d, chatIndex))
	assert.Zero(t, countRows(t, d, chatTrigger), "the down drops the chat trigger")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM targets WHERE id = ?`, target), "the target stays")
	require.NoError(t, gooseUpTo(d.DB, "migrations", 224))
	assert.Equal(t, 4, countRows(t, d, tables))
	assert.Equal(t, 1, countRows(t, d, chatTrigger))
}

func TestGoalCascadeOnTargetDelete(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	gone := insertWorkbenchTargetRow(t, d, wb, "gone")
	kept := insertWorkbenchTargetRow(t, d, wb, "kept")
	plantGoal(t, d, gone)
	plantGoal(t, d, kept)
	require.NoError(t, d.DeleteTarget(int(gone)))
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_goals WHERE target_id = ?`, gone))
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_criteria WHERE target_id = ?`, gone))
	// The events carry no FK: the upkeep's prune takes them, and only them.
	n, err := d.PruneWatchmanCriterionEvents()
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_criterion_events WHERE target_id = ?`, kept))
}

// TestWatchmanChatTriggerUsesItsIndex: every deleted target runs the
// trigger, so its DELETE (read from the schema; OLD.id bound) looks the chat
// up by the partial index and never scans chat_conversations.
func TestWatchmanChatTriggerUsesItsIndex(t *testing.T) {
	d := openTestDB(t)
	var trigger string
	require.NoError(t, d.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'targets_watchman_chat_ad'`).Scan(&trigger))
	_, body, ok := strings.Cut(trigger, "BEGIN")
	require.True(t, ok)
	stmt, _, ok := strings.Cut(body, ";")
	require.True(t, ok)
	require.Contains(t, stmt, "DELETE FROM chat_conversations")
	require.Equal(t, 1, strings.Count(stmt, "OLD.id"))

	var id, parent, unused int
	var detail string
	require.NoError(t, d.QueryRow(`EXPLAIN QUERY PLAN `+strings.Replace(stmt, "OLD.id", "?", 1), 7).Scan(&id, &parent, &unused, &detail))
	assert.Contains(t, detail, "SEARCH chat_conversations USING")
	assert.Contains(t, detail, "INDEX idx_chat_conversations_watchman_goal (context_id=?)")
}

func TestPruneWatchmanTakebacks(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for id, age := range map[int64]time.Duration{1: WatchmanTakebackKeep, 2: WatchmanTakebackKeep + time.Nanosecond} {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return SaveWatchmanTakebackTx(tx, id, WatchmanTakeback{Scope: "session", RefID: id, ArmedBy: "cli", TakenAt: now.Add(-age)})
		}))
	}
	n, err := d.PruneWatchmanTakebacks(now)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_takebacks WHERE session_id = 1`))
}

// plantGoalChat writes target's Watchman chat with one message and one
// queued draft.
func plantGoalChat(t *testing.T, d *DB, target int64) int64 {
	t.Helper()
	conv := insertChatConversation(t, d, WatchmanGoalContextType, fmt.Sprint(target))
	insertChatMessage(t, d, conv, "user", "how is it going", 1)
	_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'next', 1)`,
		fmt.Sprintf("watchman_goal.%d.%d", target, conv))
	require.NoError(t, err)
	return conv
}

func goalChatRows(t *testing.T, d *DB, target, conv int64) (conversations, messages, drafts int) {
	t.Helper()
	return countRows(t, d, `SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, conv),
		countRows(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv),
		countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, fmt.Sprintf("watchman_goal.%d.%d", target, conv))
}

// TestWatchmanGoalChat_GoesWithItsTarget: the chat, its messages and its
// draft go with the target; another target's, and another kind of chat with
// the same context id, stay.
func TestWatchmanGoalChat_GoesWithItsTarget(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	gone := insertWorkbenchTargetRow(t, d, wb, "gone")
	kept := gone
	for kept != gone*10 { // ids 1 and 10: a bare prefix of the draft key would take both
		kept = insertWorkbenchTargetRow(t, d, wb, "kept")
	}
	goneConv, keptConv := plantGoalChat(t, d, gone), plantGoalChat(t, d, kept)
	other := insertChatConversation(t, d, "target", fmt.Sprint(gone))

	require.NoError(t, d.DeleteTarget(int(gone)))
	c, m, q := goalChatRows(t, d, gone, goneConv)
	assert.Equal(t, [3]int{0, 0, 0}, [3]int{c, m, q})
	c, m, q = goalChatRows(t, d, kept, keptConv)
	assert.Equal(t, [3]int{1, 1, 1}, [3]int{c, m, q})
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, other))
}

// TestWatchmanGoalChat_GoesWithItsWorkbench: a workbench delete cascades to
// the targets, so to their chats, and names the chats to its caller, which
// removes their work folders.
func TestWatchmanGoalChat_GoesWithItsWorkbench(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	gone := insertWorkbenchTargetRow(t, d, wb, "gone")
	kept := insertWorkbenchTargetRow(t, d, other, "kept")
	goneConv, keptConv := plantGoalChat(t, d, gone), plantGoalChat(t, d, kept)

	chats, err := d.DeleteWorkbenchChats(wb)
	require.NoError(t, err)
	assert.Equal(t, []int64{goneConv}, chats)
	c, m, q := goalChatRows(t, d, gone, goneConv)
	assert.Equal(t, [3]int{0, 0, 0}, [3]int{c, m, q})
	c, m, q = goalChatRows(t, d, kept, keptConv)
	assert.Equal(t, [3]int{1, 1, 1}, [3]int{c, m, q})
}

// TestWatchmanGoalSessionsTx: the live armed sessions on the target or
// under it, by their own row or through a target; no others.
func TestWatchmanGoalSessionsTx(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := insertWorkbenchTargetRow(t, d, wb, "root")
	child := insertWorkbenchTargetRow(t, d, wb, "child")
	aside := insertWorkbenchTargetRow(t, d, wb, "aside")
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, child)
	require.NoError(t, err)
	session := func(target int64, finished bool) int64 {
		res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id, finished_at)
			VALUES (?, 'claude', 'work', '/tmp/acme', 'uuid', ?, CASE WHEN ? THEN '2026-12-10T09:00:00Z' END)`, wb, target, finished)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	armed, under, closed, elsewhere, notArmed := session(root, false), session(child, false), session(root, true), session(aside, false), session(root, false)
	for _, id := range []int64{armed, under, closed, elsewhere} {
		_, err := d.ArmWatchman(WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"})
		require.NoError(t, err)
	}
	read := func() (got []WatchmanGoalSession) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			got, err = WatchmanGoalSessionsTx(tx, root)
			return err
		}))
		return got
	}
	assert.Equal(t, []WatchmanGoalSession{{ID: armed, WorkbenchID: wb, Title: "work"}, {ID: under, WorkbenchID: wb, Title: "work"}}, read())
	_, err = d.ArmWatchman(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(t, err)
	assert.Len(t, read(), 3)
	assert.Equal(t, notArmed, read()[2].ID, "armed through its target")
}
