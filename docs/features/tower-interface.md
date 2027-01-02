# Tower interface: one command interface for the Mac and the phone

Every client reads and writes the data through typed commands that the daemon runs: the Mac over a unix socket, the phone through the hub, which calls the same `Tower.Call` in the daemon's process. Go types are the source; the Swift side is generated from them.

Spec: `docs/superpowers/specs/2026-11-15-mobile-inbox-design.md` §2.1.

The Swift client, the shared Inbox screen models and the Mac Inbox on the tower are in [tower-interface-client.md](tower-interface-client.md). What `inbox.feed` and `inbox.act` do is in [inbox-core.md](inbox-core.md).

## Commands

- A command is a name (`domain.verb`) with a request and a response type in `internal/tower/api`, registered once with `tower.Register(r, name, handler, tower.Spec{…})`. A duplicate name panics.
- `commands.RegisterAll(r, commands.Deps{…})` (`internal/tower/commands`) is the one registration table. `Registry.Commands()` lists the commands sorted, with the `reflect.Type` of each request and response: the generator's input.
- A handler gets a `*tower.Ctx`: `DB`, `Origin`, `Now`. It writes through `Ctx.Write(ctx, fn)`: one `BEGIN IMMEDIATE` transaction around `fn`, a commit, then `Options.Changed(spec.ChangeTables)`. `Changed` never runs after a rollback. Keep `fn` short: no network, LLM call or render inside it.

`tower.Spec`:

- `Read`: no ledger, no `request_id`, runs on the read handle (below).
- `Idempotent`: a guarded write. `IdempotentFor` and `GrantFor` decide from the params when set (one command whose verbs differ, such as `inbox.act`).
- `Grant`: the hub grant the command needs.
- `ChangeTables`: for a read or a watch, the tables whose change re-reads it; for a write, the tables it changes.
- `Watch`: `Call` runs it like a read, and the socket then streams its changed events.
- `Check`: refuses a request that its decoded type cannot tell from a valid one, before any work.
- `Replicated`: a write of journalled data. Over the hub, only the host that holds the always-on writer lease may run it; the other answers `not_holder` and the phone resends to the holder. The Mac's own socket calls skip this check.
- `LocalFor`: marks one hub call of a `Replicated` command as local (it writes only rows the journal never ships, such as a kept-local approval). Such a call skips the lease check too.
- `PressKeyFor`: turns on the press dedupe (see Press id).

A handler may still refuse for the lease on its own. An approve or retry whose tool is marked `Tool.NeedsWriterLease` inserts a row journalled under a bare id (a track, an idea, a reminder), so it needs the lease whatever the transport (`actor.insertFence`, `internal/inboxfeed/act_approval.go`). Other tools, such as `create_target`, are outside this fence: their rows are keyed by `(host, origin_id)`.

## Envelope and refusals

- A request is `{v, id, command, params}` with `v` = `api.EnvelopeVersion` (1). A response is `{id, status, result | refusal{code, sentence}}` with status `ok`, `refused` or `unknown`.
- `Tower.Call` never fails: an unknown command, another envelope version, unreadable params or a write without `request_id` answers `refused` with `unsupported`.
- The refusal codes are `not_found`, `changed`, `args_changed`, `reply_waiting`, `not_permitted`, `unsupported` and `not_holder`.
- A handler refuses with `tower.Refuse(code, sentence)`. Go writes the sentence and both clients show it as is.
- Any other handler error answers `unsupported` with `Options.Sentence(command, err)`, by default the fixed `tower.FaultSentence`, never the error's own text (paths, SQL). The daemon sets `inboxfeed.FaultSentence`, which words it for the owner ("…: the database is busy." on `SQLITE_BUSY`); `serveTower` logs the error.

## Who may call

