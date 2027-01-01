# Mobile companion: how the phone fetches and reads

When the phone asks for data, how screens read the replica, and the rules that keep the app from being killed in the background. Overview: [mobile-companion.md](mobile-companion.md). The replica, outbox and hydrator themselves: [mobile-companion-kit.md](mobile-companion-kit.md). The relay's socket and live reads: [live-link.md](live-link.md).

## Reading the replica

- **One read for the app.** `AppEnvironment.workbenchReplica` observes the replica and decodes every workbench slice and the heartbeat into one `WorkbenchReplicaSnapshot`. The Inbox, the Workbench and the badge share it. A record that does not decode is skipped and counted in `skippedRecords`; it is logged only when the counts change.
- **Never observe `slice_records`.** Each observation uses `ValueObservation.tracking(regions:fetch:)` over `slice_kind_versions` plus its own tables (the workbench and Settings add `pending_actions`; recordings add the phone's ledger).
- **Decode only what changed.** A model-owned `ReplicaDecodeCache` keeps each kind's decoded value with the version it was read at. So a heartbeat write decodes only the heartbeat. A restart of the observation keeps the cache. It must start empty when the source changes: Settings does so for another replica or device id (the link flow swaps the environment, and the old tower's heartbeat must never be served), the recap on each `observe`.
- **A locked phone.** A list read skips the rows it cannot open while locked and returns the rest. The cache keeps nothing from a read during which `ReplicaStore.keyRefusalCount` moved, nor from a read that threw `.locked`. Every live observation restarts at `protectedDataDidBecomeAvailable` and decodes those kinds again although their versions did not move.
- **Errors.** GRDB ends an observation for good on its first error. `ResilientObservation` logs it, reports to `ObservationHealth`, waits 1 s (doubling to 30 s, back to 1 s after a value) and starts a fresh one. Every observation on the phone goes through it.

## Background rest

- `ReplicaObservationGate.shared` suspends every `ResilientObservation` while the app is in the background. Only `.background` counts: an inactive app is still on screen. A launch into the background starts suspended.
- A suspended observation holds no GRDB observation, so no write wakes it. The resume starts each afresh and delivers the latest value once.
- Nothing that background work needs may be an observation. The outbox, the uploader, the relay feed and the notification paths read the store directly.

## No lock across a suspension

The replica sits in the shared app-group container, and iOS kills an app (0xdead10cc) that is suspended while it holds a lock on a file there. Rule: **no replica transaction may be open when iOS can suspend the app.**

- The live replica opens with GRDB's `observesSuspensionNotifications`. `DatabaseSuspension.shared` posts the suspend notification whenever the app is in the background and nothing holds it. A suspension rolls an open transaction back; a later statement fails with `SQLITE_INTERRUPT` instead of taking a lock.
- Work that must write in the background holds it through a named `BackgroundWork` (a background task plus a hold, ended once): a push's fetch (`silent-push-fetch`), the boot (`app-boot`), and every recording save (`recording-save`). A capture whose audio runs holds it too (`PhoneRecorderController.onAudioRunning`).
- When iOS grants no background time, the hold is taken only in the foreground. In the background none is taken, because no expiration would ever suspend the replica again.
- When the push's background task expires, only the push's own hold goes. It never takes another holder's.
- CKSyncEngine writes the CloudKit transport's own store at any moment, so that store cannot be suspended. The phone therefore keeps it **outside** the app group, in its own Application Support (`AppEnvironment.liveTransportStorePath`). A store an earlier build left in the app group moves there once, side files first; a failed move puts them back and opens the old path for that launch. The path is resolved once per process.
- Tests: `BackgroundWorkTests`, `RecorderTests.testAnAutoFinishInTheBackgroundHoldsTheReplicaForTheSave`, `AppRootWiringTests`, `ReplicaTests.testASuspendedReplicaRefusesWritesUntilResumed` (Kit).

## Fetching over CloudKit

The phone fetches when something changed. Every fetch reaches CloudKit once, hydrates the data zone, and reads the relay zone from what that buffered: the hydrator and the feed never pull on their own.

**Two depths** (`RemoteFetchDepth`):

- **full** (`CloudKitTransport.pull()`): the engine fetch plus a forced poll of the zones. For the safety poll, pull to refresh, the return to the foreground, the launch and the link flow.
- **push** (`CloudKitTransport.fetchForPush`): CKSyncEngine fetches on a push by itself, so a push waits for that run instead of asking twice. It fetches through the engine itself only when no run begins within 2 s (`pushEngineGrace`) or a running one does not end within 30 s (`engineRunEndWait`). That fallback adds the zone poll only in the foreground: the engine fetches only the zones a *delivered* push named.
- A `pull()` that arrives while a push still waits takes the push over. There is one manual fetch at a time. A push under a server-requested wait or after the unlink sends nothing and throws nothing.
- What the engine's own run buffered is applied at once while the app is active. It is skipped while another fetch still waits on CloudKit, since that one hydrates right after; if that one fails, the skipped apply is run.

**When** (`SessionCadence`):

| Trigger | What happens |
|---|---|
| Safety poll | one full fetch every 60 s for the session on screen; only while the scene is active (the recorder's audio background mode does not keep it running); restarts from each foreground push |
| Return to the foreground | a full fetch, unless the last good one is under 5 s old (`foregroundRefetchAfter`); then only a local apply |
| Silent push | fetched at once; pushes that arrive while a fetch runs share one follow-up fetch, so a burst costs at most two |
| Launch | one full fetch; a launch into the background takes the push's light depth, and the first activation then fetches in full whatever the last fetch's age |

The cadence of the sessions that are not on screen is in [mobile-companion-multi-hub.md](mobile-companion-multi-hub.md).

- **Active state at launch.** `AppEnvironment.isActive` is seeded from `applicationState == .active` (`startsActive`). A launch into the background starts no safety poll and uploads no recording.
- **A push's route.** It goes by database scope (`AppEnvironment.handlePush(scope:)`). A session of another database only notes it (`HubSession.noteForeignPush`) and, on a background launch, skips its launch fetch altogether.
- **Completion.** Every push's handler gets the outcome of the fetch that served it: `.newData`, `.noData` or `.failed`. After 25 s (`PushCompletion.deadline`, inside iOS's limit of about 30 s) it gets `.noData` and the fetch goes on. Exactly one of the two completes it.
- **Boot, after the first fetch:** the 24 h sweep of actions that were never answered, the recovery of cut-short captures, and, only when active, the upload pass.
- CloudKit failures and hydrate failures log apart, with the trigger and the depth.
- Tests: `FetchCadenceWiringTests`, `CloudKitTransportPushFetchTests` (Kit).
