package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// What becomes of the tool server of a folder call in the scripted agent.
const (
	serverLives = `
case "$line" in *'"method":"session/new"'*)
	d='%DIR%'/$$; /bin/mkdir "$d"; /usr/bin/mkfifo "$d/in" "$d/up"
	%SERVER% "$ready" 0<>"$d/in" >"$d/up" &
	tools=$!
	echo "$$ $tools" >> '%DIR%/pids'
	read up < "$d/up" ;;
esac`
	serverDies = serverLives + `
case "$line" in *'"method":"session/prompt"'*) kill -9 $tools; wait $tools 2>/dev/null ;; esac`
	serverNever = ""
	// The file is there, and it cannot be opened.
	serverUnknown = `
case "$line" in *'"method":"session/new"'*) : > "$ready"; /bin/chmod 000 "$ready" ;; esac`
)

// folderFake is a scripted Copilot that does with its MCP server what server
// says. The server is another process, a stand-in for `watchtower mcp`.
type folderFake struct {
	*fakeCopilot
	got  string // the lines the agent read
	pids string // "agent server" of each launch that started one
}

func newFolderFake(t *testing.T, server string, answers map[string]string) *folderFake {
	t.Helper()
	dir := t.TempDir()
	if strings.Contains(server, "%SERVER%") {
		quoted := make([]string, 0, 4)
		for _, arg := range acpkittest.Command(t, acpkittest.ToolServer) {
			quoted = append(quoted, "'"+arg+"'")
		}
		server = strings.NewReplacer("%DIR%", dir, "%SERVER%", strings.Join(quoted, " ")).Replace(server)
	}
	all := map[string]string{"server": "exits"} // no ready file but the server's own
	for method, text := range answers {
		all[method] = text
	}
	f := &folderFake{pids: filepath.Join(dir, "pids")}
	acpkittest.ReapToolServers(t, f.pids) // of a turn that left them
	f.fakeCopilot, f.got = scriptedWith(t, all, server)
	return f
}

func (f *folderFake) client(t *testing.T) *Client {
	t.Helper()
	c := NewClient("auto", "x.db", f.cfg)
	c.SetReadFolder(t.TempDir())
	return c
}

// sessionNew is what one session/new asks for.
type sessionNew struct {
	Method string `json:"method"`
	Params struct {
		Cwd        string `json:"cwd"`
		MCPServers []struct {
			Name string   `json:"name"`
			Args []string `json:"args"`
		} `json:"mcpServers"`
	} `json:"params"`
}

func (f *folderFake) sessionsNew(t *testing.T) []sessionNew {
	t.Helper()
	raw, err := os.ReadFile(f.got)
	require.NoError(t, err)
	var all []sessionNew
	for line := range strings.Lines(string(raw)) {
		var s sessionNew
		require.NoError(t, json.Unmarshal([]byte(line), &s))
		if s.Method == "session/new" {
			all = append(all, s)
		}
	}
	return all
}

