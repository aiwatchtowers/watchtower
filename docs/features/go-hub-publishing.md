# Go hub: publishing to the phone

Part of [go-hub.md](go-hub.md). How the hub turns the main database into the records a phone holds (slices), when it sends them, what happens when a send fails, and the runners that fill the slow slices. `internal/hub/slices` holds the publisher, the change watch and the heartbeat; `internal/hub/slices/sources` holds one source per slice kind; `slices/kinds.go` lists the kinds.

The Inbox slices are in [go-hub-inbox.md](go-hub-inbox.md), the chat's in [iphone-chat.md](iphone-chat.md), the `session_chat` source's read order and feed cache in [session-chat-feed.md](session-chat-feed.md) ("Session open speed").

## What triggers a publish

- **The change watch** polls `PRAGMA data_version`: every 250 ms while a phone was in touch within the last 10 minutes (`ActiveWindow`), else every second. `ChangeTables` maps tables to kinds.
- **Nudges** come from the action handlers and the session-state lane. `PublishNow` (only the kinds an applied phone action nudges) skips the debounce. One that arrives during a cycle is taken between its kinds and saved next, not after the cycle. It is still held by the transport's spacing and by a failed save's retry.
- **A full diff** every 60 s (`FullDiffEvery`) rebuilds every kind. Each record has a stored hash, and only changed records are sent.

## Saves on the relay

- **Debounce.** The urgent kinds (`UrgentKinds`: asks, ask alerts, device grants, permission requests, the chats and Tune) wait 150 ms, at most 1 s. The others are collected for a fixed 1 s from the first one marked.
- **Order.** The heartbeat, the urgent kinds, the nudged kinds, then the rest in one batch (`batch.go`) of at most 768 KiB a save, so a batch is one relay request. Hashes, outcomes, retries and deletes stay per kind.
- **A refused batch** falls back to one save per kind in the same cycle when the refusal depends on what was sent (`hub_quota`, or any that is not cycle-wide). A batch is judged over all its kinds' records: one refused whole ends the cycle and its kinds go on their own from then on; one that took any record leaves the refused ones as their kinds' skips.
- **A kind that failed goes alone.** One whose last save failed with `ErrUnavailable` or `hub_quota` goes on its own after the batch until it is saved, the longest-failed first (`Publisher.alone`), so one kind whose content always fails starves no other. The urgent kinds keep their place.
- **Not batched**: a newly linked phone's first cycle, and CloudKit (spacing 2 s instead of 150 ms).
- Records sealed under an epoch retired meanwhile are not sent. An envelope is at most 900 000 bytes (`secure.MaxEnvelopeBytes`).

## When a save fails

