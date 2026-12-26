# Shared press key — the hosts dedupe a rerouted Inbox press

**Status:** approved (ask #2939; open questions answered in ask #2941)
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
  - New phone → old hub: Go's decoder drops the unknown field, so the old hub does no dedup. The phone resends a `not_holder` press only when **both** hubs of the pair announce `press_ids` (next item). Otherwise the refusal stays on the row with its Retry. This suspends main's reroute (#3275, codex #8) for a mixed-version pair only (ask #2941).
  - Capability: the heartbeat gets `capabilities.press_ids: "on"` (`wire.HeartbeatCapabilities.PressIDs`). A hub sets it when its tower honours `press_id`, in the heartbeat's Inbox-on branch beside `builtin_always`. A hub whose Inbox is off (policy or no tower) does not announce it; that is harmless: such a hub answers no phone Inbox press with `not_holder` (it refuses or shows no Inbox first), and a resend to it could not apply either (`carries` needs its feed, and its tower refuses the act). An absent key in a heartbeat means an older hub. The Kit decodes it in `HeartbeatPayload`.
  - **The gate reads three states** for the pair at each resend decision: *on* (both hubs' heartbeats carry `press_ids`), *skew* (a heartbeat is there and lacks it), *not known yet* (a hub's heartbeat is not in its snapshot yet: launch, reconnect). *On* resends; *skew* leaves the refusal with its Retry; *not known yet* waits in the reroute's existing lease re-read loop (re-read, `refreshWorkspace`) and decides when the heartbeat lands. The wait is bounded by the overlay's expiry after the tap (`AOHResendPolicy` settles then), so a heartbeat that never arrives leaves the refusal on its row with Retry. A pair of new hubs therefore keeps #3275's reroute after a launch.

## 3. Dedup on the hosts

### 3.1 The record

New AOH migration **v10**, `internal/db/aoh_migrations/00010_aoh_owner_presses.sql`. It is in the AOH's own goose run, so main's numbers are never taken. It is CREATE only, so the drift repair can replay it. Mirror it in `internal/db/schema.sql`:

```sql
CREATE TABLE IF NOT EXISTS owner_presses (
    id          INTEGER PRIMARY KEY AUTOINCREMENT, -- host-local
    host        TEXT NOT NULL DEFAULT '',   -- '' = this host's row; a peer's row carries its host id
    origin_id   INTEGER,                    -- the row's id on its writer host (NULL = this host's row)
    press_id    TEXT NOT NULL,              -- the phone's press id
    command     TEXT NOT NULL,              -- tower command (inbox.act)
    target      TEXT NOT NULL,              -- the request's target (card id) as sent
    verb        TEXT NOT NULL,              -- the request's verb as sent
    state       TEXT NOT NULL CHECK (state IN ('begun','done','void')),
    result_json TEXT NOT NULL DEFAULT '',   -- the stored answer once done
    request_id  TEXT NOT NULL,              -- the delivery that wrote it (diagnostics)
    at          TEXT NOT NULL               -- last write, UTC
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_owner_presses_press ON owner_presses(host, press_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_owner_presses_origin ON owner_presses(host, origin_id);
CREATE INDEX IF NOT EXISTS idx_owner_presses_at ON owner_presses(at);
```

- **Journal class:** `HostScoped`, with natural key `(host, origin_id)`, the shape of `pipeline_runs` and `agent_actions`, and listed in the journal's `hostColumnTables`. The receiver writes the sender's host id into `host` and the sender's id into `origin_id`, as it does for the other host-scoped ledgers. (A plain key `(host, press_id)` does not work: Apply takes a key column's value from the logged key, which names the writer's own `host = ''`, so a peer row would land as an own row.) `UNIQUE (host, press_id)` keeps one row per press per host. Each host writes only its own rows. A host-scoped row ships with or without the lease and is never voided (AOH-04), so a record written under the lease still reaches the peer after the lease is gone. All columns ship; none is private.
- The name avoids `handback_` (AOH-03), and the table is not `tower_requests`, which stays HostLocal.

### 3.2 The check (tower ledger, `internal/tower/ledger.go` `callWrite`)

The new steps apply only to a call with a `press_id` that is `Replicated` and comes from the hub, for a command whose `Spec` names how to read its target and verb (`Spec.PressKeyFor`; `inbox.act` sets `inboxfeed.ActPressKey`, which gives an approval's verb as `approval:<approval_verb>`). The generic tower sees only raw params, so it cannot read them itself. A call that `LocalFor` marks local (a kept-local approval, ask #2728) writes no record. Its rows never ship, and approvals are never sent on.

1. `tower_requests` by `request_id`, as today.
2. **Press lookup, before the lease check.** Read every `owner_presses` row with this `press_id`, from both hosts:
   - a row with another `command`, `target` or `verb`: refuse `unsupported` ("the press id belongs to another action"). Only these three plain strings are compared. There is no hash over the params, because two hub versions can encode them differently. This check only catches a phone bug. The phone never reuses a press id for another `InboxPress.key` (§4.1), and the refusal drops the row's press id, so its Retry is a new press;
   - any `done` row: answer its `result_json` and apply nothing. A non-holder answers it too, since this is a read;
   - else any `begun` row: answer `unknown` and apply nothing (the same as a begun `tower_requests` row);
   - else (no row, or only `void` rows): go on.
3. `LocalFor`, then the lease check, as today.
4. **Guarded verb:** `Ctx.Write` upserts this host's row as `done` with the result, in the handler's own transaction. That transaction already holds the lease re-check and writes the `tower_requests` done row. A conflict with a non-`void` own row means another delivery of this press committed first. The transaction rolls back, and the call answers that row, as `errAlreadyDone` does today. A guarded handler that never calls `Write` (it writes on its own handle, as reminder Done or Snooze and a reply proposal do) records the press `done` with its result after it returns, in the transaction that writes the `tower_requests` done row, and holds the hand-back's call window until then; guarded deliveries of one press on a host run one at a time (a per-press lock in memory, its wait bounded by the call's context), so a second delivery looks up after the first one's record.
5. **Non-idempotent verb (approve, retry, approve_all, run_now, press):** `runOnce` upserts the own row as `begun` in the same short transaction as the begun `tower_requests` row. That transaction now also asks the lease fence (`holderCheck` inside it), so a lease lost before the begin writes nothing and answers `not_holder`. This fence applies to every replicated call from the hub, keyed or not, a deliberate change for unkeyed calls (old phones): today a lease lost between the pre-check and the begin writes a begun `tower_requests` row, the handler's fenced write refuses, and the row is dropped; now the begin itself refuses. The outcome is the same (`not_holder`, nothing written, the same request id runs afresh later), with one transaction less. Failure modes: the lease lost before the begin → `not_holder`, no row; lost after the begin → as today (fenced write, drop). A conflict with a non-`void` row answers `unknown`. Then:
   - the act succeeds: the row becomes `done` with the result, in the transaction that finishes `tower_requests`;
   - a refusal, or `not_holder` with nothing written: the row becomes `void`, in the transaction that refuses or drops `tower_requests`. A later Retry of the same press id then runs afresh;
   - a fault after the begin: the row stays `begun`, and both hosts answer `unknown` from then on.

   A record does not ask the lease to end its own row: the row is this host's alone, and its effect is already written or never will be.

**Invariant.** A host that holds a `done` row of a press also holds the press's effect, or gets it in the next batch. Within a host, a guarded record commits with the effect when the handler writes through `Write`; a guarded verb that writes on its own handle commits its record right after the effect, inside the hand-back's call window; the non-idempotent `done` commits after the effect. Across hosts, the record and the effect go out in the same or adjacent batches (pack splits by size), and Apply applies them in seq order.

### 3.3 Why the new holder cannot apply a press twice

The tower's lease probe is `Daemon.LeaseHolder` → `writerAllowed` → `host.Host.HeldNow`. `HeldNow` is false until the **takeover gate** opens (`gateEpoch`). After a take, the runner first applies up to max(the old writer's `final_seq`, the newest complete seq seen right after the take). It is also false while a hand-back is under way (`handingBack`).

- **Lease moved by hand-back** (A → B). A stops writing once the hand-back starts (`HeldNow` false), ships its tail and releases with `final_seq`. B refuses every press `not_holder` until it has applied up to `final_seq`. So B has every record A wrote before B accepts a write. A press A applied (record `done`) or began (`begun`) is answered from that record on B, and nothing is applied twice.
- **Lease moved by expiry** (A cut off from the relay past the lease TTL). B opens its gate at the newest complete seq it saw, so A's records written but not yet shipped are missing. If a second delivery of the same press reaches B, B applies it again. It needs three things together: the press applied on A, A cut off before its next ship, and a second copy of the press heading for B. A and B never apply at the same time: the lease deadline is the bound (`ReadHeld`), and both writes re-check the lease under the write lock. This window is accepted, as `owner_actions` accepts "a holder that applies and then is gone" (ask #2941). The holder does not ship the record before answering.

### 3.4 Prune

The tower's prune (`internal/tower/prune.go`) deletes `owner_presses` rows older than the hub ledger window (8 days, as for `tower_requests`), both hosts' rows. It runs under the journal's no-echo marker (`handback_applying`): one transaction inserts the marker, deletes the rows and deletes the marker (the `watermark.go` precedent), so a prune logs nothing and ships nothing. This makes the prune the marker's third writer beside Apply and the watermark code; the comment in `internal/aoh/journal/markers.go` that names its writers is updated. Each host prunes by the same age.

### 3.5 Writers and races

| Writer | Rows | Writes |
|---|---|---|
| Tower ledger (`callWrite` / `Ctx.Write` / `runOnce`) | own (`host = ''`) | insert or upsert from `void`; `begun→done`, `begun→void` |
| Journal Apply | peer's (`host = <peer>`) | upsert of the peer's row |
| Tower prune | both | delete by age, no echo |

- Two deliveries of one press on one host: the SQLite write lock serialises them, and the `UNIQUE (host, press_id)` index decides. The first commit wins. The second answers the stored result (guarded) or `unknown` (non-idempotent begun). Guarded deliveries of one press also take turns on a per-press lock in memory (`tower.pressLocks`), so one whose handler writes on its own handle records before the next one looks up; a crash or restart drops the lock with the process.
- Apply never writes an own row, and the tower never writes a peer row, so those two writers never race on a row.
- Prune against a live press older than 8 days: the phone's outbox and reroute end well inside the window (overlay expiry, outbox retries), as for `tower_requests`.
- Two hosts each with their own row for one press can happen only in the expiry window above. Both rows are kept. The lookup reads both (`done` wins over `begun`).

### 3.6 A pair on two versions

An older host's Apply drops rows of a table it does not know: `applier.row` logs "a table that never ships; dropped" and returns `rowSkipped`. So `owner_presses` rows shipped by an updated host are lost on an older peer. Nothing reships them after that peer updates, and no backfill is planned. This is safe because of §2's rule. While either hub lacks `press_ids`, the phone sends no press on, so every press id goes to one host only. Its record matters only on the host that wrote it, and that host still has it. After both hubs announce `press_ids`, a press id can reach both hosts, and every record from then on ships to a peer that keeps it. A record dropped during the skew belongs to a press that never went to the other host. The gate is read at each resend decision, not once, so a hub updated mid-wait counts as soon as its heartbeat says so. `journal.Format` is not bumped, because a bump would stall every hand-back between mismatched versions to protect a table that the rule makes unnecessary.

## 4. Phone

### 4.1 What the phone does

- **Mint.** `InboxPress.key` names a row and its params. `InboxCenter.press` gives a new tap a `press_id` and keeps it per `InboxPress.key`. The value lives in `inflight`, `answered`, the `rerouting` entry and the outbox row's params, so after a relaunch it is read back from the outbox row.
- **Lifetime: the id is kept while the press may still apply somewhere.** That is while the row is busy, rerouting, refused `not_holder`, or "Not delivered" in an outbox. A Retry in these states reuses the id: the outbox Retry resends the stored request unchanged, and a live `not_holder` refusal's Retry builds the request with the refused press's `press_id`. The id is **dropped**, so the next tap or Retry mints a new one, after:
  - an `ok`, including a stored answer;
  - any refusal other than `not_holder`, including `unsupported`. Nothing was recorded or it is `void`, so a new id loses nothing;
  - `unknown`. Then the row shows the unknown state as today ("check on the Mac"). Once the row offers a press again, that press is the owner's new gesture under a new id. A press left `begun` on a host therefore answers `unknown` only to deliveries of that same id (outbox redeliveries, a reroute), never to the owner's next tap. Nothing waits out the 8-day prune. The cost, accepted (ask #2941): if the host crashed after the act but before writing `done`, the owner's next tap (a new id) is not matched to the old press and can apply it a second time (for example a second Run Now) — the same as today, where an `unknown` request id is never joined to the next press. This matches `tower_requests`, where an unknown request id also stays unknown and the owner's next press gets a fresh request id.

  Edited params (a changed Reply draft, other Run Now input) make another `InboxPress.key`, so they always get a new id and never reach the host's target/verb check under the old one.
- **Resend.** `InboxPress.resent` copies `press_id` unchanged and keeps the `:resend` request id. A press with no `press_id` gets its own request id as the press id. Main's `AOHResendPolicy`, `carries`, the queued-press `reroute` (codex #8) and `resentOn` stay. For a mixed-version pair the press is sent on only when both hubs announce `press_ids` (§2).
- **An applied press clears the other hub's refusal** (the target's second case). Both hubs refused press P `not_holder`. The second hub's refusal stays in its `answered` and on its row, because while the phone shows that hub it is the only visible refusal. When the owner's Retry of P then succeeds on the first hub, the session that got the `ok` calls `AppEnvironment.pressApplied(P)`. That calls `InboxCenter.forgetPress(P)` on the pair's other session, which drops its `answered` entries and its `rerouting` entry carrying `press_id` P. If the lease comes back to the second hub in the same process, no refusal or Retry is shown for P. If the drop is missed (a stored answer that reached neither session, for example), the stale Retry still sends P, and the host answers P's stored result, so the row settles as applied and nothing runs twice. This replaces the branch's row-keyed `forgetHandedAnswers`/`pressQueued`, which dropped refusals when a press was queued, not applied. Keying by press id drops only the refusals of the press that ran.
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
- **Crash between begin and act** (non-idempotent). The row stays `begun`. Every later delivery **of that press id** on either host answers `unknown`. This matches the begun `tower_requests` row and AGENT-05. The phone drops the id on `unknown` (§4.1), so the owner's next press is a new id. A stuck `begun` row blocks only redeliveries, never the owner, and it goes with the 8-day prune. There is no timed "begun → void" step: a host cannot tell "crashed before the act" from "crashed after it", and voiding would let a redelivery run the act twice.
- **Crash after the act, before `done`.** The row stays `begun` and answers `unknown`, never a second act. The exit is the same as above.
- **Refused `unsupported`** (a press id paired with another card or verb, which only a phone bug produces). Nothing is recorded. The phone drops the id, so the row's Retry is a new press and runs.
- **Crash after commit, before ship.** The record and the effect are in `handback_log` and ship on the next run (`TestAOHKillBetweenWriteAndShipEqualsUninterrupted` covers the mechanism).
- **Ship half done** (record and effect in adjacent batches). If the record lands first, the non-holder answers `ok` while its feed lacks the card for one batch. If the effect lands first, the non-holder has no record and refuses `not_holder`, and the phone reroutes to the holder, which answers from its record. Either way the press is applied once.
- **Lease flips mid-press.** Before the begin: `not_holder`, nothing written, no record. Between the begin and the write: the handler's fenced write refuses, the row goes `void`, and the reroute runs it on the new holder. After the write: the record is `done` or `begun`, and the new holder (hand-back) has it before its gate opens (§3.3).
- **Phone timeout while the resend enqueues** (codex P2, round 4). Both deliveries carry one `press_id`. Whichever host applies first records it, and the other delivery is answered from the record (same host), or from the shipped record after a hand-back.
- **App killed, relaunch** (codex P2, round 4). The old row's reroute and the newer row's outbox Retry carry the same `press_id` (the Retry reuses it). One applies and the other answers the stored result.
- **Row dismissed by another action's echo** (Claude minor, round 4). The taker and dismissal guards are gone. A refusal still waiting on a reroute stays on its row until the reroute ends.
- **Phone restart mid-wait.** The live wait is lost. The queued row's `not_holder` settlement reroutes it with the same `press_id` (main's `reroute`).
- **Host restart.** Records are in the database, so a restart changes nothing.
- **Both hubs refused, then the Retry applied on one** (the target's second case). The other hub's session drops its refusal of that press id (`forgetPress`, §4.1). When the lease comes back to it in the same process, nothing is shown for that press. If the drop was missed, its Retry sends the same press id and gets the stored `ok`, so nothing runs twice.
- **Heartbeat not in the snapshot yet** (launch, reconnect). The resend waits in the lease re-read loop; it goes once the heartbeat shows `press_ids` on both hubs, and settles as a refusal with Retry at the overlay's expiry if it never does.
- **Pair on two versions.** The older hub drops shipped `owner_presses` rows, and nothing reships them (§3.6). Nothing is sent on during the skew, so no press id is on both hosts, and the dropped records are never needed.
- **Gap-voided effect.** A write in a lease-loss gap whose effect is a `Journal`-class row is voided by the void pass, while its host-scoped record still ships. Today that is Run Now's `automation_runs` row. The peer would then answer `done` for a run that was dropped. This needs the lease to lapse between the write's lease check and its COMMIT, which is the limit `docs/features/always-on-hub.md` already names for a run's finish. Accepted (ask #2941).

## 6. Guard tests and existing tests

Grepped in `docs/inventory/` and in the tests of the touched code (`internal/tower`, `internal/inboxfeed`, `internal/aoh/journal`, `internal/hub`, `WatchtowerMobile/Tests`). There is no inventory file for the iPhone app.

| Test | Effect | Change |
|---|---|---|
| `TestAOH03_NothingPrivateOrWorkbenchJournalled` (AOH-03) | passes: `owner_presses` matches neither the prefix list nor the named list; `tower_requests` stays HostLocal | none. **The AOH-03 Observable** ("never carries … the tower's request ledger") gets one clarifying sentence: `tower_requests` stays local and the press ledger `owner_presses` ships. This edits an enforced entry; the owner approved it (ask #2941). Nothing is weakened. |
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

**Failing first.** Each listed test that covers a behaviour change (every one except the pure regeneration tests `GoldenRoundTripTests`, `TestAOHClassTableMatchesPlan`, `TestAOHColumnAllowListCoversSchema`, `TestAllTablesExist` and the schema goldens) is first written and shown failing on the unfixed code, and the failure is quoted in the task's hand-back. Both cases of #3277 are named:
- **Case 1, double send:** `testATimeoutWhileTheResendEnqueuesAppliesOnce`, `TestAOHPressRefusedNotHolderThenAppliedOnHolderOnce`.
- **Case 2, a stale refusal on the second host:** `testARefusalOnTheSecondHostGoesOnceTheSamePressAppliedOnTheFirst`.

**T1 — `press_id` on the wire.** Weight: mechanical. Depends on: none.
Add `WriteParams.PressID`, run `make gen-interface`, and update the `ActRequest.json` golden.
Tests: `GoldenRoundTripTests` (interface), `TestActRequestCarriesPressID` (`internal/tower/api`).

**T2 — Table and classification.** Weight: hard (a migration and a journal class). Depends on: none.
- AOH migration v10 and the `schema.sql` mirror.
- `TestAllTablesExist`; regenerate the schema golden and the Desktop test schema.
- Journal `TableSpec`: HostScoped, natural key `(host, origin_id)`, every column listed; the table joins `hostColumnTables`.
Tests: `TestAOHClassTableMatchesPlan`, `TestAOHColumnAllowListCoversSchema`, `TestAOHJournalTablesRepairable` (extended to v10), `TestAOHOwnerPressesShipWithoutLease` (new: a row written then the lease lost still ships, never voided), `TestAOHOwnerPressesNeverCollide` (new: a peer row with the same press id lands beside the own row, under the peer's host, and is not logged back).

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
- `TestUnkeyedLeaseLostAtBeginWritesNothing` (no `press_id`: the begin's fence answers `not_holder`, no `tower_requests` row, handler not run; the same request id runs once the lease is back)
- `TestPressID_LeaseLostBeforeWriteVoids`
- `TestPressID_PeerDoneRowAnswersOnNonHolder`
- `TestPressID_PeerBegunRowAnswersUnknown`
- `TestPressID_OtherTargetOrVerbRefusedUnsupported` (a mismatched target or verb is refused `unsupported`, writes nothing, and leaves the existing row as it was)
- `TestPressID_LocalCallWritesNoRecord`
- `TestPressID_SocketOriginIgnored`
- `TestPressID_AbsentKeyUnchanged`
- `TestLedger_KillBetweenBegunAndWrite_PressID`
- `TestPrunePressRecordsByAge`

**T5 — Hub capability.** Weight: mechanical. Depends on: T4.
Add `HeartbeatCapabilities.PressIDs` and set it on a hub with a tower. In the Kit, decode it in `HeartbeatPayload` and update the contract fixture.
Tests: `TestHeartbeatCapabilitiesPressIDs` (`internal/hub`: on with the Inbox on, absent with it off), Kit `HeartbeatPayloadTests.testPressIDsCapability`, `HubContractFixtureTests`.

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
- `testARefusalOnTheSecondHostGoesOnceTheSamePressAppliedOnTheFirst` (#3277 case 2: both hubs refuse `not_holder`; the Retry gets `ok` on the first hub; the lease moves back to the second hub in the same process; its row shows no refusal or Retry for the press)
- `testAStaleRefusalRetryOfAnAppliedPressSettlesFromTheStoredAnswer` (the `forgetPress` drop missed: the Retry carries the same press id, the fake host answers its stored `ok`, and the press is applied once)
- `testAnUnknownAnswerDropsThePressID` (after `unknown`, the next press on the row carries a new press id)
- `testAnUnsupportedRefusalMintsANewPressIDOnRetry`
- `testAnEditedDraftIsANewPress` (changed params get a new press id)
- `testAPressDuringSkewGoesToOneHostOnly` (one hub without `press_ids`: the `not_holder` refusal stays with its Retry, and nothing is sent to the other hub)
- `testAResendWaitsForAMissingHeartbeatThenGoesOnce` (the holder's heartbeat is not in its snapshot yet; it lands with `press_ids` during the wait; the press goes once)
- `testAHeartbeatThatNeverArrivesLeavesTheRefusal` (no heartbeat until the overlay expiry: the refusal stays with Retry, nothing sent)

**T8 — Docs.** Weight: mechanical. Depends on: T4, T7.
- `docs/features/always-on-hub.md`: rewrite the `not_holder` paragraph and add an "Owner presses" entry with writers and tests.
- `docs/features/tower-interface.md`: `press_id`.
- `docs/features/README.md` summary.
- AOH-03 wording (approved, ask #2941).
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
| A stale refusal on the other hub goes once the press applied (#3277 case 2) | T7 | `testARefusalOnTheSecondHostGoesOnceTheSamePressAppliedOnTheFirst`, `testAStaleRefusalRetryOfAnAppliedPressSettlesFromTheStoredAnswer` |
| A stuck `begun` blocks only redeliveries; the owner's next press is new | T4, T7 | `TestPressID_BegunAnswersUnknown`, `testAnUnknownAnswerDropsThePressID` |
| A mismatched press id is refused and the Retry is a new press | T4, T7 | `TestPressID_OtherTargetOrVerbRefusedUnsupported`, `testAnUnsupportedRefusalMintsANewPressIDOnRetry`, `testAnEditedDraftIsANewPress` |
| Skew: nothing is sent on, so dropped records are never needed | T7 | `testAPressDuringSkewGoesToOneHostOnly`, `testNoResendWhenAHubLacksPressIDs` |
| The three open findings closed | T7 | `testATimeoutWhileTheResendEnqueuesAppliesOnce`, `testARelaunchRerouteAndAnOutboxRetryApplyOnce`, `testAReroutedRefusalIsNotDismissedByAnotherEcho` |

## Decisions

- ask #2791: fix #3277 now ("Чинить сейчас").
- ask #2914: a shared press key. A resend carries the original press's id, the hosts dedupe by it (Go and phone), and the phone's state machine is simplified.
- AOH spec P1: only the writer-lease holder applies a replicated write. The non-holder refuses `not_holder` with nothing written.
- ask #2728: a kept-local approval runs on the Mac whatever the lease. It writes no press record and is never sent on.
- ask #2739: a kept-local approve or retry that inserts a bare-id row is refused `not_holder`, "press it again later". This is unchanged, and its later press is a new tap.
- codex #8 (always-on-hub.md, accepted): a queued press refused `not_holder` is rerouted once from its settlement. This is kept, and it now carries the press id. It does not run for a mixed-version pair (ask #2941, below).
- ask #2941 (the spec's open questions, all answered with the proposed option):
  1. The AOH-03 Observable gets the sentence "`tower_requests` stays local; the press ledger `owner_presses` ships (host-scoped)". The guard test is unchanged.
  2. Version skew: while either hub of the pair lacks `press_ids`, the phone sends nothing on, and the refusal stays with its Retry.
  3. Expiry window: accepted, as with `owner_actions`. No `ShipThrough` before answering.
  4. Gap-voided Run Now: accepted, the same limit as a run's finish. Run Now presses stay in the host-scoped table.
  5. A tap after `unknown`: the phone drops the press id, as today. A second apply after a crash past the act is accepted.

## Open questions

None.
