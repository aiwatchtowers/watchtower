package agy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// What becomes of the tool server of a folder call: orders for the fake agy.
// Without one it starts none.
const (
	serverLives   = "server-lives"
	serverDies    = "server-dies"    // killed when the prompt comes
	serverUnknown = "server-unknown" // a ready file that cannot be opened
	serverNever   = "server-never"

	serverCommand = "server.json" // its command line
	serverPids    = "pids"        // "agy server" of each one started
)

// newFolderFake is a fake agy that does with its MCP server what order says.
// The server is another process, a stand-in for `watchtower mcp`.
func newFolderFake(t *testing.T, order string) *fakeAgy {
	t.Helper()
	command, err := json.Marshal(acpkittest.Command(t, acpkittest.ToolServer))
	require.NoError(t, err)
	f := newFakeAgy(t, order)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, serverCommand), command, 0o600))
	acpkittest.ReapToolServers(t, filepath.Join(f.dir, serverPids)) // of a turn that left them
	return f
}

// toolServer is the server that the fake agy started, in its own process group.
type toolServer struct{ cmd *exec.Cmd }

func (s *toolServer) start(dir string, params json.RawMessage) error {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	if !has(serverLives) && !has(serverDies) && !has(serverUnknown) {
		return nil
	}
	p, err := parseSession(params)
	if err != nil {
		return err
	}
	args := p.MCPServers[0].Args
	at := slices.Index(args, "--ready-file")
	if at < 0 {
		return errors.New("no --ready-file")
	}
	ready := args[at+1]
	if has(serverUnknown) {
		return os.WriteFile(ready, nil, 0o000)
	}
	var command []string
	raw, err := os.ReadFile(filepath.Join(dir, serverCommand))
	if err := errors.Join(err, json.Unmarshal(raw, &command)); err != nil {
		return err
	}
	s.cmd = exec.Command(command[0], append(command[1:], ready)...)
	s.cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, envFakeAgy+"=") })
	if _, err := s.cmd.StdinPipe(); err != nil { // open while the fake lives
		return err
	}
	out, err := s.cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := s.cmd.Start(); err != nil {
		return err
	}
	if err := appendLine(filepath.Join(dir, serverPids), fmt.Sprintf("%d %d", os.Getpid(), s.cmd.Process.Pid)); err != nil {
		return err
	}
	_, err = bufio.NewReader(out).ReadString('\n') // it is up
	return err
}

func (s *toolServer) kill() {
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
}

// sessionNew is what one session/new asks for.
type sessionNew struct {
	Cwd        string `json:"cwd"`
	MCPServers []struct {
		Name string   `json:"name"`
		Args []string `json:"args"`
	} `json:"mcpServers"`
}

func parseSession(params json.RawMessage) (s sessionNew, err error) {
	return s, json.Unmarshal(params, &s)
}

func (f *fakeAgy) sessionsNew(t *testing.T) []sessionNew {
	t.Helper()
	var all []sessionNew
	for _, params := range f.requests(t, "session/new") {
		s, err := parseSession(json.RawMessage(params))
		require.NoError(t, err)
		all = append(all, s)
	}
	return all
}

