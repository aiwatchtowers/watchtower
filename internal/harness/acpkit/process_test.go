package acpkit

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/providers"
)

var ctxForever = context.Background()

func start(t *testing.T, w *watch, scenario string) *Conn {
	t.Helper()
	c, err := Start(t.Context(), w.spec(scenario))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func wantCategory(t *testing.T, err error, want providers.ErrorCategory) {
	t.Helper()
	var f *providers.Failure
	if !errors.As(err, &f) || f.Category != want {
		t.Fatalf("error = %v (%T), want a %s failure", err, err, want)
	}
}

func wantText(t *testing.T, err error, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q lacks %q", err, s)
		}
	}
}

// Every way out kills the grandchild too and reaps the agent.
func TestACPKitKillsGrandchild(t *testing.T) {
	t.Run("close", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		w.until("grandchild")
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		w.gone()
	})
	t.Run("context cancelled", func(t *testing.T) {
		w := newWatch(t)
		ctx, cancel := context.WithCancel(t.Context())
		c, err := Start(ctx, w.spec("child"))
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		<-c.done
		w.gone()
		if _, err := c.NewSession(t.Context(), "/", nil, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("NewSession after the cancel = %v", err)
		}
	})
	t.Run("agent exits by itself", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child+dies")
		_, err := c.NewSession(t.Context(), "/", nil, nil)
		w.gone() // nobody called Close
		wantCategory(t, err, providers.Transport)
		wantText(t, err, "exit status 3")
	})
	t.Run("handshake fails", func(t *testing.T) {
		w := newWatch(t)
		_, err := Start(t.Context(), w.spec("child+v2"))
		wantCategory(t, err, providers.Transport)
		w.gone()
	})
	t.Run("context cancelled during the handshake", func(t *testing.T) {
		w := newWatch(t)
		ctx, cancel := context.WithCancel(t.Context())
		failed := make(chan error, 1)
		go func() {
			_, err := Start(ctx, w.spec("child+silent"))
			failed <- err
		}()
		w.until("got ")
		cancel()
		if err := <-failed; !errors.Is(err, context.Canceled) {
			t.Errorf("Start = %v", err)
		}
		w.gone()
	})
	t.Run("agent closes stdout and stays", func(t *testing.T) {
		w := newWatch(t)
		s := w.spec("closesstdout")
		s.Grace = time.Millisecond
		_, err := Start(t.Context(), s)
		wantCategory(t, err, providers.Transport)
		w.gone()
	})
}

// A process that left the agent's group keeps stdout open after the kill:
// Close lets go of the pipe instead of waiting for it.
func TestACPKitCloseWithStdoutHeld(t *testing.T) {
	w := newWatch(t)
	s := w.spec("escaped")
	s.Grace = time.Millisecond
	c, err := Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	w.until("grandchild")
	_ = c.Close()
	for _, pid := range w.pids {
		if pid != w.agent {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Errorf("the escaped process was meant to be alive: %v", err)
			}
		}
	}
	w.gone()
}

func TestACPKitGraceDefault(t *testing.T) {
	s := newWatch(t).spec("ok")
	s.Grace = 0
	c, err := Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.grace != defaultGrace {
		t.Errorf("grace = %v, want %v", c.grace, defaultGrace)
	}
}

func TestACPKitCloseDuringNewSession(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "child+silentsession")
	failed := make(chan error, 1)
	go func() {
		_, err := c.NewSession(t.Context(), "/", nil, nil)
		failed <- err
	}()
	w.until("session/new")
	var closers sync.WaitGroup
	for range 8 {
		closers.Go(func() { _ = c.Close() })
	}
	closers.Wait()
	if err := <-failed; !errors.Is(err, ErrClosed) {
		t.Errorf("NewSession in flight = %v, want ErrClosed", err)
	}
	if _, err := c.NewSession(t.Context(), "/", nil, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("NewSession after Close = %v, want ErrClosed", err)
	}
	_ = c.Close()
	w.gone()
}

// checkedContext tells when Err was read first: a call does that once the SDK
// has given its request up.
type checkedContext struct {
	context.Context
	once    sync.Once
	checked chan struct{}
}

