package db

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var orchestratorSeed = []string{"start_project_session", "stop_session", "restart_session", "message_session",
	"hand_over", "take_back", "set_goal", "move_target", "set_instructions", "set_board_columns",
	"set_watchman_setting", "add_hard_limit", "set_project_goal", "answer_ask", "undo"}

func orchestratorTrust(t *testing.T, q interface {
	Query(string, ...any) (*sql.Rows, error)
}) map[string]string {
	t.Helper()
	rows, err := q.Query(`SELECT tool, trust FROM tool_trust WHERE surface = 'orchestrator'`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tool, trust string
		require.NoError(t, rows.Scan(&tool, &trust))
		out[tool] = trust
	}
	require.NoError(t, rows.Err())
	return out
}

// AGENT-07: the orchestrator's trust is seed only (db half). An owner's earlier
// row for one of the names survives the migration.
func TestAgent07_OrchestratorTrustIsSeedOnly(t *testing.T) {
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 224))
	_, err = raw.Exec(`INSERT INTO tool_trust (tool, surface, trust) VALUES ('stop_session', 'orchestrator', 'ask')`)
	require.NoError(t, err)
	require.NoError(t, gooseUpTo(raw, "migrations", 225))

	got := orchestratorTrust(t, raw)
	assert.Len(t, got, len(orchestratorSeed))
	for _, tool := range orchestratorSeed {
		want := "execute"
		if tool == "stop_session" {
			want = "ask"
		}
		assert.Equal(t, want, got[tool], tool)
	}
	var other int
	require.NoError(t, raw.QueryRow(`SELECT COUNT(*) FROM tool_trust WHERE surface <> 'orchestrator' AND tool IN
		('start_project_session','hand_over','undo')`).Scan(&other))
	assert.Zero(t, other, "no other surface gets the seed")
}

func TestOrchestratorChat_OnePerWorkbench(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	// An AI Chat project that has the workbench's number: the chat must not point at it.
	_, err := d.Exec(`INSERT INTO chat_projects (id, name, created_at, updated_at) VALUES (?, 'p', 0, 0)`, wb)
	require.NoError(t, err)

	id := insertChatConversation(t, d, OrchestratorContextType, strconv.FormatInt(wb, 10))
	var project sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT project_id FROM chat_conversations WHERE id = ?`, id).Scan(&project))
	assert.False(t, project.Valid, "project_id stays NULL")

	_, err = d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.Error(t, err, "a second chat of the workbench fails on the index")
	assert.Contains(t, err.Error(), "UNIQUE")

	// The same context_id under another context type is fine.
	insertChatConversation(t, d, WatchmanGoalContextType, strconv.FormatInt(wb, 10))
	// Another workbench is fine.
	insertChatConversation(t, d, OrchestratorContextType, strconv.FormatInt(wb+1, 10))
}

type retentionFixture struct{ oldMsg, freshMsg, mainOld int64 }

func seedRetention(t *testing.T, d *DB, now time.Time) retentionFixture {
	t.Helper()
	conv := insertChatConversation(t, d, OrchestratorContextType, "1")
	f := retentionFixture{}
	day := 24 * time.Hour
	f.oldMsg = insertChatMessage(t, d, conv, "user", "old", float64(now.Add(-15*day).Unix()))
	f.freshMsg = insertChatMessage(t, d, conv, "user", "fresh", float64(now.Add(-13*day).Unix()))
	main := insertChatConversation(t, d, "", "")
	f.mainOld = insertChatMessage(t, d, main, "user", "main old", float64(now.Add(-40*day).Unix()))
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, InsertOrchestratorTurnTx(tx, "hub-old", conv, f.oldMsg, OrchestratorTurnAccess{}, now.Add(-15*day)))
	require.NoError(t, InsertOrchestratorTurnTx(tx, "hub-fresh", conv, f.freshMsg, OrchestratorTurnAccess{}, now.Add(-13*day)))
	require.NoError(t, tx.Commit())
	_, err = d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, context_type, context_id, created_at)
		VALUES ('stop_session', '{}', 'orchestrator', 'orchestrator', '1', ?)`, now.Add(-30*day).Format(time.RFC3339))
	require.NoError(t, err)
	return f
}

