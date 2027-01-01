# Always-on hub: the host runner

The loop that runs on each linked host: who may write now, take-over and hand-back, the workspace key and its rotation, the status block, and the removal of an always-on host. Overview: [always-on-hub.md](always-on-hub.md). Contracts: [AOH-01, AOH-04, AOH-05](../inventory/always-on-hub.md).

## The runner

`internal/aoh/host` is one goroutine per linked host (`Host.Run`), started by the daemon (`cmd/aoh_runner.go`) once a workspace link exists. It ticks every `DefaultTickEvery` (15 s) or on `Kick`, and it alone does the hand-back's relay I/O. The main steps of a tick, in order (the take-over gate, hand-back, rotation and unlink steps are in their sections below; the seed, the access stamps and the steps that only the lease holder does are in the other parts):

1. Runs the offline steps (the purge conversion), whatever the relay does.
2. Takes in new keys, before it reads the lease.
3. Ticks the writer lease (`internal/aoh/lease`), stamped with the journal format and the build version.
4. Runs the host-local steps (`Config.Tickers`), each within `localStepBudget` (30 s), so that a provider that hangs cannot hold back the next renewal. Sign-in flows run on the always-on host only.
5. Pulls and applies the peer's journal. The cursor moves only once every batch is applied.
6. Packs and ships its own seqs, at most `maxShipRounds` (8) rounds.
7. Publishes `applied/<self>`: the seqs that it applied, its resend ask, its report and its accounts and connections without secrets. An unchanged record with a report is saved again after 2 minutes. A resend request writes the record without a report; the receiver then keeps the last report that it had, also over a restart (`TestAOHPeerReportSurvivesResendAndRestart`).
8. Reads `applied/<peer>`, prunes shipped seqs below it and serves a resend ask once. With no peer host it prunes every shipped seq.
9. Runs the `Cleaner` hooks.

An account list that was never read stays unknown (`Grants` false), never empty. A failed read keeps the last good list.

Files in the hub dir:

- `aoh-runner.json`: the take-over gate of each epoch, cursors, the served ask, the peer's last report. A damaged file is started over. The state is saved before the writer gate opens. Otherwise a crash after the first gated write would make the next start void that write.
- `aoh-runner-status.json`: the held state. The CLI's sync gate reads it through `host.ReadHeld`, which fails closed on another boot or a passed deadline.
- `aoh-runner-workspace.json`: the workspace of the link (below).
- `aoh-runner.lock`: one runner per hub dir.

### Workspace binding

There is one hub dir per host and the link names no workspace. The runner binds the link to the workspace of the first daemon that runs it. A daemon of another workspace starts no runner (`host.ErrOtherWorkspace`), gets no journal triggers, and its gate stays shut. The check uses the workspace that the daemon opened, not the config as it is now. A start that fails half-way never pins the link, because the binding is written last.

## When this host may write

`HeldNow` is true only when all of these hold:

- This host holds the lease.
- The take-over gate is open. After a take the runner first applies up to the larger of the old writer's `final_seq` and the newest complete seq seen right after the take. The target is saved per epoch.
- No hand-back is under way.
- No batch of a newer format waits.

The daemon brackets gated phases with `PhaseStart`, `PhaseEnd` and `CycleEnd` (`internal/daemon/aoh_phases.go`). A refused phase is skipped. A wake calls `Resume`. The hub's `AOHRelay.Get` gives a connection only while the hub runs and is admitted (`hub_off`, `not_admitted`).

**Background AI paused** does not touch the lease: a paused host still renews it (`TestAOHPausedBGAIStillRenewsLease`).

**Knowledge never runs on the always-on host.** `Daemon.knowledgeOffOnAOH` stops image descriptions and the Confluence sync there and runs the Knowledge index as if it were off: the built-in guide and the prune of `kb_dirty` only (`TestAOHKnowledgeOffOnAOH`). An unreadable link counts as the always-on host. The prune (`kb.PruneUnindexedDirty`) is what keeps the marks of Apply bounded on a host without Knowledge.

