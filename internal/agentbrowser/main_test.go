package agentbrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// stubEnv makes the test binary act as something other than the tests:
// "child" is the stub @playwright/mcp (a stdio MCP server that exits on
// stdin EOF), "hold" a grandchild in the stub's process group that never
// exits on its own, "helper" a browser server that starts a Session on the
// stub and blocks until it is killed (the host-death test).
const stubEnv = "WT_AGENTBROWSER_STUB"

// The stub child's knobs, set through Options.env.
const (
	stubLogEnv        = "WT_STUB_LOG"        // JSON lines: one per start and per call
	stubPidFileEnv    = "WT_STUB_PIDFILE"    // one line per start: "<pid>[ <grandchild pid>]"
	stubRefuseFDEnv   = "WT_STUB_REFUSE_FD"  // "1": exit at once when the storage state is a /dev/fd path
	stubGrandchildEnv = "WT_STUB_GRANDCHILD" // "1": start a "hold" grandchild
)

// exportedState is what the stub's storage-state tool returns.
const exportedState = `{"cookies":[{"name":"sid","value":"exported","domain":".example.com"}],"origins":[]}`

// stubEvent is one line of the stub's log.
type stubEvent struct {
	Event     string         `json:"event"` // "start" | "call"
	Args      []string       `json:"args,omitempty"`
	StatePath string         `json:"state_path,omitempty"`
	State     string         `json:"state,omitempty"`
	Tool      string         `json:"tool,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
}

func stubFail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "stub: "+format+"\n", args...)
	os.Exit(2)
}

func stubLog(ev stubEvent) {
	f, err := os.OpenFile(os.Getenv(stubLogEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		stubFail("opening the log: %v", err)
	}
	defer func() { _ = f.Close() }()
	line, _ := json.Marshal(ev)
	if _, err := f.Write(append(line, '\n')); err != nil {
		stubFail("writing the log: %v", err)
	}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// runStubChild is the stub @playwright/mcp.
func runStubChild() {
	args := os.Args[1:]
	statePath := flagValue(args, "--storage-state")
	if os.Getenv(stubRefuseFDEnv) == "1" && strings.HasPrefix(statePath, "/dev/fd/") {
		stubFail("storage state must be a regular file")
	}
	var state []byte
	if statePath != "" {
		var err error
		if state, err = os.ReadFile(statePath); err != nil {
			stubFail("reading the storage state: %v", err)
		}
	}
	stubLog(stubEvent{Event: "start", Args: args, StatePath: statePath, State: string(state)})

	pids := strconv.Itoa(os.Getpid())
	if os.Getenv(stubGrandchildEnv) == "1" {
		exe, err := os.Executable()
		if err != nil {
			stubFail("%v", err)
		}
		hold := exec.Command(exe)
		hold.Env = append(os.Environ(), stubEnv+"=hold")
		if err := hold.Start(); err != nil {
			stubFail("starting the grandchild: %v", err)
		}
		pids += " " + strconv.Itoa(hold.Process.Pid)
	}
	f, err := os.OpenFile(os.Getenv(stubPidFileEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		stubFail("opening the pid file: %v", err)
	}
	if _, err := f.WriteString(pids + "\n"); err != nil {
		stubFail("writing the pid file: %v", err)
	}
	_ = f.Close()

	server := mcp.NewServer(&mcp.Implementation{Name: "stub-playwright", Version: "1"}, nil)
	logged := func(name string, result func() *mcp.CallToolResult) {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var input map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &input)
				stubLog(stubEvent{Event: "call", Tool: name, Input: input})
				return result(), nil
			})
	}
	text := func(s string) func() *mcp.CallToolResult {
		return func() *mcp.CallToolResult {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
		}
	}
	logged(NavigateTool, text("navigated"))
	logged(storageStateTool, text(exportedState))
	logged("echo", text("echoed"))
	logged("crash", func() *mcp.CallToolResult { os.Exit(3); return nil }) // dies mid-call
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0) // stdin EOF, like @playwright/mcp
}

// runHelper is a browser server holding a child (and, with the stub
// refusing pipes, a storage-state temp file) until it is SIGKILLed.
func runHelper() {
	env := map[string]string{}
	for _, k := range []string{stubLogEnv, stubPidFileEnv, stubRefuseFDEnv} {
		env[k] = os.Getenv(k)
	}
	_, err := Start(context.Background(), Options{
		AllowedOrigins: []string{"https://example.com"},
		OutputDir:      os.TempDir(),
		StorageState:   []byte(`{"cookies":[],"origins":[]}`),
		command:        mustExecutable(),
		env:            stubChildEnv(env),
	})
	if err != nil {
		stubFail("helper: %v", err)
	}
	fmt.Println("ready")
	block := make(chan os.Signal, 1)
	signal.Notify(block, syscall.SIGUSR1)
	for {
		<-block
	}
}

func mustExecutable() string {
	exe, err := os.Executable()
	if err != nil {
		stubFail("%v", err)
	}
	return exe
}

func stubChildEnv(knobs map[string]string) map[string]string {
	env := map[string]string{stubEnv: "child"}
	for k, v := range knobs {
		env[k] = v
	}
	return env
}

func TestMain(m *testing.M) {
	switch os.Getenv(stubEnv) {
	case "child":
		runStubChild()
	case "hold":
		block := make(chan os.Signal, 1)
		signal.Notify(block, syscall.SIGUSR1)
		for {
			<-block
		}
	case "helper":
		runHelper()
	}
	os.Exit(m.Run())
}

// stub is one test's stub child: its files and the options that start it.
type stub struct {
	logPath, pidPath string
	opts             Options
}

// newStub points opts at the stub child with knobs; TMPDIR is a fresh
// directory, so temp files and the sweep see only this test's.
func newStub(t *testing.T, knobs map[string]string) *stub {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	st := &stub{logPath: filepath.Join(dir, "stub.log"), pidPath: filepath.Join(dir, "stub.pids")}
	env := map[string]string{stubLogEnv: st.logPath, stubPidFileEnv: st.pidPath}
	for k, v := range knobs {
		env[k] = v
	}
	st.opts = Options{
		AllowedOrigins: []string{"https://example.com"},
		OutputDir:      filepath.Join(dir, "out"),
		command:        mustExecutable(),
		env:            stubChildEnv(env),
	}
	// Runs after the Session's Stop (cleanups are LIFO): whatever a
	// failing test left of any started group goes.
	t.Cleanup(func() {
		for _, pid := range st.pids(t) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return st
}

// start starts a Session on the stub and stops it in a cleanup.
func (st *stub) start(t *testing.T) *Session {
	t.Helper()
	s, err := Start(testCtx(t), st.opts)
	require.NoError(t, err)
	t.Cleanup(s.Stop)
	return s
}

// events reads the stub's log.
func (st *stub) events(t *testing.T) []stubEvent {
	t.Helper()
	raw, err := os.ReadFile(st.logPath)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var out []stubEvent
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var ev stubEvent
		require.NoError(t, json.Unmarshal(sc.Bytes(), &ev))
		out = append(out, ev)
	}
	return out
}

func (st *stub) starts(t *testing.T) []stubEvent {
	t.Helper()
	var out []stubEvent
	for _, ev := range st.events(t) {
		if ev.Event == "start" {
			out = append(out, ev)
		}
	}
	return out
}

// pids lists every pid the stub's starts recorded (grandchildren included).
func (st *stub) pids(t *testing.T) []int {
	t.Helper()
	raw, err := os.ReadFile(st.pidPath)
	if err != nil {
		return nil
	}
	var out []int
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		require.NoError(t, err)
		out = append(out, pid)
	}
	return out
}

// testCtx is a hang guard only: no test waits on it.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// fakeClock is the Session's injected clock.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }
