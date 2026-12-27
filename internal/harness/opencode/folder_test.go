package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// What becomes of the tool server of a folder call in the scripted agent.
const (
	serverLives = `
case "$line" in *'"method":"session/new"'*)
	d='%DIR%'/$$; /bin/mkdir "$d"; /usr/bin/mkfifo "$d/in" "$d/up"
	ready=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"--ready-file","\([^"]*\)".*/\1/p')
	%SERVER% "$ready" 0<>"$d/in" >"$d/up" &
	server=$!
	echo "$$ $server" >> '%DIR%/pids'
	read up < "$d/up" ;;
esac`
	serverDies = serverLives + `
case "$line" in *'"method":"session/prompt"'*) kill -9 $server; wait $server 2>/dev/null ;; esac`
	serverNever = ""
	// The file is there, and it cannot be opened.
	serverUnknown = `
case "$line" in *'"method":"session/new"'*)
	ready=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"--ready-file","\([^"]*\)".*/\1/p')
	: > "$ready"; /bin/chmod 000 "$ready" ;;
esac`
)

// folderFake is a scripted OpenCode that does with its MCP server what server
// says. The server is another process, a stand-in for `watchtower mcp`.
func folderFake(t *testing.T, server string, answers map[string]string) *fakeLLM {
	t.Helper()
	if strings.Contains(server, "%SERVER%") {
		quoted := make([]string, 0, 4)
		for _, arg := range acpkittest.Command(t, acpkittest.ToolServer) {
			quoted = append(quoted, "'"+arg+"'")
		}
		dir := t.TempDir()
		acpkittest.ReapToolServers(t, filepath.Join(dir, "pids")) // of a turn that left them
		server = strings.NewReplacer("%DIR%", dir, "%SERVER%", strings.Join(quoted, " ")).Replace(server)
	}
	return scriptedWith(t, answers, server)
}

func (f *fakeLLM) folderClient(t *testing.T, dbPath string) *Client {
	t.Helper()
	c := f.client(t, "", dbPath)
	c.SetReadFolder(t.TempDir())
	return c
}

// sessionNew is what one session/new asks for.
type sessionNew struct {
	Params struct {
		Cwd        string `json:"cwd"`
		MCPServers []struct {
			Name string   `json:"name"`
			Args []string `json:"args"`
		} `json:"mcpServers"`
	} `json:"params"`
}

func (f *fakeLLM) sessionsNew(t *testing.T) []sessionNew {
	t.Helper()
	var all []sessionNew
	for _, line := range f.requests(t, "session/new") {
		var s sessionNew
		require.NoError(t, json.Unmarshal([]byte(line), &s))
		all = append(all, s)
	}
	return all
}

func TestOpencodeFolder_OneServerEntry(t *testing.T) {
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
				cwd := filepath.Join(t.TempDir(), "cwd")
				f := folderFake(t, serverLives+"\npwd -P > '"+cwd+"'", nil)
				tc.options.Config, tc.options.ReadFolder = f.env.Config, folder
				c := build(t, tc.options).(*Client)
				c.env = f.env
				text, _, err := c.QuerySync(t.Context(), "", "hi", "")
				require.NoError(t, err)
				assert.Equal(t, "Hello", text)

				sessions := f.sessionsNew(t)
				require.Len(t, sessions, 1)
				private := sessions[0].Params.Cwd
				require.Len(t, sessions[0].Params.MCPServers, 1)
				server := sessions[0].Params.MCPServers[0]
				assert.Equal(t, serverName, server.Name)
				require.Len(t, server.Args, len(tc.want)+2)
				assert.Equal(t, tc.want, server.Args[:len(tc.want)])
				assert.Equal(t, "--ready-file", server.Args[len(tc.want)])
				assert.Equal(t, private, filepath.Dir(server.Args[len(tc.want)+1]), "the ready file is in the call's own folder")

				ran, err := os.ReadFile(cwd)
				require.NoError(t, err)
				assert.Equal(t, filepath.Base(private), filepath.Base(strings.TrimSpace(string(ran))))
				assert.NotEqual(t, folder, private)
				assert.NoDirExists(t, private, "gone with the call")
				left, err := os.ReadDir(folder)
				require.NoError(t, err)
				assert.Empty(t, left, "nothing is written to the folder that is read")
				privateConfig(t, f, "opencode-llm-tools")
			})
		}
	}
}

