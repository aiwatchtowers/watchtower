package cmd

import (
	"encoding/json"
	"net"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/codexrun"
	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
)

// relayHost is a session host that knows codex-run's relay (it announces
// FeatureRouteThread): it answers RouteThread with thread (never, when
// silent) and records every RegisterRoute and every RouteThread token.
type relayHost struct {
	thread string
	silent bool
	routes chan sessionhost.RegisterRouteMsg
	asks   chan string
}

func newRelayHost(thread string) *relayHost {
	return &relayHost{thread: thread, routes: make(chan sessionhost.RegisterRouteMsg, 8), asks: make(chan string, 8)}
}

func (h *relayHost) serve(nc net.Conn) {
	if ft, _, err := sessionhost.ReadFrame(nc); err != nil || ft != sessionhost.Hello {
		return
	}
	hello, _ := json.Marshal(sessionhost.HelloMsg{Version: sessionhost.ProtocolVersion, Features: []string{sessionhost.FeatureRouteThread}})
	if sessionhost.WriteFrame(nc, sessionhost.HelloOK, hello) != nil {
		return
	}
	for {
		ft, p, err := sessionhost.ReadFrame(nc)
		if err != nil {
			return
		}
		switch ft {
		case sessionhost.RouteThread:
			var m sessionhost.RouteThreadMsg
			_ = json.Unmarshal(p, &m)
			h.asks <- m.RunToken
			if h.silent {
				continue
			}
			reply, _ := json.Marshal(sessionhost.RouteThreadReplyMsg{Thread: h.thread})
			_ = sessionhost.WriteFrame(nc, sessionhost.RouteThreadReply, reply)
		case sessionhost.RegisterRoute:
			var m sessionhost.RegisterRouteMsg
			_ = json.Unmarshal(p, &m)
			h.routes <- m
			_ = sessionhost.WriteFrame(nc, sessionhost.RouteRegistered, nil)
		default:
			return
		}
	}
}

func (h *relayHost) noRoute(t *testing.T) {
	t.Helper()
	select {
	case m := <-h.routes:
		t.Errorf("the hook registered %+v under codex-run", m)
	default:
	}
}

// P1: under codex-run its relay is the run's only writer of the address; the
// hook registers nothing on a host that takes the relay's registrations. On
// an older host it registers as before (TestHookRegistersOwnConversation's
// codex cases, whose host announces no feature).
func TestCodexHookUnderCodexRunDoesNotRegister(t *testing.T) {
	for _, tc := range []struct{ stored, source, id string }{
		{"", "startup", codexTUISession},
		{codexTUISession, "startup", codexTUISession},
		{codexTUISession, "resume", codexTUISession},
		{codexTUISession, "clear", briefClearedID},
		{codexTUISession, "compact", codexTUISession},
		{briefClearedID, "startup", codexTUISession}, // the screen's /new
	} {
		t.Run(tc.source+" stored "+strconv.FormatBool(tc.stored != ""), func(t *testing.T) {
			setRouteEnv(t)
			h := newRelayHost(tc.id)
			fakeRouteHost(t, h.serve)
			_, errOut := codexStart(t, tc.stored, tc.source, tc.id)
			assert.Empty(t, errOut)
			h.noRoute(t)
		})
	}
	t.Run("plain codex dials no host", func(t *testing.T) {
		setRouteEnv(t)
		t.Setenv(codexrun.SocketEnv, "")
		h := newRelayHost(briefClearedID)
		dials := fakeRouteHost(t, h.serve)
		_, errOut := codexStart(t, codexTUISession, "clear", briefClearedID)
		assert.Empty(t, errOut)
		assert.Zero(t, dials.dials)
	})
}

