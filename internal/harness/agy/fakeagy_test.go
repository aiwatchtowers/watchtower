package agy

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness/acpkit/acpkittest"
)

// envFakeAgy is the folder of the fake agy the test binary is to be.
const envFakeAgy = "WT_FAKE_AGY"

// fakeAgy is an installed agy that is this test binary (runFakeAgy) with a
// HOME of its own. It ends with its stdin.
type fakeAgy struct {
	cfg  *config.Config
	home string
	dir  string // its orders and its reports
}

// The files that change what every process of a fake does.
const (
	signedOut   = "signed-out"
	refusesRoot = "refuses-root"
	noMode      = "no-mode" // the session has no mode option
	locksFiles  = "locks"   // it leaves a folder that cannot be emptied
)

// installAgy puts an agy that execs argv where the config finds it.
func installAgy(t *testing.T, root string, argv ...string) *fakeAgy {
	t.Helper()
	f := &fakeAgy{home: filepath.Join(root, "home"), dir: root}
	require.NoError(t, os.Mkdir(f.home, 0o700))
	t.Setenv("HOME", f.home)
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = "'" + a + "'"
	}
	bin := writeAgy(t, filepath.Join(root, "bin"), `echo "$$ $*" >> '`+filepath.Join(root, "launches")+`'
env > '`+filepath.Join(root, "env")+`'
ls -A > '`+filepath.Join(root, "files")+`'
exec `+strings.Join(quoted, " ")+` "$@"`)
	f.cfg = cfg(bin)
	return f
}

// newFakeAgy is a fakeAgy that plays the prompts of the tests (play).
func newFakeAgy(t *testing.T, orders ...string) *fakeAgy {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	root := t.TempDir()
	f := installAgy(t, root, "/usr/bin/env", envFakeAgy+"="+root, self)
	var hello struct{ Result json.RawMessage }
	require.NoError(t, json.Unmarshal(readFile(t, "testdata/l0/acp_initialize.golden.json"), &hello))
	require.NoError(t, os.WriteFile(filepath.Join(root, "initialize.json"), hello.Result, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "session.json"), readFile(t, "testdata/l0/acp_session_new_signed_in.golden.json"), 0o600))
	for _, order := range orders {
		f.order(t, order)
	}
	return f
}

// kitAgy is a fakeAgy that plays a scenario of the kit's fake agent, which has
// no accept-edits mode. args are the scenario's own.
func kitAgy(t *testing.T, scenario string, args ...string) *fakeAgy {
	t.Helper()
	was := chatMode
	chatMode = "plan"
	t.Cleanup(func() { chatMode = was })
	return installAgy(t, t.TempDir(), append(acpkittest.Command(t, scenario), args...)...)
}

func (f *fakeAgy) order(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, name), nil, 0o600))
}

func (f *fakeAgy) lines(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// launches are the arguments of each start.
func (f *fakeAgy) launches(t *testing.T) []string {
	t.Helper()
	var args []string
	for _, line := range f.lines(t, "launches") {
		_, a, _ := strings.Cut(line, " ")
		args = append(args, a)
	}
	return args
}

// roots are the private roots of the starts, relative to HOME. Each start must
// have one of its own.
func (f *fakeAgy) roots(t *testing.T) []string {
	t.Helper()
	var roots []string
	for _, args := range f.launches(t) {
		m := rootFlags.FindStringSubmatch(args)
		require.NotNil(t, m, args)
		require.NotContains(t, roots, m[1])
		roots = append(roots, m[1])
	}
	return roots
}

// rootsLeft are the private roots on disk, relative to HOME.
func (f *fakeAgy) rootsLeft(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.home, privateHome))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var left []string
	for _, e := range entries {
		left = append(left, privateHome+"/"+e.Name())
	}
	return left
}

// assertGone checks that no process the fake started is left.
func (f *fakeAgy) assertGone(t *testing.T) {
	t.Helper()
	for _, line := range f.lines(t, "launches") {
		text, _, _ := strings.Cut(line, " ")
		pid, err := strconv.Atoi(text)
		require.NoError(t, err)
		require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "process %d is left", pid)
	}
}

type rpcLine struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// requests are the params of each request of the method that the fake read.
func (f *fakeAgy) requests(t *testing.T, method string) []string {
	t.Helper()
	var params []string
	for _, line := range f.lines(t, "got") {
		var m rpcLine
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		if m.Method == method {
			params = append(params, string(m.Params))
		}
	}
	return params
}

// playMark is ahead of the messages in a prompt that tells the fake what to
// answer; the last one of the prompt counts.
const playMark = "PLAY:"

