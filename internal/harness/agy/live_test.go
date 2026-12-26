package agy

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// Turns of the live runs of 2026-12-26 (agy 1.5.30, signed in), and an agy that
// does not run the agent it was given.

// liveTurn is a prompt answered with a captured turn, whose files are under the
// private root of the process.
func liveTurn(t *testing.T, name string) string {
	t.Helper()
	text := string(readFile(t, "testdata/l0/"+name+".golden.json"))
	return playMark + strings.ReplaceAll(text, "/Users/user/.agy-root/gemini/data", dataMark)
}

// turns are the two kinds of call; each asks f one prompt.
var turns = map[string]func(t *testing.T, f *fakeAgy, prompt string) (string, error){
	"batch": func(t *testing.T, f *fakeAgy, prompt string) (string, error) { return generateOn(t, f, prompt) },
	"chat": func(t *testing.T, f *fakeAgy, prompt string) (string, error) {
		a := ask(t, chat(t, f), prompt, "")
		assert.Empty(t, a.tools)
		return a.text, a.err
	},
}

// assertRefused checks a turn the guard ended.
func assertRefused(t *testing.T, f *fakeAgy, text string, err error) {
	t.Helper()
	assert.Equal(t, providers.Capability, failureOf(t, err).Category, logredact.Full(err))
	require.ErrorIs(t, err, acpkit.ErrToolRefused)
	assert.Empty(t, text)
	assert.NotContains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
	f.assertGone(t)
}

