# AI chat on the iPhone, over the relay

The phone's **Chats** tab shows the same conversations as the Mac's AI Chat: list, search, pin, rename and delete with Undo, the whole history by paging, branches, regenerate, edit, attachments, quote-reply, approvals, artifacts and sources. Every turn runs on the Mac, in the daemon's one chat engine, whichever device started it, and streams to both. It is relay only: on iCloud the capability is off.

Spec: `docs/superpowers/specs/2026-11-15-iphone-chat-design.md` (the unified chat overrides its lease, hub runner and Desktop parts). Guide: [iPhone: AI chat](../guide/features/iphone-chat.md). Contracts: CHAT-01, CHAT-02, CHAT-03, CHAT-05 and LIVE-01 in [chat.md](../inventory/chat.md).

Related notes:

- [unified-chat.md](unified-chat.md): the engine, its pool, the shared `ChatUI`, parts and fixtures. Read it before changing a turn or a view.
- [iphone-chat-tune.md](iphone-chat-tune.md): the Inbox's Tune sheet and the Watchman chat on the phone.
- [go-hub-alerts.md](go-hub-alerts.md): the `chat_answer` push.

## Who writes what

- **Chat rows:** only the daemon's engine (`internal/chatengine` over `internal/chatstore`). The hub's `chat_*` handlers call it in process. The Mac calls it over `chat.sock`.
- **One turn per conversation.** The engine refuses a second turn from its in-memory turn table, then claims the conversation's `chat_turn_leases` row in the turn's start transaction (owner `hub`, id `LeaseOwnerID`, 15 s heartbeat, stale after 60 s). No other program claims a row; the Mac app starts its turns through the engine.
- **What else the row carries:** the running state that the list and the feed show, a Stop (`cancel_requested_at_ms`), and the turn that a restarted daemon replays into its session, or marks `session_lost` when the session is gone.
- **The phone's own state:** drafts, kept sends and the offline copy, in the phone's files only.
- **The grant:** `devices.chat_allowed` in the hub's sidecar.

## When the tab works

- **Capability.** The heartbeat's `capabilities.chat` is `on` or `off` with a `chat_reason`. `hubRuntime.chatAvailable()` checks in this order: MobileSync `workbench_only` gives `policy`, no sources or no engine gives `runner_down`, not on the relay gives `not_relay`. Every `chat_*` handler refuses with `not_supported` when chat is off. Chat sources publish only under MobileSync `allowed`.
- **An old Desktop's flag.** `chat_lease` on `desktop_heartbeat` and `hub desktop heartbeat --chat-lease` are accepted and ignored.
- **Grant.** `chat` is on by default for every phone (`devices.chat_allowed DEFAULT 1`). `LinkDevice` keeps it over a re-link; the pairing sheet's `grants` then write the owner's choice. The `device_grant` record carries `chat` on every row, and a missing key reads as allowed in the Kit.
- **Changing it.** `watchtower hub allow <device> chat [--revoke]`, or the **Chat** switch in Settings → Mobile, which runs the same verb. There is no `deny`. `hub phones --json` prints `chat_allowed`.
- **A revoke covers one phone's actions, not its copies.** All phones share one data key, and the chat records are published while any linked phone has the grant (`AnyChatPhone`). Publication stops only when the last one loses it.
- **Approvals** need the `permissions` grant too. Without it the card says to approve on the Mac.

## Main chats only

The phone reaches a conversation only while `context_type IS NULL`. A Discuss or other embedded chat is absent at every entry point:

- `chatstore`: `ConversationExists`, `Pin`, `Rename`, `Delete`, `SelectBranch` and `SaveAttachment`, so the actions and the attachment intake answer `not_found`.
- The `chat_feed` and `chat_page` reads.
- The `chat_answer` push.
- `chat_action_answer`, which answers `not_found` for an action of another conversation.

The Inbox's Tune chats and the Watchman chats use their own kinds ([iphone-chat-tune.md](iphone-chat-tune.md)).

## Actions

The handlers are `internal/hub/actions/handlers/chat*.go`.

- **Kinds:** `chat_new`, `chat_turn`, `chat_cancel`, `chat_feed_request`, `chat_page`, `chat_search`, `chat_read`, `chat_branch_select`, `chat_manage`, `chat_action_answer`, and the pickers' `chat_entity_search` and `chat_skills_list`. A turn is at most 32 000 runes and echoes `received` first. The order rules are in `NonIdempotentKinds`.
- **Refusal reasons of their own:** `conversation_busy`, `attachment_missing`, `changed`.
- **Attachment upload.** `chat_attachment` is a sealed upload frame, not an action. It names the sending phone in `device_id`; the hub fails one without it as `device_not_linked`. The phone's `ChatUploadLedger` stamps the linked id it shares with the outbox and sends nothing without one.
- **Attachment intake** (`IntakeChatAttachment`): download, decrypt in memory, the Mac's validator, a 0600 file, then `applied` with `attachment_id`.