- `Origin` is set by the transport, never by the request: `Transport` (`socket` or `hub`), the device, `Grants` and `Desktop`.
- `Call` does **not** enforce `Spec.Grant`. A command that must hold a hub caller to a grant checks `Origin.Grants` itself and refuses a hub caller passed without grants. `watchman.settings_set` and `watchman.merged` do so for `permissions` (`not_permitted`; [watchman-settings.md](watchman-settings.md)).
- Owner gestures on `inbox.act` (Approve, Retry, Dismiss, a Reply or target press, `reply_propose`) are accepted on the socket only from the signed Desktop (AGENT-07, `ownerconfirm.VerifyDesktopPeer`, as `chat.sock` checks its peer). The server reads the peer's audit token again on every gesture and keeps the verdict per token, so a process that exec'd after it connected, or one that inherited the descriptor, is checked anew.
- A daemon built without a team signature refuses these gestures with `not_permitted` unless it runs with `WATCHTOWER_DEV_TRUST_UNSIGNED_DESKTOP=1`. Even then the Desktop must carry its identifier (an ad-hoc signature, not a bare `swift build` binary).

## Read handle

- `Spec.Read` commands run on `Options.ReadDB`. `tower.OpenReads`, called by `openTowerReads` in `runSyncDaemon`, opens it as a read-only handle of its own on the database file (`db.OpenExisting`, `query_only`, 4 connections, kept warm).
- Reason: the daemon's pool has one connection, shared by the sync cycle, automations, the plan poll, the hub and every tower write. A read must not queue behind them.
- Writes, the ledger and watches stay on the daemon's pool; the change watch has its own poll handle.
- The handle closes after the socket, the hub and the background runs stopped.
- **Failure:** a handle that cannot be opened is logged ("tower: reads share the daemon's pool: …") and reads use the daemon's pool: slower under load, never refused (`TestDaemonTower_ReadHandleFailureFallsBackToThePool`).

## Request ledger

`tower_requests` holds `request_id` (the key), `command`, `state` (`begun` or `done`), `result_json`, `refusal_json` and `at`. Only `internal/tower` writes it. Every write command embeds `api.WriteParams`: `request_id` is a UUID the client makes once per press and keeps across its retries.

- **A repeat of a `done` id** answers the stored result, byte for byte, and does not run the handler.
- **Guarded (idempotent) commands** write their `done` row in the same transaction as their write, so `done` exists exactly when the write committed. Such a handler calls `Write` once, and `fn`'s result is the response; one that never calls `Write` gets its `done` row after it returns.
- A fault or a refusal of a guarded command leaves no row, so a resend may succeed. A `begun` row is re-run. A duplicate that committed first wins: the later write rolls back and answers the first result (`FinishTowerRequestTx` never overwrites a `done` row). `Write` looks for a `done` row again under the write lock before it runs `fn`, so an overlapping duplicate of a compare-and-set command answers the stored result, not a conflict with its own first delivery.
- **Non-idempotent commands** (approve, retry, Run Now, the `reply` press) commit `begun` in a short transaction before they act, and write `done` after the handler returns. A repeat of a `begun` id answers `unknown` and never acts. So does a duplicate that began first, and a handler error after `begun`, because it may have acted.
- A refusal of a non-idempotent command is a definite no-act: it is recorded `done` with the refusal (`RefuseTowerRequestTx`), and a resend answers the same refusal.
- A `request_id` recorded for another command is refused (`unsupported`).

### Press id

- `api.WriteParams.PressID` (`press_id`, optional) names one tap across the Mac and the always-on host; `request_id` names one delivery to one host.
- It is read only on a hub call of a `Spec.Replicated` command that sets `PressKeyFor`, and not on a local one.
- The press is recorded in `owner_presses`, a table the always-on journal ships. A repeat answers the stored result or `unknown`; a press id that names another command, target or verb is refused `unsupported`.
- A replicated non-idempotent hub call checks the writer lease again inside its begin transaction. Full rules: [always-on-hub-owner-actions.md](always-on-hub-owner-actions.md).

### Prune

