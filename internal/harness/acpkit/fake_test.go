package acpkit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary is also the fake agent: ACPKIT_FAKE_AGENT names what it
// does, ACPKIT_TEST_FIFO the pipe it reports on.
const (
	envScenario = "ACPKIT_FAKE_AGENT"
	envFIFO     = "ACPKIT_TEST_FIFO"
	envReplay   = "ACPKIT_TEST_REPLAY" // a capture to answer from
	envSecret   = "ACPKIT_TEST_TOKEN"
	secret      = `s3cret-"env"-value`
)

func TestMain(m *testing.M) {
	switch s := os.Getenv(envScenario); s {
	case "":
		os.Exit(m.Run())
	case "grandchild":
		runGrandchild()
	case "parent":
		runParent()
	case "replay":
		runReplay()
	default:
		runAgent(s)
	}
	os.Exit(0)
}

// report opens the FIFO. A process holds it open for as long as it lives, so
// the test reads EOF when all of them are gone.
func report() *os.File {
	f, err := os.OpenFile(os.Getenv(envFIFO), os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	return f
}

// outlive blocks for good, deaf to a polite stop.
func outlive() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	for range ch { //nolint:revive // only SIGKILL ends it
	}
}

func runGrandchild() {
	fmt.Fprintf(report(), "grandchild %d\n", os.Getpid())
	os.NewFile(3, "ready").Close()
	outlive()
}

func spawnGrandchild(newSession bool) {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), envScenario+"=grandchild")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: newSession}
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	_ = w.Close()
	_, _ = io.ReadAll(r) // until it has reported
}

