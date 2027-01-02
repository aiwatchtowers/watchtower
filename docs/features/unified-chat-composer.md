# Unified chat: composer, queue, routing and menus

The input side of the shared chat UI on the Mac and the iPhone, and the actions of a message. Overview: [unified-chat.md](unified-chat.md). Guide: [composer](../guide/features/ai-chat-composer.md).

## The composer

- `ChatComposerField` is the input row every surface uses: notices, attachment chips, paperclip, the platform text view, Send/Stop. `ChatComposerBar` adds the status line and accessory. `ChatComposerView` is the main chat's: state line, the `@`/`/` picker (`ComposerPickerModel`), quote batch, mention and skill chips, routing slot. The views hold no model: they edit a binding and call closures.
- Each app draws the controls through `ChatUIStyle` hooks (`composerFieldBackground`, `sendStopButton`, `attachmentChip`, `composerChip`, `quoteRow`, `pickerList`). The Mac sets its look with `.macComposerStyle()` on each composer. Layout values per platform are `ComposerMetrics` in `Platform/`. The text field keeps a strip for the macOS dictation mic ([voice-dictation.md](voice-dictation.md)).
- **Same key for the same send.** An unanswered send's `client_key` is reused while its content is unchanged, so Send again after "Couldn't reach Watchtower" is answered with the first turn.

## Chips and lists in the field

- A paste or text drop that is one `http(s)` URL over 40 characters becomes `[Link #N: example.com › pull/1169]`. One for which `PasteClassifier.isLong` holds (15 lines or 2,000 characters) becomes `[Pasted text #N +L lines]`.
- The field keeps display text with labels plus payloads (`ComposerFieldState`, `ComposerChips` in `WatchtowerChatText`) and writes the **expanded** text into the surface's binding on every edit. So models, limits, `client_key`, drafts and `chat_outgoing` never see a chip.
- Exception: Workchat's long texts and images stay tokens owned by its model (`ComposerPasteRoute` returns `.token` with `inlinePastes`; `WorkchatModel` holds the payloads and expands at send). The field gives them only a popover.
- Chips survive a rebuild of the field (pane, tab, conversation) through `ComposerChipsCache`, keyed by the surface's `chipsKey`, but not a relaunch: a kept draft returns as raw text.
- A click opens `ComposerChipPopover` (Mac) or `ComposerChipSheet` (phone): Open (links), Expand to text, Copy, Remove.
- **Lists** (`ComposerLists`): Shift+Return on the Mac (Return sends), Return on the phone. An empty item removes the marker, Tab/Shift+Tab nest, numbered items renumber.
- Over `ChatLimits` the field shows "Attach Pasted text #N as a file" where the surface takes files, and Send is off.
- Services, Writing Tools and dictation insert plain text. An append from outside keeps the undo stack; any other outside write clears it. CHAT-05's source scan lists the field's files.

## Send while the assistant answers

The engine takes one turn per conversation (`busy` for a second), so the queue is the client's, in `ChatComposerModel`, in memory only. The Mac's embedded chats have a queue of their own in `EmbeddedChatEngine`, with the same list and button rule but different rules after that (unsent texts are saved, leaving the chat keeps the queue): [embedded-chat.md](embedded-chat.md), "Sending while a turn runs".

