# Task 13 report — edit, regenerate and branches in the iPhone Watchman goal chat

Status: DONE_WITH_CONCERNS
Commit: 64fe380a0 (on wt/3014-phone, base 48b370a9d)

## What changed
- `TuneWire.swift`: `TuneTurnParams` gained `mode`/`message_id` (absent for a send, so the old fixture case is unchanged) and `turnMode`; new `TuneBranchSelectParams` (`tune_branch_select`); `TuneFeed` decodes `branches` and `running_message_id` (both optional; `routing`/`models` are left to Task 14 and decode without harm).
- `TuneChatClient.swift`: edit / regenerate / retry go as `tune_turn` with the mode and message id only when the record says `branches: true` and the chat is a Watchman chat. A retry goes as `regenerate`. A regenerate carries no text and no files, and its answer is `.applied(.none)`. `.branchSelect` goes as `tune_branch_select` to the watched goal chat that shows the message. Without branches all of these answer `unsupported`. With the host closed they answer `unreachable` and send nothing. With branches the live reply is `running_message_id` (nil means no reply is live). Without branches the old newest-assistant rule holds, and siblings are reset, so an older tower shows no switcher.
- `InboxTuneSession.swift`: the feed context turns on edit, regenerate and the switcher from `branches` only. Retry is offered only on the chat's newest failed reply and never while a turn runs (the Mac's rule). Quote is unchanged. The Inbox Tune sheet is unchanged.
- `ChatSendCoordinator.swift`: the tune turn's kept params carry mode and message id, so an outbox resend sends the same mode, message and key.
- `ChatsCenter.swift`: **`tune_branch_select` was added to `chatKinds`**. The new test found this: without it the select's applied echo and refusal rows were dropped, and the select hung until the patience ran out.
- Fixture `WatchtowerKit/Tests/Fixtures/chat/tune.json`: adds the edit `tune_turn` case and the `tune_branch_select` case (goal chat 2, message 1), plus a `watchman_tune_feed` record (`branches`, `siblings` with ids, `running_message_id`, `routing`, `models`).
- Go: `TestTuneKinds_MatchTheKitFixture` seeds a goal chat (chat 2, owner 1) and no longer skips `tune_branch_select`. The new `TestTuneFeed_WatchmanPayloadMatchesTheKitFixture` checks the hub's real goal-chat payload against `watchman_tune_feed`.

