# Shared press key — the hosts dedupe a rerouted Inbox press

**Status:** draft
**Target:** #3277
**Owner decision:** ask #2914 ("Общий ключ нажатия": a resend carries the id of the original press; the hosts dedupe by it, Go and phone; the phone's state machine gets simpler).
**Prior art:** branch `fix/3277-retry-double-send` (4 commits over `ca08fc1885`, `4769d04c34` … `1b57fb24ed`). It is not merged; this spec replaces it. Read its `InboxCenter.swift` diff and `AOHNotHolderResendGlueTests` for the windows it chased.

## 1. Problem

An always-on hub workspace has two hosts. Only the writer-lease holder applies a phone Inbox press (`inbox.act`, `Spec.Replicated`, AOH spec P1). The non-holder refuses it `not_holder` and writes nothing, and the phone sends it on to the other hub (`AppEnvironment.resendNotHolder`, request id `<refused id>:resend`).

Each host dedupes only by `request_id`, in its own `tower_requests` ledger, which never ships (HostLocal). A Retry gets a fresh request id from `TowerClient`, a resend gets its `:resend` id, and the other host never sees the first host's ledger. So the same press can be applied twice: once under each id, or once on each host. The fix branch tried to stop it on the phone (takers, withdraw, `rerouteEnded`, `onQueued`). Each of its four review rounds found a new window, and three findings are still open (§7). The phone cannot know what a host applied. The hosts can.

## 2. The press id

- **What it is.** `press_id` is a UUID (lowercase) that the phone makes once, when the owner taps. It stays the same for every send of that tap: a TowerClient re-send, the outbox Retry, the Retry of a live refusal, the live resend and the queued reroute. Request ids still differ per send. `press_id` names the gesture and `request_id` names one delivery of it.
- **Where it lives.** It goes in `api.WriteParams` as `PressID string json:"press_id,omitempty"`, next to `request_id`, so the generated `ActRequest` gets an optional `pressID`. Run `make gen-interface`. The interface version changes, and the `ActRequest.json` golden in `internal/tower/api/testdata` gets the field. The tower reads it only for a `Spec.Replicated` command (today only `inbox.act`) arriving over the hub (`Origin.Transport == "hub"`). The Mac's own socket calls never send it, and the tower ignores it on them.
- **A queued press from before the update** has no `press_id`. When the phone reroutes it, the phone uses the row's own `request_id` as the press id. That value is stable across relaunches, and the first send wrote nothing (it was refused `not_holder`), so no record can be missing.
- **Compatibility.**
  - Old phone → new hub: no `press_id`, so no press record. The behaviour is today's: `request_id` dedup only.
  - New phone → old hub: Go's decoder drops the unknown field, so the old hub does no dedup. The phone therefore resends a `not_holder` press only when **both** hubs of the pair announce the capability (next item). Otherwise the refusal stays on the row with its Retry, and nothing is sent on (Open question 2).
  - Capability: the heartbeat gets `capabilities.press_ids: "on"` (`wire.HeartbeatCapabilities.PressIDs`). A hub sets it when its tower honours `press_id`. An absent key means an older hub. The Kit decodes it in `HeartbeatPayload`.

## 3. Dedup on the hosts

### 3.1 The record

New AOH migration **v10**, `internal/db/aoh_migrations/00010_aoh_owner_presses.sql`. It is in the AOH's own goose run, so main's numbers are never taken. It is CREATE only, so the drift repair can replay it. Mirror it in `internal/db/schema.sql`:

```sql
CREATE TABLE IF NOT EXISTS owner_presses (
    host        TEXT NOT NULL DEFAULT '',   -- '' = this host's row; a peer's row carries its host id
    press_id    TEXT NOT NULL,              -- the phone's press id
    command     TEXT NOT NULL,              -- tower command (inbox.act)
    params_hash TEXT NOT NULL,              -- sha256 of the params without request_id and press_id
    state       TEXT NOT NULL CHECK (state IN ('begun','done','void')),
    result_json TEXT NOT NULL DEFAULT '',   -- the stored answer once done
    request_id  TEXT NOT NULL,              -- the delivery that wrote it (diagnostics)
    at          TEXT NOT NULL,              -- last write, UTC
    PRIMARY KEY (host, press_id)
);
CREATE INDEX IF NOT EXISTS idx_owner_presses_at ON owner_presses(at);
```

