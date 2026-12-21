package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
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
		case <-c.ending:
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

// An update waits for a free slot, and the kill ends the wait.
func TestACPKitUpdatesAreHeldBack(t *testing.T) {
	c := &Conn{slots: make(chan struct{}, 1), kill: make(chan struct{})}
	c.slots <- struct{}{}
	close(c.kill)
	r, w := io.Pipe()
	passed := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		passed <- b
	}()
	if c.forward(w, message{Method: "session/update"}, []byte("{}\n")) {
		t.Error("forward went on after the kill")
	}
	_ = w.Close()
	if b := <-passed; len(b) != 0 {
		t.Errorf("%q passed with every slot taken", b)
	}
}

// More updates than the SDK queues slow the agent down: while the first one
// is held every slot fills and the connection stays, and then all of them
// come, in order.
func TestACPKitUpdateBurst(t *testing.T) {
	w := newWatch(t)
	s := w.spec("burst")
	c := newConn(s)
	var got []int
	c.onUpdate = func(params json.RawMessage) {
		var p struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			t.Error(err)
		}
		if p.N == 0 {
			for len(c.slots) < cap(c.slots) { // the pump is about to wait
				select {
				case <-c.rpc.Done():
					t.Error("the SDK gave the connection up")
					return
				default:
					runtime.Gosched()
				}
			}
		}
		got = append(got, p.N)
	}
	if err := c.run(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.NewSession(t.Context(), "/", nil, nil); err != nil {
		t.Fatal(err)
	}
	for i, n := range got {
		if i != n {
			t.Fatalf("update %d came as number %d", n, i)
		}
	}
	if len(got) != burst {
		t.Errorf("%d updates, want %d", len(got), burst)
	}
}

// The agent's last answer counts although it exits right behind it. The
// update before the answer is held until the agent is gone, so the SDK
// always reports the lost connection and never the answer.
func TestACPKitAnswerThenExit(t *testing.T) {
	newSession := func(t *testing.T, scenario string) error {
		w := newWatch(t)
		s := w.spec(scenario)
		c := newConn(s)
		returned := make(chan struct{})
		c.onUpdate = func(json.RawMessage) { <-returned }
		if err := c.run(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_, err := c.NewSession(t.Context(), "/", nil, nil)
		close(returned)
		_ = c.Close()
		w.gone()
		return err
	}
	t.Run("error", func(t *testing.T) {
		var rpcErr *RPCError
		if err := newSession(t, "lasterror"); !errors.As(err, &rpcErr) || rpcErr.Message != "database is locked" {
			t.Errorf("error = %v, want the agent's own", err)
		}
	})
	t.Run("respelled id", func(t *testing.T) {
		var rpcErr *RPCError
		if err := newSession(t, "lasterror+respelled"); !errors.As(err, &rpcErr) {
			t.Errorf("error = %v, want the agent's own", err)
		}
	})
	t.Run("result", func(t *testing.T) {
		if err := newSession(t, "lastanswer"); err != nil {
			t.Error(err)
		}
	})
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
	for raw, want := range map[string]string{"20": "20", "20.0": "20", "2e1": "20", "2E+1": "20", "200e-1": "20", "0.2e2": "20", "1": "1", "10e-1": "1"} {
		if idKey(raw) != idKey(want) {
			t.Errorf("%s is not %s", raw, want)
		}
	}
	for _, raw := range []string{"2", "200", "-20", "20.5", `"20"`, "2e99999999999999999999"} {
		if idKey(raw) == idKey("20") {
			t.Errorf("%s is 20", raw)
		}
	}
}

// The SDK can drop the connection with the agent alive, silent or not. Slots
// without a bound let its queue overflow here.
func TestACPKitDroppedBySDK(t *testing.T) {
	for _, scenario := range []string{"flood", "flood+talkative"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWatch(t)
			s := w.spec(scenario)
			c := newConn(s)
			c.slots = make(chan struct{}, 2*burst)
			returned := make(chan struct{})
			var once sync.Once
			c.onUpdate = func(json.RawMessage) {
				once.Do(func() {
					if _, err := c.stdin.WriteString("{}\n"); err != nil {
						t.Error(err)
					}
				})
				<-returned
			}
			if err := c.run(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			_, err := c.NewSession(t.Context(), "/", nil, nil)
			close(returned)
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

// Nothing runs on our side after a SIGKILL of this process: the agent sees
// its stdin end and leaves.
func TestACPKitHostKilled(t *testing.T) {
	w := newWatch(t)
	host := exec.Command(os.Args[0])
	host.Env = w.spec("parent").Env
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
