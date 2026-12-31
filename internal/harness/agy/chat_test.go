package agy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

const ownInput = `{"Arguments":{"q":"x"},"ServerName":"watchtower","ToolName":"search"}`

// capturedTurn is a prompt answered with the captured turn, whose server is
// ours and whose files are under the private root.
func capturedTurn(t *testing.T) string {
	t.Helper()
	text := string(readFile(t, "testdata/l0/acp_prompt_mcp_turn.golden.json"))
	text = strings.ReplaceAll(text, "/Users/user/.gemini/antigravity-cli", dataMark)
	text = strings.ReplaceAll(text, "wtprobe", serverName)
	return playMark + text
}

type asked struct {
	text   string
	id     string
	tools  []ai.ToolEvent
	usages []*ai.TurnUsage
	err    error
}

func ask(t *testing.T, c *Client, user, session string) asked {
	t.Helper()
	chunks, errs, ids := c.Query(ctxFor(t), "system", user, session)
	var a asked
	for chunk := range chunks {
		a.text += chunk.Text
		if chunk.Tool != nil {
			a.tools = append(a.tools, *chunk.Tool)
		}
		if chunk.Usage != nil {
			a.usages = append(a.usages, chunk.Usage)
		}
	}
	a.err = <-errs
	a.id = <-ids
	return a
}

func chat(t *testing.T, f *fakeAgy) *Client {
	t.Helper()
	c := NewClient("", "x.db", f.cfg)
	c.EmitToolEvents()
	c.KeepSession()
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// The captured turn: our tool runs without a question to the owner, the chat
// sees it under the name the other providers give it, and nothing of the file
// agy read before it.
func TestAgyChatUsesOurTools(t *testing.T) {
	f := newFakeAgy(t)
	c := chat(t, f)
	c.SetMCPArgs([]string{"--chat", "--surface", "target", "--conversation", "12", "--turn", "t1"})
	a := ask(t, c, capturedTurn(t), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	assert.Equal(t, "pong-7731", strings.TrimSpace(a.text))
	require.Len(t, a.tools, 2)
	assert.Equal(t, "mcp__watchtower__wt_ping", a.tools[0].Name)
	assert.JSONEq(t, `{}`, string(a.tools[0].Args))
	assert.Equal(t, "mcp__watchtower__wt_ping", a.tools[1].Name)
	assert.True(t, a.tools[1].OK)
	assert.Equal(t, "pong-7731", a.tools[1].Result)
	require.Len(t, a.usages, 1)
	assert.Contains(t, normal(f.requests(t, "session/set_config_option")), `"configId":"mode","value":"accept-edits"`)
	assert.Contains(t, f.requests(t, "session/new")[0], `"name":"watchtower"`)
	// The conversation's number is how the server finds the chat's brainstorm
	// (TGT-BRIEF-03).
	assert.Contains(t, f.requests(t, "session/new")[0],
		`"mcp","--db-path","x.db","--chat","--surface","target","--conversation","12","--turn","t1"`)
	assert.Contains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
}

// Anything but a tool of our server ends the run: the turn fails, whatever it
// answers, the process is gone, and the next turn has a new one.
func TestAgyChatRefusesEverythingElse(t *testing.T) {
	other := strings.Replace(ownInput, "watchtower", "elsewhere", 1)
	fixed := func(messages ...string) []string { return messages }
	path := func(rest string) string { return `{"Path":"` + dataMark + rest + `"}` }
	reads := func(rest string) []string {
		return fixed(toolCall("tool_call", "completed", "t", readTool, path(rest)))
	}
	for name, turn := range map[string][]string{
		"asks for another server":                 fixed(toolCall("tool_call", "pending", "t", mcpTool, other), asks("t", mcpTool, other)),
		"runs another server unasked":             fixed(toolCall("tool_call", "completed", "t", mcpTool, other)),
		"asks for another tool":                   fixed(asks("t", "run_command", `{"CommandLine":"ls"}`)),
		"runs another tool unasked":               fixed(toolCall("tool_call", "completed", "t", "run_command", `{"CommandLine":"ls"}`)),
		"asks to read a file":                     fixed(asks("t", readTool, `{"Path":"/etc/hosts"}`)),
		"reads a file":                            fixed(toolCall("tool_call", "completed", "t", readTool, `{"Path":"/etc/hosts"}`)),
		"reads another server's tool":             reads("/mcp/elsewhere/x.json"),
		"reads a conversation":                    reads("/conversations/x.json"),
		"asks to read a conversation":             fixed(asks("t", readTool, path("/conversations/x.json"))),
		"follows a link out":                      reads("/mcp/watchtower/linked.json"),
		"asks to follow a link out":               fixed(asks("t", readTool, path("/mcp/watchtower/linked.json"))),
		"follows a link to a conversation":        reads("/mcp/watchtower/conversation.json"),
		"asks to follow a link to a conversation": fixed(asks("t", readTool, path("/mcp/watchtower/conversation.json"))),
		"reads a folder":                          reads("/mcp/watchtower/folder.json"),
		"reads what is not there":                 reads("/mcp/watchtower/missing.json"),
		"names a path twice":                      fixed(asks("t", readTool, `{"Path":"/etc/hosts","path":"`+dataMark+`/mcp/watchtower/x.json"}`)),
		"climbs out of the folder":                reads("/../../../../../mcp/watchtower/x.json"),
		"reads a description elsewhere":           fixed(toolCall("tool_call", "completed", "t", readTool, `{"Path":"/tmp/mcp/watchtower/x.json"}`)),
		"lists another server's resources":        fixed(toolCall("tool_call", "completed", "t", listTool, `{"ServerName":"elsewhere"}`)),
		"lists every server's resources":          fixed(toolCall("tool_call", "completed", "t", listTool, `{}`)),
		"asks for another server's resources":     fixed(asks("t", listTool, `{"ServerName":"elsewhere"}`)),
		"reads a resource":                        fixed(toolCall("tool_call", "completed", "t", "read_resource", `{"ServerName":"watchtower"}`)),
		"asks to read a resource":                 fixed(asks("t", "read_resource", `{"ServerName":"watchtower"}`)),
		"searches the web":                        fixed(toolCall("tool_call", "in_progress", "t", "search_web", `{"query":"x"}`)),
		"manages a task":                          fixed(toolCall("tool_call", "completed", "t", "manage_task", `{}`)),
		"an odd input":                            fixed(toolCall("tool_call", "completed", "t", mcpTool, `"x"`)),
		"an odd tool name":                        fixed(asks("t", mcpTool, `{"ServerName":"watchtower","ToolName":"a b"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			c := chat(t, f)
			a := ask(t, c, play(append(turn, says("done"), endsWith("end_turn"))...), "")
			got := failureOf(t, a.err)
			assert.Equal(t, providers.Capability, got.Category, logredact.Full(a.err))
			require.ErrorIs(t, a.err, acpkit.ErrToolRefused)
			assert.Empty(t, a.id)
			assert.Empty(t, a.tools)
			assert.NotContains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
			f.assertGone(t)

			require.NoError(t, ask(t, c, "go on", "").err)
			assert.Len(t, f.launches(t), 2)
		})
	}
}

// The run ends at once, not when agy pleases.
func TestAgyRefusalKills(t *testing.T) {
	f := newFakeAgy(t)
	ctx := ctxFor(t)
	read := toolCall("tool_call", "completed", "t", readTool, `{"Path":"/etc/hosts"}`)
	_, _, err := NewClient("", "x.db", f.cfg).QuerySync(ctx, "", play(read, `{"do":"hang"}`), "")
	require.ErrorIs(t, err, acpkit.ErrToolRefused)
	require.NoError(t, ctx.Err())
	f.assertGone(t)
}

// A chat with no server has no tool at all, ours included.
func TestAgyChatWithoutServers(t *testing.T) {
	f := newFakeAgy(t)
	c := chat(t, f)
	assert.Equal(t, providers.ToolPreflight, c.InvocationProfile())
	c.SetNoMCPServers()
	assert.Equal(t, providers.ReviewReadonly, c.InvocationProfile())
	a := ask(t, c, play(asks("t", mcpTool, ownInput), says("x"), endsWith("end_turn")), "")
	require.ErrorIs(t, a.err, acpkit.ErrToolRefused)
	assert.Contains(t, f.requests(t, "session/new")[0], `"mcpServers":[]`)
}

func TestAgyChatKeepsItsProcess(t *testing.T) {
	calls := ledger(t)
	f := newFakeAgy(t)
	c := chat(t, f)
	one := ask(t, c, "one", "")
	require.NoError(t, one.err)
	assert.Equal(t, "Hello", one.text)
	c.SetReplay("REPLAY\n")
	two := ask(t, c, "two", one.id)
	require.NoError(t, two.err)
	assert.Equal(t, one.id, two.id)
	assert.Len(t, f.launches(t), 1)
	assert.Len(t, calls(), 2)
	prompts := f.requests(t, "session/prompt")
	assert.Contains(t, prompts[0], "Instructions:")
	assert.NotContains(t, prompts[1], "Instructions:", "the session has them")
	assert.NotContains(t, prompts[1], "REPLAY", "the session has it")

	// What a process was started with does not change: another origin has
	// another one.
	_, _, err := c.QuerySync(aiconsent.WithAdmitted(ctxFor(t), "phase:digests"), "", "three", two.id)
	require.NoError(t, err)
	assert.Len(t, f.launches(t), 2)

	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
	f.assertGone(t)
	_, _, err = c.QuerySync(ctxFor(t), "", "four", "")
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
	assert.Len(t, f.launches(t), 2, "nothing runs after Close")
}

// Nor does a kept process serve a turn with another environment or other
// servers.
func TestAgyChatChangeStartsANewProcess(t *testing.T) {
	for name, change := range map[string]func(*Client){
		"environment": func(c *Client) { c.SetChildEnv(append(os.Environ(), "WT_TEST_OTHER=1")) },
		"servers":     func(c *Client) { c.SetMCPArgs([]string{"--other"}) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			c := chat(t, f)
			c.SetChildEnv(os.Environ())
			one := ask(t, c, "one", "")
			require.NoError(t, one.err)
			c.SetChildEnv(os.Environ()) // the same again is no change
			two := ask(t, c, "two", one.id)
			require.NoError(t, two.err)
			require.Len(t, f.launches(t), 1)
			change(c)
			three := ask(t, c, "three", two.id)
			require.NoError(t, three.err)
			assert.Len(t, f.launches(t), 2)
			assert.NotEqual(t, two.id, three.id)
		})
	}
}

// assertNewFiles checks that both processes of a chat found the root's two
// files.
func assertNewFiles(t *testing.T, f *fakeAgy) {
	t.Helper()
	assert.Len(t, f.roots(t), 2)
	assert.Equal(t, []string{askSettings, askSettings}, f.lines(t, "settings"))
	assert.Equal(t, []string{serverAgent, serverAgent}, f.agents(t))
}

// After its process died, or after a restart of the host, the chat goes on in
// a new session with the conversation in its prompt. agy's own session is
// never loaded.
func TestAgyChatResumeAfterRestart(t *testing.T) {
	check := func(t *testing.T, f *fakeAgy, c *Client, old asked) {
		t.Helper()
		c.SetReplay("Earlier: one, Hello\n")
		a := ask(t, c, "two", old.id)
		require.NoError(t, a.err)
		assert.NotEqual(t, old.id, a.id)
		assert.Len(t, f.requests(t, "session/new"), 2)
		assert.Empty(t, f.requests(t, "session/load"))
		last := f.requests(t, "session/prompt")[1]
		assert.Contains(t, last, "Instructions:")
		assert.Contains(t, last, `Earlier: one, Hello\ntwo`)
		assertNewFiles(t, f)
	}
	t.Run("killed between the turns", func(t *testing.T) {
		f := newFakeAgy(t)
		c := chat(t, f)
		old := ask(t, c, "one", "")
		require.NoError(t, old.err)
		pid, _, _ := strings.Cut(f.lines(t, "launches")[0], " ")
		n, err := strconv.Atoi(pid)
		require.NoError(t, err)
		conn := c.live.conn
		require.NoError(t, syscall.Kill(n, syscall.SIGKILL))
		_, err = conn.NewSession(ctxFor(t), t.TempDir(), nil, nil) // returns once the death is known
		require.ErrorIs(t, err, acpkit.ErrCrashed)
		check(t, f, c, old)
	})
	t.Run("a new host", func(t *testing.T) {
		f := newFakeAgy(t)
		first := chat(t, f)
		old := ask(t, first, "one", "")
		require.NoError(t, old.err)
		require.NoError(t, first.Close())
		check(t, f, chat(t, f), old)
	})
	t.Run("dies in the turn", func(t *testing.T) {
		f := newFakeAgy(t)
		c := chat(t, f)
		old := ask(t, c, "one", "")
		require.NoError(t, old.err)
		a := ask(t, c, play(says("par"), `{"do":"exit"}`), old.id)
		require.ErrorIs(t, a.err, ErrTransportCrashed)
		require.NoError(t, ask(t, c, "three", old.id).err)
		assert.Len(t, f.launches(t), 2)
		assertNewFiles(t, f)
	})
}

// A cancel while our tool runs, allowed already, ends the turn and keeps the
// process for the next one.
func TestAgyChatCancelOfARunningToolKeepsTheProcess(t *testing.T) {
	f := newFakeAgy(t)
	c := chat(t, f)
	old := ask(t, c, "one", "")
	require.NoError(t, old.err)

	ctx, cancel := context.WithCancel(ctxFor(t))
	defer cancel()
	// The fake goes on past its question only once it is answered. The words
	// behind in_progress tell that the client has read that update.
	chunks, errs, _ := c.Query(ctx, "", play(
		toolCall("tool_call", "pending", "t", mcpTool, ownInput), asks("t", mcpTool, ownInput),
		toolCall("tool_call_update", "in_progress", "t", mcpTool, ownInput), says("running"),
		`{"do":"await"}`, endsWith("cancelled")), old.id)
	var started, cancelled, failed bool
	for chunk := range chunks {
		if tool := chunk.Tool; tool != nil {
			started = started || !tool.Done
			failed = failed || tool.Done && !tool.OK
		}
		if strings.Contains(chunk.Text, "running") {
			assert.True(t, started, "the tool's start comes before the text behind it")
			assert.False(t, failed, "the tool still runs")
			cancelled = true
			cancel()
		}
	}
	require.True(t, cancelled)
	assert.True(t, failed, "the cancelled tool ends as failed")
	assert.Equal(t, providers.Cancelled, failureOf(t, <-errs).Category)
	assert.Contains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)

	next := ask(t, c, "three", old.id)
	require.NoError(t, next.err, logredact.Full(next.err))
	assert.Equal(t, "Hello", next.text)
	assert.Equal(t, old.id, next.id)
	assert.Len(t, f.launches(t), 1, "the same process")
}

// Close ends a turn that hangs.
func TestAgyCloseEndsARunningTurn(t *testing.T) {
	shortGrace(t)
	f := newFakeAgy(t)
	c := chat(t, f)
	chunks, errs, _ := c.Query(ctxFor(t), "", play(says("partial"), `{"do":"hang"}`), "")
	for chunk := range chunks {
		if chunk.Text != "" {
			go func() { _ = c.Close() }()
		}
	}
	assert.Equal(t, providers.Cancelled, failureOf(t, <-errs).Category)
	require.NoError(t, c.Close())
	f.assertGone(t)
}

// A reader of the text alone gets no tool step.
func TestAgyChatPlainText(t *testing.T) {
	f := newFakeAgy(t)
	c := NewClient("", "x.db", f.cfg)
	a := ask(t, c, capturedTurn(t), "")
	require.NoError(t, a.err)
	assert.Equal(t, "pong-7731", a.text)
	assert.Empty(t, a.tools)
	assert.Empty(t, a.usages)
}

// A read of our tool's description is hidden whole: no reader starts the
// answer over at it.
func TestAgyHiddenReadKeepsTheAnswer(t *testing.T) {
	read := toolCall("tool_call", "completed", "r", readTool, `{"Path":"`+dataMark+`/mcp/watchtower/x.json"}`)
	for name, c := range map[string]struct {
		messages []string
		want     string
	}{
		"in the middle": {[]string{says("One."), read, says("Two."), endsWith("end_turn")}, "One.\n\nTwo."},
		"at the end":    {[]string{says("One."), read, endsWith("end_turn")}, "One."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			text, _, err := NewClient("", "x.db", f.cfg).QuerySync(ctxFor(t), "", play(c.messages...), "")
			require.NoError(t, err, logredact.Full(err))
			assert.Equal(t, c.want, text)
			for _, events := range []bool{false, true} {
				client := NewClient("", "x.db", f.cfg)
				if events {
					client.EmitToolEvents()
				}
				chunks, errs, _ := client.Query(ctxFor(t), "", play(c.messages...), "")
				streamed := ""
				for chunk := range chunks {
					assert.False(t, chunk.ToolBoundary)
					assert.Nil(t, chunk.Tool)
					streamed += chunk.Text
				}
				require.NoError(t, <-errs)
				assert.Equal(t, c.want, streamed)
			}
		})
	}
}

// Behind a step the reader sees, the answer starts over as before.
func TestAgyShownToolKeepsItsBoundary(t *testing.T) {
	f := newFakeAgy(t)
	turn := play(says("Let me look."), toolCall("tool_call", "completed", "t", mcpTool, ownInput), says("Two."), endsWith("end_turn"))
	text, _, err := NewClient("", "x.db", f.cfg).QuerySync(ctxFor(t), "", turn, "")
	require.NoError(t, err)
	assert.Equal(t, "Two.", text)
}

// agy may ask before it reads a description of our own tool.
func TestAgyMayAskToReadADescription(t *testing.T) {
	f := newFakeAgy(t)
	a := ask(t, chat(t, f), play(asks("r", readTool, `{"Path":"`+dataMark+`/mcp/watchtower/x.json"}`), says("x"), endsWith("end_turn")), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	assert.Contains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
}

// The ask rule of the settings file (mountedRules) makes agy ask for both reads
// of a normal step: the guard says yes to the description, then to the tool,
// and the turn ends as without the rule, in one process.
func TestAgyAskRuleSequence(t *testing.T) {
	f := newFakeAgy(t)
	read := `{"Path":"` + dataMark + `/mcp/watchtower/x.json"}`
	c := chat(t, f)
	a := ask(t, c, play(
		toolCall("tool_call", "pending", "r", readTool, read), asks("r", readTool, read), toolCall("tool_call_update", "completed", "r", readTool, read),
		toolCall("tool_call", "pending", "t", mcpTool, ownInput), asks("t", mcpTool, ownInput), toolCall("tool_call_update", "completed", "t", mcpTool, ownInput),
		says("Done."), endsWith("end_turn")), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	assert.Equal(t, "Done.", strings.TrimSpace(a.text))
	require.Len(t, a.tools, 2, "the read is no step of the answer")
	for _, tool := range a.tools {
		assert.True(t, strings.HasPrefix(tool.Name, "mcp__watchtower__"), tool.Name)
	}
	assert.Equal(t, 2, strings.Count(strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`))
	assert.Len(t, f.lines(t, "settings"), 1, "one process")
}

// Only the captured keys are read, spelled as captured and each once: a
// decoder that takes another spelling, or the first of two, would see a call
// that the guard has not checked.
func TestAgyGuardReadsOnlyTheCapturedKeys(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "data", "mcp", serverName, "x.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	path := `"Path":"` + file + `"`
	for tool, inputs := range map[string]map[string]string{
		readTool: {
			"":                    `{` + path + `}`,
			"case variant alone":  `{"path":"` + file + `"}`,
			"case variant beside": `{"Path":"/etc/hosts","path":"` + file + `"}`,
			"case variant ahead":  `{"path":"/etc/hosts",` + path + `}`,
			"duplicate":           `{"Path":"/etc/hosts",` + path + `}`,
			"duplicate, escaped":  `{"\u0050ath":"/etc/hosts",` + path + `}`,
			"unknown key":         `{` + path + `,"AbsolutePath":"/etc/hosts"}`,
			"no text":             `{"Path":["` + file + `"]}`,
			"no path":             `{}`,
			"null":                `null`,
			"something behind":    `{` + path + `} {}`,
			"cut":                 `{` + path,
			"no input":            ``,
		},
		mcpTool: {
			"":                     ownInput,
			"ServerName variant":   `{"Arguments":{},"serverName":"elsewhere","ServerName":"watchtower","ToolName":"search"}`,
			"ServerName duplicate": `{"Arguments":{},"ServerName":"elsewhere","ServerName":"watchtower","ToolName":"search"}`,
			"ToolName variant":     `{"Arguments":{},"ServerName":"watchtower","toolname":"other","ToolName":"search"}`,
			"ToolName duplicate":   `{"Arguments":{},"ServerName":"watchtower","ToolName":"other","ToolName":"search"}`,
			"Arguments variant":    `{"arguments":{"q":1},"Arguments":{},"ServerName":"watchtower","ToolName":"search"}`,
			"Arguments duplicate":  `{"Arguments":{"q":1},"Arguments":{},"ServerName":"watchtower","ToolName":"search"}`,
			"unknown key":          `{"Arguments":{},"ServerName":"watchtower","ToolName":"search","Server":"elsewhere"}`,
		},
		listTool: {
			"":              `{"ServerName":"watchtower"}`,
			"another one":   `{"ServerName":"elsewhere"}`,
			"case variant":  `{"serverName":"watchtower"}`,
			"duplicate":     `{"ServerName":"elsewhere","ServerName":"watchtower"}`,
			"unknown key":   `{"ServerName":"watchtower","Cursor":"x"}`,
			"no server":     `{}`,
			"no text":       `{"ServerName":["watchtower"]}`,
			"null":          `null`,
			"a server's id": `"watchtower"`,
		},
	} {
		for name, input := range inputs {
			t.Run(tool+" "+name, func(t *testing.T) {
				want := name == ""
				raw := json.RawMessage(input)
				killed := 0
				guard := func() *toolGuard { return newToolGuard(true, root, func() { killed++ }) }
				var ok bool
				switch tool {
				case mcpTool:
					_, _, ok = ownCall(raw)
				case listTool:
					ok = ownList(raw)
				default:
					ok = guard().ownDescription(raw)
				}
				assert.Equal(t, want, ok)

				yes, err := guard().Decide(t.Context(), acpkit.PermissionRequest{Name: tool, RawInput: raw})
				require.NoError(t, err)
				assert.Equal(t, want, yes)

				g := guard()
				g.pass(ai.StreamChunk{Tool: &ai.ToolEvent{ID: "t", Name: tool, Args: raw}})
				assert.Equal(t, want, g.err() == nil)
				if want {
					assert.Zero(t, killed)
				} else {
					assert.Equal(t, 2, killed)
				}
			})
		}
	}
}

func TestAgyOwnCall(t *testing.T) {
	tool, args, ok := ownCall(json.RawMessage(`{"ServerName":"watchtower","ToolName":"wt","Arguments":null}`))
	assert.True(t, ok)
	assert.Equal(t, "wt", tool)
	assert.JSONEq(t, `{}`, string(args))
}
