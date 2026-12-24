package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

// testRunStartedBusyEnv bounds run-started's lock wait in a runCLIEnv
// subprocess (see TestMain).
const testRunStartedBusyEnv = "WATCHTOWER_TEST_RUN_STARTED_BUSY"

// joinedStart is a workbench whose sessions run the real start command, in a
// real session host, with this test binary as the watchtower CLI and a stub
// agent that says it started and stays. The config and its database are not
// where the run's own environment would look.
func joinedStart(t *testing.T) (database *db.DB, dir string, start func() (row int64, finish func() error)) {
	t.Helper()
	database = writeActionsConfig(t)
	opencodetest.KnownProvider(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	sessionHostForTest(t)
	spawnedFinishes(t)

	dir = t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700))
		return path
	}
	workbenchSessionShell = script("shell", "shift\nexec /bin/sh \"$@\"\n") // restored by sessionHostForTest's cleanup
	bin := script("agent", "echo started > '"+dir+"/started'\nexec cat\n")
	self, err := os.Executable()
	require.NoError(t, err)
	// With the pipes there (heldLock) the test holds the write lock from
	// before the call until it is over.
	run := runCLIEnv + "=1 GORACE=atexit_sleep_ms=0 "
	cli := script("watch tower", "at='"+dir+"/at'; go='"+dir+"/go'; self="+sessionagent.ShellQuote(self)+"\n"+
		"if [ -p \"$at\" ]; then\n"+
		"echo x > \"$at\"; read -r _ < \"$go\"\n"+
		run+testRunStartedBusyEnv+"=1ms \"$self\" \"$@\"; code=$?\n"+
		"echo x > \"$at\"; read -r _ < \"$go\"; exit $code\nfi\n"+
		run+"exec \"$self\" \"$@\"\n")
	prevExe, prevOverrides, prevLogin := workbenchExecutable, launchArgsOverrides, loginShellEnv
	workbenchExecutable = func() (string, error) { return cli, nil }
	launchArgsOverrides = map[harness.ID]harness.Override{opencode.ID: {Binary: func() (string, error) { return bin, nil }}}
	loginShellEnv = func() map[string]string { return nil }
	t.Cleanup(func() { workbenchExecutable, launchArgsOverrides, loginShellEnv = prevExe, prevOverrides, prevLogin })

	return database, dir, func() (int64, func() error) {
		out, err := runSession(t, "start", "--workbench", strconv.FormatInt(wb, 10), "--agent", string(opencode.ID), "--place", "folder", "--json")
		require.NoError(t, err, out)
		var m struct {
			ID int64 `json:"session_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &m), out)
		return m.ID, func() error {
			_, err := runSession(t, "finish", "--session", strconv.FormatInt(m.ID, 10), "--place", "folder")
			return err
		}
	}
}

// heldLock makes the CLI stub of dir run its command while database's write
// lock is held.
func heldLock(t *testing.T, database *db.DB, dir string) {
	t.Helper()
	pipe := func(name string) *os.File {
		path := filepath.Join(dir, name)
		require.NoError(t, syscall.Mkfifo(path, 0o600))
		f, err := os.OpenFile(path, os.O_RDWR, 0) // opens without the other end
		require.NoError(t, err)
		return f
	}
	at, release := pipe("at"), pipe("go")
	done, over := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		calls := bufio.NewReader(at)
		if _, err := calls.ReadString('\n'); err != nil {
			return
		}
		select {
		case <-over: // the command was never run
			return
		default:
		}
		tx, err := database.BeginTx(context.Background(), nil) // BEGIN IMMEDIATE: the write lock
		assert.NoError(t, err)
		_, _ = release.WriteString("x\n")
		_, _ = calls.ReadString('\n')
		if err == nil {
			assert.NoError(t, tx.Rollback())
		}
		_, _ = release.WriteString("x\n")
	}()
	t.Cleanup(func() {
		close(over)
		_, _ = at.WriteString("x\nx\n") // ends a read still waiting
		<-done
		_, _ = at.Close(), release.Close()
	})
}

// The command text a launch really evaluates marks the row in the launcher's
// database, then the agent starts.
func TestAStartedRunIsMarkedInTheLaunchersDatabase(t *testing.T) {
	database, dir, start := joinedStart(t)
	row, finish := start()
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, row)
	require.NoError(t, err)
	require.NoError(t, finish())
	waitFor(t, "the agent", func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil })
	assert.Empty(t, storedAgentState(t, database, row), "the run before left no state")
	var since string
	require.NoError(t, database.QueryRow(`SELECT COALESCE(json_extract(agent_turns, '$.since'), '') FROM terminal_sessions WHERE id = ?`, row).Scan(&since))
	assert.NotEmpty(t, since)
}

// After the start is answered the run goes on in the session host: a later open
// finds that run, with the state a hook command recorded meanwhile, instead of
// starting another. The hook and finish run in this process with the launcher's
// config, so this does not show a hook called from the run's own environment,
// which reads the default config (target #3558).
func TestAnOpenKeepsAHostedRunAndItsState(t *testing.T) {
	database, dir, start := joinedStart(t)
	row, finish := start()
	require.NoError(t, finish())
	waitFor(t, "the agent", func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil })
	hosted := func() []sessionhost.SessionInfo {
		c, err := sessionhost.Dial(context.Background(), os.Getenv(sessionhost.SocketEnv))
		require.NoError(t, err)
		defer func() { _ = c.Close() }()
		l, err := c.List(context.Background())
		require.NoError(t, err)
		return l
	}
	before := hosted()
	require.Len(t, before, 1)
	require.False(t, before[0].Exited)

	s, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10)) // as in the run's environment
	id := s.AgentSessionID.String
	_, errOut, err := runOpenCodeHook(t, "session-state",
		envelope(t, "session.execution.started", "working", `{"sessionID":"`+id+`"}`, "session_id", id))
	require.NoError(t, err, errOut)
	require.Equal(t, "working", storedAgentState(t, database, row))
	assert.False(t, silentPlugin(t, database, row))

	t.Setenv(terminalSessionEnv, "") // the owner's own shell
	_, err = runSession(t, "resume", "--session", strconv.FormatInt(row, 10))
	require.NoError(t, err)
	assert.Equal(t, before, hosted())
	assert.Equal(t, "working", storedAgentState(t, database, row))
}

// The database stays busy past the mark's bound: the finish answers a failed
// start, the row says why, no agent ran.
func TestAStartOverABusyDatabaseIsAFailedStart(t *testing.T) {
	database, dir, start := joinedStart(t)
	finishLaunchWatch = time.Hour // ends with the run; restored by sessionHostForTest's cleanup
	row, finish := start()
	heldLock(t, database, dir)
	require.ErrorIs(t, finish(), sessionstart.ErrRunNotMarked)
	var failure string
	require.NoError(t, database.QueryRow(`SELECT agent_error FROM terminal_sessions WHERE id = ?`, row).Scan(&failure))
	assert.Equal(t, sessionstart.RunNotMarkedReason, failure)
	assert.NoFileExists(t, filepath.Join(dir, "started"))
}