- **One kind only.** The later kinds still go, and only the failed one is retried, on its own backoff: 1 s doubling to 10 s, up to 5 min for `record_too_large` and `unsupported_version`.
- **The whole transport or zone**: `unavailable`, `hub_quota`, `rate_limited`, `forbidden`, `not_vouched`, `unsupported_version`, `entitlement_inactive`. These, the end of the context, a pause and an epoch rotation end the cycle. The kinds it never tried back off by the class of the failure that stopped it, by the plain backoff after a rotation, and not at all after a pause.
- **`hub_quota` on the relay does not end the cycle** (except in a newly linked phone's first one): a kind that does not fit must not hold back the others. A refused kind's backoff there doubles up to 60 s (`RetryQuotaMax`), an urgent kind's and the heartbeat's to 10 s.
- **`unavailable` in the outcomes.** A save, a delete or a save of alert signals whose every record is refused `unavailable` counts as a transport failure, and the log names the first record refused. A write with any record done, or refused for another reason, skips the refused ones and goes on.
- **Held kinds.** After `RATE_LIMITED` the wait is the relay's `retry_after_s`, at most 60 s. A held kind keeps its time across the periodic full diff and a Resume's, which cover only the kinds not held. A Resume after a transport switch drops the old transport's retries and keeps the spacing.
- `last_publish_at` moves unless the cycle tried kinds and finished none.

### What the log and the phone see

- **The log names the reason, never the error's text** (`internal/hub/logreason`): the relay's code when the chain has one, else the deepest typed Go error, else `untyped`. It covers a failed cycle (with the kinds it retries), a kind's source read, a phone's mailbox read and the relay readers sync.
- **Repeats.** Each line goes through a `logreason.Limiter` (one per publisher, processor and hub runtime): the first copy is logged, then at most one per 10 minutes with the number held back. The cycle line is keyed by its reason alone, because the kinds vary through one outage; the mailbox line by device and reason; the source line by kind and reason.
- `hub status` and the Relay row of Settings → Mobile show a relay that is not connected, since when, and the last save.
- **`stuck_since`** in the heartbeat (Unix seconds) is when the oldest kind whose last attempt did not go through whole first failed: a failed save or read, or a record the cycle skipped (oversized, unsealable, refused). `Publisher.StuckSince` keeps it per kind (`stuck.go`) until an attempt goes through whole. A rotation's abort counts neither way, and a source's `ErrKeepPublished` is no failure. The phone's use of it is in [mobile-companion-phone.md](mobile-companion-phone.md), "The data's age".

## A publisher pause

`Publisher.PauseFor` holds the publisher: no paying phone, a transport switch, no iCloud, a CloudKit reset, staged assets, a hub not vouched for.

- **A running cycle ends.** Its reads are cancelled at once and no further kind is read. The one Save or Delete call in progress gets up to 10 s (`pauseWriteGrace`), all its requests included; once answered it is recorded in `slice_state` as usual. No other call begins, except the one for an alert's signals, which follow their alert within the same grace. A call that outlives the grace is cancelled and unrecorded as a whole. `PauseFor` returns once the cycle has ended.
- **It is no failure**: no error, no backoff, no `stuck_since` for the kinds it cut off, which the full diff after Resume covers. A kind that failed before the pause, or a refusal that arrives with it, keeps its error and backoff.
- **Limit.** A write cancelled after the grace has an unknown outcome, as when the daemon stops in one; the next full diff saves the record again. So a new record whose save landed and whose item then leaves its source stays in the zone, and a record whose delete landed and whose item returns unchanged stays absent until its payload changes. The CloudKit bridge has no cancel, so it may finish the request after `PauseFor` returned.
- A relay batch is one such Save for all its kinds: recorded for each or for none. A pause while it is still collected sends nothing.
- Tests: `slices/pause_midcycle_test.go`, `slices/batch_pause_test.go`.

## The heartbeat

It is stamped at least every 15 minutes (`HeartbeatInterval`; 2 minutes in always-on mode), and at once when one of these optional facts changes. An older phone ignores what it does not know.

- `hub_kind`: `mac` in a desktop host's live mode, else `server`. The phone words its allow steps by it: the Mac app's Settings → Mobile for `mac` or no kind, `watchtower hub allow <phone id> …` otherwise.
- `background_ai`: `allowed`, `paused` (the owner's answer, or none yet) or `organization` (the AllowBackgroundAI policy), from `BackgroundAIValue(aiconsent.Current())`. An absent or unknown value reads as nil on the phone.
- `capabilities`: among them `recordings`, the owner's recording switch (`hub_meta`, on by default only after the first Desktop heartbeat was seen). Off answers an upload the final `failed` / `not_supported`; a held upload gets `failed` / `expired` 7 days after its first hold.

### Its stamp does not wait

- **First in the cycle.** The heartbeat leads `publishOrder`, so no other kind's slow read or save delays it. It is not one of `UrgentKinds`; a newly linked phone's cycle still publishes the urgent kinds before it (`fillOrder`).
- **Bounded read.** Its accounts read of the main database ends after 5 s (`heartbeatAccountsTimeout`). On a timeout or an error the stamp goes out with the accounts last read, logged once per streak, and the next good read restamps. A pause or a stop during the read stamps nothing.
- **A failing heartbeat on the relay goes last.** When its own save failed with `unavailable` or `hub_quota` it is treated as any failing kind until it is saved once, so only the first cycle that meets the failure stops before the others (`batch_pause_test.go`).
- **Once more at the end.** When the restamp falls due while the later kinds run, the same cycle publishes it again at its end (`heartbeatDueAgain`, no second accounts read unless it stamps), carrying this cycle's `last_publish_at`. A cycle that a pause, a stop, a rotation or a whole-transport refusal ends early does not; nor does one whose first try was deferred, failed or refused.
- **One writer.** Only the publisher's cycle stamps, and cycles run one at a time, so the later stamp wins. A nudge cycle stamps only if it was asked for the heartbeat.
- **Limits.**
  - While the main database is starved, every full diff spends up to 5 s on the accounts read before the first urgent kind, and up to 5 s more at its end when it stamps there. The 5 s cover the wait for the connection, not a block inside the driver's prepare, which does not observe the context.
  - CloudKit cycles and a newly linked phone's do not reorder, and a phone stays newly linked until one cycle completes with no error. So a heartbeat that keeps failing there lets the other kinds go only in the cycles that run while it waits out its retry. If CloudKit refuses the heartbeat's record alone as `unavailable` every time, every cycle stops before the other kinds, the urgent ones included.
- Tests: `heartbeat_first_test.go`.

### Heartbeat copy in the mailbox

The data zone's `heartbeat` is restamped all night, so in a long log it sits near the end, and a phone that comes back reads it last. So each saved restamp is also copied into every linked relay phone's own mailbox.

- **When.** The publisher's `OnSaved` calls `HeartbeatCopier.Notify` with the saved payload's `UpdatedAt`. `Refresh` sends one more copy of that stamp when only the first-load hint moved: the count is taken, `ready` or `missing` changes, a `device_grant` is saved, the hub's gate is released, or a transport switch ends without a rotation. Neither call blocks (both run under the publisher's cycle lock); what is asked while a copy runs folds into one more copy.
- **What.** `HeartbeatCopier.Run`, one goroutine and the only writer, calls `Processor.CopyHeartbeat`. It seals one record per phone, kind `heartbeat`, payload `wire.HeartbeatStamp` (`{"updated_at", "first_load"?}`), in the epoch the phone is known to open (`Config.HeldEpoch`), and saves it as an upsert (`ExpectNone`, one live record per mailbox) within 30 s. `secure.relayKinds` allows the kind.
- **Who gets none.** A phone known to open no epoch, and one whose approved epoch left retention before the seal (`ErrEpochNotAccepted`): a phone built before the copy existed would hold its relay feed on a record it cannot open. Nor does a paused or standby processor, or CloudKit's shared `RelayZone`. A mailbox with no link nonce gets the copy without a hint.
- **Retries.** A copy that missed a phone is tried again after 5 s, 30 s and 2 min, for the failed and skipped phones only; one that failed as a whole, or went without its hint, goes to every phone again. Then it waits for the next notify, which also wins over a waiting retry. A restarted hub copies at its first restamp. A save refused with `ErrEntitlementInactive` is reported to the switcher.
- The phone's side is in [relay-client-follower.md](relay-client-follower.md), "The heartbeat copy in the mailbox". Tests: `heartbeat_copier_test.go`, `heartbeat_copy_runtime_test.go`, `internal/hub/actions/heartbeat_copy_test.go`.

## First load of a newly linked phone

Spec: [2026-12-24-phone-first-sync-design.md](../superpowers/specs/2026-12-24-phone-first-sync-design.md); code: `slices/first_load.go`. While no phone is linked only the unlinked kinds are published, so the first linked cycle fills the zone while the phone already pulls it. The heartbeat carries `capabilities.first_load: "on"`, and each mailbox copy `first_load: {link, epoch, ready, kinds?, missing?}`. The fill lives in memory, written by the publisher's cycle only.

- **Count.** A newly linked cycle publishes the urgent kinds and the heartbeat, reads the other sources once, counts their items, then publishes the rest. A source whose read fails is left out. The urgent kinds and the heartbeat are counted from `slice_state` (`Store.SliceCounts`); so is every kind once ready, and in a fill that a rotation began after a ready one.
- **`device_grant` is never counted**: the zone holds a keybox per phone and a phone stores only its own, so two phones would never reach the total. Another transport's zone sends no count until it is full.
- **Ready** is cleared by a cycle with no phone linked, a key rotation or a changed transport. A kind goes through, or holds it:

  | Outcome of a kind | Holds `ready` |
  |---|---|
  | Published (single records skipped or refused for good do not matter) | no |
  | Its own source read, record build or save failed | up to 2 min from the start of the fill (`firstLoadHold`), then the kind is named in `missing` |
  | The source answers `ErrKeepPublished` (only `mac_load`) | no |
  | The whole transport refuses, or a pause or rotation cut the cycle | until a cycle gets through |

  A kind leaves `missing` when it goes through later. A whole-transport refusal also drops the own failures of the kinds it stopped.
- **A held hub.** A fresh hub is held until its first phone vouches for it. `noteLinkWhileHeld` remembers that it saw no phone, so the first cycle after the hold is a newly linked one.
- **Limit.** The count does not survive a restart: a hub restarted before `ready` sends no count until `ready`. The full diff still publishes everything and sets it, so the load ends.
- Tests: `first_load_test.go`.

## The workbench record

It carries an optional `board_columns`: the workbench's Kanban column titles in order, from `workbench_board_columns`, for the phone's board lanes.

## Runners on request

Session reports, summaries and git status come from runners with a background cadence. A phone's request does not wait for that floor.

- **`session_report_request`** wakes the report runner with `runnerWake.signalNow`, which ends at once the wait, or the gap a background signal started. Accepted at most once per 60 s per session (`RequestSpacing`; a refused one sends no signal). A stored requested report also runs its workbench's summaries in the same pass, skipping `SummarySpacing` once for that workbench only (`cadence.requestNow`), because gh just refreshed the PR cache they read.
- **`session_chat_request`** opens its watch through `SessionChatSource.RequestWatches`, which wakes the chat loop instead of its tick.
- **A background signal** (a session state change, `SessionStateChanged`) keeps the 5 s minimum gap and the spacings. So after a phone's `session_start` or `session_input` the record shows at once, but its report fields follow the background cadence. That is deliberate: input is frequent and report runs are costly.
- **Bursts.** Requests during a pass cost exactly one follow-up pass: the wait takes every pending signal of both kinds. A report pass in flight is not interrupted (up to 30 s per report).

**Failures.**
- The host closing mid-pass: the run in flight stores nothing and the request stays due for the next pass of the same runner.
- A requested run that fails or times out keeps the stored report, consumes the request and leaves the summaries to their cadence.
- A restart loses a pending request: the wake, the flags and the chat watches are memory only, and the action is already applied. The first pass after the start runs every live session and every session without a stored report (offline, no gh) and republishes the stored ones. The phone repeats `session_chat_request` every minute.

**Runs given up on.** The main database's pool has one connection, so a run whose reads ignore its timeout would keep waiting while the next queues behind it.
- The reads behind the report, its summaries and the git refresher take the run's context (`GetWorkbenchBoardContext`, `SessionLinkedTargetsContext`, `GetWorkbenchContext` and their siblings in `internal/db`), so a timed-out read leaves the queue. Use the context form in any new read there.
- A run that was given up on but has not returned is tracked per session or workbench by `inflight` in `runner.go`: no second run starts for that key until it returns, the stored value stays, one line is logged, and its return starts the skipped run at once.
- Limit: the tracker lives in the runner, so a hub restarted in the same daemon starts with an empty one, at most one extra run per key per restart. The session chat runner is not covered.

**Writers.** `session_reports` (sidecar) is written only by the report runner's loop, and the session chat payloads only by the chat loop. Background and requested passes are the same serial loop, so the later pass wins. The request flags are written by the handler, the state lane and the loop under one mutex; `restore` ORs a cut run's flags back, so a request that lands during a pass is never lost.

Tests: `internal/hub/slices/sources/runner_test.go`, `session_report_test.go`.
