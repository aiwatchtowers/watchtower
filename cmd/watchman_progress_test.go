package cmd

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func progressCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	reset := func() {
		watchmanProgressFlagWorkbench, watchmanProgressFlagSession, watchmanProgressFlagJSON = 0, 0, false
	}
	reset()
	t.Cleanup(reset)
	return runWatchman(t, append([]string{"progress"}, args...)...)
}

// Reading is open under an agent.
func TestWatchmanProgress_JSON(t *testing.T) {
	wb, _ := watchmanFixture(t)
	t.Setenv(agentEnvMarkers[0], "1")
	require.Error(t, refuseUnderAgent("anything"), "the test runs as an agent")
	prev := watchmanProgressClock
	watchmanProgressClock = func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { watchmanProgressClock = prev })

	root, task := goalTarget(t, wb), plainTarget(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)
	for _, q := range []string{
		`UPDATE targets SET parent_id = ?2 WHERE id = ?1`,
		`UPDATE targets SET text = 'Cache', status = 'in_review' WHERE id = ?1 AND ?2`,
		`UPDATE targets SET status = 'in_progress' WHERE id = ?1 AND ?2`,
		`UPDATE target_status_history SET changed_at = '2026-12-10T08:00:00Z' WHERE target_id = ?1 AND ?2`,
	} {
		_, err := d.Exec(q, task, root)
		require.NoError(t, err)
	}
	session, _ := armSession(t, wb, "claude", root, false)
	w, s := strconv.FormatInt(wb, 10), strconv.FormatInt(session, 10)

	out, err := progressCLI(t, "--workbench", w, "--session", s, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"error", "ok", "progress"}, jsonKeys(t, out))
	var r watchmanProgressJSON
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	require.True(t, r.OK)
	assert.Equal(t, root, r.Progress.TargetID)
	assert.Equal(t, 1, r.Progress.Total)
	assert.Equal(t, 1, r.Progress.RoundsToday)
	require.Len(t, r.Progress.Items, 1)
	assert.Equal(t, time.Hour, r.Progress.Items[0].SinceChange)
	var raw struct {
		Progress map[string]json.RawMessage `json:"progress"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	assert.Equal(t, []string{"corrections", "decisions", "items", "merged", "met", "rounds_today", "running", "target_id", "tasks",
		"timeline", "total"}, mapKeys(raw.Progress))
	var items, timeline []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw.Progress["items"], &items))
	require.NoError(t, json.Unmarshal(raw.Progress["timeline"], &timeline))
	assert.Equal(t, []string{"blocked", "now", "rounds", "session_id", "since_change_ns", "stage", "target_id", "title"}, mapKeys(items[0]))
	assert.JSONEq(t, `[{"start":"2026-12-10T08:00:00Z","end":"2026-12-10T08:00:00Z","sent_back":true}]`, string(items[0]["rounds"]))
	require.NotEmpty(t, timeline)
	assert.Equal(t, []string{"at", "kind", "ref", "text"}, mapKeys(timeline[0]))

	out, err = progressCLI(t, "--workbench", w, "--session", s)
	require.NoError(t, err)
	assert.Contains(t, out, "[code] Cache")
	assert.Contains(t, out, "Cache: Review → Code")

	out, err = progressCLI(t, "--workbench", w, "--session", "999", "--json")
	require.Error(t, err)
	var failed watchmanProgressJSON
	require.NoError(t, json.Unmarshal([]byte(out), &failed), out)
	assert.False(t, failed.OK)
	assert.Nil(t, failed.Progress)
	assert.NotEmpty(t, failed.Error)
	_, err = progressCLI(t, "--workbench", w)
	require.ErrorContains(t, err, "--session")
}
