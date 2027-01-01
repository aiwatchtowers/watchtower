# Personal targets from the chat — the three personal target tools on every full chat

**Board:** #4308. **Size:** small. **Owner decisions:** AGENT-08 and its guard may change (in the session's terminal); approach A (ask #3594).

## Why

The owner asked the main chat to sort a few dozen personal goals into a tree, and the chat answered that it cannot. The tools exist (`create_personal_targets`, `update_personal_target`, `delete_personal_target`, `internal/tools/personal_targets.go`), but they are mounted only on `watchtower mcp --targets`, for an outside agent. A chat has `create_target` alone: one new top-level target. The 2026-12-20 spec left the chat out because it has its own Approve all; that button has nothing to approve while the chat has no tool.

## Goals

1. In a full chat the owner can ask to create, nest, move, rename, change, close and delete personal targets. Each change is a card, written only after **Approve** (or the chat's **Approve all**).
2. The chat's standing context grows by one short line, not by the tools' schemas, wherever the harness loads tools on demand.
3. The owner sets up and chooses nothing.

**Non-goals:** a tool loader of our own; a new batch tool; a new card or screen; snoozing or `in_review` from the agent; any change to `mcp --targets` or to plain `watchtower mcp` (DEV-01).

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

Arguments, limits, checks, Execute and the stored `titles`/`was`/`children` do not change.

### Approval and trust

`AlwaysAsk` stays. `Registry.Propose` therefore files a pending row whatever trust is stored, and `SetTrust(…, execute)` is refused with `ErrAlwaysAsk` on every chat. `TrustSurfaces` will list the four chats, as for `dismiss_tracks`; the level kept there can only be `ask`. It does not list `targets`.

A chat row has the chat's own surface and context, so `tools.TargetsGroupRow` does not admit it: it joins no Approve all group in the Inbox. In the chat it joins the turn's **Approve all**, which already takes every pending card of the turn except a few named tools.

### Prompt

One line in `mainWriteTools` (`internal/chat/actions_contract.go`), after `create_target`, so it reaches all four blocks:

> - create_personal_targets, update_personal_target, delete_personal_target — propose organising the owner's own target list (not a workbench board): create up to 30 targets in one proposal, nested, with existing ones moved under them; change, close or move one target; delete one. Read the list with list_targets first. Always needs the owner's approval.

The Swift twin `AgentToolsContract.swift` gets the same bytes. The four contract fixtures, `system_prompt_main.golden` and `internal/inboxtune/testdata/system_tools.txt` are regenerated from Go.

### Desktop and iPhone

The cards, their text and their titles exist on both sides (`ActionSummaryLines`, `approvaltext_targets.go`). Only these change: the step labels and icons in `ChatToolCatalog+Actions.swift` for the three tools ("Proposing new targets", "Proposing a target change", "Proposing to delete a target"), and the comments that say "`mcp --targets` only".

## Writers of the same rows, and who wins

Personal targets (`targets` with no workbench) are written by: the owner in the app and on the phone, `watchtower targets`, the chat's `create_target`, an applied row of these tools (now from a chat as well as from `--targets`), and the pipelines that create targets or update progress. Every apply is one `BEGIN IMMEDIATE` transaction, so two writers queue. **The first commit wins:** an update whose named fields changed since the proposal, or a delete whose sub-targets changed, fails its row with the reason on the card and writes nothing. A field the proposal does not name is not touched.

## Failures

| # | What happens | Result | Test |
|---|---|---|---|
| F1 | The chat or the Mac closes after the proposal, before Approve | The row stays pending in the database; a new process can approve and apply it | new `TestPersonalTargets_ChatProposalAppliesAfterRestart` |
| F2 | A failure in the middle of a create with moves | The transaction rolls back: no new target, no moved one | existing `TestPersonalTargets_CreateIsAllOrNothing` |
| F3 | The process dies after the commit, before the row is marked | A forced re-apply finds the created targets by proposal id and creates nothing twice | existing `TestAgent05_CreatePersonalTargetsReclaimDoesNotDuplicate` |
| F4 | The owner edits the target while the card waits | The row fails with "the target changed since the proposal"; the owner's edit stays | new `TestPersonalTargets_ChatProposalLosesToTheOwnersEdit` |
| F5 | One card of an Approve all fails | The others still apply; the failed card shows its error | existing behaviour of `AgentActionFeed.approveAllPending`; no change |
| F6 | The agent names a workbench target | Refused at the proposal, no row | new chat case in `TestPersonalTargets_RefuseWorkbenchTargets` |
| F7 | A stray `execute` trust row exists for a chat | Still pending, nothing written | `TestPersonalTargets_ProposeWritesNoTargetEvenWithExecuteTrust`, extended to every chat surface |

## Goals, tasks and tests

| Promise | Task | Test |
|---|---|---|
| Create, move, change and delete from every chat surface, applied only on Approve | 1 | new `TestAgent08_PersonalTargetsFromAChatWaitForApprove` (each surface, each tool) |
| The set of surfaces is exactly the four chats and `targets` | 1 | `pinTargetsSurface` and the guard below, amended |
| A chat row is in no Inbox group | 1 | existing `TestFeed_ApprovalGroupIsOneAgentsOpenProposals`, `TestInboxAct_ApproveAllRefusals` |
| The prompt names the tools in one line, the same in Go and Swift | 2 | `TestActionsContract_*`, `AgentToolsContractTests` |
| Step labels read as words | 2 | `ChatToolCatalogTests`, new cases |
| Contract, feature notes and guide say what the product does | 3 | `go test ./docs/guide` |

## Guard tests

**Will fail and change (the owner allowed it for AGENT-08):**

- `TestAgent08_PersonalTargetsAreAlwaysAskOnTheTargetsSurfaceOnly` pins `Surfaces == [targets]` and empty `TrustSurfaces`. It becomes `TestAgent08_PersonalTargetsAreAlwaysAskOnTheChatsAndTargets`: the exact list of five, `TrustSurfaces` equal to the four chats, `execute` refused with `ErrAlwaysAsk` on each of the five. The refusal on `targets` stays as it is.
- `pinTargetsSurface` inside `TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces`: the same two lines. It gains a check that `reaction`, `automation`, `inbox`, `project` and `watchman` do not offer the tools.

**Will fail on a text fixture, regenerated:** `TestActionsContract_MatchesSharedFixtures`, `TestActionsContract_InboxTuningGolden`, the `system_prompt_main.golden` and Inbox Tune prompt tests, the Swift `AgentToolsContractTests`.

**Stay green, unedited:** `cmd/mcp_targets_test.go` (`TestAgent08_TargetsModeMountsExactSet` and the rest: the `--targets` filter reads the surface, which stays), `TestAgent08_PersonalTargetsSetTrustRefusesTheTargetsSurface`, `TestAgent08_MCPChatModeRefusesTargetsContext`, `TestAgent06_TargetsModeReadToolsDoNotWrite`, `TestDev06_PlainMCPStaysReadOnly`, `TestToolSchemasUnchanged`, `TestTrustSurfaces_InboxTuningOnlyForMainTools`, the two Inbox group tests, the narrow surface tests.

## AGENT-08 after the change

Title: "Personal target tools only propose". Changed sentences: the three tools are on `targets` **and on every full chat** (`tools.AllChatSurfaces()`), and on no other surface; they stay `AlwaysAsk`, so no trust level, grant or chat binding applies one without the owner's Approve. All that it says of the `mcp --targets` process (its exact set, its binding, its flags, its group) stays. A changelog entry names this spec and the owner's permission.

## Docs

`docs/inventory/agent-actions.md` (AGENT-08), `docs/features/agent-actions.md`, `docs/features/chat-workbench-parity.md`, and the guide pages `ai-chat-actions.md` and `targets.md`. The 2026-12-20 spec is history and is not edited.

## Plan outline

1. Surfaces, guards and the new Go tests (`hard`: a contract). Depends on: none.
2. Prompt line, Swift twin, fixtures, step labels (`mechanical`). Depends on: none.
3. Contract text, feature notes, guide (`mechanical`). Depends on: 1, 2.

One branch, one pull request into `main`.
