package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/ai"
	"watchtower/internal/browserwire"
	"watchtower/internal/chat"
	"watchtower/internal/chatdir"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// claudeChatServer is the watchtower entry of the mcp-config a Claude chat
// of conv on surface starts with.
func claudeChatServer(t *testing.T, surface string, conv db.ChatConversation) (args []string, timeout time.Duration) {
	t.Helper()
	prev := aiSessionFlagSurface
	aiSessionFlagSurface = surface
	t.Cleanup(func() { aiSessionFlagSurface = prev })
	opts := claudeSessionOptions(sessionWiring{cfg: &config.Config{}, dbPath: "/tmp/wt.db", conv: &conv,
		mcpArgs: sessionMCPArgs(surface, &conv, "/tmp/turn", 0)}, nil)
	var got struct {
		Servers map[string]struct {
			Args    []string `json:"args"`
			Timeout int64    `json:"timeout"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(opts.MCPConfig), &got), opts.MCPConfig)
	s := got.Servers["watchtower"]
	return s.Args, time.Duration(s.Timeout) * time.Millisecond
}

// Owner's ask #2763: of the chats only the big one (surface main, no context
// type) is offered browser_request, and only when it is Claude's: a Codex
// chat has no shell for `watchtower browser`. The server refuses the flag's
// offer to any other chat on its own too.
func TestBrowserRequestListedForClaudeChatsOnly(t *testing.T) {
	listed := func(t *testing.T, args []string) bool {
		t.Helper()
		resetMCPFlags(t)
		resetMCPChatBindingFlags(t)
		for i, a := range args {
			switch a {
			case "--chat":
				mcpFlagChat = true
			case "--chat-browser":
				mcpFlagChatBrowser = true
			case "--surface":
				mcpFlagSurface = args[i+1]
			case "--context-type":
				mcpFlagContextType = args[i+1]
			case "--context-id":
				mcpFlagContextID = args[i+1]
			}
		}
		database := openMCPTestDB(t)
		opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		require.NoError(t, err)
		names, _ := localToolNames(t, database, opts)
		assert.False(t, names[db.BrowserGrantCardTool], "a card is no tool of the chat")
		return names[tools.BrowserRequestTool]
	}
	for _, tc := range []struct {
		surface, contextType string
		want                 bool
	}{
		{"main", "", true},
		{"main", "idea", false},
		{"main", "owner_ask_explain", false},
		{"main", "code_question", false},
		{"target", "target", false},
		{"target", "", false},
		{tools.AutomationEditorSurface, "automation", false},
		{tools.AutomationEditorSurface, "", false},
	} {
		conv := db.ChatConversation{ContextType: tc.contextType}
		if tc.contextType != "" {
			conv.ContextID = "7"
		}
		t.Run("claude "+tc.surface+" "+tc.contextType, func(t *testing.T) {
			args, _ := claudeChatServer(t, tc.surface, conv)
			assert.Equal(t, tc.want, slices.Contains(args, "--chat-browser"), args)
			assert.Equal(t, tc.want, listed(t, args))
		})
		t.Run("server told --chat-browser "+tc.surface+" "+tc.contextType, func(t *testing.T) {
			assert.Equal(t, tc.want, listed(t, append(sessionMCPArgs(tc.surface, &conv, "/tmp/turn", 0), "--chat-browser")))
		})
	}
	t.Run("claude without the chat built-ins", func(t *testing.T) {
		ai.SetChatBuiltinsForTest(t, false)
		args, _ := claudeChatServer(t, "main", db.ChatConversation{})
		assert.False(t, listed(t, args), "no shell, no browser")
	})
	t.Run("codex", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("CODEX_HOME", t.TempDir())
		cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "codex"}}
		database, err := db.Open(cfg.DBPath())
		require.NoError(t, err)
		t.Cleanup(func() { _ = database.Close() })
		mcpArgs := []string{"--chat", "--surface", "main"}
		c, err := codexSessionClient(sessionWiring{cfg: cfg, database: database, dbPath: cfg.DBPath(), model: "m", mcpArgs: mcpArgs})
		require.NoError(t, err)
		argv := strings.Join(c.ArgsForTest("sys", "msg"), " ")
		assert.Contains(t, argv, `"--surface","main"`)
		assert.NotContains(t, argv, "--chat-browser")
		assert.False(t, listed(t, mcpArgs))
	})
}

// Claude Code must not give the call up before the owner's card does.
func TestChatMCPConfig_OutlivesTheOwnersCard(t *testing.T) {
	assert.Equal(t, chat.GateApprovalTimeout, browserRequestDeps(true).ChatWait)
	_, timeout := claudeChatServer(t, "main", db.ChatConversation{})
	assert.Greater(t, timeout, chat.GateApprovalTimeout)
}

// The `allowed` answer names this binary, as the install's allow rule does; a
// path that cannot be read is named nowhere.
func TestBrowserRequestDeps_NameThisBinary(t *testing.T) {
	saved := workbenchExecutable
	t.Cleanup(func() { workbenchExecutable = saved })
	const bin = "/tmp/acme bin/watchtower"
	workbenchExecutable = func() (string, error) { return bin, nil }
	assert.Equal(t, bin, browserRequestDeps(true).Bin)
	assert.Equal(t, bin, browserRequestDeps(false).Bin)
	workbenchExecutable = func() (string, error) { return "/half/a/path", os.ErrNotExist }
	assert.Empty(t, browserRequestDeps(true).Bin)
}

// The browser's card words the helper that asked as the gate's cards do
// (reasonWithAsker over the gate's plain line), a nameless one included.
func TestBrowserRequestDeps_NameTheHelperAsTheGateDoes(t *testing.T) {
	withAsker := browserRequestDeps(true).WithAsker
	require.NotNil(t, withAsker)
	assert.Equal(t, "read the docs\nAsked by: Read the acme notes", withAsker("read the docs", "Read\n\tthe acme\u202e notes"))
	assert.Equal(t, "read the docs\nAsked by: a helper", withAsker("read the docs", " "))
}

func TestMCP_ChatBrowserRequiresChat(t *testing.T) {
	resetMCPFlags(t)
	mcpFlagChatBrowser = true
	_, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, openMCPTestDB(t), "", nil)
	assert.ErrorContains(t, err, "--chat-browser requires --chat")
}

// `watchtower browser login` in a chat files the chat's own sign-in card,
// and the Inbox hears of it like of any other card.
func TestBrowserVerbs_ChatLoginFilesACard(t *testing.T) {
	database, _, _, desk := browserVerbFixture(t)
	ctx := context.Background()
	res, err := database.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('c', 1, 1)`)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	key := "chat:" + strconv.FormatInt(conv, 10)
	t.Setenv(agentbrowser.SessionEnv, "")
	t.Setenv(agentbrowser.ChatEnv, strconv.FormatInt(conv, 10))
	file, err := chatdir.DatabaseFile(database)
	require.NoError(t, err)
	place, _, err := chatdir.Place(ctx, database, file, conv, 0)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(place, 0o700))
	t.Chdir(place)
	g, _, err := database.FileBrowserGrantCard(db.AgentAction{Surface: "main", ConversationID: conv, ArgsJSON: "{}"},
		db.BrowserGrant{InstanceKey: key, InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: db.BrowserStamp(time.Now())})
	require.NoError(t, err)
	won, err := database.SetBrowserGrantDecision(ctx, g.ID, []string{"example.com"}, "none", time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.True(t, won)
	desk.Answer(browserwire.CmdLoginState, map[string]string{"state": "none"})
	desk.On(browserwire.CmdLoginOpen, func(raw json.RawMessage) (any, *browserwire.Error) { return raw, nil })

	out, err := runBrowserCmd(t, "login", "example.com")
	require.NoError(t, err, out)
	var tool, args, status string
	require.NoError(t, database.QueryRow(`SELECT tool, args_json, status FROM agent_actions WHERE conversation_id = ? AND id > ?`, conv, g.ActionID).
		Scan(&tool, &args, &status))
	assert.Equal(t, db.BrowserSigninCardTool, tool)
	assert.Contains(t, args, key)
	assert.Equal(t, "pending", status)
}

// Owner's ask #2763: a chat with a context type has no browser. Its verbs are
// refused before the Desktop hears of them and leave no row, though a grant
// for that chat is on file, and the words say where the browser works.
func TestBrowserVerbs_ChatWithAContextIsRefused(t *testing.T) {
	for _, contextType := range []string{"target", "idea", "code_question"} {
		t.Run(contextType, func(t *testing.T) {
			database, _, _, desk := browserVerbFixture(t)
			ctx := context.Background()
			res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('c', ?, '7', 1, 1)`, contextType)
			require.NoError(t, err)
			conv, err := res.LastInsertId()
			require.NoError(t, err)
			t.Setenv(agentbrowser.SessionEnv, "")
			t.Setenv(agentbrowser.ChatEnv, strconv.FormatInt(conv, 10))
			file, err := chatdir.DatabaseFile(database)
			require.NoError(t, err)
			wb, err := database.ChatWorkbenchFor(conv)
			require.NoError(t, err)
			place, _, err := chatdir.Place(ctx, database, file, conv, wb)
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(place, 0o700))
			t.Chdir(place)
			g, _, err := database.FileBrowserGrantCard(db.AgentAction{Surface: "main", ConversationID: conv, ArgsJSON: "{}"},
				db.BrowserGrant{InstanceKey: "chat:" + strconv.FormatInt(conv, 10), InstanceID: "inst-a", Domains: []string{"example.com"}, CreatedAt: db.BrowserStamp(time.Now())})
			require.NoError(t, err)
			won, err := database.SetBrowserGrantDecision(ctx, g.ID, []string{"example.com"}, "none", time.Now().Add(-time.Hour))
			require.NoError(t, err)
			require.True(t, won)
			desk.Answer(browserwire.CmdOpen, map[string]any{"url": "https://example.com/", "title": "Example Domain"})
			desk.Answer(browserwire.CmdLoginState, map[string]string{"state": "none"})
			desk.On(browserwire.CmdLoginOpen, func(raw json.RawMessage) (any, *browserwire.Error) { return raw, nil })
			rows := func() (n int) {
				require.NoError(t, database.QueryRow(`SELECT (SELECT COUNT(*) FROM browser_grants) + (SELECT COUNT(*) FROM agent_actions)
					+ (SELECT COUNT(*) FROM browser_audit)`).Scan(&n))
				return n
			}
			before := rows()
			for _, verb := range [][]string{{"open", "https://example.com/"}, {"login", "example.com"}, {"read"}} {
				out, err := runBrowserCmd(t, verb...)
				require.ErrorContains(t, err, "only in the main AI Chat and in workbench sessions", "%v %s", verb, out)
				assert.NotContains(t, err.Error(), tools.BrowserRequestTool, verb)
				assert.Equal(t, 1, exitCodeOf(err), "nothing for the agent to fix: %v", verb)
			}
			assert.Zero(t, desk.Dials())
			assert.Equal(t, before, rows())
		})
	}
}

// browserEnvClaude is fakeSessionClaude that first records who its shell
// would name to `watchtower browser`, and from where.
const browserEnvClaude = `#!/bin/sh
d=$(dirname "$0")
printenv WATCHTOWER_CHAT_CONVERSATION_ID > "$d/chat"
printenv WATCHTOWER_TERMINAL_SESSION_ID > "$d/session"
pwd -P > "$d/cwd"
` + fakeSessionClaude

// What a real chat session gives its Claude (claudeEnv, the chat's folder) is
// enough for the main AI Chat to get its browser key, and a chat with a
// context type gets the refusal with the same variable set (ask #2763).
func TestAISession_ChildsBrowserIdentity(t *testing.T) {
	for _, contextType := range []string{"", "idea"} {
		t.Run("context "+contextType, func(t *testing.T) {
			claudeAILoginEnv(t)
			t.Setenv(agentbrowser.SessionEnv, "9") // inherited: never the chat's
			t.Setenv(agentbrowser.ChatEnv, "999")
			dir := t.TempDir()
			t.Cleanup(func() { reapProcessesOf(t, dir) })
			bin := filepath.Join(dir, "claude")
			require.NoError(t, os.WriteFile(bin, []byte(browserEnvClaude), 0o755))
			r := startAISessionOn(t, bin, "main", contextType)
			r.next(chat.EventSessionReady)
			r.send(chat.Command{Type: chat.CommandTurn, TurnID: "t1", Text: "hi"})
			r.next(chat.EventTurnDone)

			recorded := func(name string) string {
				data, err := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, err)
				return strings.TrimSpace(string(data))
			}
			env := map[string]string{agentbrowser.ChatEnv: recorded("chat"), agentbrowser.SessionEnv: recorded("session")}
			conv := strconv.FormatInt(r.convID, 10)
			assert.Equal(t, map[string]string{agentbrowser.ChatEnv: conv, agentbrowser.SessionEnv: ""}, env)
			database, err := db.Open(r.dbPath)
			require.NoError(t, err)
			t.Cleanup(func() { _ = database.Close() })
			key, _, err := agentbrowser.ResolveKey(context.Background(), database, func(k string) string { return env[k] }, recorded("cwd"))
			if contextType == "" {
				require.NoError(t, err)
				assert.Equal(t, "chat:"+conv, key)
			} else {
				require.ErrorContains(t, err, agentbrowser.MsgBigChatOnly)
				assert.Empty(t, key)
			}
			r.close()
		})
	}
}

// BROWSER-04: the owner's `watchtower actions approve` marks the answer to a
// browser card as the owner's.
func TestActions_ApproveMarksABrowserAnswerAsTheOwners(t *testing.T) {
	database := writeActionsConfig(t)
	for tool, answer := range map[string]string{
		db.BrowserGrantCardTool:  `{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":""}]}`,
		db.BrowserSigninCardTool: `{"answers":[{"id":"signin","labels":["Done"],"other":""}]}`,
	} {
		t.Run(tool, func(t *testing.T) {
			id, err := database.InsertAgentAction(db.AgentAction{Tool: tool, Surface: "main",
				ArgsJSON: `{"hosts":["example.com"],"reason":"r","instance_key":"chat:1"}`})
			require.NoError(t, err)
			out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--patch", `{"answer":`+answer+`}`, "--json")
			require.NoError(t, err, out)
			row, err := database.GetAgentAction(id)
			require.NoError(t, err)
			assert.Contains(t, row.ArgsJSON, `"answered_by":"owner"`)
		})
	}
}
