package cmd

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/codex/codexrun"
	"watchtower/internal/sessionhost"
)

// codexPromptOnto is a codex row storing stored, working on it with its
// watch issue set, that gets a main-thread UserPromptSubmit of
// codexTUISession: the first prompt after an in-screen /resume when stored
// is another thread.
func codexPromptOnto(t *testing.T, stored string) (database *db.DB, row int64, run func() (string, string)) {
	t.Helper()
	database, pid, row := codexRowFixture(t, stored)
	storeCodexState(t, database, pid, row, stored, agentStateWaiting)
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_watch_issue = ?, agent_watch_issue_at = ? WHERE id = ?`,
		db.WatchIssueUnreadable, time.Now().Add(-time.Minute), row)
	assert.NoError(t, err)
	return database, row, func() (string, string) {
		return runCodexHook(t, string(codexHookFixture(t, "user_prompt_submit")), "session-state", "--agent", "codex")
	}
}

func ignoredPrompt(row int64) string {
	return "watchtower: codex UserPromptSubmit ignored: terminal session " + strconv.FormatInt(row, 10) +
		" stores session " + briefClearedID + ", the hook came from session " + codexTUISession + "\n"
}

func watchIssue(t *testing.T, database *db.DB, row int64) []string {
	t.Helper()
	return queryValues(t, database,
		`SELECT COALESCE(agent_watch_issue, '') FROM terminal_sessions WHERE id = `+strconv.FormatInt(row, 10))
}

// P32: an in-screen /resume runs no SessionStart, so under codex-run the
// resumed thread's first prompt moves the row when it is the thread the
// relay registered; any other id, a hook outside codex-run, or a host that
// does not tell leaves the row as it was.
func TestCodexPromptMovesTheRowToTheRouteThread(t *testing.T) {
	t.Run("after /resume the first prompt moves the row", func(t *testing.T) {
		setRouteEnv(t)
		h := newRelayHost(codexTUISession)
		fakeRouteHost(t, h.serve)
		database, row, run := codexPromptOnto(t, briefClearedID)

		out, errOut := run()

		assert.Empty(t, out)
		assert.Empty(t, errOut)
		if assert.Len(t, h.asks, 1, "the host is asked once") {
			assert.Equal(t, routeToken, <-h.asks)
		}
		s := codexRow(t, database, row)
		assert.Equal(t, codexTUISession, s.AgentSessionID.String, "the row moves")
		assert.Equal(t, codexTUIRollout, s.TranscriptPath.String, "the resumed thread's transcript path is stored")
		assert.Equal(t, agentStateWorking, s.AgentState.String, "the prompt is recorded on the resumed thread")
		assert.Equal(t, []string{""}, watchIssue(t, database, row), "the watch issue is cleared")
		h.noRoute(t)
	})
	t.Run("an id that is not the route thread moves nothing", func(t *testing.T) {
		setRouteEnv(t)
		database, row, run := codexPromptOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)
		var errOut string
		synctest.Test(t, func(t *testing.T) {
			fakeRouteHost(t, newRelayHost(briefClearedID).serve) // a nested run's prompt
			start := time.Now()
			_, errOut = run()
			assert.Equal(t, promptRouteWait, time.Since(start), "it waits the one limit for its own id")
		})

		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, ignoredPrompt(row), errOut, "the foreign-session note stays")
	})
	t.Run("the row already holds the id: no dial", func(t *testing.T) {
		setRouteEnv(t)
		dials := fakeRouteHost(t, newRelayHost(codexTUISession).serve)
		database, row, run := codexPromptOnto(t, codexTUISession)

		_, errOut := run()

		assert.Empty(t, errOut)
		assert.Zero(t, dials.dials, "a prompt of the row's own session never dials")
		assert.Equal(t, agentStateWorking, codexRow(t, database, row).AgentState.String)
	})
	t.Run("plain codex is unchanged", func(t *testing.T) {
		setRouteEnv(t)
		t.Setenv(codexrun.SocketEnv, "")
		dials := fakeRouteHost(t, newRelayHost(codexTUISession).serve)
		database, row, run := codexPromptOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Zero(t, dials.dials)
		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, ignoredPrompt(row), errOut)
	})
	t.Run("the host is gone", func(t *testing.T) {
		setRouteEnv(t)
		t.Setenv(sessionhost.RunHostSocketEnv, filepath.Join(t.TempDir(), "gone.sock"))
		database, row, run := codexPromptOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, "watchtower: session state: route thread not read: host_unreachable\n"+ignoredPrompt(row), errOut)
	})
	t.Run("the host does not answer: the hook answers within the limit", func(t *testing.T) {
		setRouteEnv(t)
		database, row, run := codexPromptOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)
		var errOut string
		synctest.Test(t, func(t *testing.T) {
			h := newRelayHost(codexTUISession)
			h.silent = true
			fakeRouteHost(t, h.serve)
			start := time.Now()
			_, errOut = run()
			assert.Equal(t, promptRouteWait, time.Since(start), "exactly the one limit")
		})

		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, "watchtower: session state: route thread not read: host_timeout\n"+ignoredPrompt(row), errOut)
	})
	t.Run("a host without route_thread is not asked", func(t *testing.T) {
		setRouteEnv(t)
		fakeRouteHost(t, func(nc net.Conn) {
			if answerHello(nc) {
				if ft, _, err := sessionhost.ReadFrame(nc); err == nil {
					t.Errorf("the old host was sent frame %#x", ft)
				}
			}
		})
		database, row, run := codexPromptOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, ignoredPrompt(row), errOut)
	})
}

// codexEventOf is the recorded codex hook payload name with fields set over it.
func codexEventOf(t *testing.T, name string, set map[string]any) string {
	t.Helper()
	var ev map[string]any
	require.NoError(t, json.Unmarshal(codexHookFixture(t, name), &ev))
	for k, v := range set {
		ev[k] = v
	}
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	return string(raw)
}

// A prompt comes after the screen shows its thread, so it waits only for the
// host to take the relay's registration (promptRouteWait, not a full
// second): a host that takes it a moment late still moves the row.
func TestCodexPromptRouteWait(t *testing.T) {
	setRouteEnv(t)
	database, row, run := codexPromptOnto(t, briefClearedID)
	synctest.Test(t, func(t *testing.T) {
		h := newRelayHost(codexTUISession)
		h.before = []string{"", briefClearedID} // switching, then not yet taken
		fakeRouteHost(t, h.serve)
		start := time.Now()
		_, errOut := run()
		assert.Empty(t, errOut)
		assert.Less(t, time.Since(start), promptRouteWait, "it answers as soon as the host has the thread")
	})
	s := codexRow(t, database, row)
	assert.Equal(t, codexTUISession, s.AgentSessionID.String)
	assert.Equal(t, codexTUIRollout, s.TranscriptPath.String)
	assert.Less(t, promptRouteWait, registerRouteWait, "a prompt never waits a SessionStart's bound")
}

// The move, the run's mark and the transcript path are one transaction: a
// write that fails part-way leaves the row on its old id, so the next prompt
// finds the id still to move and makes the whole move again. Before, the id
// committed alone and the row stayed on the new thread with no transcript
// path for good: the next prompt's id matched and nothing repaired it.
func TestCodexPromptMoveIsOneTransaction(t *testing.T) {
	setRouteEnv(t)
	h := newRelayHost(codexTUISession)
	fakeRouteHost(t, h.serve)
	database, row, run := codexPromptOnto(t, briefClearedID)
	before := rowSnapshot(t, database, row)
	_, err := database.Exec(`CREATE TRIGGER fail_path BEFORE UPDATE OF agent_transcript_path ON terminal_sessions
		WHEN NEW.agent_transcript_path IS NOT NULL BEGIN SELECT RAISE(ABORT, 'injected path failure'); END`)
	require.NoError(t, err)

	_, errOut := run()

	assert.Contains(t, errOut, "watchtower: session state: row not moved to the resumed thread: storing the transcript path:")
	assert.Contains(t, errOut, "injected path failure")
	assert.Equal(t, before, rowSnapshot(t, database, row), "nothing of the move is left")

	_, err = database.Exec(`DROP TRIGGER fail_path`)
	require.NoError(t, err)
	_, errOut = run()

	assert.Empty(t, errOut)
	assert.Len(t, h.asks, 2, "the next prompt asks again: the id is still to move")
	s := codexRow(t, database, row)
	assert.Equal(t, codexTUISession, s.AgentSessionID.String, "the next prompt moves the row")
	assert.Equal(t, codexTUIRollout, s.TranscriptPath.String, "with its transcript path")
	assert.Equal(t, agentStateWorking, s.AgentState.String)
}

// Only a main-thread prompt moves the row: a subagent's prompt, and the
// other state events, of the route thread neither move it nor ask the host.
func TestCodexOnlyMainPromptFollowsTheRouteThread(t *testing.T) {
	for name, payload := range map[string]func(t *testing.T) string{
		"a subagent prompt": func(t *testing.T) string {
			return codexEventOf(t, "user_prompt_submit", map[string]any{"agent_id": "agent-1", "agent_type": "worker"})
		},
		"a tool result":       func(t *testing.T) string { return string(codexHookFixture(t, "post_tool_use")) },
		"a permission dialog": func(t *testing.T) string { return string(codexHookFixture(t, "permission_request")) },
	} {
		t.Run(name, func(t *testing.T) {
			setRouteEnv(t)
			dials := fakeRouteHost(t, newRelayHost(codexTUISession).serve)
			database, row, _ := codexPromptOnto(t, briefClearedID)
			before := rowSnapshot(t, database, row)

			runCodexHook(t, payload(t), "session-state", "--agent", "codex")

			assert.Zero(t, dials.dials, "the host is not asked")
			assert.Equal(t, before, rowSnapshot(t, database, row), "the row stays on its thread")
		})
	}
}

// An unchanged compaction of the row's own session has nothing to store: it
// opens no write transaction (BEGIN IMMEDIATE), which a query_only handle
// refuses outright, so the start passes there. A compaction with a new
// transcript path does write.
func TestCodexUnchangedCompactionTakesNoWriteLock(t *testing.T) {
	database, _, id := codexRowFixture(t, codexTUISession)
	row := *codexRow(t, database, id)
	before := rowSnapshot(t, database, id)
	require.NoError(t, database.SetReadOnly())
	compact := hookEvent{SessionID: codexTUISession, Source: "compact"}

	require.NoError(t, applyLaunchSessionStart(database, row, compact, "", time.Now()))
	assert.Equal(t, before, rowSnapshot(t, database, id))

	compact.TranscriptPath = codexTUIRollout
	assert.Error(t, applyLaunchSessionStart(database, row, compact, "", time.Now()), "a path to store takes the write transaction")
}
