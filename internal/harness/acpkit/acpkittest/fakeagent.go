package acpkittest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/fsutil"
)

// Main plays scenario and exits; it returns only when there is none, that is
// in the test process itself.
//
// One of turns answers every prompt with that turn. Any other scenario is a "+"
// list of oddities (the words given to has; "ok" is none), and a prompt is
// the script of its own turn (see play). "replay" answers from the capture
// EnvReplay, and ToolServer and FolderServer are no agents. A test process that
// a client started as the server of a FolderTurn is that server's wrapper.
func Main(scenario string) {
	switch scenario {
	case "":
		tapFolderServer()
		return
	case grandchild:
		runGrandchild()
	case "replay":
		runReplay()
	case ToolServer:
		runToolServer(os.Args[1])
	case FolderServer:
		runFolderServer()
	default:
		runAgent(scenario)
	}
	os.Exit(0)
}

// ToolServer is the scenario of a stand-in for the `watchtower mcp` server of
// a folder call. Its one argument, behind those of Command or Argv, is the
// ready file: it makes the file, locks it as the server does, writes "up" to
// stdout, and lives until its stdin ends or it is killed.
const ToolServer = "a tool server"

func runToolServer(ready string) {
	fifo := report()
	unlock, err := fsutil.LockFileSharedNoFollow(context.Background(), ready)
	if err != nil {
		panic(err)
	}
	fmt.Println("up")
	_, _ = io.Copy(io.Discard, os.Stdin)
	unlock()
	runtime.KeepAlive(fifo)
}

// Tether ends this process with the test that it belongs to: it exits, and
// nothing else, once the test holds the lock or its files are gone. A process
// that the test starts with the environment of a Fake, and that is no fake,
// calls it itself.
func Tether() {
	life, err := os.Open(filepath.Join(os.Getenv(envDir), lifeFile))
	if err != nil {
		os.Exit(1) // the test is over and took its files; nothing to say
	}
	go func() {
		for syscall.Flock(int(life.Fd()), syscall.LOCK_SH) == syscall.EINTR {
		}
		runtime.KeepAlive(life)
		os.Exit(1)
	}()
}

// report opens the FIFO to the test. A process holds it open for as long as it
// lives, so the test reads EOF when all of them are gone.
func report() *os.File {
	Tether()
	f, err := os.OpenFile(filepath.Join(os.Getenv(envDir), reportFile), os.O_WRONLY, 0)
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

// grandchild is what the agent's own child plays.
const grandchild = "a grandchild"

func runGrandchild() {
	fifo := report()
	fmt.Fprintf(fifo, "grandchild %d\n", os.Getpid())
	os.NewFile(3, "ready").Close()
	outlive()
	runtime.KeepAlive(fifo) // its finalizer would close the report, and the test would see the end of the agent
}

func spawnGrandchild(newSession bool) {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	cmd := exec.Command(self())
	cmd.Env = append(os.Environ(), EnvScenario+"="+grandchild)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: newSession}
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	_ = w.Close()
	_, _ = io.ReadAll(r) // until it has reported
}