## Hand-back

The primary's runner asks with `RequestHandback` once its Mac is back. The always-on host then:

1. Lets the open phase end and starts no new one. The request takes effect before the tick's pull.
2. Ships its tail. It goes on only after a Pack came back empty, because a short Pack may have left rows past its cap.
3. Releases the lease with `final_seq`.

The primary takes the lease and opens its gate once it applied up to `final_seq`. After a release or a loss (`ErrFenced`) this host writes nothing more.

## Formats and mixed versions

- The lease record and every batch header carry `format` and `version`. A host refuses a lease or a batch of a newer format and reports `format_mismatch`; nothing is applied (AOH-05, `TestAOHFormatMismatchRefusesHandback`).
- **A stamp never goes down.** A host rolled back to an older build stops holding its own lease and leaves the newer stamp (`TestAOHLeaseFormatRolledBackPendingReleaseKeepsStamp`).
- **Gotcha: automation start forms did not raise the format.** An older host skips a run with `error_kind = 'input'` and a second queued run with form values, and loses `input_json` of the runs that it applies. A later upgrade repairs nothing, because `applied_seq` moved on. Upgrade both hosts before using start forms.

## Failures

- **Relay away or hub off:** the tick writes nothing.
- **Killed between a write and its ship:** the next run ships the rows (`TestAOHKillBetweenWriteAndShipEqualsUninterrupted`).
- **Restart in the take-over gate:** the gate is reused (`TestAOHRestartMidGateKeepsGate`). Restart between pull and apply: the batches are pulled again.
- **The release fails:** the lease retries it and this host is not held meanwhile.
- **The gate's target cannot be saved:** the gate stays shut and each tick saves the same target again.
- **Lease lost and held again at a new epoch:** a void pass runs before the first gated phase, so rows written in the gap never ship (`TestAOHRegainedLeaseVoidsGapWrites`). A failed pass keeps the gate shut and the hand-back unreleased. A restart in between still owes it (`TestAOHRestartAfterLossStillVoidsGapWrites`).
- **A sleep or relay gap shorter than the lease** renews the same epoch and voids nothing (`TestAOHSuspendUnderTTLKeepsUnshippedWrites`).
- **The pull cursor expired:** the zone is read again from 0. While a batch then waits, each tick reads from 0 again.
- **Repeated resend asks** keep the time of the first one, so the orphan clock does not start again. An ask widened to an earlier seq does start it again, because nobody asked for those seqs before.

Limits:

- A CLI write outside a daemon phase is not waited for by the hand-back. Landing between the last ship and the release, it never reaches the peer.
- A gated phase can still start up to one tick after the hand-back request reached the relay.
- Quick Connections are keyed by name in the published list.

## Workspace key and rotation

`link.Keeper` (`internal/aoh/link/keys.go`) runs before the lease is read, so a host that slept through a rotation can open a lease sealed under the new epoch in the same tick (`TestAOHKeyIntakeRunsBeforeTheLease`).

- **Keyboxes.** `kb/<member device id>/<epoch>` holds one epoch's secret, sealed for one member and signed by the host that wrote it. Each host writes them for its linked phones; the primary also for the always-on host. A member's box for an epoch that the host no longer holds is deleted.
- **Dual path.** Go `peer.SealKeybox`/`OpenKeybox` and Kit `AOHKeyboxReader` share `internal/aoh/peer/testdata/keybox_vectors_v1.json` (`TestKeyboxVectors`, `AOHKeyboxReaderTests`). Both refuse an epoch that they hold under another key. The always-on host also takes a keybox that arrives late, below its current epoch (`TestAOHLateKeyboxBelowCurrentIsTaken`).
- **Rotation.** Only the primary rotates (`RotateFor`): for an unlinked phone (`rotate/<phone>`), a purge record, a removed always-on host, and the hub's relay key epoch (weekly). One epoch covers all new requests.
- **Durable first.** Nothing is sealed under an epoch whose ring write is not confirmed on disk. The keeper confirms the ring before anything else, and the tick ends before the lease while it cannot (`TestAOHNothingSealedUnderAnEpochNotDurable`, `TestAOHNoKeyboxForAnEpochNotDurable`).
- **Readers.** `aoh-readers.json` records a phone's grant as pending before the relay is asked, so a grant whose answer was lost is still taken back (`TestAOHReaderAddLostAnswerStillRevoked`). Confirmed grants are made again every hour, so a phone paired with both hosts keeps reading after one of them unlinks it (`TestAOHPhoneOfBothHostsKeepsReadingAfterOneUnlink`). A refused grant is asked for again every 10 minutes.
- **An unlinked phone** first loses every grant, then `rotate/<phone>` is written, and only on a complete view of the zone (`TestAOHRotationAskedOnlyOnACompleteView`).
- **Old epochs** leave the ring after `EpochRetention` (30 days), once no lease, config or applied record is sealed under them. The writers seal those records again after a rotation (`TestAOHLongLivedRecordsReencryptedOnRotation`).