func TestOpencodeFolder_NoGateNoKeep(t *testing.T) {
	f := folderFake(t, serverLives, map[string]string{
		"session/prompt":      toolUses("watchtower_folder_read")["a request"],
		`"optionId":"reject"`: `{"jsonrpc":"2.0","id":3,"result":{"stopReason":"cancelled"}}`, // to the prompt
	})
	pids := filepath.Join(t.TempDir(), "pids")
	f2 := folderFake(t, serverLives+`
case "$line" in *'"method":"session/new"'*) echo "$$ $server" >> '`+pids+`' ;; esac`, nil)
	asked := false
	gate := func(context.Context, Approval) (bool, error) { asked = true; return true, nil }

	c := f.folderClient(t, "x.db")
	c.SetGate(gate)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, _, err := c.QuerySync(ctx, "", "hi", "")
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category, "refused, as in any call without a gate")
	assert.False(t, asked, "a gate is not used")
	require.Len(t, f.sessionsNew(t), 1)

	c = f2.folderClient(t, "x.db")
	c.SetGate(gate)
	c.KeepSession()
	for n := range 2 {
		text, sid := ask(t, c, "ses_1")
		assert.Equal(t, "Hello", text)
		assert.Empty(t, sid, "there is no session to go on in")
		assert.Equal(t, n+1, f2.launches(t))
		assert.Nil(t, c.live, "nothing is kept")
		started := pidPairs(t, pids)
		require.Len(t, started, n+1)
		for i, who := range []string{"the agent", "its tool server"} {
			// The server is no child of ours: with its agent gone, init reaps it.
			assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(started[n][i], 0), syscall.ESRCH) },
				10*time.Second, 10*time.Millisecond, "%s is gone after the turn", who)
		}
	}
	sessions := f2.sessionsNew(t)
	require.Len(t, sessions, 2)
	assert.NotEqual(t, sessions[0].Params.Cwd, sessions[1].Params.Cwd, "each has a ready file of its own")
	assert.Len(t, f2.requests(t, "session/delete"), 2)
	privateConfig(t, f2, "opencode-llm-tools") // and not the one of a gated call
	assert.False(t, asked)
}

// pidPairs is the "agent server" lines of file.
func pidPairs(t *testing.T, file string) [][2]int {
	t.Helper()
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var all [][2]int
	for line := range strings.Lines(string(raw)) {
		var pair [2]int
		_, err := fmt.Sscan(line, &pair[0], &pair[1])
		require.NoError(t, err)
		require.Positive(t, pair[0])
		require.Positive(t, pair[1])
		all = append(all, pair)
	}
	return all
}

// Two folder turns of one client at once: each has a process, a server and a
// ready file of its own.
func TestOpencodeFolder_TurnsAtOnce(t *testing.T) {
	// Each agent says its text, then holds its answer until the test lets it go.
	held := func(t *testing.T) (*fakeLLM, func()) {
		t.Helper()
		fifo := filepath.Join(t.TempDir(), "go")
		require.NoError(t, syscall.Mkfifo(fifo, 0o600))
		gate, err := os.OpenFile(fifo, os.O_RDWR, 0)
		require.NoError(t, err)
		t.Cleanup(func() { _ = gate.Close() })
		f := folderFake(t, serverLives+`
case "$line" in *'"method":"session/prompt"'*) printf '%s\n' '`+saysHello+`'; read go < '`+fifo+`' ;; esac`,
			map[string]string{"session/prompt": `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`})
		return f, func() {
			_, err := gate.WriteString("go\ngo\n")
			require.NoError(t, err)
		}
	}
	// atOnce runs two turns and lets them end once both have answered in part.
	atOnce := func(t *testing.T, f *fakeLLM, release func(), turn func(ctx context.Context, each func(string)) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		said, done := make(chan string, 2), make(chan error, 2)
		for range 2 {
			go func() {
				var once sync.Once
				done <- turn(ctx, func(text string) { once.Do(func() { said <- text }) })
			}()
		}
		for range 2 {
			select {
			case text := <-said:
				assert.Equal(t, "Hello", text)
			case err := <-done:
				cancel()
				<-done
				require.FailNow(t, "a turn ended while it was to be held", "%v", logredact.Full(err))
			}
		}
		assert.Equal(t, 2, f.launches(t), "both are in flight, each with a process")
		release()
		for range 2 {
			assert.NoError(t, <-done)
		}
		sessions := f.sessionsNew(t)
		require.Len(t, sessions, 2)
		var ready []string
		for _, s := range sessions {
			require.Len(t, s.Params.MCPServers, 1)
			args := s.Params.MCPServers[0].Args
			assert.Equal(t, 1, slices.Index(args, "--read-folder"))
			assert.Equal(t, s.Params.Cwd, filepath.Dir(args[len(args)-1]), "the ready file is in the call's own folder")
			ready = append(ready, args[len(args)-1])
		}
		assert.NotEqual(t, ready[0], ready[1])
	}

	t.Run("of a client", func(t *testing.T) {
		f, release := held(t)
		c := f.folderClient(t, "")
		c.KeepSession()
		atOnce(t, f, release, func(ctx context.Context, each func(string)) error {
			chunks, errs, sids := c.Query(ctx, "", "hi", "")
			for chunk := range chunks {
				each(chunk.Text)
			}
			<-sids
			return <-errs
		})
	})
	// The turns share the request's arguments, with room to add to: the ready
	// file of one must not be written there.
	t.Run("of one request", func(t *testing.T) {
		f, release := held(t)
		c := f.folderClient(t, "")
		c.KeepSession()
		r := c.request("", "hi")
		args := slices.Grow(r.mcp[0].Args, 2)
		r.mcp[0].Args = args
		atOnce(t, f, release, func(ctx context.Context, each func(string)) error {
			if err := c.admit(); err != nil {
				return err
			}
			_, _, _, _, err := c.call(ctx, r, "", false, func(chunk ai.StreamChunk) { each(chunk.Text) })
			return err
		})
		assert.Equal(t, []string{"", ""}, args[len(args):len(args)+2], "nothing is written into the request")
	})
}