func TestCopilotFolder_OneServerEntry(t *testing.T) {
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
			"NewQuerier": func(_ *testing.T, o llmclient.Options) ai.Provider { return Module{}.NewQuerier(o) },
			"NewAgentClient": func(t *testing.T, o llmclient.Options) ai.Provider {
				c, done, err := Module{}.NewAgentClient(o)
				require.NoError(t, err)
				t.Cleanup(done)
				return c
			},
		} {
			t.Run(name+"/"+form, func(t *testing.T) {
				f := newFolderFake(t, serverLives, nil)
				tc.options.Config, tc.options.ReadFolder, tc.options.Model = f.cfg, folder, "auto"
				text, _, err := build(t, tc.options).QuerySync(ctxFor(t), "", "hi", "")
				require.NoError(t, err, logredact.Full(err))
				assert.Equal(t, "Hello", text)

				sessions := f.sessionsNew(t)
				require.Len(t, sessions, 1)
				require.Len(t, sessions[0].Params.MCPServers, 1)
				server := sessions[0].Params.MCPServers[0]
				require.Len(t, server.Args, len(tc.want)+2)
				assert.Equal(t, tc.want, server.Args[:len(tc.want)])
				assert.Equal(t, "--ready-file", server.Args[len(tc.want)])
				private := filepath.Dir(sessions[0].Params.Cwd) // the call's own folder
				assert.Equal(t, private, filepath.Dir(server.Args[len(tc.want)+1]), "the ready file is in it")
				assert.NoDirExists(t, private, "gone with the call")
				left, err := os.ReadDir(folder)
				require.NoError(t, err)
				assert.Empty(t, left, "nothing is written to the folder that is read")

				// The permissions of a call without a folder.
				assert.Regexp(t, regexp.MustCompile(`^watchtower_[0-9a-f]{12}$`), server.Name)
				launches := f.launches(t)
				require.Len(t, launches, 1)
				argv, _, _ := strings.Cut(strings.TrimPrefix(launches[0], "args="), " home=")
				assert.Equal(t, "--acp --disable-builtin-mcps --no-auto-update --sync-session=off --disallow-temp-dir --deny-tool=shell --deny-tool=write"+
					" --allow-tool="+server.Name+" --available-tools="+server.Name, argv)
			})
		}
	}
}

// The turns of one request share its arguments, with room to add to: the ready
// file of a turn is its own and is not written there.
func TestCopilotFolder_ReadyFileOfItsOwn(t *testing.T) {
	f := newFolderFake(t, serverLives, nil)
	r := f.client(t).request("", "hi")
	args := slices.Grow(slices.Clone(r.server.Args), 2)
	r.server.Args = args
	for range 2 {
		_, _, err := ask(ctxFor(t), r)
		require.NoError(t, err, logredact.Full(err))
	}
	assert.Equal(t, []string{"", ""}, args[len(args):len(args)+2])
	sessions := f.sessionsNew(t)
	require.Len(t, sessions, 2)
	first, second := sessions[0].Params.MCPServers[0].Args, sessions[1].Params.MCPServers[0].Args
	assert.NotEqual(t, first[len(first)-1], second[len(second)-1])
}

func TestCopilotFolder_ToolsMustLiveToTheEnd(t *testing.T) {
	failedCall := map[string]string{"session/prompt": sent(toolStep+`"folder_read"`) +
		sent(`"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"failed"`) + turnAnswer}
	for name, tc := range map[string]struct {
		server  string
		answers map[string]string
		text    string // "" = the answer is good
		is      error
	}{
		"it lives":               {serverLives, nil, "", nil},
		"a failed call":          {serverLives, failedCall, "", nil},
		"it never started":       {serverNever, nil, "Watchtower's tools did not start in Copilot", acpkit.ErrToolsNotStarted},
		"it died on the way":     {serverDies, nil, "Watchtower's tools stopped during the answer", acpkit.ErrToolsStopped},
		"it cannot be told":      {serverUnknown, nil, "Watchtower could not check that its tools were there", nil},
		"a failed call, it died": {serverDies, failedCall, "Watchtower's tools stopped during the answer", acpkit.ErrToolsStopped},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.server == serverUnknown && os.Geteuid() == 0 {
				t.Skip("root opens a file of mode 000, so the check can be made")
			}
			f := newFolderFake(t, tc.server, tc.answers)
			check := func(t *testing.T, err error) {
				t.Helper()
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
			calls := ledger(t)
			chunks, errs, sids := f.client(t).Query(ctxFor(t), "", "hi", "")
			var text strings.Builder
			for c := range chunks {
				text.WriteString(c.Text)
			}
			err := <-errs
			<-sids
			assert.Equal(t, "Hello", text.String(), "the answer has text in every case")
			check(t, err)
			require.Len(t, calls(), 1, "the model was called")
			assert.Equal(t, tc.text == "", calls()[0].OK)
			assert.Len(t, f.launches(t), 1)

			_, _, err = f.client(t).QuerySync(ctxFor(t), "", "hi", "")
			check(t, err)
			require.Len(t, calls(), 2)
			assert.Equal(t, tc.text == "", calls()[1].OK)
		})
	}
}

