# Chats with workbench parity — design

**Board:** #2595. **Owner decisions:** ask #2068, ask #2069.
**Status:** draft for review.

## Problem

Every in-app chat runs with far less than a workbench Claude Code session, and
the owner keeps hitting "I can't do that" walls (the automation editor chat
being the latest). Today's limits sit in three layers:

1. **Claude Code built-ins.** Every chat runs `claude` with `--tools ToolSearch`
   (warm main session: `+WebSearch`) and a deny list that hides Bash, Read, Grep,
   Glob, LS, Edit, Write, WebFetch, Agent, Skill and the rest
   (`internal/ai/client.go:562,615,634`). Codex chats run `sandbox_mode=read-only`,
   `approval_policy=never`, `shell_tool` off (`internal/codex/generator.go:180-258`).
2. **Watchtower tools per surface** (`buildToolRegistry`): workbench 67, `main`
   60, `automation_editor` 55 (writes: only `draft_automation`/`save_automation`),
   `target` 44, `inbox_tuning` 9 (named-only). Idea, Track, Meeting, Not clear?
   (AskExplain), Spec review thread and Reviewer are `.draftOnly`: no chat tool
   mode at all. Quick Connections are off on `automation_editor` and
   `inbox_tuning` (D11, `cmd/generator.go:297`).
3. **Approvals.** The workbench binds `DirectApply`; a chat proposes every write
   and the owner approves it (or a trust row says execute).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Every chat with tools gets `main`'s full set plus the workbench's board/asks tools. Writes stay proposals: Approve card or the owner's trust=execute. | ask #2068 |
| D2 | The draft-only chats (Idea, Track, Meeting, Not clear?, Spec review thread, Reviewer) move to the same full set. This retires AGENT-04 "draft-only surfaces see no tools" for them. | ask #2068 |
| D3 | Claude Code built-ins as on the workbench, Bash and WebFetch included. | ask #2068 |
| D4 | Quick Connections on in the automation editor chat (and every other chat with tools). Reverses D11. | ask #2068 |
| D5 | Bash, Edit/Write and WebFetch are approved by an Allow/Deny card in the chat, with "Allow always". | ask #2069 |
| D6 | A chat bound to a workbench works in the workbench folder. The owner asked for no stray macOS permission prompts and a clear cleanup story. | ask #2069 |
| D7 | The phone has no automation editor; its main chat gets the same capabilities, with the Allow/Deny card on the phone. | ask #2069 (owner's question answered: no automation editor on iPhone), default for the rest — **confirm in this review** |

## Design

### 1. Watchtower tools (layer 2) — D1, D2, D4

- **One chat set.** `automation_editor` and `inbox_tuning` see every tool `main`
  sees, plus their own (`draft_automation`, `save_automation`; the Inbox tools).
  `inbox_tuning` stops being a named-only surface (`namedOnlySurface` removed).
  The surface names stay — proposals, trust rows and the actions-contract
  fixtures key on them — so `testdata/chat_surfaces.txt` does not change.
  Implementation: a tool that lists `main` in `Surfaces` also lists
  `automation_editor`, `inbox_tuning` and `target`, through one helper
  (`tools.AllChatSurfaces`), not by hand per file.
- **Workbench tools in chats.** The `project`-surface tools (`ask_owner`,
  `update_target`, `workbench_board`, `create_targets`, comments, sessions …)
  join the chat surfaces, visible only when the chat's binding has a
  `WorkbenchID`. `Registry.List` takes the binding (`ListFor(b)`), so a chat
  with no workbench is never offered a tool that can only answer "works only in
  a workbench session". The chat binding resolves the workbench once per turn
  from its context, in `mcpChatBinding` / `sessionToolBinding`:
  - target chat → `targets.project_id`;
  - automation editor → `automations.project_id` (0 = personal = none); the
    "New automation" chat → the workbench its prompt names, if any;
  - Spec review thread, Reviewer, Not clear? → the ask's workbench;
  - main chat, Idea, Track, Meeting, Inbox Tune → none.
  The binding never sets `DirectApply` (`TestMCPChatOptions_NoChatSurfaceBindsDirectApply`
  stays green): every workbench write from a chat is a proposal with the usual
  card, and the workbench tools get chat trust surfaces so the owner can set
  them to execute (`TrustSurfaces`).
- **Former draft-only chats** declare `.actions(surface: "main")` with their own
  context type/id (each is already a database conversation). The Setup
  assistant stays `.draftOnly`: it is a memory chat with no conversation, run
  before the database is set up — a v1 limit, named in the docs. The connect
  assistant is not a chat and is untouched. Code question keeps its read-folder
  run and also gets the chat tool mode (`--read-folder` and `--tools chat`
  become compatible; `TestAIQueryReadFolder_RefusesToolsChat` is rewritten).