// A folder call does not touch the process a chat has kept, and the chat's
// next turn has nothing of the folder.
func TestOpencodeFolder_LeavesAKeptSession(t *testing.T) {
	f := folderFake(t, `case "$line" in *'"--ready-file"'*) folder=1 ;; esac
[ -n "$folder" ] && {`+serverLives+"\n}", nil)
	c := f.client(t, "", "x.db")
	c.KeepSession()
	_, sid := ask(t, c, "")
	kept := c.live
	c.SetReadFolder(t.TempDir())
	ask(t, c, sid)
	assert.Same(t, kept, c.live)
	assert.Equal(t, 2, f.launches(t))
	c.SetReadFolder("")
	_, again := ask(t, c, sid)
	assert.Equal(t, sid, again)
	assert.Equal(t, 2, f.launches(t), "the kept process goes on")
	assert.NotContains(t, f.sessionsNew(t)[0].Params.MCPServers[0].Args, "--read-folder")
}

// OpenCode's own tools stay refused.
func TestOpencodeFolder_OnlyOurTools(t *testing.T) {
	for _, tool := range []string{"read", "shell", "webfetch"} {
		f := folderFake(t, serverLives, map[string]string{"session/prompt": toolUses(tool)["a call"] + "\n" + stops("end_turn")})
		_, _, err := f.folderClient(t, "x.db").QuerySync(t.Context(), "", "hi", "")
		assertToolRefused(t, err)
	}
}

