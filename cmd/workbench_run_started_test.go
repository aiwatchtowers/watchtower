package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionstart"
)

func runRunStarted(t *testing.T, args ...string) error {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs(append([]string{"workbench", "run-started"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	runStartedFlagRow, runStartedFlagSession, runStartedFlagDB = 0, "", ""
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

	require.NoError(t, runRunStarted(t, "--row", strconv.FormatInt(row, 10), "--session", openCodeSession, "--db", testDBPath(t)))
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
	require.ErrorContains(t, runRunStarted(t, "--row", "1"), "--session ID is required")
	require.ErrorContains(t, runRunStarted(t, "--row", "1", "--session", "s"), "--db with an absolute path is required")
	require.ErrorContains(t, runRunStarted(t, "--row", "1", "--session", "s", "--db", "watchtower.db"), "--db with an absolute path is required")
	none := filepath.Join(t.TempDir(), "watchtower.db")
	require.ErrorContains(t, runRunStarted(t, "--row", "1", "--session", "s", "--db", none), "could not record its launch; start it again")

	database, _, row := openCodeRow(t)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	require.ErrorContains(t, runRunStarted(t, "--row", strconv.FormatInt(row, 10), "--session", "ses_other", "--db", testDBPath(t)),
		"no longer runs this conversation")
	assert.Equal(t, "working", storedAgentState(t, database, row))
}

// testDBPath is the database of the test's config.
func testDBPath(t *testing.T) string {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	return cfg.DBPath()
}

// The mark goes to the launcher's database, never to the one this process's
// config names: there the row with the same number is another live session.
func TestRunStartedMarksTheLaunchersDatabase(t *testing.T) {
	launchers, _, row := openCodeRow(t)
	path := testDBPath(t)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	other, _, otherRow := openCodeRow(t) // the config names this one now
	require.Equal(t, row, otherRow)
	openCodeState(t, "session.execution.started", "working", ownEvent)

	require.NoError(t, runRunStarted(t, "--row", strconv.FormatInt(row, 10), "--session", openCodeSession, "--db", path))
	assert.Empty(t, storedAgentState(t, launchers, row))
	assert.Equal(t, "working", storedAgentState(t, other, otherRow))
	assert.False(t, silentPlugin(t, other, otherRow))

	flagConfig = filepath.Join(t.TempDir(), "none.yaml") // restored by openCodeRow's cleanup
	require.NoError(t, runRunStarted(t, "--row", strconv.FormatInt(row, 10), "--session", openCodeSession, "--db", path), "no config is needed")

	flagConfig = filepath.Join(t.TempDir(), "broken.yaml")
	require.NoError(t, os.WriteFile(flagConfig, []byte("db: ["), 0o600))
	require.NoError(t, runRunStarted(t, "--row", strconv.FormatInt(row, 10), "--session", openCodeSession, "--db", path), "nor read")
}

// The launchers watch a launch for a failed mark, so the mark gives up on a
// busy database before the watch ends; the row keeps what it had.
func TestRunStartedGivesUpBeforeTheLaunchWatch(t *testing.T) {
	assert.Less(t, runStartedBusy, sessionstart.DefaultLaunchWatch)
	assert.Less(t, runStartedBusy, finishLaunchWatch)

	database, _, row := openCodeRow(t)
	openCodeState(t, "session.execution.started", "working", ownEvent)
	prev := runStartedBusy
	runStartedBusy = 0
	t.Cleanup(func() { runStartedBusy = prev })
	tx, err := database.BeginTx(context.Background(), nil) // BEGIN IMMEDIATE: the write lock
	require.NoError(t, err)
	err = runRunStarted(t, "--row", strconv.FormatInt(row, 10), "--session", openCodeSession, "--db", testDBPath(t))
	require.NoError(t, tx.Rollback())
	require.ErrorContains(t, err, "could not record its launch; start it again")
	assert.Equal(t, "working", storedAgentState(t, database, row))
}
