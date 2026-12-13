package cmd

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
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
