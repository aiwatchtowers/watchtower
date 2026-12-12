# Pairing sheet shows what the phone may do — design

**Target:** #2865 (under #2). **Mockup:** [docs/design/mockups/pairing-sheet-grants/index.html](../../design/mockups/pairing-sheet-grants/index.html) (approved, ask #2415).

## Problem

What a linked iPhone may do on this Mac (type into sessions, start sessions, answer permission prompts, chat) is set only on the phone's row in Settings → Mobile, after linking. The pairing sheet (`MobilePairingSheet`) says "Link “iPhone A”?" and "Linked iPhone A" and nothing about access, so the owner links a phone without seeing what it gets. Three facts about a phone are not visible anywhere: when it was last in touch, its model and app version, and its own Work alerts switch.

## Decisions

- D1. The "connection screen" is the pairing sheet (QR and code), not Settings → Mobile. — ask #2414
- D2. The focus is the phone's permissions (grants). — ask #2414 ("меня больше пермишины парят")
- D3. Also show what is hidden today: push state, last contact, app version. — ask #2414
- D4. Mockup approved as drawn. — ask #2415
- D5. Before Link the list is read-only; grants change only after Link, through the existing `hub allow`. — ask #2415

## What changes

### 1. Code check step (`sas`): read-only "After Link, this phone"

Under the code, a box lists every grant and what it will be after Link:

| Line | New phone | Phone linked before (re-link) |
|---|---|---|
| Sees this Mac's board and sessions | Yes | Yes |
| Chat | On | The phone's stored `chat_allowed` |
| Typing into sessions | Off; blue "The phone asks for it" when the phone's hello asks | The stored `typing_allowed` |
| Starting sessions | Off ("Needs typing") | The stored `start_sessions_granted` (shown off when typing is off) |
| Permission prompts | Off | The stored `permissions_allowed` |

Why two columns: a re-link keeps the owner's earlier grants (`link/keybox.go` reads `typing_allowed`, `permissions_allowed`, `start_sessions_granted` from the old row; `state.LinkDevice` keeps `chat_allowed`). Showing "Off" for a phone that will come back with typing allowed would lie.