### Answering an action card

`chat_action_answer` carries one of these answers:

- **Approve** goes through `Registry.ApproveSeen` with the shown `args_sha256`. **Reject** goes through `Registry.Reject`. Only the registry writes approvals (a guard test holds this).
- **`retry` and `dismiss`** follow the Inbox's rules through `inboxfeed.RetryAction` and `inboxfeed.DismissAction`. A repeated dismiss answers `already` and writes nothing. The phone sends them only when the heartbeat has `chat_actions: "retry_dismiss"`, and never queues them while the hub is away.
- **`always`** (Allow always on a built-in call) is offered only when the heartbeat has `builtin_always: "on"`. On an older hub the card has Allow and Deny.
- **`answer`** carries the option and the sites of a `browser_grant` card, with approve only. The hub refuses it for another tool, with an unknown option or field, over 8 KiB, or with an `answered_by` mark. It adds the owner's mark itself (`agentbrowser.PhoneGrantAnswer`, `Registry.OwnerPatch`).
- **An older hub and `answer`.** No heartbeat key announces `answer`. An older hub ignores it and refuses the bare approve, so the card stays pending and shows the refusal.

Approved actions that do not belong to a session apply in a hub goroutine. A stopping hub refuses to start one; the row stays `approved` for `actions apply`.

## Slices

- **Kinds:** `chat_list`, `chat_feed`, `chat_page`, `chat_search`. The list holds the newest 200 conversations.
- **Row state**, in the Mac's order: waiting (any pending `agent_actions` row of the conversation) wins over answering.
- **Watches.** An open chat is watched for 5 minutes and the phone repeats the request every 60 s. A prefetch holds 2 minutes and never counts as the phone looking at the chat, so it does not silence a push.
- **Record size.** Each record is at most 600 000 bytes encoded, for any input. The cut order is oldest messages, artifact contents, message text (marked `text_cut`), then steps and actions.
- **Labels.** Titles, names and error messages are clipped at 200 graphemes (`maxLabel` in `internal/chatengine`). An artifact with a longer key is left out of the feed, because keys must stay exact; the phone then shows the draft from the message's fence.
- **Time-only changes.** A 5 s timer (`chatTimer`) republishes what time alone moves: an expired watch, a turn lease that went stale, a grant change, a Tune chat's lock, the capability.
- **Search** is `internal/db/chat_search.go`, over the titles and the message text.

## The phone app

Code: `WatchtowerMobile/Sources/Features/Chats/`. What is inside a conversation and a list row is drawn by the shared `ChatUI`; the phone adds `PhoneChatStyle`, `RelayChatClient` and `ChatWireKitConformances`.

- **Gate.** `ChatsGateModel` decides what the tab shows: needs an update, turned off by policy, needs Relay, not allowed, unavailable, loading, away, error, empty, offline or ready. The copy is `ChatText` in `TowerText.swift`.
- **List.** `ChatListModel` shows an Undo bar for 5 s and sends the delete only when it ends. A refused delete brings the row back.
- **Conversation.** `RelayChatClient` sends the open request, repeats it every 60 s and waits 30 s for a record before it says so. Pages are joined by `before`. `chat_read` goes only for the newest complete answer while it is visible.
- **Never queued offline:** sends, Stop, Regenerate, Edit, branch arrows and row actions.
- **Not on the phone:** project editing, artifact comments, Add to Knowledge, `continue`, move, archive, discard, warm and session retire answer `unsupported` on the phone. They have no relay kind.
- **Ask about this** opens a sheet with selectable text, not a selection in place. The quotes go out with the next message through `ChatQuoteReply.compose`.

### Sending

- **Steps.** `ChatSendCoordinator` sends `chat_new`, then the uploads one at a time, then `chat_turn`. A `chat_outgoing` row keeps each send across a kill, so CHAT-01 holds on the phone.
- **No echo for 120 s.** The coordinator calls `ActionOutbox.withdraw(actionID:)` first. It takes back a queued `chat_turn` only while the hub cannot have it. Only `.withdrawn` returns the text with "Couldn't send that".
- **Any other result** (`.onItsWay`, `.notWaiting`, or a throw) leaves the bubble with "Waiting for your Mac…" and keeps the text out of the composer: the hub may still apply the turn, so offering the text would invite a duplicate. A late applied echo marks it sent. A late refusal returns the text with its reason.
- **After a relaunch** the coordinator adopts a queued `chat_turn` that the kept send never recorded, matched by conversation, text and mode (`QueuedChatAction`).
- **Residual.** The app is killed between the outbox write and the recording of the turn id, and the hub applies the turn while the app is dead. Nothing is left to match, so the phone says "Couldn't send" for a message that was sent.

