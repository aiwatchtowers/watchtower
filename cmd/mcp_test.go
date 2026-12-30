package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
	"watchtower/internal/inboxtune"
	internalmcp "watchtower/internal/mcp"
	"watchtower/internal/tools"
)

func TestMCPTurnBinding(t *testing.T) {
	turn, fn, err := mcpTurnBinding(true, "t1", "")
	require.NoError(t, err)
	assert.Equal(t, "t1", turn)
	assert.Nil(t, fn)

	path := filepath.Join(t.TempDir(), "turn.txt")
	require.NoError(t, os.WriteFile(path, []byte("t-from-file\n"), 0o600))
	turn, fn, err = mcpTurnBinding(true, "", path)
	require.NoError(t, err)
	assert.Equal(t, "", turn)
	require.NotNil(t, fn)
	assert.Equal(t, "t-from-file", fn())

	_, _, err = mcpTurnBinding(true, "t1", path)
	assert.ErrorContains(t, err, "mutually exclusive")

	_, _, err = mcpTurnBinding(false, "", path)
	assert.ErrorContains(t, err, "requires --chat")
}

// resetMCPFlags restores the mcp command's package-level flags after a test.
func resetMCPFlags(t *testing.T) {
	t.Helper()
	chat, project, chatProject, agent := mcpFlagChat, mcpFlagWorkbench, mcpFlagChatProject, mcpFlagAgent
	surface, run, runTools, ready := mcpFlagSurface, mcpFlagAutomationRun, mcpFlagAutomationTools, mcpFlagAutomationReadyFile
	handshake := mcpFlagReadyFile
	chatWorkbench, chatBrowser, targets := mcpFlagChatWorkbench, mcpFlagChatBrowser, mcpFlagTargets
	connectBrowser := mcpFlagConnectBrowser
	conv, turn, turnFile, ctxType, ctxID := mcpFlagConversation, mcpFlagTurn, mcpFlagTurnFile, mcpFlagContextType, mcpFlagContextID
	t.Cleanup(func() {
		mcpFlagChat, mcpFlagWorkbench, mcpFlagChatProject, mcpFlagAgent = chat, project, chatProject, agent
		mcpFlagSurface, mcpFlagAutomationRun, mcpFlagAutomationTools, mcpFlagAutomationReadyFile = surface, run, runTools, ready
		mcpFlagReadyFile = handshake
		mcpFlagChatWorkbench, mcpFlagChatBrowser, mcpFlagTargets = chatWorkbench, chatBrowser, targets
		mcpFlagConnectBrowser = connectBrowser
		mcpFlagConversation, mcpFlagTurn, mcpFlagTurnFile, mcpFlagContextType, mcpFlagContextID = conv, turn, turnFile, ctxType, ctxID
	})
	mcpFlagChat, mcpFlagWorkbench, mcpFlagChatProject, mcpFlagAgent, mcpFlagChatWorkbench = false, 0, 0, "", 0
	mcpFlagSurface, mcpFlagAutomationRun, mcpFlagAutomationTools, mcpFlagAutomationReadyFile = "main", 0, nil, ""
	mcpFlagReadyFile = ""
	mcpFlagChatBrowser, mcpFlagTargets = false, false
	mcpFlagConnectBrowser = false
	mcpFlagConversation, mcpFlagTurn, mcpFlagTurnFile, mcpFlagContextType, mcpFlagContextID = 0, "", "", "", ""
}

func openMCPTestDB(t *testing.T) *db.DB {
	t.Helper()
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1) // one connection, so query_only covers every query
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func localToolNames(t *testing.T, database *db.DB, opts []internalmcp.ServerOption) (map[string]bool, *internalmcp.LocalSession) {
	t.Helper()
	ls, err := internalmcp.NewServer(database, opts...).ConnectLocal(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ls.Close() })
	infos, err := ls.Tools(context.Background())
	require.NoError(t, err)
	names := map[string]bool{}
	for _, info := range infos {
		names[info.Name] = true
	}
	return names, ls
}

