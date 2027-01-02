# Unified chat

The main AI chat has one writer, the Go engine in the daemon. The Mac reaches it over `chat.sock`, the iPhone through the hub over the relay, and both draw a conversation with the same SwiftUI package. A turn started on one device streams live on the other, with the normal Stop.

Spec: `docs/superpowers/specs/2026-11-16-unified-chat-design.md` (§14 overrides earlier sections). Contracts: CHAT-01..06 and LIVE-01 in [chat.md](../inventory/chat.md). Guide: [AI chat](../guide/features/ai-chat.md), [iPhone chat](../guide/features/iphone-chat.md).

## Parts of this note

| File | Sections |
|---|---|
| this file | Architecture, Lifecycle, v1 limits, Go and Swift fixtures, Tests |
| [unified-chat-socket.md](unified-chat-socket.md) | chat.sock, Events, Operations, Repeated sends, Parts and fallbacks, Approval payload |
| [unified-chat-helpers.md](unified-chat-helpers.md) | Helpers of an answer, "Who asked", the Mac's live line, helper view and left panel, approvals settled by another process |
| [unified-chat-composer.md](unified-chat-composer.md) | The composer, chips and lists, Send while the assistant answers, the routing pill, the message menu and the title menu, the provisional owner bubble, Watchman chats on ChatUI |
| [unified-chat-feed.md](unified-chat-feed.md) | Feeds laid out from the newest end, blank feed probe and repair |
| [unified-chat-reading-place.md](unified-chat-reading-place.md) | A chat opens where it was left |

Close neighbours: [chat-redesign.md](chat-redesign.md) (the Mac shell), [iphone-chat.md](iphone-chat.md) (the phone), [embedded-chat.md](embedded-chat.md), [session-chat-feed.md](session-chat-feed.md), [chat-workbench-parity.md](chat-workbench-parity.md) (tools, built-ins, sandbox).

## Architecture

```
Mac app: ChatUI -> SocketChatClient --chat.sock--> chatengine.Server -+
iPhone:  ChatUI -> RelayChatClient --relay--> hub actions/slices -----+--> chatengine.Engine --> ai session (v2)
                                                                       (one writer)  `--> chat_* rows
