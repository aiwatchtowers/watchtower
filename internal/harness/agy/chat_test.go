package agy

import (
	"encoding/json"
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
func capturedTurn(t *testing.T, f *fakeAgy) string {
	t.Helper()
	text := string(readFile(t, "testdata/l0/acp_prompt_mcp_turn.golden.json"))
	text = strings.ReplaceAll(text, "/Users/user/.gemini/antigravity-cli", filepath.Join(f.home, privateHome, dataFolder))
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
	a := ask(t, c, capturedTurn(t, f), "")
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
	assert.Contains(t, f.requests(t, "session/new")[0], `"mcp","--db-path","x.db"`)
	assert.Contains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
}

// Anything but a tool of our server ends the run: the turn fails, whatever it
// answers, the process is gone, and the next turn has a new one.
func TestAgyChatRefusesEverythingElse(t *testing.T) {
	other := strings.Replace(ownInput, "watchtower", "elsewhere", 1)
	root := func(f *fakeAgy, rest string) string {
		return `{"Path":"` + filepath.Join(f.home, privateHome, dataFolder) + rest + `"}`
	}
	fixed := func(messages ...string) func(*fakeAgy) []string { return func(*fakeAgy) []string { return messages } }
	reads := func(rest string) func(*fakeAgy) []string {
		return func(f *fakeAgy) []string {
			return []string{toolCall("tool_call", "completed", "t", readTool, root(f, rest))}
		}
	}
	for name, turn := range map[string]func(*fakeAgy) []string{
		"asks for another server":       fixed(toolCall("tool_call", "pending", "t", mcpTool, other), asks("t", mcpTool, other)),
		"runs another server unasked":   fixed(toolCall("tool_call", "completed", "t", mcpTool, other)),
		"asks for another tool":         fixed(asks("t", "run_command", `{"CommandLine":"ls"}`)),
		"runs another tool unasked":     fixed(toolCall("tool_call", "completed", "t", "run_command", `{"CommandLine":"ls"}`)),
		"asks to read a file":           fixed(asks("t", readTool, `{"Path":"/etc/hosts"}`)),
		"reads a file":                  fixed(toolCall("tool_call", "completed", "t", readTool, `{"Path":"/etc/hosts"}`)),
		"reads another server's tool":   reads("/mcp/elsewhere/x.json"),
		"reads a conversation":          reads("/conversations/x.json"),
		"climbs out of the folder":      reads("/../../../../../mcp/watchtower/x.json"),
		"reads a description elsewhere": fixed(toolCall("tool_call", "completed", "t", readTool, `{"Path":"/tmp/mcp/watchtower/x.json"}`)),
		"an odd input":                  fixed(toolCall("tool_call", "completed", "t", mcpTool, `"x"`)),
		"an odd tool name":              fixed(asks("t", mcpTool, `{"ServerName":"watchtower","ToolName":"a b"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			c := chat(t, f)
			a := ask(t, c, play(append(turn(f), says("done"), endsWith("end_turn"))...), "")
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

	// What a process was started with does not change: another origin or
	// environment has another one.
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
	})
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
	a := ask(t, c, capturedTurn(t, f), "")
	require.NoError(t, a.err)
	assert.Equal(t, "pong-7731", a.text)
	assert.Empty(t, a.tools)
	assert.Empty(t, a.usages)
}

func TestAgyOwnCall(t *testing.T) {
	tool, args, ok := ownCall(json.RawMessage(`{"ServerName":"watchtower","ToolName":"wt","Arguments":null}`))
	assert.True(t, ok)
	assert.Equal(t, "wt", tool)
	assert.JSONEq(t, `{}`, string(args))
}
