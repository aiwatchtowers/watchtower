# Personal targets from the chat — the three personal target tools on every full chat

**Board:** #4308. **Size:** small.

## Decisions

| Decision | By |
|---|---|
| AGENT-08 and its guard may change so the main chat can propose these writes | the owner, in the session's terminal |
| Approach A: the harness's own tool search, no loader of ours | the owner, ask #3594 |
| The tools go on all four full chats, not on main alone (house rule: a tool on main is on every full chat) | the author, for the owner to confirm in this review |
| No snooze and no `in_review` from a chat: the tools' limits stay as they are on `--targets`. Snooze is the owner's own gesture (ask #1311); `in_review` is a workbench status | the author, inherited |
| A chat bound to a workbench does not see the personal list, so it has nothing to reorganise from; an id it got another way still works, after Approve | the author; follows PROJ-01 and ask #2118 |
| A create fails when a target in its `move_ids` was moved after the proposal, for the chats and for an outside agent on `mcp --targets` alike | the author, after review round 1 |
| TGT-BRIEF-01 is amended too: its text says every chat creates top-level tasks only, and a target's chat may only create outside its vertical line | the owner, ask #3600 ("yes, all four chats") |
| The prompt asks for `limit` 200 and for a word to the owner when the list is full: `list_targets` gives 50 by default, 200 at most, and no sign that it was cut | the author, after plan review round 1 |
| `list_targets` gets an optional `brief`: whole records of 200 targets (notes, sub-items) can pass the size at which Claude Code cuts a tool answer, about 25,000 tokens | the author, after plan review round 2 |

## Why

The owner asked the main chat to sort a few dozen personal goals into a tree, and the chat answered that it cannot. The tools exist (`create_personal_targets`, `update_personal_target`, `delete_personal_target`, `internal/tools/personal_targets.go`), but they are mounted only on `watchtower mcp --targets`, for an outside agent. A chat has `create_target` alone: one new top-level target. The 2026-12-20 spec left the chat out because it has its own Approve all; that button has nothing to approve while the chat has no tool.

## Goals

1. In a full chat the owner can ask to create, nest, move, rename, change, close and delete personal targets. Each change is a card, written only after **Approve**. On the Mac **Approve all** under the reply takes the turn's cards together. The iPhone chat has no Approve all: there each card is approved on its own, or all of them on the Mac. One create card can hold 30 new targets with 30 moves each, so most sorting needs few cards. A card whose arguments, as the card shows them, pass 4,000 characters (`tools.MaxArgsDisplay`) has no Approve on the iPhone, which cannot show it whole; it is approved on the Mac.
2. The chat's standing context grows by one short line, not by the tools' schemas, wherever the harness loads tools on demand.
3. The owner sets up and chooses nothing.

**Non-goals:** a tool loader of our own; Approve all on the iPhone; reading the personal list from a chat bound to a workbench; a new batch tool; a new card or screen; snoozing or `in_review` from the agent; any change to plain `watchtower mcp` (DEV-01) or to what `mcp --targets` mounts and binds (its changes are the guard on a create's moves, below, and the longer tool descriptions).

**Anti-goal:** a personal target changed without the owner seeing the change; a workbench target changed by these tools (PROJ-01).

## Approaches

Measured on a temporary database (2027-01-02): the chat server lists 86 tools, about 81,000 characters. The three tools add about 5,000 (+6%).

| | What | Trade-off |
|---|---|---|
| **A — picked, ask #3594** | Mount the three tools on the chats; rely on the tool search that Claude Code and Codex already have; one prompt line | Claude and Codex pay only the line and the tool names. Ollama, which is sent every schema on every request, pays about 5,000 characters more |
| B | A, plus our own loader for harnesses without one | Saves context on Ollama for all 89 tools, but is a project of its own |
| C | One `manage_targets` tool with an operation format | Smaller schema, but a second way to do the same thing; the owner refused it in ask #1308 |

What was seen: a one-word Claude reply cost 6,253 tokens with the chat server attached and 33,962 with tool search turned off, so Claude defers the schemas. Codex cost 14,847 with and without the server. Copilot, Antigravity and OpenCode were **not** measured; at worst they pay the same 5,000 characters as Ollama.

## Design

### Surfaces

The three tools get `Surfaces: append(AllChatSurfaces(), TargetsSurface)`: main, a target's chat, the automation editor and Inbox Tune, plus `targets` as today. All four, not main alone, because of the house rule "a tool on main is on every full chat" (chat parity spec §1, D1). Not on: `watchman`, `reaction`, `automation` (an unattended run), `inbox`, `project`.

Limits, checks and the stored `titles`/`was`/`children` do not change. One thing is added, for both the chats and `--targets`:

**A create guards its moves.** Today `create_personal_targets` moves its `move_ids` whatever happened while the card waited, so a move the owner made in between is lost. The proposal will store `was_parents`, the parent of each moved target (0 = top level), set by Watchtower as `titles` is. Execute compares it with the live parent inside the transaction, before its first write. A difference fails the whole row with "the target changed since the proposal", naming the target. The check runs after the "already applied" check, so a forced re-apply still answers with the first ids. A row proposed by an older version has no `was_parents` and applies as before.

### A chat bound to a workbench

The chat of a workbench's target, automation or ask reads that workbench's board only: `list_targets` and `get_target` never show it a personal target (PROJ-01, ask #2118). This does not change. The tools are mounted there too, and a new personal target can be proposed, but the chat finds no ids to move or change. An id it got another way (the owner typed it, or an applied create returned it) is accepted like in any full chat, and waits for Approve. A board target's id is refused ("is on a workbench board; these tools change personal targets only"). The tool descriptions tell the chat to send the owner to the main chat for that.

A proposal stores what Watchtower read from the personal list for the card (`titles`, `was`, `children`, `chats`, `was_parents`), and `get_action` returns stored arguments. In a bound chat, or when its workbench cannot be read, `get_action` leaves those values out in every status and says so in `note`; what the agent sent stays. The stored row, its hash, the card and the apply do not change.

### Approval and trust

`AlwaysAsk` stays. `Registry.Propose` therefore files a pending row whatever trust is stored, and `SetTrust(…, execute)` is refused with `ErrAlwaysAsk` on every chat. `TrustSurfaces` will list the four chats, as for `dismiss_tracks`; the level kept there can only be `ask`. It does not list `targets`.

A chat row has the chat's own surface and context, so `tools.TargetsGroupRow` does not admit it: it joins no Approve all group in the Inbox. In the chat it joins the turn's **Approve all**, which already takes every pending card of the turn except a few named tools.

### Prompt

One line in `mainWriteTools` (`internal/chat/actions_contract.go`), after `create_target`, so it reaches all four blocks:

> - create_target — propose a new task or reminder (a task with a due date).
> - create_personal_targets, update_personal_target, delete_personal_target — reorganise the owner's tasks.

The main prompt has a limit of 40,000 characters (`PromptBudgetChars`, pinned by `TestBuildSystemPrompt_Budget`) and 82 were free, so the line only names the tools. The rules for their use are in the tool descriptions, which Claude and Codex load only when they look the tools up:

> create_personal_targets and update_personal_target: Read the list with list_targets (brief, limit 200) first; if it returns 200, filter by status or priority for the rest and tell the owner the list may be incomplete. Done and dismissed targets are listed only with that status filter. In a chat tied to a workbench list_targets shows only its board: if you need the id of a personal target, send the owner to the main chat.
>
> delete_personal_target: To delete a parent you are emptying, call this only after its moves are applied.

**In a target's chat** the task itself and its vertical line still change only through `watchtower-action` blocks. The closing line of that block (`targetCoexistence`), right after the tool list, says so already; it gains one sentence, in this chat only: "Never use create_personal_targets, update_personal_target or delete_personal_target for them, and never propose one change both ways."

This is an instruction to the model, not a lock. A block does not compare old values: if the model proposes one change both ways and the owner approves both, a block approved second writes over the card's result, and a sub-target proposed both ways is created twice. Both are separate cards the owner sees and approves, and today's `create_target` beside `create_child_target` has the same limit. Guarding the blocks is out of scope.

The Swift twin `AgentToolsContract.swift` gets the same bytes. The four contract fixtures, `system_prompt_main.golden` and `internal/inboxtune/testdata/system_tools.txt` are regenerated from Go.

### Desktop and iPhone

The cards, their text and their titles exist on both sides (`ActionSummaryLines`, `approvaltext_targets.go`). Only these change: the step labels and icons in `ChatToolCatalog+Actions.swift` for the three tools ("Proposing new targets", "Proposing a target change", "Proposing to delete a target"), and the comments that say "`mcp --targets` only".

### A brief list

`list_targets` takes `brief: true`. Each row then has only `id`, `text` (cut to 60 characters, the last one "…"), `parent_id`, `status`, `priority` and `due_date`; an empty parent or date is left out. Filters, order, limits and workbench scoping are the same code. Without `brief` the answer does not change. The size that counts is the text the MCP server sends, which is indented JSON. With cut Cyrillic titles, five-digit ids, status `in_progress` and a due date with a time, 200 rows are about 55,400 bytes there; a test on the MCP answer pins a limit of 60,000. Titles in a script of three bytes a character reach about 67,200 bytes; the harness limit is in tokens, so 60,000 is a margin and not an exact edge. The agent opens one target with `get_target` when it needs the rest. It is a read: it writes nothing, and a failure in it leaves nothing behind.

## Writers of the same rows, and who wins

Personal targets (`targets` with no workbench) are written by: the owner in the app and on the phone, `watchtower targets`, the chat's `create_target`, an applied row of these tools (now from a chat as well as from `--targets`), and the pipelines that create targets or update progress. Every apply is one `BEGIN IMMEDIATE` transaction, so two writers queue. **The first commit wins:** an update whose named fields changed since the proposal, a create whose `move_ids` were moved since, or a delete whose sub-targets changed, fails its row with the reason on the card and writes nothing. That holds for rows of these tools only: a `watchtower-action` block, the app and the CLI write without comparing, so there the last write wins. A field the proposal does not name is not touched.

## Failures

| # | What happens | Result | Test |
|---|---|---|---|
| F1 | The chat or the Mac closes after the proposal, before Approve | The row stays pending in the database; a new process can approve and apply it | new `TestPersonalTargets_ChatProposalAppliesAfterRestart` |
| F2 | A failure in the middle of a create with moves | The transaction rolls back: no new target, no moved one | existing `TestPersonalTargets_CreateIsAllOrNothing` |
| F3 | The process dies after the commit, before the row is marked | A forced re-apply finds the created targets by proposal id and creates nothing twice | existing `TestAgent05_CreatePersonalTargetsReclaimDoesNotDuplicate` |
| F4 | The owner edits the target while the card waits | The row fails with "the target changed since the proposal"; the owner's edit stays | new `TestPersonalTargets_ChatProposalLosesToTheOwnersEdit` |
| F4a | The owner moves a target named in a create's `move_ids` while the card waits | The whole create fails, nothing is created or moved; the owner's move stays | new `TestPersonalTargets_CreateLosesToTheOwnersMove`, also with a row that has no `was_parents` |
| F5 | One card of an Approve all fails | The others still apply; the failed card shows its error | existing behaviour of `AgentActionFeed.approveAllPending`; no change |
| F6 | The agent names a workbench target | Refused at the proposal, no row | new chat case in `TestPersonalTargets_RefuseWorkbenchTargets` |
| F6a | A chat bound to a workbench tries to reorganise | `list_targets` gives the board only; a board id is refused; a plain create is accepted | new `TestPersonalTargets_InAChatBoundToAWorkbench` |
| F6b | A target's chat proposes one change both as a block and as a card, and both are approved | The later block wins; a sub-target is doubled. Not prevented, only told not to | the added sentence is asserted in `TestActionsContract_ListsEveryWriteToolOfTheSurface` (target only) |
| F6c | The owner has 200 targets with long notes (Latin or Cyrillic titles) | The brief list, as the MCP server sends it, stays under 60,000 bytes, so the harness does not cut it | new `TestListTargetsBriefAnswerStaysSmall` in `internal/mcp` |
| F6d | A bound chat reads its own proposal back with `get_action`, or its workbench cannot be read | The values Watchtower took from the personal list are left out, with a note; the row is untouched and still applies | new `TestAgent08_GetActionInABoundChatLeavesOutPersonalTargetFacts`, `TestAgent08_GetActionLeavesOutPersonalTargetFactsWhenTheWorkbenchIsUnknown` |
| F7 | A stray `execute` trust row exists for a chat | Still pending, nothing written | `TestPersonalTargets_ProposeWritesNoTargetEvenWithExecuteTrust`, extended to every chat surface |
| F8 | One turn proposes moving the sub-targets out of a parent and deleting that parent | Whichever is approved second fails on its stored value; the agent proposes it again | existing `children` guard; the description of `delete_personal_target` gives the order |

## Goals, tasks and tests

| Promise | Task | Test |
|---|---|---|
| Create, move, change and delete from every chat surface, applied only on Approve | 1 | new `TestAgent08_PersonalTargetsFromAChatWaitForApprove` (each surface, each tool) |
| The set of surfaces is exactly the four chats and `targets` | 1 | `pinTargetsSurface` and the guard below, amended |
| A create never undoes the owner's move | 1 | `TestPersonalTargets_CreateLosesToTheOwnersMove` |
| A bound chat reaches no board target and no personal list | 1 | `TestPersonalTargets_InAChatBoundToAWorkbench` |
| The standing context grows by at most 300 tokens on Claude | 3 | measured again on the finished build with the same temporary database: the one-word reply with the chat server, before and after; the figures go in the pull request. Above 300 blocks the merge |
| A chat row is in no Inbox group | 1 | existing `TestFeed_ApprovalGroupIsOneAgentsOpenProposals`, `TestInboxAct_ApproveAllRefusals` |
| The prompt names the tools in one line, the same in Go and Swift | 2 | `TestActionsContract_*`, `AgentToolsContractTests` |
| Step labels read as words | 2 | `ChatToolCatalogTests`, new cases |
| Contract, feature notes and guide say what the product does | 3 | `go test ./docs/guide` |

## Guard tests

**Will fail and change (the owner allowed it for AGENT-08):**

- `TestAgent08_PersonalTargetsAreAlwaysAskOnTheTargetsSurfaceOnly` pins `Surfaces == [targets]` and empty `TrustSurfaces`. It becomes `TestAgent08_PersonalTargetsAreAlwaysAskOnTheChatsAndTargets`: the exact list of five, `TrustSurfaces` equal to the four chats, `execute` refused with `ErrAlwaysAsk` on each of the five. The refusal on `targets` stays as it is.
- `pinTargetsSurface` inside `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces`: the same two lines. It gains a check that `reaction`, `automation`, `inbox`, `project` and `watchman` do not offer the tools.

**Will fail on a text fixture, regenerated:** `TestActionsContract_MatchesSharedFixtures`, `TestActionsContract_InboxTuningGolden`, the `system_prompt_main.golden` and Inbox Tune prompt tests, the Swift `AgentToolsContractTests`; `TestToolSchemasUnchanged` (one new argument, `was_parents`, marked "set by Watchtower").

**Stay green, unedited:** `cmd/mcp_targets_test.go` (`TestAgent08_TargetsModeMountsExactSet` and the rest: the `--targets` filter reads the surface, which stays), `TestAgent08_PersonalTargetsSetTrustRefusesTheTargetsSurface`, `TestAgent08_MCPChatModeRefusesTargetsContext`, `TestAgent06_TargetsModeReadToolsDoNotWrite`, `TestDev06_PlainMCPStaysReadOnly`, `TestTrustSurfaces_InboxTuningOnlyForMainTools`, the two Inbox group tests, the narrow surface tests.

## AGENT-08 after the change

Title: "Personal target tools only propose". Changed sentences: the three tools are on `targets` **and on every full chat** (`tools.AllChatSurfaces()`), and on no other surface; they stay `AlwaysAsk`, so no trust level, grant or chat binding applies one without the owner's Approve. All that it says of the `mcp --targets` process (its exact set, its binding, its flags, its group) stays. A changelog entry names this spec and the owner's permission.

## TGT-BRIEF-01 after the change

The owner allowed it in ask #3600. Three changes in `docs/inventory/targets.md`, axes 1 and 2 untouched:

- Axis 3: outside the vertical line a target's chat may also propose changing, moving or deleting a personal target, only when the owner asks, only through the three personal target tools, and always as a card that waits for Approve (they are `AlwaysAsk`, so the trust setting does not apply). Never through an action block. `TargetTreeScope` and the apply-time check of blocks do not change.
- The last sentence of the mechanism ("so every chat still creates top-level tasks only") becomes: `create_target` makes top-level tasks only in every chat; `create_personal_targets` may nest.
- A changelog entry names ask #3600 and this spec.

Its guard tests stay green, unedited: they pin the blocks, the mandate wording and the closing sentence of the target block, and all three stay. The system prompt's MANDATE section stays true as it is ("propose it with the write tools").

## Docs

`docs/inventory/agent-actions.md` (AGENT-08), `docs/inventory/targets.md` (TGT-BRIEF-01), `docs/features/agent-actions.md`, `docs/features/chat-workbench-parity.md`, and the guide pages `ai-chat-actions.md` and `targets.md`. The 2026-12-20 spec is history and is not edited.

## Plan outline

1. Surfaces, the `was_parents` guard, guard tests and the new Go tests (`hard`: a contract). Depends on: none.
2. Prompt line, Swift twin, fixtures, step labels (`mechanical`). Depends on: none.
3. Contract text, feature notes, guide, the context measurement (`mechanical`). Depends on: 1, 2.

One branch, one pull request into `main`.