- **Quick Connections** mount on every `--tools chat` run (`quickConnectionsOn`
  returns true for every chat surface; runtime B the same). QC-02's per-tool
  allowlist and the organization policy still apply.

### 2. Built-ins (layer 1) — D3, D5

- **Chat built-in set** (`ChatBuiltinTools`, one value for one-shot and warm
  runs): `ToolSearch, Bash, BashOutput, KillShell, Read, Grep, Glob, LS, Edit,
  Write, NotebookEdit, WebFetch, WebSearch, TodoWrite, Agent, Skill`.
  Still hidden, with the reason in code: `AskUserQuestion`, plan mode, cron,
  `RemoteTrigger`, `ScheduleWakeup`, `Monitor`, `Workflow`, worktree and
  team tools, `PushNotification` (they belong to an interactive terminal
  session that outlives a turn), `PowerShell`, and the Artifact family outside
  claude.ai mode. New CLI built-ins stay hidden by default (the allowlist
  shape of `--tools` is kept).
- **Pre-allowed** (`--allowedTools`, no card): `ToolSearch, Read, Grep, Glob,
  LS, WebSearch, TodoWrite, Agent, Skill`. Sub-agent and skill calls of the
  gated tools still reach the gate.
- **Gated** (card): `Bash, BashOutput, KillShell, Edit, Write, NotebookEdit,
  WebFetch`.
- **The gate everywhere.** Every Claude chat child runs with
  `--permission-prompt-tool stdio`; `routeControl`
  (`internal/chat/claude_backend.go:767`) always has a gate. The one-shot
  `ai query` chat run switches to the stream-json input mode
  (`SetStreamJSONInput`, already used by automation `agent()` children) with
  `OnControl` wired to the same gate. `connectorpolicy.Policy.Decide` gets a
  built-in branch: a gated built-in → the owner's "always" rule if one matches,
  else ask; anything not in the chat set → deny.
- **The card.** A new registry tool `builtin_tool_call` (AccessWrite, External,
  `AppliedBySession` like `claude_ai_connector_call`, NoRetry): its row carries
  the tool, the command / path / URL, the chat's cwd and the turn. Mac and phone
  draw it as a generic action card with three buttons: **Allow**, **Allow
  always**, **Deny**. Approve continues the paused tool call; Deny or a timeout
  (15 min, as the connector gate) answers the CLI "denied by the owner".
- **"Allow always" rules** — new table `chat_tool_rules (id, tool, pattern,
  created_at, UNIQUE(tool, pattern))` (migration, `schema.sql`, golden,
  Swift test schema). Pattern per tool, the same granularity Claude Code uses:
  Bash → the command's first word plus its subcommand (`git status`, `go test`);
  Edit/Write/NotebookEdit → the folder the chat works in; WebFetch → the host.
  Only an owner press writes a rule (`watchtower actions approve --always` and
  the phone's `chat_action_answer` with `always: true`); the model has no tool
  for it. Settings → Assistant lists the rules with Remove.
- **Codex chats.** `codex exec` has no approval channel; a card is not
  possible in v1. Codex chats get `shell_tool` on and `sandbox_mode=workspace-write`
  confined to the chat's folder (network off inside the sandbox; web search on).
  Codex's own sandbox stands in for the card. **Confirm in this review**; the
  card via codex `app-server` is a follow-up target.
- **Ollama (runtime B)** has no built-ins; it gets layer 2 only. v1 limit.

### 3. Where a chat works — D6

- **Workbench-bound chat** (a binding with `WorkbenchID`): cwd = the
  workbench's home folder. Edits land in its working tree, as a terminal
  session's do; nothing new to clean up — they show in `git status` and the
  diff reviewer.
- **Any other chat:** cwd = `<workspace>/chat-work/<conversation id>/`, created
  at the turn's start. Removed with its conversation (the conversation delete
  path), and at daemon start for any folder whose conversation no longer exists.
  Not `~`: a first `ls ~` would raise the Documents/Desktop/Downloads prompts.
- **No stray permission prompts.** Every chat child (one-shot, warm, codex)
  runs inside the CHAT-05 sandbox (`internal/chat/sandbox.go`), which today
  wraps only the claude.ai child: file access under the TCC-guarded folders
  is denied, except the chat's own cwd when a workbench folder lies inside one.
  A denied read fails inside the tool ("Operation not permitted") instead of a
  macOS prompt attributed to Watchtower.
- **No folder hooks.** Chat runs load no settings sources (`--setting-sources ""`,
  as read-folder runs do): the workbench's `.claude/settings.local.json` carries
  the ask guard and board drift Stop hooks, which must not run on a chat turn.
- The warm main session fixes its cwd at spawn; the pool already keys one
  process per conversation (`internal/chatengine/pool.go:192`).

### 4. Phone — D7