// DEV-06 / DEV-01: plain `watchtower mcp` (no --chat, no --workbench) is still
// the read-only developer surface — query_only on, no write tool, no project
// tool, no get_action.
func TestDev06_PlainMCPStaysReadOnly(t *testing.T) {
	resetMCPFlags(t)
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}

	opts, err := mcpModeOptions(cfg, database, "", nil)
	require.NoError(t, err)
	assert.Empty(t, opts, "dev mode passes no registry")
	_, err = database.Exec(`INSERT INTO projects (name, folder_path) VALUES ('x', '/tmp/x')`)
	require.Error(t, err, "the dev connection must refuse writes (query_only)")

	names, _ := localToolNames(t, database, opts)
	for _, tool := range buildToolRegistry(cfg, openMCPTestDB(t)).All() {
		if tool.Access == tools.AccessWrite || slices.Contains(tool.Surfaces, "project") {
			assert.False(t, names[tool.Name], "dev mode must not mount %s", tool.Name)
		}
	}
	assert.False(t, names["get_action"])
	assert.True(t, names["list_targets"], "the read tools stay")
}

func TestMCPProjectMode_BindsTheProjectAndAppliesDirectly(t *testing.T) {
	resetMCPFlags(t)
	database := openMCPTestDB(t)
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	pid, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	mcpFlagWorkbench = pid

	opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "", nil)
	require.NoError(t, err)
	require.Len(t, opts, 1)

	names, ls := localToolNames(t, database, opts)
	for _, n := range []string{"workbench_info", "workbench_board", "create_targets", "get_action", "list_targets"} {
		assert.True(t, names[n], "project mode mounts %s", n)
	}
	for _, n := range []string{"create_target", "create_jira_issue", "connect_jira_board", "create_idea", "attach_document"} {
		assert.False(t, names[n], "project mode must not mount %s", n)
	}

	text, isErr, err := ls.Call(context.Background(), "create_targets", map[string]any{
		"items": []any{map[string]any{"text": "Feature X"}}, "reason": "first board",
	})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, `"status": "applied"`)
	board, err := database.GetWorkbenchBoard(pid)
	require.NoError(t, err)
	require.Len(t, board, 1)
	assert.Equal(t, "Feature X", board[0].Target.Text)
}

// Board #209: `mcp --chat --chat-project N` binds the chat project, so
// search_knowledge resolves that project's pins; --chat-project without
// --chat is refused.
func TestMCPChatMode_BindsTheChatProject(t *testing.T) {
	resetMCPFlags(t)
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	res, err := database.Exec(`INSERT INTO chat_projects (name, created_at, updated_at) VALUES ('p', 1, 1)`)
	require.NoError(t, err)
	pid, err := res.LastInsertId()
	require.NoError(t, err)

	mcpFlagChatProject = pid
	_, err = mcpModeOptions(cfg, database, "", nil)
	assert.ErrorContains(t, err, "--chat-project requires --chat")

	mcpFlagChat = true
	mcpFlagChatProject = -1
	_, err = mcpModeOptions(cfg, database, "t1", nil)
	assert.ErrorContains(t, err, "must be a chat project id")

	mcpFlagChatProject = pid
	opts, err := mcpModeOptions(cfg, database, "t1", nil)
	require.NoError(t, err)
	_, ls := localToolNames(t, database, opts)
	text, isErr, err := ls.Call(context.Background(), "search_knowledge", map[string]any{
		"queries": []any{"x"}, "workbench_scope": "only",
	})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "this chat project has no usable", "the session is bound to the chat project")
}

func TestSessionMCPArgs_PassesTheChatProject(t *testing.T) {
	conv := &db.ChatConversation{ID: 5}
	assert.NotContains(t, sessionMCPArgs("main", conv, "/tmp/turn", 0), "--chat-project")
	args := sessionMCPArgs("main", conv, "/tmp/turn", 9)
	i := slices.Index(args, "--chat-project")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, "9", args[i+1])
}