## Failure modes and tests (`WatchtowerMobile/Tests/TuneChatClientBranchTests.swift`)
- Host closed: `testOfflineRefusesWithoutSending`.
- Failure part-way, where the tower refuses the edit and the text returns still in edit mode: `testEditRefusedRestoresEditing`.
- Restart, or a lost answer followed by an outbox resend: `testOutboxResendKeepsModeMessageAndKey` (kept row, wire params, relaunch recovery by key, applied once).
- Old tower without `branches`: `testOldTowerWithoutBranchesAnswersUnsupported`, `InboxTuneSessionBranchTests.testOldTowerFeedHidesBranchControls`.
- Writers of the same data: a phone edit or select racing a Mac turn means whoever commits first wins, and the later one is refused with `conflict`. That refusal shows as a visible line in `testStaleConflictShowsAVisibleLine` and `testStaleBranchSelectShowsAVisibleLine`. Mac and phone selecting at the same moment: the last writer wins (the hub's select is idempotent; no phone-side state).
- Wire: `testEditSendsModeAndMessageID`, `testRegenerateSendsModeNoTextNoFiles`, `testRetryGoesAsRegenerate`, `testBranchSelectUsesTuneBranchSelect`, `testRunningMessageIDOnlyWithBranches`.
- Controls: `testWatchmanFeedWithBranchesShowsControls`, `testInboxTuneStaysWithoutEdit`, `testRetryOnlyOnTheNewestFailedReply`.
- `TuneWireTests`: the fixture kind set includes `tune_branch_select`; the edit and select cases round-trip; mode keys are absent for a send; `watchman_tune_feed` decodes.

## Checks
- `make mobile-test MOBILE_FILTER='TuneChatClientBranchTests|InboxTuneSessionBranchTests|InboxTuneSheetTests|TuneChatClient|TuneWireTests|WatchmanQuoteTests|ChatsCenter'` on an iPhone 17 Pro simulator with iOS 26.4: 89 tests, 0 failures. The simulator was created for the run and deleted afterwards.
- `make kit-test FILTER='TuneWire|Fixture'`: pass.
- `go test ./internal/hub/actions/handlers -run 'TestTuneKinds|Tune'`: pass. `go test ./internal/hub/slices/sources -run 'TestTuneFeed_…'`: pass.
- `make lint-swift`: 0 violations (after splitting one multiline-parameters init).
- Go lint: `make lint-diff` over `./...` hit golangci's timeout. A diff lint of the two touched packages (`scripts/lint-go.sh --new-from-rev origin/main` on handlers and sources) found 0 issues.

## Concerns
- `make lint-diff` over the whole tree timed out under load, so only the touched Go packages were linted. The phase gate's `make lint-all` covers the rest.
- Guards were not weakened. `InboxTuneSheetTests` (including `testUnsupportedOpsSendNothing` and `testCopyAndArtifactsWork`) passes unchanged.
- Console scope dropped per owner ask #2622.

## Fix round 1 (commit 1136735e4, on 64fe380a0)

1. **Quota (critical).** Tower: `formTargetTx` reads the target's `error_code` and refuses a regenerate/retry of a `quota_exhausted` reply with the typed `chatstore.ErrQuotaStopped`; `tuneFormPrecheck` answers `invalid_params` "This reply stopped at the provider's usage limit, so it cannot be regenerated — send a new message instead"; the compose child maps it to a non-retryable refusal with the same sentence. Tests: `TestEmbeddedTurn_RegenerateOfAQuotaStoppedReplyIsRefused` (error and partial; nothing written; an edit of the owner message still works), a quota case in the tune refused-modes test. Phone: `rows.canRegenerate` and `canRetry` are false on a quota reply, its siblings switcher stays, and `TuneChatClient` refuses such a regenerate without sending (`testQuotaStoppedReplyOffersNeitherRegenerateNorRetry`). Shared ChatUI got per-row gates `ChatRowActions.canEdit` / `canRegenerate` (nil = allowed, so the Mac is unchanged).
2. **Outbox regenerate.** `testOutboxResendKeepsARegenerate`: kept with mode `regenerate`, message 2 and the key; the wire carries the same; a relaunch waits for it by key; refused after the relaunch, only the reason shows (no text, no edit target).
3. **Branch select.** Chosen behaviour: **dropped on relaunch; idempotent re-tap.** A select is a plain request, never kept in `chat_outgoing`; a lost answer shows "Couldn't send that. Try again." and the next tap sends the same select again (`testLostSelectSaysSoAndATapRepeatsIt`). Ruling followed: the select goes into the sheet's conversation (the one `tune_start`/`watchman_chat_start` answered, else the watched one), `branchConversation(of:)` is gone, the tower validates; a message gone from the record now gets the tower's `not_found` line, not `unsupported` (`testSelectOfAGoneMessageShowsTheTowerLine`).
4. **Notes and goal reports.** The hub's goal-chat feed carries `notes` (ids of shown Watchman notes, `NOT db.NotWatchmanNoteSQL`); Kit `tune.json` gains note row 4 and `"notes": [4]`; `TestTuneFeed_WatchmanPayloadMatchesTheKitFixture` inserts a note and asserts it; `TuneWireTests` asserts `notes == [4]` (it now picks reply 2 by id, the note is last). Phone: no Regenerate/Retry on a note, and Retry looks at the newest non-note message (`testTrailingNoteNeitherGetsActionsNorHidesRetry`).
5. **Recovered draft.** Adoption and the live follow restore `composer.editing` from the kept draft's `editing`, so the next Send is an edit: `testRecoveredEditRefusedAfterRelaunchStaysAnEdit` (refused at relaunch, Send goes as edit of 1) and `testRecoveredEditStillQueuedComesBackAsAnEdit` (still queued, refused while the sheet is open).
6. **Edit over an unsent follow-up — copied from the Mac** (`EmbeddedChatEngine` on wt/3014-mac: `draftBeforeEdit`, Cancel in its editing line). `InboxTuneSession.beginEdit` sets the field aside (once, ignored while a turn runs); a visible "Cancel Edit" row over the composer restores it; an applied edit appends it after anything typed meanwhile; `keepDraft` saves nothing while editing, so the edit text never becomes the chat's draft. One difference from the Mac: an edit the tower refuses stays in edit mode on the phone (the field keeps the edit text), so the set-aside text comes back on Cancel Edit rather than at once. Tests: `testEditSetsTheFollowUpAsideAndCancelRestoresIt`, `testAppliedEditBringsTheFollowUpBack`.
7. **Blank edit with files.** Shared `ChatComposerModel.editKeepsFiles` (the Mac's name; cleared on apply/cancel) makes a blank edit sendable; the phone sets it from the message's attachments (`testBlankEditOfAMessageWithFilesCanSend`). The Mac main chat never sets it, so it is unchanged.
8. **text_cut.** `rows.canEdit = !textCut` (`testClippedMessageHasNoEdit`).
9. **Switching during a stream — found:** the switcher is disabled while a turn runs in the shared `ChatMessageRow.branchSwitcher` (`.disabled(isTurnRunning || neighbour == nil)`), which the Mac's chats and the phone both draw. The phone keeps it disabled; no change.
10. **Minors.** Retry also on a `partial` reply with a retryable non-nil code (`testPartialReplyWithARetryableCodeGetsRetry`); `testRetryOnlyOnTheNewestFailedReply` now runs reply 7 that is in its record. **Wording fix:** while a Mac turn holds the chat, the hub answers `conversation_busy` (the composer's busy line), not `conflict`; `conflict` with the stale sentence comes only after that turn committed and moved the branch (or the Mac switched branches).

Failure modes of the new paths: host closed → offline refusal, nothing sent (existing `testOfflineRefusesWithoutSending`); failure part-way → the refused edit keeps text and edit target; restart → recovered edits stay edits, a regenerate gives back only its reason, a select is dropped; lost answer → turns resend under the kept key, a select says could-not-send and a re-tap repeats it; old tower without `branches` or `notes` → controls off / `notes` empty. Writers of the kept draft: the session (`keepDraft`, never while editing) and the send coordinator (restore on refusal); the coordinator's restore wins and the session follows it only while the field still shows what it last took.

Checks: `go test ./internal/chatstore ./internal/chatengine ./internal/hub/actions/handlers ./internal/hub/slices/sources` ok; `go test ./cmd -run 'Compose|Branch|Regenerate|Quota'` ok; `scripts/lint-go.sh --new-from-rev origin/main` on those packages and ./cmd — 0 issues (one G202 nolint on the constant note clause); `make kit-test FILTER='TuneWire|Fixture'` ok; `make chat-test FILTER='ChatComposerModel|ChatMessageRow|ChatMacShellModel'` ok; `make lint-swift` clean; `make mobile-test` (iPhone 17 Pro, iOS 26.4, temporary simulator deleted) for TuneChatClientBranchTests, InboxTuneSessionBranchTests, WatchmanBranchReviewTests, TuneWireTests, InboxTuneSheetTests, TuneChatClientTests, WatchmanQuoteTests, ChatSendRecoveryTests, RelayChatClientTests — 137 tests, 0 failures (run again after lint).

## Fix round 2 (b22e61169, on 1136735e4)

Findings: `task-13-rereview-1.md` R1–R5 and `task-13-codex-rereview-1.md` P1–P3.

1. LIVE01 (R1, codex 1): `chatengine/tune_feed.go:goalNotesTx` is in `displayOnlyReadersAt` (ids only, display). The `pathRowsTx` reason now names the error code. The guard's logic is unchanged. `go test ./internal/db -run LIVE01` passes.
2. `goalNotesTx` reads only the shown window: `m.id IN (…)` over the page's ids, at most PageSize (R5, codex 7).
3. New test `TestQueryCompose_RegenerateOfAQuotaStoppedReplyIsRefused` (cases: error, partial). It checks `quotaStoppedMessage`, `Retryable` false, no started event, no provider run, nothing written (R3).
4. A recovered edit sets `editKeepsFiles` from the edited message (R4). The message is found in the tune record first, because the shown feed follows a step later, and again on every record change (`snapshotChanged`).
5. Shared ChatUI: `ChatComposerView.fieldConfig` counts `editing != nil && editKeepsFiles` as pending content. The field's verdict is now `ChatComposerField.canSend(text:hasAttachments:config:)` (static), and `testABlankEditThatKeepsFilesEnablesTheFieldsSend` tests it. The Mac never sets the flag, so it is unchanged: `make chat-test` (411 tests) and `make test-swift FILTER='SessionChatViewTests|ChatUIMacRowTests|EmbeddedChat'` (129 tests) pass.
6. An edit refused after the sheet closed: `send()` keeps it as a recovered edit (`keepEdit`) when the composer has left and the edit is still in the field. It stores the text, quotes, target, the notice, and the set-aside follow-up (`ChatDraft.beforeEdit`). The same happens when the sheet closes on an edit that is not on its way. While the edit is on its way nothing is kept; its answer decides.
7. A recovered edit and a follow-up are never merged. `ChatDraftStore.restore(_:conversation:editApart:)` (the relaunch path, for `tune` records) puts the edit alone in `text` and keeps what was there in `beforeEdit`. `adopted` and `draftChanged` put the edit in the field and set the follow-up aside, including text typed while the chat opened. Cancel Edit brings the follow-up back.
8. Cancel Edit is off while the edit is on its way: `canCancelEdit` (`!composer.isSending`) disables the button, and `cancelEdit` checks it. After the edit applies, the follow-up and its quotes come back whole.
9. The edit sets the field's quotes aside (`quotesBeforeEdit`; the edit carries none of them). Cancel Edit gives them back and drops the quotes added during the edit. The edit's start appends them after the field's remaining quotes.

Failure and race notes. There are two writers of the kept draft for a Watchman chat. The session's composer writes while it is on screen; an edit is kept only through `keepEdit`. The coordinator writes on a relaunch restore (`editApart`) and on the off-screen settle of an applied send. The first restore of an edit takes the kept text as its aside. A restore over a kept edit keeps that edit's aside, so the follow-up is never overwritten.

New tests (WatchmanBranchReviewTests):
- `testRecoveredEditKeepsItsFiles`
- `testEditRefusedAfterTheSheetClosedIsKeptAsAnEdit`
- `testEditLeftOpenWhenTheSheetClosesIsKeptAsAnEdit`
- `testRecoveredEditAndAFollowUpTypedMeanwhileStayApart`
- `testCancelEditIsOffWhileTheEditIsOnItsWay`
- `testCancelEditRestoresTheQuotes`

Checks:
- Go: `go test ./internal/db -run LIVE01`, `./internal/chatengine`, `./internal/chatstore`, `./internal/hub/actions/handlers`, `./internal/hub/slices/sources` and `./cmd -run 'Compose|Quota'` pass. `scripts/lint-go.sh --new-from-rev origin/main` on chatengine, db and cmd reports 0 issues.
- Swift packages: `make kit-test FILTER='TuneWire|Fixture'`, `make chat-test` and `make lint-swift` pass; lint-swift was run again after the last edit.
- Mac: the `make test-swift` filter above passes. The first attempt failed at a clang-stat-cache step that printed no reason, while the phone build ran at the same time. It passed after the cloned `.build`'s SDK stat cache was cleared.
- Phone: `make mobile-test`, run on a temporary iPhone 17 Pro with iOS 26.4 and then deleted, covered the round-1 set plus the new tests: 143 tests, 0 failures. The first run failed in `testRecoveredEditKeepsItsFiles` because the record was read before the feed had it. The lookup was fixed, and the run was repeated after the fix.

## Fix round 3

Both codex rereview-2 findings and the Claude rereview-2 minor M3. The scenario: the sheet closes while an edit is on its way and opens again (a second `InboxTuneSession` on the same kept draft).

- **P1 (the newer follow-up wins).** A new rule, `ChatDraft.setEditAside(snapshot:)`, decides what a kept edit sets aside (`beforeEdit`). The store's current follow-up wins: the plain draft's text and quotes, or an aside already kept. The snapshot from the edit's start is used only when the store holds no text or quotes. `InboxTuneSession.keepEdit` uses this rule after a refusal or a close. `takeEdit` passes the follow-up it just took from the store, which is already the newest.
- **M3 (two writers of the aside).** Both writers, `ChatDraftStore.restore(_:conversation:editApart:)` (a relaunch's refusal) and `InboxTuneSession.keepEdit`, now call `setEditAside`. Its doc comment names both of them and says who wins.
- **P2 (an applied edit is left).**
  - The session remembers the recovered edit it took (`adoptedEdit`). When the kept draft stops naming any edit and the field is still on that one (and nothing is in flight), the field leaves Edit mode and gets the set-aside follow-up and quotes back.
  - An edit the owner began here on another message resets `adoptedEdit` and stays.
  - `forgetKeptEdit` clears only a kept edit of its own message, and puts the set-aside follow-up back into the kept text.
  - `endEdit` after the sheet closed no longer writes the left field over the kept draft.
- **Failure cases.**
  - The host closes mid-send: a refusal keeps the edit with the newest follow-up.
  - A failure part-way: an applied edit returns the store to its follow-up whether or not a sheet is open.
  - A relaunch: the restore uses the same `setEditAside`.
  - Writers of the kept draft: the open session (`keepDraft`, `keepEdit`, `cancelEdit`), the session that sent the edit (`keepEdit` on refusal, `forgetKeptEdit` on apply), and the coordinator (`restore`). The rule is that the store's current follow-up wins.
- **Tests** (`WatchmanBranchReviewTests`):
  - `testRefusedEditKeepsTheFollowUpTypedInTheReopenedSheet`
  - `testReopenedSheetLeavesTheEditTheFirstSessionApplied`
  - `testReopenedSheetKeepsItsOwnEditOfAnotherMessage`
- **Checks.**
  - `make mobile-test` on a temporary iPhone 17 Pro with iOS 26.4 (deleted afterwards), same filter set plus the new tests: 146 tests, 0 failures. The first try failed before building: without `OS=26.4` in `MOBILE_DEST`, xcodebuild asked for `OS:latest`. The rerun with `OS=26.4` passed.
  - `make lint-swift` is clean.
  - ChatUI is untouched, so `make chat-test` was not run.

## Fix round 4

Findings: `task-13-codex-rereview-3.md` P2 1–4 and `task-13-rereview-3.md` m1, m2. The scenario: the sheet closes while an edit is on its way and opens again, so two sessions share one kept draft.

Root cause of rounds 1–3: each session kept its own copy of the follow-up (`draftBeforeEdit`/`quotesBeforeEdit`), and the coordinator settled an applied edit by matching the draft's text prefix. Both guessed ownership from text. This round replaces the guessing with structure:

- **The store holds the follow-up.** `ChatDraft.followUp` is the plain draft, or `beforeEdit` while the draft keeps an edit. `beginEdit` writes the field's follow-up there (`keepDraft`) and the session keeps no copy. `keepDraft` writes a field that is out of Edit mode into `followUp`, so a kept edit's words are never written over (m1, codex 1). Each session's field follows `followUp` (`followed` is now a `ChatDraftAside`).
- **Edits are settled by their target.** `ChatDraft.settleEdit(_:)` acts only when the draft keeps an edit of that message. It puts the follow-up back and clears `editing`, `beforeEdit`, `editOwner` and the refusal notice. The coordinator's applied path for a Watchman edit (`request.tune`, mode `edit`) calls it in place of the text-prefix `settle` (codex 2). The main Chats tab still uses `settle`. Cancel Edit, an applied edit and leaving a taken edit all go through one write, `InboxTuneSession.settle(_:ahead:)`: settle the target, put the added text and quotes ahead of the follow-up (`putAhead`), and set the field from the store.
- **The kept edit records who took it.** `ChatDraft.editOwner` is the session that took it into its field (`takeEdit`). A session never takes back an edit it owns and let go: it began an edit of another message, then cancelled or sent that one (codex 1). A new kept edit has no owner: a relaunch's `restore` sets none, and a `keepEdit` of another target clears it. Only a visible session takes a kept edit; a session shown again catches up through `draftChanged`.
- **Text typed after Send survives a closed sheet.** `endEdit` passes the composer's remainder and new quotes to `settle(ahead:)` whether or not the sheet is open, so they are merged into the store's current follow-up (codex 3).
- **A taken edit applied elsewhere keeps local additions.** `takenEdit` records the message and the words and quotes the field took. When the kept draft stops naming that message, the field leaves Edit mode. The words past the taken text (all of the field when it was rewritten) and the new quotes go ahead of the follow-up (codex 4, m2).
- **Removed:** `draftBeforeEdit`, `quotesBeforeEdit`, `adoptedEdit`, `followedQuotes`, `forgetKeptEdit`, `clearEditStash`, and `setEditAside`'s snapshot parameter.

New tests (`WatchmanBranchReviewTests`):
- `testCancelEditOfAnotherMessageLeavesTheKeptEditAlone` and `testAppliedEditOfAnotherMessageLeavesTheKeptEditAlone` (item 1, m1)
- `testAppliedEditKeepsAFollowUpThatStartsWithItsWords` (item 2)
- `testTextTypedAfterAnEditWasSentSurvivesTheClosedSheet` (item 3)
- `testReopenedSheetKeepsWhatItAddedToTheAppliedEdit` (item 4, m2)

Checks:
- `make mobile-test` on a temporary iPhone 17 Pro with iOS 26.4 (created with simctl and deleted afterwards). Filter: the earlier rounds' set plus the main-chat draft classes (`ChatSendTests`, `ChatAttachmentAndCopyTests`, `TuneChatClientAttachTests`). Result: 182 tests, 0 failures. It ran again after the lint fix, with the same result.
- `make lint-swift`: 0 violations. The first run flagged three `prefer_self_in_static_references` in `ChatDraftAside.after`; those are fixed.
- The Mac and the shared ChatUI are untouched, so `make chat-test` and the Mac filter were not run.

## Fix round 5

Findings: `task-13-rereview-4.md` I1, m1, m2, m3 and `task-13-codex-rereview-4.md` P2 1–2. This is the last round.

- **I1 (one kept-edit slot).** `ChatDraft.makeRoomForEdit(_:)` runs before every write that keeps an edit (`InboxTuneSession.keepEdit`, `ChatDraftStore.restore(_:conversation:editApart:)`). A kept edit of another message gives way, and its words and quotes go ahead of the follow-up (`ChatDraftAside.after`), so nothing typed is dropped (CHAT-01). `settleEdit` now records its message in `ChatDraft.settledEdits`, and a new kept edit of a message takes it out again. A field leaves a taken edit only when the store settled that message (applied or cancelled by its id). When the edit was only replaced by another message's edit, the field stays on it with its words. Test: `testAReplacedKeptEditStaysInTheFieldThatTookIt` (the review's exact sequence), and the restore half in `testARelaunchKeepsAReplacedEditsWordsAndAPlainSendApart`.
- **Codex P2-1 (settle overwrote an edit taken during its write).** `InboxTuneSession.settle(_:ahead:)` reads the composer again after the store write. When that write's `draftChanged` gave the field another message's kept edit, the field keeps that edit's words and target, and the follow-up (with the added text) stays set aside in the store. Test: `testAnEditTakenWhileTheFieldSettlesKeepsItsTarget` (an applied edit with text typed after Send, while a relaunch restored an edit of 5).
- **Codex P2-2 (fallback settle of a plain Tune send).** The coordinator's applied path settles a plain `tune` send against the follow-up (`ChatDraft.settleFollowUp`), so a sent follow-up leaves `beforeEdit` and the kept edit's words are not cut. With no kept edit this is the same as `settle(sent:)`. The main Chats tab still uses `settle(sent:)`. Test: `testAPlainSendAppliedAfterTheSheetClosedLeavesTheKeptEditAlone`.
- **m1 (key of an unanswered message).** `ChatDraftAside` now carries `clientKey`. `followUp` reads and writes the plain draft's key, and `setEditAside` moves it into `beforeEdit`. `keepDraft` writes the composer's key into the follow-up, and `settleEdit` gives it back. `adopted` keeps the aside whole when nothing was typed meanwhile. `setField` gives the composer the key (`absorb`), so the next Send repeats it. `ChatsCenter.dropLateApplied` also clears a matching key from `beforeEdit`; the main chat never has one, so its path is unchanged. `after(_:)` merges carry no key. Test: `testAnUnansweredMessageKeepsItsKeyBesideAKeptEdit`.
- **m3 (relaunch, a plain send after a kept edit).** `ChatDraftStore.restore` with `editApart` and a kept edit puts a plain send ahead of the follow-up and leaves the edit's words and target alone. The main chat's branch is unchanged. Test: `testARelaunchKeepsAReplacedEditsWordsAndAPlainSendApart`.
- **m2 (fixed).** `InboxTuneSession.notice` hides the kept edit's refusal in the session that let that edit go (`editOwner == id`) while its field is off it. A sheet that has not taken the edit still shows the refusal. Test: `testALetGoEditsRefusalIsNotShownOutOfEditMode`.

Documented limits (left as they are):
- Suppose a field stays on a taken edit after another message's kept edit replaced it, and then sends that edit and it applies. The replaced words the store moved into the follow-up stay there. They show up as text in the follow-up and are never sent on their own. A duplicate is the price of never dropping text.
- After Cancel Edit, a field that let its edit go does not take an unowned kept edit of another message at once, because the settle wrote nothing. It takes that edit on the next change or when the sheet is shown again.
- `ChatsCenter.keepLateReturn` (shared with the main chat) still merges a queued message that comes back after the sheet closed into `text`, even while the chat keeps an edit. That path was not in this round's findings.

Checks:
- `make mobile-test` on a temporary iPhone 17 Pro with iOS 26.4 (created with simctl and deleted afterwards). Filter: round 4's set plus the new tests (`TuneChatClientBranchTests|InboxTuneSessionBranchTests|InboxTuneSheetTests|TuneChatClient|TuneWireTests|WatchmanQuoteTests|ChatsCenter|WatchmanBranchReviewTests|ChatSendTests|ChatAttachmentAndCopyTests|TuneChatClientAttachTests`). Result: 152 tests, 0 failures, the six new tests included. `ChatAttachmentAndCopyTests`, `TuneChatClient` and `ChatsCenter` name no class, so they select nothing. Round 4's count of 182 must have come from a wider selection. Because this round touches `ChatsCenter.dropLateApplied` and the coordinator, a second run covered `ChatsCenterTests|ChatKeptDraftTests|ChatSendRecoveryTests|ChatDraftFileChipTests|RelayChatClientTests|TuneChatPaneTests|WatchmanSheetTests|ChatComposerPhoneTests`: 89 tests, 0 failures.
- `make lint-swift`: 0 violations.
- The Mac and the shared ChatUI are untouched.