Limits: a phone unlinked in the middle of a tick reads until the next one. After a rotation, packed rows that did not ship carry the old tag and are packed again.

## Status block

`hub.AOHStatus` is the state that the host row, `hub status`, `watchtower aoh status` and the phone's heartbeat show. The runner goroutine is its only writer (`cmd/aoh_status.go`, to `aoh-status.json`, after every tick, with the hub on or off). The hub only reads it, and only for the link that it was written for.

- **How the peer's state travels.** Each host's report (name, kind, version, reasons, model route, background AI, stalled accounts) rides in `applied/<self>`. The primary does not read the other host's heartbeat.
- **Reasons, in display order:** `format_mismatch`, `relay_unavailable`, `clock_unsynced`, `llm_route_refused`, `llm_login_expired`, `needs_relay`, `account_unmapped`, `removed_suspected`. `reseeding` has a place in the order, but nothing puts it in the block yet. The runner's own reasons are finer (`internal/aoh/host/host.go`); `buildAOHStatus` maps only some of them, and the passing ones (`ship_pending`, `catching_up`, `handing_back`, `hub_off`, `seeding`, `reseeding`, `apply_failed`) stay out of the block.
- **The reasons are the always-on host's.** The primary adds only what it alone sees. Its own relay, clock and model state stay out, and its own stalled accounts go to `primary_stalled_accounts`.
- **Away.** The peer counts as away when its last applied record is older than 5 minutes. Old reasons are then not shown as current. `relay_unavailable` never leaves the host that has it: a report that arrived proves that the relay works.
- **Heartbeat.** `aoh_reason` is the first reason while the block is under 5 minutes old. An always-on host restamps its heartbeat every 2 minutes, inside the phone's 5-minute limit.

**Model reasons and route.**

- `providers.NoteHostOutcome` keeps one reason per provider: a refused route or an expired sign-in sets it, a success clears it, any other failure leaves it. A call that its own context cut is not counted. An enabled fallback's reason shows only while it is newer than the main provider's last success (`TestAOHFallbackReasonYieldsToPrimarySuccess`).
- `llm_route` is `key`, `plan`, `none` or empty (not known, or a local provider). A key file or key variable gives `key`. For Codex a sign-in file gives `plan`.
- For Claude the CLI is asked (`claude auth status --json`), because Watchtower never reads Claude's sign-in (PLANUSAGE-01). It runs off the runner goroutine, at most every 5 minutes, for at most 15 s, and its process group is killed.
- `llm_route` is the route of the daemon's own calls. Scheduled `agent()` children get no key (AUTO-07), so those recipes need a CLI sign-in even after `aoh llm set-key`.

Failures: a stopped runner leaves its last block, dated by `as_of`. A damaged block is left out of `hub status` and fails `aoh status`. `relay_unavailable_since` starts again after a restart. Guards: `TestAOHStatusReasons`, `TestAOHReportReachesPeer`, `TestAOHStatusRoundTripNeverNull`, `TestAOHHeartbeatReasonFreshOnly`.

