package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/foldertools"
	"watchtower/internal/harness/codex"
	"watchtower/internal/orchestrator"
	"watchtower/internal/providers/transport"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// insertChat inserts a chat of contextType over contextID and returns its id.
func insertChat(t *testing.T, d *db.DB, contextType, contextID string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('c', ?, ?, 1, 1)`,
		contextType, contextID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func insertGoalTarget(t *testing.T, d *db.DB) int64 {
	t.Helper()
	id, err := d.CreateTarget(db.Target{Text: "Ship", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	return id
}

// goalSessionTools are the session tools the Watchman goal chat shares with
// the console (spec 2026-12-13-watchman-chat-session-control §3.1).
var goalSessionTools = []string{"message_session", "stop_session", "restart_session", "start_project_session", "answer_ask"}

// insertWorkbenchGoalTarget is insertGoalTarget on a new workbench: a goal
// whose chat has the workbench tools.
func insertWorkbenchGoalTarget(t *testing.T, d *db.DB) (workbench, target int64) {
	t.Helper()
	workbench, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	target = insertGoalTarget(t, d)
	_, err = d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, workbench, target)
	require.NoError(t, err)
	return workbench, target
}

// watchmanRowNotRegistered are the names of the Watchman row that have no
// tool yet (spec 2026-12-29-watchman-manager §1.3, §1.4). The task that
// registers one takes it out of here.
var watchmanRowNotRegistered []string

// TestAgent04_WatchmanChatMountsExactlyTheSpecSet: the real registry behind
// the real server (with the server's own tools, get_action and the dependent
// reads) lists the goal chat's spec set (spec 2026-12-29-watchman-manager
// §1.1: its three cards, its session reads and writes, the workbench reads
// and the board writes) and refuses any other by name. Since ask #2543 the three
// watchman_* tools are no longer AlwaysAsk (trust decides, as for the session
// tools) and stay NoRetry; every write, theirs included, passes only a
// turn's gate. close_session is in the row and on no other surface.
func TestAgent04_WatchmanChatMountsExactlyTheSpecSet(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	_, target := insertWorkbenchGoalTarget(t, database)
	mcpFlagChat, mcpFlagSurface, mcpFlagContextType, mcpFlagContextID = true, tools.SurfaceWatchman, db.WatchmanGoalContextType, strconv.FormatInt(target, 10)
	mcpFlagConversation = insertChat(t, database, mcpFlagContextType, mcpFlagContextID)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	opts, err := mcpModeOptions(cfg, database, "t1", nil)
	require.NoError(t, err)
	names, session := localToolNames(t, database, opts)
	cards := map[string]bool{}
	for _, tool := range watchmangoal.ChatTools(watchmangoal.ChatDeps{}) {
		cards[tool.Name] = true
	}
	require.Equal(t, map[string]bool{"watchman_goal_set": true, "watchman_instruction_set": true, "watchman_agent_line": true,
		"watchman_decision_record": true, "watchman_criterion_tasks": true}, cards)
	row := []string{
		"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line", "watchman_decision_record", "watchman_criterion_tasks",
		"get_agent_session", "message_session", "stop_session", "restart_session", "start_project_session",
		"answer_ask", "close_session",
		"workbench_info", "workbench_board", "list_targets", "get_target", "list_comments", "list_asks", "get_ask",
		"get_review", "get_spec_review", "list_sessions", "search_knowledge", "get_knowledge_document",
		"session_work", "session_file", "session_replies", "read_goal_channel",
		"watchman_channel_post", "create_targets", "update_target",
	}
	assert.Equal(t, row, tools.NarrowSurfaceTools(tools.SurfaceWatchman))
	reg := buildToolRegistry(cfg, database)
	want := map[string]bool{}
	var notRegistered []string
	for _, name := range row {
		if _, ok := reg.Get(name); ok {
			want[name] = true
		} else {
			notRegistered = append(notRegistered, name)
		}
	}
	assert.Equal(t, watchmanRowNotRegistered, notRegistered)
	assert.Equal(t, want, names)
	for _, name := range []string{"get_action", foldertools.ToolList, foldertools.ToolRead, foldertools.ToolSearch, "browser_request", "list_workbenches"} {
		assert.False(t, names[name], "%s on the watchman surface", name)
	}

	// Every other registered tool, named through the server or the registry.
	for name := range cards {
		tool, ok := reg.Get(name)
		require.True(t, ok, name)
		assert.False(t, tool.AlwaysAsk, "%s acts without a card (ask #2543)", name)
		assert.True(t, tool.NoRetry, "%s never runs twice", name)
	}
	b := tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: mcpFlagConversation, ContextType: mcpFlagContextType, ContextID: mcpFlagContextID}
	for _, tool := range reg.All() {
		if want[tool.Name] {
			continue
		}
		if tool.Access == tools.AccessRead {
			_, err = reg.CallRead(context.Background(), tool.Name, json.RawMessage(`{}`), b)
		} else {
			_, err = reg.Propose(context.Background(), tool.Name, json.RawMessage(`{}`), b)
		}
		assert.ErrorContains(t, err, "is not available on the watchman surface", tool.Name)
	}
	// Every write needs the turn's gate, the three watchman_* tools included:
	// with none the turn only reads, and a stale phone turn only reads too.
	goalWorkbench := chatWorkbenchFunc(database, mcpFlagContextType, mcpFlagContextID, 0)
	stale := b
	stale.TurnGate = orchestrator.WatchmanTurnGate(orchestrator.ParseAccess(orchestrator.OriginStale, ""))
	b.WorkbenchIDFunc, stale.WorkbenchIDFunc = goalWorkbench, goalWorkbench
	for _, name := range append(append(slices.Sorted(maps.Keys(cards)), goalSessionTools...), "close_session", "create_targets", "update_target") {
		_, err = reg.Propose(context.Background(), name, json.RawMessage(`{"session_id":1}`), b)
		assert.ErrorContains(t, err, "only reads", name)
		_, err = reg.Propose(context.Background(), name, json.RawMessage(`{"session_id":1}`), stale)
		assert.ErrorContains(t, err, "only reads", name)
	}
	_, _, err = session.Call(context.Background(), "get_action", map[string]any{"id": 1})
	require.ErrorContains(t, err, "unknown tool")
	var rows int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
	assert.Zero(t, rows)
	// No other surface has the three cards or close_session.
	for _, surface := range append(tools.AllChatSurfaces(), tools.WorkbenchSurface, tools.AutomationSurface, tools.InboxSurface, "reaction") {
		got := surfaceToolNames(reg, surface)
		for name := range cards {
			assert.False(t, got[name], "%s on %s", name, surface)
		}
		assert.False(t, got["close_session"], "close_session on %s", surface)
	}
}

// TestAgent04_WatchmanReadsDeliverNothing: the goal chat reads an answered
// ask and a sent review round, and both still wait for the session they
// belong to.
func TestAgent04_WatchmanReadsDeliverNothing(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	wb, target := insertWorkbenchGoalTarget(t, database)
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'claude', 'billing', '/tmp/acme')`, wb)
	require.NoError(t, err)
	sid, err := res.LastInsertId()
	require.NoError(t, err)
	session := sql.NullInt64{Int64: sid, Valid: true}
	ask := func(title string) (id int64) {
		require.NoError(t, database.WithTx(func(tx *sql.Tx) (err error) {
			id, _, err = database.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: wb, SessionID: session, Kind: "check", Title: title,
				Payload: `{"focus":[],"questions":[],"checklist":[]}`})
			return err
		}))
		return id
	}
	open, answered := ask("Try the build"), ask("Try the tests")
	_, err = database.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"note":"the tests pass"}' WHERE id = ?`, answered)
	require.NoError(t, err)
	round, err := database.CreateReviewRound(db.ReviewRound{ProjectID: wb, SessionID: session, FolderRoot: "/tmp/acme", BaseSHA: "b", TreeSHA: "t"})
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO review_comments (round_id, path, body) VALUES (?, 'a.go', 'rename x')`, round)
	require.NoError(t, err)
	_, sent, err := database.SendReviewRound(wb, round)
	require.NoError(t, err)
	require.True(t, sent)
	marks := func() (out []string) {
		t.Helper()
		rows, err := database.Query(`SELECT 'ask ' || id || ' ' || status || ' ' || COALESCE(delivered_at, '') FROM owner_asks
			UNION ALL SELECT 'round ' || id || ' ' || status || ' ' || COALESCE(delivered_at, '') FROM review_rounds ORDER BY 1`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}
	before := marks()
	require.Equal(t, []string{
		fmt.Sprintf("ask %d open ", open), fmt.Sprintf("ask %d answered ", answered), fmt.Sprintf("round %d sent ", round),
	}, before)

	mcpFlagChat, mcpFlagSurface, mcpFlagContextType, mcpFlagContextID = true, tools.SurfaceWatchman, db.WatchmanGoalContextType, strconv.FormatInt(target, 10)
	mcpFlagConversation = insertChat(t, database, mcpFlagContextType, mcpFlagContextID)
	opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.NoError(t, err)
	_, chat := localToolNames(t, database, opts)
	for _, c := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"get_ask", map[string]any{"ask_id": open}, "Try the build"},
		{"get_ask", map[string]any{"ask_id": answered}, "the tests pass"},
		{"get_review", map[string]any{"round_id": round}, "rename x"},
	} {
		text, isErr, err := chat.Call(context.Background(), c.tool, c.args)
		require.NoError(t, err, c.tool)
		require.False(t, isErr, "%s: %s", c.tool, text)
		assert.Contains(t, text, c.says)
	}
	assert.Equal(t, before, marks())
}

// TestWatchmanChat_MovedTargetMidPinIsRefused: a turn composed on a workbench
// whose goal's target moves to another one reads neither (spec
// 2026-12-29-watchman-manager §1.2).
func TestWatchmanChat_MovedTargetMidPinIsRefused(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	wb, target := insertWorkbenchGoalTarget(t, database)
	other, err := database.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	mcpFlagChat, mcpFlagSurface, mcpFlagContextType, mcpFlagContextID = true, tools.SurfaceWatchman, db.WatchmanGoalContextType, strconv.FormatInt(target, 10)
	mcpFlagConversation = insertChat(t, database, mcpFlagContextType, mcpFlagContextID)
	mcpFlagChatWorkbench = wb
	opts, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
	require.NoError(t, err)
	_, session := localToolNames(t, database, opts)
	text, isErr, err := session.Call(context.Background(), "workbench_board", map[string]any{})
	require.NoError(t, err)
	require.False(t, isErr, text)

	_, err = database.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, target)
	require.NoError(t, err)
	for _, args := range []map[string]any{{}, {"workbench_id": wb}, {"workbench_id": other}} {
		text, isErr, err = session.Call(context.Background(), "workbench_board", args)
		require.NoError(t, err)
		assert.True(t, isErr, text)
		assert.Contains(t, text, "this goal's target is in no workbench")
	}
}

// TestWatchmanChat_BindingIsTheTargetsChat: `mcp --chat` starts only for the
// Watchman chat of the very target it names.
func TestWatchmanChat_BindingIsTheTargetsChat(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	database := openMCPTestDB(t)
	target := strconv.FormatInt(insertGoalTarget(t, database), 10)
	conv := insertChat(t, database, db.WatchmanGoalContextType, target)
	other := insertChat(t, database, "inbox_tuning", target)
	mcpFlagChat, mcpFlagSurface = true, tools.SurfaceWatchman
	for _, c := range []struct {
		conv                   int64
		contextType, contextID string
		says                   string
	}{
		{0, db.WatchmanGoalContextType, target, "--surface watchman needs --conversation N"},
		{conv, "", target, "--surface watchman needs --context-type " + db.WatchmanGoalContextType},
		{conv, "target", target, "--surface watchman needs --context-type " + db.WatchmanGoalContextType},
		{conv, db.WatchmanGoalContextType, "", "is not the conversation's"},
		{conv, db.WatchmanGoalContextType, target + "0", "is not the conversation's"},
		{other, db.WatchmanGoalContextType, target, "--surface watchman: "},
		{conv + 100, db.WatchmanGoalContextType, target, "--surface watchman: "},
		{conv, db.WatchmanGoalContextType, target, ""},
	} {
		mcpFlagConversation, mcpFlagContextType, mcpFlagContextID = c.conv, c.contextType, c.contextID
		_, err := mcpModeOptions(&config.Config{ActiveWorkspace: "test-ws"}, database, "t1", nil)
		if c.says == "" {
			require.NoError(t, err)
			continue
		}
		require.ErrorContains(t, err, c.says)
	}
}

// TestAIQuery_WatchmanNeedsBindingBeforeProvider: `ai query` answers the same
// refusals itself, before a provider starts. The conversation check needs the
// database, so it runs after the config is read.
func TestAIQuery_WatchmanNeedsBindingBeforeProvider(t *testing.T) {
	resetAIQueryFlags(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfgPath := filepath.Join(home, "config.yaml")
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	require.NoError(t, os.WriteFile(cfgPath, []byte("active_workspace: test-ws\nclaude_path: /usr/bin/false\n"), 0o600))
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	target := strconv.FormatInt(insertGoalTarget(t, database), 10)
	conv := insertChat(t, database, db.WatchmanGoalContextType, target)
	require.NoError(t, database.Close())
	flagConfig, aiFlagTools, aiFlagEvents = cfgPath, "chat", "v1"
	for _, c := range []struct {
		conv                   int64
		contextType, contextID string
		says                   string
	}{
		{0, db.WatchmanGoalContextType, target, "needs --conversation N"},
		{conv, "target", target, "needs --context-type " + db.WatchmanGoalContextType},
		{conv, db.WatchmanGoalContextType, "999", "is not the conversation's"},
		{conv + 100, db.WatchmanGoalContextType, target, "--surface watchman: "},
	} {
		setAIChatFlags(t, tools.SurfaceWatchman, c.conv, "t1", c.contextType, c.contextID)
		out := captureStdout(t, func() { require.NoError(t, runAIQuery(aiQueryCmd, []string{"hi"})) })
		var ev map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.Split(out, "\n")[0]), &ev), out)
		assert.Equal(t, "error", ev["type"])
		assert.Contains(t, ev["error"], c.says)
	}
}

// TestNarrowChat_OpensOnlyOnItsSurface: a stored chat of a narrow surface
// gets no other surface's tools, from `mcp --chat` and from `ai query`, on
// the default surface too. It is the map's rule, so a chat of a surface made
// narrow for the test follows it.
func TestNarrowChat_OpensOnlyOnItsSurface(t *testing.T) {
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	resetAIQueryFlags(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	cfgPath := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("active_workspace: test-ws\nclaude_path: /usr/bin/false\n"), 0o600))
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	goal := insertChat(t, database, db.WatchmanGoalContextType, strconv.FormatInt(insertGoalTarget(t, database), 10))
	tune := insertChat(t, database, "inbox_tuning", "")
	res, err := database.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('c', 1, 1)`)
	require.NoError(t, err)
	plain, err := res.LastInsertId()
	require.NoError(t, err)
	flagConfig, aiFlagTools, aiFlagEvents, mcpFlagChat = cfgPath, "chat", "v1", true

	const says = "opens only on --surface "
	check := func(t *testing.T, surface string, conv int64, owner string) {
		t.Helper()
		contextType := ""
		if surface == "inbox_tuning" {
			contextType = surface
		}
		mcpFlagSurface, mcpFlagConversation, mcpFlagContextType = surface, conv, contextType
		_, err := mcpModeOptions(cfg, database, "t1", nil)
		setAIChatFlags(t, surface, conv, "t1", contextType, "")
		out := captureStdout(t, func() { _ = runAIQuery(aiQueryCmd, []string{"hi"}) })
		if owner == "" {
			require.NoError(t, err)
			assert.NotContains(t, out, says)
			return
		}
		require.ErrorContains(t, err, says+owner)
		assert.Contains(t, out, says+owner)
	}
	for _, surface := range []string{"main", "target", "inbox_tuning"} {
		check(t, surface, goal, tools.SurfaceWatchman)
	}
	// The long session too: on runtime B it has no `mcp --chat` to refuse.
	sessionSurface, sessionConv := aiSessionFlagSurface, aiSessionFlagConversation
	t.Cleanup(func() { aiSessionFlagSurface, aiSessionFlagConversation = sessionSurface, sessionConv })
	for _, surface := range []string{"main", "target"} {
		aiSessionFlagSurface, aiSessionFlagConversation = surface, goal
		cmd := &cobra.Command{}
		cmd.SetOut(io.Discard)
		require.ErrorContains(t, runAISession(cmd, nil), says+tools.SurfaceWatchman)
	}
	check(t, "main", plain, "")
	check(t, "main", tune, "")
	t.Cleanup(tools.SetNarrowSurfaceForTest("inbox_tuning", "list_targets"))
	check(t, "main", tune, "inbox_tuning")
}