// A --project-id naming no chat project binds nothing: no --chat-project, no
// ChatProjectID on the in-process binding.
func TestLoadSessionProject_BindsOnlyAnExistingProject(t *testing.T) {
	database := openMCPTestDB(t)
	res, err := database.Exec(`INSERT INTO chat_projects (name, created_at, updated_at) VALUES ('p', 1, 1)`)
	require.NoError(t, err)
	pid, err := res.LastInsertId()
	require.NoError(t, err)

	project, id, err := loadSessionProject(database, pid)
	require.NoError(t, err)
	require.NotNil(t, project)
	assert.Equal(t, pid, id)
	w := sessionWiring{conv: &db.ChatConversation{ID: 5}, chatProjectID: id}
	assert.Equal(t, pid, sessionToolBinding(w).ChatProjectID, "ollama binds the project like the MCP server")

	for _, missing := range []int64{0, 404} {
		project, id, err = loadSessionProject(database, missing)
		require.NoError(t, err)
		assert.Nil(t, project)
		assert.Zero(t, id, "project %d", missing)
	}
}

func TestMCPProjectMode_RefusesMissingProjectAndChat(t *testing.T) {
	resetMCPFlags(t)
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}

	mcpFlagWorkbench = 404
	_, err := mcpModeOptions(cfg, database, "", nil)
	assert.ErrorIs(t, err, db.ErrWorkbenchNotFound)

	mcpFlagChat = true
	_, err = mcpModeOptions(cfg, database, "", nil)
	assert.ErrorContains(t, err, "mutually exclusive")
}

// Spec 2026-10-12 §6.5: `mcp --workbench N --agent codex` labels an agent
// comment codex-cli when no terminal session names the agent; --agent is
// refused outside workbench mode and for anything but an agent kind.
func TestMCPWorkbenchMode_AgentFlagLabelsComments(t *testing.T) {
	resetMCPFlags(t)
	t.Setenv("WATCHTOWER_TERMINAL_SESSION_ID", "")
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	pid, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)

	mcpFlagAgent = "codex"
	_, err = mcpModeOptions(cfg, database, "", nil)
	assert.ErrorContains(t, err, "--agent requires --workbench")

	mcpFlagWorkbench = pid
	for _, bad := range []string{"shell", "Codex", "gemini"} {
		mcpFlagAgent = bad
		_, err = mcpModeOptions(cfg, database, "", nil)
		assert.ErrorContains(t, err, "--agent must be "+agentkind.LaunchChoices("or"), bad)
	}

	mcpFlagAgent = "codex"
	opts, err := mcpModeOptions(cfg, database, "", nil)
	require.NoError(t, err)
	_, ls := localToolNames(t, database, opts)
	text, isErr, err := ls.Call(context.Background(), "create_targets", map[string]any{
		"items": []any{map[string]any{"text": "Feature X"}}, "reason": "first board",
	})
	require.NoError(t, err)
	require.False(t, isErr, text)
	board, err := database.GetWorkbenchBoard(pid)
	require.NoError(t, err)
	require.Len(t, board, 1)
	text, isErr, err = ls.Call(context.Background(), "add_comment", map[string]any{
		"target_id": board[0].Target.ID, "body": "Which DB?", "reason": "blocked",
	})
	require.NoError(t, err)
	require.False(t, isErr, text)
	var label string
	require.NoError(t, database.QueryRow(`SELECT agent_label FROM project_comments WHERE project_id = ?`, pid).Scan(&label))
	assert.Equal(t, "codex-cli", label)
}

// Only the automations executor binds a run: a chat-mode server started with
// --context-type automation_run is refused, so a chat can never record rows
// that read as a run's proposals (AGENT-01).
func TestMCPChatMode_RefusesAutomationRunContext(t *testing.T) {
	resetMCPFlags(t)
	ctxType, ctxID, surface := mcpFlagContextType, mcpFlagContextID, mcpFlagSurface
	t.Cleanup(func() { mcpFlagContextType, mcpFlagContextID, mcpFlagSurface = ctxType, ctxID, surface })
	database := openMCPTestDB(t)
	mcpFlagChat, mcpFlagSurface = true, "main"
	mcpFlagContextType = tools.AutomationContextType
	mcpFlagContextID = "7"
	_, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.ErrorContains(t, err, "reserved for automation runs")

	mcpFlagContextType = "target"
	_, err = mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.NoError(t, err, "an ordinary chat context still starts")
}

