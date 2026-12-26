package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
)

// mcpProcess is a `watchtower mcp` process with this test as its client.
type mcpProcess struct {
	t      *testing.T
	pid    int
	stdin  io.WriteCloser
	lines  chan string // stdout, line by line; closed at its end
	exited chan struct{}
	err    error        // its exit; read after exited
	stderr bytes.Buffer // read after exited
	calls  int
}

// startMCP starts `mcp args…` in its own process group with a home of its
// own; env comes last.
func startMCP(t *testing.T, home string, env []string, args ...string) *mcpProcess {
	t.Helper()
	p := &mcpProcess{t: t, lines: make(chan string, 64), exited: make(chan struct{})}
	c := exec.Command(os.Args[0], append([]string{"mcp"}, args...)...)
	c.Env = append(append(os.Environ(), runCLIEnv+"=1", "GORACE=atexit_sleep_ms=0", "WATCHTOWER_CONFIG_PATH=", "HOME="+home), env...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Stderr = &p.stderr
	c.WaitDelay = 5 * time.Second
	var err error
	p.stdin, err = c.StdinPipe()
	require.NoError(t, err)
	stdout, err := c.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, c.Start())
	p.pid = c.Process.Pid
	go func() {
		defer close(p.exited)
		scan := bufio.NewScanner(stdout)
		scan.Buffer(nil, 4<<20)
		for scan.Scan() {
			p.lines <- scan.Text()
		}
		close(p.lines)
		p.err = c.Wait()
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		for range p.lines { //nolint:revive // unread output must not hold the reader
		}
		<-p.exited
	})
	return p
}

func (p *mcpProcess) send(line string) {
	p.t.Helper()
	_, err := fmt.Fprintln(p.stdin, line)
	require.NoError(p.t, err)
}

type mcpReply struct {
	ID     int
	Result struct {
		Tools   []struct{ Name string }
		Content []struct{ Text string }
		IsError bool
	}
	Error json.RawMessage
}

func (p *mcpProcess) request(method, params string) {
	p.t.Helper()
	p.calls++
	p.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, p.calls, method, params))
}

// ask sends a request and returns its reply; stdout carries nothing else.
func (p *mcpProcess) ask(method, params string) mcpReply {
	p.t.Helper()
	p.request(method, params)
	select {
	case line, ok := <-p.lines:
		if !ok {
			<-p.exited
			p.t.Fatalf("the server ended: %v\n%s", p.err, &p.stderr)
		}
		var r mcpReply
		require.NoError(p.t, json.Unmarshal([]byte(line), &r), line)
		require.Equal(p.t, p.calls, r.ID, line)
		require.Empty(p.t, r.Error, line)
		return r
	case <-time.After(30 * time.Second):
		p.t.Fatalf("no answer to %s", method)
		panic("unreachable")
	}
}

func (p *mcpProcess) initialize() {
	p.t.Helper()
	p.ask("initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}`)
}

// toolNames confirms the handshake and lists the tools.
func (p *mcpProcess) toolNames() []string {
	p.t.Helper()
	p.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	names := []string{}
	for _, tool := range p.ask("tools/list", `{}`).Result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func (p *mcpProcess) waitExit(within time.Duration) error {
	p.t.Helper()
	select {
	case <-p.exited:
		return p.err
	case <-time.After(within):
		p.t.Fatalf("the server still runs after %s", within)
		panic("unreachable")
	}
}

var folderToolNames = []string{foldertools.ToolList, foldertools.ToolRead, foldertools.ToolSearch}

func folderWithFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("needle\n"), 0o600))
	return dir
}

// databaseArgs are the arguments that give `mcp` a config and a new database.
func databaseArgs(t *testing.T) (dbPath string, args []string) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, fmt.Appendf(nil, "active_workspace: test\ndb:\n  schema_format: %d\n", db.CurrentSchemaFormat), 0o600))
	dbPath = filepath.Join(dir, "test.db")
	return dbPath, []string{"--config", cfg, "--db-path", dbPath}
}