// An answer with no text says why it has none: the tools were gone, or
// Copilot had nothing to say.
func TestCopilotFolder_EmptyAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		server string
		want   providers.ErrorCategory
		says   string
	}{
		"it lives":           {serverLives, providers.InvalidOutput, "Copilot returned an empty result"},
		"it never started":   {serverNever, providers.Transport, "Watchtower's tools did not start in Copilot"},
		"it died on the way": {serverDies, providers.Transport, "Watchtower's tools stopped during the answer"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFolderFake(t, tc.server, map[string]string{"session/prompt": endTurn})
			check := func(t *testing.T, err error) {
				t.Helper()
				assert.Equal(t, tc.want, failureOf(t, err).Category)
				assert.Contains(t, logredact.Full(err), tc.says)
			}
			chunks, errs, sids := f.client(t).Query(ctxFor(t), "", "hi", "")
			for range chunks { //nolint:revive // there is no text
			}
			err := <-errs
			<-sids
			check(t, err)
			_, _, err = f.client(t).QuerySync(ctxFor(t), "", "hi", "")
			check(t, err)
		})
	}
}

// Without its tools a turn has failed anyway; what failed it first is said.
func TestCopilotFolder_FirstFailureWins(t *testing.T) {
	prompt := func(lines string) map[string]string {
		return map[string]string{"session/prompt": lines, "session/cancel": `{"jsonrpc":"2.0","id":%ASK%,"result":{"stopReason":"cancelled"}}`}
	}
	for name, tc := range map[string]struct {
		answers map[string]string
		turns   int
		cancel  bool
		want    providers.ErrorCategory
		says    string // the failure's own words
	}{
		"limit":        {answers: prompt(rpcError("weekly limit reached")), want: providers.RateLimit, says: "Copilot reached a limit: acp error -32603: weekly limit reached"},
		"turn cap":     {answers: prompt(responses(3, responseMark)), turns: 2, want: providers.Budget, says: "stopped after 2 model turns"},
		"refused tool": {answers: prompt(says("m1", "Hello") + says("", cancelledNotice) + endTurn), want: providers.InvalidOutput, says: "it asked for a permission that Watchtower does not give"},
		"refused, then the turn cap": {answers: prompt(responseMark + says("m1", "Hello") + says("", cancelledNotice) + responses(2, responseMark)),
			turns: 1, want: providers.InvalidOutput, says: "it asked for a permission that Watchtower does not give"},
		"cancelled":   {answers: prompt(goesOn(turnAnswer)), cancel: true, want: providers.Cancelled, says: "context canceled"},
		"stop reason": {answers: prompt(strings.Replace(turnAnswer, "end_turn", "refusal", 1)), want: providers.Policy, says: "Copilot stopped before the end of its answer: refusal"},
	} {
		for server, script := range map[string]string{"never started": serverNever, "died": serverDies} {
			t.Run(name+"/"+server, func(t *testing.T) {
				check := func(t *testing.T, err error) {
					t.Helper()
					require.Error(t, err)
					assert.Equal(t, tc.want, failureOf(t, err).Category)
					assert.Contains(t, logredact.Full(err), tc.says)
					assert.NotErrorIs(t, err, acpkit.ErrToolsNotStarted)
					assert.NotErrorIs(t, err, acpkit.ErrToolsStopped)
					assert.NotContains(t, logredact.Full(err), "Watchtower's tools")
				}
				calls := ledger(t)
				ctx, cancel := context.WithCancel(ctxFor(t))
				defer cancel()
				f := newFolderFake(t, script, tc.answers)
				c := f.client(t)
				c.SetMaxTurns(tc.turns)
				chunks, errs, sids := c.Query(ctx, "", "hi", "")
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
				if !tc.cancel {
					_, _, err := c.QuerySync(ctx, "", "hi", "")
					check(t, err)
				}
			})
		}
	}
}