func folderChat(t *testing.T, f *fakeAgy) *Client {
	t.Helper()
	c := NewClient("", "x.db", f.cfg)
	c.EmitToolEvents()
	c.SetReadFolder(t.TempDir())
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestAgyFolder_OneServerEntry(t *testing.T) {
	folder := t.TempDir()
	withDB := []string{"mcp", "--read-folder", folder, "--db-path", "x.db"}
	alone := []string{"mcp", "--read-folder", folder, "--folder-only"}
	for name, tc := range map[string]struct {
		options llmclient.Options
		want    []string
	}{
		"with the database": {llmclient.Options{DBPath: "x.db"}, withDB},
		"no other flag":     {llmclient.Options{DBPath: "x.db", MCPArgs: []string{"--chat", "--today"}}, withDB},
		"its config scope": {
			llmclient.Options{DBPath: "x.db", MCPArgs: []string{"--chat", "--config", "/other.yaml", "--workspace", "w"}},
			append(slices.Clone(withDB), "--config", "/other.yaml", "--workspace", "w"),
		},
		"no MCP, no config":  {llmclient.Options{DBPath: "x.db", NoMCP: true, MCPArgs: []string{"--config", "/other.yaml"}}, alone},
		"no MCP":             {llmclient.Options{DBPath: "x.db", NoMCP: true}, alone},
		"no MCP, with flags": {llmclient.Options{DBPath: "x.db", NoMCP: true, MCPArgs: []string{"--chat"}}, alone},
		"no database":        {llmclient.Options{}, alone},
	} {
		for form, build := range map[string]func(*testing.T, llmclient.Options) ai.Provider{
			"NewQuerier": func(_ *testing.T, o llmclient.Options) ai.Provider { return module{}.NewQuerier(o) },
			"NewAgentClient": func(t *testing.T, o llmclient.Options) ai.Provider {
				c, done, err := module{}.NewAgentClient(o)
				require.NoError(t, err)
				t.Cleanup(done)
				return c
			},
		} {
			t.Run(name+"/"+form, func(t *testing.T) {
				f := newFolderFake(t, serverLives)
				tc.options.Config, tc.options.ReadFolder = f.cfg, folder
				text, _, err := build(t, tc.options).QuerySync(ctxFor(t), "", "hi", "")
				require.NoError(t, err, logredact.Full(err))
				assert.Equal(t, "Hello", text)

				sessions := f.sessionsNew(t)
				require.Len(t, sessions, 1)
				require.Len(t, sessions[0].MCPServers, 1)
				server := sessions[0].MCPServers[0]
				assert.Equal(t, serverName, server.Name)
				require.Len(t, server.Args, len(tc.want)+2)
				assert.Equal(t, tc.want, server.Args[:len(tc.want)])
				assert.Equal(t, "--ready-file", server.Args[len(tc.want)])
				private := filepath.Dir(sessions[0].Cwd) // the call's own folder
				assert.Equal(t, private, filepath.Dir(server.Args[len(tc.want)+1]), "the ready file is in it")
				assert.NotEqual(t, folder, sessions[0].Cwd, "agy does not run in the folder that is read")
				assert.NoDirExists(t, private, "gone with the call")
				left, err := os.ReadDir(folder)
				require.NoError(t, err)
				assert.Empty(t, left, "nothing is written to the folder that is read")

				// The settings and the mode of any call with our server.
				assert.Equal(t, []string{askSettings}, f.lines(t, "settings"))
				assert.Contains(t, normal(f.requests(t, "session/set_config_option")), `"configId":"mode","value":"accept-edits"`)
			})
		}
	}
}

// The turns of one request share its arguments, with room to add to: the ready
// file of a turn is its own and is not written there.
func TestAgyFolder_ReadyFileOfItsOwn(t *testing.T) {
	f := newFolderFake(t, serverLives)
	r := folderChat(t, f).request("", "hi")
	args := slices.Grow(slices.Clone(r.mcp[0].Args), 2)
	r.mcp[0].Args = args
	for range 2 {
		_, _, _, err := oneShot(ctxFor(t), r, false, func(ai.StreamChunk) {})
		require.NoError(t, err, logredact.Full(err))
	}
	assert.Equal(t, []string{"", ""}, args[len(args):len(args)+2])
	sessions := f.sessionsNew(t)
	require.Len(t, sessions, 2)
	first, second := sessions[0].MCPServers[0].Args, sessions[1].MCPServers[0].Args
	assert.NotEqual(t, first[len(first)-1], second[len(second)-1])
}

// A folder turn is a process of its own, also in a Client that keeps one: the
// tools are checked at the end of each.
func TestAgyFolder_NoKeptSession(t *testing.T) {
	f := newFolderFake(t, serverLives)
	c := folderChat(t, f)
	c.KeepSession()
	for range 2 {
		a := ask(t, c, "hi", "")
		require.NoError(t, a.err, logredact.Full(a.err))
		assert.Empty(t, a.id, "no session to go on in")
		f.assertGone(t)
	}
	assert.Len(t, f.launches(t), 2)
}

// folderTokens is what the fake counts for a turn (used), in the ledger's row.
var folderTokens = llmusage.Tokens{Input: 10, CacheRead: 3, Output: 5}

func TestAgyFolder_ToolsMustLiveToTheEnd(t *testing.T) {
	read := `{"Arguments":{"path":"a.txt"},"ServerName":"watchtower","ToolName":"folder_read"}`
	failedCall := play(toolCall("tool_call", "pending", "t", mcpTool, read), asks("t", mcpTool, read),
		toolCall("tool_call_update", "failed", "t", mcpTool, read), says("Hello"), used(10, 5), endsWith("end_turn"))
	for name, tc := range map[string]struct {
		server string
		prompt string
		text   string // "" = the answer is good
		is     error
	}{
		"it lives":               {serverLives, "hi", "", nil},
		"a failed call":          {serverLives, failedCall, "", nil},
		"it never started":       {serverNever, "hi", "Watchtower's tools did not start in Antigravity CLI", acpkit.ErrToolsNotStarted},
		"it died on the way":     {serverDies, "hi", "Watchtower's tools stopped during the answer", acpkit.ErrToolsStopped},
		"it cannot be told":      {serverUnknown, "hi", "Watchtower could not check that its tools were there", nil},
		"a failed call, it died": {serverDies, failedCall, "Watchtower's tools stopped during the answer", acpkit.ErrToolsStopped},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.server == serverUnknown && os.Geteuid() == 0 {
				t.Skip("root opens a file of mode 000, so the check can be made")
			}
			f := newFolderFake(t, tc.server)
			calls := ledger(t)
			// The host's status holds a refused sign-in, of a provider with a
			// key of its own: only a good call clears it.
			refused := providers.WithFailure("claude", providers.Auth, errors.New("401"))
			note := func() { providers.NoteHostOutcome(string(ID), refused) }
			note()
			t.Cleanup(func() { providers.NoteHostOutcome(string(ID), nil) })
			check := func(t *testing.T, n int, err error) {
				t.Helper()
				reason := providers.LastHostReason(string(ID), "")
				if tc.text == "" {
					assert.Empty(t, reason, "the call says the route works")
				} else {
					assert.Equal(t, providers.ReasonLoginExpired, reason, "lost tools say nothing about the route")
				}
				note()
				require.Len(t, calls(), n, "the model was called")
				row := calls()[n-1]
				assert.Equal(t, tc.text == "", row.OK)
				assert.Equal(t, folderTokens, row.Tokens, "what agy counted, also when the turn failed")
				if tc.text == "" {
					require.NoError(t, err, logredact.Full(err))
					return
				}
				assert.Equal(t, providers.Transport, failureOf(t, err).Category)
				assert.ErrorIs(t, err, digest.ErrAICall, "an outage: the item is not charged")
				assert.Contains(t, logredact.Full(err), tc.text)
				assert.NotContains(t, logredact.Full(err), "mcp-ready", "no path")
				if tc.is != nil {
					assert.ErrorIs(t, err, tc.is)
				}
			}
			a := ask(t, folderChat(t, f), tc.prompt, "")
			assert.Equal(t, "Hello", strings.TrimSpace(a.text), "the answer has text in every case")
			check(t, 1, a.err)
			assert.Len(t, f.launches(t), 1)
			f.assertGone(t)

			_, _, err := folderChat(t, f).QuerySync(ctxFor(t), "", tc.prompt, "")
			check(t, 2, err)
		})
	}
}