func TestMCPFolder_RefusesEveryOtherFlag(t *testing.T) {
	folder := folderWithFile(t)
	dbPath := filepath.Join(t.TempDir(), "never.db")
	values := map[string]string{"bool": "true", "int64": "7", "string": "x", "stringSlice": "x"}
	refused := func(t *testing.T, want string, args ...string) {
		t.Helper()
		stdout, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, append([]string{"mcp"}, args...)...)
		require.ErrorContains(t, err, want, args)
		assert.Empty(t, stdout, args)
	}
	forms := map[string][]string{
		"beside":      {"--read-folder", folder, "--db-path", dbPath},
		"folder only": {"--read-folder", folder, "--folder-only"},
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			tried := 0
			mcpCmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
				switch f.Name {
				case "read-folder", "folder-only", "ready-file", "db-path", "help":
					return // --help serves nothing
				}
				value, ok := values[f.Value.Type()]
				require.True(t, ok, "a value for --%s (%s)", f.Name, f.Value.Type())
				refused(t, "drop --"+f.Name, append(slices.Clone(form), "--"+f.Name+"="+value)...)
				tried++
			})
			assert.Greater(t, tried, 10)
			// The old browser mode is no flag of mcp any more; if it returns,
			// the loop has it.
			refused(t, "--browser", append(slices.Clone(form), "--browser")...)
		})
	}
	refused(t, "drop --db-path", "--read-folder", folder, "--folder-only", "--db-path", dbPath)
	refused(t, "--folder-only needs --read-folder", "--folder-only")
	assert.NoFileExists(t, dbPath)
}

func TestMCPFolder_BadFolder(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for name, folder := range map[string]string{
		"empty": "", "relative": "sub/folder", "missing": missing, "a file": filepath.Join(folderWithFile(t), "a.txt"),
	} {
		for _, only := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, folder only %v", name, only), func(t *testing.T) {
				dbPath, args := databaseArgs(t)
				if only {
					args = []string{"--folder-only"}
				}
				ready := filepath.Join(t.TempDir(), "ready")
				p := startMCP(t, t.TempDir(), nil, append(args, "--ready-file", ready, "--read-folder", folder)...)
				require.Error(t, p.waitExit(30*time.Second))
				for line := range p.lines {
					t.Errorf("stdout: %s", line)
				}
				assert.Equal(t, 1, strings.Count(p.stderr.String(), "\n"), p.stderr.String())
				assert.Contains(t, p.stderr.String(), "--read-folder")
				assert.NoFileExists(t, ready)
				assert.NoFileExists(t, dbPath)
			})
		}
	}
}

func TestMCPFolder_FolderOnlyNeedsNothing(t *testing.T) {
	home := t.TempDir()
	cfg := filepath.Join(home, ".config", "watchtower", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg), 0o700))
	require.NoError(t, os.WriteFile(cfg, []byte("active_workspace: [unclosed\n\tbad"), 0o600))
	p := startMCP(t, home, nil, "--read-folder", folderWithFile(t), "--folder-only")
	p.initialize()
	assert.Equal(t, folderToolNames, p.toolNames())
	res := p.ask("tools/call", `{"name":"folder_read","arguments":{"path":"a.txt"}}`).Result
	require.Len(t, res.Content, 1)
	assert.False(t, res.IsError)
	assert.Contains(t, res.Content[0].Text, "needle")
	require.NoError(t, p.stdin.Close())
	require.NoError(t, p.waitExit(20*time.Second), p.stderr.String())
	assert.Empty(t, p.stderr.String())
	require.NoError(t, filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			assert.Equal(t, cfg, path, "the server wrote a file")
		}
		return err
	}))
}

func TestMCPFolder_ToolLists(t *testing.T) {
	list := func(extra ...string) []string {
		_, args := databaseArgs(t)
		p := startMCP(t, t.TempDir(), nil, append(args, extra...)...)
		p.initialize()
		return p.toolNames()
	}
	plain := list()
	assert.Contains(t, plain, "list_targets")
	for _, name := range plain {
		assert.False(t, strings.HasPrefix(name, "folder_"), name)
	}
	want := append(slices.Clone(plain), folderToolNames...)
	slices.Sort(want)
	assert.Equal(t, want, list("--read-folder", folderWithFile(t)))
}

func readyLockHeld(t *testing.T, path string) bool {
	t.Helper()
	held, err := fsutil.ProbeLockFile(path)
	require.NoError(t, err)
	return held
}