// narrowRun sets `ai query`'s flags for a turn on surface and returns a
// config whose database holds one Quick Connection.
func narrowRun(t *testing.T, provider, surface string) (*config.Config, string) {
	t.Helper()
	resetAIQueryFlags(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: provider}}
	dbPath := seedQuickConnection(t, cfg)
	aiFlagTools = "chat"
	setAIChatFlags(t, surface, 7, "t1", db.WatchmanGoalContextType, "3")
	return cfg, dbPath
}

func queryArgs(t *testing.T, cfg *config.Config, dbPath string) []string {
	t.Helper()
	client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{ToolEvents: true})
	require.NoError(t, err)
	t.Cleanup(cleanup)
	if c, ok := client.(*codex.Client); ok {
		return c.ArgsForTest("sys", "msg")
	}
	c, ok := client.(*ai.Client) // not the gate's wrapper
	require.True(t, ok, "%T", client)
	return c.ArgsForTest("sys", "msg")
}

func argAfter(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// TestNarrowSurface_MountsNothingBesideItsServer: a tool turn on a narrow
// surface mounts the Watchtower chat server alone: no Quick Connection, no
// built-in behind a card, on Claude and on Codex. It is the map's rule, so a
// full surface made narrow for the test follows it too.
func TestNarrowSurface_MountsNothingBesideItsServer(t *testing.T) {
	t.Cleanup(tools.SetNarrowSurfaceForTest("target", "list_targets"))
	for _, surface := range []string{tools.SurfaceWatchman, "target"} {
		t.Run("claude "+surface, func(t *testing.T) {
			cfg, dbPath := narrowRun(t, "claude", surface)
			args := queryArgs(t, cfg, dbPath)
			var mounted struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			}
			require.NoError(t, json.Unmarshal([]byte(argAfter(args, "--mcp-config")), &mounted), "%v", args)
			assert.Equal(t, []string{"watchtower"}, slices.Collect(maps.Keys(mounted.Servers)))
			assert.Contains(t, args, "--strict-mcp-config")
			assert.Equal(t, "ToolSearch", argAfter(args, "--tools"), "no built-in but the loader of the server's own tools")
			assert.NotContains(t, args, "--permission-prompt-tool")
		})
		t.Run("codex "+surface, func(t *testing.T) {
			cfg, dbPath := narrowRun(t, "codex", surface)
			args := strings.Join(queryArgs(t, cfg, dbPath), "\n")
			assert.Contains(t, args, `"--surface","`+surface+`"`)
			assert.NotContains(t, args, "trello")
			assert.Contains(t, args, `web_search="disabled"`)
		})
	}
}