// An answer with no text says why it has none: the tools were gone, or agy had
// nothing to say.
func TestAgyFolder_EmptyAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		server string
		want   providers.ErrorCategory
		says   string
	}{
		"it lives":           {serverLives, providers.InvalidOutput, "Antigravity CLI returned an empty result"},
		"it never started":   {serverNever, providers.Transport, "Watchtower's tools did not start in Antigravity CLI"},
		"it died on the way": {serverDies, providers.Transport, "Watchtower's tools stopped during the answer"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFolderFake(t, tc.server)
			check := func(t *testing.T, err error) {
				t.Helper()
				assert.Equal(t, tc.want, failureOf(t, err).Category)
				assert.Contains(t, logredact.Full(err), tc.says)
			}
			prompt := play(used(10, 0), endsWith("end_turn"))
			check(t, ask(t, folderChat(t, f), prompt, "").err)
			_, _, err := folderChat(t, f).QuerySync(ctxFor(t), "", prompt, "")
			check(t, err)
		})
	}
}

// Without its tools a turn has failed anyway; what failed it first is said.
func TestAgyFolder_FirstFailureWins(t *testing.T) {
	const limit = "5-hour usage limit reached" // a sentence of the program, as in failure.go
	hosts := `{"Path":"/etc/hosts"}`
	goesOn := `{"do":"await"}`
	for name, tc := range map[string]struct {
		prompt string
		turns  int
		cancel bool
		want   providers.ErrorCategory
		says   string // the failure's own words
	}{
		"quota":          {prompt: play(says("Hel"), fails(-32603, limit)), want: providers.Quota, says: limit},
		"turn cap":       {prompt: seq(toolTurns(3, true), endsWith("end_turn")), turns: 2, want: providers.Budget, says: "stopped after 2 model turns"},
		"refused tool":   {prompt: play(says("Hello"), toolCall("tool_call", "completed", "t", readTool, hosts), endsWith("end_turn")), want: providers.Capability, says: "Antigravity CLI was stopped (the agent used a tool it may not use)"},
		"refused, asked": {prompt: play(says("Hello"), asks("t", readTool, hosts), endsWith("end_turn")), want: providers.Capability, says: "Antigravity CLI was stopped (the agent used a tool it may not use)"},
		"executor":       {prompt: play(says(executorFailure+" x"), endsWith("end_turn")), want: providers.Capability, says: "Antigravity CLI could not start its agent"},
		"cancelled":      {prompt: play(says("Hello there"), goesOn, endsWith("cancelled")), cancel: true, want: providers.Cancelled, says: "context canceled"},
		"stop reason":    {prompt: play(says("Hello"), used(10, 5), endsWith("refusal")), want: providers.Policy, says: "Antigravity CLI stopped before the end of its answer: refusal"},
		"crash":          {prompt: play(says("Hello"), `{"do":"exit"}`), want: providers.Transport, says: "Antigravity CLI stopped before it answered"},
	} {
		for _, server := range []string{serverNever, serverDies} {
			t.Run(name+"/"+server, func(t *testing.T) {
				check := func(t *testing.T, err error) {
					t.Helper()
					require.Error(t, err)
					assert.Equal(t, tc.want, failureOf(t, err).Category, logredact.Full(err))
					assert.Contains(t, logredact.Full(err), tc.says)
					assert.NotErrorIs(t, err, acpkit.ErrToolsNotStarted)
					assert.NotErrorIs(t, err, acpkit.ErrToolsStopped)
					assert.NotContains(t, logredact.Full(err), "Watchtower's tools")
				}
				calls := ledger(t)
				ctx, cancel := context.WithCancel(ctxFor(t))
				defer cancel()
				f := newFolderFake(t, server)
				c := folderChat(t, f)
				c.SetMaxTurns(tc.turns)
				chunks, errs, sids := c.Query(ctx, "", tc.prompt, "")
				for range chunks {
					if tc.cancel {
						cancel()
					}
				}
				err := <-errs
				<-sids
				check(t, err)
				require.Len(t, calls(), 1)
				assert.False(t, calls()[0].OK)
				f.assertGone(t)
				if !tc.cancel {
					_, _, err := c.QuerySync(ctx, "", tc.prompt, "")
					check(t, err)
				}
			})
		}
	}
}

