package cmd

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestWatchmanProgressJSON_CarriesPart5Fields: `watchman progress --json`
// carries what Part 5 of the plan (#3950) adds to the progress.
func TestWatchmanProgressJSON_CarriesPart5Fields(t *testing.T) {
	wb, _ := watchmanFixture(t)
	prev := watchmanProgressClock
	watchmanProgressClock = func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { watchmanProgressClock = prev })
	root, task := goalTarget(t, wb), plainTarget(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, task)
	require.NoError(t, err)
	session, _ := armSession(t, wb, "claude", root, false)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, agent_session_id, folder_path, target_id)
		VALUES (?, 'claude', 'Cache', 'part5-agent', '/tmp/acme', ?)`, wb, task)
	require.NoError(t, err)
	agent, err := res.LastInsertId()
	require.NoError(t, err)
	id, err := d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "run the tests",
		ToSessionID: sql.NullInt64{Int64: agent, Valid: true}, GoalTargetID: sql.NullInt64{Int64: root, Valid: true}})
	require.NoError(t, err)
	require.NoError(t, d.SetSessionMessageHold(t.Context(), id, "agent_busy"))
	_, err = d.Exec(`UPDATE session_messages SET created_at = '2026-12-10T08:50:00Z' WHERE id = ?`, id)
	require.NoError(t, err)

	out, err := progressCLI(t, "--workbench", strconv.FormatInt(wb, 10), "--session", strconv.FormatInt(session, 10), "--json")
	require.NoError(t, err, out)
	var r struct {
		Progress struct {
			Items []map[string]json.RawMessage `json:"items"`
		} `json:"progress"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	require.Len(t, r.Progress.Items, 1)
	want, err := json.Marshal(map[string]any{"message_id": id, "session_id": agent, "state": "queued", "reason": "agent_busy", "queued_at": "2026-12-10T08:50:00Z"})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(r.Progress.Items[0]["line"]))
}