// Only `mcp --targets` binds the mcp_targets context: a chat-mode server
// started with it is refused, so a chat's write proposals never join one
// agent's Approve all group (AGENT-08).
func TestAgent08_MCPChatModeRefusesTargetsContext(t *testing.T) {
	resetMCPFlags(t)
	ctxType, ctxID, surface := mcpFlagContextType, mcpFlagContextID, mcpFlagSurface
	t.Cleanup(func() { mcpFlagContextType, mcpFlagContextID, mcpFlagSurface = ctxType, ctxID, surface })
	database := openMCPTestDB(t)
	mcpFlagChat, mcpFlagSurface = true, "main"
	mcpFlagContextType = tools.TargetsContextType
	mcpFlagContextID = "11111111-2222-3333-4444-555555555555"
	_, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.ErrorContains(t, err, "reserved for `watchtower mcp --targets`")
}

// resetMCPChatBindingFlags restores the chat binding flags a test parses.
func resetMCPChatBindingFlags(t *testing.T) {
	t.Helper()
	surface, conv, turn, ctxType, ctxID := mcpFlagSurface, mcpFlagConversation, mcpFlagTurn, mcpFlagContextType, mcpFlagContextID
	t.Cleanup(func() {
		mcpFlagSurface, mcpFlagConversation, mcpFlagTurn, mcpFlagContextType, mcpFlagContextID = surface, conv, turn, ctxType, ctxID
	})
}

// The "change it in words" chat (spec 2026-10-14 §14.5) starts the chat
// server on automation_editor, bound to one automation, and mounts the
// authoring pair there, beside main's whole set (spec 2026-12-03 §1).
func TestMCP_SurfaceFlagAcceptsAutomationEditor(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	mcpFlagChat, mcpFlagSurface = true, tools.AutomationEditorSurface
	mcpFlagContextType, mcpFlagContextID = "automation", "7"
	opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.NoError(t, err)
	names, _ := localToolNames(t, database, opts)
	assert.True(t, names["draft_automation"])
	assert.True(t, names["save_automation"])
	assert.True(t, names["create_target"], "main's write tools are on automation_editor too")
}

// Any surface value other than main, target, automation (the P6 agent()
// server, routed to mcpAutomationOptions), automation_editor and
// inbox_tuning is refused before a server starts; the retired Analytics
// tuning chat (#1135) is one of the refused.
func TestMCP_SurfaceFlagRejectsUnknown(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	mcpFlagChat = true
	for _, surface := range []string{"x", "automation_edit", "nope", "tuning", "tuning_chat"} {
		mcpFlagSurface = surface
		_, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		require.ErrorContains(t, err, "--surface must be one of main, target, automation_editor, inbox_tuning, watchman (or automation for an automation run's agent)", surface)
	}
}

// No chat surface applies directly: DirectApply belongs to the workbench
// server (DEV-06), so a chat's write tools always wait for the owner's card.
func TestMCPChatOptions_NoChatSurfaceBindsDirectApply(t *testing.T) {
	for _, surface := range tools.ChatSurfaces() {
		resetMCPFlags(t)
		resetMCPChatBindingFlags(t)
		mcpFlagChat, mcpFlagSurface = true, surface
		if surface == tools.SurfaceInboxTuning {
			// The inbox Tune chat must name its conversation and context type.
			mcpFlagConversation, mcpFlagContextType = 7, inboxtune.ContextType
		}
		if surface == tools.SurfaceWatchman {
			mcpFlagConversation, mcpFlagContextType = 7, db.WatchmanGoalContextType
		}
		b, err := mcpChatBinding("t1", nil)
		require.NoError(t, err, surface)
		assert.False(t, b.DirectApply, surface)
	}
}

// A pre-rename `mcp --project N` is refused before the root's config hook:
// a malformed, missing or stale config neither replaces the Repair line with
// a config error nor gets rewritten on the way to the refusal (ask #312), and
// the refusal is never an exitCodeError.
func TestMCP_PreRenameRefusedBeforeConfigHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const repair = "ask the owner to run Repair install in Watchtower (or 'watchtower workbench resync 7')."
	original := flagConfig
	t.Cleanup(func() { flagConfig = original })

	for name, content := range map[string]string{
		"malformed": "active_workspace: [unclosed\n\tbad",
		"stale":     "active_workspace: test\ndb:\n  schema_format: 0\n",
		"missing":   "",
	} {
		t.Run(name, func(t *testing.T) {
			flagConfig = filepath.Join(t.TempDir(), "config.yaml")
			if content != "" {
				require.NoError(t, os.WriteFile(flagConfig, []byte(content), 0o600))
			}

			stdout, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--project", "7")
			require.Error(t, err)
			assert.Empty(t, stdout, "no session is served")
			assert.Contains(t, err.Error(), repair)
			assert.NotContains(t, err.Error(), "config")
			var ec *exitCodeError
			assert.False(t, errors.As(err, &ec), "mcp --project must exit 1, got %v", err)

			got, readErr := os.ReadFile(flagConfig)
			if content == "" {
				assert.ErrorIs(t, readErr, os.ErrNotExist, "no config is created")
				return
			}
			require.NoError(t, readErr)
			assert.Equal(t, content, string(got), "the config file is untouched")
		})
	}
}

