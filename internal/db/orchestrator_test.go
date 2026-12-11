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
	require.NoError(t, InsertOrchestratorTurnTx(tx, "hub-old", conv, f.oldMsg, now.Add(-15*day)))
	require.NoError(t, InsertOrchestratorTurnTx(tx, "hub-fresh", conv, f.freshMsg, now.Add(-13*day)))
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

	_, ok, err := d.GetOrchestratorNow(ctx, 5)
	require.NoError(t, err)
	assert.False(t, ok)

	// No row yet: the failure creates one with an empty body and built_at.
	require.NoError(t, d.FailOrchestratorNow(ctx, 5, "ask_opened", "model down", at))
	n, ok, err := d.GetOrchestratorNow(ctx, 5)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, OrchestratorNow{WorkbenchID: 5, Trigger: "ask_opened", Error: "model down", ErrorAt: "2026-12-10T12:00:00Z"}, n)

	require.NoError(t, d.SaveOrchestratorNow(ctx, 5, "Two sessions run.", "session_started", at.Add(time.Minute)))
	n, _, err = d.GetOrchestratorNow(ctx, 5)
	require.NoError(t, err)
	assert.Equal(t, OrchestratorNow{WorkbenchID: 5, Body: "Two sessions run.", Trigger: "session_started",
		BuiltAt: "2026-12-10T12:01:00Z"}, n, "a good build clears the error")

	require.NoError(t, d.FailOrchestratorNow(ctx, 5, "ask_answered", "timeout", at.Add(2*time.Minute)))
	n, _, err = d.GetOrchestratorNow(ctx, 5)
	require.NoError(t, err)
	assert.Equal(t, OrchestratorNow{WorkbenchID: 5, Body: "Two sessions run.", Trigger: "ask_answered",
		BuiltAt: "2026-12-10T12:01:00Z", Error: "timeout", ErrorAt: "2026-12-10T12:02:00Z"}, n, "body and built_at stay")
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
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return InsertOrchestratorTurnTx(tx, "hub-k1", 7, 42, at) }))
	id, found, err := OrchestratorTurn(d, 7, "hub-k1")
	require.NoError(t, err)
	assert.True(t, found)
	assert.EqualValues(t, 42, id)
	_, found, err = OrchestratorTurn(d, 8, "hub-k1")
	require.NoError(t, err)
	assert.False(t, found, "keyed by conversation too")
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
			ok, err = ReplaceBoardColumnsIf(tx, wb, before, in)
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
		ok, err := ReplaceBoardColumnsIf(tx, wb, got2, first)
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
			return InsertOrchestratorTurnTx(tx, "hub-"+strconv.FormatInt(id, 10), conv, msg, now)
		}))
		require.NoError(t, d.SaveOrchestratorNow(ctx, id, "now", "t", now))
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