func column(t *testing.T, d *DB, q string) []string {
	t.Helper()
	rows, err := d.Query(q)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

func retentionState(t *testing.T, d *DB) (msgs []string, turns []string, actions int) {
	t.Helper()
	msgs = column(t, d, `SELECT text FROM chat_messages ORDER BY id`)
	turns = column(t, d, `SELECT turn_id FROM orchestrator_turns ORDER BY turn_id`)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&actions))
	return msgs, turns, actions
}

func TestOrchestratorRetention_DeletesOlder(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedRetention(t, d, now)

	n, err := d.DeleteOrchestratorHistoryBefore(context.Background(), now.Add(-14*24*time.Hour))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	msgs, turns, actions := retentionState(t, d)
	assert.Equal(t, []string{"fresh", "main old"}, msgs, "a main chat's old message stays")
	assert.Equal(t, []string{"hub-fresh"}, turns)
	assert.Equal(t, 1, actions, "agent_actions is the audit")
}

// TestOrchestratorRetention_GoalChatKeysStayWithTheirChat: the sweep takes
// only console turn keys; a Watchman goal chat's old key stays until its
// conversation is deleted, which takes the key with it.
func TestOrchestratorRetention_GoalChatKeysStayWithTheirChat(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)
	console := insertChatConversation(t, d, OrchestratorContextType, "1")
	goal := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	consoleMsg := insertChatMessage(t, d, console, "user", "console", float64(old.UnixNano())/1e9)
	goalMsg := insertChatMessage(t, d, goal, "user", "goal", float64(old.UnixNano())/1e9)
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, InsertOrchestratorTurnTx(tx, "console-old", console, consoleMsg, OrchestratorTurnAccess{}, old))
	require.NoError(t, InsertOrchestratorTurnTx(tx, "goal-old", goal, goalMsg, OrchestratorTurnAccess{}, old))
	require.NoError(t, tx.Commit())

	_, err = d.DeleteOrchestratorHistoryBefore(context.Background(), now.Add(-14*24*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, []string{"goal-old"}, column(t, d, `SELECT turn_id FROM orchestrator_turns ORDER BY turn_id`))
	assert.Equal(t, []string{"goal"}, column(t, d, `SELECT text FROM chat_messages ORDER BY id`), "a goal chat's messages stay too")

	_, err = d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, goal)
	require.NoError(t, err)
	assert.Empty(t, column(t, d, `SELECT turn_id FROM orchestrator_turns`), "the conversation's delete takes its keys")
}

// TestOrchestratorRetention_FractionalKeyAtCutoffStays: a turn key stored
// with a fraction half a second after a whole-second cutoff is not older than
// the cutoff, and neither is its message, so both stay ("…:00.5Z" sorts before
// "…:00Z" as a string, which once pruned the key first).
func TestOrchestratorRetention_FractionalKeyAtCutoffStays(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	at := cutoff.Add(500 * time.Millisecond)
	conv := insertChatConversation(t, d, OrchestratorContextType, "1")
	msg := insertChatMessage(t, d, conv, "user", "edge", float64(at.UnixNano())/1e9)
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, InsertOrchestratorTurnTx(tx, "hub-edge", conv, msg, OrchestratorTurnAccess{}, at))
	require.NoError(t, tx.Commit())

	n, err := d.DeleteOrchestratorHistoryBefore(context.Background(), cutoff)
	require.NoError(t, err)
	assert.EqualValues(t, 0, n)
	msgs, turns, _ := retentionState(t, d)
	assert.Equal(t, []string{"edge"}, msgs)
	assert.Equal(t, []string{"hub-edge"}, turns, "the key lives as long as its message")
}