- **Journal class:** `HostScoped`, with natural key `(host, press_id)`. The receiver writes the sender's host id into `host`, as it does for the other host-scoped ledgers. Each host writes only its own rows. A host-scoped row ships with or without the lease and is never voided (AOH-04), so a record written under the lease still reaches the peer after the lease is gone. All columns ship; none is private.
- The name avoids `handback_` (AOH-03), and the table is not `tower_requests`, which stays HostLocal.

### 3.2 The check (tower ledger, `internal/tower/ledger.go` `callWrite`)

The new steps apply only to a call with a `press_id` that is `Replicated` and comes from the hub. A call that `LocalFor` marks local (a kept-local approval, ask #2728) writes no record. Its rows never ship, and approvals are never sent on.

1. `tower_requests` by `request_id`, as today.
2. **Press lookup, before the lease check.** Read every `owner_presses` row with this `press_id`, from both hosts:
   - a row with another `command` or `params_hash`: refuse `unsupported` ("the press id belongs to another action");
   - any `done` row: answer its `result_json` and apply nothing. A non-holder answers it too, since this is a read;
   - else any `begun` row: answer `unknown` and apply nothing (the same as a begun `tower_requests` row);
   - else (no row, or only `void` rows): go on.
3. `LocalFor`, then the lease check, as today.
4. **Guarded verb:** `Ctx.Write` upserts this host's row as `done` with the result, in the handler's own transaction. That transaction already holds the lease re-check and writes the `tower_requests` done row. A conflict with a non-`void` own row means another delivery of this press committed first. The transaction rolls back, and the call answers that row, as `errAlreadyDone` does today. A guarded handler that never calls `Write` wrote nothing and records nothing.
5. **Non-idempotent verb (approve, retry, approve_all, run_now, press):** `runOnce` upserts the own row as `begun` in the same short transaction as the begun `tower_requests` row. That transaction now also asks the lease fence (`holderCheck` inside it), so a lease lost before the begin writes nothing and answers `not_holder`. A conflict with a non-`void` row answers `unknown`. Then:
   - the act succeeds: the row becomes `done` with the result, in the transaction that finishes `tower_requests`;
   - a refusal, or `not_holder` with nothing written: the row becomes `void`, in the transaction that refuses or drops `tower_requests`. A later Retry of the same press id then runs afresh;
   - a fault after the begin: the row stays `begun`, and both hosts answer `unknown` from then on.

   A record does not ask the lease to end its own row: the row is this host's alone, and its effect is already written or never will be.

**Invariant.** A host that holds a `done` row of a press also holds the press's effect, or gets it in the next batch. Within a host, the guarded record commits with the effect, and the non-idempotent `done` commits after it. Across hosts, the record and the effect go out in the same or adjacent batches (pack splits by size), and Apply applies them in seq order.

### 3.3 Why the new holder cannot apply a press twice

The tower's lease probe is `Daemon.LeaseHolder` → `writerAllowed` → `host.Host.HeldNow`. `HeldNow` is false until the **takeover gate** opens (`gateEpoch`). After a take, the runner first applies up to max(the old writer's `final_seq`, the newest complete seq seen right after the take). It is also false while a hand-back is under way (`handingBack`).

- **Lease moved by hand-back** (A → B). A stops writing once the hand-back starts (`HeldNow` false), ships its tail and releases with `final_seq`. B refuses every press `not_holder` until it has applied up to `final_seq`. So B has every record A wrote before B accepts a write. A press A applied (record `done`) or began (`begun`) is answered from that record on B, and nothing is applied twice.
- **Lease moved by expiry** (A cut off from the relay past the lease TTL). B opens its gate at the newest complete seq it saw. A's records written but not yet shipped are missing. If a second delivery of the same press reaches B, B applies it again. This is the same residual window `owner_actions` documents ("a holder that applies and then is gone"). It needs three things together: the press applied on A, A cut off before its next ship, and a second copy of the press heading for B. A and B never apply at the same time: the lease deadline is the bound (`ReadHeld`), and both writes re-check the lease under the write lock. See Open question 3.

### 3.4 Prune