func TestOpencodeFolder_ToolsMustLiveToTheEnd(t *testing.T) {
	const update = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"failed","content":[]}}}`
	failedCall := map[string]string{"session/prompt": toolUses("watchtower_folder_read")["a call"] + "\n" + update + "\n" + stops("end_turn")}
	for name, tc := range map[string]struct {
		server  string
		answers map[string]string
		text    string // "" = the answer is good
		is      error
	}{
		"it lives":               {serverLives, nil, "", nil},
		"a failed call":          {serverLives, failedCall, "", nil},
		"it never started":       {serverNever, nil, "Watchtower's tools did not start in OpenCode", acpkit.ErrToolsNotStarted},
		"it died on the way":     {serverDies, nil, "Watchtower's tools stopped during the answer", acpkit.ErrToolsStopped},
		"it cannot be told":      {serverUnknown, nil, "Watchtower could not check that its tools were there", nil},
		"a failed call, it died": {serverDies, failedCall, "Watchtower's tools stopped during the answer", acpkit.ErrToolsStopped},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.server == serverUnknown && os.Geteuid() == 0 {
				t.Skip("root opens a file of mode 000, so the check can be made")
			}
			calls := ledger(t)
			f := folderFake(t, tc.server, tc.answers)
			chunks, errs, sids := f.folderClient(t, "x.db").Query(t.Context(), "", "hi", "")
			var text strings.Builder
			for c := range chunks {
				text.WriteString(c.Text)
			}
			err := <-errs
			<-sids
			assert.Equal(t, "Hello", text.String(), "the answer has text in every case")
			require.Len(t, calls(), 1, "the model was called")
			assert.Equal(t, 1, f.launches(t))
			if tc.text == "" {
				require.NoError(t, err)
				return
			}
			assert.Equal(t, providers.Transport, failureOf(t, err).Category)
			assert.Contains(t, logredact.Full(err), tc.text)
			if tc.is != nil {
				assert.ErrorIs(t, err, tc.is)
			}
		})
	}
}

// An answer with no text says why it has none: the tools were gone, or
// OpenCode had nothing to say.
func TestOpencodeFolder_EmptyAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		server string
		want   providers.ErrorCategory
		says   string
	}{
		"it lives":           {serverLives, providers.InvalidOutput, "OpenCode returned an empty result"},
		"it never started":   {serverNever, providers.Transport, "Watchtower's tools did not start in OpenCode"},
		"it died on the way": {serverDies, providers.Transport, "Watchtower's tools stopped during the answer"},
	} {
		t.Run(name, func(t *testing.T) {
			f := folderFake(t, tc.server, map[string]string{"session/prompt": `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`})
			_, _, err := f.folderClient(t, "x.db").QuerySync(t.Context(), "", "hi", "")
			assert.Equal(t, tc.want, failureOf(t, err).Category)
			assert.Contains(t, logredact.Full(err), tc.says)
		})
	}
}

// Without its tools a turn has failed anyway; what failed it first is said.
func TestOpencodeFolder_FirstFailureWins(t *testing.T) {
	for name, tc := range map[string]struct {
		answers map[string]string
		turns   int
		cancel  bool
		want    providers.ErrorCategory
		says    string // the failure's own words
	}{
		"quota":       {answers: map[string]string{"session/prompt": rpcFails("-32603", "x", `{"errorName":"provider.quota"}`)}, want: providers.Quota, says: "OpenCode reached a limit: acp error -32603: x: provider.quota"},
		"turn cap":    {answers: map[string]string{"session/prompt": toolTurns(3) + stops("end_turn")}, turns: 2, want: providers.Budget, says: "stopped after 2 model turns"},
		"cancelled":   {answers: map[string]string{"session/prompt": saysHello}, cancel: true, want: providers.Cancelled, says: "context canceled"},
		"stop reason": {answers: map[string]string{"session/prompt": stops("refusal")}, want: providers.Policy, says: "OpenCode stopped before the end of its answer: refusal"},
	} {
		for server, script := range map[string]string{"never started": serverNever, "died": serverDies} {
			t.Run(name+"/"+server, func(t *testing.T) {
				quickGrace(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				c := folderFake(t, script, tc.answers).folderClient(t, "x.db")
				c.SetMaxTurns(tc.turns)
				chunks, errs, sids := c.Query(ctx, "", "hi", "")
				for range chunks {
					if tc.cancel {
						cancel()
					}
				}
				err := <-errs
				<-sids
				require.Error(t, err)
				assert.Equal(t, tc.want, failureOf(t, err).Category)
				assert.Contains(t, logredact.Full(err), tc.says)
				assert.NotErrorIs(t, err, acpkit.ErrToolsNotStarted)
				assert.NotErrorIs(t, err, acpkit.ErrToolsStopped)
				assert.NotContains(t, logredact.Full(err), "Watchtower's tools")
			})
		}
	}
}

// The reviewers' readonly profile is for a call that has the folder alone.
func TestOpencodeFolder_Profile(t *testing.T) {
	f := installLLM(t, []string{"/usr/bin/false"}, opencodetest.Script{})
	other := f.client(t, "", "x.db").InvocationProfile()
	assert.Equal(t, other, f.folderClient(t, "x.db").InvocationProfile())
	assert.Equal(t, providers.ReviewReadonly, f.folderClient(t, "").InvocationProfile())
	c := f.folderClient(t, "x.db")
	c.SetNoMCPServers()
	assert.Equal(t, providers.ReviewReadonly, c.InvocationProfile())
}

// The server of a folder call is told which agent folders the owner moved, as
// their sign-ins are left out by these variables; any other call is not.
func TestOpencodeFolder_ServerGetsTheMovedAgentFolders(t *testing.T) {
	c := &Client{dbPath: "x.db"}
	c.SetChildEnv([]string{"CODEX_HOME=/moved/codex", "XDG_DATA_HOME=/moved/data", "OPENCODE_CONFIG_DIR=/moved/opencode", "UNRELATED=x"})
	moved := []string{"CODEX_HOME", "XDG_DATA_HOME", "OPENCODE_CONFIG_DIR"}

	plain := c.watchtowerServer().Env
	for _, name := range moved {
		assert.NotContains(t, plain, name)
	}
	c.readFolder = t.TempDir()
	env := c.watchtowerServer().Env
	assert.Equal(t, "/moved/codex", env["CODEX_HOME"])
	assert.Equal(t, "/moved/data", env["XDG_DATA_HOME"])
	assert.Equal(t, "/moved/opencode", env["OPENCODE_CONFIG_DIR"])
	assert.NotContains(t, env, "UNRELATED")
	assert.NotContains(t, env, "CLAUDE_CONFIG_DIR", "not set, so not sent")
}
