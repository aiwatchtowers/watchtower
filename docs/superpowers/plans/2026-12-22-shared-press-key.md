# Shared press key Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A rerouted or retried phone Inbox press is applied at most once across the two hosts of an always-on hub pair, because every send of one tap carries one `press_id` and both hosts dedupe by a shipped press ledger.

**Architecture:** The phone mints a `press_id` per tap and carries it on every send (`api.WriteParams.PressID`). The tower ledger (`internal/tower/ledger.go`) reads a new host-scoped table `owner_presses` before the lease check, answers a recorded press from the record, and writes its own row in the same transactions that already write `tower_requests`. The journal ships the rows to the peer, so a new holder has them before its takeover gate opens. The phone resends only when both hubs announce `capabilities.press_ids`.

**Tech Stack:** Go 1.26 (tower, db, journal, hub), goose AOH migration v10, SQLCipher SQLite, Swift (WatchtowerInterface generated types, WatchtowerKit, WatchtowerMobile).

**Spec:** docs/superpowers/specs/2026-12-22-shared-press-key-design.md

## Global Constraints

- `press_id`: lowercase UUID, `json:"press_id,omitempty"`, in `api.WriteParams` beside `request_id`.
- The tower reads `press_id` only for a `Spec.Replicated` command with `Spec.PressKeyFor` set, arriving with `Origin.Transport == "hub"`, not marked local by `LocalFor`. Socket calls ignore it.
- Table `owner_presses`, AOH migration **v10** `internal/db/aoh_migrations/00010_aoh_owner_presses.sql`, CREATE only (`IF NOT EXISTS`), DDL exactly as spec §3.1 (id AUTOINCREMENT, host, origin_id, press_id, command, target, verb, state CHECK `begun|done|void`, result_json, request_id, at; unique `(host, press_id)`, unique `(host, origin_id)`, index on `at`).
- Journal class `HostScoped`, `NaturalKey: {"host","origin_id"}`, in `hostColumnTables`. The name never starts with `handback_`; `tower_requests` stays HostLocal.
- Mismatch check compares only `command`, `target`, `verb` (plain strings; approval verb as `approval:<approval_verb>`). Mismatch → refusal `unsupported`, sentence "The press id belongs to another action."
- Lookup precedence across both hosts' rows: mismatch → `unsupported`; any `done` → its `result_json` as `ok`; any `begun` → `unknown`; only `void` or none → go on.
- Prune age: `actions.LedgerRetention` (8 days), both hosts' rows, under the `handback_applying` marker, in the tower's existing hourly prune.
- Heartbeat: `capabilities.press_ids: "on"` (`wire.HeartbeatCapabilities.PressIDs`, const `wire.PressIDsOn = "on"`); Kit `HeartbeatCapabilities.pressIDs` / `pressIDsOn`.
- Phone resends a `not_holder` press only when both hubs of the pair announce `press_ids`, read at each resend decision. A hub whose heartbeat is not in its snapshot yet is "not known yet": the resend waits in the lease re-read loop (bounded by the overlay expiry); only a present heartbeat without `press_ids` is skew.
- The begin transaction's lease fence covers every replicated hub call, keyed or not (spec §3.2 step 5).
- `journal.Format` stays 1. No backfill of rows dropped by an older peer.
- Repo rules: no live-install data in tests or docs; tests that start processes reap them; no `sleep`/polling in task commands; `make gen-interface` after any `internal/tower/api` change, never hand-edit generated files.

## Review Focus

1. **Two deliveries of one press racing on one host** (outbox redelivery under a new request id and a reroute arriving together): exactly one effect, the loser answers the stored result or `unknown`. Test: `TestPressID_ConcurrentDeliveriesApplyOnce` (T4), both a guarded and a non-idempotent variant.
2. **A peer row and an own row for the same press id on one host** (the expiry window): both kept, lookup reads both, `done` wins. Tests: `TestAOHOwnerPressesNeverCollide` (T2), `TestPressID_DoneWinsOverBegunAcrossHosts` (T4).
3. **The prune deleting rows while the journal is running** (a prune must neither ship deletes nor be undone by an apply): nothing logged, peer rows also go. Tests: `TestPrunePressRecordsLogsNothing` (T3), `TestPrunePressRecordsByAge` (T4).
4. **An approval sub-verb mismatch under one press id** (`approve` vs `reject` on the same card): refused `unsupported`, because the verb string includes the approval verb. Test: `TestActPressKey_ApprovalVerbIsPartOfTheVerb` (T4).
5. **A phone press whose hub drops the press id** (an older hub forwarding params, or the hub handler re-marshalling them): `press_id` reaches the tower unchanged through `internal/hub/actions/handlers/inbox.go`. Test: `TestInboxActForwardsPressID` (T5, a pin: passes on current code, kept as a guard against a future params rewrite).

---

## File map

