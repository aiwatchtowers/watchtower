package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/proctest"
	"watchtower/internal/providers/transport"
)

// cliTreeStub is a fake provider CLI named name (codex or claude) that
// answers --version with version and otherwise drains its stdin in the
// background and starts a grandchild (a
// background sleep, which a non-interactive shell runs with SIGINT ignored,
// holding the CLI's stdout) and waits for it. It writes its own pid to
// <dir>/stub.pid and the grandchild's to <dir>/grandchild once it is running.
func cliTreeStub(t *testing.T, name, version string) (bin string, grandchild func() int) {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild")
	stubPidFile := filepath.Join(dir, "stub.pid")
	bin = filepath.Join(dir, name)
	script := "#!/bin/sh\n" +
		`case "$1" in --version) echo "` + version + `"; exit 0;; esac` + "\n" +
		"echo $$ > " + stubPidFile + "\n" +
		// In the background: a gated stream-json run (#2595 Task 8) keeps
		// the CLI's stdin open for its control answers, so EOF never comes.
		"cat > /dev/null &\n" +
		"sleep 30 &\n" +
		"echo $! > " + pidFile + ".tmp; mv " + pidFile + ".tmp " + pidFile + "\n" +
		"wait\n"
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o755))
	readPid := func(path string) int {
		b, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
	grandchild = func() int { return readPid(pidFile) }
	t.Cleanup(func() {
		// The stub's group when it has one (the fixed wiring), and both
		// pids by name either way (an unfixed run left them in ours).
		var killed []int
		if pid := readPid(stubPidFile); pid > 0 {
			if pgid, err := syscall.Getpgid(pid); err == nil && pgid == pid {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			_ = syscall.Kill(pid, syscall.SIGKILL)
			killed = append(killed, pid)
		}
		if pid := grandchild(); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			killed = append(killed, pid)
		}
		// Wait until both have exited, so no stub outlives the test. The
		// stub is this process's child, reaped by the query's own goroutine
		// (assertTreeDiesOnCancel waits for that query to end); the
		// grandchild is init's. Exited, not reaped: a test that failed
		// before the query ended must not hang here on a reap.
		for _, pid := range killed {
			proctest.WaitProcessExit(t, pid)
		}
	})
	return bin, grandchild
}

// assertTreeDiesOnCancel runs one streaming query on p, cancels it once the
// stub's grandchild is up, and requires the query to end with the
// grandchild dead.
func assertTreeDiesOnCancel(t *testing.T, p ai.Provider, grandchild func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	textCh, errCh, sidCh := p.Query(ctx, "sys", "hi", "")
	done := make(chan struct{})
	go func() {
		for range textCh {
		}
		for range errCh {
		}
		for range sidCh {
		}
		close(done)
	}()
	waitFor(t, "the stub's grandchild", func() bool { return grandchild() > 0 })
	pid := grandchild()
	cancel()
	// The query ends only once no descendant holds its stdout any more.
	<-done
	proctest.WaitProcessExit(t, pid) // the CLI's grandchild gone after the cancel
}

// groupTestConfig is a workspace whose provider runs the stub bin, with
// routed set a tool-router fallback to the other CLI.
func groupTestConfig(t *testing.T, provider, bin string, routed bool) (*config.Config, *db.DB, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: provider}}
	other := "codex"
	if provider == "codex" {
		cfg.CodexPath, other = bin, "claude"
	} else {
		cfg.ClaudePath = bin
	}
	if routed {
		cfg.AI.Fallback.Enabled, cfg.AI.Fallback.Provider = true, other
	}
	dbPath := cfg.DBPath()
	database, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	return cfg, database, dbPath
}

// Stop/close of a codex chat session cancels the turn: codex's whole
// process tree dies, as the warm claude session's group does.
func TestCodexSessionClient_CancelKillsTheProcessTree(t *testing.T) {
	bin, grandchild := cliTreeStub(t, "codex", "codex-cli 0.200.0")
	cfg, database, dbPath := groupTestConfig(t, "codex", bin, false)
	c, err := codexSessionClient(sessionWiring{cfg: cfg, database: database, dbPath: dbPath, model: "m",
		mcpArgs: []string{"--chat", "--surface", "main"}})
	require.NoError(t, err)
	assertTreeDiesOnCancel(t, c, grandchild)
}

// `ai query` on codex — the embedded chats (--tools chat) and the
// read-folder code questions — ends the whole tree on a stop too.
func TestCodexQueryClient_CancelKillsTheProcessTree(t *testing.T) {
	queryClientTreeCases(t, "codex", "codex-cli 0.200.0")
}

// `ai query` on claude — the embedded chats (--tools chat), the read-folder
// code questions, and the same through the provider router — ends claude's
// whole tree on a stop, as the codex path does: its MCP servers and shells
// die with it.
func TestClaudeQueryClient_CancelKillsTheProcessTree(t *testing.T) {
	queryClientTreeCases(t, "claude", "2.1.0 (Claude Code)")
}

// queryClientTreeCases runs a cancelled `ai query` on provider — direct and
// through the tool router, with --tools chat and with a read folder — and
// asserts the stub CLI's grandchild dies with it.
func queryClientTreeCases(t *testing.T, provider, version string) {
	oldTools, oldModel := aiFlagTools, aiFlagModel
	t.Cleanup(func() { aiFlagTools, aiFlagModel = oldTools, oldModel })
	for _, tc := range []struct {
		name   string
		tools  string
		model  string
		routed bool
	}{
		{name: "tools=chat", tools: "chat", model: "m"},
		{name: "read-folder", model: "m"},
		{name: "routed tools=chat", tools: "chat", routed: true},
		{name: "routed read-folder", routed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, grandchild := cliTreeStub(t, provider, version)
			cfg, _, dbPath := groupTestConfig(t, provider, bin, tc.routed)
			aiFlagTools, aiFlagModel = tc.tools, tc.model
			var opts transport.Options
			if tc.tools == "" {
				opts.ReadFolder = t.TempDir()
			}
			client, cleanup, err := newQueryClient(cfg, dbPath, opts)
			require.NoError(t, err)
			t.Cleanup(cleanup)
			if tc.routed {
				_, ok := client.(*toolRouteProvider)
				require.True(t, ok, "%T", client)
			}
			assertTreeDiesOnCancel(t, client, grandchild)
		})
	}
}
