package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/watchmangoal"
)

// stub modes: a stub answers, fails generically (exit 1), or hits claude's
// subscription usage limit (a quota failure the router falls back on).
const (
	stubOK = iota
	stubFail
	stubQuota
)

// modelStub is a CLI stub that writes its argv, one per line, to
// <dir>/<name>.argv and then answers as composeClaudeStub does, or fails as
// mode says.
func modelStub(t *testing.T, dir, name string, mode int) string {
	t.Helper()
	answer := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s"}`,
		`{"type":"assistant","message":{"model":"$m","content":[{"type":"text","text":"Found it."}]}}`,
		`{"type":"result","subtype":"success","result":"Found it.","session_id":"s","usage":{"input_tokens":40,"output_tokens":7}}`,
	}, "\n")
	// The answer names the model the stub was given (--model), else claude-x.
	body := "cat <<__EOF__\n" + answer + "\n__EOF__\n"
	switch mode {
	case stubFail:
		body = "echo 'the provider broke' >&2\nexit 1\n"
	case stubQuota:
		body = "cat <<'__EOF__'\n" +
			`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Claude AI usage limit reached|4102444800"}` +
			"\n__EOF__\n"
	}
	script := "#!/bin/sh\n" +
		`if [ "$1" = --version ]; then echo '2.1.0 (Claude Code)'; exit; fi` + "\n" +
		`for a in "$@"; do printf '%s\n' "$a"; done > ` + shellQuote(filepath.Join(dir, name+".argv")) + "\n" +
		`m=claude-x; prev=; for a in "$@"; do [ "$prev" = --model ] && m=$a; prev=$a; done` + "\n" +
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
	p, _ := e.replyRan(t)
	return p
}

// replyRan is the newest reply row's provider and model.
func (e *composeEnv) replyRan(t *testing.T) (provider, model string) {
	t.Helper()
	require.NoError(t, e.d.QueryRow(`SELECT COALESCE(provider, ''), COALESCE(model, '') FROM chat_messages
		WHERE conversation_id = ? AND role = 'assistant' ORDER BY id DESC LIMIT 1`, e.conv).Scan(&provider, &model))
	return provider, model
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
	e.writeModelConfig(t, modelStub(t, stubs, "claude", stubOK), modelStub(t, stubs, "codex", stubOK), "  provider: codex\n")
	e.setPick(t, "claude", "claude-picked")

	evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-m1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	_, failed := firstOf(evs, chat.EventError)
	require.False(t, failed, "%+v", evs)
	provider, model := e.replyRan(t)
	assert.Equal(t, [2]string{"claude", "claude-picked"}, [2]string{provider, model}, "the reply row records what ran")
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
			e.writeModelConfig(t, modelStub(t, stubs, "claude", stubOK), modelStub(t, stubs, "codex", stubOK), "  provider: claude\n")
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
		e.writeModelConfig(t, modelStub(t, stubs, "claude", stubOK), modelStub(t, stubs, "codex", stubOK), fallback)
		evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-p1")...)
		assert.True(t, routed(evs), "an Auto turn goes through the router: %v", eventTypes(evs))

		e.setPick(t, "claude", nil)
		evs = runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-p2")...)
		_, failed := firstOf(evs, chat.EventError)
		require.False(t, failed, "%+v", evs)
		assert.False(t, routed(evs), "a picked turn is pinned: %v", eventTypes(evs))
		assert.Equal(t, "claude", e.replyProvider(t))
	})

	// A claude quota failure is what the router falls back on: once known
	// (the first turn hits it), the next Auto turn runs the reserve, where a
	// picked turn runs claude again and fails, the reserve never run.
	quotaEnv := func(t *testing.T) (*composeEnv, string) {
		e, _ := newGoalComposeEnv(t)
		t.Setenv("CODEX_HOME", t.TempDir())
		stubs := t.TempDir()
		e.writeModelConfig(t, modelStub(t, stubs, "claude", stubQuota), modelStub(t, stubs, "codex", stubOK), fallback)
		evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-q1")...)
		ev, failed := firstOf(evs, chat.EventError)
		require.True(t, failed, "%v", eventTypes(evs))
		require.Equal(t, "quota_exhausted", ev.Reason)
		_, ran := pickStubArgv(t, stubs, "codex")
		require.False(t, ran, "a quota hit mid-turn ends that turn")
		require.NoError(t, os.Remove(filepath.Join(stubs, "claude.argv")))
		return e, stubs
	}

	t.Run("auto falls back on a known quota", func(t *testing.T) {
		e, stubs := quotaEnv(t)
		runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-q2")...)
		_, ran := pickStubArgv(t, stubs, "codex")
		assert.True(t, ran, "the Auto turn runs the reserve")
	})

	t.Run("a pick at its quota fails the turn", func(t *testing.T) {
		e, stubs := quotaEnv(t)
		e.setPick(t, "claude", nil)
		evs := runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs("hub-q2")...)
		_, failed := firstOf(evs, chat.EventError)
		require.True(t, failed, "the turn fails: %v", eventTypes(evs))
		_, ran := pickStubArgv(t, stubs, "claude")
		require.True(t, ran, "the picked provider ran")
		_, ran = pickStubArgv(t, stubs, "codex")
		assert.False(t, ran, "no fallback to the reserve")
		var status string
		require.NoError(t, e.d.QueryRow(`SELECT status FROM chat_messages
			WHERE conversation_id = ? AND role = 'assistant' ORDER BY id DESC LIMIT 1`, e.conv).Scan(&status))
		assert.Equal(t, "error", status)
		assert.Equal(t, "claude", e.replyProvider(t))
	})
}

