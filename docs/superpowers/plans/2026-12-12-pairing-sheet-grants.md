# Pairing Sheet Grants Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The pairing sheet shows every grant a phone will have after Link (read-only on the code step, live on the linked step), plus the phone's alerts, work alerts, last contact, model and app version; the last three are new hub facts also shown on each Settings → Mobile phone row.

**Architecture:** The Go hub stores three new per-device columns (`model`, `app_version`, `last_contact_at`) and reports them, with `work_alerts_off`, in `hub status --json`; the `sas` pairing line gains `typing_requested`. Desktop decodes the fields, extracts the phone row's grant grid into a shared view, and puts it in `MobilePairingSheet`.

**Tech Stack:** Go 1.26 (hub state SQLite, goose), SwiftUI macOS 14 (`WatchtowerDesktop`).

**Spec:** `docs/superpowers/specs/2026-12-12-pairing-sheet-grants-design.md` (approved, ask #2417). Mockup: `docs/design/mockups/pairing-sheet-grants/index.html`.

## Global Constraints

- Before Link the grant box is read-only; grants change only after Link, through the existing `hub allow` (D5).
- Copy, verbatim (mockup frames 1–2): box title "After Link, this phone"; row captions "Sees this Mac's board and sessions", "Chat" with "Ask the AI from the phone", "Typing into sessions", "Starting sessions", "Permission prompts" with "Approve commands, one at a time"; linked step title "Linked <name>", sub-line "It shows this Mac's board and sessions now.", box title "What <name> may do" (the grant rows there keep today's Settings copy); caption "You can allow the rest after Link, here or in Settings → Mobile."; request mark "The phone asks for it"; "Needs typing"; "Loading…"; "Work alerts: on (set on the phone)" / "Work alerts: off (set on the phone)"; "In touch <age> · <model> · Watchtower <version>".
- Device ids are compared case-insensitively everywhere (`COLLATE NOCASE` in SQL, `caseInsensitiveCompare` in Swift).
- New JSON keys are additive; Swift decodes them with `decodeIfPresent` (older hub = lines absent).
- No push state of our own: the Alerts line is today's `alertsLine` until #2837 replaces it.
- Public repo: no live ids, names or paths in tests or docs. Docs in English.
- Inner loop only per task (owner rule): Go tasks run no Swift, Swift tasks run no Go. The full CI set runs once, by the controller, before the umbrella merge.

## Review Focus

1. A phone re-linked while the Settings model has not read the phone list yet (sheet opened before the first `load()` finished): the box must show the new-phone column, never crash, and switch to stored grants only if the list arrives before `sas` — pinned by `testSASBeforePhonesLoadedShowsNewPhoneDefaults` (Task 3).
2. A `linked` line whose `device_id` differs only in case from the `hub status` row — pinned by `testLinkedRowMatchesIdCaseInsensitively` (Task 3).
3. A phone whose clock is ahead sends a `seen_at` in the future — `minTime(at, Clock())` already clamps it; the per-device path must keep using the clamped time — pinned by `TestDeviceRecordContactUsesClampedTime` (Task 1).
4. Two phones in touch in the same cycle, one unlinked meanwhile — one transaction, the unlinked row writes nothing, the other is saved — pinned by `TestSavePhoneContactsSkipsUnlinkedDevice` (Task 1).
5. "In touch" with only some parts known (model but no version, version but never in touch) — each part left out, separators correct — pinned by `testInTouchLineParts` (Task 2).

---

### Task 1: Go — hub device facts

**Files:**
- Create: `internal/hub/state/migrations/00021_device_facts.sql`
- Modify: `internal/hub/state/devices.go` (`Device` fields, scan), `internal/hub/state/link.go` (`LinkDevice`), new `internal/hub/state/contacts.go` (`SavePhoneContacts`)
- Modify: `internal/hub/link/hello.go` (`pendingDevice.appVersion`, `pendingColumns`, insert), `internal/hub/link/keybox.go` (pass `Model`, `AppVersion` to `LinkDevice`), `internal/hub/link/device_record.go:200` (UPDATE sets `model`, `app_version`)
- Modify: `internal/hub/actions/processor.go:57` (`Config.Contact`), `processor.go:636`, `device_record.go:68`, `order.go:336` (pass the device id)
- Modify: `internal/hub/runtime.go:180-184,379,664-672` (`noteContact`, per-device maps), `internal/hub/desktop_facts.go:162-180` (`savePhoneContact`)
- Modify (the `sas` path, end to end): `internal/hub/link/events.go:29` (`PairEvent.TypingRequested`), `internal/hub/link/hello.go:181` (the `EventSAS` emit sets it from the pending request's `typingRequested`; the hello result `out` carries it), `internal/hub/control.go:176-195,425` (control response field `TypingRequested bool \`json:"typing_requested,omitempty"\``, copied from the event), `cmd/hub_link.go:716-745` (`hubPairSAS.TypingRequested`, from the control answer `a`)
- Modify: `cmd/hub_link.go:41-74,415-430` (`hubPhoneJSON`, `hubPhone()`)
- Migration note: `pending_devices.app_version` is not named in the spec; it is required so the hello's version reaches `LinkDevice` (keybox reads the pending row), same as `model` today.
- Modify: `internal/hub/state/columns_test.go` (`sidecarColumns`)
- Test: `internal/hub/state/contacts_test.go`, `internal/hub/link/relink_facts_test.go`, `internal/hub/link/device_record_test.go`, `internal/hub/link` events test, `internal/hub/control_test.go`, `internal/hub/desktop_facts_test.go`, `cmd/hub_test.go`, `cmd/hub_status_relay_test.go`, `cmd/hub_link_test.go`

**Interfaces:**
- Produces (consumed by Task 2/3 through JSON only):
  - `hub status --json` / `hub phones --json` phone keys: `model` (string, omitted when empty), `app_version` (string, omitted when empty), `last_contact_at` (RFC 3339 UTC string, omitted when unknown), `work_alerts_off` (bool, always present).
  - `hub pair --json --stream` `sas` line key `typing_requested` (bool, always present).
- Produces (Go):
  - `state.Device` fields `Model, AppVersion string`, `LastContactAt time.Time` (zero = unknown).
  - `func (s *Store) SavePhoneContacts(hubWide time.Time, devices map[string]time.Time) error` — zero `hubWide` skips the `hub_meta` write; an empty map with zero `hubWide` opens no transaction.
  - `actions.Config.Contact func(device string, at time.Time)`.

- [ ] **Step 1: Write the failing state tests** in `internal/hub/state/contacts_test.go`:
  - `TestSavePhoneContactMatchesIdCaseInsensitively`: link device `"ABC-1"`, `SavePhoneContacts(time.Time{}, {"abc-1": t})`, read the device: `LastContactAt.Equal(t)`.
  - `TestSavePhoneContactsKeepsNewer`: store `t2`, then save `t1 < t2`: stored stays `t2` (`MAX`).
  - `TestSavePhoneContactsSkipsUnlinkedDevice`: devices `A` linked, `B` not: save `{A: t, B: t}` returns nil, `A` has `t`, no row for `B`.
  - `TestSavePhoneContactsOneTransaction`: hub-wide plus a device in one call; then with the store closed the call returns an error and `Meta(metaPhoneContactAt)` is unchanged on reopen.
  - `TestLinkDeviceStoresModelAndVersion`: `LinkDevice` with `Model: "iPhone 18 Pro"`, `AppVersion: "0.31.0"`; read back equal; `LastContactAt.IsZero()`.

- [ ] **Step 2: Run** `go test ./internal/hub/state -run 'SavePhoneContact|LinkDeviceStoresModel'` — expect FAIL (undefined `SavePhoneContacts`, fields).

- [ ] **Step 3: Migration and state.** `00021_device_facts.sql`: Up adds `devices.model TEXT`, `devices.app_version TEXT`, `devices.last_contact_at REAL`, `pending_devices.app_version TEXT` (the pending row must carry the hello's version to `LinkDevice`); Down drops them. `last_contact_at` is stored as Unix seconds (REAL). Add the fields to `Device` and its scan; `LinkDevice` inserts `model`, `app_version`, leaves `last_contact_at` NULL. `SavePhoneContacts` in one `s.write` transaction: `hub_meta` upsert of `metaPhoneContactAt` (RFC 3339, the key `SetMeta` uses today) when `hubWide` non-zero, then per device `UPDATE devices SET last_contact_at = MAX(COALESCE(last_contact_at, 0), ?) WHERE device_id = ? COLLATE NOCASE`. Add `devices.model`, `devices.app_version`, `pending_devices.app_version` to `sidecarColumns` as `classLabel`.

- [ ] **Step 4: Run** `go test ./internal/hub/state` — expect PASS (including `TestSwiftShapedFileMigrates` and the columns guard).

- [ ] **Step 5: Write the failing link tests.**
  - `internal/hub/link/relink_facts_test.go` `TestARelinkKeepsGrantsAndRefreshesFacts` (pattern: `TestChatGrant_SurvivesRelink`, `chat_grant_test.go:76`): link with model `"iPhone 17"`, version `"0.30.0"`; grant typing, permissions, start sessions; re-link with model `"iPhone 18 Pro"`, version `"0.31.0"`: grants all still true, model and version are the new ones.
  - In `device_record_test.go`: `TestDeviceRecordWritesModelAndVersion` (record with `Model`, `AppVersion` → columns set) and `TestDeviceRecordEmptyAppVersionKeepsStored` (record with empty `AppVersion` from an older phone → stored version kept; same rule for empty `Model`).

- [ ] **Step 6: Run** `go test ./internal/hub/link -run 'Relink|DeviceRecord'` — expect FAIL.

- [ ] **Step 7: Link writers.** `pendingDevice.appVersion` from `payload.AppVersion` in `hello.go:125`, add to `pendingColumns`, the insert, `scanPending`; `keybox.go` passes `Model`, `AppVersion` into the `state.Device` it links. `device_record.go:200`: `model = COALESCE(NULLIF(?, ''), model), app_version = COALESCE(NULLIF(?, ''), app_version)`.

- [ ] **Step 8: Run** `go test ./internal/hub/link` — expect PASS.

- [ ] **Step 9: Write the failing contact tests.**
  - `internal/hub/actions`: `TestDeviceRecordContactUsesClampedTime` — a record with `SeenAt` one hour after the fake clock: the `Contact` spy gets `(deviceID, clock now)`. Update existing `Config.Contact` spies to the new signature.
  - `internal/hub/desktop_facts_test.go`: `TestSavePhoneContactPerDevice` — `noteContact("A", t1)`, `noteContact("B", t2)`, `savePhoneContact()`: both rows have their time, `hub_meta` has `max(t1, t2)`; after closing the store, a second `savePhoneContact()` with no new contact logs nothing (it returned before any write: the "storing the last phone contact failed" line is absent from a captured `log` output). `TestSavePhoneContactRetriesAfterFailure` — first save fails (closed store / injected error), saved times unchanged; after the store recovers, the next cycle writes both.

- [ ] **Step 10: Run** `go test ./internal/hub/actions ./internal/hub -run 'Contact'` — expect FAIL.

- [ ] **Step 11: Runtime.** `Config.Contact` takes `(device string, at time.Time)`; callers pass `b.id.String()` / the record's device. `noteContact(device, at)` keeps `lastContact` as today and sets `contacts[upper(device)] = at` when newer. `savePhoneContact` collects devices with `contacts[d] > savedContacts[d]` plus `lastContact` if newer than `storedContact`; nothing → return; else `SavePhoneContacts`; on success move `storedContact` and `savedContacts` up; on error log `errClass(err)` and keep them. No lock held across the write.

- [ ] **Step 12: Run** `go test ./internal/hub/...` — expect PASS (`desktop_facts_test`, `away_watch_test` unchanged).

- [ ] **Step 13: Write the failing CLI tests.** `internal/hub/link`: `TestSASEventCarriesTypingRequested` — a hello with `TypingRequested: true` that waits for the owner emits `PairEvent{Kind: EventSAS, TypingRequested: true}`; false for a hello without it. `internal/hub/control_test.go`: the pair stream's sas answer for that event has `"typing_requested": true`. In `cmd/hub_test.go` extend one `hubPhonesByID` case: a device with model, version, last contact, `work_alerts_off = 1` → the JSON phone has `"model"`, `"app_version"`, `"last_contact_at"` (RFC 3339 UTC), `"work_alerts_off": true`; a bare device has none of the three string keys and `"work_alerts_off": false`. In `cmd/hub_link_test.go` the `sas` line case asserts `"typing_requested": true` for a hello with `TypingRequested`; update whole-line comparisons in `hub_link_test.go` / `hub_pair_tty_test.go`. `cmd/hub_status_relay_test.go` (reads phones from `hub status --json`): run it unchanged; it must still pass, since the keys are additive.

- [ ] **Step 14: Run** `go test ./internal/hub/link ./internal/hub -run 'SASEvent|Pair' && go test ./cmd -run 'Hub'` — expect FAIL; then implement the `sas` path listed under Files (event → control response → `hubPairSAS.TypingRequested`, `json:"typing_requested"`, always present on the line) and `hubPhoneJSON`/`hubPhone()` (`omitempty` on the three strings); run again — expect PASS.

- [ ] **Step 15: Lint and commit.** `make lint-diff` clean. Commit `feat(hub): per-phone model, app version and last contact (#2865)`.

### Task 2: Swift — phone status lines

**Depends on:** Task 1 (JSON key names only; tests feed JSON fixtures, no Go build).

**Files:**
- Modify: `WatchtowerDesktop/Sources/ViewModels/MobileHubCLI.swift:186-215` (`Phone` fields), `ViewModels/MobileSettingsModel.swift:40-62` (`PhoneRow`), `ViewModels/MobileSettingsModel+Indicators.swift` (new lines), `ViewModels/MobileSettingsModel+Copy.swift` (copy), `Views/Settings/MobileSettingsView.swift` (`MobilePhoneRow` shows the lines)
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`
- Test: `WatchtowerDesktop/Tests/.../MobileHubCLIDecodingTests.swift` (or the existing `MobileHubCLI*` test file), `MobileSettingsModelTests.swift`

**Interfaces:**
- Produces:
  - `MobileHubCLI.Phone`: `model: String?`, `appVersion: String?`, `lastContactAt: Date?`, `workAlertsOff: Bool?` (all `decodeIfPresent`; keys `model`, `app_version`, `last_contact_at`, `work_alerts_off`).
  - `MobileSettingsModel.PhoneRow`: `var workAlertsLine: HubLine?`, `var inTouchLine: HubLine?`, both appended to the existing `indicatorLines` (`MobileSettingsModel+Indicators.swift:120`) after `alertsLine`: `[mailboxLine, updatesLine, undeliveredLine, alertsLine, workAlertsLine, inTouchLine]`. They render where `indicatorLines` render today, above the grant grid (`MobileSettingsView.swift:318`), as mockup frame 3 draws; no second view, so Alerts appears once.
  - `PhoneRow.pairingLines: [HubLine]` — `[alertsLine, workAlertsLine, inTouchLine].compactMap { $0 }`, the three lines mockup frame 2 draws on the linked step (a fresh phone has no mailbox, updates or undelivered state to report).
  - `MobileSettingsModel.phoneRow(id: String) -> PhoneRow?` — case-insensitive lookup in the current `.phones` state (nil in any other state).

- [ ] **Step 1: Write the failing tests.**
  - `testDecodesDeviceFacts`: JSON with the four keys → fields set; `last_contact_at` `"2026-12-12T10:00:00Z"` decodes to that date.
  - `testDecodesOldHubWithoutFacts`: today's JSON fixture → all four nil, no throw.
  - `testWorkAlertsLine`: `workAlertsOff == true` → "Work alerts: off (set on the phone)"; `false` → "Work alerts: on (set on the phone)"; nil → no line.
  - `testInTouchLineParts`: with `now` fixed: all three → "In touch 5 min ago · iPhone 18 Pro · Watchtower 0.31.0"; only model → "iPhone 18 Pro"; only version and contact → "In touch 5 min ago · Watchtower 0.31.0"; none → nil. The age uses the model's existing relative-time formatter for the Settings rows (find it in `MobileSettingsModel+Copy.swift`; if none, `RelativeDateTimeFormatter` with `.abbreviated` style and the model's injected `now`).
  - `testIndicatorLinesOrderAndNoDuplicateAlerts`: a row with alerts, work alerts and contact → `indicatorLines` texts are alerts, work alerts, in touch, each once; `pairingLines` holds only those three even when the row also has a mailbox and undelivered line.
  - `testPhoneRowLookupIsCaseInsensitive`: `phoneRow(id: "abc-1")` finds the row `"ABC-1"`.

- [ ] **Step 2: Run** `make test-swift FILTER='MobileSettings|MobileHubCLI'` — expect FAIL.

- [ ] **Step 3: Implement** the fields, the two lines in `withIndicators` next to `alertsLine` (same `HubLine` style, secondary tone), the extended `indicatorLines`, and `phoneRow(id:)`. `MobilePhoneRow` needs no view change: it already renders `indicatorLines` above the grid.

- [ ] **Step 4: Run** `make test-swift FILTER='MobileSettings|MobileHubCLI'` — expect PASS.

- [ ] **Step 5: Design shots.** In `DesignShotCatalog.swift` add `mobilePhoneRowFacts` (640×H) and `mobilePhoneRowFacts-narrow` (320×H), a row with all three lines and a typing request. Run `make desktop-shots DESKTOP_SHOTS=<scratch dir>`; look at both widths light and dark; fix clipping before review.

- [ ] **Step 6: Lint and commit.** `make lint-swift` clean. Commit `feat(desktop): phone row shows work alerts and last contact (#2865)`.

### Task 3: Swift — grants on the pairing sheet

**Depends on:** Task 2.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Settings/MobilePhoneGrantsView.swift` (the grant grid and Chat switch moved out of `MobilePhoneRow`), `WatchtowerDesktop/Sources/Views/Settings/MobilePairingGrantsPreview.swift` (read-only box)
- Modify: `Views/Settings/MobileSettingsView.swift` (`MobilePhoneRow` uses `MobilePhoneGrantsView`), `Views/Settings/MobileLinkSheet.swift` (`MobilePairingSheet` sas and linked steps), `ViewModels/MobilePairingModel.swift` (`sas` carries `deviceID`, `typingRequested`; `linked` carries `deviceID`), `ViewModels/MobileSettingsModel.swift:500-515` (`linkPhone` hands the sheet a phone lookup; refresh on `linked`)
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`
- Test: new `WatchtowerDesktop/Tests/.../PairingSheetGrantsTests.swift`; `MobilePairingModelTests.swift`

**Interfaces:**
- Consumes: `MobileSettingsModel.phoneRow(id:)`, `PhoneRow.pairingLines` rendered by the existing `MobileIndicatorLines(lines:)` (Task 2); Task 1's `sas` keys `device_id`, `typing_requested`.
- Produces:
  - `MobilePairingModel.Step.sas(code: String, phone: String, deviceID: String, typingRequested: Bool)`, `.linked(phone: String, deviceID: String)` (existing associated values kept, new ones added).
  - `struct PairingGrantsPreview: Equatable { let chat, typing, startSessions, permissions: Bool; let typingRequested: Bool; let relink: Bool }` and `static func make(deviceID: String, typingRequested: Bool, stored: MobileSettingsModel.PhoneRow?) -> PairingGrantsPreview` — `stored == nil` → new phone (chat on, rest off); else the stored grants, `startSessions` shown off when typing is off.
  - `MobilePairingModel` init gains `phoneLookup: @escaping @MainActor (String) -> MobileSettingsModel.PhoneRow? = { _ in nil }` and `onLinked: @escaping @MainActor () async -> Void = {}` (the settings model's `load()`).

- [ ] **Step 1: Write the failing tests** in `PairingSheetGrantsTests`:
  - `testNewPhonePreview`: `make(deviceID: "X", typingRequested: true, stored: nil)` → chat true, typing/start/permissions false, `typingRequested` true, `relink` false.
  - `testRelinkShowsStoredGrants`: stored row typing true, permissions true, startSessionsGranted true, chat false → preview equal, `relink` true.
  - `testRelinkStartSessionsOffWithoutTyping`: stored typing false, startSessionsGranted true → `startSessions` false.
  - `testSASBeforePhonesLoadedShowsNewPhoneDefaults`: lookup returns nil (model still `.loading`) → new-phone preview.
  - `testSASLineDecodesTypingRequested`: a fake streamer emits a `sas` line with `device_id` and `typing_requested: true` → step `.sas(…, deviceID:, typingRequested: true)`.
  - `testLinkedRowMissingShowsLoading`: after `linked`, lookup nil → the sheet's linked state reports `grants == nil` ("Loading…"); `onLinked` was called once.
  - `testLinkedRowAppearsOnRefresh`: lookup returns nil then the row after `onLinked` → row shown.
  - `testLinkedRowMatchesIdCaseInsensitively`: `linked` id lower-case, row upper-case → found.
  - `testGrantFailureShowsInSheet`: on the linked step, Allow… through `MobilePhoneGrantsView` with a hub CLI fake that fails → the sheet shows the same `couldNotChange` error the Settings row shows (reuse the failing fake from `MobileSettingsModelTests`' grant-failure case).
  - In `MobilePairingModelTests`: `testFailedStepShowsNoGrantBox` — the stream ends after `sas` → step `.failed`, no preview.

- [ ] **Step 2: Run** `make test-swift FILTER='MobilePairing|PairingSheetGrants'` — expect FAIL.

- [ ] **Step 3: Implement.** Move the grant `Grid` and Chat switch from `MobilePhoneRow` into `MobilePhoneGrantsView(model:row:)` unchanged (same Allow… confirmation, Revoke, `couldNotChange` error); the row uses it. The sheet's sas step renders `PairingGrantsPreview` read-only under the code (rows: "Sees this Mac's board and sessions" Yes; Chat; Typing into sessions with the blue "The phone asks for it" when requested; Starting sessions with "Needs typing" when typing is off; Permission prompts), then the caption. The linked step calls `onLinked` once, then shows, under the title "What <name> may do", `MobilePhoneGrantsView` then `MobileIndicatorLines(lines: row.pairingLines)` for `phoneLookup(deviceID)` (mockup frame 2 order: grants, then lines), or "Loading…" while nil (it re-renders when the settings model's state changes, since both are `@Observable`). Done stays enabled throughout.

- [ ] **Step 4: Run** `make test-swift FILTER='MobilePairing|MobileSettings|PairingSheetGrants'` — expect PASS (`MobileSettingsChatToggleTests` included in the `MobileSettings` match).

- [ ] **Step 5: Design shots.** Add `mobilePairingSAS`, `mobilePairingSASRelink`, `mobilePairingLinked`, each with `-narrow`, sized to the sheet (380 wide; narrow 320). Run `make desktop-shots DESKTOP_SHOTS=<scratch dir>`, check light and dark against the mockup frames 1 and 2.

- [ ] **Step 6: Lint and commit.** `make lint-swift` clean. Commit `feat(desktop): pairing sheet shows the phone's grants (#2865)`.

### Task 4: Docs

**Depends on:** Tasks 1–3.

**Files:**
- Modify: the `docs/guide` page that covers linking a phone (grep `docs/guide` for "Link" / "Settings → Mobile"), `docs/features/go-hub.md` (migration 00021, `devices.model/app_version/last_contact_at`, `pending_devices.app_version`, `Config.Contact(device, at)`, `SavePhoneContacts`, `hub status` keys, `sas.typing_requested`), `docs/features/mobile-companion.md` (pairing sheet grants), `docs/features/README.md` (summary lines updated).

- [ ] **Step 1:** Write the guide paragraph (per `docs/guide/WRITING.md`): what the code step and the linked step show, that a re-linked phone keeps its grants, where the lines come from.
- [ ] **Step 2:** Update the feature notes and the README summaries.
- [ ] **Step 3: Run** `go test ./docs/guide` — expect PASS (8 KB page cap).
- [ ] **Step 4: Commit** `docs: pairing sheet grants and phone facts (#2865)`.
