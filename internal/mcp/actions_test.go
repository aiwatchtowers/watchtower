package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/automations"
	"watchtower/internal/automations/authoring"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// newChatSession mirrors cmd/mcp.go's --chat wiring: a WRITABLE connection
// (no SetReadOnly) with the registry mounted for one surface.
func newChatSession(t *testing.T, database *db.DB, reg *tools.Registry, binding tools.Binding) *mcpsdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := NewServer(database, WithRegistry(reg, binding))
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "v0"}, nil)
	st, ct := mcpsdk.NewInMemoryTransports()
	if _, err := srv.s.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// get_action hides what `watchtower actions show` hides under an agent
// (tools.HideActionText): the text of a proposal, except an agent session's own.
func TestGetAction_HidesTextWhenASourceIsKept(t *testing.T) {
	database := db.OpenTestDB(t)
	const words = "zebrafinch"
	add := func(surface string) int64 {
		id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", Surface: surface,
			ArgsJSON: `{"text":"` + words + `"}`, Reason: words, Error: words, ResultJSON: `{"text":"` + words + `"}`})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	var hidden []string
	get := func(b tools.Binding, id int64) string {
		reg := chatRegistry(t, database) // a server takes its registry for itself
		reg.SetHiddenSources(func() []string { return hidden })
		res, err := newChatSession(t, database, reg, b).CallTool(context.Background(),
			&mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
		if err != nil || res.IsError {
			t.Fatalf("get_action = %v, %v", res, err)
		}
		return textContent(t, res)
	}
	main := tools.Binding{Surface: "main"}
	id := add("main")
	if got := get(main, id); !strings.Contains(got, words) || strings.Contains(got, "note") {
		t.Errorf("nothing kept: %s", got)
	}
	hidden = []string{"email"}
	got := get(main, id)
	if strings.Contains(got, words) || !strings.Contains(got, tools.KeptOnThisMac("email")) || !strings.Contains(got, `"status"`) {
		t.Errorf("email kept: %s", got)
	}
	if got := get(tools.Binding{Surface: "main", LocalModel: true}, id); !strings.Contains(got, words) {
		t.Errorf("a model on this Mac: %s", got)
	}
}

func chatRegistry(t *testing.T, database *db.DB) *tools.Registry {
	t.Helper()
	reg := tools.New(database)
	if err := reg.Register(tools.NewCreateTarget()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(tools.NewCreateJiraIssue(func(db.JiraAccount) (tools.JiraIssueClient, error) {
		t.Fatal("the Jira client must never be built on propose")
		return nil, nil
	})); err != nil {
		t.Fatal(err)
	}
	// The main-only External tool, with a factory that must never run on
	// propose/list — pins the surface gate through the MCP adapter.
	if err := reg.Register(tools.NewConnectJiraBoard(func(db.JiraAccount) (tools.JiraConnect, error) {
		t.Fatal("the Jira connect factory must never be built on propose")
		return tools.JiraConnect{}, nil
	})); err != nil {
		t.Fatal(err)
	}
	// The migrated read tools mount on the chat surface too (dispatched through
	// the registry's read branch) — mirrors production buildToolRegistry.
	for _, rt := range tools.ReadTools() {
		if err := reg.Register(rt); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func toolNames(t *testing.T, cs *mcpsdk.ClientSession) map[string]bool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range res.Tools {
		names[tool.Name] = true
	}
	return names
}

func TestChatMode_ListsWriteToolsPerSurface(t *testing.T) {
	database := seedDB(t)
	main := toolNames(t, newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"}))
	if !main["create_target"] || !main["create_jira_issue"] || !main["connect_jira_board"] || !main["get_action"] || !main["list_jira_projects"] {
		t.Fatalf("main surface tools = %v", main)
	}
	target := toolNames(t, newChatSession(t, seedDB(t), chatRegistry(t, database), tools.Binding{Surface: "target"}))
	// TGT-BRIEF-01 axis 3 relaxed (owner ask #2094, "Снять: создаёт любые задачи по карточке"): the target chat
	// carries main's tools, each a proposal on its card unless the owner trusts it on target.
	if !target["create_target"] {
		t.Fatalf("create_target missing on the target surface (main's set since ask #2094)")
	}
	if !target["connect_jira_board"] {
		t.Fatalf("connect_jira_board missing on the target surface (main's set since ask #2094)")
	}
	if !target["create_jira_issue"] {
		t.Fatalf("create_jira_issue missing on the target surface")
	}
}

// On a narrow surface the server mounts the row's tools alone. get_action is
// mounted past the registry, and the dependent reads are the server's own:
// both follow the row too.
func TestChatMode_NarrowSurfaceMountsOnlyItsRow(t *testing.T) {
	for _, row := range [][]string{{"list_targets", "create_target"}, {"create_target", "get_action"}} {
		t.Run(strings.Join(row, ","), func(t *testing.T) {
			t.Cleanup(tools.SetNarrowSurfaceForTest("narrow_test", row...))
			database := seedDB(t)
			got := toolNames(t, newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "narrow_test", ConversationID: 1}))
			want := map[string]bool{}
			for _, name := range row {
				want[name] = true
			}
			if !maps.Equal(got, want) {
				t.Fatalf("mounted %v, want %v", got, want)
			}
		})
	}
	// The Watchman goal chat's row past its own tools (spec
	// 2026-12-29-watchman-manager §1.1): of the shared tools it mounts
	// get_agent_session, the workbench reads and the two board writes;
	// get_action is not in its row.
	database := seedDB(t)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got := toolNames(t, newChatSession(t, database, goalChatRegistry(t, database), tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: 1, WorkbenchID: wb}))
	want := map[string]bool{}
	for _, name := range []string{
		"get_agent_session",
		"workbench_info", "workbench_board", "list_targets", "get_target", "list_comments", "list_asks", "get_ask",
		"get_review", "get_spec_review", "list_sessions", "search_knowledge", "get_knowledge_document",
		"create_targets", "update_target",
	} {
		want[name] = true
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the Watchman surface mounts %v of the shared tools, want %v", got, want)
	}
}