// TestQueryCompose_FailedPickReadFailsTheTurn: a pick that cannot be read
// fails the turn at its start, before anything is written; it never runs
// Auto (a pinned chat would fall back unseen). The turn lock is let go.
// The error is beginCompose's, which `ai query` emits as the turn's error
// line like every other refused start (emitComposeError).
func TestQueryCompose_FailedPickReadFailsTheTurn(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	e.setPick(t, "claude", nil)
	composeGlobals(t, e.conv, "hub-f1", ptr("hi"))
	aiFlagCompose = "watchman_goal"
	readModelPick = func(context.Context, *db.DB, int64) (chatstore.ModelPick, error) {
		return chatstore.ModelPick{}, errors.New("database is locked")
	}
	t.Cleanup(func() { readModelPick = chatstore.ReadModelPick })
	countRows := func() (n int) {
		require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, e.conv).Scan(&n))
		return n
	}
	before := countRows()

	savedSurface := aiFlagSurface
	t.Cleanup(func() { aiFlagSurface = savedSurface })
	aiFlagTools, aiFlagSurface, aiFlagContextID = "chat", watchmangoal.ChatSurface, target
	cfg := &config.Config{AI: config.AIConfig{Provider: "ollama"}}
	turn, err := beginCompose(context.Background(), cfg, e.dbPath, "hi")
	require.Nil(t, turn)
	require.ErrorContains(t, err, "reading the chat's model pick failed")
	assert.Equal(t, "ollama", cfg.AI.Provider, "the turn does not go on as Auto")
	assert.Equal(t, "chat", aiFlagTools, "the tools are left as mounted")
	assert.Equal(t, before, countRows(), "nothing is written")
	lockPath, err := chatstore.TurnLockPathFor(e.dbPath, e.conv)
	require.NoError(t, err)
	held, err := fsutil.ProbeLockFile(lockPath)
	require.NoError(t, err)
	assert.False(t, held, "the lock is let go")
}