The phone's main chat is the same warm `ai session`, so it gets the same tools.
A `builtin_tool_call` card reaches the phone's feed like every approval (the
`permissions` grant is still required; without it the card says "Approve on the
Mac"). The phone shows **Allow / Allow always / Deny**. The phone's Inbox Tune
gets the layer-2 change only (it runs a composed `ai query`; built-ins follow
the same gate, cards in its proposals strip).

## Failure modes

| Path | Failure | Behaviour | Test (task) |
|---|---|---|---|
| Card | Mac quits while a one-shot chat waits on a card | the child dies with the Mac; the pending row is expired at next start (rows whose turn has no live process) | `TestBuiltinCall_OrphanExpiredAtStart` (T5) |
| Card | Daemon restarts while the warm session waits | the child dies with the daemon; same sweep; the turn ends `partial` | `TestBuiltinCall_DaemonRestartExpiresPending` (T5) |
| Card | Owner never answers | 15 min timeout → denied to the CLI, row `expired` | `TestBuiltinGate_TimeoutDenies` (T5) |
| Bash | Process killed mid-command | row stays `executing` → marked `failed: interrupted` at start; NoRetry, never re-run | `TestBuiltinCall_InterruptedNeverRetried` (T5) |
| Rules | DB write of a rule fails | the call is still allowed once (the press was Allow); the card says the rule was not saved | `TestAllowAlways_RuleWriteFailureStillAllowsOnce` (T5) |
| Scratch dir | Conversation deleted during a live turn | delete waits for the conversation lease, then removes the folder | `TestChatWorkDir_DeleteWaitsForLiveTurn` (T6) |
| Scratch dir | Daemon dies before the delete removed it | start-up sweep removes it | `TestChatWorkDir_SweepRemovesOrphans` (T6) |
| Workbench | Workbench deleted mid-chat | binding resolves no workbench next turn: workbench tools vanish, cwd falls back to the scratch dir | `TestChatBinding_DeletedWorkbenchFallsBack` (T1, T6) |
| Sandbox | `sandbox-exec` missing | the chat refuses to start built-ins (as CHAT-05 today), the turn runs with layer 2 only and says so | `TestChatChild_NoSandboxNoBuiltins` (T6) |

## Writers and races

| Data | Writers | Race and winner |
|---|---|---|
| `agent_actions` row of a `builtin_tool_call` | gate (insert pending), owner press Mac/phone (approve/reject), gate timeout, start-up sweep | every transition is a conditional `UPDATE … WHERE status='pending'`: the first wins; the loser's press shows "expired" / "already answered" |
| `chat_tool_rules` | owner press only (Mac `actions approve --always`, phone `chat_action_answer always`) ; Remove in Settings | `INSERT OR IGNORE` on `UNIQUE(tool, pattern)`: two presses give one row; Remove vs press — last statement wins, a removed rule stops matching from the next call |
| Files in the workbench folder | chat child, workbench terminal sessions, the owner | no lock, as between two terminal sessions today: last write wins; both are visible in `git status` |
| `chat-work/<id>/` | chat child; conversation delete; start-up sweep | delete takes the conversation's lease (`internal/db` chat lease), so it never runs during a live turn |

## Guard tests and inventory

Owner approval for every relaxation below: ask #2068 (D1–D4), ask #2069 (D5–D7).
Each relaxed entry gets a history line in its inventory file naming the asks.