func (c *checkedContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

// A cancelled call leaves the connection usable, unless the agent does not
// even read: then half a request sits in its stdin.
func TestACPKitCancelledCall(t *testing.T) {
	t.Run("agent reads", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "silentsession")
		ctx, cancel := context.WithCancel(t.Context())
		failed := make(chan error, 1)
		go func() {
			_, err := c.NewSession(ctx, "/", nil, nil)
			failed <- err
		}()
		w.until("session/new")
		cancel()
		if err := <-failed; !errors.Is(err, context.Canceled) {
			t.Errorf("NewSession = %v", err)
		}
		w.until("$/cancel_request")
		if len(c.asked) != 0 {
			t.Errorf("%d cancelled calls are kept", len(c.asked))
		}
		select {
		case <-c.ending.Done():
			t.Error("the cancel ended the connection")
		default:
		}
	})
	// The connection is over but its agent stays, with an hour of grace: the
	// call waits for the agent's exit status, and still ends with its ctx.
	t.Run("agent hung up", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "hangsup")
		inner, cancel := context.WithCancel(t.Context())
		ctx := &checkedContext{Context: inner, checked: make(chan struct{})}
		failed := make(chan error, 1)
		go func() {
			_, err := c.NewSession(ctx, "/", nil, nil)
			failed <- err
		}()
		<-ctx.checked
		cancel()
		if err := <-failed; !errors.Is(err, context.Canceled) {
			t.Errorf("NewSession = %v", err)
		}
	})
	t.Run("agent does not read", func(t *testing.T) {
		w := newWatch(t)
		s := w.spec("child+deaf")
		s.Grace = time.Millisecond
		c, err := Start(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.NewSession(ctx, "/"+strings.Repeat("x", 1<<20), nil, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("NewSession = %v", err)
		}
		<-c.done
		w.gone()
		_, err = c.NewSession(t.Context(), "/", nil, nil)
		wantCategory(t, err, providers.Transport)
		wantText(t, err, "stopped reading")
	})
}

func TestACPKitBadProtocol(t *testing.T) {
	for scenario, want := range map[string][]string{
		"v2":       {"protocol 2, not 1", `"protocolVersion":2`},
		"garbage":  {"bad JSON-RPC", "Welcome! token is [redacted]"},
		"notrpc":   {"bad JSON-RPC", `{"id":`},
		"noresult": {"bad JSON-RPC", "neither result nor error"},
		"eof":      {"exit status 7", "cannot read my config"},
		"cutoff":   {"exit status 7", "in the middle of a line", `{"jsonrpc":"2.0","id":`},
		"endless":  {"line over 8 MiB", "xxx"},
	} {
		t.Run(scenario, func(t *testing.T) {
			w := newWatch(t)
			_, err := Start(t.Context(), w.spec(scenario))
			wantCategory(t, err, providers.Transport)
			wantText(t, err, want...)
			if n := len(err.Error()); n > 2*shownText {
				t.Errorf("error text of %d bytes", n)
			}
			if strings.Contains(err.Error(), secret[:8]) {
				t.Errorf("error %q shows a part of the secret", err)
			}
			// One initialize and nothing else: no retry, no authenticate.
			got := 0
			for _, line := range w.gone() {
				if strings.HasPrefix(line, "got ") {
					got++
				}
			}
			if got != 1 {
				t.Errorf("the agent got %d messages, want 1", got)
			}
		})
	}
}

func TestACPKitHandshakeDeclinesFilesAndTerminal(t *testing.T) {
	w := newWatch(t)
	start(t, w, "ok")
	line := w.until("initialize")
	// A capability left out is one declined.
	if !strings.Contains(line, `"protocolVersion":1`) || strings.Contains(line, "true") {
		t.Errorf("initialize = %s", line)
	}
}

func TestACPKitSpawnFailure(t *testing.T) {
	if _, err := Start(t.Context(), Spec{}); err == nil {
		t.Error("Start without a command succeeded")
	}
	before := openFiles(t)
	_, err := Start(t.Context(), Spec{Argv: []string{t.TempDir() + "/absent"}})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Start = %v, want not exist", err)
	}
	if after := openFiles(t); after != before {
		t.Errorf("%d open files, %d before", after, before)
	}
	if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		t.Errorf("a child is left: wait4 = %d, %v", pid, err)
	}
}

func openFiles(t *testing.T) int {
	t.Helper()
	dir, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	return len(names)
}