// TestQueryCompose_PickDecidesThePromptsTools: the pick is read before the
// prompt is built, so a turn whose provider has no tool child (Ollama under
// Auto) gets the draft-only rules, and a pick that runs a child gets the
// tool rules, both from the same mounted `--tools chat` (#3014 D-M4).
func TestQueryCompose_PickDecidesThePromptsTools(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pick      string
		wantTools bool
	}{
		{"auto under ollama is draft-only", "", false},
		{"a claude pick under ollama has tools", "claude", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, target := newGoalComposeEnv(t)
			if tc.pick != "" {
				e.setPick(t, tc.pick, nil)
			}
			composeGlobals(t, e.conv, "hub-d1", ptr("hi"))
			savedSurface, savedProvider, savedModel := aiFlagSurface, flagProvider, aiFlagModel
			savedWB, savedClock := aiFlagChatWorkbench, orchestratorTurnClock
			t.Cleanup(func() {
				aiFlagSurface, flagProvider, aiFlagModel = savedSurface, savedProvider, savedModel
				aiFlagChatWorkbench, orchestratorTurnClock = savedWB, savedClock
			})
			aiFlagCompose = db.WatchmanGoalContextType
			aiFlagTools, aiFlagSurface, aiFlagContextID = "chat", watchmangoal.ChatSurface, target
			flagProvider, aiFlagModel = "", ""
			cfg := &config.Config{AI: config.AIConfig{Provider: "ollama"}}
			turn, err := beginCompose(context.Background(), cfg, e.dbPath, "hi")
			require.NoError(t, err)
			t.Cleanup(turn.unlock)
			const toolRules, draftRules = "All of this chat's tools act at once", "You cannot propose a change in this turn"
			if tc.wantTools {
				assert.Contains(t, turn.system, toolRules)
				assert.NotContains(t, turn.system, draftRules)
				assert.Equal(t, "chat", aiFlagTools)
			} else {
				assert.Contains(t, turn.system, draftRules)
				assert.NotContains(t, turn.system, toolRules)
				assert.Empty(t, aiFlagTools)
			}
		})
	}
}

// TestApplyModelPick_ProviderAndToolsFromOneRead: the hub mounts a Watchman
// chat's tools whatever the pick (its argv is built before the child
// starts), and the child decides the provider and the tools from its one
// read: a pick changed after the hub built the argv still gives a provider
// and tools that agree (#3014 D-M4).
func TestApplyModelPick_ProviderAndToolsFromOneRead(t *testing.T) {
	database := openMCPTestDB(t)
	_, err := database.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (12, 'c', 'watchman_goal', '7', 1, 1)`)
	require.NoError(t, err)
	turn := handlers.TuneTurn{ConversationID: 12, ContextType: "watchman_goal", ContextID: "7", TurnID: "hub-K1"}
	oldProvider := flagProvider
	t.Cleanup(func() { flagProvider = oldProvider })

	for _, c := range []struct {
		name, configured string
		pick             any
		provider         string
		tools            string
	}{
		{"auto under ollama is draft-only", "ollama", nil, "ollama", ""},
		{"a codex pick under ollama runs codex with tools", "ollama", "codex", "codex", "chat"},
		{"auto under claude keeps its tools", "claude", nil, "claude", "chat"},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetAIQueryFlags(t)
			flagProvider = ""
			// The hub builds the argv first, from no read of the pick ...
			argv := hub.TuneArgv("zenith", "/hub/config.yaml", "/hub/watchtower.db", turn, true)
			// ... the pick changes before the child starts ...
			_, err := database.Exec(`UPDATE chat_conversations SET provider = ? WHERE id = 12`, c.pick)
			require.NoError(t, err)
			require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
			cfg := &config.Config{AI: config.AIConfig{Provider: c.configured}}
			// ... and the child's one read decides both.
			require.NoError(t, applyModelPick(context.Background(), cfg, database))
			assert.Equal(t, c.provider, cfg.AI.Provider)
			assert.Equal(t, c.tools, aiFlagTools)
		})
	}
}
