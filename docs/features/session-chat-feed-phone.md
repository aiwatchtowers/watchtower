# The session chat on the iPhone

The iPhone shows the newest part of a session's [feed](session-chat-feed.md). The hub reads the feed only while the phone asks for it, keeps the payload in memory, and sends it sealed through the owner's transport: iCloud or the Relay server, with the same request and expiry rules on both. Transport: [mobile-companion.md](mobile-companion.md), [relay-client.md](relay-client.md). Why it opens fast: [session-chat-feed-speed.md](session-chat-feed-speed.md).

Specs: [chat on the iPhone](../superpowers/specs/2026-10-18-session-chat-iphone-design.md), [fast open](../superpowers/specs/2026-12-08-mobile-workchat-fast-open-design.md), [live feedback](../superpowers/specs/2026-12-13-phone-live-feedback-design.md). Contracts: FEED-05 (the hub's side) and FEED-06 (the phone's kept copy).

## Where the code is

| Piece | Where |
|---|---|
| Payload, caps, runner, slice | `internal/hub/slices/sources/session_chat.go` |
| Request handler | `internal/hub/actions/handlers/chat_request.go` |
| Kit model | `WatchtowerKit/Sources/WatchtowerKit/Models/SessionChat.swift`; `SessionChatRequestParams` in `WorkbenchActionParams.swift` |
| Phone | `WatchtowerMobile/Sources/Features/Workbench/`: `WorkchatView.swift`, `WorkchatModel.swift`, `SessionChatView.swift`, `SessionChatViewModel.swift`, `SessionInputSender.swift` |

## The request and the watch

Opening a session's chat queues the action `session_chat_request` `{session_id?, subagent_id?, tool_use_id?}` on the record `terminal_session-<id>`. It needs no grant, because it only reads. `SessionChatRequester` repeats it every 60 s while the screen is open.

- A subagent request carries both ids: `subagent_id` names the record, `tool_use_id` is what `--subagent` takes. One without the other, or a `session_id` that differs from the record, is `invalid_params`. An unknown session answers `unknown_session`.
- The handler answers at once and opens a **watch** that ends 5 minutes after the phone asked (`created_at`), at most now + 5 minutes. A request older than that opens no watch.
- While a watch is open, the hub reads the feed every 3 s for a live session and once for a finished one, each read bounded at 30 s. A hook state change and an applied `session_input` start a read at once. No two reads of a feed are closer than 750 ms (`MinGap`).
- A change from one tool to the next, or agent text in the middle of a turn, comes with the regular read: the state writer does not write working → working.

**Repeats.** The phone queues no repeat while an earlier request for the same chat, queued **by this app process**, still waits in its outbox. The requester holds the ids it queued in memory and drops each after 240 s on a monotonic clock. A row it does not know covers nothing, whatever its `created_at` says: a stepped clock, or a row that an earlier process left behind, must not block the first ask of a relaunched app. The hub takes the second request as a repeat: `ChatWatchRegistry.Watch` keeps the first watch and extends its end.

**Writers of these rows:** the requester queues them, `ActionOutbox` sends, resends and clears them; the hub only reads.

## The payload

Record `session_chat-<session id>`, or `session_chat-<session id>-<agent id>` for a subagent.

- Kinds: owner, agent, ask answer, Watchtower line, brief, subagent marker, separator (`phoneFeedKinds`). Events, peers and anything newer are dropped before the cut and not counted.
- Caps: the newest 300 entries, 4000 characters an entry (`text_clipped`), 200 for titles and descriptions, 600 000 bytes. The oldest entries go first, and `entries_more` counts them.
- It carries no clock, so an unchanged feed is byte-identical and is not sent again.
- **In memory only.** The payload is never written in the clear, not in `watchtower.db` and not in the hub's sidecar. Only the sealed record waits in the transport queue.
- When the watch ends, the record leaves the slice and the publisher deletes it from the zone (iCloud or Relay). A failed delete is retried, and a hub that restarted deletes the record once it can publish (a save whose outcome it never learned is the exception, see [Go hub publishing](go-hub-publishing.md)). Stopping the runner, or no linked phone, drops every payload.
- The kind is urgent: it is published right after the asks. A stored payload that differs nudges the publisher (150 ms, at most 1 s, [go-hub.md](go-hub.md)).

**`activity`** is in the full payload of a live main chat only: `{turn_active, turn_at?, current?, latest?}`, each action `{tool, summary, started_at?, completed_at?}`. It never carries `observed_at`, steps or agents, so an unchanged chat still encodes to the same bytes. `latest` stays after the turn ends. A failed activity read keeps the entries and drops the key.

## The screen

`WorkchatView` over the pure `WorkchatModel` is the session's screen: the header with one state line, the entries, the phone's own lines, the permission card, the open asks, and the composer. The report and timeline are in the actions menu.