// runParent is a host that gets SIGKILLed with a Conn open.
func runParent() {
	_, err := Start(ctxForever, Spec{
		Argv: []string{os.Args[0]},
		Env:  append(os.Environ(), envScenario+"=ok"),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("ready")
	outlive()
}

// burst is more updates than the SDK queues before it gives up (1024).
const burst = 5000

type fakeAgent struct {
	scenario string
	in       *bufio.Reader
	fifo     *os.File
	mode     string
	dropped  bool // mode is not offered any more
	model    string
	effort   string
	sessions int
	usr1     chan os.Signal
}

func (a *fakeAgent) has(what string) bool {
	return strings.Contains("+"+a.scenario+"+", "+"+what+"+")
}

func (a *fakeAgent) send(format string, args ...any) { fmt.Printf(format+"\n", args...) }

// replayed is what the capture's client asked, request 1 first: the capture
// has only the answers.
var replayed = []string{"initialize", "session/new", "session/set_config_option", "session/prompt"}

// runReplay answers request n with the captured answer to request n.
func runReplay() {
	capture, err := os.ReadFile(os.Getenv(envReplay))
	if err != nil {
		panic(err)
	}
	a := &fakeAgent{in: bufio.NewReader(os.Stdin), fifo: report()}
	for {
		m := a.receive()
		if m.Method == "" || m.ID == nil {
			continue
		}
		if n, _ := strconv.Atoi(string(m.ID)); n < 1 || n > len(replayed) || replayed[n-1] != m.Method {
			fmt.Fprintf(os.Stderr, "not in the capture: %s as request %s\n", m.Method, m.ID)
			os.Exit(9)
		}
		for line := range strings.Lines(string(capture)) {
			if strings.HasPrefix(line, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,`) {
				a.send("%s", strings.TrimSpace(line))
			}
		}
	}
}

type inbound struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
		SessionID string `json:"sessionId"`
		Prompt    []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	} `json:"params"`

	line string
}

func (a *fakeAgent) receive() inbound {
	line, err := a.in.ReadString('\n')
	if err != nil {
		os.Exit(0) // the host closed our stdin
	}
	fmt.Fprint(a.fifo, "got "+line)
	var m inbound
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		panic(err)
	}
	m.line = line
	return m
}

// play does what the prompt says, a line each: an update to send, or one of
// the words below. After "answer" and "error" the turn is over.
func (a *fakeAgent) play(m inbound) {
	for step := range strings.SplitSeq(m.Params.Prompt[0].Text, "\n") {
		word, rest, _ := strings.Cut(step, " ")
		switch word {
		case "answer":
			a.send(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, rest)
		case "error":
			a.send(`{"jsonrpc":"2.0","id":%s,"error":%s}`, m.ID, rest)
		case "raw":
			a.send("%s", rest)
		case "await": // a line of the host with rest in it
			for !strings.Contains(a.receive().line, rest) {
			}
		case "exit":
			code, _ := strconv.Atoi(rest)
			os.Exit(code)
		case "outlive":
			outlive()
		case "signal": // waits for SIGUSR1, with stdin unread
			<-a.usr1
		case "forever": // the update rest
			for {
				a.update(m.Params.SessionID, rest)
			}
		default:
			a.update(m.Params.SessionID, step)
		}
	}
}

func (a *fakeAgent) update(session, update string) {
	a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":%s}}`, session, update)
}

func (a *fakeAgent) options() string {
	sel := func(id, category, current string, values ...string) string {
		var list []string
		for _, v := range values {
			list = append(list, fmt.Sprintf(`{"value":%q,"name":%q}`, v, v))
		}
		return fmt.Sprintf(`{"id":%q,"name":%q,"category":%q,"type":"select","currentValue":%q,"options":[%s]}`,
			id, id, category, current, strings.Join(list, ","))
	}
	all := []string{sel("mode", "mode", a.mode, "build", "plan"), sel("model", "model", a.model, "small", "big")}
	if a.dropped {
		all = all[1:]
	}
	if a.model == "big" { // only the big model thinks
		all = append(all, sel("effort", "thought_level", a.effort, "low", "high"))
	}
	return "[" + strings.Join(all, ",") + "]"
}

// runAgent serves scenario, a "+" list of oddities, until its stdin ends.
func runAgent(scenario string) {
	a := &fakeAgent{scenario: scenario, in: bufio.NewReader(os.Stdin), fifo: report(), mode: "build", model: "small", effort: "low", usr1: make(chan os.Signal, 1)}
	signal.Notify(a.usr1, syscall.SIGUSR1)
	fmt.Fprintf(a.fifo, "agent %d\n", os.Getpid())
	if a.has("child") {
		spawnGrandchild(false)
	}
	if a.has("escaped") {
		spawnGrandchild(true)
	}
	for {
		if a.has("hasty") && a.sessions > 0 { // answers a prompt it does not read
			_, _ = a.in.Peek(1)
			a.send(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
			outlive()
		}
		m := a.receive()
		switch m.Method {
		case "initialize":
			a.initialize(m)
		case "session/new":
			a.newSession(m)
		case "session/prompt":
			a.play(m)
		case "session/set_config_option":
			for name, options := range map[string]string{"noanswer": `{}`, "nulloptions": `{"configOptions":null}`, "nooptions": `{"configOptions":[]}`} {
				if a.has(name) {
					a.send(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, options)
				}
			}
			if a.has("noanswer") || a.has("nulloptions") || a.has("nooptions") {
				continue
			}
			if a.has("dropsmode") && m.Params.ConfigID == "effort" {
				a.dropped = true
			}
			if a.has("stuckoptions") {
				a.send(`{"jsonrpc":"2.0","id":%s,"result":{"configOptions":%s}}`, m.ID, a.options())
				continue
			}
			switch m.Params.ConfigID {
			case "mode":
				a.mode = m.Params.Value
			case "model":
				a.model = m.Params.Value
			case "effort":
				a.effort = m.Params.Value
			}
			a.send(`{"jsonrpc":"2.0","id":%s,"result":{"configOptions":%s}}`, m.ID, a.options())
		}
	}
}

func (a *fakeAgent) initialize(m inbound) {
	switch {
	case a.has("v2"):
		a.send(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":2}}`, m.ID)
	case a.has("garbage"):
		a.send("Welcome! token is %s", os.Getenv(envSecret))
	case a.has("notrpc"):
		a.send(`{"id":%s,"result":{}}`, m.ID)
	case a.has("noresult"):
		a.send(`{"jsonrpc":"2.0","id":%s}`, m.ID)
	case a.has("eof"):
		fmt.Fprintln(os.Stderr, "cannot read my config")
		os.Exit(7)
	case a.has("cutoff"):
		fmt.Print(`{"jsonrpc":"2.0","id":` + os.Getenv(envSecret)[:8])
		os.Exit(7)
	case a.has("silent"):
	case a.has("endless"):
		chunk := []byte(strings.Repeat("x", 1<<20))
		for {
			_, _ = os.Stdout.Write(chunk)
		}
	case a.has("closesstdout"):
		os.Stdout.Close()
		outlive()
	default:
		a.send(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"mcpCapabilities":{"http":%t},"promptCapabilities":{"image":%t,"embeddedContext":%t}}}}`,
			m.ID, !a.has("nohttp"), !a.has("noimage"), !a.has("nofiles"))
	}
	if a.has("deaf") {
		outlive()
	}
}

func (a *fakeAgent) newSession(m inbound) {
	if a.has("respelled") { // the same number to JSON
		m.ID = json.RawMessage(string(m.ID) + ".0")
	}
	switch {
	case a.has("hangsup"):
		os.Stdout.Close()
		outlive()
	case a.has("talkative"): // to the SDK, which reads it at once
		for {
			a.send(`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"x"}}`)
		}
	case a.has("lastanswer"), a.has("lasterror"):
		answer := `"result":{"sessionId":"s"}`
		if a.has("lasterror") {
			answer = `"error":{"code":-32603,"message":"database is locked"}`
		}
		a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"n":0}}`)
		a.send(`{"jsonrpc":"2.0","id":%s,%s}`, m.ID, answer)
		os.Exit(3)
	case a.has("oddid"):
		a.send(`{"jsonrpc":"2.0","id":{"n":%s},"result":{"sessionId":"s"}}`, m.ID)
		return
	case a.has("boolid"):
		a.send(`{"jsonrpc":"2.0","id":true,"result":{"sessionId":"s"}}`)
		return
	case a.has("nullid"):
		a.send(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"Parse error"}}`)
		return
	case a.has("dies"):
		os.Exit(3)
	case a.has("silentsession"):
		return
	case a.has("stderr"):
		noise := strings.Repeat("noise ", 100)
		for range 1000 {
			fmt.Fprintln(os.Stderr, noise)
		}
		fmt.Fprintf(os.Stderr, "env %s\nmcp Authorization: %s\nlast words\n", os.Getenv(envSecret), "mcp-header-token")
		os.Exit(3)
	case a.has("rpcerror"):
		a.send(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":"Sign in with %s","data":{"why":"auth"}}}`, m.ID, "mcp-header-token")
		return
	case a.has("intrusive"):
		a.send(`{"jsonrpc":"2.0","id":901,"method":"fs/read_text_file","params":{"sessionId":"s","path":"/x"}}`)
		a.receive()
		a.send(`{"jsonrpc":"2.0","id":902,"method":"terminal/create","params":{"sessionId":"s","command":"x"}}`)
		a.receive()
		const ask = `{"jsonrpc":"2.0","id":%d,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"toolCallId":"t"},"options":[` +
			`{"optionId":"yes","name":"y","kind":"allow_once"},{"optionId":"never","name":"n","kind":"reject_always"}%s]}}`
		a.send(ask, 903, `,{"optionId":"no","name":"n","kind":"reject_once"}`)
		a.receive()
		a.send(ask, 904, "")
		a.receive()
	case a.has("burst"):
		for n := range burst {
			a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"n":%d}}`, n)
			a.send(`{"jsonrpc":"2.0","method":"_vendor/news","params":{}}`)
		}
	}
	id := "s"
	if a.sessions++; a.sessions > 1 {
		id += strconv.Itoa(a.sessions)
	}
	a.send(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q,"configOptions":%s}}`, m.ID, id, a.options())
}