- `tower.StartPrune` runs `RunPrune` in the daemon, with or without the hub: once at start, then every `tower.PruneInterval` (1 h). Its stop waits for the loop before the database closes.
- It deletes `tower_requests` rows of both states and `owner_presses` rows of both hosts older than `actions.LedgerRetention` (`ActionMaxAge` 7 days + 1 day margin), the window of the hub's own ledger.
- The hub refuses an action older than `ActionMaxAge` before a handler sees it. So a phone action replayed after a long Mac sleep finds its row or is refused; it never runs twice.

## Socket

`runSyncDaemon` → `serveTower` serves the tower, hub or no hub. A socket that cannot be served is logged, and the daemon syncs without it.

- **Path.** `tower.SocketPath(workspace)`: `<workspace>/tower.sock` when that is at most `SunPathMax` (103) bytes, else `<temp>/wt-<uid>/<first 12 hex of sha256(workspace)>.sock`, where `<temp>` is `platform.SocketTempDir()`. `ServeWorkspace` writes a fallback path into `<workspace>/tower.sock.path` (`SocketPathFile`, 0600, temp file and rename), which clients read, and removes it on stop. Serving in place removes a stale one.
- **Privacy.** `Serve` makes the socket's directory 0700 and refuses one another user owns. It binds the socket 0600, replaces a stale socket (the daemon holds the sync lock) and refuses a path that is not a socket. A connection whose peer uid (`platform.PeerUID`) is not this user's is closed unanswered.
- **Frames.** Newline-delimited JSON: an `api.Request` in, an `api.Response` with the same `id` out. One connection runs at most 64 calls at once, so answers can come out of order and a slow approve holds no other call back.
- A call runs on the server's context, not the connection's. When a client disconnects mid-write, the ledger records the outcome for its resend.
- A line that is not a request answers `unsupported` and the connection goes on. A frame longer than `MaxFrame` (1 MiB), or a frame write that takes over 10 s, closes that connection only.
- **Watch.** A `Spec.Watch` command answers `ok` once, then streams `api.ChangedEvent` frames (`{id, event: "changed", tables?}`, `id` the watch request's) until the client closes the connection, which keeps answering other calls. The watch subscribes before it answers, so no change after the `ok` is missed. Without `Options.Changes` a watch is refused.

## Change watch

`tower.Changes` (`NewChanges(db, PollInterval)`, passed as `Options.Changes`) is the daemon's own change watch, independent of the hub.

- **Own writes.** A write through `Call` publishes its `ChangeTables` at commit, before `Call` returns.
- **Other processes.** A `PRAGMA data_version` poll every `PollInterval` (250 ms), on a read-only handle of its own, publishes `changed` with no tables when the version moved. It runs only while at least one watch is subscribed. An in-memory database, or a handle that cannot be opened, has no poll; own writes still publish. The poll may see an own write too: the client reads once more.
- **Filter.** `Subscribe(filter)` delivers an event that shares a table with the filter or that has no tables; a nil filter takes every event.
- A publish never blocks. Each watch queues 16 events and a full queue drops the new one. That loses nothing: the queued event already makes the client read after that write.

## Builtins and pause

- `tower.hello` answers `interface_version`, `build`, `sync_paused` and `no_sync`; `tower.ping` answers the daemon's clock in UTC (a diagnostic).
- `sync.pause` and `sync.resume` (guarded writes, no `ChangeTables`) write and remove `<workspace>/sync.paused` (`PausePath`, mode 0600, temp file and rename; `IsPaused` = the file exists). The daemon is its only writer. The state is not in `config.yaml` and survives a restart. Without `Options.Workspace` both are refused.
- `watchtower sync --daemon --no-sync` (how the app starts the daemon before onboarding finishes) is a start argument, never stored: `tower.hello` says `no_sync: true` and no `sync.paused` is written. `--detach` re-execs with the same arguments.

What a pause, or `--no-sync`, holds (`SetSyncPaused` in `runSyncDaemon`):

- No sync cycle starts (trigger, tick, wake); a running one finishes. The startup calendar sync is skipped.
- The automations scheduler and the plan-usage poller stop through `runUnlessPaused`, which asks again every `pauseRecheck` (5 s) and restarts them on resume. A restarted scheduler ticks at once, so a slot missed during the pause follows AUTO-10's catch-up rules, as after a sleep.
- The built-in living artifacts that rewrite inside the sync cycle (Waiting for me) stop too. Owner actions still show through `ref_facts`.
- The executor (Run Now, approvals and their rewrites), the socket, the hub and the Inbox keep running.
- After a resume the next cycle starts on the next poll tick or a Sync Now; the tray's Resume Sync sends one. See [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md).

## Chat commands

The chat engine ([unified-chat.md](unified-chat.md)) writes every row of the main chat. `chatstore.RegisterCommands(r)` (`internal/chatstore/commands.go`, types in `internal/tower/api/chat.go`) registers the writes that no engine op covers, as guarded writes with the grant `chat`:

- `chat.new` (an embedded chat by `context`; `reuse` = find or create; a pinned `routing` records a code question's provider and model), `chat.set_title`, `chat.delete` (an embedded chat of the given `context_type`, then its attachment folder), `chat.set_model`, `chat.context`, `chat.reviewer_thread`, `chat.code_question.delete_empty`, `chat.draft.save` and `chat.draft.clear`.
- `chat.select_branch`: shows another variant of a Watchman goal chat. It is never refused during a turn: the running reply keeps its own branch.
- `chat.message.append`: an embedded chat's notice or local row. `chat.reply.finish`: an embedded reply as the Mac shows it after its turn (`finalizeEmbedded`). Both are socket only.
- `meetings.delete`: the recording's newest `meeting` chat with its messages, then the transcript row (recaps follow the schema; a private recording's go by trigger), then the audio file after the commit.

Rules:

- A command that names a main chat is refused `not_permitted` ("Watchtower's chat writes this chat itself."): `chat.new` without a `context`, `chat.delete` without a `context_type`, `set_title` and `set_model` of a chat whose `context_type` is NULL (`refuseMainChatTx`), `message.append` and `reply.finish`. So nothing writes a main chat outside the engine's turn lock.
- An embedded turn's own rows are written by `ai query --events v2 --persist --conversation N --turn T` (`cmd/ai_query_persist.go`, `chatstore.BeginEmbedded`; `owner_text` on stdin). It answers `started` before the first delta. A failed write is a `save_error` line, which the Mac shows as the chat's banner.
- `internal/chatstore/testdata/chat_writes.json` (`TestChatWritesCases`) pins the Go writers. `ChatTablesWriteGuardTests` keeps Swift from writing a chat table.

## Commands with no caller

These are registered, generated and tested, but no Swift or hub code calls them: `briefing.read`, `inbox_items.read`, `outputs.read`, `tracks.done`, `digests.decision_read` and `digests.decisions_read_all`. They are kept on purpose: `RegisterScreens` has one command for each write a screen can make (`TestScreenCommands_EveryCommandIsRegisteredGuarded`, `screen_writes.json`), while today the Inbox makes these marks through `inbox.act` and the Digests screen through the cascade of `digests.read`. The screen commands refuse the hub, so they add surface, not reach.

## The removed project console

The Watchman project console (its `orchestrator.*` commands and its chat) is gone, but old phones, old rows and old layouts still name it:

- `watchman_act` answers `unsupported` to `orchestrator.undo`, `.confirm`, `.clear` and `.now_refresh` (`consoleCommands`). A `tune_turn` in the `orchestrator` context, or by an old console chat's id, is unsupported too and writes nothing (`TestTuneTurn_OrchestratorContextUnsupported`). A phone ignores a leftover `orchestrator_chat` record.
- The hub still publishes the slices `orchestrator_feed` (Watchman and merge entries) and `orchestrator_setup`. `watchman.merged` stays: the Mac calls it through `screenTower`, the phone through `watchman_act`.
- `ai query --compose orchestrator` returns `chatstore.ErrConsoleRetired`. `WorkspacePane` decodes a saved `{"console":{}}`, like any unknown pane, as Board.
- The tables `orchestrator_now`, `orchestrator_undo`, `orchestrator_answers` and `orchestrator_turns` stay. Workbench delete and merge clean them, and `phaseOrchestratorRetention` deletes the old console chats' messages and turn keys after 14 days. `LLMPurposeNames` keeps the `orchestrator.*` rows for old usage data.
- Not dead, despite the name: `internal/orchestrator` and `orchestrator_turns` serve the Watchman goal chats (their tools, feed and setup read models, turn keys and `SettleInterrupted`, which closes calls a dead process left `executing`). See [watchman-chat.md](watchman-chat.md).

## Generator

`go run ./internal/tower/gen -root <repo>` (`make gen-interface`) writes the Swift side from the Go types; never edit its output by hand. `-check` (`make gen-interface-check`, in CI's Go job and `make lint-all`) writes into a temporary folder and exits 1 with a diff when a file differs.

- **Input.** The commands of `commands.RegisterAll` with a zero `Deps`, the frame types `api.Request`, `api.Response` and `api.ChangedEvent`, and every type they reach. A type no command reaches is not generated.
- **Output.** In `WatchtowerInterface/Sources/WatchtowerInterface/Generated/`: `TowerTypes.swift`, `TowerCommands.swift` (`TowerCommand`, one case per command, with `isRead`) and `InterfaceVersion.swift`. Also `internal/tower/interface_version.go` and, in the package's tests, `Generated/GoldenRoundTripTests.swift` and `Generated/SampleTypes.swift`.
- **Version.** The first 16 hex characters of the SHA-256 of `TowerTypes.swift` followed by `TowerCommands.swift`. Any change to a wire type or to the command list changes it, and the client restarts a daemon of another version.
- **Mapping.** The plain types map as you expect; `json.RawMessage` becomes `RawJSON` (any JSON value, kept as canonical sorted-key bytes). A pointer or an `omitempty`/`omitzero` field is optional. Embedded structs are flattened as `encoding/json` does.
- **Refused types.** `time.Time`, a type with its own JSON encoding, `[]byte`, `any`, other number kinds, a non-string map key, a pointer element, or two Go types with one name fail the generator with the field's path.
- **Enums.** A `type X string` with `func (X) EnumValues() []string` becomes a Swift enum with `case unknown(String)`: an unlisted value decodes to `.unknown(value)` and is written back unchanged. A value named `unknown` takes the type's name (`.unknownStatus`). A named string type without `EnumValues` is a plain `String`.
- **Nil slices and maps.** A slice or map field without `omitempty` is not optional in Swift. Go writes a nil one as `null`, so the generated `init(from:)` reads a missing or `null` one as empty. `NilCollectionsTests` check it against Go's own encoding (`internal/tower/gen/testdata/sample_nil.json`).
- **Tolerant scalars.** An `omitempty` scalar or string enum tagged `swift:"zero"` (`api.Card.Waiting`, `api.Card.Group`) stays non-optional: a missing key reads as the zero and a zero is left out when written. Use it to add a field to a shipped type, so that it still decodes from an older tower or a cached hub record. Any other use of the tag fails (`TestGenerate_ZeroTagNeedsAnOmitemptyScalar`).
- **Names.** An enum value with no Swift case of its own, or two fields with one Swift property name, fail the generator.

To add a command: register it, add its goldens, then run `make gen-interface`. Each generated root that has fields has `internal/tower/api/testdata/<Type>.json`. `TestEveryRegisteredTypeHasAGolden` decodes each with `DisallowUnknownFields` and re-encodes it; the generated `GoldenRoundTripTests` decode each into its Swift type and compare the re-encode, and `testUnknownEnumValueSurvives` covers the unknown enum value.

`WatchtowerInterface/` has no package dependencies and imports Foundation only (`PublicAPISurfaceTests.testInterfacePackageIsFoundationOnly`). `WatchtowerCore` and the phone app depend on it. `make interface-test` runs its tests.
