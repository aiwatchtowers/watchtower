package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
)

// modelStub is a CLI stub that writes its argv, one per line, to
// <dir>/<name>.argv and then answers as composeClaudeStub does, or fails
// (exit 1) when fail is set.
func modelStub(t *testing.T, dir, name string, fail bool) string {
	t.Helper()
	answer := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s"}`,
		`{"type":"assistant","message":{"model":"claude-x","content":[{"type":"text","text":"Found it."}]}}`,
		`{"type":"result","subtype":"success","result":"Found it.","session_id":"s","usage":{"input_tokens":40,"output_tokens":7}}`,
	}, "\n")
	body := "cat <<'__EOF__'\n" + answer + "\n__EOF__\n"
	if fail {
		body = "echo 'the provider broke' >&2\nexit 1\n"
	}
	script := "#!/bin/sh\n" +
		`if [ "$1" = --version ]; then echo '2.1.0 (Claude Code)'; exit; fi` + "\n" +
		`for a in "$@"; do printf '%s\n' "$a"; done > ` + shellQuote(filepath.Join(dir, name+".argv")) + "\n" +
		"cat > /dev/null\n" + body
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

// writeModelConfig points the goal env's config at claude and codex stubs,
// with ai's provider and fallback as given.
func (e *composeEnv) writeModelConfig(t *testing.T, claude, codex, ai string) {
	t.Helper()
	require.NoError(t, os.WriteFile(e.cfg, fmt.Appendf(nil, `active_workspace: test-ws
workspaces:
  test-ws:
    slack_token: "xoxp-test-token"
claude_path: %q
codex_path: %q
ai:
%s`, claude, codex, ai), 0o600))
}

func (e *composeEnv) setPick(t *testing.T, provider, model any) {
	t.Helper()
	_, err := e.d.Exec(`UPDATE chat_conversations SET provider = ?, model = ? WHERE id = ?`, provider, model, e.conv)
	require.NoError(t, err)
}

func (e *composeEnv) replyProvider(t *testing.T) string {
	t.Helper()
	var p string
	require.NoError(t, e.d.QueryRow(`SELECT COALESCE(provider, '') FROM chat_messages
		WHERE conversation_id = ? AND role = 'assistant' ORDER BY id DESC LIMIT 1`, e.conv).Scan(&p))
	return p
}

func pickStubArgv(t *testing.T, dir, name string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name+".argv"))
	if os.IsNotExist(err) {
		return "", false
	}
	require.NoError(t, err)
	return string(b), true
}

// TestQueryCompose_StoredPickPinsTheTurn: a Watchman goal chat's stored
// pick runs the turn on that provider and model under a config that names
// another (#3014 D-M2): the reply row records the picked provider, the
// picked CLI gets the picked model, the configured one never runs.
func TestQueryCompose_StoredPickPinsTheTurn(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	stubs := t.TempDir()
	e.writeModelConfig(t, modelStub(t, stubs, "claude", false), modelStub(t, stubs, "codex", false), "  provider: codex\n")
	e.setPick(t, "claude", "claude-picked")

	evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-m1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	_, failed := firstOf(evs, chat.EventError)
	require.False(t, failed, "%+v", evs)
	assert.Equal(t, "claude", e.replyProvider(t))
	argv, ran := pickStubArgv(t, stubs, "claude")
	require.True(t, ran, "the picked provider runs")
	assert.Contains(t, argv, "--model\nclaude-picked\n")
	_, ran = pickStubArgv(t, stubs, "codex")
	assert.False(t, ran, "the configured provider never runs")
}

// TestQueryCompose_UnknownStoredProviderRunsAuto: a stored provider the
// registry no longer offers (gone, or one that runs no child) is ignored
// for the turn, which runs Auto on the configured provider.
func TestQueryCompose_UnknownStoredProviderRunsAuto(t *testing.T) {
	for i, stored := range []string{"gone-ai", "ollama"} {
		t.Run(stored, func(t *testing.T) {
			e, _ := newGoalComposeEnv(t)
			stubs := t.TempDir()
			e.writeModelConfig(t, modelStub(t, stubs, "claude", false), modelStub(t, stubs, "codex", false), "  provider: claude\n")
			e.setPick(t, stored, "some-model")

			evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs(fmt.Sprintf("hub-u%d", i))...)
			_, failed := firstOf(evs, chat.EventError)
			require.False(t, failed, "%+v", evs)
			assert.Equal(t, "claude", e.replyProvider(t))
			argv, ran := pickStubArgv(t, stubs, "claude")
			require.True(t, ran)
			assert.NotContains(t, argv, "some-model")
		})
	}
}

// TestQueryCompose_PinnedPickHasNoFallback: a picked provider pins the
// turn, as --provider does: the tool router (and its quota fallback) is
// off, where an Auto turn of the same config is routed; a failing pinned
// provider fails the turn with the reserve never run.
func TestQueryCompose_PinnedPickHasNoFallback(t *testing.T) {
	routed := func(evs []chat.Event) bool {
		for _, ev := range evs {
			if ev.Type == chat.EventSessionReady && ev.RoutingMode != "" {
				return true
			}
		}
		return false
	}
	const fallback = "  provider: claude\n  fallback: {enabled: true, provider: codex}\n"

	t.Run("auto is routed, a pick is not", func(t *testing.T) {
		e, _ := newGoalComposeEnv(t)
		t.Setenv("CODEX_HOME", t.TempDir())
		stubs := t.TempDir()
		e.writeModelConfig(t, modelStub(t, stubs, "claude", false), modelStub(t, stubs, "codex", false), fallback)
		evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-p1")...)
		assert.True(t, routed(evs), "an Auto turn goes through the router: %v", eventTypes(evs))

		e.setPick(t, "claude", nil)
		evs = runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-p2")...)
		_, failed := firstOf(evs, chat.EventError)
		require.False(t, failed, "%+v", evs)
		assert.False(t, routed(evs), "a picked turn is pinned: %v", eventTypes(evs))
		assert.Equal(t, "claude", e.replyProvider(t))
	})

	t.Run("a failing pick fails the turn", func(t *testing.T) {
		e, _ := newGoalComposeEnv(t)
		t.Setenv("CODEX_HOME", t.TempDir())
		stubs := t.TempDir()
		e.writeModelConfig(t, modelStub(t, stubs, "claude", true), modelStub(t, stubs, "codex", false), fallback)
		e.setPick(t, "claude", nil)
		evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-p3")...)
		_, failed := firstOf(evs, chat.EventError)
		require.True(t, failed, "the turn fails: %v", eventTypes(evs))
		_, ran := pickStubArgv(t, stubs, "codex")
		assert.False(t, ran, "no fallback to the reserve")
		var status string
		require.NoError(t, e.d.QueryRow(`SELECT status FROM chat_messages
			WHERE conversation_id = ? AND role = 'assistant' ORDER BY id DESC LIMIT 1`, e.conv).Scan(&status))
		assert.Equal(t, "error", status)
	})
}