// A real conversation is a parent chain (each message's parent is the one
// before it), and parent_id cascades: the sweep must not take the fresh tail
// with the old head.
func TestOrchestratorRetention_ChainCrossesCutoff(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	conv := insertChatConversation(t, d, OrchestratorContextType, "1")
	var prev any
	add := func(text string, age time.Duration) int64 {
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, parent_id, created_at)
			VALUES (?, 'user', ?, ?, ?)`, conv, text, prev, float64(now.Add(-age).Unix()))
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		prev = id
		return id
	}
	add("m1", 16*day)
	add("m2", 15*day)
	m3 := add("m3", 13*day)
	m4 := add("m4", 1*day)

	n, err := d.DeleteOrchestratorHistoryBefore(context.Background(), now.Add(-14*day))
	require.NoError(t, err)
	assert.EqualValues(t, 2, n)
	assert.Equal(t, []string{"m3", "m4"}, column(t, d, `SELECT text FROM chat_messages ORDER BY id`))
	var root sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, m3).Scan(&root))
	assert.False(t, root.Valid, "the oldest survivor is the new root")
	var p int64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, m4).Scan(&p))
	assert.Equal(t, m3, p, "the rest of the chain is intact")
}

func TestOrchestratorRetention_Idempotent(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-14 * 24 * time.Hour)

	clean := openTestDB(t)
	seedRetention(t, clean, now)
	_, err := clean.DeleteOrchestratorHistoryBefore(context.Background(), cutoff)
	require.NoError(t, err)
	wantMsgs, wantTurns, wantActions := retentionState(t, clean)

	d := openTestDB(t)
	seedRetention(t, d, now)
	// The second DELETE is forced to fail.
	_, err = d.Exec(`CREATE TRIGGER fail_turn_delete BEFORE DELETE ON orchestrator_turns
		BEGIN SELECT RAISE(ABORT, 'forced'); END`)
	require.NoError(t, err)
	_, err = d.DeleteOrchestratorHistoryBefore(context.Background(), cutoff)
	require.ErrorContains(t, err, "forced")
	_, err = d.Exec(`DROP TRIGGER fail_turn_delete`)
	require.NoError(t, err)

	_, err = d.DeleteOrchestratorHistoryBefore(context.Background(), cutoff)
	require.NoError(t, err)
	msgs, turns, actions := retentionState(t, d)
	assert.Equal(t, wantMsgs, msgs)
	assert.Equal(t, wantTurns, turns)
	assert.Equal(t, wantActions, actions)
}

func TestOrchestratorNow_FailKeepsBody(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wb := newTestWorkbench(t, d)

	_, ok, err := d.GetOrchestratorNow(ctx, wb)
	require.NoError(t, err)
	assert.False(t, ok)

	// No row yet: the failure creates one with an empty body and built_at.
	require.NoError(t, d.FailOrchestratorNow(ctx, wb, "ask_opened", "model down", at))
	n, ok, err := d.GetOrchestratorNow(ctx, wb)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, OrchestratorNow{WorkbenchID: wb, Trigger: "ask_opened", Error: "model down", ErrorAt: "2026-12-10T12:00:00Z"}, n)

	ids := func() string {
		var v string
		require.NoError(t, d.QueryRow(`SELECT finished_ids FROM orchestrator_now WHERE workbench_id = ?`, wb).Scan(&v))
		return v
	}
	assert.Equal(t, "[]", ids(), "a failure-only row has an empty finished set")

	require.NoError(t, d.SaveOrchestratorNow(ctx, wb, "Two sessions run.", "session_started", at.Add(time.Minute), []int64{3, 7}))
	assert.Equal(t, "[3,7]", ids())
	n, _, err = d.GetOrchestratorNow(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, OrchestratorNow{WorkbenchID: wb, Body: "Two sessions run.", Trigger: "session_started",
		BuiltAt: "2026-12-10T12:01:00Z"}, n, "a good build clears the error")

	require.NoError(t, d.FailOrchestratorNow(ctx, wb, "ask_answered", "timeout", at.Add(2*time.Minute)))
	n, _, err = d.GetOrchestratorNow(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, OrchestratorNow{WorkbenchID: wb, Body: "Two sessions run.", Trigger: "session_started",
		BuiltAt: "2026-12-10T12:01:00Z", Error: "timeout", ErrorAt: "2026-12-10T12:02:00Z"}, n,
		"body, built_at and the trigger of the good build stay: the card never names an event its body does not cover")
	assert.Equal(t, "[3,7]", ids(), "a failure keeps the good build's finished set")
}

func insertAction(t *testing.T, d *DB, tool, contextType, contextID, status string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, context_type, context_id, status)
		VALUES (?, '{}', 'orchestrator', ?, ?, ?)`, tool, contextType, contextID, status)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func TestOrchestratorUndo_ClaimOnce(t *testing.T) {
	d := openTestDB(t)
	action := insertAction(t, d, "set_goal", OrchestratorContextType, "1", "applied")
	_, ok, err := GetOrchestratorUndo(d, action)
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, InsertOrchestratorUndo(d, OrchestratorUndo{ActionID: action, Kind: "set_goal", BeforeJSON: `{"a":1}`, AfterJSON: `{"a":2}`}))
	u, ok, err := GetOrchestratorUndo(d, action)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, OrchestratorUndo{ActionID: action, Kind: "set_goal", BeforeJSON: `{"a":1}`, AfterJSON: `{"a":2}`}, u)

	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	claim := func() bool {
		var won bool
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			var err error
			won, err = ClaimOrchestratorUndoTx(tx, action, at)
			return err
		}))
		return won
	}
	assert.True(t, claim())
	assert.False(t, claim(), "the second claim loses")
	u, _, err = GetOrchestratorUndo(d, action)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-10T12:00:00Z", u.UndoneAt)
}

