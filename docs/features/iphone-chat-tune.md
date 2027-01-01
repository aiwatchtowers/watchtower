# The Inbox's Tune sheet and the Watchman chat on the iPhone

Two phone sheets use the hub's Tune kinds and the `tune_feed` record instead of the main chat's `chat_*` kinds: the Inbox's **Tune** and the chat with Watchman. Both are `ChatUI` over `TuneChatClient`, in the pane `TuneChatPane`. The hub side is in [go-hub-tune.md](go-hub-tune.md), the Mac's Tune panel in [tuning-chat.md](tuning-chat.md), the phone's main chat in [iphone-chat.md](iphone-chat.md).

Code: `InboxTuneSheet.swift`, `InboxTuneSession.swift`, `TuneChatClient.swift` and `TuneWire.swift` in `WatchtowerMobile/Sources/Features/Inbox/`; `WatchmanChatView.swift` in `WatchtowerMobile/Sources/Features/Workbench/Watchman/`.

## Inbox Tune sheet

- **When the button shows.** Only when the heartbeat's `capabilities.inbox_tune` is `on` and this phone's grant record allows chat (`InboxTune.showsButton`). A missing record hides it, which is stricter than the Chats tab.
- **Folder.** It is the folder on screen when the button was pressed, Needs approval's included, else the root's (`InboxTune.folderID`).
- **What the sheet has.** `ChatUI`'s feed and composer. No paperclip, routing pill, pickers, regenerate or edit. Stop shows only on this phone's own turn (`stoppable` and `started_by`).
- **When Send is held.** "Waiting for your Mac…" while the Mac is away, and while `tune_start` is on its way. Revoking the grant while the sheet is open replaces its content with the Chats tab's not-allowed state.

### Proposals strip

`InboxTuneProposals` shows the chat's proposals above the composer, oldest first. Each is drawn from the first source that has it:

1. **The phone's Inbox holds it:** its Needs approval card (`InboxApprovalCard`), with the Inbox's own rules. A `save_automation` says to open its draft on the Mac; without the `permissions` grant, approval is on the Mac.
2. **Pending, and not in the Inbox yet:** the card the proposal carries in `tune_feed` (`TuneFeed.Proposal.card`), because the `inbox_card` record can arrive later than `tune_feed`. Never one this phone already decided (`InboxCenter.decidedHere`): the chat's record may still say pending.
3. **Anything else** (decided on the Mac, or past the carried cards): its status line only.

### Sends

- A send is a `chat_outgoing` row with `tune`, kept before it is queued and until it is applied. A relaunch recovers it by client key.
- A refusal, `conversation_busy` included, puts the text back into the Tune composer, merged with what was typed since (CHAT-01).
- `FeedRepeats` ends a closed screen's feed requests. An applied send whose composer is no longer on screen settles the kept draft (`ChatDraftStore.settle`).
- **Reopened while a send is on its way,** the sheet holds Send and follows the settled draft: the sent text leaves the field and what was typed after it stays (`testReopenAfterAnInFlightSendHoldsAndNeverDuplicates`). An edited sent part stays whole ([tuning-chat.md](tuning-chat.md)).
- **Remember marks.** `remember_mark` may carry `outcome`. Absent or `added` reads "Remembering for all chats"; any other outcome shows the part's fallback sentence. There is no Undo on the phone.

### Limits

- Each device stops only its own turns.
- No push for a reply that ends after the sheet closed; the record shows it when the sheet opens again.
- All phones share one data key, so the records publish while any phone holds `chat` (`AnyChatPhone`); actions are gated per phone.
- A kill while a pressed Send's `tune_start` is on its way loses that text.
- A refused send's text stays with its conversation, so a newer Mac Tune chat, the one the sheet reopens, hides it.

## Watchman chat

A session that Watchman has with a goal shows the goal card and the row **Chat with Watchman**. The row opens the target's chat ([watchman.md](watchman.md) "The goal chat on the iPhone"). `TuneChatClient` starts it with `watchman_chat_start` instead of `tune_start` (entity `terminal_session-<id>`, the session's `target_id`, grant `chat`) and goes on with `tune_turn` and `tune_feed`. The pane has a one-line goal header; the Inbox's Tune sheet passes none.

The Watchman sheet (`InboxTuneSession` with `watchman: true`) has more than the Inbox's:

- **Quotes and files.** Ask about this works as in the main chat. A message of files with no text sends: `tune_turn` accepts an empty text with `attachment_ids`.
- **Branches.** Edit, Regenerate and the version arrows (`tune_branch_select`) are in the message menu; Retry is on the newest failed reply only. They show only when the record says `branches: true`. A reply that stopped on the provider's quota is never regenerated or retried. Edit is hidden on a clipped message (`text_cut`). `running_message_id` marks the one live reply and is trusted only with `branches`.
- **Model.** `WatchmanTitleMenu` offers Auto, Claude or Codex from the record's `routing` and `models`. It is off while a turn runs. The pick goes with the next turn, Regenerate, Retry and question cards included, and is settled on the hub's ack; a busy answer settles it too. The menu shows the held pick until the first record after the ack.
- **Voice** has no button: iOS keyboard dictation covers every phone chat.

### A waiting message

- Stop on a message the Mac took is its Take back, which also ends the reply being prepared (`ChatTakenMessages.takeBack(stops:)`).
- A Stop pressed while a Take back is out sends a plain `tune_cancel` beside it. Only the Take back answers for the text; a refused or lost Stop is said.
- An applied Stop deletes the Mac's row, so a Take back refused beside it is asked again and the text returns once.
- **Limits.** An app killed after a refusal and before the Stop's answer returns the text on the next run with the generic line. The bubble can stay "waiting" though the Mac no longer has the message, until another Take back or a relaunch, in three cases: the re-asked Take back is refused too; the Stop's answer is lost after a refused Take back; a lone Stop is applied and its follow-up `waiting` cancel is refused.

### A kept edit

An edit the owner started, or one a relaunch gave back after a refusal, is kept with the chat's draft (`ChatDraft`), together with the follow-up it displaced. A closed sheet or a second sheet finds it there. The sheet that sees its send applied ends Edit mode and keeps what the owner added. A message applied after its sheet closed leaves the kept follow-up by its key, at its recorded place only; with no verified place the sent text stays in the field.

### Limits

- The record holds the newest 60 messages and the phone does not page. An older message cannot be edited or forked here; the top of the chat shows `TuneText.earlierOnTower` in place of a Load button.
- A branch select that was not sent is dropped on relaunch; a second tap is safe.
- Quotes lose their comments after a relaunch, as in the main chat.
- A conflict or `write_failed` answer leaves the model pick carried, so the next turn applies it again. It can override a pick made on the Mac after a failed spawn. A record in flight can show the old model for a moment.
- Two sheets on one message can swap the field's text in rare cases.
- Files and text set aside behind a kept edit are not kept across a relaunch.

## Wire and tests

- `TuneWire.swift` (`TuneStartParams`, `TuneTurnParams`, `TuneCancelParams`, `TuneFeedRequestParams`, `TuneFeed`) is pinned to `WatchtowerKit/Tests/Fixtures/chat/tune.json` by `TuneWireTests` and the hub's `TestTuneKinds_MatchTheKitFixture` and `TestTuneFeed_PayloadMatchesTheKitFixture`.
- Phone: `InboxTuneSheetTests`, `TuneWireTests`, `ChatKeptDraftTests`, `RelayChatClientTests`, `ChatSendTests`, `WatchmanSessionScreenTests` (start params, no `tune_start`).