// mcp's own PersistentPreRunE replaces the root's (cobra runs only the
// closest one), so a normal `mcp --workbench N` must still get
// ensureSchemaFormat's schema_format bump. No database exists under the temp
// HOME, so the hook skips RunSchemaUpgrade.
func TestMCP_WorkbenchStillRunsRootSchemaFormatHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configPath := writeFeaturesConfig(t, "db:\n  schema_format: 0\n")
	require.NoError(t, mcpCmd.ParseFlags([]string{"--workbench", "7"}))
	t.Cleanup(func() { resetSetFlags(mcpCmd) })

	require.NoError(t, mcpCmd.PersistentPreRunE(mcpCmd, nil))

	v := viper.New()
	v.SetConfigFile(configPath)
	require.NoError(t, v.ReadInConfig())
	assert.Equal(t, db.CurrentSchemaFormat, v.GetInt("db.schema_format"), "rootCmd's ensureSchemaFormat must still run")
}

// `--connect` runs alone (spec §5.3): never next to --chat, --workbench,
// --surface or the automation flags. --db-path, which both mount paths
// append, is accepted and ignored.
func TestMCPConnect_ExclusiveWithChat(t *testing.T) {
	t.Setenv(connectwire.SocketEnv, "")
	t.Setenv(connectwire.TokenEnv, "")
	for _, extra := range [][]string{
		{"--chat"}, {"--workbench", "7"}, {"--surface", "main"}, {"--automation-run", "3"},
		{"--automation-tools", "a"}, {"--turn", "t1"}, {"--agent", "codex"},
	} {
		args := append([]string{"mcp", "--connect", "slack", "--db-path", "/nonexistent/db"}, extra...)
		_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, args...)
		require.Error(t, err, extra)
		assert.Contains(t, err.Error(), "--connect runs alone", extra)
		assert.Contains(t, err.Error(), extra[0])
	}

	_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--connect", "slack", "--db-path", "/nonexistent/db")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "runs alone", "--db-path goes with --connect")
	assert.Contains(t, err.Error(), connectwire.SocketEnv)
}

func TestMCPConnect_NoSocketEnvRefused(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	err := runMCPConnect(context.Background(), "slack", getenv)
	require.ErrorContains(t, err, connectwire.SocketEnv)

	env[connectwire.SocketEnv] = "/nonexistent/sock"
	err = runMCPConnect(context.Background(), "slack", getenv)
	require.ErrorContains(t, err, connectwire.TokenEnv, "a socket without a token is refused too")

	const token = "9999999999999999999999999999999999999999999999999999999999999999"
	env[connectwire.TokenEnv] = token
	err = runMCPConnect(context.Background(), "slack", getenv)
	var we *connectwire.Error
	require.ErrorAs(t, err, &we)
	assert.Equal(t, connectwire.CodeClosed, we.Code, "no run behind the socket")
	assert.NotContains(t, err.Error(), token, "the run token never shows in an error")
}

func TestMCPConnect_UnknownServiceRefused(t *testing.T) {
	getenv := func(string) string { return "" }
	for _, svc := range []string{"nope", "Slack", ""} {
		err := runMCPConnect(context.Background(), svc, getenv)
		require.ErrorContains(t, err, "unknown", svc)
	}
	_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, "mcp", "--connect", "nope")
	require.ErrorContains(t, err, `connect service "nope": unknown`)
}