## Removing an always-on host

`watchtower aoh unlink [--json [--stream]] [--gone-for-good [--link <id>]]` only records the request in `aoh.json` and follows it. It is refused under an agent. The runner does the work (`link.Unlinker`, at the end of every tick), so a closed terminal, a crash or a restart goes on at the recorded step (`TestAOHUnlinkResumesAfterCrash`, `TestAOHWipeResumesAfterCrash`).

**On the primary:**

1. `handback`: waits until it holds the lease. A live host hands its tail back first; a dead one loses the lease at its TTL (`TestAOHUnlinkWhileHoldingHandsBackFirst`, `TestAOHUnlinkDeadHostTakesByExpiry`).
2. `removed`: makes the always-on host a reader of the zone, then saves the signed record `removed/<aoh>`. In this order the removed host cannot write over the record (`TestAOHUnlinkRemovalBeatsAHostileAOH`). The record is written only when absent, so a retry keeps the first one; one that cannot be verified is overwritten. From here the runner is fenced: it takes no lease, ships nothing, and its gate is shut in the same tick (`TestAOHUnlinkFenceShutsTheGateTheSameTick`).
3. `rotate`: waits for a new key epoch, which the removed host never gets.
4. `drop`: local cleanup (below).

**On the always-on host**, after a verified removal record or `aoh unlink` run there. No step needs the relay:

1. `hub_off`: turns its hub off and removes its phones, also as readers of the zone. Relay errors are retried for `ReaderRevokeGrace` (10 min), then it goes on. Without a running hub it changes the hub's database itself, and only under `hub.lock` (`TestAOHUnlinkFinishesWithNoHubAttached`).
2. `grants`: removes every connection and account. The revoke at the provider is best effort; a local delete that fails holds the step, because the drop must leave no secret behind. They go one at a time, each within `aohGrantTimeout` (12 s). The first always starts; a later one starts only if that much of the tick is left, else on the next tick.
3. `drop`.

**Drop** empties the journal tables and removes the triggers (`journal.Leave`), the runner's files, `aoh.json`, then the key ring. The runner ends with `host.ErrUnlinked` and the host runs as unlinked. A later link starts a new runner.

**After it.** `aoh-removed.json` keeps an entry. The daemon's sweep, once a minute, erases a ring that a crash left, and on the primary deletes the zone after `ZoneRetention` (30 days), or at once after `--gone-for-good`. The relay cannot remove a hub device, so this deletion is what ends the removed host's access. A new link gets its own ring and still loses the old zone (`TestAOHRelinkAfterUnlinkGetsNewLinkID`).

**Only a verified removal record erases.** When the relay refuses the zone, the host reports `removed_suspected`, writes nothing and keeps everything, because this can be a relay fault (`TestAOHFalseNotPermittedKeepsKeys`, `TestAOHForgedRemovalIgnored`). A host that comes back after its zone was deleted stays so until the owner runs `aoh unlink` on it.

**With Mobile sync off** the removal uses the stopped hub's own relay connection (`AOHRelay.Stopped`), only while an unlink is under way.

**Writers.** `aoh.json`: the request, the Unlinker, `watchRemoval` and the drop, each under the link lock and after a new read. The progress file `aoh-unlink-progress.json` has one writer, the Unlinker. The gone-for-good mark wins over a drop that runs again.

**`--json --stream`** prints one JSON object per line, and the Desktop reads it: `step` (`handback`, `removing`, `dropping`), `waiting` with `until`, `waiting_relay`, `daemon_down`, `error` (not the end: the daemon retries) and a last `done` with `ok`. A failed `done` carries `error`: `refused`, `not_linked`, `linking`, `not_removed` or `failed`. `--link` marks one removed host and never touches the live link (`TestAOHUnlinkGoneForGoodLinkLeavesTheLiveLink`).

Tests: `internal/aoh/host`, `internal/aoh/link`, `internal/aoh/simtest`, `internal/daemon/aoh_phases_test.go`, `cmd/aoh_runner_test.go`.