| Guard | Fails? | Fix |
|---|---|---|
| AGENT-04 (`docs/inventory/agent-actions.md:50`) and its Swift guards: `ChatSurfaceSpecTests.testDraftOnlyNeverBuildsAToolMode`, `WatchtowerAIServiceTests.testBuildArgsWithoutToolModeNeverEmitsToolsFlag` | no — `.draftOnly` stays for the Setup assistant | entry rewritten: draft-only now means the Setup assistant only |
| Per-surface `.draftOnly` assertions: `AskExplainSurfaceTests:198`, `CodeQuestionSurfaceTests:77`, `SpecReviewThreadSurfaceTests:61`, `ReviewerSurfaceTests:95`, `IdeaChatSurfaceTests:95`, `MeetingChatSurfaceTests:202`, `TrackChatSkillsPromptTests:78` | yes | assert `.actions(surface: "main")` with the context (T3) |
| `AutomationEditorChatSurfaceTests:103,505`, `TargetChatViewModelTests:1447,1772,1820` | only the Ollama branch | unchanged |
| `cmd/actions_registry_test.go` `TestAutomationEditorSurface_MountsOnlyDraftSaveAndReads`, `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` | yes | rewritten to pin the new sets (T1, T2) |
| `internal/chat/actions_contract_pin_test.go` (`…AutomationEditorNamesOnlyDraftAndSave`, `…InboxTuningGolden`) + fixtures + Swift `AgentToolsContractTests` | yes | fixtures regenerated, the "only draft and save" test replaced by "main's writes plus draft and save" (T2) |
| `cmd/inbox_tuning_surface_test.go` `TestBuildToolRegistry_InboxTuningSurfaceTools`; `TestInboxTuning_NotDirectApply` | first yes, second no | first rewritten (T2) |
| `cmd/generator_wiring_test.go` `TestNewQueryClientSkipsExternalConnectionsOnAutomationEditor`; `cmd/ai_runtime_b_test.go` `TestAIQuery_RuntimeBMountsQuickConnectionsExceptEditor` | yes | inverted: mounts on every chat surface (T4) |
| `internal/ai/builtin_tools_test.go` `TestChatBuiltins_OnlyApprovedNamesExposed` (no WebFetch anywhere), `TestChatClaudeAI_OneShotKeepsStrictMCPConfig`, `TestBuildArgs_ToolsAllowlist`; `TestChatBuiltins_DenyListCoversSnapshot` | first three yes, last no | approved map rewritten to the chat set; one-shot now carries `--permission-prompt-tool stdio`, keeps `--strict-mcp-config` outside claude.ai mode (T5) |
| `internal/ai/read_folder_test.go` (4 tests) | yes | read-folder becomes "cwd + read tools pre-allowed" on top of the chat set (T5) |
| `internal/chat/claude_backend_test.go` `TestClaudeBackend_StrictMCPAndNeutralWorkDir` | yes (cwd) | asserts the chat work folder (T6) |
| `internal/chat/gate_test.go` `TestGate_OffDeniesEveryRequest` | no | kept: a run without a gate still denies; chat runs now always have one |
| `internal/chat/connectorpolicy/policy_test.go` (Bash denied) | yes | Bash → ask / rule; unknown tools still denied (T5) |
| `cmd/ai_session_gate_test.go` `TestClaudeSessionOptions_ClaudeAIModeWiring` (exact AllowedTools) | yes | new pre-allowed list (T5) |
| CHAT-05 (`docs/inventory/chat.md:210`), `sandbox_test.go` | no | extended: every chat child is sandboxed (strengthening) (T6) |
| QC-02 (`docs/inventory/quick-connections.md:19`) "headless chats cannot prompt" | text only | amended: built-ins can prompt through the gate; Quick Connection tools still per-tool allowlisted (T4) |
| Codex: `internal/codex/client_test.go` `TestClient_BuildArgs`, `features_test.go` snapshot, `generator_test.go:378` | yes | workspace-write + shell_tool for chat runs; read-only kept for non-chat runs (T7) |
| `cmd/ai_read_folder_test.go` `TestAIQueryReadFolder_RefusesToolsChat` | yes | flag pair allowed (T3) |
| `TestMCPChatOptions_NoChatSurfaceBindsDirectApply`, AGENT-03 External never auto-executes, DEV-06, CHAT-04 argv | no | untouched |
| LLMTRANSPORT-01 | no if T5/T7 branch on `providers.CapsOf`, never on provider names | — |

## Tasks (each promise above names one)

- **T1** Registry: `ListFor(binding)`, workbench tools on chat surfaces when the binding has a workbench, workbench resolution per chat context, chat trust surfaces for them.
- **T2** `automation_editor` and `inbox_tuning` get `main`'s set; named-only removed; contract fixtures.
- **T3** Swift: former draft-only chats → `.actions("main")` with context; read-folder + tool mode.
- **T4** Quick Connections on every chat surface (one-shot, runtime B, warm).
- **T5** Built-in chat set, the gate on every Claude chat run (one-shot via stream-json input), `builtin_tool_call`, `chat_tool_rules` migration, Allow always, orphan/timeout sweeps.
- **T6** Chat cwd (workbench folder / `chat-work/<id>`), lifecycle and sweep, sandbox on every chat child, `--setting-sources ""`.
- **T7** Codex chats: workspace-write sandbox in the chat folder, shell on.
- **T8** Cards: Mac and phone render `builtin_tool_call` with Allow / Allow always / Deny; Settings → Assistant rules list.
- **T9** Docs: `docs/features/embedded-chat.md`, `unified-chat.md`, `automations.md`, inventory entries above, user guide page on chat permissions.

## Risks the owner accepted (ask #2068)

Synced content (mail, Slack, Jira) can carry a prompt injection. With Bash and
WebFetch in chats, such text can ask for a command or a fetch that leaks data.
What stays between it and the machine: the card on every gated call (unless an
"always" rule matches — an "always" WebFetch rule for a host is an open channel
to that host), External Watchtower writes never auto-execute (AGENT-03), and
the file sandbox. Board items this reshapes: #2240 (Quick Connection
exfiltration "the WebFetch channel") and #554 (tool results are data) — both
stay valid and are cross-linked.