func TestOrchestratorTurn_Roundtrip(t *testing.T) {
	d := openTestDB(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	conv := insertChatConversation(t, d, OrchestratorContextType, "1")
	access := OrchestratorTurnAccess{Origin: "phone", Grants: `{"stop_session":{}}`, SentAt: "2026-12-10T11:58:00Z"}
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return InsertOrchestratorTurnTx(tx, "hub-k1", conv, 42, access, at) }))
	rec, found, err := OrchestratorTurn(d, conv, "hub-k1")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, OrchestratorTurnRecord{OwnerMessageID: 42, Access: access}, rec)
	_, found, err = OrchestratorTurn(d, conv+1, "hub-k1")
	require.NoError(t, err)
	assert.False(t, found, "keyed by conversation too")

	// A later key (a Retry's) is the newest.
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return InsertOrchestratorTurnTx(tx, "retry-1", conv, 42, OrchestratorTurnAccess{}, at.Add(time.Hour))
	}))
	newest, err := NewestOrchestratorTurn(d, conv)
	require.NoError(t, err)
	assert.Equal(t, "retry-1", newest)
	none, err := NewestOrchestratorTurn(d, conv+1)
	require.NoError(t, err)
	assert.Empty(t, none)
}

func TestSwapWorkbenchInstructionTx_Stale(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	require.NoError(t, d.SetWorkbenchInstruction(wb, InstructionSession, "one"))

	swap := func(before, body string) bool {
		var ok bool
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			var err error
			ok, err = SwapWorkbenchInstructionTx(tx, wb, InstructionSession, before, body)
			return err
		}))
		return ok
	}
	assert.False(t, swap("stale", "two"), "a changed before writes nothing")
	got, err := d.GetWorkbenchInstructions(wb)
	require.NoError(t, err)
	assert.Equal(t, "one", got.Session)

	assert.True(t, swap("one", "two"))
	got, _ = d.GetWorkbenchInstructions(wb)
	assert.Equal(t, "two", got.Session)

	// A rolled-back transaction leaves the old value.
	errRollback := errors.New("rollback")
	err = d.WithTx(func(tx *sql.Tx) error {
		ok, err := SwapWorkbenchInstructionTx(tx, wb, InstructionSession, "two", "three")
		require.NoError(t, err)
		require.True(t, ok)
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	got, _ = d.GetWorkbenchInstructions(wb)
	assert.Equal(t, "two", got.Session)

	err = d.WithTx(func(tx *sql.Tx) error {
		_, err := SwapWorkbenchInstructionTx(tx, wb+99, InstructionSession, "", "x")
		return err
	})
	assert.ErrorIs(t, err, ErrWorkbenchNotFound)
}

func TestReplaceBoardColumnsIf_Stale(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	first, err := d.ReplaceBoardColumns(wb, BoardColumns{Columns: []BoardColumn{{Status: "todo", Title: "Backlog"}}})
	require.NoError(t, err)

	replaceIf := func(before, in BoardColumns) (bool, error) {
		var ok bool
		err := d.WithTx(func(tx *sql.Tx) error {
			var err error
			ok, err = ReplaceBoardColumnsIf(tx, wb, before, in, nil)
			return err
		})
		return ok, err
	}
	next := BoardColumns{Columns: []BoardColumn{{Status: "todo", Title: "Later"}}, Hidden: []string{"blocked"}}

	// The owner renamed the column since the chat looked.
	changed := first
	changed.Columns = []BoardColumn{first.Columns[0]}
	changed.Columns[0].Title = "Renamed"
	_, err = d.ReplaceBoardColumns(wb, changed)
	require.NoError(t, err)
	ok, err := replaceIf(first, next)
	require.NoError(t, err)
	assert.False(t, ok)
	got, err := d.GetBoardColumns(wb)
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Columns[0].Title)
	assert.Empty(t, got.Hidden, "nothing written")

	// Fresh before: applied.
	ok, err = replaceIf(got, next)
	require.NoError(t, err)
	assert.True(t, ok)
	got2, _ := d.GetBoardColumns(wb)
	assert.Equal(t, "Later", got2.Columns[0].Title)
	assert.Equal(t, []string{"blocked"}, got2.Hidden)

	// Rolled back: the old value stays.
	errRollback := errors.New("rollback")
	err = d.WithTx(func(tx *sql.Tx) error {
		ok, err := ReplaceBoardColumnsIf(tx, wb, got2, first, nil)
		require.NoError(t, err)
		require.True(t, ok)
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	got3, _ := d.GetBoardColumns(wb)
	assert.Equal(t, got2, got3)

	// A refused input is the same error as ReplaceBoardColumns.
	_, err = replaceIf(got3, BoardColumns{Columns: []BoardColumn{{Status: "todo", Title: ""}}})
	var be *BoardColumnsError
	assert.ErrorAs(t, err, &be)
}

func TestDeleteWorkbench_RemovesOrchestratorRows(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	mk := func(id int64) int64 {
		conv := insertChatConversation(t, d, OrchestratorContextType, strconv.FormatInt(id, 10))
		msg := insertChatMessage(t, d, conv, "user", "hi", 1)
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return InsertOrchestratorTurnTx(tx, "hub-"+strconv.FormatInt(id, 10), conv, msg, OrchestratorTurnAccess{}, now)
		}))
		require.NoError(t, d.SaveOrchestratorNow(ctx, id, "now", "t", now, nil))
		return conv
	}
	conv := mk(wb)
	otherConv := mk(other)

	chats, err := d.DeleteWorkbenchChats(wb)
	require.NoError(t, err)
	assert.Equal(t, []int64{conv}, chats)

	count := func(q string, args ...any) int {
		var n int
		require.NoError(t, d.QueryRow(q, args...).Scan(&n))
		return n
	}
	assert.Zero(t, count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, conv))
	assert.Zero(t, count(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv))
	assert.Zero(t, count(`SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, conv))
	assert.Zero(t, count(`SELECT COUNT(*) FROM orchestrator_now WHERE workbench_id = ?`, wb))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, otherConv))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, otherConv))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, otherConv))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM orchestrator_now WHERE workbench_id = ?`, other))
}