// The error of a dead agent shows the end of its stderr, bounded and without
// the secrets it was given.
func TestACPKitErrorTextHasNoSecrets(t *testing.T) {
	mcp := []MCPServer{{Name: "wt", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "Bearer mcp-header-token"}}}
	t.Run("stderr", func(t *testing.T) {
		w := newWatch(t)
		_, err := start(t, w, "stderr").NewSession(t.Context(), "/", mcp, nil)
		wantCategory(t, err, providers.Transport)
		wantText(t, err, "exit status 3", "env [redacted]", "Authorization: [redacted]", "last words")
		if n := len(err.Error()); n > 2*shownText {
			t.Errorf("error text of %d bytes", n)
		}
	})
	t.Run("the agent's own error", func(t *testing.T) {
		w := newWatch(t)
		_, err := start(t, w, "rpcerror").NewSession(t.Context(), "/", mcp, nil)
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("error = %v, want an RPCError", err)
		}
		if rpcErr.Code != -32000 || string(rpcErr.Data) != `{"why":"auth"}` {
			t.Errorf("RPCError = %+v", rpcErr)
		}
		if want := "acp error -32000: Sign in with [redacted]"; err.Error() != want {
			t.Errorf("text = %q, want %q", err, want)
		}
	})
}

func TestACPKitRefusesClientRequests(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "intrusive")
	if _, err := c.NewSession(t.Context(), "/", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][2]string{
		{`"id":901`, `"code":-32601`},
		{`"id":902`, `"code":-32601`},
		{`"id":903`, `"optionId":"no"`},
		{`"id":904`, `"outcome":"cancelled"`},
	} {
		if line := w.until(want[0]); !strings.Contains(line, want[1]) {
			t.Errorf("answer %s lacks %s", line, want[1])
		}
	}
}

// Far more notifications than the SDK queues, and it never gets one of them:
// the connection stays.
func TestACPKitUpdateBurst(t *testing.T) {
	alone := newConn(Spec{})
	_, alone.toSDK = io.Pipe() // nobody reads: a write would block for good
	for _, method := range []string{"session/update", "_vendor/news"} {
		if !alone.forward(message{Method: method, Params: []byte(`{}`)}, []byte("{}\n")) {
			t.Errorf("%s ended the connection", method)
		}
	}
	c := start(t, newWatch(t), "burst")
	if _, err := c.NewSession(t.Context(), "/", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := c.Ignored(); n != burst {
		t.Errorf("%d updates of no turn, want %d", n, burst)
	}
	if _, err := c.NewSession(t.Context(), "/", nil, nil); err != nil {
		t.Errorf("the connection is gone: %v", err)
	}
}

// The agent's last answer counts although it exits right behind it.
func TestACPKitAnswerThenExit(t *testing.T) {
	for scenario, fails := range map[string]bool{"lastanswer": false, "lasterror": true, "lasterror+respelled": true} {
		t.Run(scenario, func(t *testing.T) {
			w := newWatch(t)
			c := start(t, w, scenario)
			_, err := c.NewSession(t.Context(), "/", nil, nil)
			wantLastAnswer(t, err, fails)
			<-c.done
			w.gone()
		})
	}
	// The same when the SDK reports the lost connection instead.
	for answer, fails := range map[string]bool{
		`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s"}}`:                             false,
		`{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"database is locked"}}`: true,
		`{"jsonrpc":"2.0","id":2.0,"error":{"code":1,"message":"database is locked"}}`:    true,
	} {
		t.Run(answer, func(t *testing.T) {
			w := newWatch(t)
			c := start(t, w, "silentsession")
			returned := make(chan error, 1)
			go func() {
				_, err := c.NewSession(t.Context(), "/", nil, nil)
				returned <- err
			}()
			w.until("session/new")
			m, err := parseMessage([]byte(answer))
			if err != nil {
				t.Fatal(err)
			}
			c.answered(m)
			_ = c.toSDK.Close()
			wantLastAnswer(t, <-returned, fails)
			<-c.done
			w.gone()
		})
	}
}

func wantLastAnswer(t *testing.T, err error, fails bool) {
	t.Helper()
	var rpcErr *RPCError
	if !fails && err != nil || fails && (!errors.As(err, &rpcErr) || rpcErr.Message != "database is locked") {
		t.Errorf("error = %v, want the agent's own: %t", err, fails)
	}
}

// 2.0 is the id 2, to the SDK and so to us.
func TestACPKitRespelledID(t *testing.T) {
	t.Run("result", func(t *testing.T) {
		if _, err := start(t, newWatch(t), "respelled").NewSession(t.Context(), "/", nil, nil); err != nil {
			t.Error(err)
		}
	})
	t.Run("error", func(t *testing.T) {
		_, err := start(t, newWatch(t), "respelled+rpcerror").NewSession(t.Context(), "/", nil, nil)
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 {
			t.Errorf("error = %v, want the agent's own", err)
		}
	})
	for raw, want := range map[string]string{"20": "20", "20.0": "20", "2e1": "20", "2E+1": "20", "200e-1": "20", "0.2e2": "20", "1": "1", "10e-1": "1",
		"-0": "0", "0.0": "0", "0e3": "0", "-0.00e-7": "0", "0e99999999999999999999": "0", "-2.0": "-2", "-20e-1": "-2", "-02": "-2"} {
		if idKey(raw) != idKey(want) {
			t.Errorf("%s is not %s", raw, want)
		}
	}
	for _, raw := range []string{"2", "200", "-20", "20.5", `"20"`, "2e99999999999999999999", "0"} {
		if idKey(raw) == idKey("20") {
			t.Errorf("%s is 20", raw)
		}
	}
}

// The SDK can drop the connection with the agent alive, silent or not. No
// line of an agent gets it there any more, so the test hands it one over its
// 10 MiB.
func TestACPKitDroppedBySDK(t *testing.T) {
	for _, scenario := range []string{"silentsession", "talkative"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWatch(t)
			c := start(t, w, scenario)
			returned := make(chan error, 1)
			go func() {
				_, err := c.NewSession(t.Context(), "/", nil, nil)
				returned <- err
			}()
			w.until("session/new")
			if _, err := c.toSDK.Write(make([]byte, 11<<20)); err == nil {
				t.Error("the SDK took the line")
			}
			err := <-returned
			wantCategory(t, err, providers.Transport)
			wantText(t, err, "broke off")
			w.gone()
		})
	}
}

