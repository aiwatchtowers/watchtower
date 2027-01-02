# "Not clear?" on an ask: a chat that explains one item

On a question or check ask, each question ends with a quiet **Not clear?** and each check step has a small **?**. Pressing one turns the ask drawer into a chat about that item: a card of the item on top, and a first, hidden turn that explains it in plain words. **‹ Back to question** / **‹ Back to check** (or Esc, unless a focused composer holds text) returns to the question exactly as it was.

The entry is there for open and closed asks, never for a review ask and never without a CLI (`AskExplainPresentation.showsEntry`). Mac only: the phone has no embedded chat engine.

Designs: [the chat](../superpowers/specs/2026-11-24-ask-explain-chat-design.md) and [a chat for each item](../superpowers/specs/2026-11-27-ask-explain-per-item-design.md). Mockups: [docs/design/mockups/ask-explain-per-item](../design/mockups/ask-explain-per-item/). The shared engine: [embedded-chat.md](embedded-chat.md). User view: [asks.md](../guide/features/workbench/asks.md).

## Which chat belongs to an item

- `chat_conversations.context_type` is `owner_ask_explain` (`db.AskExplainContextType`, Swift `AskExplainKey.contextType`).
- `context_id` is `<workbench id>:<ask id>:<item>` (`AskExplainKey.contextID`). The item is `q<N>` for a question or `s<N>` for a check step, where N is its position counted from 1 (`AskExplainItem`), never the free-text `id` the agent gave it.
- One conversation an item: `AskExplainSurface.conversationID` uses Go's `chat.new` with `reuse: true`, so two windows or two clicks get the same one.
- Go (`db.AskExplainWorkbenchID`) takes the three-part id and the older two-part one, each number in canonical form: `q0`, `q01`, `Q1`, `x1` and a fourth part are refused.

**Positions must stay stable.** An ask's questions and steps are never rewritten after filing; the one later write to the payload is a merge's `$.other_bench`. Code that rewrites a payload must re-key the item chats in the same transaction. Guards: `TestAskPayloadItemsAreNeverRewritten` (any other SQL that writes `owner_asks.payload`), `TestMergeLeavesQuestionAndCheckPayloadsAsTheyWere`, and `AskExplainTests.testOwnerAskHasNoRecordWrite` (no GRDB persistence on `OwnerAsk`).

**Whole-ask chats of version 0.29.5** have the id `<workbench>:<ask>` (`AskExplainKey.legacyContextID`). On an ask with exactly one item (`AskExplainItem.isOnlyItem`) such a chat is that item's chat: it is used without `chat.new` and keeps its title, its key and its queued drafts. On an ask with several items it has no entry, and still goes with its workbench and follows a merge.

## What the assistant gets

`AskExplainSurface.spec`: saved in the database, the configured provider at its strong tier, the purpose `ask.explain` in the usage ledger ([llm-usage-ledger.md](llm-usage-ledger.md)), and the main chat's tools (`.actions(surface: "main")`), where every write is a proposal the owner approves, unless the owner pre-approved that tool.

**System prompt** (`AskExplainPrompt.system`, sent with every turn):

- One line outside the fence names the item, such as "question 2 of the ask below".
- Inside the fence, as untrusted data, is the whole ask: title, summary, changes since the last round, "Look at" items, questions with options or steps with hints, and the target's title and intent. The fence is longer than any run of backticks inside.
- Rules: answer in the ask's language, explain but never decide or pick, the folder is read only. The rule on changes follows the turn's tools (`AskExplainPrompt.changeRule`): with tools, change nothing unless the owner asks; without, never change anything.
- The hidden request `AskExplainPrompt.firstTurn` goes with the first turn only. The session's transcript is not sent; the ask's summary is what the agent said about the question.

**The folder it reads** (`AskExplainSurface.readFolder`, looked up at each open): the folder the filing session was started in, else the ask's `doc_folder_id`, else the home folder.

- Only a live folder of the ask's own workbench counts; otherwise it is the home folder.
- A session being deleted counts as gone, also in the Undo window of its delete (`WorkbenchesViewModel.deletingSessionIDs`). After Undo the next open finds its folder again. A chat already open keeps the folder it read at open.
- Only for a provider whose catalog row reads folders. Ollama never does, and `ai query` refuses `--read-folder` for it. On Codex, OpenCode, Copilot and agy such a turn has no write tools and no Quick Connections.

## On the screen

`OwnerAsksViewModel` holds the mode:

- `explainOpen` keeps at most one open item for an ask, in memory. Closing the drawer forgets it; the chat stays.
- All other state (surface, errors, the open in flight) is keyed by `AskExplainSubject`, the ask with the item. An open that returns when its subject is no longer shown drops its result: no engine, no turn.
- Back and then a new open, before `chat.new` answered, makes the running open read again. So there is one conversation, one engine and one hidden turn.
- `ensureExplainEngine` rebuilds an engine the center let go while idle, and moves one that a merge left under the old key (`EmbeddedChatCenter.adopt`), so a chat never has two engines.

Views: `AskExplainEntry` (its accessibility label names the item, and no key opens a chat), `AskExplainPane`, `AskExplainItemHeader`, `AskExplainItemCard`, `AskExplainChatView`; all texts are in `AskExplainCopy`.

- The card is built from the payload with no read (`AskExplainCard.make`). It is shown whole up to 76 pt, else cut with **Show more**; expanded it grows to 180 pt and then scrolls.
- The question stays in the view tree under the chat (`OwnerAskDrawerExplainLayers`), invisible and untouchable. That keeps the picks, the note and the scroll. Do not replace it with an `if`.
- While the chat shows, the drawer's own keys are off and ⌘↩ does not answer the ask.

## States and failures

| State | What shows | Retry |
|---|---|---|
| Finding the chat | the card over a spinner | |
| The open failed | "Couldn't explain: reason" under the card | yes; none when the workbench is gone, which is final |
| The first turn failed before it started (`hiddenTurnNotStarted`) | the engine's own text, once: `EmbeddedChatComposer.hidesError` leaves it out of the composer, and only this chat sets that | opens the chat again |
| A turn failed with its reply row in place | the shared error card | the card's own |
| Waiting for a free slot | the composer's queued line | |

**After a restart** the chat offers Retry for a first turn cut off by quitting and for a retryable error. It never does for an error that is not retryable, such as quota, nor for a reply the owner stopped. Stop and quit store the same `partial` row, so the stop is remembered apart: `EmbeddedChatEngine.onOwnerStop`, set only here, puts the turn's id in the preference `askExplain.stoppedTurnIDs` (the newest 200).

## Who writes what

- **The conversation row:** `chat.new` only. It checks in its own transaction that the workbench exists (`db.WorkbenchExistsTx`). `db.DeleteWorkbench` takes the same write lock, so whichever commits first, no chat of a deleted workbench is left.
- **Messages:** each turn's `ai query --persist` process, and the Mac's `chat.reply.finish` and `chat.message.append`, one turn at a time for a key. A reply to a conversation deleted meanwhile fails as a save error, and the idle sweep releases the engine.
- **Queued drafts:** only the Mac's `DatabaseDraftMirror`, through the `chat.*` draft commands. The key follows the conversation (`askExplainDraftKeyTx`): a save for a deleted one writes nothing, and one under a key that a merge replaced lands on the current key (the `ask_explain` cases in `chat_writes.json`).
- **Deletion:** `db.DeleteWorkbench` drops the chats and their queued drafts by exact prefix in one transaction (`db.AskExplainDraftKeyPrefix`, `TestDeleteWorkbenchDropsAskExplainChats`, PROJ-02).
- **Merge of workbenches:** `reKeyChats` changes the workbench id in `context_id` and in the draft keys, in the merge's transaction (`TestMergeReKeysTheChats`).
- **The ask** is never written here. An ask answered or withdrawn while its chat is open leaves the chat as it is.

A merge re-keys the queued drafts of code questions, spec review threads and reviewer chats too. Deleting a workbench deletes those of spec review threads and reviewer chats (`TestDeleteWorkbenchDropsSpecReviewAndReviewerDrafts`); those of code questions stay, as `TestDeleteWorkbenchDropsAskExplainChats` asserts.

## Guards

The chat holds the text of the ask and of the folder, so every reader that gathers chats leaves it out, with the other chats of that kind:

- `internal/tools/chat_history.go`, `internal/kb/source_chat_artifact.go`, both `NOT IN` lists of `internal/db/chat_knowledge.go`, memory ingestion, and `EmbeddedChatWiring.savesKnowledge` (Swift).
- Pinned by `internal/tools/code_question_guard_test.go`, `internal/memory/code_question_guard_test.go`, the `chat_knowledge` tests and `EmbeddedChatWiringTests.testAskExplainSavesNoKnowledge`.

A new chat type that quotes private text goes into all of these lists. The main chat's history lists only conversations with no `context_type`.

The built views are pinned as pictures by `DesignShotsTests/testAskExplainBuiltShotsRender` (`ask-explain-built-*`). They follow the shared chat components where those differ from the mockups.