// TestNarrowSurface_DraftOnlyTurnHasNoServer: a composed turn without --tools
// mounts no server at all, where every other turn gets the read-only
// Watchtower one.
func TestNarrowSurface_DraftOnlyTurnHasNoServer(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		for compose, mounts := range map[string]bool{db.WatchmanGoalContextType: false, "inbox_tuning": true} {
			t.Run(provider+" "+compose, func(t *testing.T) {
				cfg, dbPath := narrowRun(t, provider, "main")
				aiFlagTools, aiFlagCompose = "", compose
				args := strings.Join(queryArgs(t, cfg, dbPath), "\n")
				assert.Equal(t, mounts, strings.Contains(args, dbPath), args)
			})
		}
	}
}

// TestNarrowSurface_ReadsNoFolder: a folder would bring the provider's file
// tools; refused before routing, with and without --tools.
func TestNarrowSurface_ReadsNoFolder(t *testing.T) {
	for _, toolSet := range []string{"chat", ""} {
		cfg, dbPath := narrowRun(t, "claude", tools.SurfaceWatchman)
		aiFlagTools = toolSet
		_, _, err := newQueryClient(cfg, dbPath, transport.Options{ReadFolder: t.TempDir()})
		require.ErrorContains(t, err, "the watchman chat reads no folder")
	}
}

// TestNarrowSurface_RuntimeBRefused: a provider without an MCP child runs no
// tool turn of a narrow chat.
func TestNarrowSurface_RuntimeBRefused(t *testing.T) {
	cfg, dbPath := narrowRun(t, "ollama", tools.SurfaceWatchman)
	aiFlagModel = "llama"
	client, _, err := newQueryClient(cfg, dbPath, transport.Options{})
	require.ErrorContains(t, err, "the watchman chat's tools need Claude, Codex, OpenCode, Antigravity or GitHub Copilot — pick one")
	assert.Nil(t, client)
}

// TestAISession_RefusesNarrowSurface: the long chat session is where the
// claude.ai connectors, Slack Live and web search mount; a narrow chat never
// gets there.
func TestAISession_RefusesNarrowSurface(t *testing.T) {
	surface, conv := aiSessionFlagSurface, aiSessionFlagConversation
	t.Cleanup(func() { aiSessionFlagSurface, aiSessionFlagConversation = surface, conv })
	aiSessionFlagSurface, aiSessionFlagConversation = tools.SurfaceWatchman, 7
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	require.EqualError(t, runAISession(cmd, nil), "--surface must be main or target")
}
