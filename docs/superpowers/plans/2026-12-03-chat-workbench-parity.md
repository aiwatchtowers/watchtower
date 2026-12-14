# Chats with Workbench Parity Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every in-app chat gets the workbench's Watchtower tools, Claude Code built-ins behind an Allow / Allow always / Deny card, and Quick Connections.

**Architecture:** Three layers change independently. Layer 2: the tool registry's surface lists and a binding-aware `ListFor`. Layer 1: one chat built-in set plus the existing claude.ai permission gate, generalised to every Claude chat run, with a new `builtin_tool_call` card and `chat_tool_rules` table. Placement: a per-chat cwd and the CHAT-05 sandbox around every Claude chat child.

**Tech Stack:** Go 1.26 (`internal/tools`, `internal/chat`, `internal/ai`, `cmd`), SQLite via goose migrations, SwiftUI (`WatchtowerDesktop`, `WatchtowerChat` ChatUI/ChatWire, `WatchtowerMobile`).

**Spec:** `docs/superpowers/specs/2026-12-03-chat-workbench-parity-design.md` (approved, ask #2078). Mockups: `docs/design/mockups/chat-workbench-parity/README.md`.

## Global Constraints

- Owner decisions D1–D7 and P1–P5 of the spec are fixed; do not reopen them.
- Branch per task off the umbrella `feature/chat-workbench-parity`; merge into the umbrella locally (`git merge`), no GitHub PR per task. One PR umbrella → main at the end.
- Branch on provider capabilities (`providers.CapsOf(id)` / Swift `ProviderCapabilities`), never on provider names (LLMTRANSPORT-01).
- Chat writes are never `DirectApply`; `TestMCPChatOptions_NoChatSurfaceBindsDirectApply` stays green unchanged.
- External Watchtower writes never auto-execute (AGENT-03 unchanged).
- Codex chats keep today's codex flags (`sandbox_mode=read-only`, `approval_policy=never`, `shell_tool` off). A codex code question gets no chat tool mode and no Quick Connections.
- Ollama (runtime B): layer 2 only, no built-ins.
- Setup assistant stays `.draftOnly`.
- Approval timeout for a held built-in call: 15 min (`chat.GateApprovalTimeout`).
- Every relaxed guard gets a history line in its `docs/inventory/*.md` file naming asks #2068, #2069, #2078; never rename a `Test<Module>NN_` guard.
- Inner loop only per task (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make kit-test`/`make interface-test` when touched, `make lint-diff`, `make lint-swift` for Swift). Full gate once per phase by the controller.
- Repo docs in English; no live-install data in fixtures (`acme`, `example.com`).

## Review Focus

1. **A Bash command naming a gate-denied secret path through a relative path or `~` spelling** (`cat ../../.config/watchtower/config.yaml`, `cat ~/.claude.json`): the card must still mark it as touching credentials and offer no Allow always. Test in Task 6: `TestBashCard_SecretPathSpellingsMarked`.
2. **A Read whose path is a symlink inside the chat folder pointing outside it** (`chat-work/1/link -> ~/.ssh`): path scope resolves symlinks before deciding; outside → card, a secret → deny. Test in Task 6: `TestReadScope_SymlinkOutOfFolderIsCard`.
3. **Two chats of the same workbench editing the same file while a terminal session also edits it:** no crash, no lock; nothing reverts. No test (spec: last write wins), named in the docs (Task 12).
4. **Provider switched from Claude to codex mid-chat while a card is pending:** the pending row expires with the Claude child (orphan sweep); the next codex turn sends no built-ins. Test in Task 7: `TestGate_ProviderSwitchExpiresPendingCard`.
5. **The owner presses Allow always on a phone without the `permissions` grant:** refused like Approve ("Approve on the Mac"), no rule row written. Test in Task 10: `TestChatActionAnswer_AlwaysNeedsPermissionsGrant`.

---

## Phase A — Watchtower tools (layer 2)

### Task 1: One chat tool set across chat surfaces

**Files:**
- Modify: `internal/tools/surfaces.go` (add `AllChatSurfaces`), `internal/tools/registry.go:397-413` (drop `namedOnlySurface`), every tool file whose `Surfaces` lists `"main"` (find with `grep -rln '"main"' internal/tools internal/inboxtune internal/tuning --include='*.go'`), `internal/tools/registry.go:499` (`TrustSurfaces`: `inbox_tuning` takes trust for a tool that is not one of its own Inbox tools)
- Test: `internal/tools/surfaces_test.go`, `cmd/actions_registry_test.go`, `cmd/inbox_tuning_surface_test.go`, `internal/chat/actions_contract_pin_test.go` + fixtures `internal/chat/testdata/actions_contract_{automation_editor,inbox_tuning,target}.txt`, Swift `WatchtowerDesktop/Tests/Core/AgentToolsContractTests.swift`

**Interfaces:**
- Produces: `func AllChatSurfaces() []string` → `{"main","target","automation_editor","inbox_tuning"}` (same order as `ChatSurfaces()`; `ChatSurfaces` stays, `chat_surfaces.txt` unchanged). `var inboxTuningOwnTools []string` (the 9 named-only tools) consulted by `TrustSurfaces`.

- [ ] **Step 1: Failing tests.** Rewrite `TestAutomationEditorSurface_MountsOnlyDraftSaveAndReads` as `TestAutomationEditorSurface_MountsMainSetPlusDraftSave`: `names("automation_editor") ⊇ names("main")` and contains `draft_automation`, `save_automation`. Rewrite `TestBuildToolRegistry_InboxTuningSurfaceTools` as `…_MainSetPlusInboxTools`: `names("inbox_tuning") ⊇ names("main") ∪ inboxTuningOwnTools`. Add `TestTrustSurfaces_InboxTuningOnlyForMainTools`: `TrustSurfaces(create_target)` contains `inbox_tuning`; `TrustSurfaces(propose_inbox_route)` does not. Add `TestTargetSurface_HasMainSet`.
- [ ] **Step 2:** `go test ./internal/tools ./cmd -run 'Surface|TrustSurfaces|InboxTuning'` → FAIL.
- [ ] **Step 3:** Implement: each tool that named `"main"` uses `tools.AllChatSurfaces()` (plus its own extra surfaces); `visibleOn` loses the named-only branch.
- [ ] **Step 4:** Regenerate the actions-contract fixtures (the pin test's `-update`), replace `TestActionsContract_AutomationEditorNamesOnlyDraftAndSave` with `…AutomationEditorNamesMainWritesAndDraftSave`, update the Swift contract test expectations. `go test ./internal/tools ./internal/chat ./cmd -run 'Surface|Contract|InboxTuning|Registry'` → PASS; `make test-swift FILTER=AgentToolsContractTests` → PASS.
- [ ] **Step 5:** Inventory: AGENT-04 history line (automation_editor / inbox_tuning widened, asks #2068/#2078). Commit `feat(tools): one tool set on every chat surface (#2595)`.

### Task 2: Workbench tools in chats, bound or by argument

**Depends on:** Task 1.

**Files:**
- Modify: `internal/tools/workbenches.go` (`workbenchSurfaces` = `WorkbenchSurface` + `AllChatSurfaces()`), `internal/tools/workbench_scope.go` (`workbenchOf`), `internal/tools/registry.go` (`ListFor`), `cmd/mcp.go` (`mcpChatBinding`: resolve workbench), `cmd/ai_session.go:229` (`sessionToolBinding`), `internal/agentloop/client.go:362` (use `ListFor`)
- Create: `internal/tools/list_workbenches.go`, `internal/tools/chat_workbench.go` (`ResolveChatWorkbench`)
- Test: `internal/tools/registry_workbench_test.go`, `internal/tools/chat_workbench_test.go`, `cmd/mcp_test.go`

**Interfaces:**
- Produces:
  - `func (r *Registry) ListFor(b Binding) []*Tool` — `List(b.Surface)` minus workbench-only tools when `b.Surface != WorkbenchSurface && b.WorkbenchID == 0 && !t.AcceptsWorkbenchArg`. MCP `tools/list` and agentloop call it.
  - `Tool.AcceptsWorkbenchArg bool` — set on every workbench tool; its schema gains optional `workbench_id` (integer).
  - `func ResolveChatWorkbench(ctx context.Context, d *db.DB, contextType, contextID string, hint int64) (int64, error)` — `target` → `targets.project_id`; `automation` → `automations.project_id`; `spec_review_thread`/`review_reviewer`/`ask_explain` → the ask's `project_id`; the "New automation" draft context → `hint` (the workbench its prompt names) when that workbench exists; else 0. A missing row → 0, nil.
  - CLI flag `--chat-workbench N` on `ai query`/`ai session`/`mcp --chat` (the `hint`); Swift `ChatToolMode.workbenchID: Int64?` emits it, set only by `AutomationEditorChatSurface.newSpec` from its `NewWorkbench`.
  - `TrustSurfaces(t)` returns every chat surface in `t.Surfaces` for a workbench write tool (never `project`): the owner can set, e.g., `update_target` to execute on `main`.
  - `workbenchOf(b Binding, args json.RawMessage) (int64, error)` — bound: args id absent or equal → `b.WorkbenchID`, different → `*ValidationError` "this chat works on workbench N"; unbound: args id required → `*ValidationError` "name the workbench: call list_workbenches"; the id must exist.
  - Read tool `list_workbenches` (AccessRead, Surfaces `AllChatSurfaces()`): `[{id, name, home_folder}]`.
  - `Normalize` on workbench write tools pins the resolved `workbench_id` into the stored args.
- Consumes: Task 1's `AllChatSurfaces()`.

- [ ] **Step 1: Failing tests.** `TestChatWorkbench_ResolvesTargetAutomationAndAsk` (seed one target with `project_id=3`, automation with 3, ask with 3 → 3 each; `main` → 0; automation with 0 → 0). `TestListFor_UnboundChatOffersWorkbenchToolsWithArg` (main binding, WorkbenchID 0 → `update_target`'s schema has `workbench_id`). `TestWorkbenchTool_UnboundChatScopesWorkbenchID` (unbound propose `update_target` without id → ValidationError text above; with deleted id → "workbench 9 no longer exists"; with a live id → pending row whose stored args carry it). `TestWorkbenchTool_BoundChatRejectsOtherWorkbench`. `TestChatBinding_DeletedWorkbenchFallsBack` (target whose workbench row is deleted → binding WorkbenchID 0). `TestWorkbenchTool_ApplyRechecksWorkbench` (approve an unbound `update_target` proposal, delete the workbench, `Apply` → failed with "workbench 9 no longer exists"). `TestChatWorkbench_NewAutomationHint` (hint 3 existing → 3; hint 99 missing → 0). `TestTrustSurfaces_WorkbenchToolsOnChatSurfaces` (`update_target` → `main`,`target`,`automation_editor`,`inbox_tuning`; never `project`). Swift `AutomationEditorChatSurfaceTests.testNewAutomationWithWorkbenchSendsChatWorkbench`. `TestMCPChatOptions_NoChatSurfaceBindsDirectApply` stays as is.
- [ ] **Step 2:** `go test ./internal/tools ./cmd -run 'ChatWorkbench|ListFor|WorkbenchTool|ChatBinding|MCPChat'` → FAIL.
- [ ] **Step 3:** Implement the interfaces above; `mcpChatBinding` and `sessionToolBinding` call `ResolveChatWorkbench` once per process start and per turn (the turn file already re-reads per turn in `ai session`).
- [ ] **Step 4:** Same command → PASS; `go test ./internal/agentloop` → PASS.
- [ ] **Step 5:** Inventory DEV-06 note (workbench tools now also on chat surfaces, never DirectApply). Commit `feat(tools): workbench tools in chats (#2595)`.

### Task 3: Former draft-only chats get the chat tool mode

**Depends on:** Task 1.

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Chat/Embedded/ChatSurfaceSpec.swift:208-246` (new case), `…/ChatSurfaces/{IdeaChatSurface,TrackChatSurface,MeetingChatSurface,AskExplainSurface,SpecReviewThreadSurface,CodeQuestionSurface}.swift`, `WatchtowerCore/Services/Review/ReviewerSurface.swift:184`, `EmbeddedChatEngine` (pass the turn's provider to `toolMode`), `internal/providers/caps/caps.go` (`ChatGate`), `WatchtowerCore/Models/ProviderCapabilities.swift` (`chatGate` / `chat_gate`), `cmd/ai.go` (read-folder + `--tools chat` check)
- Test: the Swift surface tests listed in the spec's guard table, `Tests/Core/ChatSurfaceSpecTests.swift`, `cmd/ai_read_folder_test.go`, `internal/providers/capabilities_test.go`

**Interfaces:**
- Produces:
  - Go `caps.Capabilities.ChatGate bool \`json:"chat_gate"\`` — true for `claude` only.
  - Swift `ToolAccess.actionsIfChatGate(surface: String)`; `func toolMode(key: EmbeddedChatKey, turnID: String, provider: String) -> ChatToolMode?` (all cases take `provider`; only the new case reads it via `ProviderCapabilities.of(provider).chatGate`). `readsChatHistory` for the new case = same as `.actions`.
- Consumes: Task 1 (main set on every surface).

- [ ] **Step 1: Failing tests.** Swift: `IdeaChatSurfaceTests`, `TrackChatSkillsPromptTests`, `MeetingChatSurfaceTests`, `AskExplainSurfaceTests`, `SpecReviewThreadSurfaceTests`, `ReviewerSurfaceTests` assert `.actions(surface: "main")`; `CodeQuestionSurfaceTests` asserts `.actionsIfChatGate(surface: "main")` plus `testClaudeTurnSendsMainToolModeWithReadFolder`, `testCodexTurnSendsReadFolderWithoutToolMode`, `testSwitchingProviderMidChatSwitchesToolModeNextTurn`; `ChatSurfaceSpecTests.testActionsIfChatGateFollowsTheTurnsProvider`. Go: `TestAIQueryReadFolder_CodexRefusesToolsChat` (codex + `--read-folder` + `--tools chat` → error), `TestAIQueryReadFolder_ClaudeAcceptsToolsChat`, `TestCaps_ChatGateOnlyClaude`.
- [ ] **Step 2:** `go test ./cmd ./internal/providers -run 'ReadFolder|ChatGate'` and `make test-swift FILTER='ChatSurfaceSpecTests|CodeQuestionSurfaceTests|IdeaChatSurfaceTests|MeetingChatSurfaceTests|AskExplainSurfaceTests|SpecReviewThreadSurfaceTests|ReviewerSurfaceTests|TrackChatSkillsPromptTests'` → FAIL.
- [ ] **Step 3:** Implement. Ollama turns of the former draft-only chats send the tool mode too (runtime B serves layer 2).
- [ ] **Step 4:** Same commands → PASS; `make lint-swift`; `make gen-interface-check` if `ProviderCapabilities` is generated (run `make gen-interface` if it fails).
- [ ] **Step 5:** Inventory AGENT-04 rewritten: draft-only = Setup assistant; history line (asks #2068/#2078). Commit `feat(chat): draft-only chats get the chat tool mode (#2595)`.

### Task 4: Quick Connections on every chat surface

**Depends on:** none.

**Files:**
- Modify: `cmd/generator.go:291-300` (`quickConnectionsOn` → true for every `tools.KnownChatSurface`), `cmd/transport_wiring.go:186-205` (comment + editor branch), `internal/codex` mount untouched except the editor skip if any
- Test: `cmd/generator_wiring_test.go`, `cmd/ai_runtime_b_test.go`, `cmd/inbox_tuning_surface_test.go:77`, `cmd/generator_test.go` (reserve)

**Interfaces:** none new.

- [ ] **Step 1: Failing tests.** `TestNewQueryClientSkipsExternalConnectionsOnAutomationEditor` → `TestNewQueryClientMountsExternalConnectionsOnEveryChatSurface` (table over `tools.ChatSurfaces()`); `TestAIQuery_RuntimeBMountsQuickConnectionsExceptEditor` → `…OnEveryChatSurface`; `cmd/inbox_tuning_surface_test.go` `TestAIQuery_RuntimeBRefusesInboxTuning` loses its last line (`assert.False(quickConnectionsOn(…))`), the refusal stays. New `TestQueryReserveCapable_EveryChatSurfaceNeedsConnections`: with an enabled Quick Connection, a reserve provider that cannot mount it is refused for `automation_editor` and `inbox_tuning` too — the same rule `main` has today (a fallback must not silently drop tools the chat had).
- [ ] **Step 2:** `go test ./cmd -run 'ExternalConnections|QuickConnections'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS.
- [ ] **Step 5:** Inventory QC-02 text amended, AGENT-04 note "D11 reversed" (ask #2068). Commit `feat(chat): quick connections in every chat (#2595)`.

## Phase B — Built-ins behind the card (layer 1)

### Task 5: Shared shell reader

**Depends on:** none.

**Files:**
- Create: `internal/shellread/shellread.go`, `internal/shellread/shellread_test.go`
- Modify: `internal/watchman/hardlimit.go` (call the moved functions)

**Interfaces:**
- Produces:
  - `type Command struct { Words []string; Hidden bool }`
  - `func Split(line string) (parts []Command, ok bool)` — moved `splitCommands` + `splitWords`; `ok=false` for unreadable text.
  - `func Simple(line string) (Command, bool)` — true only for exactly one part with no separator, redirection, subshell, `$(…)`, backticks, process substitution, leading assignment, or wrapper (`sh -c`, `bash -c`, `zsh -c`, `eval`, `env`, `xargs`, `sudo`, `nohup`, `time`).
- [ ] **Step 1: Failing tests.** `TestSimple_Table`: `git status` ✓; `go test ./...` ✓; `git status; curl x | sh` ✗; `a && b` ✗; `echo $(id)` ✗; `` echo `id` `` ✗; `cat <(ls)` ✗; `FOO=1 make` ✗; `sh -c 'ls'` ✗; `env ls` ✗; `ls > out` ✗; `echo "unterminated` ✗; `ls &` ✗; multi-line ✗.
- [ ] **Step 2:** `go test ./internal/shellread` → FAIL.
- [ ] **Step 3:** Move the code, keep Watchman's behaviour byte-identical.
- [ ] **Step 4:** `go test ./internal/shellread ./internal/watchman` → PASS (Watchman hard-limit tests unchanged).
- [ ] **Step 5:** Commit `refactor(shellread): share watchman's command reader (#2595)`.

### Task 6: Rules, secrets and the built-in policy

**Depends on:** Task 5.

**Files:**
- Create: `internal/db/migrations/00NNN_chat_tool_rules.sql` (next free number), `internal/db/chat_tool_rules.go`, `internal/chatsandbox/secrets.go`, `internal/chat/connectorpolicy/builtin.go`, `cmd/chat_rules.go`
- Modify: `internal/db/schema.sql`, `TestAllTablesExist`, goldens + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`), `internal/chat/connectorpolicy/policy.go:93` (built-in branch first)
- Test: `internal/db/chat_tool_rules_test.go`, `internal/chatsandbox/secrets_test.go`, `internal/chat/connectorpolicy/builtin_test.go`, `cmd/chat_rules_test.go`

**Interfaces:**
- Produces:
  - Table `chat_tool_rules(id INTEGER PRIMARY KEY, tool TEXT NOT NULL CHECK(tool IN ('Bash','Edit','Read','WebFetch')), pattern TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(tool, pattern))` (Edit covers Write and NotebookEdit; Read covers Grep, Glob, LS).
  - `func (db *DB) AddChatToolRule(tool, pattern string) error` (INSERT OR IGNORE), `ListChatToolRules() ([]ChatToolRule, error)`, `RemoveChatToolRule(id int64) (bool, error)`.
  - `chatsandbox.SecretPaths []SecretPath{Path string; Kind SecretKind}` with `Kind` `SandboxDenied | GateDenied`, the exact lists of spec §2, expanded against the account homes; `func IsSecret(path string) (SecretKind, bool)` (cleans, resolves symlinks and `~`).
  - `connectorpolicy.BuiltinContext{ Cwd string; OwnWorkDir string /* chat-work/<id> or "" */; WorkbenchFolder string; Rules []db.ChatToolRule }` on `Policy` as `Builtin *BuiltinContext` (nil = today's claude.ai-only behaviour).
  - `func (p Policy) decideBuiltin(c Call) Decision` returning `Decision{Verdict, Reason, AlwaysKey string, AlwaysLabel string, TouchesCredentials bool}` — add the three fields to `Decision`. `AlwaysKey` = `"<tool>\x00<pattern>"`, empty when no Allow always is offered.
  - Rule patterns: Bash → `shellread.Simple` then program+subcommand for `{git,go,gh,npm,pnpm,yarn,cargo,swift,make,docker,kubectl,brew,xcodebuild,watchtower}`, else program; Edit → `WorkbenchFolder`; Read → parent dir / search root, none for `/`, home, `/<x>`, `~/Documents`, `~/Desktop`, `~/Downloads`; WebFetch → URL host.
  - Labels (exact copy, mockups): `Allow always “git log”`, `Allow any “curl” command always`, `Allow edits in <folder name> always`, `Allow reads in <path> always`, `Allow <host> always`.
  - CLI `watchtower chat-rules list --json` / `chat-rules remove <id>`.
- [ ] **Step 1: Failing tests.** `TestChatToolRules_AddIsIdempotent`, `TestChatToolRules_Remove`; `TestSecrets_Kinds` (each spec path → its kind); `TestBashRule_CompoundNeverMatches` (rule `git status`; `git status; curl x|sh` → Ask, no AlwaysKey); `TestBashCard_SecretPathSpellingsMarked` (Review Focus 1); `TestReadScope_SymlinkOutOfFolderIsCard` (Review Focus 2); `TestGate_SecretPathsNeverAllowed` (Read `~/.config/watchtower/config.yaml` → Deny; Edit `~/.claude.json` → Deny, even with a matching rule); `TestBuiltin_NoCardSet` (ToolSearch/WebSearch/TodoWrite/Agent/Skill → Allow; Read inside cwd → Allow; Write inside OwnWorkDir → Allow); `TestBuiltin_NoAlwaysForHomeRoots`; `TestBuiltin_UnknownToolDenied` (`AskUserQuestion` → Deny); `TestChatRulesCLI_ListRemoveJSON`.
- [ ] **Step 2:** `go test ./internal/db ./internal/chatsandbox ./internal/chat/connectorpolicy ./cmd -run 'ChatToolRules|Secrets|BashRule|BashCard|ReadScope|GateSecret|Builtin|ChatRulesCLI'` → FAIL.
- [ ] **Step 3:** Migration (plain SQL, no rebuild), then the rest.
- [ ] **Step 4:** Same → PASS; `go test ./internal/db -run 'TestSchemaGolden|TestDesktopTestSchema|TestAllTablesExist'` → PASS.
- [ ] **Step 5:** Commit `feat(chat): built-in policy, secrets and allow-always rules (#2595)`.

### Task 7: The gate on every Claude chat run + `builtin_tool_call`

**Depends on:** Task 6.

**Files:**
- Create: `internal/tools/builtin_tool_call.go` (twin of `claude_ai_connector_call.go`)
- Modify: `internal/ai/client.go:562-642` (chat built-in set and lists), `internal/chat/gate.go` (gate opts: `Builtin *connectorpolicy.BuiltinContext`; on Ask with a built-in, `ProposeBuiltinCall`), `internal/chat/claude_backend.go:329-367` (always `--permission-prompt-tool stdio`; `--strict-mcp-config` kept outside claude.ai mode), `cmd/ai_session_gate.go` (gate built for every Claude session, not only claude.ai), `cmd/ai.go` + `cmd/generator.go` (one-shot chat run → `SetStreamJSONInput(true)` with `OnControl` → the gate), `cmd/actions.go` (`approve --always`)
- Test: `internal/ai/builtin_tools_test.go`, `internal/ai/read_folder_test.go`, `internal/chat/gate_test.go`, `internal/chat/claude_backend_test.go`, `cmd/ai_session_gate_test.go`, `cmd/ai_session_test.go`, `internal/tools/builtin_tool_call_test.go`, `cmd/actions_test.go`

**Interfaces:**
- Produces:
  - `const ChatBuiltinTools = "ToolSearch,Bash,BashOutput,KillShell,Read,Grep,Glob,LS,Edit,Write,NotebookEdit,WebFetch,WebSearch,TodoWrite,Agent,Skill"`; `SessionBuiltinTools` = same; `ClaudeAISessionBuiltinTools` = + Artifact; `chatPreAllowed = "ToolSearch,WebSearch,TodoWrite,Agent,Skill"`; deny list = snapshot minus the chat set.
  - Tool `builtin_tool_call`: AccessWrite, External, AppliedBySession, NoRetry, Surfaces `AllChatSurfaces()`; args `{tool, input, cwd, turn_id, always_key, always_label, touches_credentials}`.
  - `ActionSink.ProposeBuiltinCall(ctx, BuiltinCall) (int64, error)`; `BuiltinCall{TurnID, Tool string; Input json.RawMessage; Cwd, AlwaysKey, AlwaysLabel string; TouchesCredentials bool}`.
  - `watchtower actions approve <id> --always`: on a `builtin_tool_call` row with a non-empty `always_key`, writes the rule then approves; a rule write failure still approves and prints `rule not saved: <err>` (exit 0).
  - Gate on Allow-by-rule: no row, continues the call.
  - `const chatBuiltinsOn = false` in `internal/ai/client.go`: while false, chat runs keep today's built-in set and the gate only serves claude.ai mode as today; Task 8 flips it in the same commit that adds the cwd and the sandbox, so the umbrella never has built-ins outside the sandbox. Task 7's tests set it through a test hook (`ai.SetChatBuiltinsForTest(t, true)`).
  - Orphan sweeps: `ActionSink.ExpireOrphans` (`internal/chat/gate.go:241`) also expires the conversation's pending/approved/executing `builtin_tool_call` rows; it runs at every gate start — the warm session's first spawn (`internal/chatengine`, daemon) and every one-shot chat run (`cmd/ai.go`, Mac-spawned). An `executing` row becomes `failed: interrupted`.
  - `approve --always` stores the rule outcome on the row: `result_json = {"rule": "saved"}` or `{"rule_error": "<err>"}`; Task 10's card reads it. `Registry.FinishSessionCall` (`internal/tools/registry_session.go:96`) **merges** for a `builtin_tool_call` row: it reads the row's current `result_json` and keeps its `rule`/`rule_error` keys next to the call's own result (`{"rule_error": …, "result": <call result>}`), in the same conditional UPDATE, so the session finishing the call never erases the rule outcome.
  - `--allowedTools` never names a gated tool (`Bash`, `BashOutput`, `KillShell`, `Edit`, `Write`, `NotebookEdit`, `WebFetch`, `Read`, `Grep`, `Glob`, `LS`), so a sub-agent's or skill's call of one reaches `can_use_tool` like the parent's.
- Consumes: Task 6's `decideBuiltin`, rules DB API.

- [ ] **Step 1: Failing tests.** Rewrite `TestChatBuiltins_OnlyApprovedNamesExposed` (approved map = the chat set; WebFetch allowed now), `TestChatClaudeAI_OneShotKeepsStrictMCPConfig` → `…OneShotHasGateAndStrictMCPConfig`, `TestBuildArgs_ToolsAllowlist`, the four read-folder tests (read-folder = chat set + cwd), `TestClaudeSessionOptions_ClaudeAIModeWiring` (new `AllowedTools`). New: `TestBuiltinGate_TimeoutDenies`, `TestBuiltinCall_OrphanExpiredAtStart`, `TestBuiltinCall_DaemonRestartExpiresPending`, `TestBuiltinCall_InterruptedNeverRetried`, `TestAllowAlways_RuleWriteFailureStillAllowsOnce`, `TestGate_RuleMatchSkipsCard`, `TestGate_ProviderSwitchExpiresPendingCard` (Review Focus 4), `TestOneShotChatRun_RoutesCanUseToolToGate` (stub CLI emits `can_use_tool` for Bash → one pending `builtin_tool_call` row). `TestAllowedTools_NeverPreAllowsGatedTools` (every chat run's `--allowedTools` against the gated list). `TestChatGate_LiveSubagentBashReachesGate` (live, `WATCHTOWER_LIVE_CLI=1` like `TestChatBuiltins_LiveCLI`: the real CLI asked to run `echo hi` through an Agent sub-agent produces a `can_use_tool` for Bash). `TestActionsApproveAlways_RuleErrorOnRow` (rule insert fails → row approved, `result_json.rule_error` set). `TestBuiltinCall_RuleErrorSurvivesFinish` (full path: propose → `approve --always` with a failing rule insert → the gate claims → `FinishSessionCall` with a result → row `applied`, `result_json` has both `rule_error` and `result`). Keep `TestGate_OffDeniesEveryRequest`.
- [ ] **Step 2:** `go test ./internal/ai ./internal/chat/... ./internal/tools ./cmd -run 'ChatBuiltins|BuildArgs|ReadFolder|Gate|BuiltinCall|AllowAlways|OneShotChatRun|ClaudeSessionOptions|ClaudeAI|ActionsApprove'` → FAIL.
- [ ] **Step 3:** Implement. Stub-CLI tests reap their process group in `t.Cleanup`.
- [ ] **Step 4:** Same → PASS; `go test -race ./internal/chat/...` once.
- [ ] **Step 5:** Inventory: CHAT-05/QC-02 history, AGENT-01 note (`builtin_tool_call`). Commit `feat(chat): built-ins behind the owner's card on every claude chat (#2595)`.

### Task 8: Where a chat works — cwd, sandbox, no folder hooks

**Depends on:** Task 2 (workbench resolution), Task 6 (`chatsandbox`), Task 7 (gate wiring).

**Files:**
- Create: `internal/chat/workdir.go`
- Modify: `internal/chat/sandbox.go` (profile: also deny `SandboxDenied` secrets; allow a given cwd under a protected root), `internal/ai/client.go:524-540` (`settingSources` "" for chat runs; `workDir` = the chat cwd), `internal/chat/claude_backend.go:1207` (cwd), `internal/chatengine/pool.go:192` (pass cwd), `cmd/ai.go`/`cmd/ai_session.go` (`--chat-cwd`), `internal/chatstore/conversations.go:122,206` + `commands.go:286,336,421` (remove the work dir after the delete commits), daemon start sweep (`cmd/daemon*.go`)
- Test: `internal/chat/workdir_test.go`, `internal/chat/sandbox_test.go`, `internal/chat/claude_backend_test.go`, `cmd/chat_child_sandbox_test.go`

**Interfaces:**
- Produces:
  - `func ChatWorkDir(workspaceDir string, conv int64) string` → `<workspaceDir>/chat-work/<conv>`; `func EnsureChatWorkDir(...) (string, error)` (0700).
  - `func ChatCwd(d *db.DB, workspaceDir string, conv int64, workbenchID int64) (cwd string, own bool, err error)` — workbench home folder when `workbenchID>0` and the folder exists, else the work dir (`own=true`).
  - `func RemoveChatWorkDir(d *db.DB, workspaceDir string, conv int64) error` — waits for the conversation's lease (`GetChatLease`, poll at 200 ms through a test clock); a lease still live after its TTL leaves the folder in place (no error to the delete) for `SweepChatWorkDirs` at the next daemon start, since the conversation row is gone by then.
  - `func SweepChatWorkDirs(d *db.DB, workspaceDir string) (int, error)` — removes dirs whose conversation id no longer exists.
  - `NewChildSandboxFor(cwd string) (*ChildSandbox, error)`.
  - Flips `chatBuiltinsOn` to true (Task 7) and moves Task 7's builtin guard rewrites (`TestChatBuiltins_OnlyApprovedNamesExposed`, the read-folder tests) to the real value.
  - The one-shot and warm Claude chat children always start through the sandbox; without `sandbox-exec` the run drops to `--tools ToolSearch` (no built-ins) and the turn's first event is a notice "Commands and file access are off: the file sandbox is unavailable".
- [ ] **Step 1: Failing tests.** `TestChatWorkDir_DeleteWaitsForLiveTurn`, `TestChatWorkDir_SweepRemovesOrphans`, `TestChatCwd_WorkbenchFolderOrOwn`, `TestChatBinding_DeletedWorkbenchFallsBack` (cwd half), `TestChatSandbox_SecretPathsDenied` (sandboxed `cat ~/.ssh/x` → EPERM; `cat <tmp>/.config/watchtower/config.yaml` allowed), `TestChatChild_NoSandboxNoBuiltins`, `TestChildSandbox_ProfileDeniesEverySandboxSecret` (iterates `chatsandbox.SecretPaths` with `Kind == SandboxDenied` and checks each is in the generated profile; a `GateDenied` entry is not), `TestChatWorkDir_LeaseOutlivesTTLLeavesFolderForSweep`, `TestChatChild_SandboxedChainStartsAndCallsWatchtower` (darwin-only: real `sandbox-exec`, stub CLI that spawns `watchtower mcp --chat` and a Quick Connection stub and calls one tool of each), `TestClaudeBackend_StrictMCPAndNeutralWorkDir` → `…StrictMCPAndChatWorkDir`, `TestChatRun_NoSettingSources`.
- [ ] **Step 2:** `go test ./internal/chat ./internal/chatstore ./cmd -run 'ChatWorkDir|ChatCwd|ChatBinding|ChatSandbox|ChatChild|StrictMCP|SettingSources'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS.
- [ ] **Step 5:** Inventory CHAT-05 extended (strengthening). Commit `feat(chat): chats work in their own folder under the file sandbox (#2595)`.

### Task 9: Codex chats footer + follow-up target

**Depends on:** Task 3 (`chatGate`).

**Files:**
- Modify: the embedded chat composer footer and the main chat footer (`WatchtowerChat/Sources/ChatUI/Composer/`) — show `Commands and file edits in chats need the Claude provider for now` when the turn's provider has `chatGate == false` and `tools != none`
- Test: `WatchtowerChat/Tests/ChatUITests/ComposerFooterTests.swift`

- [ ] **Step 1:** Failing test `testNoChatGateProviderShowsClaudeOnlyLine` (codex caps → line shown; claude → hidden; ollama → shown).
- [ ] **Step 2:** `make test-swift FILTER=ComposerFooterTests` → FAIL.
- [ ] **Step 3:** Implement; copy exact.
- [ ] **Step 4:** PASS; `make lint-swift`.
- [ ] **Step 5:** Controller files the board target "Codex-чаты: Bash/правки/fetch с карточкой через codex app-server" under #2595's parent. Commit `feat(chat): say built-ins need claude for now (#2595)`.

## Phase C — Cards and settings

### Task 10: The card on Mac and phone

**Depends on:** Task 7.

**Files:**
- Create: `WatchtowerChat/Sources/ChatWire/Actions/BuiltinCallProposal.swift`, `WatchtowerChat/Sources/ChatUI/Parts/Approval/AgentActionCard+BuiltinCall.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Parts/Approval/` card switch, `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/AgentActionFeed.swift` (Allow always → `watchtower actions approve <id> --always`), `internal/hub/wire/payloads.go` + `internal/hub/actions/handlers/chat_action_answer.go` (`always bool`), the phone's answer call, `make gen-interface` if the tower API changes
- Test: `WatchtowerChat/Tests/ChatUITests/BuiltinCallCardTests.swift`, `WatchtowerMobile/Tests/BuiltinCallCardTests.swift`, `internal/hub/actions/handlers/chat_action_answer_test.go`

**Interfaces:**
- Modify also: `WatchtowerMobile` `InboxTuneProposals` and the Mac Inbox Tune panel's proposals list — both draw a `builtin_tool_call` row through the shared card (the Tune turn is a one-shot `ai query`, gated by Task 7).
- Produces: `public struct BuiltinCallProposal { static let tool = "builtin_tool_call"; let tool, summary, cwd: String; let alwaysLabel: String?; let touchesCredentials: Bool; let diff: EditDiff?; let ruleError: String? }` parsed from the row args and `result_json`. `EditDiff { added: Int; removed: Int; unified: String }` computed in ChatWire from Edit `old_string`/`new_string`, Write `content` (all added) or NotebookEdit `new_source`; "Show diff ▸" expands `unified`. Card kinds and their title line (mockups §1, §2, §5): Bash "Run a command", Edit/Write/NotebookEdit "Edit a file", Read/Grep/Glob/LS "Read outside this chat's folder", WebFetch "Fetch a web page"; `touchesCredentials` adds the line "Touches Watchtower's or the assistant's credentials." and hides Allow always; `ruleError` turns the closed line into "Allowed once — the rule was not saved: <error>"; card states Pending / Allowed / Allowed always / Denied / Expired with the mockup's exact copy; `ChatActionAnswer.always: Bool` (default false).
- Consumes: Task 7's row args.

- [ ] **Step 1: Failing tests.** `BuiltinCallCardTests`: Bash with label → three buttons, label text exact; compound (`alwaysLabel == nil`) → two buttons and the "Several commands — each run needs your OK." line; `touchesCredentials` → warning line; each closed state's one-line text. Phone: grant off → "Approve on the Mac". `testEditCardShowsDiffStatAndExpandsDiff`, `testReadCardTitleAndAlwaysLabel`, `testCredentialsLineHidesAlways`, `testRuleErrorClosedLine` (Mac and phone). `InboxTuneProposalsTests.testBuiltinCallDrawsSharedCard` (phone) and `InboxTuningPanelTests.testBuiltinCallDrawsSharedCard` (Mac). Go: `TestChatActionAnswer_AlwaysRuleErrorOnRow`. Go: `TestChatActionAnswer_AlwaysWritesRuleThenApproves`, `TestChatActionAnswer_AlwaysNeedsPermissionsGrant` (Review Focus 5).
- [ ] **Step 2:** `make test-swift FILTER='BuiltinCallCardTests|InboxTuningPanelTests'`, `make mobile-test MOBILE_FILTER='BuiltinCallCardTests|InboxTuneProposalsTests'`, `go test ./internal/hub/... -run ChatActionAnswer` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS; `make lint-swift`; `make gen-interface-check`; `make desktop-shots DESKTOP_SHOTS=<scratch>` and `make mobile-shots` frames of the card compared against the mockups.
- [ ] **Step 5:** Commit `feat(chat): allow / allow always / deny card on mac and phone (#2595)`.

### Task 11: Settings → Assistant rules list

**Depends on:** Task 6 (CLI `chat-rules`).

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Settings/ChatToolRulesSection.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/ChatToolRulesService.swift` (runs the CLI)
- Modify: Settings → Assistant pane
- Test: `WatchtowerDesktop/Tests/Core/ChatToolRulesServiceTests.swift`, `WatchtowerDesktop/Tests/ChatToolRulesSettingsTests.swift`

**Interfaces:**
- Produces: `ChatToolRulesService.list() async throws -> [ChatToolRule]`, `remove(id:) async throws`; rows `Command | Edits | Reads | Web`, empty-state and footer copy from the mockup.
- [ ] **Step 1:** Failing tests: list decodes `chat-rules list --json`; Remove runs `chat-rules remove <id>`; a CLI failure shows its error on the row.
- [ ] **Step 2:** `make test-swift FILTER='ChatToolRulesServiceTests|ChatToolRulesSettingsTests'` → FAIL.
- [ ] **Step 3:** Implement from DesignKit (`DKList`, `DKButton`).
- [ ] **Step 4:** PASS; `make lint-swift`; `make desktop-shots` frame compared with mockup §4.
- [ ] **Step 5:** Commit `feat(settings): list and remove allow-always rules (#2595)`.

### Task 12: Docs and user guide

**Depends on:** Tasks 1–11.

**Files:**
- Modify: `docs/features/embedded-chat.md`, `unified-chat.md`, `automations.md`, `chat-claude-ai-tools.md`, `quick-connections.md`, `docs/features/README.md` summaries, `CLAUDE.md` feature list (new note line), the inventory files touched above (final pass), `docs/guide/` page on chat permissions (`docs/guide/WRITING.md` rules)
- Create: `docs/features/chat-workbench-parity.md`
- Test: `go test ./docs/guide`

- [ ] **Step 1:** Write the feature note: layers, gate, rules, cwd, sandbox, limits (codex, ollama, Setup assistant, shared working tree — Review Focus 3).
- [ ] **Step 2:** `go test ./docs/guide` → PASS.
- [ ] **Step 3:** Commit `docs: chats with workbench parity (#2595)`.

---

## Phases and lanes

- Phase A: Tasks 1, 4, 5 in parallel lanes; then 2 and 3 (both after 1).
- Phase B: 6 (after 5), 7 (after 6), 8 (after 2, 6, 7), 9 (after 3).
- Phase C: 10 (after 7), 11 (after 6), 12 last.
- Full gate after each phase by the controller, and on the umbrella before its PR.