// codexStartupOnto is a codex row storing stored, its watch issue set, that
// gets a startup of codexTUISession from the fixture.
func codexStartupOnto(t *testing.T, stored string) (database *db.DB, row int64, run func() (string, string)) {
	t.Helper()
	database, pid, row := codexRowFixture(t, stored)
	storeCodexState(t, database, pid, row, stored, agentStateWorking)
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_watch_issue = ?, agent_watch_issue_at = ? WHERE id = ?`,
		db.WatchIssueUnreadable, time.Now().Add(-time.Minute), row)
	require.NoError(t, err)
	return database, row, func() (string, string) {
		return runCodexHook(t, string(codexHookFixture(t, "session_start_startup")), "brief", "--agent", "codex")
	}
}

func ignoredStart(row int64) string {
	return "watchtower: codex SessionStart (startup) ignored: terminal session " + strconv.FormatInt(row, 10) +
		" stores session " + briefClearedID + ", the hook came from session " + codexTUISession + "\n"
}

// P32: a startup of another id moves the row only when it is the thread
// codex-run's relay registered: the screen's /new, not a nested `codex exec`.
func TestCodexStartupMovesTheRowToTheRouteThread(t *testing.T) {
	t.Run("the screen's new thread", func(t *testing.T) {
		setRouteEnv(t)
		h := newRelayHost(codexTUISession)
		fakeRouteHost(t, h.serve)
		database, row, run := codexStartupOnto(t, briefClearedID)

		out, errOut := run()

		assert.Contains(t, out, "Watchtower workbench #")
		assert.Empty(t, errOut)
		assert.Equal(t, routeToken, <-h.asks)
		s := codexRow(t, database, row)
		assert.Equal(t, codexTUISession, s.ClaudeSessionID.String, "the row moves")
		assert.Equal(t, codexTUIRollout, s.TranscriptPath.String, "its transcript path is stored")
		assert.False(t, s.AgentState.Valid, "the old thread's state goes")
		assert.WithinDuration(t, time.Now(), s.AgentStateAt, time.Minute, "the run is marked")
		assert.Equal(t, []string{""}, queryValues(t, database,
			`SELECT COALESCE(agent_watch_issue, '') FROM terminal_sessions WHERE id = `+strconv.FormatInt(row, 10)), "the watch issue is cleared")
		h.noRoute(t)
	})
	t.Run("a nested codex exec", func(t *testing.T) {
		setRouteEnv(t)
		h := newRelayHost(briefClearedID) // the screen still shows the stored thread
		fakeRouteHost(t, h.serve)
		database, row, run := codexStartupOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Equal(t, before, rowSnapshot(t, database, row), "nothing moves")
		assert.Equal(t, ignoredStart(row), errOut)
		h.noRoute(t)
	})
	t.Run("the relay switches: no thread yet", func(t *testing.T) {
		setRouteEnv(t)
		h := newRelayHost("")
		fakeRouteHost(t, h.serve)
		database, row, run := codexStartupOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, ignoredStart(row), errOut)
	})
	t.Run("the host does not answer within the wait", func(t *testing.T) {
		setRouteEnv(t)
		database, row, run := codexStartupOnto(t, briefClearedID)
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
		assert.Equal(t, before, rowSnapshot(t, database, row), "today's plan: a foreign startup")
		assert.Equal(t, "watchtower: workbench brief: route thread not read: host_timeout\n"+ignoredStart(row), errOut)
	})
	t.Run("an older host is not asked", func(t *testing.T) {
		setRouteEnv(t)
		fakeRouteHost(t, func(nc net.Conn) {
			if answerHello(nc) {
				if ft, _, err := sessionhost.ReadFrame(nc); err == nil {
					t.Errorf("the old host was sent frame %#x", ft)
				}
			}
		})
		database, row, run := codexStartupOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, ignoredStart(row), errOut)
	})
	t.Run("plain codex is unchanged", func(t *testing.T) {
		setRouteEnv(t)
		t.Setenv(codexrun.SocketEnv, "")
		h := newRelayHost(codexTUISession)
		dials := fakeRouteHost(t, h.serve)
		database, row, run := codexStartupOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)

		_, errOut := run()

		assert.Zero(t, dials.dials)
		assert.Equal(t, before, rowSnapshot(t, database, row))
		assert.Equal(t, ignoredStart(row), errOut)
	})
}

// codex-run's relay registers through the host the run's environment names;
// outside such a run it has nothing to register with.
func TestCodexRunRegistersTheRelaysThread(t *testing.T) {
	t.Run("a run of the host", func(t *testing.T) {
		setRouteEnv(t)
		h := newRelayHost("")
		fakeRouteHost(t, h.serve)
		register := codexRunRegister(os.Getenv)
		require.NotNil(t, register)
		register(t.Context(), "/s/cx-00000001", "")
		register(t.Context(), "/s/cx-00000001", codexTUISession)
		for _, thread := range []string{"", codexTUISession} {
			assert.Equal(t, sessionhost.RegisterRouteMsg{
				RunToken: routeToken, Kind: sessionagent.RouteCodexAppServer, Socket: "/s/cx-00000001", Conversation: thread,
			}, <-h.routes)
		}
	})
	t.Run("an older host is sent nothing", func(t *testing.T) {
		setRouteEnv(t)
		fakeRouteHost(t, func(nc net.Conn) {
			if answerHello(nc) {
				if ft, _, err := sessionhost.ReadFrame(nc); err == nil {
					t.Errorf("the old host was sent frame %#x", ft)
				}
			}
		})
		codexRunRegister(os.Getenv)(t.Context(), "/s/cx-00000001", codexTUISession)
	})
	for _, missing := range []string{sessionhost.RunTokenEnv, sessionhost.RunHostSocketEnv} {
		t.Run("without "+missing, func(t *testing.T) {
			setRouteEnv(t)
			fakeRouteHost(t, nil)
			t.Setenv(missing, "")
			assert.Nil(t, codexRunRegister(os.Getenv))
		})
	}
}
