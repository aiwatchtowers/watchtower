# Inbox core: writes

Everything the owner does to an Inbox row, on the Mac or the iPhone, is one Go command: `inbox.act` for the Inbox itself, and a set of screen commands for the other Mac screens that write the same rows. Code: `internal/inboxfeed/act*.go`, `internal/inboxfeed/screens.go`, writers in `internal/db`. Overview: [inbox-core.md](inbox-core.md).

## `inbox.act`

`inboxfeed.RegisterAct(r, ActDeps)` registers `api.ActRequest{request_id, target, verb, params}` to `api.ActResult{already, status, error, run_id, note, …}`. The daemon fills `ActDeps` (`towerActDeps`, `cmd/sync.go`): the tools registry, Run Now, the executor wake, `tracks start`, and the background runner that finishes a phone approval's tool and is waited for before the database closes. A missing dependency answers `unsupported` before anything is written; a zero `ActDeps` is valid (the generator, tests).

| Verb | Target | Write |
|---|---|---|
| `read` | `o…` (its `read_at`, at `content_hash`), `brief-<date>`, `r…` and `n…` (nothing: `already`), any card with `ref_kind: inbox_item` | `MarkOutputReadTx`, `MarkBriefingReadTx`, `MarkInboxItemReadTx` |
| `done`, `dismiss` | `o…` | `MarkOutputDoneTx`, `DismissOutputTx`: open rows at `content_hash` only |
| `press` | `o…` with `index` and `content_hash` | a Reply queues the automation's reply run (`PressInboxOutputActionTx`) and wakes the executor; a target button proposes its `create_target` row. A press with `text` is refused: a reply run carries no typed text |
| `run_now` | `o…`, optional `input` (start form values) | `ActDeps.RunNow` |
| `ref` | any card with `ref_kind`, `ref_id`, `ref_verb` | the row's own verb, see below |
| `reply_propose` | any card, `ref_kind: inbox_item`, `text` | the item's reply tool proposed in `inbox_item:<id>` |
| `approval` | `a…` | `approve`, `reject`, `retry`, `dismiss`, `approve_all` |

**`ref` verbs:**

- `inbox_item`: resolve ("Manually resolved"), dismiss, snooze until a time.
- `track`: done (the track with its digests, decisions and events, TRACKS-04), stop, restore. A custom track's collection goes off before its stop and on after its restore, in the same transaction: its watch recipe's `enabled` when one is bound, else the track's own.
- `track` `make_task`: `ref_id` is the track, `event_id` the event; `apply_track_action` is proposed, approved and applied in one press. An event of another track is `not_found`; a change already applied is `already`. A racing loser's failed audit row is one no approval list shows.
- `idea`: approve, reject, not now; each clears IDEA-04's review flag. `reminder`: done, snooze. `plan_item`: check, uncheck, cascading as the owner to a task that still exists (INBOX-02 included).

## Who may press

- **Owner gestures (AGENT-07).** `approval` approve, retry, dismiss and approve_all, rejecting a failed row, `press`, `reply_propose`, `ref make_task`, and `ref restore` of a recipe-bound track run over the socket only for the signed Watchtower Desktop. The connection's peer audit token is read again on every gesture (`ownerconfirm.ReadPeerToken`) and checked once per token (`ownerconfirm.VerifyDesktopPeer`); a check cut short by its context is never kept. Any other peer is `not_permitted`. The other verbs stay open to any owner-uid peer, as their CLI twins do.
- **From the hub** (the linked phone), owner gestures need a grant (`ActGrant`): `permissions` for approve, approve_all, retry, dismiss, `make_task` and a target press; `typing` for a Reply press and `reply_propose`; `start_sessions` for a Run Now that carries start form values. A press names its button's kind (`action_kind`); one without it needs `permissions`, and one whose button is another kind is refused `changed`.
- **Never from the hub:** stop and restore of a recipe-bound track, and an approve with a `patch`. An approved `create_track` applies without starting its watch, and the answer's `note` says to start it on the Mac.
- **Always-on hub.** Only the writer lease's holder applies the phone's writes (`Spec.Replicated`), and each write checks the lease again inside its transaction. The exception is an approval of a row the hub never journals (`ActLocal`): it runs on its own host whatever the lease, except an approve whose tool inserts a journalled row. Tests: `act_lease_fence_test.go`, `act_insert_lease_test.go`, `act_writer_test.go`.

## Resends and races

