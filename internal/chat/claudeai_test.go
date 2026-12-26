package chat

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/claude"
	"watchtower/internal/policy/policytest"
)

// claudeAITestOptions is a warm-session ClaudeOptions with every argv field
// set, so a test sees each flag claudeArgs can emit.
func claudeAITestOptions(mode ClaudeAIMode) ClaudeOptions {
	return ClaudeOptions{Model: "sonnet", Tools: "ToolSearch,WebSearch", AllowedTools: "mcp__watchtower",
		DisallowedTools: "Bash", ClaudeAI: mode}
}

// Off, the warm child's argv is byte-identical to the one before claude.ai
// mode existed (plus #604's --no-session-persistence; no resume since; plus
// #2595's --permission-prompt-tool stdio: every Claude chat child asks its
// gate — a session without one denies each request; and #2595 Task 8's
// --setting-sources "": no chat loads a settings source, so a workbench
// folder's hooks and agents never run on a chat turn).
func TestClaudeArgs_OffIsUnchanged(t *testing.T) {
	head := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--include-partial-messages", "--verbose", "--no-session-persistence",
		"--setting-sources", "", "--permission-prompt-tool", "stdio", "--strict-mcp-config",
		"--model", "sonnet", "--mcp-config", "/tmp/m", "--tools", "ToolSearch,WebSearch",
		"--allowedTools", "mcp__watchtower", "--disallowedTools", "Bash"}
	o := claudeAITestOptions(ClaudeAIMode{})
	assert.Equal(t, append(append([]string{}, head...), "--system-prompt-file", "/tmp/p"),
		claudeArgs(o, "/tmp/p", "/tmp/m"))
	// Connectors alone (mode not on) changes nothing.
	assert.Equal(t, claudeArgs(o, "/tmp/p", "/tmp/m"),
		claudeArgs(claudeAITestOptions(ClaudeAIMode{Connectors: true}), "/tmp/p", "/tmp/m"))
}

// On, the child loads the account's connectors (no --strict-mcp-config) and
// asks the host about every call not pre-allowed (--permission-prompt-tool
// stdio); the TCC guard (--setting-sources "", no settings source at all
// since #2595 Task 8) and every other flag stay as they are.
func TestClaudeArgs_ClaudeAIModeDropsStrictAndAddsGate(t *testing.T) {
	for _, connectors := range []bool{true, false} {
		mode := ClaudeAIMode{On: true, Connectors: connectors}
		args := claudeArgs(claudeAITestOptions(mode), "/tmp/p", "/tmp/m")
		off := claudeArgs(claudeAITestOptions(ClaudeAIMode{}), "/tmp/p", "/tmp/m")
		assert.NotContains(t, args, "--strict-mcp-config", "connectors=%v", connectors)
		i := indexOf(args, "--permission-prompt-tool")
		require.GreaterOrEqual(t, i, 0)
		assert.Equal(t, "stdio", args[i+1])
		assert.Equal(t, i, lastIndexOf(args, "--permission-prompt-tool"), "passed once")
		j := indexOf(args, "--setting-sources")
		require.GreaterOrEqual(t, j, 0, "the TCC guard stays")
		assert.Equal(t, "", args[j+1])

		// Apart from the dropped flag, the argv is the off one (which asks
		// its gate too, #2595).
		assert.Equal(t, without(off, "--strict-mcp-config"), args)
	}
}

// without returns args minus every element in drop.
func without(args []string, drop ...string) []string {
	var out []string
	for _, a := range args {
		if !contains(drop, a) {
			out = append(out, a)
		}
	}
	return out
}

