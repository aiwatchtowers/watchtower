# Brainstorm on a target

A brainstorm is a chat of a target that works out its text with the owner and changes nothing by itself: everything waits for Approve. It starts from **New target** (⌘Enter) or from the target's page. Part of [target-brief-chat.md](target-brief-chat.md). Contract: TGT-BRIEF-03 in [targets.md](../inventory/targets.md).

Spec: `docs/superpowers/specs/2026-12-27-quiet-start-design.md`, part 3.

## Which chat it uses

Chosen when the queued job starts, by `TargetAssistantViewModel.brainstormChat()` (wired in `AppState.wireTargetBriefCenter`).

- **The active chat when it has no messages**, renamed "Brainstorm" once its mark is written (`nameBrainstorm`, `TargetBriefCenter.nameChat`) unless the owner named it.
- **Otherwise a new tab** "Brainstorm", "Brainstorm 2", …: the other chats keep their messages and any reply being written. A tab that cannot be created fails on the target's banner with the reason and "Press Brainstorm again"; nothing is sent. A tab list that could not be read is read again on each press.
- **One case is not a conversation yet:** the active chat holds only this same brainstorm text as its one owner message and not a word or a step of a reply, and that turn can be retried (after a restart the engine learns it from the stored reply, `offerRetryOfStoredReply`). Brainstorm then does what the chat's Retry does: `TargetBriefCenter.retryChat` hands out that chat (`brainstormRetryChat`) and the centre runs `retryBrainstorm()` instead of a send. No new tab and no second copy of the message.
  - "The same text" ignores only the blank lines between the title and the Intent (`TargetComposerLogic.isSameBrainstorm`), since the sheet sends the text as written and the page sends the title, a blank line and the Intent.
  - A changed text, a partial reply or a failure that cannot be retried opens a new tab; a chat where a run is going is never touched. A retry that does not start fails on the banner and puts nothing in the box.

## On the target's page

**Brainstorm** stands beside the **Intent** heading while the target is not done or dismissed (`TargetPageBrainstorm`, app-wide on `AppState`). It is disabled while this target's brainstorm is queued or streaming.

- It saves the Intent being typed, sends the title, a blank line and the Intent (`TargetComposerLogic.brainstormText`; a cut title is not repeated), and shows Assistant. With nothing typed it takes the stored Intent, also one an agent changed after the page opened.
- The Intent is a `CommentTextEditor`, not SwiftUI's `TextEditor`, which drops a phrase still being composed when the page is restyled ([voice-dictation.md](voice-dictation.md)). The button reads it through `ComposedText.commit(then:)`, so that phrase is saved and sent too.
- The Intent is saved when the field loses the keyboard, and when it goes off screen with typing not yet saved.
- A failed save sends nothing and shows the reason on Details. The words as typed are kept beside it and come back into the editor when the page next appears, until any successful save of that target's Intent or its deletion.

## The mark

The state is `chat_conversations.brainstorm`: `''`, `open` or `accepted` (`BrainstormState`, read by `ChatConversationQueries.brainstorm`).

- **Written only** by the tower command `chat.set_brainstorm`, which accepts only the signed Desktop on the socket; a development daemon needs `WATCHTOWER_DEV_TRUST_UNSIGNED_DESKTOP=1` ([tower-interface.md](tower-interface.md)). Go refuses `open` for a chat with messages, and `accepted` or `''` changes only an open one.
- **While it is `open`** an `execute` block is a pending card, a trusted write tool waits for Approve (Go, `Registry.resolveTrust`), the prompt carries `TargetBrainstorm.promptBlock` right before the questions block, and a line above the input says so beside **End Brainstorm**. A mark that cannot be read counts as open.
- A reply is the brainstorm's when the mark was open as its turn started or when it ended (`TargetChatViewModel.surfaceActions`).

**Starting one.** `TargetBriefCenter` (`startBrief(…, brainstorm: true)`) awaits the mark before the first message.

- A chat the owner used meanwhile is left as it is and `brainstormChat()` is asked once more. A mark that was not written, or a second busy chat, fails on the banner: nothing is sent, the chat keeps its name and no box is touched, so a brainstorm's text never lies in an ordinary chat's box.
- A failed write whose mark is nevertheless stored as `open` counts as written. A message the owner sends while the mark is being written is an ordinary turn. A retry of the first turn needs the mark still `open` and does not write it again.

**Ending one.** Only an applied `update_intent` of the chat's own target, by Approve or Approve all (`accepted`), or **End Brainstorm** (`''`). A due date, a sub-target, another target's text, a tool's card or a Dismiss does not. A failed End shows its reason under the line.

- The follow-up after the accepted text tells the assistant to wait for the owner, and says the brainstorm is over only when that was saved; a failed write leaves it open.
- **Until the owner's next message** (`TargetChatViewModel.waitsForOwner`, in memory) every follow-up of an Approve ends with that wait, and a turn that carries no new message of the owner only proposes, as in the brainstorm but without its prompt block. A Retry is such a turn. "Next" is counted from the press: a message that already waited in the chat's queue when the accepted text was written ([embedded-chat.md](embedded-chat.md), "Sending while a turn runs") does not end the wait when it goes, so its `execute` blocks wait for Approve; the first message sent after that does, and so does an older one pulled back to the field and sent again (`EmbeddedChatEngine.lastOwnerMessage`). A restart keeps neither the order nor the wait: the queue comes back as one draft, and sending it is a new message. A trusted write tool is not covered: Go follows the stored mark, so after the text is accepted it runs by its trust.

## The proposed text

- **It is in the reply** (`TargetBrainstorm.reply`): every proposed Intent (this target's, another's, a sub-target's) the prose does not already hold is quoted after it, before a question card, with the text's line breaks kept as Markdown hard breaks. It is part of the stored reply, so it is there after a restart, when the cards are gone.
- **It is written only over the Intent it was proposed from:** the card keeps the Intent the turn's prompt was built on (`TargetActionCard.expectedIntent`; for a task the prompt did not list, the one stored when the card was made). If it changed since, the card fails with "The Intent changed after this text was proposed". Ordinary chats overwrite.

## Limit

"Allow always" rules of the built-in tools (`connectorpolicy`, `chat_tool_rules`) stay in force during a brainstorm. They cover files, commands and sites, and do not change a target directly.