// DEV-01 / AGENT-01: plain `watchtower mcp` mounts no connect tool, and a
// connect tool name is no registry tool any other mode could mount.
func TestMCP_PlainModeUnchanged(t *testing.T) {
	resetMCPFlags(t)
	assert.Empty(t, mcpFlagConnect)
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	opts, err := mcpModeOptions(cfg, database, "", nil)
	require.NoError(t, err)
	names, _ := localToolNames(t, database, opts)
	reg := buildToolRegistry(cfg, openMCPTestDB(t))
	for _, name := range connectplay.KnownTools {
		assert.False(t, names[name], "plain mcp must not mount %s", name)
		_, ok := reg.Get(name)
		assert.False(t, ok, "%s must not be a registry tool", name)
	}
	assert.True(t, names["list_targets"], "the read tools stay")
}

// An empty --connect fails closed: never the plain mode's database open.
func TestMCPConnect_EmptyServiceRefused(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "never.db")
	for _, args := range [][]string{
		{"mcp", "--connect", "", "--db-path", dbPath},
		{"mcp", "--connect=", "--db-path", dbPath},
		{"mcp", "--connect", " ", "--db-path", dbPath},
	} {
		_, _, err := runRootCmd(t, []*cobra.Command{mcpCmd}, args...)
		require.ErrorContains(t, err, "--connect needs a service", args)
		_, statErr := os.Stat(dbPath)
		assert.ErrorIs(t, statErr, os.ErrNotExist, "no database is opened")
	}
}

// The workbench binding's TerminalSessionID is the Desktop terminal session of
// the environment, only when it is a row of the bound workbench; unset, blank,
// non-numeric, unknown or another workbench's session is 0.
func TestMCPWorkbenchOptions_TerminalSessionID(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	defer database.Close()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	mine, err := database.CreateTerminalSession(context.Background(), db.NewTerminalSession{WorkbenchID: wb, Kind: "codex", Title: "t", FolderPath: "/x"})
	require.NoError(t, err)
	foreign, err := database.CreateTerminalSession(context.Background(), db.NewTerminalSession{WorkbenchID: other, Kind: "codex", Title: "t", FolderPath: "/x"})
	require.NoError(t, err)
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == terminalSessionEnv {
				return v
			}
			return ""
		}
	}
	id := strconv.FormatInt(mine, 10)
	got := func(v string) int64 {
		t.Helper()
		n, err := terminalSessionID(database, wb, env(v))
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, mine, got(id))
	assert.Equal(t, mine, got(" "+id+" "))
	assert.Zero(t, got(""))
	assert.Zero(t, got("abc"))
	assert.Zero(t, got("-3"))
	assert.Zero(t, got("9999"), "unknown id")
	assert.Zero(t, got(strconv.FormatInt(foreign, 10)), "session of another workbench")

	// A failed read is 0 and one diagnostic line: the server still starts,
	// so the session keeps its tools; only the evidence ref is lost.
	t.Setenv(terminalSessionEnv, id)
	_, err = database.Exec(`ALTER TABLE terminal_sessions RENAME TO terminal_sessions_gone`)
	require.NoError(t, err)
	n, err := terminalSessionID(database, wb, env(id))
	require.Error(t, err)
	assert.Zero(t, n)
	var stderr bytes.Buffer
	orig := mcpStderr
	mcpStderr = &stderr
	t.Cleanup(func() { mcpStderr = orig })
	assert.Zero(t, mcpWorkbenchBinding(database, wb, "", env(id)).TerminalSessionID)
	assert.Contains(t, stderr.String(), "watchtower: reading terminal session "+id+": ")
	assert.Contains(t, stderr.String(), "; proposals will not cite the session\n")
	stderr.Reset()
	opts, err := mcpWorkbenchOptions(&config.Config{}, database, wb)
	require.NoError(t, err, "a failed terminal session read never stops the server start")
	assert.NotEmpty(t, opts)
	assert.Contains(t, stderr.String(), "proposals will not cite the session")
}

// seedMCPWorkbenchTarget creates a workbench and one target on its board.
func seedMCPWorkbenchTarget(t *testing.T, database *db.DB) (wb, target int64) {
	t.Helper()
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	wb, err = database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	return wb, db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "Acme feature")
}