// The claude.ai mode values reach the child's environment after this
// process's own (so they win over an inherited value) and before the extra
// ClaudeOptions.Env; off adds none of them.
func TestClaudeEnv_ClaudeAIMode(t *testing.T) {
	keys := []string{"CLAUDE_CODE_ARTIFACT", "CLAUDE_CODE_ARTIFACT_AUTO_OPEN", "ENABLE_CLAUDEAI_MCP_SERVERS"}
	for _, k := range keys {
		t.Setenv(k, "inherited")
	}

	on := claudeEnv(ClaudeOptions{ClaudeAI: ClaudeAIMode{On: true, Connectors: true}})
	assert.Equal(t, "1", envValue(on, "CLAUDE_CODE_ARTIFACT"))
	assert.Equal(t, "0", envValue(on, "CLAUDE_CODE_ARTIFACT_AUTO_OPEN"), "the CLI never opens a browser itself")
	assert.Equal(t, "1", envValue(on, "ENABLE_CLAUDEAI_MCP_SERVERS"), "the owner's switch wins over the inherited value")
	assert.Equal(t, claude.RichPATH(), envValue(on, "PATH"), "the rich PATH is still there")

	noConn := claudeEnv(ClaudeOptions{ClaudeAI: ClaudeAIMode{On: true}})
	assert.Equal(t, "1", envValue(noConn, "CLAUDE_CODE_ARTIFACT"))
	assert.Equal(t, "0", envValue(noConn, "CLAUDE_CODE_ARTIFACT_AUTO_OPEN"))
	assert.Equal(t, "0", envValue(noConn, "ENABLE_CLAUDEAI_MCP_SERVERS"), "connectors off loads none")

	off := claudeEnv(ClaudeOptions{ClaudeAI: ClaudeAIMode{Connectors: true}})
	for _, k := range keys {
		assert.Equal(t, "inherited", envValue(off, k), "off adds no claude.ai value: %s", k)
	}

	extra := claudeEnv(ClaudeOptions{ClaudeAI: ClaudeAIMode{On: true}, Env: []string{"CLAUDE_CODE_ARTIFACT=test"}})
	assert.Equal(t, "test", envValue(extra, "CLAUDE_CODE_ARTIFACT"), "ClaudeOptions.Env comes last")
}

func TestClaudeAIAvailability(t *testing.T) {
	const apiKey = "claude.ai tools need a claude.ai login; this chat uses an API key."
	cases := []struct {
		name, provider, surface string
		env                     []string
		on                      bool
		reason                  string
	}{
		{"all clear", "claude", "main", []string{"HOME=/h", "PATH=/bin"}, true, ""},
		{"nil env", "claude", "main", nil, true, ""},
		{"empty markers", "claude", "main", []string{"ANTHROPIC_API_KEY=", "CLAUDE_CODE_USE_BEDROCK="}, true, ""},
		{"marker cleared later", "claude", "main", []string{"ANTHROPIC_API_KEY=k", "ANTHROPIC_API_KEY="}, true, ""},
		{"api key", "claude", "main", []string{"ANTHROPIC_API_KEY=k"}, false, apiKey},
		{"auth token", "claude", "main", []string{"ANTHROPIC_AUTH_TOKEN=t"}, false, apiKey},
		{"bedrock", "claude", "main", []string{"CLAUDE_CODE_USE_BEDROCK=1"}, false,
			"claude.ai tools need a claude.ai login; this chat uses Bedrock."},
		{"vertex", "claude", "main", []string{"CLAUDE_CODE_USE_VERTEX=1"}, false,
			"claude.ai tools need a claude.ai login; this chat uses Vertex."},
		{"foundry", "claude", "main", []string{"CLAUDE_CODE_USE_FOUNDRY=1"}, false,
			"claude.ai tools need a claude.ai login; this chat uses Foundry."},
		{"marker set later", "claude", "main", []string{"CLAUDE_CODE_USE_VERTEX=", "CLAUDE_CODE_USE_VERTEX=1"}, false,
			"claude.ai tools need a claude.ai login; this chat uses Vertex."},
		{"key and bedrock", "claude", "main", []string{"CLAUDE_CODE_USE_BEDROCK=1", "ANTHROPIC_API_KEY=k"}, false, apiKey},
		{"codex", "codex", "main", nil, false, "claude.ai tools need the Claude provider."},
		{"ollama", "ollama", "main", nil, false, "claude.ai tools need the Claude provider."},
		{"surface target", "claude", "target", nil, false, "claude.ai tools are available in the main chat only."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			on, reason := ClaudeAIAvailability(c.env, c.provider, c.surface)
			assert.Equal(t, c.on, on)
			assert.Equal(t, c.reason, reason)
		})
	}
}