// The registry adapter mounts a read tool through the read branch and dispatches
// it via CallRead: it appears on the chat surface and returns data, not an error.
// (Register guarantees a non-nil schema, so the raw AddTool path cannot panic.)
func TestChatMode_MountsReadToolViaRegistry(t *testing.T) {
	database := seedDB(t)
	if _, err := database.CreateTarget(db.Target{
		Text: "Deploy broke", Status: "todo", Priority: "high", Ownership: "mine", SourceType: "manual",
	}); err != nil {
		t.Fatal(err)
	}
	cs := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"})
	if !toolNames(t, cs)["list_targets"] {
		t.Fatalf("a read tool must be mounted on the chat surface")
	}
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "list_targets"})
	if err != nil {
		t.Fatalf("call list_targets: %v", err)
	}
	if res.IsError || !strings.Contains(textContent(t, res), "Deploy broke") {
		t.Fatalf("list_targets via registry = %s", textContent(t, res))
	}
}

// AGENT-02: the developer-surface server never mounts a write tool.
func TestAgent02_DevModeRegistersNoWriteTools(t *testing.T) {
	names := toolNames(t, newTestSession(t, seedDB(t)))
	for _, n := range []string{"create_target", "create_jira_issue", "get_action"} {
		if names[n] {
			t.Errorf("dev mode exposes write/chat tool %q", n)
		}
	}
	if !names["list_jira_projects"] {
		t.Errorf("list_jira_projects is a read tool and belongs to both modes")
	}
}

// AGENT-01: a write tool called through the chat server with trust "ask"
// leaves every data table untouched and records exactly one proposal.
func TestAgent01_WriteToolCallRecordsProposalOnly(t *testing.T) {
	database := seedDB(t)
	seedGuardFixture(t, database)
	before := countRows(t, database, guardTables)
	cs := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main", ConversationID: 3, TurnID: "t9"})

	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "create_target", Arguments: map[string]any{"text": "Call Vasya", "reason": "owner asked"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", textContent(t, res))
	}
	var rc tools.Receipt
	if err := json.Unmarshal([]byte(textContent(t, res)), &rc); err != nil {
		t.Fatal(err)
	}
	if rc.Status != "pending" || !strings.Contains(rc.Message, "do not claim it is done") {
		t.Fatalf("receipt = %+v", rc)
	}
	after := countRows(t, database, guardTables)
	for _, tbl := range guardTables {
		if before[tbl] != after[tbl] {
			t.Errorf("table %s changed %d -> %d on propose", tbl, before[tbl], after[tbl])
		}
	}
	rows, _ := database.ListAgentActions(db.AgentActionFilter{ConversationID: 3})
	if len(rows) != 1 || rows[0].TurnID != "t9" || rows[0].Surface != "main" {
		t.Fatalf("agent_actions = %+v", rows)
	}
}