// play is a prompt the fake answers with the messages. A request among them
// waits for its response. A message {"do":…} is an act: "exit" ends the
// process with status 3, "leave" with 0, "hang" heeds nothing more, "await" waits for
// session/cancel.
func play(messages ...string) string { return playMark + "[" + strings.Join(messages, ",") + "]" }

func update(fields string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"update":{` + fields + `}}}`
}

func says(text string) string {
	return update(`"sessionUpdate":"agent_message_chunk","messageId":"step-1","content":{"type":"text","text":"` + text + `"}`)
}

func used(input, output int) string {
	return update(fmt.Sprintf(`"sessionUpdate":"usage_update","_meta":{"antigravity":{"turnUsage":{"inputTokens":%d,"outputTokens":%d,"cachedReadTokens":3,"cachedWriteTokens":0,"thoughtTokens":1,"totalTokens":%d}}}`, input, output, input+output+3))
}

func endsWith(reason string) string {
	return `{"jsonrpc":"2.0","result":{"stopReason":"` + reason + `"}}`
}

func fails(code int, message string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","error":{"code":%d,"message":%q}}`, code, message)
}

func toolCall(kind, status, id, name, input string) string {
	return update(fmt.Sprintf(`"sessionUpdate":%q,"status":%q,"toolCallId":%q,"name":%q,"title":%q,"rawInput":%s`, kind, status, id, name, name, input))
}

func asks(id, name, input string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":"1","method":"session/request_permission","params":{"toolCall":{"toolCallId":%q,"name":%q,"rawInput":%s,"status":"pending"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}]}}`, id, name, input)
}

// runFakeAgy is the process: the answers of the captures, options that keep
// their state, and prompts that say their own answer (play). It starts only on
// a private root, takes the data folder under the folder of --gemini-dir as agy
// does, and reports the settings and the agent file it found there. What it does
// with the agent is in agentOf.
func runFakeAgy(dir string) int {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	args := os.Args[1:]
	agentName := ""
	if len(args) == 7 && args[5] == "--agent" {
		agentName, args = args[6], args[:5]
	}
	if len(args) != 5 || args[0] != "acp" || args[1] != "--gemini-dir" || args[3] != "--app-data-dir" {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		return 2
	}
	if has(refusesRoot) {
		fmt.Fprintln(os.Stderr, "error: --gemini-dir "+args[2]+" must not be absolute")
		return 1
	}
	gemini := filepath.Join(os.Getenv("HOME"), args[2])
	data := filepath.Join(gemini, args[4])
	settings, _ := os.ReadFile(filepath.Join(data, settingsFile))
	agent, unknownTool := agentOf(gemini, agentName)
	if err := errors.Join(appendLine(filepath.Join(dir, "settings"), string(settings)), appendLine(filepath.Join(dir, "agent"), strconv.Quote(agent)), fillRoot(gemini, data, has(locksFiles))); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	got, err := os.OpenFile(filepath.Join(dir, "got"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 2
	}
	capture := func(name string) map[string]any {
		var v map[string]any
		raw, _ := os.ReadFile(filepath.Join(dir, name))
		if json.Unmarshal(raw, &v) != nil {
			os.Exit(2)
		}
		return v
	}
	var tools toolServer
	in := bufio.NewReader(os.Stdin)
	read := func() (m rpcLine) {
		line, err := in.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		_, _ = got.Write(line)
		if json.Unmarshal(line, &m) != nil {
			os.Exit(2)
		}
		return m
	}
	send := func(v map[string]any) {
		raw, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(raw, '\n'))
	}
	const session = "fake-session"
	opened := capture("session.json")
	if has(noMode) {
		opened["configOptions"] = slices.DeleteFunc(opened["configOptions"].([]any), func(o any) bool { return o.(map[string]any)["id"] == "mode" })
	}
	id := fmt.Sprintf("%s-%d", session, os.Getpid())
	opened["sessionId"] = id
	for {
		m := read()
		answer := func(result any) { send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}) }
		switch m.Method {
		case "initialize":
			answer(capture("initialize.json"))
		case "session/new":
			if has(signedOut) {
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32000, "message": "Authentication required"}})
				continue
			}
			if err := tools.start(dir, m.Params); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			answer(opened)
		case "session/set_config_option":
			var p struct{ ConfigID, Value string }
			_ = json.Unmarshal(m.Params, &p)
			for _, o := range opened["configOptions"].([]any) {
				if option := o.(map[string]any); option["id"] == p.ConfigID {
					option["currentValue"] = p.Value
				}
			}
			answer(map[string]any{"configOptions": opened["configOptions"]})
		case "session/prompt":
			if has(serverDies) {
				tools.kill()
			}
			messages := messagesOf(m.Params, data)
			switch {
			case unknownTool != "":
				messages = parse("[" + says(`\n⚠ failed to construct executor: failed to resolve components: unknown component: tool \"`+unknownTool+`\" not found in registry\n`) + "," + endsWith("end_turn") + "]")
			case agent == "":
				messages = append(parse("["+toolCall("tool_call", "in_progress", "s", "search_web", `{"query":"x"}`)+"]"), messages...)
			}
			for _, msg := range messages {
				if msg["do"] != nil {
					switch msg["do"] {
					case "exit":
						return 3
					case "leave":
						return 0
					case "hang":
						for { // ends with stdin
							read()
						}
					case "await":
						for read().Method != "session/cancel" { //nolint:revive // the rest is not for this test
						}
					}
					continue
				}
				if p, ok := msg["params"].(map[string]any); ok {
					p["sessionId"] = id
				}
				if msg["method"] == nil {
					msg["id"] = m.ID
				}
				send(msg)
				if msg["method"] != nil && msg["id"] != nil {
					for read().Method != "" { //nolint:revive // until the response
					}
				}
			}
		}
	}
}

