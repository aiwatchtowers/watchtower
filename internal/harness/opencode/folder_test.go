package opencode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
		server = strings.NewReplacer("%DIR%", t.TempDir(), "%SERVER%", strings.Join(quoted, " ")).Replace(server)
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
		"with the database":  {llmclient.Options{DBPath: "x.db"}, withDB},
		"no other flag":      {llmclient.Options{DBPath: "x.db", MCPArgs: []string{"--chat", "--today"}}, withDB},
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
	f2 := folderFake(t, serverLives, nil)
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
		assert.Nil(t, c.live, "no process is left")
	}
	sessions := f2.sessionsNew(t)
	require.Len(t, sessions, 2)
	assert.NotEqual(t, sessions[0].Params.Cwd, sessions[1].Params.Cwd, "each has a ready file of its own")
	assert.Len(t, f2.requests(t, "session/delete"), 2)
	privateConfig(t, f2, "opencode-llm-tools") // and not the one of a gated call
	assert.False(t, asked)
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

// Without its tools a turn has failed anyway; what failed it first is said.
func TestOpencodeFolder_FirstFailureWins(t *testing.T) {
	for name, tc := range map[string]struct {
		answers map[string]string
		turns   int
		cancel  bool
		want    providers.ErrorCategory
	}{
		"quota":       {answers: map[string]string{"session/prompt": rpcFails("-32603", "x", `{"errorName":"provider.quota"}`)}, want: providers.Quota},
		"turn cap":    {answers: map[string]string{"session/prompt": toolTurns(3) + stops("end_turn")}, turns: 2, want: providers.Budget},
		"cancelled":   {answers: map[string]string{"session/prompt": saysHello}, cancel: true, want: providers.Cancelled},
		"no answer":   {answers: map[string]string{"session/prompt": `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`}, want: providers.InvalidOutput},
		"stop reason": {answers: map[string]string{"session/prompt": stops("refusal")}},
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
				if tc.want != "" {
					assert.Equal(t, tc.want, failureOf(t, err).Category)
				}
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
