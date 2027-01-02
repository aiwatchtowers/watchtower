# Target brief chat

A new personal target is made in a composer with one text field, not in a form. The owner writes what has to happen. The app creates the target at once, and the assistant then works the text out in the target's Discuss chat: it names the target, breaks it down and collects the data.

Contracts: TGT-BRIEF-01..03 in [targets.md](../inventory/targets.md). Spec: `docs/superpowers/specs/2026-08-19-target-brief-chat-design.md`. A workbench target never opens this chat.

## Creating a target

- `CreateTargetSheet`: **Enter** creates the target and briefs the assistant, **⌘Enter** only creates it, with no AI call, **Shift+Enter** is a new line. **Extract** is a second way in. Exact edits are made in the target's detail view.
- Conversions (from a message, an idea, a track, or a new sub-target) open the same composer through `TargetPrefill`. A sub-target takes its parent's level and period; any other target gets level `day` and today.
- **Creating never depends on AI** (TGT-BRIEF-02). The title is the first non-empty line (`TargetComposerLogic.deriveTitle`), and `TargetQueries.create` writes the row before anything is handed to the assistant. Keep that order: after it every failure leaves a target that the owner can work with.

## The brief queue

`TargetBriefCenter` (on `AppState`) sends the composer's text as the owner's first message in the target's chat and holds the run, so it survives the closed sheet and navigation.

- Briefs run one at a time, oldest first. A second Enter waits behind the first and never cuts it off. The queue has no cap.
- The detail view and the center get the same `TargetChatViewModel` from `TargetAssistantCenter`, so two view models never race on one conversation. Known edge: that center keeps only a few chats, so with more queued briefs than that, a brief can stream into a new view model and not into the one an open chat shows.
- A failed brief shows a banner on its own target until the owner dismisses it, and does not hold the others. When a brief never started, its text goes back into the chat's composer.
- A target deleted while its brief waited gets no conversation and no model call.
- **Restart:** queued texts are in memory only. Quitting or a crash drops them; the targets stay. A message that was already sent is stored.

## What the assistant may change

The model writes its changes as `watchtower-action` blocks (`ProposedAction`). `TargetActionParser` reads them and `TargetActionExecutor`, the only writer of this chat's blocks, applies them through the `TargetsViewModel` mutators.

- **Propose is the default** (TGT-BRIEF-03). Only `"mode": "execute"` applies without **Approve**. An absent or unknown mode is a card that waits.
- **Execute works on the chat's own target only** (`ProposedAction.autoApplies(inChatFor:)`): the block has no `target_id`, or names this target, or is a `link_target`, whose `target_id` is the other end of the link. An execute block for a sub-target or a parent waits for **Approve**, and a system message says so.
- **Reach** (TGT-BRIEF-01): the target, its sub-targets at any depth and its parents. `TargetTreeScope` checks this when a block is applied. What the assistant finds outside goes into the reply as text. Other work items are made with the main chat's write tools, behind their own cards ([agent-actions.md](agent-actions.md)). When the owner asks, these include changing, moving or deleting personal targets outside the line, with the personal target tools, whose cards always wait for **Approve**.
- **Only in answer to the owner.** The assistant starts no turn, repeats no run and changes nothing between the owner's messages.
- The model chooses the mode, so text injected into the target's context can make it write to this one target with no **Approve**. The owner accepted this risk (TGT-BRIEF-03).

Block kinds: `update_status`, `update_notes`, `update_progress`, `update_title`, `update_intent`, `update_priority`, `update_due_date`, `update_ball_on`, `add_sub_item`, `toggle_sub_item`, `edit_sub_item`, `delete_sub_item`, `set_sub_item_due`, `create_child_target`, `link_target`, `add_label`, `remove_label`.

## One change, once

- A reply keeps the text it wrote before its tool calls. Actions are read only from the text after the start of the last tool call (`ChatPostTurnInput.finalText`, `TargetActionParser.parse(reply:finalText:)`), so a block that was revised after a tool call is applied once, in its last version. The end of a step is not used as the cut, because a provider may close a skipped step after the final text. The visible text drops every block, and a system message names the drafts that were left out.
- The same block twice in one reply is one action; the execute copy wins.
- All automatic changes of a turn make one stored system message (**Applied: … Failed: …**) and no further AI turn.
- When the changes were applied but the reply could not be saved, **Retry** skips what the failed attempt already applied (`ProposedAction.changeKey`).
- A malformed block is reported and never applied.

## Go and Swift

- `taskActionsContract` in `TargetChatViewModel` teaches the model the modes, the reach, and to write blocks after its last tool call.
- Custom tracks propose target changes with a smaller set of blocks (`defaultTrackRun` in `internal/prompts/defaults.go`). It must stay propose-only: no `mode`, and none of the kinds for title, intent, priority, due date or labels. Go applies those proposals itself, on the owner's press (`internal/tools/track_actions.go`), not through `TargetActionExecutor`.

## Code and tests

- `WatchtowerDesktop/Sources/Views/Targets/CreateTargetSheet.swift`, `WatchtowerDesktop/Sources/Services/TargetBriefCenter.swift`, `WatchtowerDesktop/Sources/Services/TargetActionExecutor.swift`, `WatchtowerDesktop/Sources/ViewModels/TargetChatViewModel.swift`; the parser, the composer's logic and `ProposedAction` are in `WatchtowerCore`. The chat itself is the shared component of [embedded-chat.md](embedded-chat.md).
- Tests: `TargetComposerLogicTests`, `TargetBriefCenterTests`, `ProposedActionTests`, `TargetActionParserTests`, `TargetActionExecutorTests`, `TargetChatViewModelTests`. The order in `CreateTargetSheet.submit` has no unit test: check it in review.