- **Idempotent verbs** (`ActIdempotent`): every one except `run_now`, every `press`, and approve, approve_all and retry. The params cannot tell a Reply press from a target press, so both count; a target press stays safe through its one open proposal.
- **Press keys** (`ActPressKey`): a press id is bound to its target and verb, so one reused for another card or gesture is refused, and a second delivery of the same press gets the first answer.
- **Transactions.** Every guarded write is one `Ctx.Write` (`BEGIN IMMEDIATE`): it reads the row, decides and writes, and its ledger row commits with it. Calls to the tools registry use the registry's own short transactions, never inside `Ctx.Write`, because the daemon's pool has one connection.
- **Reminders** are the exception: their approval hook must run after their own commit, so `inbox.act` calls `MarkReminderDone` or `SnoozeReminder` and the ledger row commits after. A resend after a crash between the two is safe: Done is guarded by its own `UPDATE`, and a snooze to the same time reads as `already`.

**Answers.** A guarded no-op answers `ok` with `already: true`. Refusals:

- `changed`: another `content_hash`, a closed row, a merged or superseded idea;
- `reply_waiting`: a Reply proposal is already open; `args_changed`: the proposal is not the one the owner saw;
- `not_found`: "it's no longer in the Inbox." for a message or an automation's card, whatever took it out (`reasonLeftInbox`, `TestAct_GoneCard`), "it's no longer on the Mac." for every other record. `read` of a brief that is gone answers `already`, since the clients send it by themselves;
- `not_permitted`, `unsupported` (a pair outside the table).

`sentences.go` words them as "Couldn't <verb phrase>: <reason>" (`TestSentences_EveryVerbHasAPhrase`). A fault, as opposed to a refusal, gets `FaultSentence`'s short reason; the error itself goes to the daemon log.

## Approve, retry, approve all