// AGENT-06: chat mode drops the query_only fence (the registry has to INSERT
// its proposal rows), so the read tools run there with a WRITABLE connection —
// exactly where the model also holds write tools. TestNoToolMutatesDatabase
// covers them only on the dev session, where SQLite would refuse a write
// anyway; this runs the same call list against the chat session, where nothing
// but the handlers themselves stops one.
func TestAgent06_ChatModeReadToolsDoNotWrite(t *testing.T) {
	database := seedDB(t)
	seedGuardFixture(t, database)
	actionID, err := database.InsertAgentAction(db.AgentAction{
		Tool: "create_target", ArgsJSON: `{"text":"x"}`, Reason: "r", ConversationID: 7,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The automation tables a draft's dry run would write if it wrote at all.
	tables := append(slices.Clone(guardTables),
		"automations", "automation_runs", "automation_run_steps", "automation_state", "automation_outputs")
	reg := chatRegistry(t, database)
	guardAuto, err := database.UpsertAutomationIndex(db.Automation{
		Slug: "guard-auto", Scope: "personal", Path: "/acme/guard-auto.md", Name: "Guard auto",
		TriggerKind: "manual", TriggerSpec: `{"manual":true}`, MissedPolicy: "run_once",
		Concurrency: 1, BudgetTokens: 50000, BudgetMinutes: 5, PauseTimeoutHours: 72,
		PermissionsJSON: `["llm"]`, OutputsJSON: `["inbox"]`,
		RecipeText: "---\nname: x\n---\n", ContentHash: "c-guard", ApprovalHash: "a-guard",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, ?, 'manual', 'succeeded')`, guardAuto); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(authoring.NewListAutomationRuns(authoring.Deps{DB: database})); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(authoring.NewGetAutomationRun(authoring.Deps{DB: database})); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(authoring.NewListAutomations(authoring.Deps{DB: database})); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(authoring.NewGetAutomation(authoring.Deps{DB: database})); err != nil {
		t.Fatal(err)
	}
	// Conversation 7 is the bound chat: a message and an artifact, so the
	// chat-history reads do real reads.
	for _, q := range []string{
		`INSERT INTO chat_conversations (id, created_at, updated_at) VALUES (7, 1, 1)`,
		`INSERT INTO chat_messages (id, conversation_id, role, text, created_at) VALUES (70, 7, 'assistant', 'here', 1)`,
		`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, created_at) VALUES (7, 70, 'guard-doc', 1, 'document', 'x', 1)`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, ct := range []*tools.Tool{tools.NewListSlackChannels(), tools.NewGetChatHistory(), tools.NewListChatArtifacts(), tools.NewGetChatArtifact()} {
		if err := reg.Register(ct); err != nil {
			t.Fatal(err)
		}
	}
	before := countRows(t, database, tables)
	gen := &automationstest.FakeGenerator{Replies: []string{"done"}}
	if err := reg.Register(authoring.NewDraftAutomation(authoring.Deps{
		DB:       database,
		Backends: func() automations.Backends { return automations.Backends{Generator: gen, Registry: reg} },
		Clock:    automations.RealClock{},
	})); err != nil {
		t.Fatal(err)
	}
	cs := newChatSession(t, database, reg, tools.Binding{Surface: "main", ConversationID: 7})
	// The chat connection really is writable — otherwise this guard would be
	// measuring the query_only pragma all over again instead of the handlers.
	if _, err := database.Exec(`INSERT INTO users (id, name, is_stub) VALUES ('WCHAT', 'w', 1)`); err != nil {
		t.Fatalf("the chat-mode connection must stay writable for the registry: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM users WHERE id = 'WCHAT'`); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	calls := append(readOnlyGuardCalls(),
		mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": actionID}})
	calls = append(calls, chatOnlyReadGuardCalls()...)
	for _, c := range calls {
		res, err := cs.CallTool(ctx, &c)
		if err != nil {
			t.Fatalf("call %s: %v", c.Name, err)
		}
		if res.IsError {
			t.Errorf("call %s returned an error result: %s", c.Name, textContent(t, res))
		}
		if c.Name == "draft_automation" {
			assertDraftDryRunSucceeded(t, textContent(t, res))
		}
	}
	if gen.CallCount() == 0 {
		t.Error("draft_automation never reached its dry run's llm() — the guard measured nothing")
	}

	after := countRows(t, database, tables)
	for _, tbl := range tables {
		if before[tbl] != after[tbl] {
			t.Errorf("table %s row count changed %d -> %d after read tools ran on the chat session", tbl, before[tbl], after[tbl])
		}
	}
	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	if len(rows) != 1 {
		t.Errorf("read tools wrote agent_actions rows: %d (want the 1 seeded)", len(rows))
	}
}

// targetsBinding is the binding `watchtower mcp --targets` gives its
// registry: the targets surface, no conversation, one connection id.
func targetsBinding() tools.Binding {
	return tools.Binding{Surface: tools.TargetsSurface, ContextType: "mcp_targets", ContextID: "conn-guard"}
}

// targetsRegistry is chatRegistry plus the three personal target writes, the
// registry `mcp --targets` narrows.
func targetsRegistry(t *testing.T, database *db.DB) *tools.Registry {
	t.Helper()
	reg := chatRegistry(t, database)
	for _, w := range []*tools.Tool{tools.NewCreatePersonalTargets(), tools.NewUpdatePersonalTarget(), tools.NewDeletePersonalTarget()} {
		if err := reg.Register(w); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

// newTargetsSession mirrors cmd/mcp.go's --targets wiring: a WRITABLE
// connection, the targets binding, and the server's own tool filter
// (tools.TargetsModeTool), so the session mounts the real --targets set.
func newTargetsSession(t *testing.T, database *db.DB) *mcpsdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := NewServer(database, WithRegistry(targetsRegistry(t, database), targetsBinding()), WithToolFilter(tools.TargetsModeTool))
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "v0"}, nil)
	st, ct := mcpsdk.NewInMemoryTransports()
	if _, err := srv.s.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// AGENT-06 on `watchtower mcp --targets` (spec
// 2026-12-20-personal-target-hierarchy, ask #1308): that mode drops the
// query_only fence too — its one write is recording agent_actions proposals
// — so its read tools run on a WRITABLE connection beside the personal
// target writes. The session is the real --targets set (newTargetsSession);
// the same call list as the dev guard must write nothing.
func TestAgent06_TargetsModeReadToolsDoNotWrite(t *testing.T) {
	database := seedDB(t)
	seedGuardFixture(t, database)
	actionID, err := database.InsertAgentAction(db.AgentAction{
		Tool: "update_personal_target", ArgsJSON: `{"target_id":1,"text":"x"}`, Reason: "r",
		Surface: tools.TargetsSurface, ContextType: "mcp_targets", ContextID: "conn-guard",
	})
	if err != nil {
		t.Fatal(err)
	}
	cs := newTargetsSession(t, database)
	// The session mounts exactly the --targets set: the plain read tools,
	// the three personal target writes and get_action — no chat write or
	// chat-only read of targetsRegistry.
	want := map[string]bool{"create_personal_targets": true, "update_personal_target": true, "delete_personal_target": true, "get_action": true}
	for _, rt := range append(tools.ReadTools(), tools.DependentReadTools(tools.ReadDeps{})...) {
		want[rt.Name] = true
	}
	if got := toolNames(t, cs); !maps.Equal(got, want) {
		t.Fatalf("--targets mounts %v, want exactly %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	// The connection really is writable — otherwise this guard would only
	// measure the query_only pragma again instead of the handlers.
	if _, err := database.Exec(`INSERT INTO users (id, name, is_stub) VALUES ('WTARGETS', 'w', 1)`); err != nil {
		t.Fatalf("the --targets connection must stay writable for the registry: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM users WHERE id = 'WTARGETS'`); err != nil {
		t.Fatal(err)
	}

	tables := append(slices.Clone(guardTables), "agent_actions")
	before := countRows(t, database, tables)
	ctx := context.Background()
	calls := append(readOnlyGuardCalls(),
		mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": actionID}})
	for _, c := range calls {
		res, err := cs.CallTool(ctx, &c)
		if err != nil {
			t.Fatalf("call %s: %v", c.Name, err)
		}
		if res.IsError {
			t.Errorf("call %s returned an error result: %s", c.Name, textContent(t, res))
		}
	}
	after := countRows(t, database, tables)
	for _, tbl := range tables {
		if before[tbl] != after[tbl] {
			t.Errorf("table %s row count changed %d -> %d after read tools ran on the --targets session", tbl, before[tbl], after[tbl])
		}
	}
}

// A personal target proposal stores the connection's MCP client name (the
// `initialize` clientInfo.name) as its args' "client", for the card's group
// header; the binding the server was built with carries none.
func TestAgent08_TargetsModeStoresTheInitializeClientName(t *testing.T) {
	database := seedDB(t)
	cs := newTargetsSession(t, database)
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name:      "create_personal_targets",
		Arguments: map[string]any{"items": []any{map[string]any{"text": "Hiring"}}, "reason": "grouping"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", textContent(t, res))
	}
	rows, err := database.ListAgentActions(db.AgentActionFilter{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("agent_actions = %+v, %v", rows, err)
	}
	var args struct {
		Client string `json:"client"`
	}
	if err := json.Unmarshal([]byte(rows[0].ArgsJSON), &args); err != nil {
		t.Fatal(err)
	}
	if args.Client != "test" {
		t.Fatalf("stored client = %q, want the initialize clientInfo.name %q", args.Client, "test")
	}
}

// chatOnlyReadGuardCalls are the read tools mounted on the chat surfaces but
// not on the dev surface, so they are not in readOnlyGuardCalls (shared with
// DEV-01's TestNoToolMutatesDatabase): draft_automation (Automations P3),
// with a recipe whose dry run calls llm(), a write tool, state.set and
// output.inbox — each of which must answer without a row.
func chatOnlyReadGuardCalls() []mcpsdk.CallToolParams {
	recipe := "---\nname: Guard draft\ntrigger:\n  manual: true\npermissions:\n  - llm:light\n  - tool:create_target\n" +
		"outputs: [inbox]\n---\nA guard recipe.\n\n```js\nvar s = llm(\"x\"); tool(\"create_target\", {text: \"t\"});\n" +
		"state.set(\"k\", 1); output.inbox({title: \"t\", body: s}); return 1\n```\n"
	return []mcpsdk.CallToolParams{
		{Name: "draft_automation", Arguments: map[string]any{"recipe_text": recipe}},
		// Run history reads (the guard fixture seeds the automation and its run).
		{Name: "list_automation_runs", Arguments: map[string]any{"automation": "guard-auto"}},
		{Name: "get_automation_run", Arguments: map[string]any{"run_id": 1}},
		{Name: "list_automations", Arguments: map[string]any{}},
		{Name: "get_automation", Arguments: map[string]any{"automation": "guard-auto"}},
		{Name: "list_slack_channels", Arguments: map[string]any{}},
		// The chat's own history and artifacts (bound conversation 7).
		{Name: "get_chat_history", Arguments: map[string]any{}},
		{Name: "list_chat_artifacts", Arguments: map[string]any{}},
		{Name: "get_chat_artifact", Arguments: map[string]any{"key": "guard-doc"}},
	}
}

// assertDraftDryRunSucceeded keeps the draft guard call from degenerating
// into a parse error that never reaches the dry run.
func assertDraftDryRunSucceeded(t *testing.T, text string) {
	t.Helper()
	var res struct {
		OK     bool     `json:"ok"`
		Errors []string `json:"errors"`
		DryRun *struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		} `json:"dry_run"`
	}
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatalf("draft_automation result: %v: %s", err, text)
	}
	if !res.OK || res.DryRun == nil || res.DryRun.Status != db.RunSucceeded {
		t.Fatalf("draft_automation did not dry-run the guard recipe: %s", text)
	}
}

func TestChatMode_ValidationErrorIsToolErrorWithoutRow(t *testing.T) {
	database := seedDB(t)
	cs := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"})
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "create_target", Arguments: map[string]any{"reason": "no text"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The schema layer runs ahead of the tool's own Validate, so a missing
	// required argument is reported by the schema — either way the message
	// names the argument and no row is written.
	if !res.IsError || !strings.Contains(textContent(t, res), "text") {
		t.Fatalf("expected validation error naming the missing argument, got %s", textContent(t, res))
	}
	rows, _ := database.ListAgentActions(db.AgentActionFilter{})
	if len(rows) != 0 {
		t.Fatalf("validation failure wrote %d rows", len(rows))
	}
}

// artifact_edit over the chat session: one call is one action row of its
// conversation, carried out at once, and the artifact has one version more.
func TestChatMode_ArtifactEditWritesOneRowAndOneVersion(t *testing.T) {
	database := seedDB(t)
	for _, q := range []string{
		`INSERT INTO chat_conversations (id, created_at, updated_at) VALUES (7, 1, 1)`,
		`INSERT INTO chat_messages (id, conversation_id, role, text, turn_id, created_at) VALUES (70, 7, 'assistant', 'here', 'turn-0', 1)`,
		`INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, turn_id, status, created_at)
			VALUES (71, 7, 70, 'assistant', '', 'turn-1', 'partial', 2)`,
		`UPDATE chat_conversations SET active_leaf_message_id = 71 WHERE id = 7`,
		`INSERT INTO chat_turn_leases (conversation_id, owner, owner_id, turn_id, started_at_ms, heartbeat_at_ms)
			VALUES (7, 'hub', 'h', 'turn-1', 1, 1)`,
		`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, created_at)
			VALUES (7, 70, 'plan', 1, 'document', 'due June 5', 1)`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	reg := tools.New(database)
	if err := reg.Register(tools.NewArtifactEdit()); err != nil {
		t.Fatal(err)
	}
	cs := newChatSession(t, database, reg, tools.Binding{Surface: "main", ConversationID: 7, TurnID: "turn-1"})
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: tools.ArtifactEditTool, Arguments: map[string]any{
		"key": "plan", "base_version": 1, "reason": "new date",
		"edits": []map[string]any{{"old_text": "June 5", "new_text": "June 12"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("artifact_edit: %s", textContent(t, res))
	}
	rows, err := database.ListAgentActions(db.AgentActionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "applied" || rows[0].ConversationID != 7 {
		t.Fatalf("action rows = %+v, want one applied row of conversation 7", rows)
	}
	var content string
	var versions int
	if err := database.QueryRow(`SELECT COUNT(*), (SELECT content FROM chat_artifacts WHERE artifact_key = 'plan' ORDER BY version DESC LIMIT 1)
		FROM chat_artifacts WHERE artifact_key = 'plan'`).Scan(&versions, &content); err != nil {
		t.Fatal(err)
	}
	if versions != 2 || content != "due June 12" {
		t.Fatalf("versions = %d, newest %q", versions, content)
	}
}

func TestGetAction_ReturnsRowAndNotFound(t *testing.T) {
	database := seedDB(t)
	id, _ := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x"}`, Reason: "r", Surface: "main"})
	cs := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"})
	res, _ := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
	if res.IsError || !strings.Contains(textContent(t, res), `"status": "pending"`) {
		t.Fatalf("get_action = %s", textContent(t, res))
	}
	res, _ = cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": 999}})
	if !res.IsError {
		t.Fatalf("expected not-found error")
	}
}

// TestGetAction_ScopedToBindingConversation pins the fix for get_action
// leaking existence across conversations: a session bound to conversation 3
// must get the same not-found error for a row belonging to conversation 2 as
// it would for an id that never existed, so a model that invents an id learns
// nothing about another conversation's proposal. A binding with no
// conversation (a CLI-only install, spec §12) is not a wildcard: it sees only
// conversation-less rows of its own surface (target 167).
func TestGetAction_ScopedToBindingConversation(t *testing.T) {
	database := seedDB(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x"}`, Reason: "r", ConversationID: 2})
	if err != nil {
		t.Fatal(err)
	}

	other := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main", ConversationID: 3})
	res, _ := other.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
	if !res.IsError {
		t.Fatalf("expected a not-found error for a row from a different conversation, got %s", textContent(t, res))
	}

	unbound := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"})
	res, _ = unbound.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
	if !res.IsError {
		t.Fatalf("a binding with no conversation must not see a conversation's row, got %s", textContent(t, res))
	}
	// Conversation-less rows of another surface (a reaction's, a workbench's)
	// stay hidden too; the session's own conversation-less row is visible.
	hidden := []db.AgentAction{
		{Tool: "create_target", ArgsJSON: `{"text":"x"}`, Reason: "r", Surface: "reaction", ContextType: "reaction", ContextID: "C1@1.1"},
		{Tool: "update_target", ArgsJSON: `{}`, Reason: "r", Surface: tools.WorkbenchSurface, ContextType: tools.WorkbenchContextType, ContextID: "1"},
	}
	for _, a := range hidden {
		hid, err := database.InsertAgentAction(a)
		if err != nil {
			t.Fatal(err)
		}
		res, _ = unbound.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": hid}})
		if !res.IsError {
			t.Fatalf("a binding with no conversation must not see a %s row, got %s", a.Surface, textContent(t, res))
		}
	}
	own, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x"}`, Reason: "r", Surface: "main"})
	if err != nil {
		t.Fatal(err)
	}
	res, _ = unbound.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": own}})
	if res.IsError {
		t.Fatalf("a binding with no conversation sees its own surface's conversation-less row: %s", textContent(t, res))
	}

	same := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main", ConversationID: 2})
	res, _ = same.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
	if res.IsError {
		t.Fatalf("a binding matching the row's conversation must see it: %s", textContent(t, res))
	}
}

// get_action must not echo bulky pinned args verbatim: an
// F10: eliding strings never touches a number's text — a large integer id
// and a decimal with a trailing zero come back byte-exact — and input that
// is not exactly one JSON value passes through untouched.
func TestElideLargeStringsKeepsNumbersExact(t *testing.T) {
	big := strings.Repeat("x", maxViewStringBytes+1)
	got := string(elideLargeStrings(`{"id":12345678901234567890,"ratio":1.50,"neg":-0.000100,"s":"` + big + `"}`))
	for _, want := range []string{`"id":12345678901234567890`, `"ratio":1.50`, `"neg":-0.000100`, "[elided: "} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q missing from %.200s", want, got)
		}
	}
	for _, raw := range []string{`{"a":1} {"b":2}`, `not json`, `{"a":`} {
		if got := string(elideLargeStrings(raw)); got != raw {
			t.Fatalf("%q must pass through, got %q", raw, got)
		}
	}
}

// edit_confluence_page row carries up to 4 MiB of storage XHTML, which would
// blow the chat context on "did my edit go through?". Every long string is
// cut in the view; the stored row is unchanged.
func TestGetAction_ElidesLargeArgStrings(t *testing.T) {
	database := seedDB(t)
	storage := "<p>" + strings.Repeat("ж", 100_000) + "</p>"
	before := strings.Repeat("b", 3000)
	args, err := json.Marshal(map[string]any{"page_id": "98765", "base_version": 7, "new_storage": storage,
		"changes": []any{map[string]any{"kind": "replace_text", "before": before, "after": "short"}}})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := database.InsertAgentAction(db.AgentAction{Tool: "edit_confluence_page", ArgsJSON: string(args), Reason: "r", Surface: "main"})
	cs := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"})
	res, _ := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
	text := textContent(t, res)
	if res.IsError || len(text) > 10_000 {
		t.Fatalf("get_action returned %d bytes (error=%v)", len(text), res.IsError)
	}
	var view struct {
		Args struct {
			PageID      string `json:"page_id"`
			NewStorage  string `json:"new_storage"`
			BaseVersion int    `json:"base_version"`
			Changes     []struct {
				Before, After string
			} `json:"changes"`
		} `json:"args"`
	}
	if err := json.Unmarshal([]byte(text), &view); err != nil {
		t.Fatal(err)
	}
	a := view.Args
	if a.PageID != "98765" || a.BaseVersion != 7 || a.Changes[0].After != "short" {
		t.Fatalf("small args must pass through unchanged: %+v", a)
	}
	wantTail := fmt.Sprintf("… [elided: %d bytes]", len(storage))
	if !strings.HasSuffix(a.NewStorage, wantTail) || !strings.HasPrefix(a.NewStorage, "<p>жж") {
		t.Fatalf("new_storage not elided: %.80q…", a.NewStorage)
	}
	if !strings.HasSuffix(a.Changes[0].Before, "… [elided: 3000 bytes]") {
		t.Fatalf("a long change is capped too: %.80q", a.Changes[0].Before)
	}
	row, _ := database.GetAgentAction(id)
	if row.ArgsJSON != string(args) {
		t.Fatal("the stored row must stay untouched")
	}
}

// newHookedSession is newChatSession with the server options of an
// automation agent()'s server (WithToolFilter, WithCallGate, WithResultCheck).
func newHookedSession(t *testing.T, database *db.DB, reg *tools.Registry, binding tools.Binding, opts ...ServerOption) *mcpsdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := NewServer(database, append([]ServerOption{WithRegistry(reg, binding)}, opts...)...)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "v0"}, nil)
	st, ct := mcpsdk.NewInMemoryTransports()
	if _, err := srv.s.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func countActions(t *testing.T, database *db.DB) int {
	t.Helper()
	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestChatMode_ToolFilterUnmountsTools(t *testing.T) {
	database := seedDB(t)
	keep := map[string]bool{"create_target": true, "list_targets": true}
	cs := newHookedSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"},
		WithToolFilter(func(tool *tools.Tool) bool { return keep[tool.Name] }))
	names := toolNames(t, cs)
	want := map[string]bool{"create_target": true, "list_targets": true, "get_action": true}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "create_jira_issue", Arguments: map[string]any{}})
	if err == nil && !res.IsError {
		t.Fatalf("an unmounted tool must not be callable, got %s", textContent(t, res))
	}
	if n := countActions(t, database); n != 0 {
		t.Fatalf("agent_actions rows = %d, want 0", n)
	}
}

func TestChatMode_CallGateRunsBeforeDispatch(t *testing.T) {
	database := seedDB(t)
	var gated []string
	gate := func(_ context.Context, tool *tools.Tool, args json.RawMessage) (json.RawMessage, error) {
		gated = append(gated, tool.Name)
		if tool.Name == "create_target" {
			return nil, fmt.Errorf("PermissionDenied: needs targets:write")
		}
		return json.RawMessage(`{"limit":1}`), nil
	}
	cs := newHookedSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"}, WithCallGate(gate))

	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "create_target",
		Arguments: map[string]any{"text": "x", "reason": "r"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(textContent(t, res), "PermissionDenied: needs targets:write") {
		t.Fatalf("a refused call is the gate's error result, got %s", textContent(t, res))
	}
	if n := countActions(t, database); n != 0 {
		t.Fatalf("a refused write records no row, got %d", n)
	}
	// The gate's args are the ones dispatched: an invalid body passes because
	// the gate replaced it.
	res, err = cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "list_targets",
		Arguments: map[string]any{"no_such_arg": true}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("the gated args dispatch, got %s", textContent(t, res))
	}
	if fmt.Sprint(gated) != "[create_target list_targets]" {
		t.Fatalf("gate calls = %v", gated)
	}
}

func TestChatMode_ResultCheckReplacesResult(t *testing.T) {
	database := seedDB(t)
	cs := newHookedSession(t, database, chatRegistry(t, database), tools.Binding{Surface: "main"},
		WithResultCheck(func(result []byte) error {
			return fmt.Errorf("ResultTooLarge: the result is %d bytes", len(result))
		}))
	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "list_targets", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(textContent(t, res), "ResultTooLarge") {
		t.Fatalf("the result check's error replaces the result, got %s", textContent(t, res))
	}
}

// An automation agent()'s session sees only its own run's rows — not another
// run's, nor its workbench's (the binding of a workbench automation carries
// the workbench too).
func TestGetAction_ScopedToAutomationRun(t *testing.T) {
	database := seedDB(t)
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wb, err := database.CreateWorkbench("acme", folder)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(a db.AgentAction) int64 {
		t.Helper()
		a.Tool, a.ArgsJSON, a.Reason = "create_target", `{"text":"x"}`, "r"
		id, err := database.InsertAgentAction(a)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	own := insert(db.AgentAction{Surface: tools.AutomationSurface, ContextType: tools.AutomationContextType, ContextID: "7"})
	otherRun := insert(db.AgentAction{Surface: tools.AutomationSurface, ContextType: tools.AutomationContextType, ContextID: "8"})
	workbench := insert(db.AgentAction{Surface: tools.WorkbenchSurface, ContextType: tools.WorkbenchContextType,
		ContextID: fmt.Sprint(wb)})
	plain := insert(db.AgentAction{Surface: tools.AutomationSurface})

	cs := newChatSession(t, database, chatRegistry(t, database), tools.Binding{Surface: tools.AutomationSurface,
		ContextType: tools.AutomationContextType, ContextID: "7", AutomationRunID: 7, WorkbenchID: wb, AutomationAgent: true})
	for _, id := range []int64{otherRun, workbench, plain} {
		res, _ := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": id}})
		if !res.IsError {
			t.Fatalf("row #%d must be hidden from run 7's session, got %s", id, textContent(t, res))
		}
	}
	res, _ := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_action", Arguments: map[string]any{"id": own}})
	if res.IsError {
		t.Fatalf("run 7's session sees its own row: %s", textContent(t, res))
	}
}

// A read tool's call knows the client's own id of it (Claude Code's
// "claudecode/toolUseId"), the call's alone; one without it, or with
// something else there, has none.
func TestReadToolHandler_PassesTheCallsID(t *testing.T) {
	database := db.OpenTestDB(t)
	reg := tools.New(database)
	var got []string
	if err := reg.Register(&tools.Tool{
		Name: "who", Description: "d", InputSchema: &jsonschema.Schema{Type: "object"},
		Access: tools.AccessRead, Surfaces: []string{"main"},
		Execute: func(_ context.Context, _ *db.DB, call tools.Call) (any, error) {
			got = append(got, call.Binding.ToolUseID)
			return "ok", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	cs := newChatSession(t, database, reg, tools.Binding{Surface: "main"})
	for _, meta := range []mcpsdk.Meta{
		{"claudecode/toolUseId": "toolu_1"}, {"claudecode/toolUseId": "toolu_2"}, nil, {"claudecode/toolUseId": 7},
	} {
		res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Meta: meta, Name: "who", Arguments: map[string]any{}})
		if err != nil || res.IsError {
			t.Fatalf("calling with %v: %v %+v", meta, err, res)
		}
	}
	if want := []string{"toolu_1", "toolu_2", "", ""}; !slices.Equal(got, want) {
		t.Fatalf("ids = %q, want %q", got, want)
	}
}
