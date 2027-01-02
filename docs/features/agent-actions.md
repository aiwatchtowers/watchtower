# Agent actions: the tool registry and controlled writes

A model never writes. A write tool records a proposal, the owner approves it, and Watchtower runs it exactly once. `internal/tools` holds the registry of tools; the MCP server, the local agent loop, reactions, automations and the Inbox are adapters over it.

- User view: [AI chat actions](../guide/features/ai-chat-actions.md). Spec: [agent-actions-design](../superpowers/specs/2026-09-04-agent-actions-design.md).
- Contracts: AGENT-01 to AGENT-08 and READ-01, READ-02 in [agent-actions](../inventory/agent-actions.md).

## Propose, approve, apply

- `Registry.Propose` records one `agent_actions` row (`pending`) and touches nothing else. It admits only a tool that the caller's surface lists (`Tool.Surfaces`; empty means every surface). `Registry.Get` does not look at the surface, so this check is what stops a caller that dispatches by name.
- `Registry.Apply` runs a tool only from `approved` or `failed`. **It claims the row first** (`approved|failed → executing`, a conditional update), so of two applies the second is refused before its side effect. Do not turn this into a check after the run.
- A row left in `executing` by a killed process is taken back only with `watchtower actions apply <id> --force`.
- Registration is in one place: `buildToolRegistry` in `cmd/actions_registry.go`. `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` pins every tool with its surfaces, so a new tool changes that test. `watchtower actions tools` prints the write tools.

## Surfaces

| Surface | Who calls |
| --- | --- |
| `main`, `target`, `automation_editor`, `inbox_tuning` | the full chats, one shared set: [chat-workbench-parity.md](chat-workbench-parity.md) |
| `watchman` | the Watchman goal chat, a closed set in `narrowSurfaces`: [watchman.md](watchman.md) |
| `reaction` | a reaction on a message: [reaction-commands.md](reaction-commands.md) |
| `automation` | an automation's run: [automations.md](automations.md) |
| `project` | a workbench session; its tools apply directly (DEV-06): [workbench.md](workbench.md) |
| `inbox` | the owner's press in the Inbox |
| `targets` | `watchtower mcp --targets` |

## Personal target tools

`create_personal_targets`, `update_personal_target` and `delete_personal_target` (`internal/tools/personal_targets.go`) change the owner's personal targets, never a workbench one. They are on the four full chats and on `targets`, all AlwaysAsk (AGENT-08, [spec](../superpowers/specs/2027-01-02-chat-personal-targets-design.md)).

- A chat's card is an ordinary chat proposal: it joins the reply's **Approve all** on the Mac, not an Inbox group.
- **A create is guarded.** The proposal stores `was_parents`, the parent of every target it moves. A target moved since fails the whole card before the first write, and **Retry** does not help. An update compares the old values of the fields it names, a delete the sub-targets. Only these tools compare: the app, the CLI and task blocks do not.
- **In a chat tied to a workbench** `get_action` leaves out what Watchtower added to such a proposal from the personal list (titles, old values, parents, sub-targets, `tools.HidePersonalTargetFacts`) and says so in `note`. The stored row and the card keep it.
- The prompt only names the tools (`PromptBudgetChars`), so the rules for using them are in their descriptions. `list_targets` takes `brief` for short rows.

## MCP modes

- `watchtower mcp` is read-only (`query_only`), with no write tool and no `get_action`.
- `watchtower mcp --chat` is writable, but only so the registry can record proposals. No read tool may write there (AGENT-06).
- `watchtower mcp --targets` is for an outside coding agent that manages the owner's personal targets ([spec](../superpowers/specs/2026-12-20-personal-target-hierarchy-design.md)).
  - It mounts the read tools, `get_action` and three write tools, all AlwaysAsk (`create_personal_targets`, `update_personal_target`, `delete_personal_target`), filtered by `tools.TargetsModeTool`.
  - The binding's context is one random UUID per process, so one agent process is one **Approve all** group. The MCP client name is stored in the arguments (`withClientName`, at most 40 characters), for display only.
  - The flag runs alone (`checkMCPTargetsFlags`). `watchtower integrate claude-code` registers it as `watchtower-targets`.
- More on the server: [mcp-server.md](mcp-server.md).

## Trust

- Trust is per tool **and** surface, never global: `ask` by default, `execute` with `watchtower actions trust <tool> ask|execute [--surface <s>]`. `Propose` reads the row of its own surface.
- **Without `--surface`** the command sets every trust surface of the tool except `automation` (`trustTargetSurfaces`), so an `execute` meant for chats never applies automation calls by itself.
- `project`, `inbox` and `targets` are no trust places; `SetTrust` refuses them.
- A tool that is `External` or `AlwaysAsk` can never be `execute`. `SetTrust` refuses it and `Propose` checks again, so an old `tool_trust` row grants nothing (AGENT-03).
- The Watchman surface's `execute` rows come from migrations, never from an agent.
- On `automation` the first match wins (`resolveAutomationTrust`):
  1. AlwaysAsk: ask.
  2. A call inside an automation's `agent()` (`Binding.AutomationAgent`): ask.
  3. An active automatic grant (`automation_tool_grants`): execute, External included. The grant is bound to the recipe's `approval_hash` and lapses when that changes. Only the owner gives one, with `watchtower automations auto`.
  4. External: ask.
  5. Otherwise `tool_trust`.