The tower's prune (`internal/tower/prune.go`) deletes `owner_presses` rows older than the hub ledger window (8 days, as for `tower_requests`), both hosts' rows. It runs under the journal's no-echo marker (`handback_applying`), so a prune logs nothing and ships nothing. Each host prunes by the same age.

### 3.5 Writers and races

| Writer | Rows | Writes |
|---|---|---|
| Tower ledger (`callWrite` / `Ctx.Write` / `runOnce`) | own (`host = ''`) | insert or upsert from `void`; `begun→done`, `begun→void` |
| Journal Apply | peer's (`host = <peer>`) | upsert of the peer's row |
| Tower prune | both | delete by age, no echo |

- Two deliveries of one press on one host: the SQLite write lock serialises them, and the `(host, press_id)` key decides. The first commit wins. The second answers the stored result (guarded) or `unknown` (non-idempotent begun).
- Apply never writes an own row, and the tower never writes a peer row, so those two writers never race on a row.
- Prune against a live press older than 8 days: the phone's outbox and reroute end well inside the window (overlay expiry, outbox retries), as for `tower_requests`.
- Two hosts each with their own row for one press can happen only in the expiry window above. Both rows are kept. The lookup reads both (`done` wins over `begun`).

## 4. Phone

### 4.1 What the phone does