// A response nobody can be waiting for by that id is a broken agent.
func TestACPKitBadResponseID(t *testing.T) {
	for _, scenario := range []string{"oddid", "boolid", "nullid"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWatch(t)
			_, err := start(t, w, scenario).NewSession(t.Context(), "/", nil, nil)
			wantCategory(t, err, providers.Transport)
			wantText(t, err, "bad JSON-RPC")
			w.gone()
		})
	}
}

// The group id is the leader's pid: once that is reaped the id can belong to
// somebody else.
func TestACPKitSignalsBeforeReaping(t *testing.T) {
	w := newWatch(t)
	s := w.spec("child+dies")
	c := newConn(s)
	kill, signalled := c.signalGroup, false
	c.signalGroup = func(pid int) {
		signalled = true
		if c.state != nil {
			t.Error("the group was signalled after its leader was reaped")
		}
		kill(pid)
	}
	if err := c.run(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	_, err := c.NewSession(t.Context(), "/", nil, nil)
	wantText(t, err, "exit status 3")
	w.gone()
	if !signalled {
		t.Error("the group was not signalled")
	}
}

// A child that the first signal misses, as macOS can for one that is being
// forked, gets the second: when the leader is dead and before it is reaped.
func TestACPKitGroupSignalledTwice(t *testing.T) {
	w := newWatch(t)
	s := w.spec("child")
	c := newConn(s)
	kill, signals := c.signalGroup, 0
	c.signalGroup = func(pid int) {
		signals++
		if c.state != nil {
			t.Error("the group was signalled after its leader was reaped")
		}
		if signals == 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL) // the leader alone
			return
		}
		if err := waitExit(pid); err != nil {
			t.Errorf("the second signal came with the leader reaped: %v", err)
		}
		kill(pid)
	}
	if err := c.run(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	w.gone()
	if signals != 2 {
		t.Errorf("%d signals, want 2", signals)
	}
}

// Nothing runs on our side after a SIGKILL of this process: the agent sees
// its stdin end and leaves.
func TestACPKitHostKilled(t *testing.T) {
	w := newWatch(t)
	s := w.spec("parent")
	host := exec.Command(s.Argv[0], s.Argv[1:]...)
	host.Env = s.Env
	host.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := host.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	_ = syscall.Kill(-host.Process.Pid, syscall.SIGKILL)
	_ = host.Wait()
	if err != nil || line != "ready\n" {
		t.Fatalf("the host said %q, %v", line, err)
	}
	for range w.lines { //nolint:revive // until the agent is gone
	}
}

func TestACPKitNoGoroutineLeft(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "burst+child")
	if _, err := c.NewSession(t.Context(), "/", nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	w.gone()
	buf := make([]byte, 1<<20)
	for { // the last ones are on their way out; a leak runs into -timeout
		stacks := string(buf[:runtime.Stack(buf, true)])
		if !strings.Contains(stacks, "acp-go-sdk") && !strings.Contains(stacks, "acpkit.(*Conn)") {
			return
		}
		runtime.Gosched()
	}
}
