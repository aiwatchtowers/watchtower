package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decisionBench is a workbench with one session, the rows a decision hangs on.
func decisionBench(t *testing.T) (d *DB, wb, session int64) {
	t.Helper()
	d = openTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	session, err = d.CreateTerminalSession(context.Background(),
		NewTerminalSession{WorkbenchID: wb, Kind: "shell", Title: "Work", FolderPath: "/tmp"})
	require.NoError(t, err)
	return d, wb, session
}

func decisionIn(wb, session int64, text string) SessionDecisionInsert {
	return SessionDecisionInsert{WorkbenchID: wb, SessionID: session, DecidedBy: "agent", Decision: text}
}

func TestInsertSessionDecision_RoundTrip(t *testing.T) {
	ctx := context.Background()
	d, wb, session := decisionBench(t)
	var targetID, askID int64
	require.NoError(t, d.QueryRow(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('t', '2026-01-01', '2026-12-31', ?) RETURNING id`, wb).Scan(&targetID))
	require.NoError(t, d.QueryRow(`INSERT INTO owner_asks (project_id, kind, title) VALUES (?, 'question', 'Which?') RETURNING id`, wb).Scan(&askID))

	id, dup, err := d.InsertSessionDecision(ctx, SessionDecisionInsert{
		WorkbenchID: wb, SessionID: session,
		TargetID: sql.NullInt64{Int64: targetID, Valid: true}, AskID: sql.NullInt64{Int64: askID, Valid: true},
		DecidedBy: "owner", Decision: "Use the queue", Why: "it retries", IfWrong: "switch to a cron", OwnerQuote: "go with the queue",
	})
	require.NoError(t, err)
	assert.False(t, dup)

	got, err := d.GetSessionDecision(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, id, got.ID)
	assert.Equal(t, wb, got.WorkbenchID)
	assert.Equal(t, sql.NullInt64{Int64: session, Valid: true}, got.SessionID)
	assert.Equal(t, sql.NullInt64{Int64: targetID, Valid: true}, got.TargetID)
	assert.Equal(t, sql.NullInt64{Int64: askID, Valid: true}, got.AskID)
	assert.Equal(t, "owner", got.DecidedBy)
	assert.Equal(t, "Use the queue", got.Decision)
	assert.Equal(t, "it retries", got.Why)
	assert.Equal(t, "switch to a cron", got.IfWrong)
	assert.Equal(t, "go with the queue", got.OwnerQuote)
	assert.NotEmpty(t, got.CreatedAt)
}

func TestInsertSessionDecision_DuplicateReturnsExisting(t *testing.T) {
	ctx := context.Background()
	d, wb, session := decisionBench(t)
	first, dup, err := d.InsertSessionDecision(ctx, decisionIn(wb, session, "Use the queue"))
	require.NoError(t, err)
	require.False(t, dup)
	second, dup, err := d.InsertSessionDecision(ctx, decisionIn(wb, session, "Use the queue"))
	require.NoError(t, err)
	assert.True(t, dup)
	assert.Equal(t, first, second)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM session_decisions`).Scan(&n))
	assert.Equal(t, 1, n)
}

func TestInsertSessionDecision_CheckRejectsUnknownDecidedBy(t *testing.T) {
	d, wb, session := decisionBench(t)
	in := decisionIn(wb, session, "Use the queue")
	in.DecidedBy = "bot"
	_, _, err := d.InsertSessionDecision(context.Background(), in)
	assert.Error(t, err)
}

func TestSessionDecisions_SessionDeleteKeepsRow(t *testing.T) {
	ctx := context.Background()
	d, wb, session := decisionBench(t)
	id, _, err := d.InsertSessionDecision(ctx, decisionIn(wb, session, "Use the queue"))
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, session)
	require.NoError(t, err)
	got, err := d.GetSessionDecision(ctx, id)
	require.NoError(t, err)
	assert.False(t, got.SessionID.Valid)
}

func TestSessionDecisions_WorkbenchDeleteCascades(t *testing.T) {
	ctx := context.Background()
	d, wb, session := decisionBench(t)
	_, _, err := d.InsertSessionDecision(ctx, decisionIn(wb, session, "Use the queue"))
	require.NoError(t, err)
	require.NoError(t, d.DeleteWorkbench(wb))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM session_decisions`).Scan(&n))
	assert.Zero(t, n)
}

func TestCountSessionDecisions(t *testing.T) {
	ctx := context.Background()
	d, wb, session := decisionBench(t)
	for i, by := range []string{"owner", "watchman", "agent", "agent"} {
		in := decisionIn(wb, session, "decision "+string(rune('a'+i)))
		in.DecidedBy = by
		_, _, err := d.InsertSessionDecision(ctx, in)
		require.NoError(t, err)
	}
	got, err := d.CountSessionDecisions(ctx, session)
	require.NoError(t, err)
	assert.Equal(t, SessionDecisionCounts{Total: 4, Owner: 1, Watchman: 1, Agent: 2}, got)
}

func TestGetSessionDecision_MissingIsNilNil(t *testing.T) {
	d, _, _ := decisionBench(t)
	got, err := d.GetSessionDecision(context.Background(), 9999)
	require.NoError(t, err)
	assert.Nil(t, got)
}