// The lock on the ready file is held from the handshake to the end of the
// process, however it ends.
func TestReadyLock(t *testing.T) {
	stops := map[string]struct {
		stop  func(p *mcpProcess) error
		clean bool
	}{
		"closed stdin": {func(p *mcpProcess) error { return p.stdin.Close() }, true},
		"SIGTERM":      {func(p *mcpProcess) error { return syscall.Kill(p.pid, syscall.SIGTERM) }, true},
		"SIGKILL":      {func(p *mcpProcess) error { return syscall.Kill(p.pid, syscall.SIGKILL) }, false},
	}
	start := func(t *testing.T, ready string, args ...string) *mcpProcess {
		return startMCP(t, t.TempDir(), nil, append(args, "--ready-file", ready)...)
	}
	for name, tc := range stops {
		t.Run(name, func(t *testing.T) {
			for _, only := range []bool{true, false} {
				ready := filepath.Join(t.TempDir(), "ready")
				args := []string{"--folder-only"}
				if !only {
					_, args = databaseArgs(t)
				}
				p := start(t, ready, append(args, "--read-folder", folderWithFile(t))...)
				p.initialize()
				require.NoFileExists(t, ready)
				p.toolNames()
				require.True(t, readyLockHeld(t, ready))
				require.NoError(t, tc.stop(p))
				err := p.waitExit(20 * time.Second)
				assert.Equal(t, tc.clean, err == nil, "%v %s", err, &p.stderr)
				assert.FileExists(t, ready)
				assert.False(t, readyLockHeld(t, ready))
			}
		})
	}
	t.Run("two servers", func(t *testing.T) {
		ready, folder := filepath.Join(t.TempDir(), "ready"), folderWithFile(t)
		var servers []*mcpProcess
		for range 2 {
			p := start(t, ready, "--read-folder", folder, "--folder-only")
			p.initialize()
			p.toolNames()
			servers = append(servers, p)
		}
		for i, p := range servers {
			require.True(t, readyLockHeld(t, ready), "server %d still runs", i)
			require.NoError(t, p.stdin.Close())
			require.NoError(t, p.waitExit(20*time.Second), p.stderr.String())
		}
		assert.False(t, readyLockHeld(t, ready))
	})
	t.Run("without a folder", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		_, args := databaseArgs(t)
		p := start(t, ready, args...)
		p.initialize()
		p.toolNames()
		require.FileExists(t, ready)
		assert.False(t, readyLockHeld(t, ready))
	})
}

// startHungSearch is a folder-only server in a folder_search whose git, a
// stub, does not end: the server, the stub's pid and the ready file.
func startHungSearch(t *testing.T) (p *mcpProcess, git int, ready string) {
	t.Helper()
	tools := t.TempDir()
	bin, pidFile := filepath.Join(tools, "usr", "bin"), filepath.Join(tools, "pid")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"),
		[]byte("#!/bin/sh\necho $$ >'"+pidFile+".new'\nmv '"+pidFile+".new' '"+pidFile+"'\nexec sleep 600\n"), 0o700))
	folder := folderWithFile(t)
	require.NoError(t, os.Mkdir(filepath.Join(folder, ".git"), 0o755))
	ready = filepath.Join(t.TempDir(), "ready")
	p = startMCP(t, t.TempDir(), []string{"DEVELOPER_DIR=" + tools, "PATH=" + bin + ":" + os.Getenv("PATH")},
		"--read-folder", folder, "--folder-only", "--ready-file", ready)
	p.initialize()
	p.toolNames()
	p.request("tools/call", `{"name":"folder_search","arguments":{"query":"needle"}}`)
	require.Eventually(t, func() bool { _, err := os.Stat(pidFile); return err == nil }, 20*time.Second, 5*time.Millisecond)
	raw, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	git, err = strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	require.NoError(t, syscall.Kill(git, 0), "git runs")
	require.True(t, readyLockHeld(t, ready))
	return p, git, ready
}

// A search whose git hangs ends with the client, git with it. SIGTERM too:
// the server must not die of it and leave git behind.
func TestMCPFolder_ClosedStdinStopsSearch(t *testing.T) {
	for name, stop := range map[string]func(p *mcpProcess) error{
		"closed stdin": func(p *mcpProcess) error { return p.stdin.Close() },
		"SIGTERM":      func(p *mcpProcess) error { return syscall.Kill(p.pid, syscall.SIGTERM) },
	} {
		t.Run(name, func(t *testing.T) {
			p, git, ready := startHungSearch(t)
			t.Cleanup(func() {
				if t.Failed() { // else git is gone and its pid may be another's
					_ = syscall.Kill(git, syscall.SIGKILL)
				}
			})
			require.NoError(t, stop(p))
			require.NoError(t, p.waitExit(3*time.Second), p.stderr.String())
			assert.ErrorIs(t, syscall.Kill(git, 0), syscall.ESRCH, "git still runs")
			assert.False(t, readyLockHeld(t, ready))
		})
	}
}

// A git that outlives a killed server does not keep its lock: the lock says
// that the server lives, not a child of it.
func TestReadyLock_NotInheritedByGit(t *testing.T) {
	p, git, ready := startHungSearch(t)
	t.Cleanup(func() { _ = syscall.Kill(git, syscall.SIGKILL) })
	require.NoError(t, syscall.Kill(p.pid, syscall.SIGKILL)) // the server alone, not its group
	require.Error(t, p.waitExit(20*time.Second))
	assert.False(t, readyLockHeld(t, ready))
	require.NoError(t, syscall.Kill(git, 0), "git must outlive the check")
}