Data: the `sas` line already carries `device_id`. The sheet looks the id up in the phones `MobileSettingsModel` last read from `hub status --json` (case-insensitive, ids are stored uppercase). Not found means a new phone. The `sas` line gains one field, `typing_requested` (bool, from the pending request's `typingRequested`), so a new phone's typing request is shown. Permission-prompt requests come only with the device record after Link, so frame 1 never shows them.

### 2. Linked step: the same grants, live

After "Linked iPhone A" the sheet shows the phone's row controls, reused from Settings (`MobilePhoneRow`'s grant grid and Chat switch, extracted into a shared view): Allow… with its confirmation, Revoke, Chat. Below them the phone's status lines (section 3). The sheet re-reads `hub status --json` on `linked` and finds the row by the `linked` line's `device_id`. If the row is not there yet (the read raced the hub's commit, or the read failed), the box shows "Loading…" and retries on the model's next refresh; it never shows grants it has not read.

### 3. New status lines, sheet and Settings row

On the linked step and on every phone row in Settings → Mobile:

- **Alerts** — today's `alerts` outcome line (`MobileSettingsModel.alertsLine`, already on the row). The richer push health (#2837: notifications off on the iPhone, APNs refused) replaces it when that lands; this spec adds no push state of its own.
- **Work alerts: on/off (set on the phone)** — new field `work_alerts_off` in `hub status --json`, from `devices.work_alerts_off`. Read-only on the Mac.
- **In touch <age> · <model> · Watchtower <version>** — new fields `last_contact_at`, `model`, `app_version`. Each part is left out when unknown; the whole line is absent when all three are.

### 4. Hub: per-phone model, app version, last contact

Hub state migration `00021_device_facts.sql` adds to `devices`: `model TEXT`, `app_version TEXT`, `last_contact_at REAL` (all nullable, no default).

Writers:

| Column | Writer | When |
|---|---|---|
| `model`, `app_version` | `state.LinkDevice` (from the pending request: `hello.go` already keeps `model`; add `appVersion`) | link and re-link |
| `model`, `app_version` | `link` device-record apply (`device_record.go`'s `UPDATE devices`) | each device record the phone sends |
| `last_contact_at` | `hubRuntime.savePhoneContact` (daemon cycle) | at most one write per cycle |

`actions.Config.Contact` becomes `func(device string, at time.Time)`; the runtime keeps the hub-wide `lastContact` as today (keep-awake, away watch) plus a per-device map. `savePhoneContact` writes the map in its existing single write: `UPDATE devices SET last_contact_at = MAX(COALESCE(last_contact_at, 0), ?) WHERE device_id = ?` per changed device, in one transaction with the `hub_meta` write.

Race and winner:
- Link vs device record: both run in `BEGIN IMMEDIATE` transactions on the same row; the later commit wins. Both carry the phone's own values, so either result is correct.
- Re-link vs contact save: `LinkDevice` deletes and re-inserts the row, so `last_contact_at` restarts empty; a contact save after it writes the new time. `MAX` means an older in-memory time never lowers a newer stored one.
- Unlink vs contact save: the `UPDATE` matches no row and writes nothing.

## Failure modes and tests

| Failure | Behaviour | Test |
|---|---|---|
| Hub closes mid-pairing after `sas` | Unchanged: the sheet goes to `failed`; the read-only box goes with the step | existing `MobilePairingModelTests` stream-end case, plus one asserting no grant box on `failed` |
| `hub status` read fails on the linked step | Box shows "Loading…", retried on the next refresh; Done still works | `PairingSheetGrantsTests.testLinkedRowMissingShowsLoading` |
| Linked row arrives before status shows it | Same as above, then the row appears | `testLinkedRowAppearsOnRefresh` |
| Allow… fails | Existing `couldNotChange` error, shown in the sheet like on the row | reuse `MobileSettingsModelTests` grant-failure case on the shared view |
| Daemon restarts between contacts | Per-device times not yet saved are lost (at most one cycle); the stored ones stay | `TestSavePhoneContactPerDevice` (Go, hub package) |
| Re-link | Grants shown before Link match what the hub keeps | `PairingSheetGrantsTests.testRelinkShowsStoredGrants`; Go: new `link` test `TestARelinkKeepsGrantsAndRefreshesFacts` (typing/permissions/start-sessions kept, `model`/`app_version` rewritten), beside `TestChatGrant_SurvivesRelink` |
| Older hub without the new fields | Lines absent, nothing breaks (`decodeIfPresent`) | `MobileHubCLI` decoding test with the old JSON |
| Older phone with no `app_version` | Part left out | Go device-record test with empty `AppVersion` |

## Guard tests touched

- `internal/hub/state/columns_test.go` (`sidecarColumns`): fails until the new TEXT columns are classed — add `devices.model` and `devices.app_version` as `classLabel`. `last_contact_at` is REAL and not classed.
- `internal/hub/state/swift_file_test.go` (`TestSwiftShapedFileMigrates`): must still pass; the migration only adds nullable columns.
- `cmd/hub_test.go` (`hubPhonesByID`) and `cmd/hub_status_relay_test.go`: read `hub status --json` phones; new keys are additive — extend one case to assert them.
- `cmd/hub_link_test.go` / `cmd/hub_pair_tty_test.go`: the `sas` line gains `typing_requested`; tests comparing the whole line are updated to include it.
- `internal/hub/actions` processor tests calling `Config.Contact`: signature change, updated to take the device.
- `internal/hub/desktop_facts_test.go`, `away_watch_test.go`: hub-wide `phoneContact` unchanged; must still pass.
- Swift: `MobilePairingModelTests`, `MobileSettingsModelTests`, `MobileSettingsChatToggleTests` (row view extraction must keep their behaviour).
- No `docs/inventory` file covers the hub or pairing; Kit `hub_contract_cases.json` covers the link wire, which this does not change.

## Tasks

1. **Go: hub facts.** Migration 00021, writers in `LinkDevice`/device record/`savePhoneContact`, `Contact(device, at)`, `hub status --json` fields `model`, `app_version`, `last_contact_at`, `work_alerts_off`, `sas` line `typing_requested`; tests above. `go test ./internal/hub/... ./cmd -run 'Hub'`.
2. **Swift: status lines.** Decode the new fields in `MobileHubCLI`, add the Work alerts and "In touch" lines to the phone row; tests. Depends on: Task 1 (field names only).
3. **Swift: pairing sheet.** Extract the grant grid into a shared view, read-only box on `sas`, live box on `linked`; tests. Depends on: Task 2.
4. **Docs.** `docs/guide` Mobile page, `docs/features/go-hub.md` (new columns, `Contact` signature), `docs/features/README.md` summary line. Depends on: Tasks 1–3.

## Out of scope

- Setting grants before Link (D5).
- Push health itself (#2837).
- Showing these lines on the phone.