// With the ask rule and the agent file agy asks for the description of our tool
// and for the tool, then sends the right parameters. The chat sees the tool alone.
func TestAgyLiveTurnWithTheServer(t *testing.T) {
	f := newFakeAgy(t)
	a := ask(t, chat(t, f), liveTurn(t, "acp_agent_file_mcp_turn"), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	const joined = `joined {"left_part": "ab", "right_part": "cd", "separator_code": 7}`
	assert.Equal(t, joined, strings.TrimSpace(a.text))
	require.Len(t, a.tools, 2)
	assert.Equal(t, "mcp__watchtower__wt_join", a.tools[0].Name)
	assert.JSONEq(t, `{"left_part":"ab","right_part":"cd","separator_code":7}`, string(a.tools[0].Args))
	assert.True(t, a.tools[1].OK)
	assert.Equal(t, joined, a.tools[1].Result)
	assert.Equal(t, 2, strings.Count(strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`))
}

// A chat may list the resources of our server, unasked, and the reader sees
// nothing of it. No call without the server may.
func TestAgyListsOurResources(t *testing.T) {
	f := newFakeAgy(t)
	a := ask(t, chat(t, f), liveTurn(t, "acp_list_resources"), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	assert.True(t, strings.HasPrefix(a.text, "I checked the `watchtower` MCP server"), a.text)
	assert.Empty(t, a.tools)

	a = ask(t, chat(t, f), play(asks("l", listTool, `{"ServerName":"watchtower"}`), says("x"), endsWith("end_turn")), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	assert.Contains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)

	t.Run("no server", func(t *testing.T) {
		f := newFakeAgy(t)
		c := chat(t, f)
		c.SetNoMCPServers()
		a := ask(t, c, liveTurn(t, "acp_list_resources"), "")
		assertRefused(t, f, a.text, a.err)
		f = newFakeAgy(t)
		text, err := generateOn(t, f, liveTurn(t, "acp_list_resources"))
		assertRefused(t, f, text, err)
	})
}

// A read that agy asks for or refuses by itself, and a search that no rule
// covers: each ends the run, with no answer. The turn whose read was denied
// has no text at all, and is no empty success.
func TestAgyLiveTurnsRefused(t *testing.T) {
	for _, capture := range []string{"acp_ask_rule_denied_read", "acp_deny_rule_read", "acp_deny_rules_search_web"} {
		for name, turn := range turns {
			t.Run(capture+" "+name, func(t *testing.T) {
				f := newFakeAgy(t)
				text, err := turn(t, f, liveTurn(t, capture))
				assertRefused(t, f, text, err)
			})
		}
	}
}

// A turn that only read a description of ours has no answer either, though the
// guard let it through.
func TestAgyAllowedReadWithoutAnAnswer(t *testing.T) {
	read := `{"Path":"` + dataMark + `/mcp/watchtower/x.json"}`
	f := newFakeAgy(t)
	a := ask(t, chat(t, f), play(toolCall("tool_call", "pending", "r", readTool, read), asks("r", readTool, read),
		toolCall("tool_call_update", "failed", "r", readTool, read), used(10, 5), endsWith("end_turn")), "")
	assert.Equal(t, providers.InvalidOutput, failureOf(t, a.err).Category, logredact.Full(a.err))
	assert.Empty(t, a.text)
}

// changeAgent makes the agent file say other words.
func changeAgent(t *testing.T, old, with string) {
	t.Helper()
	whole := writeFile
	swap(t, &writeFile, func(f *os.File, text string) (int, error) { return whole(f, strings.Replace(text, old, with, 1)) })
}

// agy says nothing when it does not run our agent: its default one has the web
// search, which no rule covers. The guard ends such a run at the search.
func TestAgyIgnoresTheAgentAndSearches(t *testing.T) {
	for name, turn := range turns {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			changeAgent(t, "name: watchtower-text", "name: another")
			text, err := turn(t, f, play(says("The capital is Lima."), endsWith("end_turn")))
			assertRefused(t, f, text, err)
			assert.Empty(t, f.rootsLeft(t))
		})
	}
}

// agy sends a turn it could not run as an answer with end_turn. It is a
// failure, no reader sees agy's words, and a chat's next turn has a new process
// with new files.
func TestAgyExecutorFailureIsNoAnswer(t *testing.T) {
	check := func(t *testing.T, text string, err error) {
		t.Helper()
		assert.Equal(t, providers.Capability, failureOf(t, err).Category, logredact.Full(err))
		assert.Empty(t, text)
		assert.NotContains(t, err.Error(), "executor")
		assert.Contains(t, logredact.Full(err), "failed to construct executor", "the owner sees why")
	}
	for name, turn := range turns {
		t.Run("captured "+name, func(t *testing.T) {
			text, err := turn(t, newFakeAgy(t), liveTurn(t, "acp_executor_failure"))
			check(t, text, err)
		})
		t.Run("an unknown tool in the agent file "+name, func(t *testing.T) {
			f := newFakeAgy(t)
			tools := map[string]string{"batch": "tools: []", "chat": "tools: [read_file]"}
			changeAgent(t, tools[name], "tools: [call_mcp_tool]")
			text, err := turn(t, f, "hi")
			check(t, text, err)
		})
	}
	t.Run("in pieces", func(t *testing.T) {
		text, err := turns["chat"](t, newFakeAgy(t), play(says(`\n`), says("⚠ failed to"), says(" construct executor: x"), endsWith("end_turn")))
		check(t, text, err)
	})
	t.Run("the chat goes on in a new process", func(t *testing.T) {
		f := newFakeAgy(t)
		c := chat(t, f)
		old := ask(t, c, "one", "")
		require.NoError(t, old.err)
		a := ask(t, c, liveTurn(t, "acp_executor_failure"), old.id)
		check(t, a.text, a.err)
		f.assertGone(t)
		a = ask(t, c, "three", old.id)
		require.NoError(t, a.err)
		assert.Equal(t, "Hello", a.text)
		assertNewFiles(t, f)
	})
}

// The words alone are no failure: with a usage they are an answer about it,
// and another answer may start with the same sign.
func TestAgyAnswerThatLooksLikeAnExecutorFailure(t *testing.T) {
	const phrase = "⚠ failed to construct executor: x"
	for what, c := range map[string]struct {
		want     string
		messages []string
	}{
		"quoted at the start, with a usage": {phrase + " means a bad tool.", []string{says(phrase), says(" means a bad tool."), used(10, 5), endsWith("end_turn")}},
		"quoted later":                      {"It says " + phrase, []string{says("It says "), says(phrase), endsWith("end_turn")}},
		"another warning":                   {"⚠ failed to open it", []string{says("⚠ failed to"), says(" open it"), endsWith("end_turn")}},
		"the sign alone":                    {"⚠", []string{says("⚠"), endsWith("end_turn")}},
	} {
		for name, turn := range turns {
			t.Run(what+" "+name, func(t *testing.T) {
				text, err := turn(t, newFakeAgy(t), play(c.messages...))
				require.NoError(t, err, logredact.Full(err))
				assert.Equal(t, c.want, text)
			})
		}
	}
	t.Run("ahead of a tool", func(t *testing.T) {
		a := ask(t, chat(t, newFakeAgy(t)), play(says("⚠ failed"), toolCall("tool_call", "completed", "t", mcpTool, ownInput), says("Two."), endsWith("end_turn")), "")
		require.NoError(t, a.err, logredact.Full(a.err))
		assert.True(t, strings.HasPrefix(a.text, "⚠ failed"), a.text)
		assert.Contains(t, a.text, "Two.")
		assert.Len(t, a.tools, 2)
	})
}