- An `execute` whose `Ready` check rejects the arguments is recorded as pending.
- An automation run's row is refused on every other surface (`automationBindingGate`). Its workbench is resolved from the run at Propose, Approve and Apply, and a row whose run is gone is refused (`ErrAutomationRunGone`).

## Only the owner approves (AGENT-07)

- Owner gestures (`approve`, `apply`, `dismiss`, `trust … execute`, `propose`, `settle-draft`, `reject` of a failed row) are refused when an agent's environment marker is set (`aiconsent.AgentEnvMarkers`).
- Without a marker a plain `propose` files the pending row with no dialog. The others, and `propose --approve`, run only after the owner's Confirm in the running Desktop, over `<workspace>/owner-confirm.sock` (`internal/ownerconfirm`, `OwnerConfirmServer`). The CLI first checks the Desktop's code signature. No Desktop is a refusal. The Desktop's own buttons need no extra window.
- A development build needs `WATCHTOWER_DEV_TRUST_UNSIGNED_DESKTOP=1` with a development CLI.
- `--args-sha256` binds an approve to the arguments the owner saw.

## Cards

- `AgentActionFeed` drives the proposal cards of a conversation (`AgentActionCard` in `WatchtowerChat`, `MacAgentActionCard` on the Mac). A row in `executing` has no buttons.
- **Cards that Watchtower files itself** (`Tool.OwnerCard`): `browser_grant` and `browser_signin`, written only by `internal/agentbrowser`. No surface lists them and `Propose` refuses them. An approve must carry the owner's option (`--patch '{"answer": …}'`). So they have no **Approve all** and no plain Approve; the Inbox row opens the card. See [agent-browser.md](agent-browser.md).
- Rows that a chat session applies itself (`builtin_tool_call`, `claude_ai_connector_call`): [chat-workbench-parity-gate.md](chat-workbench-parity-gate.md), [chat-claude-ai-tools.md](chat-claude-ai-tools.md).

## Tools with their own rules

- `remind_me` converts `remind_at` to UTC, because both readers compare the column as text.
- `connect_jira_board` starts watching a board. Loading its profile is best effort; a failure is in `result_json.warning`.
- `dismiss_tracks` resolves its filter to `resolved_ids` when it is proposed, so the approve dismisses exactly the set on the card. It is AlwaysAsk although it is local. `get_track_counts` is its read companion.
- `apply_track_action` takes only `{"event_id": N}`. The change is read from the `track_events` row and its reason is fixed text, never text of the event. It claims the event in the same transaction as the target write, so a second press writes nothing.

## Press in the Inbox (`watchtower actions propose`)

- It accepts only tools on the `inbox` surface: `apply_track_action`, `create_target` (an Inbox card's button), and the replies `send_slack_message`, `add_jira_comment`, `add_linear_comment` (`InboxReplyTools`).
- `--approve` also approves and applies, and asks for the Confirm before the row is written. It is refused for a reply and for a card's target button: the owner approves those rows in their own card.
- A refusal exits non-zero with no row. A row whose apply failed exits 0 with `"applied_ok": false`.
- `apply_track_action` rows stay out of **Needs approval** and the badge. Its only caller is `TrackActionPress`.

## A `save_automation` proposal opened as a draft

- **Open Draft** opens the recipe in the automation editor linked to the proposal (`AppState.openSaveProposalDraft`, `SaveProposalLink`). The editor side is in [automations.md](automations.md).
- The save goes to the proposal's own file and expects the hash pinned when it was proposed. The file is read before anything is written or switched off. A recipe changed since then, a new recipe's file that now exists, a link, or an unreadable file is refused, and the row stays pending.
- After the save, `watchtower actions settle-draft` marks the row `applied` in one conditional update that also requires the saved content hash (`db.SettleSaveAutomationFromDraft`). The first decision wins: a row decided meanwhile is left, exit 0 with `"settled": false`, and the editor says why.
- A failed settle keeps the save. Opening, discarding or quitting settles nothing; **Reload** drops the link.

## Proposals that no longer wait

- What waits on the owner is `db.AwaitingOwnerClause` in Go and `AgentActionQueries.awaitingOwnerClause` in Swift. **Change both** (APPROVAL-01).
- **Reject of a failed row** (`failed → rejected`) is allowed while the failure waits on a Retry, and keeps its error. It is an owner gesture; the open path for a pending row is `Registry.RejectPending`. Not for a NoRetry tool, a session-applied call or a settled row.
- **Settled failure:** `failed` with `dismissed_at`. Apply refuses it and no transition moves it. A tool raises it with `tools.Permanent` when no Retry can help, for example a Slack workspace that is disabled, removed or gone, or a Watchman call whose subject changed. A Slack send whose earlier attempt may have posted stays retryable, so that a Retry looks for the landed message.
- **Sweep:** `phaseApprovalSweep` runs `db.CloseStaleAgentActions`. It settles Slack sends to a workspace that is gone, and rows that waited 7 days (`ApprovalMaxWait`), at most 500 per statement and cycle.
  - It leaves rows of an automation run that is not over, and session-applied calls.
  - It uses the settled failure, not `rejected`: that is the owner's own decision.
- `phaseArtifactEditScrub` clears the edited text of an `artifact_edit` row left `approved` or `executing` for 10 minutes; the status stays. It runs on every host, without the writer lease.

## Tests

Guards are named `TestAgent01_…` to `TestAgent08_…` in `internal/tools`, `internal/mcp`, `internal/db` and `cmd`.
