package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// testBrowserSockEnv is the fake Desktop's socket a runCLIEnv subprocess
// dials (TestMain); production code never reads it.
const testBrowserSockEnv = "WATCHTOWER_TEST_BROWSER_SOCK"

// waitingServer is an `mcp` process with a browser_request call in flight.
type waitingServer struct {
	pid    int
	stdin  io.WriteCloser
	exited chan struct{}
	err    error         // its exit; read after exited
	output *bytes.Buffer // read after exited
}

func startWaitingServer(t *testing.T, database *db.DB, sock string, args ...string) *waitingServer {
	t.Helper()
	var dbPath string
	require.NoError(t, database.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&dbPath))
	p := &waitingServer{exited: make(chan struct{}), output: &bytes.Buffer{}}
	c := exec.Command(os.Args[0], append([]string{"mcp", "--db-path", dbPath}, args...)...)
	c.Env = append(os.Environ(), runCLIEnv+"=1", testBrowserSockEnv+"="+sock, "GORACE=atexit_sleep_ms=0")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Stdout, c.Stderr = p.output, p.output
	stdin, err := c.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, c.Start())
	p.pid, p.stdin = c.Process.Pid, stdin
	go func() {
		p.err = c.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		<-p.exited
	})
	for _, line := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_request","arguments":{"hosts":["example.com"],"reason":"read the acme docs"}}}`,
	} {
		_, err := fmt.Fprintln(stdin, line)
		require.NoError(t, err)
	}
	filed := func() bool {
		var n int
		return database.QueryRow(`SELECT COUNT(*) FROM browser_grants`).Scan(&n) == nil && n == 1
	}
	if !assert.Eventually(t, filed, 30*time.Second, 20*time.Millisecond) {
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		<-p.exited
		t.Fatalf("the call filed nothing: %s", p.output)
	}
	return p
}

// How the agent's side ends a server: the chat backend closes stdin, and
// sends SIGTERM two seconds later (chat.stopProc).
var serverStops = map[string]func(t *testing.T, p *waitingServer){
	"stdin closed": func(t *testing.T, p *waitingServer) { require.NoError(t, p.stdin.Close()) },
	"SIGTERM":      func(t *testing.T, p *waitingServer) { require.NoError(t, syscall.Kill(p.pid, syscall.SIGTERM)) },
}

func (p *waitingServer) exit(t *testing.T) {
	t.Helper()
	select {
	case <-p.exited:
	case <-time.After(20 * time.Second):
		t.Fatal("the server still runs")
	}
	assert.NoError(t, p.err, "%s", p.output)
}

// Spec §9.1: the agent process exiting ends the wait and withdraws a chat's
// card, whichever way its server is told.
func TestMCPBrowserRequest_ServerStopWithdrawsTheChatCard(t *testing.T) {
	for name, stop := range serverStops {
		t.Run(name, func(t *testing.T) {
			database, _, _, desk := browserVerbFixture(t)
			res, err := database.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('c', 1, 1)`)
			require.NoError(t, err)
			conv, err := res.LastInsertId()
			require.NoError(t, err)
			p := startWaitingServer(t, database, desk.Sock(), "--chat", "--chat-browser", "--surface", "main",
				"--conversation", strconv.FormatInt(conv, 10), "--turn", "turn-1")
			stop(t, p)
			p.exit(t)
			var status, reason string
			var ended sql.NullString
			require.NoError(t, database.QueryRow(`SELECT a.status, a.error, g.ended_at FROM browser_grants g
				JOIN agent_actions a ON a.id = g.action_id`).Scan(&status, &reason, &ended))
			assert.Equal(t, "failed", status)
			assert.Contains(t, reason, "withdrawn")
			assert.True(t, ended.Valid, "the grant row ended")
		})
	}
}

// A session's ask outlives its server: the next call takes it over.
func TestMCPBrowserRequest_ServerStopKeepsTheAsk(t *testing.T) {
	for name, stop := range serverStops {
		t.Run(name, func(t *testing.T) {
			database, wb, session, desk := browserVerbFixture(t)
			p := startWaitingServer(t, database, desk.Sock(), "--workbench", strconv.FormatInt(wb, 10))
			stop(t, p)
			p.exit(t)
			g, ok, err := database.LatestBrowserGrant(context.Background(), "session:"+strconv.FormatInt(session, 10))
			require.NoError(t, err)
			require.True(t, ok)
			assert.False(t, g.EndedAt.Valid)
			var status string
			require.NoError(t, database.QueryRow(`SELECT status FROM owner_asks WHERE id = ?`, g.AskID).Scan(&status))
			assert.Equal(t, "open", status)
		})
	}
}
