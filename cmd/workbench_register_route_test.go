package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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

const (
	routeToken  = "marker-run-token"
	routeSecret = "marker-messaging-token"
	routeSocket = "/tmp/acme/agent.sock"
)

// setRouteEnv is the environment of a hook in a run the host launched, both
// agents' channel variables set.
func setRouteEnv(t *testing.T) {
	t.Helper()
	t.Setenv(sessionhost.RunTokenEnv, routeToken)
	t.Setenv(messagingSocketEnv, routeSocket)
	t.Setenv(messagingTokenEnv, routeSecret)
	t.Setenv(codexrun.SocketEnv, routeSocket)
}

// routeHost is the session host a hook dials, over net.Pipe.
type routeHost struct {
	dials  int
	routes chan sessionhost.RegisterRouteMsg
}

// fakeRouteHost answers each connection with serve; nil accepts the route.
func fakeRouteHost(t *testing.T, serve func(nc net.Conn)) *routeHost {
	t.Helper()
	h := &routeHost{routes: make(chan sessionhost.RegisterRouteMsg, 8)}
	if serve == nil {
		serve = func(nc net.Conn) {
			if m, ok := readRoute(nc); ok {
				h.routes <- m
				_ = sessionhost.WriteFrame(nc, sessionhost.RouteRegistered, nil)
			}
		}
	}
	socket := filepath.Join(t.TempDir(), "host.sock")
	t.Setenv(sessionhost.RunHostSocketEnv, socket)
	prev := dialSessionHost
	t.Cleanup(func() { dialSessionHost = prev })
	dialSessionHost = func(ctx context.Context, path string) (*sessionhost.Client, error) {
		h.dials++
		if path != socket {
			t.Error("the hook dialled another socket than the host's")
		}
		hook, host := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = host.Close() }()
			serve(host)
		}()
		t.Cleanup(func() { _ = hook.Close(); <-done })
		return sessionhost.NewClient(ctx, hook)
	}
	return h
}

// readRoute answers Hello and reads the RegisterRoute after it.
func readRoute(nc net.Conn) (m sessionhost.RegisterRouteMsg, ok bool) {
	if !answerHello(nc) {
		return m, false
	}
	ft, p, err := sessionhost.ReadFrame(nc)
	if err != nil || ft != sessionhost.RegisterRoute {
		return m, false
	}
	return m, json.Unmarshal(p, &m) == nil
}

func answerHello(nc net.Conn, features ...string) bool {
	if ft, _, err := sessionhost.ReadFrame(nc); err != nil || ft != sessionhost.Hello {
		return false
	}
	b, err := json.Marshal(sessionhost.HelloMsg{Version: sessionhost.ProtocolVersion, Features: features})
	return err == nil && sessionhost.WriteFrame(nc, sessionhost.HelloOK, b) == nil
}

func (h *routeHost) wantOne(t *testing.T, want sessionhost.RegisterRouteMsg) {
	t.Helper()
	require.Equal(t, 1, h.dials)
	select {
	case got := <-h.routes:
		assert.True(t, got == want, "the registered address differs (%v)", got)
	default:
		t.Fatal("nothing was registered")
	}
}

// claudeStart runs Claude Code's SessionStart hook in a fresh row that holds
// briefLaunchID.
func claudeStart(t *testing.T, source, sessionID string) (out, errOut string) {
	t.Helper()
	_, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	return runBriefHook(t, pid, hookPayload(source, sessionID))
}

// codexStart is claudeStart for Codex; stored is the row's id, "" = none.
func codexStart(t *testing.T, stored, source, sessionID string) (out, errOut string) {
	t.Helper()
	codexRowFixture(t, stored)
	return runCodexHook(t, codexPayload(t, "session_start_startup",
		map[string]any{"source": source, "session_id": sessionID}), "brief", "--agent", "codex")
}

// P1: every start of the row's own conversation gives the host its address.
func TestHookRegistersOwnConversation(t *testing.T) {
	for _, tc := range []struct{ source, id string }{
		{"startup", briefLaunchID},
		{"resume", briefLaunchID},
		{"clear", briefClearedID},
		{"compact", briefLaunchID},
		{"compact", briefClearedID},
		{"fork", briefClearedID},
	} {
		t.Run("claude "+tc.source+" "+tc.id[:4], func(t *testing.T) {
			setRouteEnv(t)
			h := fakeRouteHost(t, nil)
			_, errOut := claudeStart(t, tc.source, tc.id)
			assert.Empty(t, errOut)
			h.wantOne(t, sessionhost.RegisterRouteMsg{
				RunToken: routeToken, Kind: sessionagent.RouteMessagingSocket, Socket: routeSocket,
				Secret: routeSecret, Conversation: tc.id, Transcript: "/tmp/x.jsonl",
			})
		})
	}
	// Codex's address is codex-run's relay's to register, never the hook's
	// (P1): TestCodexHookUnderCodexRunDoesNotRegister.
}