// A folder turn has the three tools of our server and nothing else: not agy's
// own ways to a file, and no other server's.
func TestAgyFolder_GuardPassesOnlyOurTools(t *testing.T) {
	folderCall := func(server, name, args string) string {
		return fmt.Sprintf(`{"Arguments":%s,"ServerName":%q,"ToolName":%q}`, args, server, name)
	}
	for name, args := range map[string]string{
		"folder_list": `{"path":"sub"}`, "folder_search": `{"query":"word"}`, "folder_read": `{"path":"a.txt"}`,
	} {
		t.Run(name, func(t *testing.T) {
			input := folderCall(serverName, name, args)
			tool, got, ok := ownCall(json.RawMessage(input))
			assert.True(t, ok)
			assert.Equal(t, name, tool)
			assert.JSONEq(t, args, string(got))

			f := newFolderFake(t, serverLives)
			a := ask(t, folderChat(t, f), play(toolCall("tool_call", "pending", "t", mcpTool, input), asks("t", mcpTool, input),
				toolCall("tool_call_update", "completed", "t", mcpTool, input), says("Done"), endsWith("end_turn")), "")
			require.NoError(t, a.err, logredact.Full(a.err))
			require.Len(t, a.tools, 2)
			assert.Equal(t, "mcp__watchtower__"+name, a.tools[0].Name)
			assert.JSONEq(t, args, string(a.tools[0].Args))
			assert.Contains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
		})
	}
	for name, step := range map[string]struct{ tool, input string }{
		"agy's own read":         {readTool, `{"Path":"%FOLDER%/a.txt"}`},
		"agy's own search":       {"grep_search", `{"Query":"word","SearchPath":"%FOLDER%"}`},
		"agy's own list":         {"list_dir", `{"DirectoryPath":"%FOLDER%"}`},
		"agy's own shell":        {"run_command", `{"CommandLine":"ls"}`},
		"our tool's bare name":   {"folder_read", `{"path":"a.txt"}`},
		"another server's tool":  {mcpTool, folderCall("elsewhere", "folder_read", `{"path":"a.txt"}`)},
		"a server of no name":    {mcpTool, folderCall("", "folder_read", `{"path":"a.txt"}`)},
		"one spelled in capital": {mcpTool, folderCall("Watchtower", "folder_read", `{"path":"a.txt"}`)},
	} {
		for how, message := range map[string]func(tool, input string) string{
			"asked":   func(tool, input string) string { return asks("t", tool, input) },
			"unasked": func(tool, input string) string { return toolCall("tool_call", "completed", "t", tool, input) },
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				f := newFolderFake(t, serverLives)
				c := folderChat(t, f)
				input := strings.ReplaceAll(step.input, "%FOLDER%", c.readFolder)
				a := ask(t, c, play(message(step.tool, input), says("done"), endsWith("end_turn")), "")
				assertRefused(t, f, "", a.err)
				assert.Empty(t, a.tools)
			})
		}
	}
}