// Spec 2026-12-03 §1 (asks #2068, #2069, #2078): `mcp --chat` binds a chat to
// its context's workbench — a target chat to its target's — re-read on every
// call. Bound, the workbench tools need no workbench_id and file proposals;
// once the workbench is deleted they need one again and the chat's other
// tools keep working. The session tools are never mounted on a chat.
func TestMCPChatMode_BindsTheChatsWorkbench(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	wb, target := seedMCPWorkbenchTarget(t, database)

	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, "target", 7
	mcpFlagContextType, mcpFlagContextID = "target", strconv.FormatInt(target, 10)
	opts, err := mcpModeOptions(cfg, database, "t1", nil)
	require.NoError(t, err)
	names, ls := localToolNames(t, database, opts)
	for _, name := range []string{"workbench_board", "update_target", "ask_owner", "list_workbenches"} {
		assert.True(t, names[name], "%s is mounted on a chat", name)
	}
	for _, name := range []string{"finish_session", "start_session", "send_to_session"} {
		assert.False(t, names[name], "%s acts for a terminal session", name)
	}

	text, isErr, err := ls.Call(context.Background(), "workbench_board", map[string]any{})
	require.NoError(t, err)
	require.False(t, isErr, text)
	text, isErr, err = ls.Call(context.Background(), "update_target", map[string]any{
		"target_id": target, "status": "in_progress", "reason": "started"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, `"status": "pending"`, "a chat's workbench write is a proposal")
	got, err := database.GetTargetByID(int(target))
	require.NoError(t, err)
	assert.Equal(t, "todo", got.Status)

	require.NoError(t, database.DeleteWorkbench(wb))
	text, isErr, err = ls.Call(context.Background(), "workbench_board", map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "name the workbench: call list_workbenches")
	text, isErr, err = ls.Call(context.Background(), "list_targets", map[string]any{})
	require.NoError(t, err)
	assert.False(t, isErr, "the chat's other tools keep working: %s", text)
}

// --chat-workbench N binds a chat with no context (the New automation chat)
// to workbench N while it exists; it needs --chat and a workbench id.
func TestMCPChatMode_ChatWorkbenchHint(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	wb, _ := seedMCPWorkbenchTarget(t, database)

	mcpFlagChatWorkbench = wb
	_, err := mcpModeOptions(cfg, database, "", nil)
	assert.ErrorContains(t, err, "--chat-workbench requires --chat")
	mcpFlagChat, mcpFlagChatWorkbench = true, -1
	_, err = mcpModeOptions(cfg, database, "t1", nil)
	assert.ErrorContains(t, err, "must be a workbench id")

	mcpFlagSurface, mcpFlagConversation, mcpFlagChatWorkbench = tools.AutomationEditorSurface, 7, wb
	opts, err := mcpModeOptions(cfg, database, "t1", nil)
	require.NoError(t, err)
	_, ls := localToolNames(t, database, opts)
	text, isErr, err := ls.Call(context.Background(), "workbench_board", map[string]any{})
	require.NoError(t, err)
	assert.False(t, isErr, text)
}

// `ai query` and `ai session` pass --chat-workbench on to the MCP server; the
// in-process loop's binding resolves the same workbench.
func TestChatWorkbench_PassedToMCPAndRuntimeB(t *testing.T) {
	aiFlagChatWorkbench = 3
	t.Cleanup(func() { aiFlagChatWorkbench = 0 })
	args := chatMCPArgs()
	i := slices.Index(args, "--chat-workbench")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, "3", args[i+1])
	aiFlagChatWorkbench = 0
	assert.NotContains(t, chatMCPArgs(), "--chat-workbench")

	// `ai session` hands its hint to its MCP child too.
	conv := &db.ChatConversation{ID: 5}
	assert.NotContains(t, sessionMCPArgs("main", conv, "/tmp/turn", 0), "--chat-workbench")
	aiSessionFlagChatWorkbench = 4
	t.Cleanup(func() { aiSessionFlagChatWorkbench = 0 })
	args = sessionMCPArgs("main", conv, "/tmp/turn", 0)
	i = slices.Index(args, "--chat-workbench")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, "4", args[i+1])

	database := openMCPTestDB(t)
	wb, target := seedMCPWorkbenchTarget(t, database)
	w := sessionWiring{database: database, conv: &db.ChatConversation{ID: 5, ContextType: "target",
		ContextID: strconv.FormatInt(target, 10)}}
	b := sessionToolBinding(w)
	require.NotNil(t, b.WorkbenchIDFunc)
	got, err := b.WorkbenchIDFunc()
	require.NoError(t, err)
	assert.Equal(t, wb, got)
	assert.False(t, b.DirectApply)
}