// P1: an agent the session's shell starts inherits the run token; its
// conversation is not the row's, so it registers nothing.
func TestHookOfANestedRunDoesNotRegister(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		setRouteEnv(t)
		h := fakeRouteHost(t, nil)
		out, _ := claudeStart(t, "startup", briefClearedID)
		assert.NotEmpty(t, out)
		assert.Zero(t, h.dials)
	})
	t.Run("codex", func(t *testing.T) {
		setRouteEnv(t)
		h := fakeRouteHost(t, nil)
		codexStart(t, codexTUISession, "startup", briefClearedID)
		assert.Empty(t, h.routes, "it may read the relay's thread, never register")
	})
	t.Run("claude in a codex row", func(t *testing.T) {
		setRouteEnv(t)
		h := fakeRouteHost(t, nil)
		_, pid, _ := codexRowFixture(t, codexTUISession)
		runBriefHook(t, pid, hookPayload("resume", briefClearedID))
		assert.Zero(t, h.dials)
	})
	t.Run("no session id", func(t *testing.T) {
		setRouteEnv(t)
		h := fakeRouteHost(t, nil)
		codexStart(t, "", "startup", "")
		assert.Zero(t, h.dials)
	})
}

// A /clear whose id write failed leaves the row on the old conversation:
// the host keeps the row's view, not the new conversation's address.
func TestHookOfALostMoveDoesNotRegister(t *testing.T) {
	setRouteEnv(t)
	h := fakeRouteHost(t, nil)
	prev := switchTerminalAgentSessionID
	t.Cleanup(func() { switchTerminalAgentSessionID = prev })
	switchTerminalAgentSessionID = func(*db.DB, int64, int64, string) (bool, error) {
		return false, errors.New("disk full")
	}
	out, errOut := claudeStart(t, "clear", briefClearedID)
	assert.NotEmpty(t, out)
	assert.Contains(t, errOut, "disk full")
	assert.Zero(t, h.dials)
}

// No channel (an older agent, one the owner started without it) or no run
// token (a host from before this protocol, a plain terminal): no dial.
func TestHookWithoutAChannelDoesNotDial(t *testing.T) {
	for _, missing := range []string{sessionhost.RunTokenEnv, sessionhost.RunHostSocketEnv, messagingSocketEnv, messagingTokenEnv} {
		t.Run("claude without "+missing, func(t *testing.T) {
			setRouteEnv(t)
			h := fakeRouteHost(t, nil)
			t.Setenv(missing, "")
			_, errOut := claudeStart(t, "startup", briefLaunchID)
			assert.Zero(t, h.dials)
			assert.Empty(t, errOut)
		})
	}
	for _, missing := range []string{sessionhost.RunTokenEnv, sessionhost.RunHostSocketEnv, codexrun.SocketEnv} {
		t.Run("codex without "+missing, func(t *testing.T) {
			setRouteEnv(t)
			h := fakeRouteHost(t, nil)
			t.Setenv(missing, "")
			_, errOut := codexStart(t, codexTUISession, "startup", codexTUISession)
			assert.Zero(t, h.dials)
			assert.Empty(t, errOut)
		})
	}
}

