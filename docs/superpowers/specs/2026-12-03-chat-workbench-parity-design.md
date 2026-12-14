# Chats with workbench parity — design

**Board:** #2595. **Owner decisions:** ask #2068, ask #2069.
**Status:** approved (ask #2078).
**Mockups:** [docs/design/mockups/chat-workbench-parity/](../../design/mockups/chat-workbench-parity/README.md).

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
| D7 | The phone has no automation editor (the owner's question in ask #2069, answered: it has none). | ask #2069 |

### Proposals P1–P5 — approved with the spec (ask #2078)

| # | Proposal | Why |
|---|---|---|
| P1 | The phone's main chat gets the same built-ins, the Allow/Deny card shown on the phone. | the phone chat is the same warm `ai session` on the Mac; the alternative is a phone-only tool set (a second mode to keep) |
| P2 | Codex chats get no built-ins in v1: layer 2 (all Watchtower tools) and Quick Connections only. Shell, edits and fetch for codex come with the card through codex `app-server` — a follow-up target filed with the plan. | `codex exec` has no approval channel, and codex's sandbox limits writes but not reads: a shell without a card would read Watchtower's config, database and the CLIs' logins with no press, and send them out through web search or a Quick Connection |
| P3 | Ollama (runtime B) chats get layer 2 only, no built-ins. | runtime B is our own Go loop with no Bash/file tools; writing them is its own project |
| P4 | The Setup assistant stays without tools. | it runs during onboarding as a memory chat, before a database conversation can exist; a tool mode needs a conversation id |
| P5 | No card for: `ToolSearch`, `Read`/`Grep`/`Glob`/`LS` inside the chat's folder, `WebSearch`, `TodoWrite`, `Agent`, and Edit/Write inside a chat's own `chat-work` folder. | the card the owner chose covers Bash, edits and WebFetch; reads and searches are what the workbench does without asking. Reads outside the chat's folder get the card (§2) |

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
- **Chats with no workbench still get the board** (D1 "all chats"): there the
  workbench tools take a required `workbench_id` argument, and a new read tool
  `list_workbenches` (id, name, home folder) lets the model find it — "put this
  on the watchtower board" works from the main chat. `Normalize` pins the
  resolved id into the stored args, and the tool's `scope` checks the workbench
  exists at Propose and again at Apply. In a bound chat the argument is
  optional and must equal the bound workbench when given.
  The binding never sets `DirectApply` (`TestMCPChatOptions_NoChatSurfaceBindsDirectApply`
  stays green): every workbench write from a chat is a proposal with the usual
  card, and the workbench tools get chat trust surfaces so the owner can set
  them to execute (`TrustSurfaces`).
- **Trust on Inbox Tune.** Its own Inbox tools stay no trust place (plan P8:
  a route or a recipe change is always approved). Every tool it gains from
  `main`'s set takes a trust level on `inbox_tuning` as on `main`, so the
  owner can set, say, `create_target` to execute there.
- **Target brief.** The brief (`TargetBriefCenter`) is sent into the target
  chat, which is `.actions("target")`; the `.draftOnly` in
  `TargetChatViewModel.placeholderSpec` is a placeholder replaced before any
  turn runs. It gets everything the target chat gets.
- **Former draft-only chats** declare `.actions(surface: "main")` with their own
  context type/id (each is already a database conversation). The Setup
  assistant stays `.draftOnly` (P4), and so does the session decision's
  Discuss chat, which main added after this spec (final review I-1(b)):
  it reads the workbench folder on Claude without the gate, inside the
  CHAT-05 sandbox like every Claude read-folder run. The connect
  assistant is not a chat and is untouched. Code question keeps its read-folder
  run and also gets the chat tool mode **on Claude only** (`--read-folder` and
  `--tools chat` become compatible there; its reads go through the gate's path
  scope and secrets lists like any Claude chat). **A codex code question stays
  exactly as today** — read-folder shell in a read-only sandbox, no chat tool
  mode, no Quick Connections: its shell reads anything without a card, so it
  must keep no way out. `ai query` refuses `--read-folder` with `--tools chat`
  on a provider whose capability row has no chat gate
  (`providers.CapsOf(...).ChatGate`), and `TestAIQueryReadFolder_RefusesToolsChat`
  is narrowed to that case: `TestAIQueryReadFolder_CodexRefusesToolsChat` (T3).
  **Swift side:** Code question picks its provider per turn (its composer
  picker, `runOptions` read when each turn starts), so its access cannot be
  fixed when the chat is built. A new `ChatSurfaceSpec.ToolAccess` case
  `.actionsIfChatGate(surface: "main")` decides per turn: `toolMode(key:turnID:
  provider:)` returns the main tool mode when that turn's provider capability
  row has `chatGate`, and nil otherwise (codex, ollama, an unknown row), so the
  turn runs exactly as today's read-folder run. Code question declares it;
  no other surface does. Tests (T3): `CodeQuestionSurfaceTests`
  `testClaudeTurnSendsMainToolModeWithReadFolder`,
  `testCodexTurnSendsReadFolderWithoutToolMode`,
  `testSwitchingProviderMidChatSwitchesToolModeNextTurn`; Core
  `ChatSurfaceSpecTests.testActionsIfChatGateFollowsTheTurnsProvider`.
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
- **No card** (P5; `--allowedTools` for the path-free ones): `ToolSearch,
  WebSearch, TodoWrite, Agent`. Sub-agent calls of the gated tools still reach
  the gate. **`Skill` is behind the card** (owner ask #2119, "Skill goes behind the card
  too", amends P5): Allow always is keyed on the exact skill name and the
  card says "This skill can run its own allowed tools without asking again."
- **Path-scoped, decided by the gate**: `Read`, `Grep`, `Glob`, `LS` without a
  card when every path they name lies inside the chat's folder, with a card
  otherwise; `Edit`, `Write`, `NotebookEdit` without a card inside the chat's
  own `chat-work/<id>` folder, with a card anywhere else.
- **Always a card** unless a rule matches: `Bash, BashOutput, KillShell,
  WebFetch, Skill`, and Edit/Write/NotebookEdit in a workbench folder.
- **Secrets — two lists, because the chat's own process chain must keep
  working.** The watchtower MCP server, Quick Connection servers and the CLI's
  own login all run as children of the chat process and inherit its sandbox;
  they read `~/.config/watchtower`, the database, the CLI copy in Application
  Support and the CLI's credentials. So:
  - **Sandbox-denied** (no process of the chain needs them, every tool and
    every child is refused, card or not): `~/.ssh`, `~/.aws`, `~/.gnupg`,
    `~/.netrc`, `~/.config/gh`, `~/.docker/config.json`, `~/.kube`.
  - **Gate-denied** (the chain needs them, so the sandbox allows them; the
    gate refuses every Read/Grep/Glob/LS/Edit/Write/NotebookEdit naming them,
    offers no Allow always on a Bash command naming them, and the card marks
    such a command "touches Watchtower's or the assistant's credentials"):
    `~/.config/watchtower`, the data folder `~/.local/share/watchtower/`
    (databases, keys, logs) except the chat's own `chat-work/<id>`,
    `~/Library/Application Support/Watchtower`, `~/.claude/.credentials.json`
    and `~/.claude.json`, `~/.codex/auth.json`, `~/Library/Keychains`.
    An owner-approved Bash command can still read them — said in the
    residual risks.
  Both lists are one Go table (`chatsandbox.SecretPaths`, each entry tagged
  `sandbox` or `gate`), read by the gate and the sandbox profile; a test pins
  that both read it, and `TestChatChild_SandboxedChainStartsAndCallsWatchtower`
  starts a real sandboxed chat child with the watchtower MCP server and a
  Quick Connection stub and calls one tool of each (T6).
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
  Swift test schema). Pattern per tool:
  - Bash → the program plus its subcommand for programs that have
    subcommands (a fixed table: `git`, `go`, `gh`, `npm`, `pnpm`, `yarn`,
    `cargo`, `swift`, `make`, `docker`, `kubectl`, `brew`, `xcodebuild`
    → `git status`, `go test`; `watchtower` is **not** in the table — Task 6 ruling R2: it never gets Allow always); for a program on a second fixed
    allowlist (`plainPrograms`: `curl`, `cat`, `ls`, …) the program alone, and the button says so ("Allow any
    `curl` command always"); any program on neither list asks every time. A rule matches **only a simple command**: the gate reads the
    command with Watchman's shell reader (`internal/watchman/hardlimit.go`:
    `splitCommands`, `splitWords`, `hiddenText`, moved to a shared
    `internal/shellread` package both use), and a command that splits into
    more than one part (`;`, `&&`, `||`, `|`, `&`, newline), carries a
    redirection, a subshell, `$(…)`, backticks, a process substitution, a
    variable assignment or a shell wrapper (`sh -c`, `bash -c`, `eval`,
    `env …`), or cannot be read (an unterminated quote) never matches a rule —
    it always gets the card. `git status; curl … | sh` is therefore a card.
  - Edit/Write/NotebookEdit → one workbench folder: the rule allows edits
    anywhere in that repository, persistently — the same reach as Claude
    Code's "allow all edits" in a terminal session, kept across sessions. The
    card says so in its Allow always label ("Allow edits in <folder> always").
    Writes in a chat's own `chat-work` folder need no rule (P5).
  - Read outside the chat's folder → the read path's own folder (a file's
    parent directory, a Grep/Glob's root), shown on the button. No Allow
    always is offered when that folder is `/`, the home folder itself, a
    folder directly under `/` or one of the TCC-guarded folders' roots
    (`~/Documents`, `~/Desktop`, `~/Downloads`): one press never opens a whole
    home or volume.
  - WebFetch → the host.
  Only an owner press writes a rule (`watchtower actions approve --always` and
  the phone's `chat_action_answer` with `always: true`); the model has no tool
  for it. Settings → Assistant lists the rules with Remove; Remove runs
  `watchtower chat-rules remove <id>` from Swift, as the action feed runs
  `watchtower actions` — the Desktop never writes the table itself.
- **Codex chats (P2)** keep today's codex flags (`sandbox_mode=read-only`,
  `approval_policy=never`, `shell_tool` off, web search as today) and gain
  layer 2 and Quick Connections only. Their Settings/chat footer says
  "Commands and file edits in chats need the Claude provider for now".
- **Ollama (runtime B)** has no built-ins; it gets layer 2 only (P3).

### 3. Where a chat works — D6

- **Workbench-bound chat** (a binding with `WorkbenchID`): cwd = the
  workbench's home folder. Edits land in its working tree, as a terminal
  session's do; nothing new to clean up — they show in `git status` and the
  diff reviewer.
- **Any other chat:** cwd = `~/.local/share/watchtower/<workspace>/chat-work/<conversation id>/`
  (the workspace data folder, `config.WorkspaceDir`), created
  at the turn's start. Removed with its conversation (the conversation delete
  path), and at daemon start for any folder whose conversation no longer exists.
  Not `~`: a first `ls ~` would raise the Documents/Desktop/Downloads prompts.
- **No stray permission prompts.** Every Claude chat child (one-shot, warm)
  and every Claude read-folder run, gated or not, runs inside the CHAT-05 sandbox (`internal/chat/sandbox.go`), which today
  wraps only the claude.ai child: file access under the TCC-guarded folders
  is denied, except the chat's own cwd when a workbench folder lies inside one;
  the sandbox-denied secrets (§2) are denied too. The sandbox does **not** stop reads
  elsewhere in the home folder: those are kept off by the gate's path scope
  (a read outside the chat's folder is a card), and a Bash command that reads
  is a card unless a rule matches.
  A denied read fails inside the tool ("Operation not permitted") instead of a
  macOS prompt attributed to Watchtower.
- **No folder hooks.** Chat runs load no settings sources (`--setting-sources ""`,
  as read-folder runs do): the workbench's `.claude/settings.local.json` carries
  the ask guard and board drift Stop hooks, which must not run on a chat turn.
- The warm main session fixes its cwd at spawn; the pool already keys one
  process per conversation (`internal/chatengine/pool.go:192`).

### 4. Phone — P1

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
| Workbench arg | unbound chat proposes `update_target` for a deleted workbench | refused at Propose by `scope`; a workbench deleted after approval fails Apply with "workbench N no longer exists" | `TestWorkbenchTool_UnboundChatScopesWorkbenchID` (T1) |
| Bash rule | compound or unreadable command under a matching first word | card, never the rule | `TestBashRule_CompoundNeverMatches` (T5, T10) |
| Secrets | Read/Bash of `~/.ssh/id_ed25519` | gate denies; sandbox denies the Bash read | `TestChatSandbox_SecretPathsDenied`, `TestGate_SecretPathsNeverAllowed` (T5, T6) |
| Sandbox | the sandboxed chain cannot start its MCP servers or log in | caught before release: the start-and-call test runs a real sandboxed child | `TestChatChild_SandboxedChainStartsAndCallsWatchtower` (T6) |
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
| `CodeQuestionSurfaceTests:77` (`.draftOnly`) | yes | asserts `.actionsIfChatGate(surface: "main")` plus the per-turn tests above (T3) |
| Per-surface `.draftOnly` assertions: `AskExplainSurfaceTests:198`, `SpecReviewThreadSurfaceTests:61`, `ReviewerSurfaceTests:95`, `IdeaChatSurfaceTests:95`, `MeetingChatSurfaceTests:202`, `TrackChatSkillsPromptTests:78` | yes | assert `.actions(surface: "main")` with the context (T3) |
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
| Codex: `internal/codex/client_test.go` `TestClient_BuildArgs`, `features_test.go` snapshot, `generator_test.go:378` | no | codex flags unchanged (P2) |
| `cmd/ai_read_folder_test.go` `TestAIQueryReadFolder_RefusesToolsChat` | yes | narrowed: refused on a provider with no chat gate (codex, ollama), allowed on Claude (T3) |
| `TestMCPChatOptions_NoChatSurfaceBindsDirectApply`, AGENT-03 External never auto-executes, DEV-06, CHAT-04 argv | no | untouched |
| Watchman hard limits (`docs/inventory/watchman.md`, `internal/watchman/hardlimit_test.go`) | no | T10 moves the reader only; the tests run unchanged against the moved code |
| LLMTRANSPORT-01 | no if T5/T7 branch on `providers.CapsOf`, never on provider names | — |

## Tasks (each promise above names one)

- **T1** Registry: `ListFor(binding)`, workbench tools on chat surfaces when the binding has a workbench, workbench resolution per chat context, chat trust surfaces for them.
- **T2** `automation_editor` and `inbox_tuning` get `main`'s set; named-only removed; contract fixtures.
- **T3** Swift: former draft-only chats → `.actions("main")` with context; read-folder + tool mode.
- **T4** Quick Connections on every chat surface (one-shot, runtime B, warm).
- **T5** Built-in chat set, the gate on every Claude chat run (one-shot via stream-json input), `builtin_tool_call`, `chat_tool_rules` migration, Allow always, orphan/timeout sweeps.
- **T6** Chat cwd (workbench folder / `chat-work/<id>`), lifecycle and sweep, sandbox on every chat child, `--setting-sources ""`.
- **T7** Codex chats: the "needs the Claude provider" line; a follow-up board target for the codex `app-server` card (built-ins for codex chats).
- **T8** Cards: Mac and phone render `builtin_tool_call` with Allow / Allow always / Deny; Settings → Assistant rules list. Mockups: [docs/design/mockups/chat-workbench-parity/](../../design/mockups/chat-workbench-parity/README.md). Tests: `BuiltinToolCallCardTests` (Mac: buttons per state, Allow always label per tool, a compound Bash command shows no Allow always), `ChatToolRulesSettingsTests` (list, Remove runs `chat-rules remove`), phone `BuiltinToolCallCardTests` in `WatchtowerMobile` (grant off → "Approve on the Mac"); `make desktop-shots` and `make mobile-shots` frames for the card and the Settings list reviewed before merge.
- **T11** `list_workbenches` read tool and the `workbench_id` argument on workbench tools for unbound chats (part of T1's surface, its own task for the review).
- **T12** CLI `watchtower chat-rules list|remove` (the Desktop's Settings list and Remove; JSON output) — used by T8.
- **T10** Shared shell reader: move Watchman's command reader to `internal/shellread`; Watchman's hard-limit guards stay green unchanged.
- **T9** Docs: `docs/features/embedded-chat.md`, `unified-chat.md`, `automations.md`, inventory entries above, user guide page on chat permissions.

## Residual risks (the owner accepted the class in ask #2068)

Synced content (mail, Slack, Jira, web pages) can carry a prompt injection. What
it can still do after this change, honestly:

- **Exfiltration without a card.** WebSearch, Quick Connection tools allowed
  by QC-02 and Watchtower write proposals the owner approves carry text out.
  With Read free inside the chat's folder, an injection can read a file of the
  workbench repository (a `.env` in it included) and put it into a search
  query or a Quick Connection call. The secrets list and the read path scope
  keep the home folder's credentials out; the repository is not protected.
- **"Always" rules are standing channels.** A WebFetch rule for a host lets any
  later injection send to that host; a Bash rule for `curl` lets any simple
  `curl` run. The card's Allow always says what the rule covers.
- **Rules that run project code.** A Bash rule for a program that runs the
  repository's own code (`make test`, `npm test`, `go test`) runs whatever
  that code does, and it can read the gate-denied secrets (Watchtower's
  config and data, the CLIs' logins), which the sandbox does not cover. The
  gate keeps the rule's paths inside the chat's folders and never offers
  "always" for an interpreter (`python`, `node`, `go run`, …), Watchtower's
  own CLI, a program named by a path, or a folder change (Task 6 review).
- **Edits.** An "always" edit rule for a workbench lets an injection change any
  file of that repository; the change shows in `git status` and the diff
  reviewer, nothing reverts it.
- **Gate-denied secrets** (Watchtower's config and data, the CLIs' logins)
  are readable by a Bash command the owner approves on its card; the card
  marks such a command, and no rule ever covers it.
- **The file sandbox** only denies the TCC-guarded folders and the secrets
  list; it is a guard against prompts and credential reads, not a general
  barrier.
- **Codex chats (P2)** gain no built-ins, so this change opens nothing new
  there beyond the Watchtower tools and Quick Connections.

Board items this reshapes: #2240 (Quick Connection exfiltration, "the WebFetch
channel") and #554 (tool results are data) — both stay valid and are
cross-linked.

## As shipped

What landed, and where it departs from the text above, is in [docs/features/chat-workbench-parity.md](../../features/chat-workbench-parity.md). The departures: `watchtower` is not in the subcommand table (R2); `Skill` is behind the card (ask #2119); the migration is `00220_chat_tool_rules.sql` (it also allows `Skill` rules); the six terminal-session tools stay project-only; a bound chat sees its workbench's targets and knowledge (ask #2118); the target chat may create any work item through a card (ask #2094); code execution through the options of an allowlisted program (`rg --pre`, `make -f …`) is not blocked — an Allow always rule on a program trusts what it runs from the chat's folders; the rules list is in Settings → Profile → Allowed without asking, not Settings → Assistant; and the session decision's Discuss chat, added on main afterwards, stays draft-only (final review I-1(b)).
