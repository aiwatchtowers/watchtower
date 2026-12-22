package cmd

import (
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/codexrun"
	"watchtower/internal/db"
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
		assert.Equal(t, codexTUISession, s.ClaudeSessionID.String, "the row moves")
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
			assert.Equal(t, time.Second, time.Since(start), "it waits the one limit for its own id")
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
			assert.Equal(t, time.Second, time.Since(start), "exactly the one limit")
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