// No tool of a workbench session may change the owner's Watchman settings or
// limits, or answer a merge for him (spec 2026-12-08-watchman-settings-design
// §6): an agent would loosen its own guard. Tools carry no table metadata, so
// this pins two things: no mounted tool names those tables, and only the owner's
// paths call their writers. The project console's tools went with the console
// (#3058); its commands.go reads only.
func TestMCP_NoWatchmanSettingsWrite(t *testing.T) {
	resetMCPFlags(t)
	database := openMCPTestDB(t)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	mcpFlagWorkbench = wb
	opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "", nil)
	require.NoError(t, err)
	_, ls := localToolNames(t, database, opts)
	mounted, err := ls.Tools(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, mounted)
	settings := regexp.MustCompile(`(?i)watchman_(project_settings|extra_limits|settings|limits?|merged)|auto_merge|owner_merge|review_(design|spec|plan)`)
	for _, tool := range mounted {
		raw, err := json.Marshal(tool)
		require.NoError(t, err)
		assert.NotRegexp(t, settings, string(raw), tool.Name)
	}

	writers := regexp.MustCompile(`\b(SetWatchmanProjectSetting(If)?|StoreWatchmanReviews|(Add|Delete)WatchmanExtraLimit|(Add|Remove)OwnerLimit|SaveProjectSetup|saveProjectSetupTx|RequestWatchmanOwnerMergeCheck(In)?|RequestOwnerMerge|watchmangoal\.HandOver)\(` +
		`|(?i:\b(INSERT(\s+OR\s+\w+)?\s+INTO|REPLACE\s+INTO|UPDATE(\s+OR\s+\w+)?|DELETE\s+FROM)\s+(main\.)?(\\?["'\[\x60])?watchman_(project_settings|extra_limits)\b)` +
		// A table name on its own is SQL put together from a variable.
		`|["\x60]watchman_(project_settings|extra_limits)["\x60]`)
	for _, form := range []string{"INSERT INTO", "INSERT OR REPLACE INTO", "REPLACE INTO", "UPDATE", "UPDATE OR IGNORE", "DELETE FROM", "insert or ignore\n\tinto"} {
		assert.Regexp(t, writers, form+" watchman_extra_limits")
	}
	for _, src := range []string{"DELETE FROM main.watchman_extra_limits", `"DELETE FROM \"watchman_extra_limits\""`,
		"DELETE FROM 'watchman_extra_limits'", "DELETE FROM `watchman_extra_limits`", `"DELETE FROM " + "watchman_extra_limits"`} {
		assert.Regexp(t, writers, src)
	}
	got := map[string]bool{}
	for _, dir := range []string{".", "../internal"} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path) //nolint:gosec // G122: a read-only scan of the repository's own sources
			if err == nil && writers.Match(src) {
				got[filepath.ToSlash(path)] = true
			}
			return err
		}))
	}
	assert.Equal(t, map[string]bool{
		"watchman_arming.go":                           true, // owner verbs, refused under an agent
		"watchman_limits.go":                           true,
		"watchman_settings.go":                         true,
		"../internal/db/watchman_items.go":             true, // the writers themselves
		"../internal/db/watchman_owner_merge.go":       true,
		"../internal/db/watchman_project_settings.go":  true,
		"../internal/hub/actions/handlers/watchman.go": true, // the owner's iPhone hands over, behind the permissions grant (ask #2337)
		"../internal/hub/slices/sources/registry.go":   true, // reads only: the change map (ask #2343)
		"../internal/watchmanact/owner_limits.go":      true,
		"../internal/watchmanact/settings_commands.go": true, // tower, behind the permissions grant
		"../internal/watchmangoal/handover.go":         true, // the hand-over sheet's merge and review choices, only those the project lacks
		"../internal/workbenchfolders/merge.go":        true, // the owner's workbench merge keeps the stricter value
	}, got)
}
