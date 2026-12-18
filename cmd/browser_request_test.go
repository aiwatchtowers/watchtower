package cmd

import (
	"context"
	"encoding/json"
	"os"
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
// on surface starts with.
func claudeChatServer(t *testing.T, surface string) (args []string, timeout time.Duration) {
	t.Helper()
	opts := claudeSessionOptions(sessionWiring{cfg: &config.Config{}, dbPath: "/tmp/wt.db", conv: &db.ChatConversation{},
		mcpArgs: []string{"--chat", "--surface", surface}}, nil)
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

// A Claude chat on main or target is offered browser_request; a Codex chat,
// which has no shell for `watchtower browser`, and the other surfaces are
// not.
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
			}
		}
		database := openMCPTestDB(t)
		opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		require.NoError(t, err)
		names, _ := localToolNames(t, database, opts)
		assert.False(t, names[db.BrowserGrantCardTool], "a card is no tool of the chat")
		return names[tools.BrowserRequestTool]
	}
	for surface, want := range map[string]bool{"main": true, "target": true, tools.AutomationEditorSurface: false} {
		t.Run("claude "+surface, func(t *testing.T) {
			args, _ := claudeChatServer(t, surface)
			assert.Equal(t, want, listed(t, args))
		})
	}
	t.Run("claude without the chat built-ins", func(t *testing.T) {
		ai.SetChatBuiltinsForTest(t, false)
		args, _ := claudeChatServer(t, "main")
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
	_, timeout := claudeChatServer(t, "main")
	assert.Greater(t, timeout, chat.GateApprovalTimeout)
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