- **Waiting:** "Asking your tower…", after 60 s "Your tower has not sent this chat yet. Is it awake?".
- **Opens at the newest entry**, also when the record lands late or a tail grows into the full chat. `BubbleFeed` draws the items newest first ([unified-chat-feed.md](unified-chat-feed.md)).
- The phone keeps its reading place per session. With a place older than the tail it waits for the whole chat and opens there, unless the reader typed. A place older than the newest 300 entries opens at the end.
- A reader further up is never pulled down by a line that goes by itself or by a turn he did not start.
- **Agents:** no rows in the feed. The toolbar's button shows the working count, or "✓ N" when only finished ones remain, and opens the agents sheet. A row opens the subagent's own read-only chat. A marker without `tool_use_id` or `agent_id` has no link. Only markers inside the payload are known. A Codex session never shows the button, because its markers live only in the feed's `subagents` list.

**The composer** is on the session's chat only. A line typed from a subagent's screen would reach the main agent. It needs a device that may type and a session that takes lines from the phone (`takesFromPhone`, from the harness capability `PhoneInput` that the hub publishes). Else the bar says why (`SessionInputModel.TypingHint`): the phone's own toggle is off, the tower has not allowed it yet, or "Write to this session on the tower."

- During a permission prompt nothing is sent.
- Each line on its way shows how far the tower got; a held one shows why, with **Cancel**; a refused one shows the tower's message.
- After the tower applied it, a line stays as a local bubble until an owner entry with the same text arrives, or 90 s pass. A line applied while the agent worked reads "Queued · the agent reads it at its next step".
- **Agent took it** shows under a submitted line once the hook shows Working since about the delivery (2 s lead). A queued, typed or stale line never claims it (`WorkchatLineProgress`).

**The live row** (`WorkchatLiveLine.swift`) shows the current tool, `Last · <tool> · <summary>` between tools, or "Thinking…" when a turn runs without a known tool, with a timer. It shows for a session without a composer too.

- It hides when `activity` says that no turn runs and there is no current tool.
- Over a kept copy the hook's Working wins over the copy's "no turn", unless the state glyph is `person.2.fill` or `hourglass` (background work): then it hides.
- Stale (the tower away, or a kept copy), the timer becomes "as of <time>": the time of the data itself. Only the "Thinking…" fallback takes the later of that and `state_at`.

## The kept copy

The phone keeps the last sealed chats (`kept_chats` in `ReplicaStore`) and shows one at once while the fresh record is on its way.

- The envelope is copied as the hub sealed it, in the transaction that marks the row indexed. At most 20 chats and 7 days. An indexing pass with nothing to open still removes expired ones.
- A record deleted before it was indexed waits as ciphertext in `kept_candidates` (at most 100). Only `session_chat` rows and rows of an unknown kind go there, so no other kind takes a chat's place.
- `SessionChatViewModel.readShown` reads the replica row first, else opens the kept envelope into memory. The screen says "as of N min ago" under it. The fresh record replaces it in place; a record deleted under an open screen leaves it.
- A replica row that cannot be opened (`EnvelopeError`) counts as absent, so the kept copy shows. A locked keychain or a missing key still throws: that is waiting, not gone, and it drops nothing.
- A kept copy on screen is checked again at its 7 days and leaves. One that no longer opens is dropped.
- Over a kept copy the agents button shows no working count, and the 60 s wait still runs.
- The kept row is ordered by `(epoch, seq)` **unsigned**, because `seq` is the bit pattern of a u64.
- The ask screen reads the record only, never a kept copy.

**When the tower removes this phone** (`HubSession.freeze(as:)`), `dropAllKeptChats()` empties both tables and truncates the WAL (tried again while a reader keeps it busy; a failure never stops the freeze). It sets the latch `kept_chats_stopped`, which every later write checks, so a fetch in flight keeps nothing. The rest of the frozen replica stays readable until Forget. A change of the replica format drops both tables. After a key drop the copy goes at the next chat write.

## Limits

No search, no paging, no steps of a turn. No chat of a session the owner did not open. No copy beyond the replica record and the kept ciphertext.

## Tests

Hub: `session_chat_test.go`, `session_chat_relay_test.go` (the delete reaches the Relay server), `session_chat_activity_test.go`, `TestFeed05_MatchesKitFixtureKeys`. Kit: `KeptChatsTests`. Phone: `SessionChatWiringTests`, `WorkchatAgentsTests`, `testTheFreezeDropsTheKeptChats`, `testAPlaceBeforeAWorkchatsTailWaitsForTheWholeChatUnlessTheReaderTypes`, `testARequestAnEarlierProcessLeftQueuedDoesNotCoverTheFirstAsk`, `testASlowEnqueueDoesNotStretchTheRowsCover`.