// The spec reviewer's client: the folder alone, under a turn cap. However the
// call ends, neither the agent nor its tool server is left.
func TestCopilotFolder_AgentClientKeepsTheCapAndLeavesNoProcess(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		cancel bool
		want   providers.ErrorCategory // "" = the answer is good
	}{
		"at the cap":   {answer: responses(3, responseMark)},
		"past the cap": {answer: responses(4, responseMark), want: providers.Budget},
		"cancelled":    {answer: goesOn(responses(3, responseMark)), cancel: true, want: providers.Cancelled},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := newFolderFake(t, serverLives, map[string]string{"session/prompt": tc.answer})
			p, done, err := Module{}.NewAgentClient(llmclient.Options{Config: f.cfg, DBPath: "x.db", NoMCP: true, ReadFolder: t.TempDir(), MaxTurns: 3})
			require.NoError(t, err)
			defer done()
			ctx, cancel := context.WithCancel(ctxFor(t))
			defer cancel()
			chunks, errs, sids := p.Query(ctx, "", "hi", "")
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

			raw, err := os.ReadFile(f.pids)
			require.NoError(t, err)
			var agent, server int
			_, err = fmt.Sscan(string(raw), &agent, &server)
			require.NoError(t, err)
			for who, pid := range map[string]int{"the agent": agent, "its tool server": server} {
				require.Greater(t, pid, 1)
				// The server is no child of ours: with its agent gone, init reaps it.
				assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) },
					10*time.Second, 10*time.Millisecond, "%s is gone", who)
			}
		})
	}
}

// The reviewers' readonly profile is for a call that has the folder alone.
func TestCopilotFolder_Profile(t *testing.T) {
	folder := func(dbPath string) *Client {
		c := NewClient("auto", dbPath, nil)
		c.SetReadFolder("/folder")
		return c
	}
	assert.Equal(t, providers.ToolPreflight, folder("x.db").InvocationProfile())
	assert.Equal(t, providers.ReviewReadonly, folder("").InvocationProfile())
	c := folder("x.db")
	c.SetNoMCPServers()
	assert.Equal(t, providers.ReviewReadonly, c.InvocationProfile())
	assert.Equal(t, providers.ToolPreflight, NewClient("auto", "", nil).InvocationProfile(), "as before without a folder")
}

// The server of a folder call is told which agent folders the owner moved, as
// their sign-ins are left out by these variables; any other call is not.
func TestCopilotFolder_ServerGetsTheMovedAgentFolders(t *testing.T) {
	c := &Client{dbPath: "x.db"}
	c.SetChildEnv([]string{"CODEX_HOME=/moved/codex", "XDG_DATA_HOME=/moved/data", "OPENCODE_CONFIG_DIR=/moved/opencode", "UNRELATED=x"})
	moved := []string{"CODEX_HOME", "XDG_DATA_HOME", "OPENCODE_CONFIG_DIR"}

	plain := c.watchtowerServer(c.serverArgs()).Env
	for _, name := range moved {
		assert.NotContains(t, plain, name)
	}
	c.readFolder = t.TempDir()
	env := c.watchtowerServer(c.serverArgs()).Env
	assert.Equal(t, "/moved/codex", env["CODEX_HOME"])
	assert.Equal(t, "/moved/data", env["XDG_DATA_HOME"])
	assert.Equal(t, "/moved/opencode", env["OPENCODE_CONFIG_DIR"])
	assert.NotContains(t, env, "UNRELATED")
	assert.NotContains(t, env, "CLAUDE_CONFIG_DIR", "not set, so not sent")
}