```

- **Engine.** `internal/chatengine` wraps `internal/chatstore`: the session pool, the runner, the turn lock of each conversation (in memory; a second turn gets `busy`), the live state of each running turn, the subscription fan-out and every operation. It imports no hub package. Peer checks live in `internal/platform`, wire times in `internal/wiretime`.
- **Rows it alone writes.** `chat_conversations`, `chat_messages`, `chat_turn_steps`, `chat_turn_helpers`, `chat_turn_helper_events`, `chat_artifacts`, `chat_attachments`, `chat_projects`, `chat_project_sources`, `chat_knowledge_artifacts`, `chat_artifact_comments`, and the chat-born `ideas` and `instruction_chat_lines`.
- **Other writers.**
  - `ai session` writes the routing columns of `chat_conversations` itself (`SetChatRouting`/`SetChatActual`).
  - `watchtower chat title` writes the title only, never over `title_source='user'`.
  - Embedded chats' rows (`context_type` not null) come from their own `ai query --persist` turn and the `chat.*` tower commands (`EmbeddedChatStore` → `ChatWrites`, [tower-interface.md](tower-interface.md)). `chat_queued_drafts` comes from `chat.draft.save|clear`. Each such command refuses a main chat.
  - Swift writes no chat table (`ChatTablesWriteGuardTests`). There is no fallback writer and no second feed builder.
- **Own database handle.** The engine opens one write connection and a small read-only pool, so the queries of a sync cycle never block chat.
- **One pool.** At most 3 live `ai session` processes for both devices (`chatengine.MaxLive`), 10 minutes idle (`IdleTTL`). A running turn is never cut to make room; a fourth waits.
- **Daemon wiring.** `cmd/sync.go` starts the engine after the database opens and before the hub, and stops it after the hub. `chat.sock` is served for the daemon's whole life, whatever the Mobile setting or the MDM key `MobileSync` says.
- **Hub adapter.** `internal/hub/actions/handlers/chat_*.go` and `slices/sources/chat_*.go` call the in-process engine (`hub.Options.ChatEngine`). The feed source reads the engine's snapshot with payload and fallback for every part. The hub does not watch the `chat_*` tables (only `agent_actions`); the push of a turn is the engine's `OnTurnEnd`.

### Swift packages

- **`ChatWire`** (`WatchtowerChat/`, Foundation and CryptoKit, imports nothing of ours): models, operations, `ChatClient`, `ChatFeedStore`/`ChatListStore`, the action logic per tool, the routing types.
- **`ChatUI`** (SwiftUI) imports only SwiftUI/AppKit/UIKit/WebKit, `ChatWire`, `WatchtowerChatText` and the Kit's `WatchtowerDesign`. Platform parts sit in `Platform/`.
- **No package cycle.** `WatchtowerKit` must not depend on `ChatWire`; the two conformances that need the Kit live in the phone app.
- **Style.** `ChatUI` draws controls through an injected `ChatUIStyle` (the Mac passes `DesignKitChatStyle`, the phone `PhoneChatStyle`).
- **The machine's name.** Lines that name the machine holding the chat (a cut message or artifact, the Slack card's workspace choice) come from the injected `ChatHostText` (`\.chatHostText`): the phone names the tower ("Acme Mac", "your tower"). `TowerWordGuardTests` refuses a "Mac" literal in ChatUI outside `Platform/macOS`.
- **Parts cache.** `ChatMessagePartsCache` keeps each message's derived parts (key: message id; revision: the message), so a streamed update parses only the message it changed.
- **One of each.** The composer, the approval card (`Parts/Approval/AgentActionCard`) and the routing model (`Models/ChatRoutingModel.swift`) are one implementation for both devices. Each app injects only what it alone has:
  - the Mac: `AIModelCatalog` and `ai routing-status`, Reconnect Slack, in-app Open, the `save_automation` body, the Inbox target-button row (`ChatApprovalServices`), the sidebar row `ChatSidebarRow` through `ChatUIStyle.listRow`;
  - the phone: file uploads (`ChatComposerShellFiles`), `chat_action_answer`, routing data from the `chat_list` record.
- **Shells.** The Mac (`WatchtowerCore/Services/Chat/SocketChatClient.swift`, `ChatSocketPaths.swift`, `Views/Chat/`): sidebar, inspector, project and artifact pages, ⌘K/⌘N, the ⌘/ help panel (which sends `screen_context`). The phone (`WatchtowerMobile/Sources/Features/Chats/`): the tab and its gate (`ChatsGateModel`), the offline copy and prefetch, `RelayChatClient`, push routing.
- **Other chats.** Embedded chats, Workchat and the owner-ask drawer keep their own engines and share only the views.

## Lifecycle

- **Turns outlive the daemon.** `ai session` runs detached (`setsid`) with `--listen <workspace>/chatengine/sessions/<conversation>.sock`, 0600 in a 0700 folder. The peer must be the same-team CLI, checked by audit token; the server greets first. The session keeps the events of the current turn (text capped at 600 KB, `TurnBufferCap`; past it, the latest text snapshot and every step event).
- **Detach and reattach.** An engine stop only detaches: flush, drop the connection, close `chat.sock`, keep the lease. The next engine lists the session sockets and sends `attach`; the session replays the turn from its start. Writes are idempotent (text set whole, steps upserted by id, artifacts by key), so nothing is written twice. A session still binding its socket is adopted once it listens.
- **With no engine attached** nothing is written. Clients reconnect, resubscribe and get a fresh snapshot. A session exits 10 minutes after its turn ends (`ListenIdleTTL`); a turn that ended meanwhile hands its whole result over on the next `attach`.
- **Startup sweep** (`sweep`), after the reattach and before the first claim: the engine kills session groups it did not adopt and removes their pgid files, marks the `partial` reply of each other lease it holds `error_code='session_lost'`, and releases that lease.
- **Stops that end the chat** go through `chat_shutdown`: `cancel` each running turn, finalise `partial`, `close` each session, 2 s grace, SIGTERM, SIGKILL after 3 s. These are the app's quit, the Settings data wipe, a Slack disconnect and the owner's `watchtower sync stop`.
  - With no daemon answering, `watchtower chat shutdown` does the same over the session sockets and group files.
  - The app calls `AppState.shutdownChat()`: the socket first, the CLI when the engine could not end it. The launch's compaction runs `chat shutdown` first.
  - An account removal that purges data runs inside the daemon (`account_purges`), so the app does not stop the daemon for it.
- **The stop marker.** `watchtower sync stop` writes `<workspace>/daemon.stopped` (0600, `{"at": <RFC 3339>, "by": "cli"}`) after the daemon stopped. `--internal`, which every stop run by the app passes, writes none. Every daemon start removes it first.
- **When `chat.sock` is unreachable** the Mac reads the marker. Present: "Chat needs Watchtower's background service, which is stopped" with **Start**; nothing starts by itself. Absent: it starts the daemon once through `ensureDaemonRunning` and shows "Chat is starting…", then after 10 s "Chat is unavailable — Watchtower's background service is not running" with **Retry**. The draft stays and Send is off.
- **The turn lease.** The engine claims a `chat_turn_leases` row per running turn as owner `hub`, id `chatengine`, with a 15 s heartbeat and a cancel poll; a lease is stale after 60 s (`db.ChatLeaseStaleMS`). Do not remove the table as a leftover:
  - The start transaction claims the lease and refuses a second turn with `ErrBusy`.
  - A Stop is a mark on the row (`RequestChatCancel`).
  - After a daemon restart the row names the turn to replay or to mark `session_lost`.
  - The engine's feed and list, the check for a live turn before a chat is changed, and the helper and artifact queries read it, all in Go.
- **Old clients.** `hub desktop heartbeat --chat-lease` is accepted and ignored; the phone still reads the reason `desktop_too_old`.

## Chats the Mac remembers outside the database

**Start fresh** puts a new database at the same path, and its chat ids begin at 1 again. So a saved id alone may name another chat.

- **One chat:** `SavedChat`, `{"id", "createdAt"}`. The landing's unsent draft and the discards still waiting are saved so. A discard is sent only while the database has that very chat; when it cannot be read the discard waits. A bare id is dropped and its empty chat stays.
- **The last open chat** (`LastChatNote`) is saved with `chat.lastCreatedAt` and reopened only on an exact match. Without that field it must have been created before `chat.lastViewedAt`, which a chat made after Start fresh never was.
- **Values full of ids** (the reading places, the Chats panel's `chat.panelLevel` and `chat.olderExpanded`) are kept under the scope of one database: `DatabaseManager.savedStateScope` (`SavedStateScope`), the path and the time of the first `goose_db_version` row, `<path>@<UTC time>`, read once per open. Compaction, encryption and the always-on host's exchange leave that row alone. A database whose time cannot be read has no scope: nothing is remembered about it, and the bare path is never used.
- **Rule:** anything new that saves one chat id in `UserDefaults` uses `SavedChat`; a value full of ids uses the scope.
- **Limits.** The time is in whole seconds, so two databases made at one path within the same second share a scope. Still kept by a bare id or by the path alone: a workbench's layout, session order and board view, and a few automation and spec review notes.
- **Guards:** the Start fresh tests in `ChatViewModelKeptBehaviourTests`, `SavedStateScopeTests`, `ChatReadingPlaceMacTests.testADatabaseReplacedAtTheSamePathHasNoPlaces`, `HelpChatTests.testThePanelsProjectIsNotTakenForAnotherDatabases`, Go's `TestCreationStampSurvivesReopenCompactionAndEncryption`.

## v1 limits

- No chat on the Mac while the daemon is down (seconds at launch and during compaction), and no offline read path there.
- Turns end when the app quits; they survive every daemon restart.
- **Time of a quit, wipe or Slack disconnect.** A healthy engine answers within 10 s. A socket that does not greet within 2 s goes to the CLI fallback, about 20 s at worst (8 s shutdown plus the 12 s CLI watchdog). An engine that greeted and then hung takes 18-25 s for the chat step and at most about 40 s for the whole quit, which is hard-bounded. A quit cancelled after a successful wipe keeps daemon starts blocked for that process.
- A turn sent again after a daemon restart lacks the first send's actions-outcome block and `screen_context`.
- A message's text in the Mac feed is cut at 40,000 characters (`MaxMessageText`); the phone's records stay at 600,000 bytes.
- **Residual risk**, same threat model as `internal/ownerconfirm`: a process of the same user that keeps the socket's descriptor across the app's exec and runs after the greeting could drive `chat.sock`. Exec before accept is closed by the audit token and the server's greeting.
- **On the phone:**
  - No project editor, artifact comments or Add to Knowledge; the operations it refuses are in [unified-chat-socket.md](unified-chat-socket.md#operations).
  - Approval cards have no editing (no Slack text, workspace pick or connector input: `chat_action_answer` carries no patch). Exception: a `browser_grant` card's option and site list travel as `answer`; a `browser_signin` card can only be cancelled. **Retry** and **Dismiss** (and **Reject** of a failed row) need a hub that reports `chat_actions: "retry_dismiss"`; with an older one the card says where to do it. There is no **Approve all**, and clipped args show no Confluence diff.
  - The model menu lists the registry's models (`models[]`) and the chat's pinned model when the list no longer has it; no live Ollama list. Provider availability refreshes with the `chat_list` record, not on app activation, and there is no "check again".

## Go and Swift fixtures

| Fixture | Go reader | Swift reader |
|---|---|---|
| `internal/chatengine/testdata/parts.json` (one sample per kind) | `parts_test.go` | `ChatPartsTests`, `ChatPartRegistryTests` |
| `internal/chat/testdata/question_parse_cases.json` | `TestQuestionParse_SharedCases` | `QuestionParseFixtureTests` |
| `internal/chat/testdata/artifact_parse_cases.json` | `internal/chat` | `ArtifactParseFixtureTests` |
| `internal/chatengine/testdata/compose_cases.json` | `TestCompose_SharedCases` | `ChatOwnerTextTests` |
| `internal/chatengine/testdata/entity_search_cases.json` | `entities_test.go` | none: the pickers use `entity_search` |
| `internal/chatengine/testdata/socket_paths.json` | `paths_test.go` | `ChatSocketPathsTests` |
| `internal/chatengine/testdata/relay_ops.json` | `TestChatRelayOps_EveryEngineOpIsRoutedOrListed` | `RelayChatClientTests.testRelayOpsContract` |

The hub-to-Kit fixtures (`workbench/chat_{list,feed,page,search}.json`, `chat/actions.json`, `link/hub_contract_cases.json`) are read by `ChatWire` (`ChatSliceMirrorTests`, `ChatActionParamsTests`) and the Kit.

## Tests

- Go: `go test ./internal/chatengine ./internal/chatstore ./internal/chat`, `go test ./internal/db -run 'Chat|CHAT|Lease'`, `./internal/hub/...`, and the chat, session and sync tests of `./cmd`.
- Swift: `make chat-test`, `make chattext-test`, `make kit-test`, `make mobile-test`, `make test-swift FILTER=…` (Desktop `Chat`, `QuitCoordinator`).
- CI runs the chat package through `scripts/ci-chat-tests.sh`: the classes on its `SLOW` list in parallel, the rest in one process, red when a test ran in neither pass (`scripts/tests/test-ci-chat-tests.sh` pins the list). A class that grows past a few seconds goes on the list. `ChatFeedScrollCostTests` stays serial on purpose: it measures instruction counts.
- Design shots: `make desktop-shots` (`chat-daemon-*`, `chat-part-fallback`, `chat-remote-turn-live`, `chat-sidebar-rows`, `composer-*`, `approval-*`, `routing-*`) and `make mobile-shots SHOTS_ONLY=chat` (`iphone-chat-*`).