func TestOrchestratorNow_GoneWorkbenchWritesNothing(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	wb := newTestWorkbench(t, d)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	require.NoError(t, d.SaveOrchestratorNow(ctx, wb, "now", "t", at, nil))
	require.NoError(t, d.DeleteWorkbench(wb))

	// A build that finishes after the delete (or the merge) must not bring the row back.
	require.NoError(t, d.SaveOrchestratorNow(ctx, wb, "late", "t", at, nil))
	require.NoError(t, d.FailOrchestratorNow(ctx, wb, "t", "late failure", at))
	_, ok, err := d.GetOrchestratorNow(ctx, wb)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestDeleteWorkbench_ClosesOrchestratorActions(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	id := strconv.FormatInt(wb, 10)
	pending := insertAction(t, d, "stop_session", OrchestratorContextType, id, "pending")
	approved := insertAction(t, d, "stop_session", OrchestratorContextType, id, "approved")
	applied := insertAction(t, d, "set_goal", OrchestratorContextType, id, "applied")
	otherPending := insertAction(t, d, "stop_session", OrchestratorContextType, strconv.FormatInt(other, 10), "pending")
	var notified []string
	d.SetApprovalHook(func(ref string) { notified = append(notified, ref) })

	require.NoError(t, d.DeleteWorkbench(wb))

	status := func(a int64) (s, reason string) {
		require.NoError(t, d.QueryRow(`SELECT status, COALESCE(error, '') FROM agent_actions WHERE id = ?`, a).Scan(&s, &reason))
		return s, reason
	}
	for _, a := range []int64{pending, approved} {
		s, reason := status(a)
		assert.Equal(t, "rejected", s)
		assert.Contains(t, reason, "was deleted")
	}
	s, _ := status(applied)
	assert.Equal(t, "applied", s, "history stays")
	s, _ = status(otherPending)
	assert.Equal(t, "pending", s, "another workbench's action stays")
	assert.ElementsMatch(t, []string{ActionRef(pending), ActionRef(approved)}, notified, "the approval hook hears of each closed row")
}

func TestOrchestratorTurns_GoWithTheConversation(t *testing.T) {
	d := openTestDB(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	conv := insertChatConversation(t, d, OrchestratorContextType, "1")
	msg := insertChatMessage(t, d, conv, "user", "hi", 1)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return InsertOrchestratorTurnTx(tx, "hub-k", conv, msg, OrchestratorTurnAccess{}, at)
	}))

	// A Clear deletes messages: the key stays, so a resend still finds its turn.
	_, err := d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, conv)
	require.NoError(t, err)
	_, found, err := OrchestratorTurn(d, conv, "hub-k")
	require.NoError(t, err)
	assert.True(t, found)

	// chat.delete removes the conversation: the keys go with it.
	_, err = d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	_, found, err = OrchestratorTurn(d, conv, "hub-k")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestReplaceBoardColumnsIf_RestoresDeletedColumn(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	before, err := d.ReplaceBoardColumns(wb, BoardColumns{Columns: []BoardColumn{
		{Status: "todo", Title: "Backlog"}, {Status: "todo", Title: "Ready"}}})
	require.NoError(t, err)
	ready := before.Columns[1]
	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id, board_column_id) VALUES ('t', '2026-01-01', '2026-12-31', 'todo', ?, ?)`, wb, ready.ID)
	require.NoError(t, err)
	target, _ := res.LastInsertId()

	// The tool captures the placements, then deletes the column.
	var cards map[int64][]int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		cards, err = BoardColumnTargetsTx(tx, wb)
		return err
	}))
	assert.Equal(t, map[int64][]int64{ready.ID: {target}}, cards)
	after, err := d.ReplaceBoardColumns(wb, BoardColumns{Columns: before.Columns[:1]})
	require.NoError(t, err)
	var col sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT board_column_id FROM targets WHERE id = ?`, target).Scan(&col))
	require.False(t, col.Valid, "the delete unplaced the card")

	// Undo: the column comes back with its id and the card goes back in it.
	var ok bool
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		ok, err = ReplaceBoardColumnsIf(tx, wb, after, before, cards)
		return err
	}))
	require.True(t, ok)
	got, err := d.GetBoardColumns(wb)
	require.NoError(t, err)
	assert.Equal(t, before, got)
	require.NoError(t, d.QueryRow(`SELECT board_column_id FROM targets WHERE id = ?`, target).Scan(&col))
	assert.Equal(t, ready.ID, col.Int64)

	// The ordinary write path still refuses an id that is not stored.
	_, err = d.ReplaceBoardColumns(wb, BoardColumns{Columns: []BoardColumn{{ID: 9999, Status: "todo", Title: "x"}}})
	var be *BoardColumnsError
	assert.ErrorAs(t, err, &be)
}

