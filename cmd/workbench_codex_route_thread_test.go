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

	"watchtower/internal/db"
	"watchtower/internal/harness/codex/codexrun"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
)

// relayHost is a session host that knows codex-run's relay (it announces
// FeatureRouteThread): it answers RouteThread with thread (never, when
// silent; first with each of before, in order, when set) and records every
// RegisterRoute and every RouteThread token.
type relayHost struct {
	thread string
	before []string
	silent bool
	refuse string // a RegisterRoute is refused with this code
	routes chan sessionhost.RegisterRouteMsg
	asks   chan string
}

func newRelayHost(thread string) *relayHost {
	return &relayHost{thread: thread, routes: make(chan sessionhost.RegisterRouteMsg, 8), asks: make(chan string, 64)}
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
			thread := h.thread
			if len(h.before) > 0 {
				thread, h.before = h.before[0], h.before[1:]
			}
			reply, _ := json.Marshal(sessionhost.RouteThreadReplyMsg{Thread: thread})
			_ = sessionhost.WriteFrame(nc, sessionhost.RouteThreadReply, reply)
		case sessionhost.RegisterRoute:
			var m sessionhost.RegisterRouteMsg
			_ = json.Unmarshal(p, &m)
			h.routes <- m
			if h.refuse != "" {
				e, _ := json.Marshal(sessionhost.ErrorMsg{Message: h.refuse, Code: h.refuse})
				_ = sessionhost.WriteFrame(nc, sessionhost.Error, e)
				continue
			}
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

// codexStarts are the starts a codex row's hook sees under codex-run; asks
// is whether the hook asks the host for the relay's thread.
var codexStarts = []struct {
	stored, source, id string
	asks               bool
}{
	{"", "startup", codexTUISession, false},
	{codexTUISession, "startup", codexTUISession, false},
	{codexTUISession, "resume", codexTUISession, false},
	{codexTUISession, "clear", briefClearedID, false},
	{codexTUISession, "compact", codexTUISession, false},
	{briefClearedID, "startup", codexTUISession, true}, // the screen's /new
}

// P1: under codex-run its relay is the run's only writer of the address; the
// hook registers nothing and dials the host only to read the relay's thread.
func TestCodexHookUnderCodexRunDoesNotRegister(t *testing.T) {
	for _, tc := range codexStarts {
		t.Run(tc.source+" stored "+strconv.FormatBool(tc.stored != ""), func(t *testing.T) {
			setRouteEnv(t)
			h := newRelayHost(tc.id)
			dials := fakeRouteHost(t, h.serve)
			_, errOut := codexStart(t, tc.stored, tc.source, tc.id)
			assert.Empty(t, errOut)
			h.noRoute(t)
			assert.Equal(t, tc.asks, dials.dials == 1, "dials = %d", dials.dials)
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

// P1, P30: a host that takes native lines but not the relay's registrations
// (no FeatureRouteThread) is sent no Codex address by the hook nor by the
// relay, so it holds none and pastes every line.
func TestCodexOnAHostWithoutRouteThreadRegistersNothing(t *testing.T) {
	nativeOnly := func(t *testing.T) func(nc net.Conn) {
		return func(nc net.Conn) {
			if ft, _, err := sessionhost.ReadFrame(nc); err != nil || ft != sessionhost.Hello {
				return
			}
			hello, _ := json.Marshal(sessionhost.HelloMsg{Version: sessionhost.ProtocolVersion, Features: []string{
				sessionhost.FeaturePromptState, sessionhost.FeatureRowGuard, sessionhost.FeatureNativeLine,
			}})
			if sessionhost.WriteFrame(nc, sessionhost.HelloOK, hello) != nil {
				return
			}
			if ft, _, err := sessionhost.ReadFrame(nc); err == nil {
				t.Errorf("a host without route_thread was sent frame %#x", ft)
			}
		}
	}
	for _, tc := range codexStarts {
		t.Run("hook "+tc.source+" stored "+strconv.FormatBool(tc.stored != ""), func(t *testing.T) {
			setRouteEnv(t)
			fakeRouteHost(t, nativeOnly(t))
			_, errOut := codexStart(t, tc.stored, tc.source, tc.id)
			if tc.asks {
				assert.Contains(t, errOut, "ignored", "the start is planned as without codex-run")
			} else {
				assert.Empty(t, errOut)
			}
		})
	}
	t.Run("relay", func(t *testing.T) {
		setRouteEnv(t)
		fakeRouteHost(t, nativeOnly(t))
		register := relayRegister(os.Getenv, sessionagent.RouteAppServer)
		require.NotNil(t, register)
		for _, thread := range []string{"", codexTUISession} {
			assert.NoError(t, register(t.Context(), "/s/cx-00000001-n", thread, 1), "nothing to retry: the host takes no address")
		}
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
		assert.Equal(t, codexTUISession, s.AgentSessionID.String, "the row moves")
		assert.Equal(t, codexTUIRollout, s.TranscriptPath.String, "its transcript path is stored")
		assert.False(t, s.AgentState.Valid, "the old thread's state goes")
		assert.WithinDuration(t, time.Now(), s.AgentStateAt, time.Minute, "the run is marked")
		assert.Equal(t, []string{""}, queryValues(t, database,
			`SELECT COALESCE(agent_watch_issue, '') FROM terminal_sessions WHERE id = `+strconv.FormatInt(row, 10)), "the watch issue is cleared")
		h.noRoute(t)
	})
	t.Run("the relay registers the new thread after the hook asks", func(t *testing.T) {
		setRouteEnv(t)
		database, row, run := codexStartupOnto(t, briefClearedID)
		h := newRelayHost(codexTUISession)
		h.before = []string{"", briefClearedID} // switching, then still the old thread
		var errOut string
		synctest.Test(t, func(t *testing.T) {
			fakeRouteHost(t, h.serve)
			_, errOut = run()
		})

		assert.Empty(t, errOut)
		assert.Len(t, h.asks, 3, "asked until the startup's own id")
		assert.Equal(t, codexTUISession, codexRow(t, database, row).AgentSessionID.String, "the row moves")
	})
	t.Run("a nested codex exec", func(t *testing.T) {
		setRouteEnv(t)
		database, row, run := codexStartupOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)
		h := newRelayHost(briefClearedID) // the screen still shows the stored thread
		var errOut string
		synctest.Test(t, func(t *testing.T) {
			fakeRouteHost(t, h.serve)
			start := time.Now()
			_, errOut = run()
			assert.Equal(t, time.Second, time.Since(start), "it waits the whole limit for its own id")
		})

		assert.Equal(t, before, rowSnapshot(t, database, row), "nothing moves")
		assert.Equal(t, ignoredStart(row), errOut)
		h.noRoute(t)
	})
	t.Run("the relay switches: no thread yet", func(t *testing.T) {
		setRouteEnv(t)
		database, row, run := codexStartupOnto(t, briefClearedID)
		before := rowSnapshot(t, database, row)
		var errOut string
		synctest.Test(t, func(t *testing.T) {
			fakeRouteHost(t, newRelayHost("").serve)
			_, errOut = run()
		})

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
		register := relayRegister(os.Getenv, sessionagent.RouteAppServer)
		require.NotNil(t, register)
		require.NoError(t, register(t.Context(), "/s/cx-00000001", "", 1))
		require.NoError(t, register(t.Context(), "/s/cx-00000001", codexTUISession, 2))
		for i, thread := range []string{"", codexTUISession} {
			assert.Equal(t, sessionhost.RegisterRouteMsg{
				RunToken: routeToken, Kind: sessionagent.RouteAppServer, Socket: "/s/cx-00000001", Conversation: thread,
				Revision: uint64(i + 1),
			}, <-h.routes)
		}
	})
	// N2: a refusal is the host's answer and comes again: the relay does not
	// send it again. A run the host no longer knows takes nothing either.
	for code, want := range map[string]error{
		sessionhost.ErrorBadRoute:     codexrun.ErrRefused,
		sessionhost.ErrorRouteRefused: codexrun.ErrRefused,
		sessionhost.ErrorUnknownRun:   nil,
	} {
		t.Run("refused "+code, func(t *testing.T) {
			setRouteEnv(t)
			h := newRelayHost("")
			h.refuse = code
			fakeRouteHost(t, h.serve)
			err := relayRegister(os.Getenv, sessionagent.RouteAppServer)(t.Context(), "/s/cx-00000001", "", 1)
			if want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, want)
			assert.NotContains(t, err.Error(), routeToken)
		})
	}
	t.Run("an older host is sent nothing", func(t *testing.T) {
		setRouteEnv(t)
		fakeRouteHost(t, func(nc net.Conn) {
			if answerHello(nc) {
				if ft, _, err := sessionhost.ReadFrame(nc); err == nil {
					t.Errorf("the old host was sent frame %#x", ft)
				}
			}
		})
		assert.NoError(t, relayRegister(os.Getenv, sessionagent.RouteAppServer)(t.Context(), "/s/cx-00000001", codexTUISession, 1))
	})
	for _, missing := range []string{sessionhost.RunTokenEnv, sessionhost.RunHostSocketEnv} {
		t.Run("without "+missing, func(t *testing.T) {
			setRouteEnv(t)
			fakeRouteHost(t, nil)
			t.Setenv(missing, "")
			assert.Nil(t, relayRegister(os.Getenv, sessionagent.RouteAppServer))
		})
	}
}
