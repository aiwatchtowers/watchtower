package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionhost"
)

func runWakes(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := runWorkbench(t, append([]string{"wakes"}, args...)...)
	resetSetFlags(workbenchWakesCmd.Commands()...)
	wakesFlagWorkbench, wakesFlagJSON = 0, false
	return out, err
}

func TestWakesCLI_OnAndOff(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	id := strconv.FormatInt(wb, 10)

	out, err := runWakes(t, "off", "--workbench", id, "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, `{"workbench_id":`+id+`,"agent_wakes":false}`, out)
	on, err := agentbus.WakesOn(context.Background(), database, wb)
	require.NoError(t, err)
	assert.False(t, on)

	_, err = runWakes(t, "on", "--workbench", id)
	require.NoError(t, err)
	on, err = agentbus.WakesOn(context.Background(), database, wb)
	require.NoError(t, err)
	assert.True(t, on)

	_, err = runWakes(t, "off", "--workbench", strconv.FormatInt(wb+100, 10))
	require.Error(t, err, "an unknown workbench is refused by its foreign key")
}

func TestWakesCLI_RefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			database := writeActionsConfig(t)
			wb, err := database.CreateWorkbench("acme", t.TempDir())
			require.NoError(t, err)
			t.Setenv(marker, "1")
			_, err = runWakes(t, "off", "--workbench", strconv.FormatInt(wb, 10))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "refusing to switch agent wakes under an AI agent")
			on, err := agentbus.WakesOn(context.Background(), database, wb)
			require.NoError(t, err)
			assert.True(t, on, "nothing written")
		})
	}
}

// resume reopens a stopped Claude session in the host with its stored
// conversation and answers in JSON; a second resume answers the live run.
func TestSessionResumeCLI_JSON(t *testing.T) {
	database := writeActionsConfig(t)
	folder := t.TempDir()
	wb, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	socket := sessionHostForTest(t)
	prev := finishLaunchWatch
	finishLaunchWatch = time.Nanosecond
	t.Cleanup(func() { finishLaunchWatch = prev })
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (?, 'claude', 's', ?, '0f8fad5b-d9cb-469f-a165-70867728950e')`, wb, folder)
	require.NoError(t, err)
	sid, err := res.LastInsertId()
	require.NoError(t, err)

	out, err := runSession(t, "resume", "--session", strconv.FormatInt(sid, 10), "--json")
	require.NoError(t, err, out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	assert.Equal(t, sorted("session_id", "resumed"), keysOf(m))
	assert.Equal(t, true, m["resumed"])

	c, err := sessionhost.Dial(context.Background(), socket)
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	list, err := c.List(context.Background())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, sid, list[0].Row)

	_, err = runSession(t, "resume", "--session", strconv.FormatInt(sid, 10), "--json")
	require.NoError(t, err)
	list, err = c.List(context.Background())
	require.NoError(t, err)
	assert.Len(t, list, 1, "a live run is answered as is")

	_, err = runSession(t, "resume", "--session", strconv.FormatInt(sid+100, 10), "--json")
	require.Error(t, err, "a gone row is refused")
}

// list answers the workbench's wakes of the last 7 days, newest first,
// each with the queued row recorded as its cause and its outcome; an older
// wake, a wake of another workbench and a deleting session's never show.
func TestWakesList_JSON(t *testing.T) {
	database := writeActionsConfig(t)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	session := func(bench int64, title string) int64 {
		res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'shell', ?, '/tmp')`, bench, title)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	sender, woken, broken, elsewhere := session(wb, "lead"), session(wb, "lane a"), session(wb, "lane b"), session(other, "x")
	deleting := session(wb, "lane c")
	_, err = database.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?`, deleting)
	require.NoError(t, err)
	now := time.Now().UTC()
	stampAt := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05Z") }
	queue := func(to int64, notice bool, at time.Time) int64 {
		id, err := database.InsertSessionMessage(ctx, db.SessionMessage{WorkbenchID: wb,
			FromSessionID: sql.NullInt64{Int64: sender, Valid: true}, ToSessionID: sql.NullInt64{Int64: to, Valid: true},
			Kind: "message", Text: "t", CreatedAt: stampAt(at), Notice: notice})
		require.NoError(t, err)
		return id
	}
	queue(woken, true, now.Add(-3*time.Hour)) // an older notice is not the cause
	cause := queue(woken, false, now.Add(-2*time.Hour))
	wake := func(s, bench, cause int64, at time.Time, state, reason string) {
		id, opened, err := agentbus.OpenWake(ctx, database, s, bench, cause, at)
		require.NoError(t, err)
		require.True(t, opened)
		require.NoError(t, agentbus.FinishWake(ctx, database, id, state, reason, at.Add(time.Second)))
	}
	wake(woken, wb, cause, now.Add(-8*24*time.Hour), agentbus.WakeResumed, "") // past the window
	wake(woken, wb, cause, now.Add(-time.Hour), agentbus.WakeResumed, "")
	wake(broken, wb, 0, now.Add(-30*time.Minute), agentbus.WakeFailed, "the resumed run ended at once")
	wake(elsewhere, other, 0, now.Add(-time.Minute), agentbus.WakeResumed, "")
	wake(deleting, wb, 0, now.Add(-2*time.Minute), agentbus.WakeResumed, "") // a deleting session left the list (PROJ-17)

	out, err := runWakes(t, "list", "--workbench", strconv.FormatInt(wb, 10), "--json")
	require.NoError(t, err, out)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &rows), out)
	require.Len(t, rows, 2, out)

	assert.Equal(t, float64(broken), rows[0]["session_id"])
	assert.Equal(t, "lane b", rows[0]["session_title"])
	assert.Equal(t, "failed", rows[0]["outcome"])
	assert.Equal(t, "the resumed run ended at once", rows[0]["reason"])
	assert.Nil(t, rows[0]["cause"], "no cause was recorded")

	assert.Equal(t, float64(woken), rows[1]["session_id"])
	assert.Equal(t, "resumed", rows[1]["outcome"])
	assert.Equal(t, sorted("id", "session_id", "session_title", "at", "outcome", "finished_at", "cause"), keysOf(rows[1]))
	assert.Equal(t, map[string]any{"message_id": float64(cause), "from_session_id": float64(sender), "kind": "message"},
		rows[1]["cause"])

	human, err := runWakes(t, "list", "--workbench", strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	assert.Contains(t, human, "#"+strconv.FormatInt(broken, 10)+" lane b\tcause unknown\tfailed: the resumed run ended at once")
}

func TestSessionResumeCLI_RefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			writeActionsConfig(t)
			t.Setenv(marker, "1")
			_, err := runSession(t, "resume", "--session", "1")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "refusing to resume a session under an AI agent")
		})
	}
}