// The seeded trust leaves with Down only as far as it is still the seed: an
// owner's 'ask' survives Up, Down and Up again.
func TestMigration00225_DownKeepsOwnerOverride(t *testing.T) {
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 225))
	_, err = raw.Exec(`UPDATE tool_trust SET trust = 'ask' WHERE surface = 'orchestrator' AND tool = 'stop_session'`)
	require.NoError(t, err)

	require.NoError(t, gooseDownTo(raw, "migrations", 224))
	got := orchestratorTrust(t, raw)
	assert.Equal(t, map[string]string{"stop_session": "ask"}, got, "only the seed is removed")
	require.NoError(t, gooseUpTo(raw, "migrations", 225))
	got = orchestratorTrust(t, raw)
	assert.Equal(t, "ask", got["stop_session"])
	assert.Len(t, got, len(orchestratorSeed))
}

// workbench_board_columns.id has no AUTOINCREMENT, so deleting the max-id
// column and creating another one reuses its id. The CAS compares the whole
// stored definition with the state the action left, so the undo is refused and
// writes nothing.
func TestReplaceBoardColumnsIf_RefusesAfterIdReuse(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	before, err := d.ReplaceBoardColumns(wb, BoardColumns{Columns: []BoardColumn{
		{Status: "todo", Title: "Backlog"}, {Status: "todo", Title: "Ready"}}})
	require.NoError(t, err)
	ready := before.Columns[1]
	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id, board_column_id) VALUES ('t', '2026-01-01', '2026-12-31', 'todo', ?, ?)`, wb, ready.ID)
	require.NoError(t, err)
	target, _ := res.LastInsertId()
	var cards map[int64][]int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		cards, err = BoardColumnTargetsTx(tx, wb)
		return err
	}))

	after, err := d.ReplaceBoardColumns(wb, BoardColumns{Columns: before.Columns[:1]})
	require.NoError(t, err)
	// The owner adds a column; SQLite hands it the deleted max id.
	later, err := d.ReplaceBoardColumns(wb, BoardColumns{Columns: []BoardColumn{after.Columns[0], {Status: "todo", Title: "Other"}}})
	require.NoError(t, err)
	require.Equal(t, ready.ID, later.Columns[1].ID, "the id is reused")

	var ok bool
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		ok, err = ReplaceBoardColumnsIf(tx, wb, after, before, cards)
		return err
	}))
	assert.False(t, ok, "the undo is refused")
	got, err := d.GetBoardColumns(wb)
	require.NoError(t, err)
	assert.Equal(t, later, got, "nothing written")
	var col sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT board_column_id FROM targets WHERE id = ?`, target).Scan(&col))
	assert.False(t, col.Valid, "the card is not put into the unrelated column")
}

// The daemon's retention phase runs on the cycle's ctx: a cancelled ctx
// (the daemon shutting down) begins no transaction and deletes nothing.
func TestOrchestratorRetention_CancelledCtxDeletesNothing(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedRetention(t, d, now)
	wantMsgs, wantTurns, wantActions := retentionState(t, d)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.DeleteOrchestratorHistoryBefore(ctx, now.Add(-14*24*time.Hour))
	require.ErrorIs(t, err, context.Canceled)
	msgs, turns, actions := retentionState(t, d)
	assert.Equal(t, wantMsgs, msgs)
	assert.Equal(t, wantTurns, turns)
	assert.Equal(t, wantActions, actions)
}