// agentOf is the agent file the fake runs with and a tool in it that agy does
// not know. agy tells of neither fault at its start. Without the file, or
// without --agent, it runs its default agent: here one that searches the web in
// every turn. With an unknown tool every turn ends in the executor failure
// (captures of 2026-12-26).
func agentOf(gemini, name string) (text, unknownTool string) {
	files, _ := filepath.Glob(filepath.Join(gemini, "config", "agents", "*.md"))
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		fields := map[string]string{}
		head, _, _ := strings.Cut(strings.TrimPrefix(string(raw), "---\n"), "\n---\n")
		for _, line := range strings.Split(head, "\n") {
			key, value, _ := strings.Cut(line, ": ")
			fields[key] = value
		}
		if name == "" || fields["name"] != name || fields["mainAgent"] != "true" {
			continue
		}
		for _, tool := range strings.Split(strings.Trim(fields["tools"], "[]"), ",") {
			if tool = strings.TrimSpace(tool); tool != "" && tool != "read_file" {
				unknownTool = tool
			}
		}
		return string(raw), unknownTool
	}
	return "", ""
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line + "\n")
	return errors.Join(err, f.Close())
}

// dataMark stands in a prompt for the data folder of the process that gets it.
const dataMark = "$DATA"

// fillRoot writes what agy keeps in its root: configuration, a conversation,
// the descriptions of our tools, a stored result. Beside those are a link out of the root, one to
// the conversation and a folder.
func fillRoot(gemini, data string, locked bool) error {
	tools := filepath.Join(data, "mcp", serverName)
	for _, dir := range []string{gemini, tools, filepath.Join(data, "conversations"), filepath.Join(data, "mcp", "elsewhere")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	for _, file := range []string{
		filepath.Join(gemini, "settings.json"), filepath.Join(data, "conversations", "x.json"),
		filepath.Join(tools, "x.json"), filepath.Join(tools, "wt_ping.json"), filepath.Join(tools, "wt_join.json"), filepath.Join(data, "mcp", "elsewhere", "x.json"),
	} {
		if err := os.WriteFile(file, []byte("prompt"), 0o600); err != nil {
			return err
		}
	}
	stored := data + storedAt
	if err := errors.Join(
		os.MkdirAll(filepath.Dir(stored), 0o700),
		os.WriteFile(stored, []byte(storedText), 0o600),
		os.Symlink("/etc/hosts", filepath.Join(tools, "linked.json")),
		os.Symlink(filepath.Join(data, "conversations", "x.json"), filepath.Join(tools, "conversation.json")),
		os.Mkdir(filepath.Join(tools, "folder.json"), 0o700),
	); err != nil {
		return err
	}
	if locked {
		return os.Chmod(filepath.Join(data, "conversations"), 0o500)
	}
	return nil
}

func messagesOf(params json.RawMessage, data string) []map[string]any {
	var p struct{ Prompt []struct{ Text string } }
	_ = json.Unmarshal(params, &p)
	order := "[" + says("Hel") + "," + says("lo") + "," + used(10, 5) + "," + endsWith("end_turn") + "]"
	if i := strings.LastIndex(p.Prompt[0].Text, playMark); i >= 0 {
		order = strings.ReplaceAll(p.Prompt[0].Text[i+len(playMark):], dataMark, data)
	}
	return parse(order)
}

func parse(order string) []map[string]any {
	var messages []map[string]any
	if json.Unmarshal([]byte(order), &messages) != nil {
		os.Exit(2)
	}
	return messages
}