// watch is the test's end of the FIFO.
type watch struct {
	t     *testing.T
	path  string
	lines chan string // closed when every process of the agent is gone
	agent int
	pids  []int
}

func newWatch(t *testing.T) *watch {
	t.Helper()
	w := &watch{t: t, path: filepath.Join(t.TempDir(), "fifo"), lines: make(chan string, 1024)}
	if err := syscall.Mkfifo(w.path, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(w.lines)
		f, err := os.Open(w.path) // until the agent opens it
		if err != nil {
			return
		}
		defer f.Close()
		r := bufio.NewReader(f)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			w.lines <- strings.TrimSuffix(line, "\n")
		}
	}()
	t.Cleanup(func() {
		// An agent that never ran leaves the reader waiting in open.
		if f, err := os.OpenFile(w.path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		for {
			select {
			case line, open := <-w.lines:
				if !open {
					return
				}
				w.note(line)
			default:
				for _, pid := range w.pids { // a failed test: nobody else will
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
				for line := range w.lines {
					w.note(line)
				}
				return
			}
		}
	})
	return w
}

func (w *watch) note(line string) {
	kind, rest, _ := strings.Cut(line, " ")
	if pid, err := strconv.Atoi(rest); err == nil {
		w.pids = append(w.pids, pid)
		if kind == "agent" {
			w.agent = pid
		}
	}
}

// until reads on to the first line containing want.
func (w *watch) until(want string) string {
	w.t.Helper()
	for line := range w.lines {
		w.note(line)
		if strings.Contains(line, want) {
			return line
		}
	}
	w.t.Fatalf("the agent never reported %q", want)
	return ""
}

// gone waits for the end of every process of the agent and checks that the
// agent itself is reaped. It returns the rest of the report.
func (w *watch) gone() []string {
	w.t.Helper()
	var rest []string
	for line := range w.lines {
		w.note(line)
		rest = append(rest, line)
	}
	if w.agent == 0 {
		w.t.Fatal("the agent never ran")
	}
	if _, err := syscall.Wait4(w.agent, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		w.t.Errorf("the agent is not reaped: wait4 = %v", err)
	}
	return rest
}

// spec never runs into its grace: a test of that path sets its own.
func (w *watch) spec(scenario string) Spec {
	return Spec{
		Grace: time.Hour,
		Argv:  []string{os.Args[0]},
		Env:   append(os.Environ(), envScenario+"="+scenario, envFIFO+"="+w.path, envSecret+"="+secret),
	}
}