- While a turn runs (`ChatConversationModel.isTurnRunning`: the lease, whoever started it), `send()` snapshots the field (text, quotes, attachments, live mentions, skill, routing, the ⌘/ panel's screen context) into `queued` and clears it. An edit does not queue: it waits for the turn (`queuesSend`).
- With `sendWhileStreaming` the round button is Send with something in the field and Stop only with an empty one. `QueuedMessagesView` lists the queue above the field (three rows show, more scroll), each row with **Edit**, which pulls it back, and remove. The caption is "Queued · sends when the answer ends", or "… when Watchtower is back" while the chat is out of reach.

### When the head goes

- **The turn's end is read as a level, not an edge.** `checkQueue()` re-reads the state after every feed update (`ChatFeedStore.onApply`, `QueueSignal.feedChanged`) and when a queued send settles, `hold` clears, the composer's own send ends or reachability changes. So a turn whose start and end arrive in one snapshot still lets the next go. There is no timer.
- The head goes when no turn runs, the chat is reachable, nothing holds it, and the reply it waits for is `complete`. That reply is the one running when the queue formed, then each queued turn's own (`assistant_message_id` of its echo, else the newest reply after the one before it). A later turn, another device's, is judged by its own end.
- **Put back into the field:** a reply that ends `error`; one left `partial` (stopped elsewhere) once it was seen running or read in a whole snapshot (`ChatFeedStore.lastWasSnapshot`); an awaited reply that was in the feed and is gone with no turn running; a deleted chat. Each has its line ("The answer didn't finish, so your queued messages are back in the field.", "This chat was deleted, …"). A reply not in the feed yet is waited for.
- **One per turn, in order, under a stable key.** The head leaves the queue only once its echo is `applied` (CHAT-01) and cannot be edited or removed on its way. Refused as `unreachable`, it stays at the head under its `client_key` and goes again at the next look.
- Send on an unchanged field whose own send went unanswered queues under that key, never a fresh one. A row whose retry is refused for its own reason drops its key. A Send while anything is queued queues behind it, even between the head being scheduled and sent.

### Back to the field, never sent unasked

- The owner's Stop or Esc (at once, no line), a failed or stopped reply, a deleted chat and a refused send (its reason is the line) put every waiting message back ahead of what is typed. Merge rule `ChatComposerDraft.followed(by:)`: texts joined by blank lines, then quotes, files and mentions (each once); the field's own skill wins.
- A message the engine may have taken keeps its key while it is the whole field. A Send whose files were still attaching when Stop came stays in the field. One whose chat was left meanwhile is not queued: the field is already the kept draft.

### Leaving a chat

- On the Mac, leaving is switching to another chat (`ChatViewModel.show`). Closing the Chats tab or the ⌘/ panel is not: the chat model is app-wide and the queue keeps sending. On the phone, it is the screen going (popped or covered by a pushed one; not the camera's cover, which only pauses).
- The shell calls `leave()`: waiting messages go back into the field, which the shell keeps, and nothing more is sent until `rejoin()`. `ChatConversationModel.stop()` only pauses the queue.
- **Late return.** A queued send still on its way that comes back unsent lands in the field and in the shell's `onLateReturn`. An unanswered one carries its `client_key` (`ChatComposerDraft.clientKey`, kept while the draft is exactly that message), so sending it again is answered with the first turn.
  - Mac: `ChatViewModel` keeps each left chat's whole draft in memory and puts the late return ahead of it, or into the field if that chat is on screen again.
  - Phone: `ChatsCenter.keepLateReturn` puts it into the composer the chat's screen keeps (`ChatsCenter.register`, from `onAppear` and when a new chat is saved) unless that one has left (`hasLeft`), else in front of the kept text and quotes with its key (`ChatDraft.clientKey`, memory).
- **Late applied.** A Send of the field that is still on its way when the chat is left keeps the field. Once applied, `onLateApplied` takes exactly what was sent out of the kept draft or the field (`ChatComposerDraft.removing`, `dropApplied`), so what was typed after it stays.
- **One remover on the phone.** `ChatSendCoordinator` settles the kept draft's text and quotes for an applied send whose composer is off screen (`ownsDraft`), so `ChatsCenter.dropLateApplied` takes only the key out. Taking the text out too would cut what was typed after it ("Hi Hi again" must keep "Hi again").
- **The Inbox Tune sheet** works the same way: closing it (`InboxTuneSession.setVisible(false)`) calls `leave()` and keeps the field with its key as the draft. A reopened sheet's composer follows the kept draft (`draftChanged`), so `dropLateApplied` takes only the key out (`openFollowsKeptDraft`). It does not follow while its own send is on its way (`inFlightKey`), since that composer settles its own field; otherwise the sent text would be lost twice.

### The phone's staged files

- Queueing freezes the pills into the row (`ChatShellFileHooks`, the frozen sets in `ChatDraftStore`) and clears them. The queued turn names its set (`ChatTurnDraft.frozenFilesKey`, "" for none), so `RelayChatClient` uploads only those.
- A returned row puts its files back ahead of the staged ones; they count as content (`ChatComposerDraft.hasShellFiles`), so a message of files only keeps its key. A removed row discards them, an applied turn forgets them.
- `ChatTurnDraft.queued` marks every queued head, with or without files; never infer it from the frozen key. A queued turn never settles the kept draft, since its text left the field when it was queued. While it is on its way `inFlightKey` names it, so the screen that queued it owns it (`ChatsCenter.hasLiveComposer`).

### A question from outside the field

The **?** card's question ([in-app-help-question.md](in-app-help-question.md), the Mac only) goes through `ask`, as a message of its own, and leaves the field as it is. It uses the same queue, and queues in three more cases, where it is not known yet whether a turn runs: a send of this composer is on its way, the feed does not show the turn this composer just started (`awaitsStartedReply`), or the chat's feed is not read yet.

- Such an early queue (`formsEarly`) learns which reply it waits for once the send is answered and the feed is read (`knowsAwaited`): this composer's own newest turn (`ownStart`, fed by a Send, a queued message, a card's answer and the artifact comments), else the running reply.
- If the send ahead does not go, or the chat goes out of reach before its feed was read, the early queue goes back to the field, after what is there (`returnEarlyQueue`), and nothing is sent later by itself.
- An ordinary Send never queues early.

### Limits of the queue

- Another device's turn that starts and is stopped inside one feed batch (150 ms) reaches the Mac with no lease ever shown, so the queue waits. Its rows stay editable and removable, and a snapshot or resync judges it.
- An engine that sends the lease-clearing update before the reply's final upsert, or the live reply ahead of its lease, can make a finished or just started turn read as a stop: the queue then comes back to the field, and nothing is lost.
- A message put back in the field loses its ⌘/ screen context. Quitting the app, or the system dropping the phone's screen, loses a message still in the queue.

## The routing pill

- `ChatRoutingModel` holds the pick, its label and menu, `ChatRoutingPresentation` and **Use preferred**, with the same rules and copy on both devices.
- **The Mac** shows `ChatRoutingAccessory` (the actual-provider line, the missing-capabilities line, the fallback card with the claude.ai-tools notice, the routing error) and `ChatRoutingPill`, also used for code questions with no automatic choice.
- **The phone** has the choice on the chat's title (`ChatTitleMenu`, `ChatUIStyle.routingInTitle`) and `ChatRoutingLines` over the field. Its lines (`ChatRoutingModel.phoneLines`) leave out the actual-provider line when the provider is the one asked for or the state is fallback or recovered, whose card names it.
- A pick is kept with the open chat (`ChatConversationModel.routing`) and goes with every turn sent from it: message, edit, Regenerate, Retry, Continue, a question card's answer, artifact comments. By itself it changes nothing, so a saved chat shows its own routing until a pick.
- **The catalog** (`ChatWire.ChatRoutingCatalog`): on the Mac `ai models` and `ai routing-status`, read again on a chat change, app activation and turn end; on the phone the `chat_list` record (`chatengine.RoutingCatalog`, filled on every build).
- For a provider without the chat gate (`chat_gate`) the footer says "Commands and file edits in chats need the Claude provider for now".
- `ProviderFallbackPreview`, `ChatRoutingStatus` and `ChatRoutingPresentation` live in `ChatWire/Routing/`; the look comes from `ChatUIStyle.routingPillLabel`, `routingCaption` and `routingStatusCard`.

## The message menu and the title menu

The iPhone's messenger look ([iphone-chat.md](iphone-chat.md)) lives in the shared `ChatUI` behind `ChatUIStyle` members whose defaults are the Mac's look: `actionsInMenu`, `routingInTitle`, `stepsFirst`, `stepsHeaderColor`, `errorCard`, `ownerBubble`, `replyBubble`, `sendStopButton`.

- **Items.** `ChatMessageMenu.items` gives Copy, Ask about this, Edit, Regenerate, Previous and Next version by the same conditions as the row's buttons, and `perform` calls the same `ChatRowActions`. Three ask more: Copy needs something to copy, Ask about this needs the reply's own words, and a reply stopped by the quota has no Regenerate. Copy of a reply takes the error's detail and the text of fallback cards too.
- A `pending` message has no item; a `partial` reply has Copy and Ask about this while a turn runs, and all that apply once it ended. With no item no menu opens.
- **Host.** `chatMessageMenuHost(messages:context:)` goes on the view that holds the feed and its composer, as the outermost modifier (`ChatConversationView`, the phone's `TuneChatPane`). A row with no host over it keeps its buttons, so a new screen cannot lose its actions.
- **Press targets.** `chatPressTarget(_:id:fillsLine:tap:)` marks a piece. Without a title the whole piece is lifted; with one (a question, an approval, "Worked") only the title is, with the same items as VoiceOver actions. A title inside a button passes the button's `tap`, and press and tap exclude each other. A card a style draws itself uses `chatSelectableText()` instead of `.textSelection(.enabled)`, and `chatVoiceOverActions()`.
- **Blank reply.** One that ended with nothing to press (`ChatMessageRow.isBlank`) keeps its row of buttons.
- **Layer.** `ChatMessageMenuLayer` draws the piece again over a material cover. A piece taller than the screen shows its top and fades (`ChatLiftedShape`, `ChatUIStyle.bubbleInset`); the menu is always whole. It is modal for VoiceOver, with the escape action. It closes on a tap outside, a choice, a change of size, and when the message, its piece or its last item goes.
- **Under the layer** the feed takes no touch and opens no link (`ChatFeedMenuGate`), and each press target switches off its own controls (`chatOffUnderMenu`). Do not disable the feed as a whole: a card's text field would lose its focus, the keyboard would go, the size would change and the menu would close at once.
- **Title menu.** `ChatTitleMenu` puts `ChatRoutingModel.titleMenu` and the project on the navigation title. A screen that draws its own title wraps it in `ChatTitleMenuButton`. A pick no longer offered is ignored. `routingRefresh` hangs in the composer's background, since a line that is not drawn has no hooks.

## Thinking line and the provisional owner bubble

- **Thinking…** shows on the newest assistant reply of a running turn while it has no part yet (`ChatMessageRow.showsThinking`, `ChatFeedView.thinkingMessageID`). The first part removes it. It is off while the turn waits for a free slot and for a stopped empty reply.
- **Provisional bubble.** A send draws an owner bubble (`ChatProvisionalTurn`, memory only; the engine writes the real row) with **Sending…**, then **Received** once the send is applied or the hub's `received` echo is on its queued turn (`ChatsCenter.stage`). In the iPhone's Watchman chat a message taken during a running turn waits under **Received** ([watchman.md](watchman.md)).
- A send stalled past the patience shows `ChatClient.waitingForHostLine`: "Waiting for your Mac…", or "your tower…" when the host is not a Mac.
- The phone's clients draw the bubble at once (`provisionalDrawDelay` is `.zero`); the Mac waits 300 ms, so it never flickers on a fast send.
- **The hold is separate.** A send of this chat that this composer is not waiting for (stalled, kept from a previous run, or sent before the screen reopened) makes `ChatsCenter.hold` disable Send with the same line until the echo settles it. Both can show at once.
- **Replaced by the real message** (`ChatProvisionalTurn.isMatched`): by `userMessageID` once the echo is applied, before that by the same content in an owner message newer than `ownerMessageFloor`. Not by `client_key`, which the feed's messages do not carry.

## Watchman chats on ChatUI

The Mac's Watchman goal chat and the phone's Watchman chat screen use the shared composer and feed ([watchman-chat.md](watchman-chat.md), "Branches").

- `ChatSurfaceSpec.holdsTurns` (the Mac's engine): a turn started while the pick is being stored is parked, and `engine.turnsReleased()` starts it. `ChatFeedContext.holdsTurns` then locks Edit, Regenerate, the switcher and question cards through `locksControls` and hides "Thinking…".
- `ChatSurfaceSpec.pinnedProvider` outranks the running reply's route. The Mac's Retry offer (`EmbeddedChatView.offersRetry`) is split from the live control (`retryEnabled`).
- Over the wire: the tower command `chat.select_branch`, the hub kind `tune_branch_select`, `tune_turn.mode/message_id/routing`, and the `tune_feed` fields `branches`, `running_message_id`, `routing`, `models` ([go-hub.md](go-hub.md)).
- The phone shows Edit, Regenerate, Retry and the switcher only when the record says `branches: true`. Quote-reply does not depend on it; the model menu appears when the record carries `models`.