// The spec reviewer's client: the folder alone, under a turn cap. However the
// call ends, neither agy nor its tool server is left.
func TestAgyFolder_AgentClientKeepsTheCapAndLeavesNoProcess(t *testing.T) {
	answer := func(responses int, end ...string) string {
		return seq(toolTurns(responses-1, true), says("Hello"), used(9, 9), end)
	}
	for name, tc := range map[string]struct {
		prompt string
		cancel bool
		want   providers.ErrorCategory // "" = the answer is good
	}{
		"at the cap":   {prompt: answer(3, endsWith("end_turn"))},
		"past the cap": {prompt: answer(4, endsWith("end_turn")), want: providers.Budget},
		"cancelled":    {prompt: answer(3, `{"do":"await"}`, endsWith("cancelled")), cancel: true, want: providers.Cancelled},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := newFolderFake(t, serverLives)
			p, done, err := module{}.NewAgentClient(llmclient.Options{Config: f.cfg, DBPath: "x.db", NoMCP: true, ReadFolder: t.TempDir(), MaxTurns: 3})
			require.NoError(t, err)
			defer done()
			ctx, cancel := context.WithCancel(ctxFor(t))
			defer cancel()
			chunks, errs, sids := p.Query(ctx, "", tc.prompt, "")
			for c := range chunks {
				if tc.cancel && strings.Contains(c.Text, "Hello") {
					cancel()
				}
			}
			err = <-errs
			<-sids
			if tc.want == "" {
				require.NoError(t, err, logredact.Full(err))
			} else {
				assert.Equal(t, tc.want, failureOf(t, err).Category)
			}
			require.Len(t, calls(), 1)
			assert.Equal(t, tc.want == "", calls()[0].OK)

			pids := f.lines(t, serverPids)
			require.Len(t, pids, 1)
			var agent, server int
			_, err = fmt.Sscan(pids[0], &agent, &server)
			require.NoError(t, err)
			for who, pid := range map[string]int{"agy": agent, "its tool server": server} {
				require.Greater(t, pid, 1)
				// The server is no child of ours: with its agy gone, init reaps it.
				assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) },
					10*time.Second, 10*time.Millisecond, "%s is gone", who)
			}
		})
	}
}

// The reviewers' readonly profile is for a call that has the folder alone.
func TestAgyFolder_Profile(t *testing.T) {
	folder := func(dbPath string) *Client {
		c := NewClient("", dbPath, nil)
		c.SetReadFolder("/folder")
		return c
	}
	assert.Equal(t, providers.ToolPreflight, folder("x.db").InvocationProfile())
	assert.Equal(t, providers.ReviewReadonly, folder("").InvocationProfile())
	c := folder("x.db")
	c.SetNoMCPServers()
	assert.Equal(t, providers.ReviewReadonly, c.InvocationProfile())
	assert.Equal(t, providers.ToolPreflight, NewClient("", "", nil).InvocationProfile(), "as before without a folder")
}

// The server of a folder call is told which agent folders the owner moved, as
// their sign-ins are left out by these variables; any other call is not.
func TestAgyFolder_ServerGetsTheMovedAgentFolders(t *testing.T) {
	c := NewClient("", "x.db", nil)
	c.SetChildEnv([]string{"CODEX_HOME=/moved/codex", "XDG_DATA_HOME=/moved/data", "GEMINI_CLI_HOME=/moved/gemini", "UNRELATED=x"})
	env := func() map[string]string {
		r := c.request("", "hi")
		require.Len(t, r.mcp, 1)
		return r.mcp[0].Env
	}
	plain := env()
	for _, name := range []string{"CODEX_HOME", "XDG_DATA_HOME", "GEMINI_CLI_HOME"} {
		assert.NotContains(t, plain, name)
	}
	c.SetReadFolder(t.TempDir())
	assert.Equal(t, map[string]string{"CODEX_HOME": "/moved/codex", "XDG_DATA_HOME": "/moved/data", "GEMINI_CLI_HOME": "/moved/gemini"}, env())
}