- **Mint.** `InboxCenter.press` gives a new tap a `press_id`. `InboxPress` keeps it on the row while the row is busy, refused or rerouting. The value is in `inflight`, `answered`, the `rerouting` entry and the outbox row's params, so a relaunch reads it back from the outbox row. A Retry of the row reuses it: the outbox Retry resends the stored request unchanged, and a live refusal's Retry builds the request with the refused press's `press_id`. Once the row's press is applied, the row drops it, and the next tap is a new press.
- **Resend.** `InboxPress.resent` copies `press_id` unchanged and keeps the `:resend` request id. A press with no `press_id` gets its own request id as the press id. Main's `AOHResendPolicy`, `carries`, the queued-press `reroute` (codex #8) and `resentOn` stay. The resend is sent only when both hubs announce `press_ids` (§2).
- **Holder row busy.** The holder's row may be busy when the resend arrives. If it is busy with the **same** `press_id`, the press is already on its way there, so the reroute counts as sent: the refusing hub's row is dismissed. If it is busy with another press id, the resend is not sent and the refusal stays (main's rule).
- **UI.** The row reads busy while a send or a reroute wait is open. The busy-while-rerouting state is kept from round 1 (`rerouting` → `.busy`) for the display only. Correctness no longer depends on it. When the wait ends unsent, the refusal comes back with its Retry. An `ok` from either hub, including a stored answer, settles the row as applied. `unknown` shows as unknown, as today.

### 4.2 What is not ported from the fix branch

- `rerouteTakers`
- `withdrawnReroutes` and `withdrawReroute`
- `rerouteEnded`
- `rerouteSending`
- `rerouteHold` and `RerouteHold`
- `settleTakers`
- `enqueued(…, queued:)`
- `replaced(_:_:)`
- `stateForResend` and its holder-side cases (main's `rowState` stays)
- `forgetHandedAnswers`, the `handed` flag on answers, `InboxCenter.pressQueued` and `AppEnvironment.pressQueued`
- `HubTransport.isQueued`, `onQueued` and `queuedHook`

They all tried to keep two deliveries of one press from both running. The host now makes that harmless.

## 5. Failure modes

- **Host closed or hub off.** The press waits in that hub's outbox, as today. When it is delivered, the press lookup answers any record the peer shipped meanwhile.
- **Applied, answer lost.** The same `request_id` is redelivered, and `tower_requests` answers. Another delivery of the press (a Retry, a resend) is answered by the press record.
- **Crash between begin and act** (non-idempotent). The row stays `begun`, and every later delivery on either host answers `unknown`. This matches the begun `tower_requests` row and AGENT-05.
- **Crash after the act, before `done`.** The row stays `begun` and answers `unknown`, never a second act.
- **Crash after commit, before ship.** The record and the effect are in `handback_log` and ship on the next run (`TestAOHKillBetweenWriteAndShipEqualsUninterrupted` covers the mechanism).
- **Ship half done** (record and effect in adjacent batches). If the record lands first, the non-holder answers `ok` while its feed lacks the card for one batch. If the effect lands first, the non-holder has no record and refuses `not_holder`, and the phone reroutes to the holder, which answers from its record. Either way the press is applied once.
- **Lease flips mid-press.** Before the begin: `not_holder`, nothing written, no record. Between the begin and the write: the handler's fenced write refuses, the row goes `void`, and the reroute runs it on the new holder. After the write: the record is `done` or `begun`, and the new holder (hand-back) has it before its gate opens (§3.3).
- **Phone timeout while the resend enqueues** (codex P2, round 4). Both deliveries carry one `press_id`. Whichever host applies first records it, and the other delivery is answered from the record (same host), or from the shipped record after a hand-back.
- **App killed, relaunch** (codex P2, round 4). The old row's reroute and the newer row's outbox Retry carry the same `press_id` (the Retry reuses it). One applies and the other answers the stored result.
- **Row dismissed by another action's echo** (Claude minor, round 4). The taker and dismissal guards are gone. A refusal still waiting on a reroute stays on its row until the reroute ends.
- **Phone restart mid-wait.** The live wait is lost. The queued row's `not_holder` settlement reroutes it with the same `press_id` (main's `reroute`).
- **Host restart.** Records are in the database, so a restart changes nothing.
- **Gap-voided effect.** A write in a lease-loss gap whose effect is a `Journal`-class row is voided by the void pass, while its host-scoped record still ships. Today that is Run Now's `automation_runs` row. The peer would then answer `done` for a run that was dropped. This needs the lease to lapse between the write's lease check and its COMMIT, which is the limit `docs/features/always-on-hub.md` already names for a run's finish. See Open question 4.

## 6. Guard tests and existing tests

Grepped in `docs/inventory/` and in the tests of the touched code (`internal/tower`, `internal/inboxfeed`, `internal/aoh/journal`, `internal/hub`, `WatchtowerMobile/Tests`). There is no inventory file for the iPhone app.

| Test | Effect | Change |
|---|---|---|
| `TestAOH03_NothingPrivateOrWorkbenchJournalled` (AOH-03) | passes: `owner_presses` matches neither the prefix list nor the named list; `tower_requests` stays HostLocal | none. **The AOH-03 Observable** ("never carries … the tower's request ledger") gets one clarifying sentence: `tower_requests` stays local and the press ledger `owner_presses` ships. This edits an enforced entry, so it needs **owner approval** (Open question 1). Nothing is weakened. |
| `TestAOHClassTableMatchesPlan` (AOH-03, golden `classes.golden`) | fails until the line is added | add `owner_presses	HostScoped` (a new table, not a relaxed one) |
| `TestAOHColumnAllowListCoversSchema` (AOH-03) | fails until classified | classify the table and list its columns |
| `TestAOHApplyRepeatIsNoop`, `TestAOH02_ApplyMarksKbDirty` (AOH-02) | unchanged | none |
| AOH-01 and AOH-04 guards (`TestAOH01_NoLeaseNoPhaseWrites`, `TestAOHFencedAfterReleaseStopsWrites`, …) | unchanged | none |
| `TestAgent05_*` (AGENT-05) | unchanged: approvals are never sent on, and the claim stays | none |
| `TestStrip02_*`, `TestStrip03_*` (inbox act through the Mac) | unchanged: socket calls send no `press_id` | none |
| `TestAOHTowerRefusesActAfterLeaseExpiry`, `TestAOHTowerLocalCallSkipsTheLease` | unchanged | add press-id cases beside them (T4) |
| `TestLedger_KillBetween*` | unchanged | add press-id variants (T4) |
| `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema` | fail until updated | add the table and regenerate (`-update`) |
| `GoldenRoundTripTests` (WatchtowerInterface), `make gen-interface-check` | fail until regenerated | regenerate; the `ActRequest.json` golden gets `press_id` |
| `AOHNotHolderResendGlueTests` (main's cases) | `testTheResendKeepsTheRefusedPressRequestID` and `testALiveResendDismissesTheRefusedRowSoARelaunchSendsNothing` still hold | fixtures announce `press_ids` on both hubs |
| `AOHWorkspaceKeysTests.testARelaunchRerouteResendsUnderTheSameRequestID`, `testAQueuedPress…` | still hold | the same fixture capability |

No guard is weakened.

## 7. Tasks

**T1 — `press_id` on the wire.** Weight: mechanical. Depends on: none.
Add `WriteParams.PressID`, run `make gen-interface`, and update the `ActRequest.json` golden.
Tests: `GoldenRoundTripTests` (interface), `TestActRequestCarriesPressID` (`internal/tower/api`).

**T2 — Table and classification.** Weight: mechanical. Depends on: none.
- AOH migration v10 and the `schema.sql` mirror.
- `TestAllTablesExist`; regenerate the schema golden and the Desktop test schema.
- Journal `TableSpec`: HostScoped, natural key `(host, press_id)`, every column listed.
Tests: `TestAOHClassTableMatchesPlan`, `TestAOHColumnAllowListCoversSchema`, `TestAOHJournalTablesRepairable` (extended to v10), `TestAOHOwnerPressesShipWithoutLease` (new: a row written then the lease lost still ships, never voided).

**T3 — db access.** Weight: hard. Depends on: T2.
Add `db.PressRecords(ctx, pressID)`, `BeginPressTx`, `DonePressTx`, `VoidPressTx` and `PrunePressRecords` (under the no-echo marker).
Tests: `TestPressRecords_UpsertOnlyOverVoid`, `TestPressRecords_ReadsBothHosts`, `TestPrunePressRecordsLogsNothing`.

**T4 — Tower ledger.** Weight: hard. Depends on: T1, T3.
Implement §3.2 in `callWrite`, `Ctx.Write` and `runOnce`. This includes the lease fence inside the begun transaction and the prune in `prune.go`.
Tests (`internal/tower`):
- `TestPressID_SecondDeliveryAnswersStored` (guarded)
- `TestPressID_BegunAnswersUnknown` (non-idempotent)
- `TestPressID_ConcurrentDeliveriesApplyOnce` (two goroutines, one blocking handler)
- `TestPressID_RefusalVoidsAndRetryRuns`
- `TestPressID_NotHolderBeforeBeginWritesNoRecord`
- `TestPressID_LeaseLostAtBeginWritesNothing`
- `TestPressID_LeaseLostBeforeWriteVoids`
- `TestPressID_PeerDoneRowAnswersOnNonHolder`
- `TestPressID_PeerBegunRowAnswersUnknown`
- `TestPressID_ParamsMismatchRefused`
- `TestPressID_LocalCallWritesNoRecord`
- `TestPressID_SocketOriginIgnored`
- `TestPressID_AbsentKeyUnchanged`
- `TestLedger_KillBetweenBegunAndWrite_PressID`
- `TestPrunePressRecordsByAge`

**T5 — Hub capability.** Weight: mechanical. Depends on: T4.
Add `HeartbeatCapabilities.PressIDs` and set it on a hub with a tower. In the Kit, decode it in `HeartbeatPayload` and update the contract fixture.
Tests: `TestHeartbeatCapabilitiesPressIDs` (`internal/hub`), Kit `HeartbeatPayloadTests.testPressIDsCapability`, `HubContractFixtureTests`.

**T6 — Two-host end to end.** Weight: hard. Depends on: T4.
`simtest`-based, in `internal/aoh/host` or `cmd`.
Tests:
- `TestAOHPressAppliedThenHandbackAnswersStored` (press on A, hand-back, the same press id under another request id on B: stored answer, one effect)
- `TestAOHPressBegunOnOldHolderAnswersUnknownOnNew`
- `TestAOHPressRecordAndEffectInAdjacentBatches`
- `TestAOHPressRefusedNotHolderThenAppliedOnHolderOnce`

**T7 — Phone.** Weight: hard. Depends on: T1, T5.
Implement §4.1 on a branch off main. Port only round 1's busy-while-rerouting from the fix branch.
Tests (`WatchtowerMobile`):
- `AOHNotHolderResendGlueTests.testTheResendCarriesTheOriginalPressID`
- `testARetryOfARefusedRowReusesItsPressID`
- `testAnOutboxRetryKeepsThePressID`
- `testAQueuedRerouteReadsThePressIDFromTheOutboxRow`
- `testARowWithoutPressIDUsesItsRequestID`
- `testNoResendWhenAHubLacksPressIDs`
- `testTheRowIsBusyWhileTheRerouteWaits`
- `testAHolderRowBusyWithTheSamePressCountsAsSent`
- `testATimeoutWhileTheResendEnqueuesAppliesOnce` (codex P2 #1, two fake hubs sharing a press store)
- `testARelaunchRerouteAndAnOutboxRetryApplyOnce` (codex P2 #2)
- `testAReroutedRefusalIsNotDismissedByAnotherEcho` (Claude minor)

**T8 — Docs.** Weight: mechanical. Depends on: T4, T7.
- `docs/features/always-on-hub.md`: rewrite the `not_holder` paragraph and add an "Owner presses" entry with writers and tests.
- `docs/features/tower-interface.md`: `press_id`.
- `docs/features/README.md` summary.
- AOH-03 wording, only after Open question 1 is answered.
- Close or supersede `fix/3277-retry-double-send`.
Tests: none (doc).

| Promise | Task | Test |
|---|---|---|
| Press id minted once, carried by every send | T1, T7 | `testTheResendCarriesTheOriginalPressID`, `testARetryOfARefusedRowReusesItsPressID`, `testAnOutboxRetryKeepsThePressID` |
| Holder answers an applied press, applies nothing | T4 | `TestPressID_SecondDeliveryAnswersStored`, `TestPressID_ConcurrentDeliveriesApplyOnce` |
| Begun answers unknown on both hosts | T4, T6 | `TestPressID_BegunAnswersUnknown`, `TestAOHPressBegunOnOldHolderAnswersUnknownOnNew` |
| A refusal leaves the press runnable | T4 | `TestPressID_RefusalVoidsAndRetryRuns` |
| Record survives the lease moving | T2, T6 | `TestAOHOwnerPressesShipWithoutLease`, `TestAOHPressAppliedThenHandbackAnswersStored` |
| New holder has the record before it writes | T6 | `TestAOHPressAppliedThenHandbackAnswersStored` |
| Old hubs: no resend | T5, T7 | `testNoResendWhenAHubLacksPressIDs` |
| Old phones unchanged | T4 | `TestPressID_AbsentKeyUnchanged` |
| Prune ships nothing | T3, T4 | `TestPrunePressRecordsLogsNothing`, `TestPrunePressRecordsByAge` |
| The three open findings closed | T7 | `testATimeoutWhileTheResendEnqueuesAppliesOnce`, `testARelaunchRerouteAndAnOutboxRetryApplyOnce`, `testAReroutedRefusalIsNotDismissedByAnotherEcho` |

## Decisions

- ask #2914: a shared press key. A resend carries the original press's id, the hosts dedupe by it (Go and phone), and the phone's state machine is simplified.
- AOH spec P1: only the writer-lease holder applies a replicated write. The non-holder refuses `not_holder` with nothing written.
- ask #2728: a kept-local approval runs on the Mac whatever the lease. It writes no press record and is never sent on.
- ask #2739: a kept-local approve or retry that inserts a bare-id row is refused `not_holder`, "press it again later". This is unchanged, and its later press is a new tap.
- codex #8 (always-on-hub.md, accepted): a queued press refused `not_holder` is rerouted once from its settlement. This is kept, and it now carries the press id.

## Open questions

1. **AOH-03 wording.** May the AOH-03 Observable get the sentence "`tower_requests` stays local; the press ledger `owner_presses` ships (host-scoped)"? The guard test is unchanged and nothing is weakened, but the entry is enforced.
2. **Version skew.** While either hub of the pair lacks `press_ids`, should the phone send nothing on (proposed: the refusal stays with Retry), or keep main's reroute, which can still double-apply?
3. **Expiry window.** A press applied on a host that then loses the relay past the lease TTL, with a second copy reaching the other host, applies twice (as with `owner_actions`). Accept it (proposed), or make the holder ship the record before answering the phone (`ShipThrough`)? The second costs a relay round trip on every phone press in a linked workspace and still does not cover the case where the answer is lost.
4. **Gap-voided Run Now.** Accept that the peer may answer `done` for a Run Now whose run row a void pass dropped (proposed, the same limit as a run's finish), or record Run Now presses in a `Journal`-class table so that they are voided together?