// A session of a host on another socket than the default registers there: the
// hook uses the environment that host gave its child.
func TestHookRegistersAtItsOwnHost(t *testing.T) {
	socket := sessionHostForTest(t)
	t.Setenv(sessionhost.SocketEnv, filepath.Join(t.TempDir(), "default.sock"))
	nc, err := net.Dial("unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = nc.Close() })
	send := func(ft sessionhost.FrameType, v any) {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		require.NoError(t, sessionhost.WriteFrame(nc, ft, b))
	}
	send(sessionhost.Hello, sessionhost.HelloMsg{Version: sessionhost.ProtocolVersion})
	// The child prints what its host gave it; it never lands in a file.
	send(sessionhost.Launch, sessionhost.LaunchReq{Row: 1, Run: "r1", Agent: "claude", Executable: "/bin/sh",
		Args: []string{"-c", `printf 'env<%s|%s>' "$WATCHTOWER_RUN_TOKEN" "$WATCHTOWER_RUN_HOST_SOCKET"; exec cat`},
		Env:  []string{"PATH=/usr/bin:/bin"}, Cwd: filepath.Dir(socket), Rows: 24, Cols: 80})
	if deadline, ok := t.Deadline(); ok {
		require.NoError(t, nc.SetReadDeadline(deadline))
	}
	childEnv := regexp.MustCompile(`env<([0-9a-f]{64})\|([^>]*)>`)
	var seen []byte
	var m [][]byte
	for m == nil {
		ft, p, err := sessionhost.ReadFrame(nc)
		require.NoError(t, err)
		switch ft {
		case sessionhost.Output:
			seen = append(seen, p...)
			m = childEnv.FindSubmatch(seen)
		case sessionhost.Error, sessionhost.Exit:
			t.Fatalf("frame %#x before the child's environment: %s", ft, p)
		default: // Launched
		}
	}
	token, host := string(m[1]), string(m[2])
	require.Equal(t, socket, host)

	setRouteEnv(t)
	t.Setenv(sessionhost.RunTokenEnv, token)
	t.Setenv(sessionhost.RunHostSocketEnv, host)
	var dialled []string
	prev := dialSessionHost
	t.Cleanup(func() { dialSessionHost = prev })
	dialSessionHost = func(ctx context.Context, path string) (*sessionhost.Client, error) {
		dialled = append(dialled, path)
		return prev(ctx, path)
	}
	_, errOut := claudeStart(t, "startup", briefLaunchID)
	assert.Empty(t, errOut, "the host took the registration")
	assert.Equal(t, []string{socket}, dialled)
}

// P3: a panic in the registration costs the line, not the brief.
func TestBriefPrintsWhenRegistrationPanics(t *testing.T) {
	briefTwice(t, setRouteEnv, func(t *testing.T, run func() (string, string)) (string, string) {
		fakeRouteHost(t, nil)
		dialSessionHost = func(context.Context, string) (*sessionhost.Client, error) { panic(routeSecret) }
		out, errOut := run()
		assert.Contains(t, errOut, "internal_error")
		assert.NotContains(t, errOut, routeSecret)
		return out, errOut
	})
}

// briefTwice prints a row's brief without a channel, then with one, for each
// agent; between sets up the second run. The second run costs one stderr
// line more than the first. Codex's hook reaches the host only for the
// relay's thread, on a startup of another id than the row's.
func briefTwice(t *testing.T, between func(t *testing.T), second func(t *testing.T, run func() (string, string)) (string, string)) {
	t.Helper()
	t.Run("claude", func(t *testing.T) {
		_, pid, row := briefSessionFixture(t)
		t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
		run := func() (string, string) { return runBriefHook(t, pid, hookPayload("startup", briefLaunchID)) }
		plain, _ := run()
		between(t)
		out, errOut := second(t, run)
		require.NotEmpty(t, plain)
		assert.Equal(t, plain, out)
		assert.Equal(t, 1, strings.Count(errOut, "\n"), "one line: %q", errOut)
	})
	t.Run("codex", func(t *testing.T) {
		codexRowFixture(t, briefClearedID)
		run := func() (string, string) {
			return runCodexHook(t, string(codexHookFixture(t, "session_start_startup")), "brief", "--agent", "codex")
		}
		plain, plainErr := run()
		between(t)
		out, errOut := second(t, run)
		require.NotEmpty(t, plain)
		assert.Equal(t, plain, out)
		assert.Equal(t, strings.Count(plainErr, "\n")+1, strings.Count(errOut, "\n"), "one line more: %q", errOut)
	})
}

// P3.
func TestBriefPrintsWhenHostIsAbsent(t *testing.T) {
	briefTwice(t, func(t *testing.T) {
		setRouteEnv(t)
		t.Setenv(sessionhost.RunHostSocketEnv, filepath.Join(t.TempDir(), "none.sock"))
	}, func(t *testing.T, run func() (string, string)) (string, string) {
		out, errOut := run()
		assert.Contains(t, errOut, "host_unreachable")
		return out, errOut
	})
}

// P3: a host that stops answering, at Hello or after it, costs the start
// exactly the one limit.
func TestBriefPrintsWhenHostDoesNotAnswer(t *testing.T) {
	hold := func(nc net.Conn) {
		for {
			if _, _, err := sessionhost.ReadFrame(nc); err != nil {
				return
			}
		}
	}
	for name, serve := range map[string]func(net.Conn){
		"at hello": hold,
		"after hello": func(nc net.Conn) {
			if answerHello(nc, sessionhost.FeatureRouteThread) { // asked for the relay's thread too
				hold(nc)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			briefTwice(t, setRouteEnv, func(t *testing.T, run func() (string, string)) (out, errOut string) {
				synctest.Test(t, func(t *testing.T) {
					fakeRouteHost(t, serve)
					start := time.Now()
					out, errOut = run()
					assert.Equal(t, time.Second, time.Since(start))
				})
				assert.Contains(t, errOut, "host_timeout")
				return out, errOut
			})
		})
	}
}

// P2: whatever the host does, neither token reaches the hook's output, its
// log or the database.
func TestRegisterFailureWritesNoSecret(t *testing.T) {
	// request reads the hook's request after a hello of a host that knows the
	// relay: a Claude registration or Codex's read of the relay's thread.
	request := func(nc net.Conn) (m sessionhost.RegisterRouteMsg, ok bool) {
		if !answerHello(nc, sessionhost.FeatureRouteThread) {
			return m, false
		}
		ft, p, err := sessionhost.ReadFrame(nc)
		if err != nil || (ft != sessionhost.RegisterRoute && ft != sessionhost.RouteThread) {
			return m, false
		}
		return m, json.Unmarshal(p, &m) == nil
	}
	refuse := func(code string) func(net.Conn) {
		return func(nc net.Conn) {
			if m, ok := request(nc); ok {
				b, _ := json.Marshal(sessionhost.ErrorMsg{Message: m.RunToken + m.Secret, Code: code})
				_ = sessionhost.WriteFrame(nc, sessionhost.Error, b)
			}
		}
	}
	for _, tc := range []struct {
		name  string
		serve func(net.Conn)
		code  string
	}{
		{"unknown run", refuse(sessionhost.ErrorUnknownRun), "unknown_run"},
		{"bad route", refuse(sessionhost.ErrorBadRoute), "bad_route"},
		{"a host echoing the request", refuse(routeToken + routeSecret), "host_refused"},
		{"closed in the middle", func(nc net.Conn) { request(nc) }, "host_unreachable"},
	} {
		check := func(t *testing.T, database *db.DB, run func() (string, string)) {
			var logged bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(prev) })
			setRouteEnv(t)
			h := fakeRouteHost(t, tc.serve)
			out, errOut := run()
			require.Equal(t, 1, h.dials)
			assert.Contains(t, errOut, tc.code)
			for where, s := range map[string]string{
				"stdout": out, "stderr": errOut, "log": logged.String(), "database": databaseText(t, database),
			} {
				if strings.Contains(s, routeToken) || strings.Contains(s, routeSecret) {
					t.Errorf("%s carries a token", where)
				}
			}
		}
		t.Run("claude "+tc.name, func(t *testing.T) {
			database, pid, row := briefSessionFixture(t)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			check(t, database, func() (string, string) {
				return runBriefHook(t, pid, hookPayload("clear", briefClearedID))
			})
		})
		t.Run("codex "+tc.name, func(t *testing.T) {
			database, _, _ := codexRowFixture(t, briefClearedID) // asks for the relay's thread
			check(t, database, func() (string, string) {
				return runCodexHook(t, string(codexHookFixture(t, "session_start_startup")), "brief", "--agent", "codex")
			})
		})
	}
}

// databaseText is every value of every table.
func databaseText(t *testing.T, database *db.DB) string {
	t.Helper()
	var sb strings.Builder
	for _, name := range queryValues(t, database, `SELECT name FROM sqlite_master WHERE type = 'table'`) {
		for _, v := range queryValues(t, database, fmt.Sprintf(`SELECT * FROM %q`, name)) {
			sb.WriteString(v + "\n")
		}
	}
	require.Contains(t, sb.String(), "/tmp/acme", "the dump reads the rows")
	return sb.String()
}

func queryValues(t *testing.T, database *db.DB, query string) (values []string) {
	t.Helper()
	rows, err := database.Query(query)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	require.NoError(t, err)
	for rows.Next() {
		row := make([]any, len(cols))
		into := make([]any, len(cols))
		for i := range row {
			into[i] = &row[i]
		}
		require.NoError(t, rows.Scan(into...))
		for _, v := range row {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			values = append(values, fmt.Sprint(v))
		}
	}
	require.NoError(t, rows.Err())
	return values
}
