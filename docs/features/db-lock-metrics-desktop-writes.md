# Desktop database writes off the main thread

No file of the Mac app writes the shared workspace database synchronously on the main thread. The writer's busy callback sleeps on the thread that stepped the statement, so a synchronous `dbPool.write` from the main actor would freeze the app for up to 5 s while another process holds the lock. Every write awaits GRDB's writer queue instead. It is the same connection, so [the lock metrics](db-lock-metrics.md) still measure it.

## The three helpers

- **`ViewWrite.run`** (`WatchtowerDesktop/Sources/Database/ViewWrite.swift`) — a view's own write. State changes only in `onSuccess`. With `pending`, a second call while one waits does nothing.
- **`SerialWrites`** (`WatchtowerDesktop/Sources/WatchtowerCore/Database/SerialWrites.swift`) — one chain per view model or store. A write starts only when the one before it finished, so two edits never land out of order. Cancelling the caller never cancels a write under way. `start` queues without waiting; `idle()` waits for the chain. A body must not call `run` on its own chain: it would wait for itself.
- **`PendingWrites`** (same file) — one pending write per key. A second run under the key does nothing, and the view disables the control while `isPending`.

Many presses are tower commands now (`TowerPresses`, `TowerSending`): Go writes the row, see [tower-interface.md](tower-interface.md). The rules below hold for them too where the screen waits for the result.

## Rules every write follows

- **State changes only on success.** A failed write keeps the owner's draft, toggle or selection, and the screen says why. A screen with content never hides the error (`WriteErrorBanner`).
- **A draft is cleared only if it still holds the submitted text.** Text typed while the write waits stays. A field that is cleared at once (a target's new item, note or label, a chat message) gets its text back on failure, ahead of anything typed since.
- **One pending write per action.** Sheets also disable Cancel and Esc (`interactiveDismissDisabled`) until the write lands.
- **A completion checks that the screen is still its own.** `RecordingDetailView` is reused across recordings, so after an `await` it touches its state only while `shownTranscriptID` is the recording it wrote. A delete clears the host's selection only while it is still the deleted one (`CalendarEventsView.selectionAfterDelete`, `TracksListView`).
- **Re-read inside the transaction.** A write that changes one item of a JSON column, or flips a stored mark, reads the row in its own transaction and changes only that item.

## Rules per screen

- **Recording notes.** Saves chain in `NotesSaveChain`. A queued draft that a newer draft of the same recording overtook skips its write.
- **Targets.** `TargetsViewModel`'s mutators are `async` and return whether they wrote. `TargetActionExecutor.apply` throws when a mutator did not write. A checklist or notes edit finds the item the owner saw in the row as it is now. When the item cannot be told apart, the edit is refused (`TargetSubItemsChangedError`, `TargetNotesChangedError`) and the list reloads, so it never lands on the wrong item. Only a row's own controls wait for that row's write.
- **Target chat.** A card whose write waits is in `applyingCardIDs`: Approve and Reject do nothing, and Approve all skips it. A container with a card being applied, a tab being created or a close under way is never evicted (`isAnyWorking`).
- **Target assistant tabs.** A target's first tab is written on first use, so `activeChat` is nil until its row landed; `readyChat()` waits for it. One tab is created at a time, and a close is refused while one is under way.
- **Workbench board.** Every owner write is queued in one chain without waiting, so a drop or a panel move is accepted at once. A move compares with the move still queued for that target, not with the board read before it: the last pick wins.
- **Workbench target panel.** A description save keeps the draft until it landed (`isSavingDescription`), and a save asked for meanwhile follows it with the draft as it is then. A comment sends once per target at a time (`isSendingComment`).
- **Branch review.** A round-state save writes the pending mode, phase and chapter as they are when its turn comes (`pendingMode`, `pendingPhase`, `pendingChapterKey`), so a save queued before a mode switch never writes the old mode back.
- **Chat projects.** Each instructions save reads the draft when its turn comes. A delete waits for the save in flight.
- **Artifacts.** A comment's place is worked out on each read and never written (`ArtifactCommentReanchor.places`). A panel reload asked for while a comment write waits reads once it landed.
- **Inbox strip.** One write per card (`isWriting`); the card leaves once the write landed.

## Code questions

- **First question in the popover.** While its conversation is written (`Session.isStarting`) a second submit, a quick action or a pick does nothing. A popover closed meanwhile sends nothing, and its new row is deleted.
- **Open Quickly.** One question per panel at a time (`OpenQuicklySession.isAsking`). It is sent only while the panel that asked is still up; otherwise its row is deleted. A new panel never waits for an old one's write.
- **Model pick.** One pick per conversation at a time (`storingChoices`), so an older pick never lands last.
- **Delete.** While it waits (`isDeleting`), the question stays listed and takes no follow-up, pick, hand-off or second Delete.
- **Empty questions.** Lists and counts show only questions with at least one message. The first list load of a workbench in a run deletes questions with no message that are older than `CodeQuestionList.emptyQuestionAge` (10 min) and that no surface holds, so a failed cleanup leaves nothing behind.

## Embedded chats

The main chat is not here: the Go engine writes it, see [unified-chat.md](unified-chat.md).

- `EmbeddedChatEngine` queues every store write in one chain.
- **Start.** A memory chat's rows are written before its process starts; a database chat's process starts first and its run writes the rows (see [embedded-chat.md](embedded-chat.md)). `isStarting` covers both: no second send meanwhile. A failure puts the text back.
- **End.** A stopped, failed or completed turn ends through `isFinishing`, with Stop disabled. `isApplyingChanges` is the part where `postTurn` acts on the reply.
- **Stop, quit, shutdown or a closing tab while the turn starts** ends it as stopped once the start returns (`stopBeforeStart`).
- **Waiting.** `started()` waits for a start; `finished()` for every queued write and the turn's end. `EmbeddedChatCenter` keeps a released engine until its writes landed (`draining`). The app's quit awaits `finishAllAsPartialForQuit()`.
- **Opening.** `existingConversationID` reads at once; the first-use create awaits the writer. The surface opens it only while it still shows that context. A create is keyed by context (`ChatCreateGate`), so one under way never blocks another's.

## Exemptions

- `OwnerPresenceCenter.databaseWriter`, pinned to its exact line. The center calls it only on its own serial `writes` queue. The main thread waits for that queue only at quit, in `clearForQuit`, for at most `quitWait` (1 s).
- `CloudBridgeCore/BridgeTagMap.swift`: the CloudKit bridge's own `bridge.db`, which no other process opens.

## Tests

- `ViewDatabaseWriteCallSiteTests` scans every file under `WatchtowerDesktop/Sources/` and fails on a synchronous write (`inTransaction` and `inDatabase` included). An exemption names one exact line and fails when that line is gone. Await the writer; do not add an exemption.
- `ViewWriteTests` pins the rules of `ViewWrite`; `ChatStoresAsyncWriteTests` the chat stores.
