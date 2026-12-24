package cmd

import (
	"bytes"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runRunStarted(t *testing.T, args ...string) error {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs(append([]string{"workbench", "run-started"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	runStartedFlagRow = 0
	assert.Empty(t, out.String(), "it runs in the owner's terminal")
	return err
}

// `workbench run-started` ends the state and the heartbeat of the run before;
// the new run's own hooks, which come after it, stay.
func TestRunStarted(t *testing.T) {
	database, _, row := openCodeRow(t)
	at := time.Now().Add(-time.Minute)
	orig := hookNow
	hookNow = func() time.Time { return at }
	t.Cleanup(func() { hookNow = orig })
	openCodeState(t, "session.execution.started", "working", ownEvent)
	require.Equal(t, "working", storedAgentState(t, database, row))

	require.NoError(t, runRunStarted(t, "--row", strconv.FormatInt(row, 10)))
	assert.Empty(t, storedAgentState(t, database, row))
	assert.True(t, silentPlugin(t, database, row))
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.Empty(t, storedAgentState(t, database, row), "a late hook of the run before")
	at = time.Now()
	openCodeState(t, "session.execution.started", "working", ownEvent)
	assert.Equal(t, "working", storedAgentState(t, database, row))
	assert.False(t, silentPlugin(t, database, row))
}

// Without a database to write, or a row, it fails, so that the start command
// stops before the agent.
func TestRunStartedFails(t *testing.T) {
	require.ErrorContains(t, runRunStarted(t), "--row N is required")
	setupLaunchArgs(t, "", noFind(t)) // a workspace with no database
	require.ErrorContains(t, runRunStarted(t, "--row", "1"), "could not record its launch; start it again")
}