| File | Change | Task |
|---|---|---|
| `internal/tower/api/envelope.go` | `WriteParams.PressID` | T1 |
| `internal/tower/api/write_params_test.go` | new | T1 |
| `internal/tower/api/testdata/ActRequest.json` | `press_id` | T1 |
| `WatchtowerInterface/…/Generated/*`, `internal/tower/interface_version.go` | regenerated | T1 |
| `internal/db/aoh_migrations/00010_aoh_owner_presses.sql` | new | T2 |
| `internal/db/schema.sql`, schema golden, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` | mirror, regenerated | T2 |
| `internal/db/db_test.go`, `internal/db/aoh_migrations_test.go` | `TestAllTablesExist`, repairable to v10 | T2 |
| `internal/aoh/journal/tables.go`, `triggers.go`, `testdata/classes.golden`, `markers.go` (comment) | class, `hostColumnTables`, golden | T2 |
| `internal/aoh/journal/owner_presses_test.go` | new | T2 |
| `internal/db/owner_presses.go`, `internal/db/owner_presses_test.go` | new | T3 |
| `internal/tower/registry.go` | `Spec.PressKeyFor`, `Ctx.press` | T4 |
| `internal/tower/ledger.go` | lookup, record writes, fence in begin tx | T4 |
| `internal/tower/press.go` | new: lookup + answer helpers | T4 |
| `internal/tower/prune.go` | prune presses | T4 |
| `internal/inboxfeed/act.go` | `ActPressKey`, `RegisterAct` | T4 |
| `internal/tower/press_test.go`, `internal/inboxfeed/act_press_key_test.go` | new | T4 |
| `internal/hub/wire/payloads.go`, `internal/hub/slices/heartbeat.go` | `PressIDs` | T5 |
| `WatchtowerKit/Sources/WatchtowerSync/Relay/HeartbeatPayload.swift`, `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json` | `pressIDs` | T5 |
| `internal/aoh/simtest/press_test.go` | new | T6 |
| `WatchtowerMobile/Sources/Features/Inbox/InboxCenter.swift` | mint/carry/drop, rerouting, `forgetPress`, `pressApplied` | T7 |
| `WatchtowerMobile/Sources/App/AppEnvironment+Workspace.swift` | skew gate, `pressApplied` | T7 |
| `WatchtowerMobile/Tests/Support/AOHWorkspaceFixture.swift`, `…/Support/FakePressLedger.swift` (new) | fixture capability, shared ledger | T7 |
| `WatchtowerMobile/Tests/AOHNotHolderResendGlueTests.swift`, `…/InboxPressIDTests.swift` (new) | tests | T7 |
| `docs/features/always-on-hub.md`, `tower-interface.md`, `README.md`, `docs/inventory/always-on-hub.md` | docs | T8 |

## Lanes

- Lane A: T1. Lane B: T2 → T3. A and B run in parallel worktrees; T4 starts when both are merged.
- After T4: T5 (Go + Kit) and T6 run in parallel lanes. T5's Kit half has no Go dependency and may start at once.
- T7 starts when T1 and T5 are merged (it needs the generated `pressID` and the Kit's `pressIDs`).
- T8 last.

| Task | Title | Weight | Depends on |
|---|---|---|---|
| 1 | `press_id` on the wire | mechanical | none |
| 2 | `owner_presses` table and journal class | hard | none |
| 3 | db access to press records | hard | Task 2 |
| 4 | Tower ledger dedup by press id | hard | Task 1, Task 3 |
| 5 | Hub capability `press_ids` | mechanical | Task 4 (Kit half: none) |
| 6 | Two-host end to end | hard | Task 4 |
| 7 | Phone: mint, carry, drop, skew gate | hard | Task 1, Task 5 |
| 8 | Docs and the AOH-03 sentence | mechanical | Task 4, Task 6, Task 7 |

---

### Task 1: `press_id` on the wire

Weight: mechanical. Depends on: none. Lane A.

**Files:**
- Modify: `internal/tower/api/envelope.go:81` (`WriteParams`)
- Modify: `internal/tower/api/testdata/ActRequest.json`
- Create: `internal/tower/api/write_params_test.go`
- Regenerated: `WatchtowerInterface/Sources/WatchtowerInterface/Generated/*`, `internal/tower/interface_version.go`

**Interfaces:**
- Produces: `api.WriteParams{RequestID string; PressID string \`json:"press_id,omitempty"\`}`; Swift `ActRequest.pressID: String?` (init label `pressID:`, default `nil`), and the same optional on every generated write request that embeds `WriteParams`.

- [ ] **Step 1: Write the failing test** `TestActRequestCarriesPressID` in `write_params_test.go`:
  - unmarshal `{"request_id":"r1","press_id":"6f1c2d3e-0000-4000-8000-0000000000aa","target":"a12","verb":"done","params":{}}` into `api.ActRequest`; assert `PressID == "6f1c2d3e-0000-4000-8000-0000000000aa"`, `RequestID == "r1"`;
  - marshal `api.ActRequest{WriteParams: api.WriteParams{RequestID: "r1"}, …}` and assert the JSON has no `press_id` key (omitempty: old hubs and socket callers see no change).
- [ ] **Step 2: Run** `go test ./internal/tower/api -run TestActRequestCarriesPressID`. Expected: FAIL (compile error: `PressID` undefined).
- [ ] **Step 3: Implement** the field in `WriteParams`, with a doc line: "the phone's id of the owner's tap; the same on every send of it (shared press key, spec 2026-12-22)". Add `"press_id": "6f1c2d3e-0000-4000-8000-0000000000aa"` after `request_id` in `testdata/ActRequest.json`.
- [ ] **Step 4: Regenerate** `make gen-interface`; then `make gen-interface-check` (expected: clean).
- [ ] **Step 5: Run** `go test ./internal/tower/api ./internal/tower/gen`, `make interface-test FILTER=GoldenRoundTripTests`, `make lint-diff`. Expected: PASS. Build the Desktop and the phone targets that construct `ActRequest(requestID:…)` once (`make test-swift FILTER=InboxTowerWritesTests`, `make mobile-build`) to confirm the defaulted label compiles.
- [ ] **Step 6: Commit** `feat(tower): press_id on write requests (#3277)`.

### Task 2: `owner_presses` table and journal class

Weight: hard (migration, journal classification). Depends on: none. Lane B.

**Files:**
- Create: `internal/db/aoh_migrations/00010_aoh_owner_presses.sql` (header comment in the style of `00006_aoh_owner_actions.sql`: purpose, writers, why CREATE only)
- Modify: `internal/db/schema.sql` (mirror beside `owner_actions`, one comment line)
- Modify: `internal/db/db_test.go:165` (`TestAllTablesExist` gains `owner_presses`)
- Modify: `internal/db/aoh_migrations_test.go:381` (`TestAOHJournalTablesRepairable` replays through v10)
- Regenerate: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`
- Modify: `internal/aoh/journal/tables.go` (TableSpec), `internal/aoh/journal/triggers.go:127` (`hostColumnTables`), `internal/aoh/journal/testdata/classes.golden`, `internal/aoh/journal/markers.go:19` (comment: Apply, the watermark rewind and the tower's press prune write the marker)
- Create: `internal/aoh/journal/owner_presses_test.go`

**Interfaces:**
- Produces: table `owner_presses` (spec §3.1 DDL); `journal.Tables["owner_presses"] = TableSpec{Class: HostScoped, NaturalKey: []string{"host","origin_id"}, Columns: {"id","host","origin_id","press_id","command","target","verb","state","result_json","request_id","at"}}`.

- [ ] **Step 1: Write the failing tests** in `owner_presses_test.go`, on the `journalDB`/`aohDB`/`send`/`applyAll`/`fakeSaver` helpers of `apply_test.go`:
  - `TestAOHOwnerPressesShipWithoutLease`: the AOH writes an own row (`host=''`, press `p1`, state `done`), then its lease is lost (the pattern of `TestAOHRunWriteAfterLeaseLostNotShipped`), then it packs: the row is in the pack, and no void pass removes it; applied on the primary it lands with `host = <aoh host id>`, `origin_id = <aoh row id>`, every other column equal.
  - `TestAOHOwnerPressesNeverCollide` (pattern of `TestAOHHostScopedRowsNeverCollide`): both hosts hold an own row for press `p1` (one `done`, one `begun`); after a pack/apply each way, each host has two rows for `p1`: `host=''` with its own state and `host=<peer>` with the peer's; applying the peer row logs nothing on the receiver (its `handback_log` count is unchanged).
- [ ] **Step 2: Run** `go test ./internal/aoh/journal -run 'TestAOHOwnerPresses'`. Expected: FAIL (`no such table: owner_presses`).
- [ ] **Step 3: Implement** the migration, the `schema.sql` mirror, the TableSpec, the `hostColumnTables` entry, the `classes.golden` line `owner_presses	HostScoped`, the `markers.go` comment, and `owner_presses` in `TestAllTablesExist`; extend `TestAOHJournalTablesRepairable` to expect v10's table after a drift repair.
- [ ] **Step 4: Regenerate** `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
- [ ] **Step 5: Run** `go test ./internal/db ./internal/aoh/journal`, `make lint-diff`. Expected: PASS, including `TestAOHClassTableMatchesPlan`, `TestAOHColumnAllowListCoversSchema`, `TestAOH03_NothingPrivateOrWorkbenchJournalled` (unchanged).
- [ ] **Step 6: Commit** `feat(aoh): owner_presses ledger, host-scoped (AOH v10) (#3277)`.

### Task 3: db access to press records

Weight: hard (contract for the ledger, the no-echo prune). Depends on: Task 2. Lane B.

**Files:**
- Create: `internal/db/owner_presses.go`, `internal/db/owner_presses_test.go`

**Interfaces:**
- Produces (all in package `db`):
  - `type PressKey struct{ PressID, Command, Target, Verb string }`
  - `type PressRecord struct{ Host, PressID, Command, Target, Verb, State, ResultJSON, RequestID string; At time.Time }`
  - `var ErrPressRecorded = errors.New("db: the press is already recorded on this host")` — an own row exists that is not `void`
  - `func (db *DB) PressRecords(ctx context.Context, pressID string) ([]PressRecord, error)` — every row with that press id, both hosts, own row first
  - `func BeginPressTx(tx *sql.Tx, k PressKey, requestID string, at time.Time) error` — own row `begun`: insert, or update a `void` own row; `ErrPressRecorded` otherwise
  - `func RecordDonePressTx(tx *sql.Tx, k PressKey, requestID, resultJSON string, at time.Time) error` — own row `done` straight away (guarded verbs): insert, or update a `void` own row; `ErrPressRecorded` otherwise
  - `func FinishPressTx(tx *sql.Tx, pressID, resultJSON string, at time.Time) error` — own `begun` → `done`; exactly one row (`requireOneRow`)
  - `func VoidPressTx(tx *sql.Tx, pressID string, at time.Time) error` — own `begun` → `void`; exactly one row
  - `func (db *DB) PrunePressRecords(ctx context.Context, cutoff time.Time) (int64, error)` — one write transaction: `INSERT OR IGNORE INTO handback_applying (id) VALUES (1)`, `DELETE FROM owner_presses WHERE at < ?` (both hosts), `DELETE FROM handback_applying`; returns rows deleted
- `at` is stored as UTC RFC 3339 with fractional seconds, the format `tower_requests` uses.

- [ ] **Step 1: Write the failing tests**:
  - `TestPressRecords_UpsertOnlyOverVoid`: Begin → second Begin and RecordDone return `ErrPressRecorded`; Void → Begin succeeds (row back to `begun`, new `request_id`); Finish → `done`; RecordDone on a `done` row → `ErrPressRecorded`; Finish/Void on a missing own row → error.
  - `TestPressRecords_ReadsBothHosts`: seed a peer row (`host='host-b'`, `origin_id=7`) and an own row for `p1`, plus a row for `p2`: `PressRecords(ctx,"p1")` returns two records, own first; Begin/RecordDone/Finish/Void never touch the peer row.
  - `TestPrunePressRecordsLogsNothing`: on a database with the AOH journal triggers installed (journal test helper or `journal.InstallTriggers` as `TestAOHOwnerPresses*` do), an own and a peer row older than the cutoff and one newer: prune returns 2, the newer stays, `handback_log` has no new rows, `handback_applying` is empty after.
- [ ] **Step 2: Run** `go test ./internal/db -run 'TestPressRecords|TestPrunePressRecords'`. Expected: FAIL (undefined `PressRecords`…). If the trigger helper lives in `internal/aoh/journal` and importing it from `internal/db` would cycle, put `TestPrunePressRecordsLogsNothing` in `internal/aoh/journal/owner_presses_test.go` instead and name that in the commit.
- [ ] **Step 3: Implement** `owner_presses.go`.
- [ ] **Step 4: Run** `go test ./internal/db -run 'TestPressRecords|TestPrunePressRecords'` (and `./internal/aoh/journal` if the test moved), `make lint-diff`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(db): press records (#3277)`.

### Task 4: Tower ledger dedup by press id

Weight: hard (new contract, concurrency, cross-package). Depends on: Task 1, Task 3.

**Files:**
- Modify: `internal/tower/registry.go` (`Spec.PressKeyFor`; `Ctx.press *db.PressKey`)
- Create: `internal/tower/press.go` (lookup and answer)
- Modify: `internal/tower/ledger.go` (`callWrite`, `Ctx.Write`, `runGuarded`, `runOnce`)
- Modify: `internal/tower/prune.go`
- Modify: `internal/inboxfeed/act.go` (`ActPressKey`, `RegisterAct`)
- Create: `internal/tower/press_test.go`, `internal/inboxfeed/act_press_key_test.go`
- Modify: `internal/tower/call_test.go` (fixture: `testParams` gains `PressID` through `api.WriteParams`; `test.replicated`/`test.rep_once` get `PressKeyFor` reading `target`/`verb` from `testParams`; helper `pressFrom(transport, command, requestID, pressID, note)`)

**Interfaces:**
- Consumes: Task 1 `api.WriteParams.PressID`; Task 3 `db.PressKey`, `PressRecords`, `BeginPressTx`, `RecordDonePressTx`, `FinishPressTx`, `VoidPressTx`, `ErrPressRecorded`, `PrunePressRecords`.
- Produces:
  - `Spec.PressKeyFor func(params json.RawMessage) (target, verb string, err error)` — set only on replicated commands that take presses.
  - `inboxfeed.ActPressKey(params json.RawMessage) (target, verb string, err error)` — `target` as sent; `verb` = `string(Verb)`, or `"approval:" + ApprovalVerb` for `ActApproval`.
  - `func (t *Tower) pressAnswer(ctx context.Context, resp api.Response, c *Ctx) (api.Response, bool)` — the lookup; `true` means answered.
  - `var errPressBegun = errors.New("tower: another delivery of the press began")` — `Ctx.Write`'s answer to a guarded conflict with a `begun` row.
  - `Prune` deletes press records too and returns the sum.
  - Unexported test seam `Tower.beforeBegin func()`, run in `runOnce` between the pre-check and the begin transaction.

**Order in `callWrite`** (spec §3.2): request-id lookup (unchanged) → if `c.spec.Replicated && c.spec.PressKeyFor != nil && Origin.Transport == "hub" && PressID != ""`: build `c.press` from `PressKeyFor`, then `pressAnswer` → `LocalFor`; a local call sets `c.press = nil` → `holderCheck` → `runGuarded`/`runOnce`.

**Writes:**
- Guarded: in `Ctx.Write`'s transaction, after `FinishTowerRequestTx`, `RecordDonePressTx(c.press, requestID, result)`. On `ErrPressRecorded` roll back, read `PressRecords`: a `done` row sets `c.stored` and returns `errAlreadyDone`; a `begun` row returns `errPressBegun`, which `runGuarded` answers `unknown`.
- Non-idempotent: the begin transaction runs `holderCheck` (refusal → `not_holder`, nothing written; applies to every replicated hub call, press id or not), `BeginTowerRequestTx`, then `BeginPressTx`; `ErrPressRecorded` rolls back both and answers `unknown`. Success: `FinishPressTx` in the transaction that runs `FinishTowerRequestTx`. Refusal: `VoidPressTx` in the transaction with `RefuseTowerRequestTx`; `not_holder` with nothing written: `VoidPressTx` with `DropBegunTowerRequestTx`. Fault after the begin: nothing more (row stays `begun`).

- [ ] **Step 1: Write the failing tests** in `press_test.go` (one holder fixture, `Origin{Transport:"hub"}` unless named):
  - `TestPressID_SecondDeliveryAnswersStored`: guarded, press `p1` under `r1` → ok, rows 1; same `p1` under `r2` → ok with the identical result bytes, rows 1, handler runs 1.
  - `TestPressID_BegunAnswersUnknown`: seed an own `begun` row for `p1`; `test.rep_once` under `r9` → `unknown`, rows 0, handler runs 0, no `tower_requests` row for `r9`.
  - `TestPressID_ConcurrentDeliveriesApplyOnce`: two subtests (`guarded`, `once`); `beforeWrite` blocks both goroutines on a barrier, then releases; answers are {ok, ok-same-result} (guarded) or {ok, unknown} (once); rows 1.
  - `TestPressID_RefusalVoidsAndRetryRuns`: `test.rep_once` with `Refuse` → refused `changed`, own row `void`; the same `p1` under `r2` without `Refuse` → ok, rows 1, row `done`.
  - `TestPressID_NotHolderBeforeBeginWritesNoRecord`: holder false → `not_holder`; `PressRecords("p1")` empty, no `tower_requests` row.
  - `TestPressID_LeaseLostAtBeginWritesNothing`: `beforeBegin` sets held false → `not_holder`; no press record, no `tower_requests` row, handler runs 0.
  - `TestUnkeyedLeaseLostAtBeginWritesNothing`: no `press_id`, `beforeBegin` sets held false on `test.rep_once` → `not_holder`; no `tower_requests` row, handler runs 0; held true, the same request id → ok, rows 1 (spec §3.2 step 5: the fence covers unkeyed hub calls on purpose).
  - `TestPressID_LeaseLostBeforeWriteVoids`: `beforeWrite` sets held false on `test.rep_once` → `not_holder`; own row `void`; held true, the same `p1` under `r2` → ok, rows 1.
  - `TestPressID_PeerDoneRowAnswersOnNonHolder`: seed a peer `done` row (`host='host-b'`, result `{"row_id":5,"note":"a"}`); holder false; press `p1` → ok with that result, rows 0.
  - `TestPressID_PeerBegunRowAnswersUnknown`: seed a peer `begun` row; holder true → `unknown`, rows 0.
  - `TestPressID_DoneWinsOverBegunAcrossHosts`: own `begun` + peer `done` → ok with the peer's result.
  - `TestPressID_OtherTargetOrVerbRefusedUnsupported`: own `done` row for `p1` on target `x`; press `p1` on target `y` → refused `unsupported`, "The press id belongs to another action."; the same for another verb; rows unchanged, the existing row's columns unchanged, no new row.
  - `TestPressID_LocalCallWritesNoRecord`: `LocalFor` returns true (register a variant of `test.rep_once` with `LocalFor`) → ok; no press record.
  - `TestPressID_SocketOriginIgnored`: `Origin{Transport:"socket"}` with `p1` twice under two request ids → two rows, no press record.
  - `TestPressID_AbsentKeyUnchanged`: hub origin, no `press_id`, two request ids → two rows, no press record; the same request id twice → one row (today's dedup).
  - `TestLedger_KillBetweenBegunAndWrite_PressID` (in `ledger_test.go`): seed own `begun` for `p1` and begun `tower_requests` for `o1`; deliveries under `o1` and under `o2` both answer `unknown`, handler runs 0.
  - `TestPrunePressRecordsByAge`: own and peer rows at `fixedNow - 9 days` and `fixedNow - 1 day`; `Prune(ctx, d, fixedNow)` removes the two old rows and keeps the two new ones.
  - In `act_press_key_test.go`: `TestActPressKey` (done on `a12` → `("a12","done")`; press with index → `("a12","press")`) and `TestActPressKey_ApprovalVerbIsPartOfTheVerb` (`approve` → `"approval:approve"`, `reject` → `"approval:reject"`); `TestRegisterActSetsPressKey` (the registered `inbox.act` spec has `PressKeyFor != nil` and `Replicated`).
- [ ] **Step 2: Run** `go test ./internal/tower ./internal/inboxfeed -run 'TestPressID|TestUnkeyedLeaseLost|TestPrunePressRecordsByAge|TestLedger_KillBetweenBegunAndWrite_PressID|TestActPressKey|TestRegisterActSetsPressKey'`. Expected: FAIL (undefined `PressKeyFor`, `ActPressKey`, `beforeBegin`). After Step 3's signatures compile with empty bodies, run again and quote the behavioural failures (second delivery applied twice, etc.) in the hand-back.
- [ ] **Step 3: Implement** `Spec.PressKeyFor`, `Ctx.press`, `press.go`, the `ledger.go` changes and `prune.go`; `ActPressKey` and the `RegisterAct` field.
- [ ] **Step 4: Run** `go test ./internal/tower ./internal/inboxfeed ./internal/hub/actions/...`, `make lint-diff`. Expected: PASS, including the unchanged `TestAOHTowerRefusesActAfterLeaseExpiry`, `TestAOHTowerLocalCallSkipsTheLease`, `TestLedger_KillBetween*`, `TestAgent05_*`, `TestStrip02_*`, `TestStrip03_*`. Then once, bounded: `go test -race ./internal/tower -run 'TestPressID_Concurrent'`.
- [ ] **Step 5: Commit** `feat(tower): dedupe a hub press by its press id across hosts (#3277)`.

### Task 5: Hub capability `press_ids`

Weight: mechanical. Depends on: Task 4 for the Go half (the flag says the tower honours `press_id`); the Kit half has no dependency and may run in its own lane at once.

**Files:**
- Modify: `internal/hub/wire/payloads.go:228` (`PressIDs string \`json:"press_ids,omitempty"\``; `const PressIDsOn = "on"`)
- Modify: `internal/hub/slices/heartbeat.go:163` (set `caps.PressIDs = wire.PressIDsOn` in the `Inbox()` on branch, beside `BuiltinAlways`)
- Modify: `internal/hub/slices/heartbeat_capabilities_test.go`, `internal/hub/wire/contract_test.go`
- Modify: `internal/hub/actions/handlers/inbox_test.go` (or the file that tests `applyInboxAct`)
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Relay/HeartbeatPayload.swift` (`pressIDs: String?`, `pressIDsOn: Bool`, init parameter `pressIDs: String? = nil` last)
- Modify: `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`, `WatchtowerKit/Tests/WatchtowerSyncTests/HeartbeatPayloadTests.swift`

**Interfaces:**
- Produces: Go `wire.HeartbeatCapabilities.PressIDs`, `wire.PressIDsOn`; Swift `HeartbeatCapabilities.pressIDs`, `.pressIDsOn`.

- [ ] **Step 1: Write the failing tests**:
  - `TestHeartbeatCapabilitiesPressIDs` (`internal/hub/slices`): with `heartbeatFacts` Inbox on, `capabilitiesOf(t, onlyItem(t, src).Payload).PressIDs == "on"`; with Inbox off or policy-off, empty. Inbox-off hubs not announcing it is harmless (spec §2): they never answer an Inbox press `not_holder`, and a resend to them could not apply.
  - `contract_test.go`: the fixture case's `c.Kit["press_ids"] == "on"` (beside `builtin_always`).
  - Kit `HeartbeatPayloadTests.testPressIDsCapability`: `{"press_ids":"on"}` decodes to `pressIDsOn == true`; absent key → `pressIDs == nil`, `pressIDsOn == false`.
  - `HubContractFixtureTests`: the shared fixture carries `press_ids`.
  - `TestInboxActForwardsPressID` (pin, Review Focus 5): an `inbox_act` action whose params carry `press_id` reaches the fake tower with the same `press_id`. It passes on current code; it is listed as a guard, not a failing-first test.
- [ ] **Step 2: Run** `go test ./internal/hub/slices ./internal/hub/wire -run 'PressIDs|Contract'` and `make kit-test FILTER='HeartbeatPayloadTests|HubContractFixtureTests'`. Expected: FAIL (field missing; fixture key missing).
- [ ] **Step 3: Implement** the Go field and constant, the heartbeat line, the fixture key, the Kit property, computed `pressIDsOn` and init parameter.
- [ ] **Step 4: Run** `go test ./internal/hub/...`, `make kit-test FILTER='HeartbeatPayloadTests|HubContractFixtureTests'`, `make lint-diff`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(hub): announce press_ids in the heartbeat (#3277)`.

### Task 6: Two-host end to end

Weight: hard (concurrency across hosts, lease hand-back). Depends on: Task 4. Lane parallel to Task 5.

**Files:**
- Create: `internal/aoh/simtest/press_test.go` (package `simtest_test`, reusing the package's `TestMain`)

**Interfaces:**
- Consumes: `simtest.New`, `World.Node(NodeConfig{ID, Peer, Primary, Role})`, `Node.Tick`, `Node.Store`, `Node.Host.HeldNow`, `Node.View.SetHide`, `simtest.Emojis`; `tower.New(n.Store, tower.Options{Registry, Holder: func() bool { _, ok := n.Host.HeldNow(); return ok }, Now})`; Task 4's `Spec.PressKeyFor`.
- Test-local: `pressTower(t, n *simtest.Node) *tower.Tower` registering `test.press` (`Replicated`, non-idempotent, `PressKeyFor` reading `target`/`verb`) whose handler inserts one emoji row (the journal-class effect `simtest.Emoji` writes) through `c.Write`, with a switch that returns an error after the write (a fault after the act). `deliver(tw, requestID, pressID)` calls it with `Origin{Transport:"hub"}`.

Tests (the host names are `host-a` primary and `host-b` AOH, as in `simtest_test.go`):
- [ ] **Step 1: Write the failing tests**:
  - `TestAOHPressAppliedThenHandbackAnswersStored`: `host-b` holds; `p1` under `r1` on `host-b` → ok; hand-back (`b.Tick(); a.Tick(); b.Tick(); a.Tick()`, `host-a` `HeldNow` true); `p1` under `r1:resend` on `host-a` → ok with `host-b`'s result; `Emojis(a.DB)` has the row once and `Emojis(b.DB)` once after the next ticks.
  - `TestAOHPressBegunOnOldHolderAnswersUnknownOnNew`: `host-b` runs `p1` with the fault switch → `unknown`; hand-back; `p1` under a new request id on `host-a` → `unknown`; the effect count on `host-a` is at most the one row `host-b` committed, never two.
  - `TestAOHPressRecordAndEffectInAdjacentBatches`: the handler, after its write, runs `b.Tick()` (ships the begun record and the effect in one batch); `done` ships in the next tick. Variant (a): `host-a` applied only the first batch → a delivery of `p1` on `host-a` (non-holder) answers `unknown`; after the next batch → ok with the stored result; effect once. Variant (b): `a.View.SetHide` hides `host-b`'s first batch → `host-a` answers `not_holder` and writes nothing; `host-b` answers the stored result; effect once.
  - `TestAOHPressRefusedNotHolderThenAppliedOnHolderOnce` (#3277 case 1): `host-b` holds; `p1` under `r1` on `host-a` → `not_holder`, no record; `p1` under `r1:resend` on `host-b` → ok; `p1` under a Retry's request id `r2` on `host-a` after the batch reaches it → ok with the stored result; one effect on both hosts after shipping.
- [ ] **Step 2: Run them without dedup**: register `test.press` first with `PressKeyFor` left nil (the tower then ignores `press_id`, as before Task 4), run `go test ./internal/aoh/simtest -run TestAOHPress`. Expected: FAIL (two emoji rows; `ok` from a fresh apply where a stored answer or `unknown` is expected). Quote them.
- [ ] **Step 3: Set `PressKeyFor`** on `test.press`. No production change is expected; a production change found necessary goes back to Task 4's files with its own test there.
- [ ] **Step 4: Run** `go test ./internal/aoh/simtest`, `make lint-diff`. Expected: PASS.
- [ ] **Step 5: Commit** `test(aoh): a press id dedupes across a hand-back (#3277)`.

### Task 7: Phone — mint, carry, drop, skew gate

Weight: hard (state machine, UI state, cross-session). Depends on: Task 1, Task 5. Port only round 1's busy-while-rerouting from `fix/3277-retry-double-send`; none of the names in spec §4.2.

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Inbox/InboxCenter.swift`
- Modify: `WatchtowerMobile/Sources/App/AppEnvironment+Workspace.swift`
- Modify: `WatchtowerMobile/Tests/Support/AOHWorkspaceFixture.swift:110` (`publishHeartbeats` default capabilities `HeartbeatCapabilities(pressIDs: "on")` on both hubs; callers passing explicit capabilities add `pressIDs: "on"`)
- Create: `WatchtowerMobile/Tests/Support/FakePressLedger.swift` — the tower's press lookup for two `FakeInboxHub`s: `func settle(_ hub: FakeInboxHub, actionID: String, _ request: ActRequest, holder: Bool)` answers `.applied(result:)` from a recorded press, `.refused(code: .notHolder, …)` when not holder and unrecorded, else records and applies; `func applies(_ pressID: String) -> Int`
- Modify: `WatchtowerMobile/Tests/AOHNotHolderResendGlueTests.swift`; create `WatchtowerMobile/Tests/InboxPressIDTests.swift` (the single-hub cases)

**Interfaces:**
- Consumes: Swift `ActRequest.pressID` (Task 1), `HeartbeatCapabilities.pressIDsOn` (Task 5).
- Produces:
  - `InboxPress.withPressID(_ request: ActRequest, _ pressID: String?) -> ActRequest`; `InboxPress.resent(_:requestID:)` now sets `pressID: press.pressID ?? requestID` (the refused send's request id when the row had none).
  - `InboxCenter.press` mints `UUID().uuidString.lowercased()` when `probe.pressID == nil`, and every send of that call carries it.
  - `InboxCenter.answer` stores the request with `pressID` kept only for a `not_holder` refusal; stripped for any other refusal, a local failure and `unknown`. So `.resend` Retry carries the id only after `not_holder`.
  - `rowState`'s replica `.refused(code, …)` builds `.resend` with the row's press id only when `code == .notHolder`; `.outbox` unchanged.
  - `retry(.resend)` builds `ActRequest(requestID:pressID: request.pressID, target:verb:params:)`.
  - `private(set) var rerouting: [String: ActRequest]` (by row) set by `reroute(_:)` for the resend's duration; `rowState` returns `.busy` for it.
  - `press(_:isResend: true)` returns `true` without sending when the row is `.busy` with the same non-nil `pressID`.
  - `var pressApplied: ((String) -> Void)?` called from `succeeded` (live `ok` and the applied echo in `receiveApplied`) with the request's `pressID` when present.
  - `func forgetPress(_ pressID: String)`: drops `answered` entries and the `rerouting` entry with that `pressID`.
  - `AppEnvironment.pressApplied(from hubID: String, _ pressID: String)`: calls `forgetPress` on the pair's other session; wired in `wireWorkspace`.
  - `enum PressIDsGate { case on, skew, notKnownYet }` and `AppEnvironment.pressIDsGate() -> PressIDsGate`: `.notKnownYet` when either pair session's `workbenchReplica.snapshot.heartbeat` is nil; `.skew` when a heartbeat is present and its `capabilities?.pressIDsOn != true`; else `.on`. `resendNotHolder` reads it each loop turn after `AOHResendPolicy.decide`: `.settle` → false as today; on `.resend`, gate `.on` → send, `.skew` → false (refusal stays with Retry), `.notKnownYet` → the same `aohRecheckPause` + `refreshWorkspace` path as `.recheckLease`, so the decision waits for the heartbeat and settles at the overlay expiry.

- [ ] **Step 1: Write the failing tests** (each asserts the press ids on `hub.requests` or the ledger's `applies`):
  - `testTheResendCarriesTheOriginalPressID`: the live resend's request has the first send's `pressID` and request id `<original>:resend`.
  - `testARetryOfARefusedRowReusesItsPressID`: a `not_holder` refusal left on the row (resend not sent); its Retry's request carries the same `pressID`, a new `requestID`.
  - `testAnOutboxRetryKeepsThePressID`: a Not delivered row's `retryUndelivered` gets the stored action whose params carry the same `press_id`.
  - `testAQueuedRerouteReadsThePressIDFromTheOutboxRow`: a failed `not_holder` replica row with `press_id` in its params; `reroute` sends that `pressID`.
  - `testARowWithoutPressIDUsesItsRequestID`: a replica row with no `press_id`; the reroute's `pressID == row's requestID`.
  - `testNoResendWhenAHubLacksPressIDs`: fixture with `hostCapabilities` without `pressIDs`; a `not_holder` refusal is not sent; the row shows `.refused` with Retry.
  - `testAPressDuringSkewGoesToOneHostOnly`: as above, then Retry: the press goes only to the refusing hub; the other hub's `requests` stays empty.
  - `testAResendWaitsForAMissingHeartbeatThenGoesOnce`: the fixture publishes only the refusing hub's heartbeat; the press is refused `not_holder`; no request reaches the holder; the holder's heartbeat with `pressIDs: "on"` lands during the recheck pause; the press reaches the holder exactly once.
  - `testAHeartbeatThatNeverArrivesLeavesTheRefusal`: the holder's heartbeat never lands; the clock passes the overlay expiry; the refusal stays with Retry; the holder's `requests` is empty.
  - `testTheRowIsBusyWhileTheRerouteWaits`: while the queued reroute's hook is suspended, `rowState(row)` is `.busy`; after it returns unsent, `.refused` with Retry.
  - `testAHolderRowBusyWithTheSamePressCountsAsSent`: the holder row busy with the same `pressID` → the resend returns `true`, the refusing row is dismissed, nothing more is sent to the holder; busy with another `pressID` → `false`, the refusal stays.
  - `testATimeoutWhileTheResendEnqueuesAppliesOnce` (#3277 case 1, codex P2 #1): the client gives up while the holder queues the resend; the owner's Retry on the refusing hub and the queued resend both reach `FakePressLedger`; `applies(p) == 1`, the second answer is the stored `ok`.
  - `testARelaunchRerouteAndAnOutboxRetryApplyOnce` (codex P2 #2): a relaunched center reroutes the old row and the owner retries the newer outbox row; both carry `p`; `applies(p) == 1`.
  - `testAReroutedRefusalIsNotDismissedByAnotherEcho` (Claude minor): an applied echo of another row's press arrives while the reroute waits; the refusal stays on its row until the reroute ends.
  - `testARefusalOnTheSecondHostGoesOnceTheSamePressAppliedOnTheFirst` (#3277 case 2): both hubs refuse `p` `not_holder`; the Retry on the first hub gets `ok`; the lease moves back to the second hub (same process); `rowState` on the second hub's center is `nil` for that row.
  - `testAStaleRefusalRetryOfAnAppliedPressSettlesFromTheStoredAnswer`: `pressApplied` not wired (the drop missed); the second hub's Retry sends `p`; the ledger answers the stored `ok`; `applies(p) == 1`; the row settles applied.
  - `testAnUnknownAnswerDropsThePressID`: after `unknown`, once the row offers a press again (the replica row dismissed), the next press carries a new `pressID`.
  - `testAnUnsupportedRefusalMintsANewPressIDOnRetry`: a refusal `unsupported`; the Retry's `pressID` differs.
  - `testAnEditedDraftIsANewPress`: two Reply proposals with different text on one row get different `pressID`s.
  - Main's `testTheResendKeepsTheRefusedPressRequestID`, `testALiveResendDismissesTheRefusedRowSoARelaunchSendsNothing`, `AOHWorkspaceKeysTests.testARelaunchRerouteResendsUnderTheSameRequestID` and `testAQueuedPress…` keep passing with the fixture change.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='AOHNotHolderResendGlueTests|InboxPressIDTests|AOHWorkspaceKeysTests|InboxCenterTests'`. Expected: FAIL (no `pressID` on sends; double apply in the ledger tests; refusal left on the second hub). Quote them.
- [ ] **Step 3: Implement** the changes in `InboxCenter.swift` and `AppEnvironment+Workspace.swift`.
- [ ] **Step 4: Run** the same `make mobile-test MOBILE_FILTER=…`, then `make lint-diff`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): one press id per tap; resend only to hubs that dedupe by it (#3277)`.

### Task 8: Docs and the AOH-03 sentence

Weight: mechanical. Depends on: Task 4, Task 6, Task 7.

**Files:**
- Modify: `docs/features/always-on-hub.md` (rewrite the `not_holder` paragraph; new "Owner presses" entry: table, writers per spec §3.5, the prune under the marker, the skew rule, the tests of T2–T7)
- Modify: `docs/features/tower-interface.md` (`press_id` in `WriteParams`, `Spec.PressKeyFor`)
- Modify: `docs/features/README.md` (summary lines of both notes)
- Modify: `docs/inventory/always-on-hub.md` (AOH-03 Observable: "`tower_requests` stays local; the press ledger `owner_presses` ships (host-scoped)"; guard test unchanged; ask #2941)

- [ ] **Step 1: Edit** the four files. No guard test changes.
- [ ] **Step 2: Run** `scripts/leak-check.sh` over the branch's commits and `go test ./docs/guide/` (guide-check job). Expected: PASS.
- [ ] **Step 3: Commit** `docs(aoh): owner presses and press_id (#3277)`. The controller closes `fix/3277-retry-double-send` as superseded in the PR description.

---

## Gate (controller, once, before the PR)

Run in the branch's worktree; every command to a log with its exit code (`cmd > log 2>&1; echo "exit=$?"`), long ones in the background.

| CI job (`.github/workflows/ci.yml` unless named) | Local command |
|---|---|
| Go Test | `go build ./...`; `make gen-interface-check`; `make test-scripts`; `make test` (CI runs `make test-cover SHARD=n/3`); `make hub-smoke` |
| Go Test (race) | `make test-race` |
| Go Lint | `make lint` (inside `make lint-all`) |
| Guide check | `go test ./docs/guide/ ./internal/kb/ ./internal/chat/ ./internal/learn/ ./internal/connectplay/` |
| Code index (changes, full) | `make test-codeindex-full` (CI skips it when the index is untouched; this change does not touch it, run it anyway) |
| Leak Check | `scripts/leak-check.sh` over the branch's commits |
| Swift Lint | `make lint-all`; `bash scripts/kit-lint-guard.sh`; `bash scripts/tests/test-ci-path-filters.sh` |
| Swift package tests in the lint job | `make test-swift` (Desktop, Kit, ChatText, Interface); `cd WatchtowerChat && swift test` |
| Swift Test | `make test-swift`; `make test-swift-strict-pool`; `scripts/fetch-monaco.sh && make editor-bridge-check` |
| Swift UI Tests | `cd WatchtowerDesktop && swift test --filter '<the class list in ci.yml swift-ui-test>'` (needs a logged-in GUI session) |
| Mobile App | `make mobile-build`; `make mobile-test` |

Cannot run locally on the dev Mac, named in the report:
- **Go Build (Linux)** (`go build ./... && go vet ./...` on ubuntu) and **Go Linux arm64** (`go build ./...`, the `scripts/ci-go-test-run.sh` subsets, `make hub-smoke` on `ubuntu-24.04-arm`): need Linux runners.
- **Go Coverage** (`./scripts/coverage-gate.sh --merge coverage-in`): merges the sharded CI artifacts; `make test-cover` locally is the nearest check.
- **`linux-build.yml`** (`bash scripts/build-linux.sh <version> dist`, amd64 and arm64 runners).
- `release.yml` jobs run on tags only; `gate`, `prune-spm-cache` and `rerun-unacquired.yml` are CI plumbing with nothing to run.

## Promise → task → test

| Promise (spec) | Task | Test |
|---|---|---|
| Press id minted once, carried by every send (§2, §4.1) | T1, T7 | `TestActRequestCarriesPressID`, `testTheResendCarriesTheOriginalPressID`, `testARetryOfARefusedRowReusesItsPressID`, `testAnOutboxRetryKeepsThePressID`, `testAQueuedRerouteReadsThePressIDFromTheOutboxRow` |
| A pre-update queued press uses its request id (§2) | T7 | `testARowWithoutPressIDUsesItsRequestID` |
| The hub forwards the press id (§2) | T5 | `TestInboxActForwardsPressID` (pin) |
| Record ships with or without the lease, never voided (§3.1) | T2 | `TestAOHOwnerPressesShipWithoutLease` |
| Peer and own rows never collide (§3.1, §3.5) | T2, T3, T4 | `TestAOHOwnerPressesNeverCollide`, `TestPressRecords_ReadsBothHosts`, `TestPressID_DoneWinsOverBegunAcrossHosts` |
| Own row upserts only over `void` (§3.5) | T3 | `TestPressRecords_UpsertOnlyOverVoid` |
| Holder answers an applied press, applies nothing (§3.2) | T4 | `TestPressID_SecondDeliveryAnswersStored`, `TestPressID_ConcurrentDeliveriesApplyOnce` |
| Begun answers unknown on both hosts (§3.2, §5) | T4, T6 | `TestPressID_BegunAnswersUnknown`, `TestPressID_PeerBegunRowAnswersUnknown`, `TestLedger_KillBetweenBegunAndWrite_PressID`, `TestAOHPressBegunOnOldHolderAnswersUnknownOnNew` |
| Non-holder answers a shipped done record (§3.2) | T4 | `TestPressID_PeerDoneRowAnswersOnNonHolder` |
| A refusal leaves the press runnable (§3.2) | T4 | `TestPressID_RefusalVoidsAndRetryRuns` |
| Lease fence: before begin nothing, between begin and write void (§3.2, §5) | T4 | `TestPressID_NotHolderBeforeBeginWritesNoRecord`, `TestPressID_LeaseLostAtBeginWritesNothing`, `TestPressID_LeaseLostBeforeWriteVoids` |
| Mismatch refused `unsupported`, nothing written (§3.2) | T4 | `TestPressID_OtherTargetOrVerbRefusedUnsupported`, `TestActPressKey_ApprovalVerbIsPartOfTheVerb` |
| Local calls, socket calls and old phones unchanged (§2, §3.2) | T4 | `TestPressID_LocalCallWritesNoRecord`, `TestPressID_SocketOriginIgnored`, `TestPressID_AbsentKeyUnchanged` |
| New holder has the record before it writes (§3.3) | T6 | `TestAOHPressAppliedThenHandbackAnswersStored` |
| Ship half done applies once (§5) | T6 | `TestAOHPressRecordAndEffectInAdjacentBatches` |
| #3277 case 1 on the hosts | T6 | `TestAOHPressRefusedNotHolderThenAppliedOnHolderOnce` |
| Prune by age, both hosts, ships nothing (§3.4) | T3, T4 | `TestPrunePressRecordsLogsNothing`, `TestPrunePressRecordsByAge` |
| Heartbeat announces `press_ids` with the Inbox on, not with it off (§2) | T5 | `TestHeartbeatCapabilitiesPressIDs`, `testPressIDsCapability`, `HubContractFixtureTests` |
| Skew: nothing sent on (§2, §3.6) | T7 | `testNoResendWhenAHubLacksPressIDs`, `testAPressDuringSkewGoesToOneHostOnly` |
| A missing heartbeat waits, it is not skew (§2) | T7 | `testAResendWaitsForAMissingHeartbeatThenGoesOnce`, `testAHeartbeatThatNeverArrivesLeavesTheRefusal` |
| The begin fence covers unkeyed hub calls (§3.2) | T4 | `TestUnkeyedLeaseLostAtBeginWritesNothing` |
| Id dropped after ok, other refusals, unknown (§4.1) | T7 | `testAnUnknownAnswerDropsThePressID`, `testAnUnsupportedRefusalMintsANewPressIDOnRetry`, `testAnEditedDraftIsANewPress` |
| Applied press clears the other hub's refusal (#3277 case 2, §4.1) | T7 | `testARefusalOnTheSecondHostGoesOnceTheSamePressAppliedOnTheFirst`, `testAStaleRefusalRetryOfAnAppliedPressSettlesFromTheStoredAnswer` |
| Holder row busy: same press counts as sent (§4.1) | T7 | `testAHolderRowBusyWithTheSamePressCountsAsSent` |
| Busy while rerouting (§4.1 UI) | T7 | `testTheRowIsBusyWhileTheRerouteWaits` |
| The three open findings closed (§5) | T7 | `testATimeoutWhileTheResendEnqueuesAppliesOnce`, `testARelaunchRerouteAndAnOutboxRetryApplyOnce`, `testAReroutedRefusalIsNotDismissedByAnotherEcho` |
| AOH-03 wording, docs (§6) | T8 | none (doc); `TestAOH03_NothingPrivateOrWorkbenchJournalled` unchanged |

Accepted limits with no test (ask #2941): the expiry window of §3.3, the gap-voided Run Now of §5, a second apply after a crash past the act once the phone has dropped the id.