// Burst is more updates than the SDK queues before it gives up (1024).
const Burst = 5000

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

	tools  *mcpsdk.ClientSession // of FolderAgent's MCP server
	server string                // its name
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
	capture, err := os.ReadFile(os.Getenv(EnvReplay))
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
		MCPServers []struct {
			Name    string   `json:"name"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Env     []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"env"`
		} `json:"mcpServers"`
	} `json:"params"`
	Result struct { // of the host's answer to a request
		Outcome struct {
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	} `json:"result"`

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

// prompt answers a prompt with the turn of the scenario, or with its own.
func (a *fakeAgent) prompt(m inbound) {
	if a.tools != nil {
		a.playFolder(m)
		return
	}
	if steps, ok := turns[a.scenario]; ok {
		a.play(m, steps)
		return
	}
	a.play(m, strings.Split(m.Params.Prompt[0].Text, "\n"))
}

// play does the steps: an update to send, or one of the words below. After
// "answer" and "error" the turn is over.
func (a *fakeAgent) play(m inbound, steps []string) {
	for _, step := range steps {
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
		case "ask": // for the permission to do the tool call rest; "once" is the yes
			a.send(`{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":%q,"toolCall":%s,"options":[`+
				`{"optionId":"once","kind":"allow_once","name":"Allow once"},{"optionId":"always","kind":"allow_always","name":"Always allow"},`+
				`{"optionId":"reject","kind":"reject_once","name":"Reject"}]}}`, m.Params.SessionID, rest)
			var reply inbound
			for string(reply.ID) != "0" {
				reply = a.receive()
			}
			if reply.Result.Outcome.OptionID == "once" {
				a.play(m, permitted)
			} else {
				a.play(m, declined)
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

// oddities are the words that has asks for, all of them: a scenario with
// another word is a typo, and fails at once.
var oddities = []string{
	"ok", "boolid", "burst", "child", "closesstdout", "cutoff", "deaf", "deletecrash", "deleteerror", "deletes", "dies", "dropsmode", "endless", "eof",
	"escaped", "garbage", "grandchild", "hangsup", "hasty", "intrusive", "lastanswer", "lasterror", "noanswer",
	"nofiles", "nohttp", "noimage", "nooptions", "noresult", "notrpc", "nullid", "nulloptions", "oddid",
	"respelled", "rpcerror", "silent", "silentsession", "stderr", "stuckoptions", "talkative", "v2",
}

// checkScenario panics for a scenario that is neither one of turns nor a "+"
// list of oddities.
func checkScenario(scenario string) {
	if _, ok := turns[scenario]; ok || scenario == FolderAgent || scenario == FolderAgentStalls {
		return
	}
	for word := range strings.SplitSeq(scenario, "+") {
		if !slices.Contains(oddities, word) {
			panic(fmt.Sprintf("acpkittest: unknown word %q in the scenario %q", word, scenario))
		}
	}
}

// runAgent serves scenario, a "+" list of oddities, until its stdin ends.
func runAgent(scenario string) {
	checkScenario(scenario)
	a := &fakeAgent{scenario: scenario, in: bufio.NewReader(os.Stdin), fifo: report(), mode: "build", model: "small", effort: "low", usr1: make(chan os.Signal, 1)}
	signal.Notify(a.usr1, syscall.SIGUSR1)
	fmt.Fprintf(a.fifo, "agent %d\n", os.Getpid())
	if a.has("child") || a.has("grandchild") {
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
			a.prompt(m)
		case "session/delete":
			a.deleteSession(m)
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
		a.send("Welcome! token is %s", os.Getenv(EnvSecret))
	case a.has("notrpc"):
		a.send(`{"id":%s,"result":{}}`, m.ID)
	case a.has("noresult"):
		a.send(`{"jsonrpc":"2.0","id":%s}`, m.ID)
	case a.has("eof"):
		fmt.Fprintln(os.Stderr, "cannot read my config")
		os.Exit(7)
	case a.has("cutoff"):
		fmt.Print(`{"jsonrpc":"2.0","id":` + os.Getenv(EnvSecret)[:8])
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
		deletes := ""
		if a.has("deletes") || a.has("deleteerror") || a.has("deletecrash") {
			deletes = `"sessionCapabilities":{"delete":{}},`
		}
		a.send(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{`+deletes+`"mcpCapabilities":{"http":%t},"promptCapabilities":{"image":%t,"embeddedContext":%t}}}}`,
			m.ID, !a.has("nohttp"), !a.has("noimage"), !a.has("nofiles"))
	}
	if a.has("deaf") {
		outlive()
	}
}

func (a *fakeAgent) deleteSession(m inbound) {
	switch {
	case a.has("deletecrash"):
		os.Exit(3)
	case a.has("deleteerror"):
		a.send(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"database is locked"}}`, m.ID)
	default:
		a.send(`{"jsonrpc":"2.0","id":%s,"result":{}}`, m.ID)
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
		fmt.Fprintf(os.Stderr, "env %s\nmcp Authorization: %s\nlast words\n", os.Getenv(EnvSecret), "mcp-header-token")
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
		for n := range Burst {
			a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"n":%d}}`, n)
			a.send(`{"jsonrpc":"2.0","method":"_vendor/news","params":{}}`)
		}
	}
	if a.scenario == FolderAgent || a.scenario == FolderAgentStalls {
		a.mount(m)
	}
	id := "s"
	if a.sessions++; a.sessions > 1 {
		id += strconv.Itoa(a.sessions)
	}
	a.send(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q,"configOptions":%s}}`, m.ID, id, a.options())
}