- **Approve** is pinned to `args_sha256`. It decides in a short write, then runs the tool outside any transaction (`context.WithoutCancel`; `Apply`'s claim keeps it to one run).
- **Over the socket** the call waits up to `ApproveWaitCap` (120 s) and answers `applied`, `failed` with `error`, or `applying`; a late outcome lands on the row, where the next feed shows it. **Over the hub** it answers `applying` after the decision.
- A session-applied tool stops at approved: its chat claims it.
- **Allow always** (`always: true`, approve only) saves the tool's rules with the approval. It needs the args digest and is refused on a card that offers no rule. If the rule cannot be saved the call is still allowed once, and `note` says so (`act_always_test.go`).
- **Retry** reclaims a stuck target row's `executing` claim first. An older row of a button with a newer open proposal is refused.
- An applied `create_track` starts its track's watch outside any transaction. If the watch does not start, the approve stands and `error` says so; the Mac's track card shows Start Watching.
- **Approve all** (`act_approve_all.go`, spec `docs/superpowers/specs/2026-12-20-personal-target-hierarchy-design.md`) takes `items: [{id, args_sha256}]`, the open proposals of one `watchtower mcp --targets` connection, and applies them oldest first, each through a single approve's own steps.
  - Nothing is written when there are no items, an id appears twice, a digest is missing, the target is not among them, a row is missing or has no group, or rows are of two groups.
  - A row that is refused or fails stops nothing; it answers `failed` with its own sentence. The socket waits once for the whole pass; rows not done answer `applying` and count in neither `applied` nor `failed`.
  - The Mac draws the group's header over each card (`InboxApprovalGroupHeader`). After a capped wait its counts stay as answered. The phone has no Approve all.

## Writers in `internal/db`

`inbox_writes.go` holds one short write per verb, in the caller's transaction. The older non-Tx forms (`MarkTrackRead`, `DismissTrack`, `ResolveInboxItem`, …) wrap them, so each write has one implementation. `inbox_writes_test.go` fails every writer between statements through the `faultAfter` seam and checks the rollback.

## Screen commands

`inboxfeed.RegisterScreens` registers the write commands of the Mac screens that write the same rows. Each is a guarded write (`Spec{Idempotent: true, ChangeTables}`, one `Ctx.Write`; `TestScreenCommands_EveryCommandIsRegisteredGuarded`). They are the Mac's only: from the hub every one is `not_permitted` (`TestScreenCommands_HubIsRefused`). Types are in `internal/tower/api/screens.go`.

| Commands | Notes |
|---|---|
| `outputs.read`, `outputs.done`, `outputs.dismiss`, `reminders.done`, `reminders.snooze`, `inbox_items.read`, `tracks.done`, `tracks.restore`, `tracks.stop` | `inbox.act`'s own path and words; restore keeps its signed-Desktop gate |
| `briefing.read` | `already` when none is unread |
| `tracks.read`, `priority`, `ownership`, `sub_items`, `enabled`, `instruction`, `delete`, `event_status`, `events_read` | `internal/db/screen_writes.go`; priority adds its `-1` feedback row; `sub_items` re-reads the list and sets one item |
| `ideas.status`, `snooze`, `merge`, `supersede`, `rating`, `create`, `delete`, `converted`, `decision_seen`, `decisions_seen_all`, `create_from_chat`, `undo_chat` | every verdict clears IDEA-04's flag; `converted` makes the day target and marks the idea in one transaction, and its `today` is a `2006-01-02` date (anything else is `unsupported`); `delete` takes what was merged into the idea and each Discuss chat |
| `dayplan.done`, `pending`, `delete`, `reorder`, `add` | never deletes a calendar item; a task gone meanwhile changes the item alone, with a `note` |
| `targets.set_status`, `set_column`, `snooze`, `work_on` | `internal/db/target_owner_writes.go`: `status_actor = 'owner'` (PROJ-06), the ancestors the rollup moved returned (PROJ-05), a column the trigger refuses is `unsupported` (PROJ-19), INBOX-02's cascade |
| `targets.move` | `db.MovePersonalTargetTx`: personal targets only, no cycles; a closed parent is allowed; both parents' progress recomputed |
| `watchman.undo_relevance` | `db.UndoWatchmanRelevanceTx`: only while Watchman's relevance close still stands, else `applied: false` and nothing written |
| `catchup.acknowledge` | `changed` unless the recap is `ready`; marks its window read on five surfaces (CATCHUP-01) |
| `digests.read`, `stream_read`, `decision_read`, `decisions_read_all` | `digests.read` marks each digest with all its decisions |

- **Wipe LLM Data** is not a tower command: the app stops the daemon, runs `watchtower db wipe-llm` (`db.WipeLLMData`, one transaction) and restarts the daemon whatever the wipe answered.
- The Go `UpdateTrack*` writers (CLI, TRACKS-06 snapshot) and `tracks.priority`/`tracks.ownership` stay two writers with different contracts.
- **On the Mac** each screen sends presses through `TowerPresses` (`WatchtowerCore/Services/TowerPresses.swift`). The pressed row is busy, then shows Go's sentence with Retry: a refusal sends a new request, no answer sends the same `request_id`, so a write that did land is answered from the ledger. An outcome the tower could not confirm is never re-sent; the screen re-reads it.
- Presses on one row are queued, never dropped. "Gone" is Go's `not_found` code (`TowerWriteError.isGone`), never its words.

## Other writers of the same rows, and who wins

Every writer is one `BEGIN IMMEDIATE` transaction. On a column the later commit wins; a guarded command re-reads its row inside its own transaction, so its `already` sees what committed before it.

- **`targets.status`:** the screens (owner), MCP `update_target` and the workbench tools (agent), the CLI, the hub's board handler (owner), Watchman's relevance close (`CloseWatchmanLeafForRelevance`, system) and its Undo (owner), the PROJ-05 rollup triggers (system, on parents), and a new target's first status. The history triggers record each write with its actor (PROJ-06).
- **`ideas`:** verdicts clear `needs_review`; the consolidation pipeline sets it and merges or creates ideas. A verdict after a flag clears it. A flag after a verdict brings the idea back to review, as intended.
- **`tracks`:** the screens, the tracks pipeline (`UpsertTrack`, `UpdateTrackFromExtraction`, `UpdateTrackSubItems`) and Catch-Up's acknowledge. A re-extraction committed after `tracks.sub_items` rewrites the whole list: the pipeline wins.
- **`automation_outputs`:** runs rewrite a card and its `content_hash`; the owner's stamps are guarded by the hash, so a card rewritten after it was drawn is refused `changed`.
- **Read stamps** (`reminders`, `day_plan_items`, `digests`, `decision_reads`, `stream_digests`, `briefings`, `inbox_items.read_at`, `catchup_recaps`): the first stamp wins (`IS NULL` guards).

## Tests

- `testdata/inbox_writes.json` (`{name, seed, now, call, swift, expect}`) runs in Go through `tower.Call` (`TestInboxWritesCases`), and each writing case is raced from two `db.Open` handles (`TestInboxAct_TwoConnectionsRace`: one writes, the other answers `already` or `changed`; a reminder snooze is unguarded and left out).
- `testdata/screen_writes.json` is the same for the screens (`TestScreenWritesCases`, `TestScreenWrites_TwoConnectionsRace`). The Desktop's fake of these commands (`FakeScreenTower`) replays it in `Tests/Core/ScreenTowerWritesFixtureTests.swift` and refuses any command it does not model.
- `internal/db/testdata/wipe_llm.json` pins the wipe.