// TestClaudeAIAvailability_PolicyOff pins the CHAT-02/03 amendment (#608):
// AllowClaudeAITools false turns the tools off first, with its own reason;
// without the key nothing changes.
func TestClaudeAIAvailability_PolicyOff(t *testing.T) {
	policytest.Set(t, map[string]any{"AllowClaudeAITools": false})
	on, reason := ClaudeAIAvailability([]string{"HOME=/h"}, "claude", "main")
	assert.False(t, on)
	assert.Equal(t, "claude.ai tools are turned off by your organization's policy.", reason)
	_, reason = ClaudeAIAvailability(nil, "codex", "target")
	assert.Equal(t, "claude.ai tools are turned off by your organization's policy.", reason, "checked first")

	policytest.Set(t, map[string]any{"AllowClaudeAITools": "no"})
	on, _ = ClaudeAIAvailability(nil, "claude", "main")
	assert.False(t, on, "a wrong type fails closed")

	policytest.Set(t, nil)
	on, reason = ClaudeAIAvailability([]string{"HOME=/h"}, "claude", "main")
	assert.True(t, on)
	assert.Empty(t, reason)
}

// TestClaudeEnv_KeepsTheStartFolder (#2595 final review, codex P1-1): every
// warm chat child keeps its shell in the start folder after each Bash call.
func TestClaudeEnv_KeepsTheStartFolder(t *testing.T) {
	assert.Contains(t, claudeEnv(ClaudeOptions{}), claude.KeepStartFolderEnv)
}

// TestClaudeEnv_DropsCDPATH (#2874 T2 review round 1): the gate places a
// leading "cd sub" in the chat's folder; an inherited CDPATH would send it
// elsewhere, so the child gets none at all (round 7: unset, not empty).
func TestClaudeEnv_DropsCDPATH(t *testing.T) {
	t.Setenv("CDPATH", "/elsewhere")
	for _, kv := range claudeEnv(ClaudeOptions{Env: []string{"CDPATH=/elsewhere"}}) {
		assert.False(t, strings.HasPrefix(kv, "CDPATH="), "child env has %q", kv)
	}
}

// #2874 review round 5: the chat child gets only absolute PATH entries (a
// relative one would run a file in the folder a leading cd moved to) and
// an empty GREP_OPTIONS (BSD grep prepends it to every grep).
func TestClaudeEnv_AbsolutePATHAndNoGrepOptions(t *testing.T) {
	claude.SetRichPATHForTest(t, ".:/usr/bin:node_modules/.bin::/bin")
	for _, v := range claude.GatedChildEnvDrop {
		t.Setenv(v, "x")
	}
	last := func(env []string, key string) string {
		got := ""
		for _, kv := range env {
			if strings.HasPrefix(kv, key+"=") {
				got = kv
			}
		}
		return got
	}
	t.Setenv("GIT_OPTIONAL_LOCKS", "1")
	env := claudeEnv(ClaudeOptions{Env: []string{"MAGIC=magic", "GIT_OPTIONAL_LOCKS=1"}})
	assert.Equal(t, "PATH=/usr/bin:/bin", last(env, "PATH"))
	// Round 9: git status under a Read rule must not refresh .git/index.
	var locks []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_OPTIONAL_LOCKS=") {
			locks = append(locks, kv)
		}
	}
	assert.Equal(t, []string{"GIT_OPTIONAL_LOCKS=0"}, locks)
	// Round 7: unset, not empty — an empty MAGIC makes file find no magic
	// at all, and POSIXLY_CORRECT set at all changes GNU option parsing.
	for _, v := range []string{"CDPATH", "GREP_OPTIONS", "MAGIC", "POSIXLY_CORRECT"} {
		assert.Empty(t, last(env, v), "child env has %s", v)
	}
}