### Drafts and files

- **Limits.** 4 images a message (`ComposerAttachment.imageLimit`, shared by the **+** menu and paste) and 32 files a message (the hub's `maxTuneAttachments`), checked on attach and at send. The Mac has no file-count check. `ChatAttachmentPrep` turns HEIC into JPEG and shrinks an image over 5 MB. `ChatAttachmentLimits` is the Mac's validator.
- **Paste.** The field is `PastingUITextView`. Its menu offers Paste without reading the clipboard, so iOS asks nothing before the tap. As on the Mac (`PasteClassifier`), text wins over an image unless it is blank or only a link. png, jpeg, gif, webp and heic stay as they are; any other image becomes PNG.
- **One store.** Main, workchat and Watchman chats share `ChatDraftStore`. An applied send removes only the files it carried (`removeSent`); one added meanwhile stays. A refused send's `restore` puts its files ahead of the newer ones.
- **Across a relaunch.** The draft's files are kept per conversation in `chat_draft_files` of the offline copy; the draft's text is not. An uploaded file comes back as uploaded. One not uploaded comes back while its staged file exists, under a fresh upload id. A kept send found applied takes its files out of the draft (`removeDelivered`).
- **Expired files.** The app does not guess by age that the tower swept an upload. The next send's `attachment_missing` drops the turn's files (`dropSent`) with "Attached files expired — attach them again" and keeps the text.

### Reading offline

- **`ChatOfflineCopy`** is its own GRDB file per hub, `chat-copy.sqlite`, deleted with the link. It holds the chat text in the clear under file protection `completeUntilFirstUserAuthentication`: readable from the first unlock after a restart, also while the phone is locked.
- **Its limit** is 200 MB, evicted by chat: first the chats that were only prefetched (oldest save first), then the least recently opened. An eviction drops the feed and the pages and keeps the row with its prefetch time.
- **A file that does not open** leaves the tab on an in-memory copy with the line `ChatText.copyUnavailableLine`.
- **A kept send that no longer decodes** is logged by error type and client key, then deleted. A read that fails deletes nothing.
- **`ChatPrefetcher`** asks for the 20 most recent chats, one at a time, once per chat per hour, only in the foreground with the hub reachable.

## The messenger look

Spec: `docs/superpowers/specs/2026-12-26-iphone-chat-messenger-look-design.md`. Every difference from the Mac is a member of `ChatUIStyle` whose default is the Mac's way; `PhoneChatStyle` sets the phone's.

- **Clean bubbles.** The owner's message is white on the accent colour; a reply is grey and as wide as its text. No row has buttons under it. A message with versions has the line "Version 2 of 2". "Worked" is a quiet line above the answer (`stepsFirst`), an error is part of the reply's bubble (`errorCard`), and Send and Stop are one round button (`sendStopButton`).
- **Message menu.** A press of 0.4 s lifts the pressed piece over a blurred chat with the menu under it (`actionsInMenu`, `chatMessageMenuHost`). How it works: [unified-chat-composer.md](unified-chat-composer.md) "The message menu and the title menu".
- **Where a press opens it.** A whole bubble with its links, code and tables, an artifact, and a part's fallback card. A question, an approval and "Worked" have controls and selectable text, so only their title takes the press. In "Other…" the press gives the field's own Paste.
- **Title menu** (`ChatTitleMenu`, `routingInTitle`). A tap on the title picks the model and, until the first message, the project. With nothing to choose the title is plain.
- **Lines over the field** show only what is off (`ChatRoutingModel.phoneLines`). The routing status comes with the `chat_list` record; the phone's model has no `onRefresh`, so the composer's refresh hooks do nothing.
- **Limits.** A steps list that folds at the end of a turn while partly on screen moves the text up. The menu has no opening animation.

## Demo chats

"Try the Demo" has no Mac, so `DemoChatHub` (`WatchtowerMobile/Sources/App/DemoChatHub.swift`) answers the tab on the device. `HubSession` builds it in the demo only (`makeDemoChats`).

- **Writes.** A send queues the action as usual; the hub writes the reply records through the demo hub's sealing transport and echoes `applied` with the keys the coordinator expects. The writers are the launch seed and this hub, through one seq allocator, one answer at a time.
- **Answers.** A turn appends the question and a fixed answer. Edit and regenerate drop what follows the named message. Stop, pin, rename, delete, a version switch and a routing pick work. A staged file counts as uploaded at once; no bytes are kept.
- **Approvals stay unanswered:** the demo grant has `permissionsAllowed` off.
- **Failures.** A failed save, a chat the demo does not have (`not_found`) and unreadable params echo `failed`, and the state is put back. The Tune kinds are refused at once. There is no prefetch.
- **State** is in memory and restarts from the seed. The replica on disk may hold the last launch's feeds and searches until a chat opens or a query is asked again. New chat ids start from the launch time.
- **Checking the look by hand.** The "Release notes" chat (`DemoSeed+Chat.swift`) holds one of each piece the messenger look draws.

## Limits

- A chat's project is fixed after the first message. The model can be picked between turns. An edited message keeps its attachments on the original.
- Offline, only chats opened or prefetched can be read, as far as their pages were loaded. Search over message text needs the Mac.
- The phone's steps line shows the hub's step summary or source kinds, not the Mac's tool catalog names.
- **The approval card** has no editing and no Approve all. A clipped Confluence edit shows no diff but may be approved, pinned to the args digest. The full list is in the limits of [unified-chat.md](unified-chat.md).
- **An html artifact runs no JavaScript on the phone.** A script's link click would preconnect to the link's host, and the switch against that (`WebKitLinkPreconnect`) is private API that App Store review refuses, so it is compiled for macOS only. A tap on a link out of the page is stopped before WebKit activates it (`SandboxedArtifactWebView.deadLinks`), since that preconnects with no script at all; in-page `#` links work. WebRTC stays removed in the page and in an `about:blank` iframe.
- **Attachment intake is not claimed `begun`.** A hub crash between the file commit and the echo can leave one extra pending attachment row (the file is deduplicated by hash). `ai session` enforces the 30 MB encoded cap per message at send; `chat_turn` does not.
- **Draft files.** A queued message's frozen files are not kept. A staged file that iOS purged from the temporary folder is gone after a relaunch, with no line. A deleted chat's row stays until that id's draft changes. The file cap on a queued message is checked when its turn starts.
- **iOS 26.4 (simulator, debug build).** The feed's `LazyVStack` can loop in its own layout at 100 % CPU while something reads the accessibility tree. UI tests that drag the feed therefore run on iOS 27. VoiceOver, Voice Control and Switch Control were not tried.
- Small known gaps: a restored send may keep the URL of a deleted staged file; sealed upload files stay until unlink; a grant record with no `chat` value ignores a real `device_not_allowed` refusal (older hub only).

## Dual paths and fixtures

The fixtures Go and Swift share for the chat are listed in [unified-chat.md](unified-chat.md) "Go and Swift fixtures". For this feature:

- `WatchtowerKit/Tests/Fixtures/workbench/chat_list.json`, `chat_feed.json`, `chat_page.json` and `chat_search.json` in the same folder: the hub's records, read by `ChatSliceMirrorTests`.
- `WatchtowerKit/Tests/Fixtures/chat/actions.json`: `TestChatActionsFixture`, `ChatActionParamsTests`, `ChatWireKitConformancesTests`.
- `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`: the grant, the heartbeat and `action_effect_kinds`.
- `internal/chatstore/testdata/attachment_limit_cases.json`: the attachment rules on both sides (`ChatAttachmentLimitsTests`).
- `internal/hub/secure/testdata/go-sealed.json`, case `chatAnswerPush`.

## Tests

- **Go:** `internal/chatstore`, `internal/chatengine`, `internal/hub/actions/handlers`; in `internal/hub` `TestChatCapability_*`, `TestChatTimer_*`, `TestChatWiring_*`, `TestChatPush_*`; in `internal/hub/link` `TestChatGrant_*`; in `internal/db` `TestChatSearch_SharedCases` and the LIVE-01 list `displayOnlyReadersAt`; in `internal/tools` `TestReject_OnlyAPendingRow`.
- **Mac and Kit:** `MobileSettingsChatToggleTests`, `ChatAttachmentUploadTests`, `WorkAlertChatAnswerTests`.
- **Phone:** `ChatsGateModelTests`, `ChatSendTests`, `ChatSendRecoveryTests`, `RelayChatClientTests`, `NotificationRouterChatTests`, `PhoneArtifactChat05ScanTests`, `PhoneArtifactWebRTCTests`, `DemoChatHubTests`.
- **Shots:** `SHOTS_ONLY=chat make mobile-shots`; the Desktop's `settings-mobile-phone-chat`.
