# Notifications module — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One Go-owned catalog of every notification kind, a route per kind (Mac / iPhone), global rules (per-device pause, quiet hours, iPhone mode), stored in the database and edited from a new Mac rail item and the iPhone's Settings; any phone-capable kind reaches the iPhone.

**Architecture:** `internal/notify` holds the catalog, the pure rule `Resolve` and the store over three new tables; tower commands `notifications.*` read and write them. The hub gates its agent alerts and the chat answer with `Resolve` and honours `phone_mode` in all three away gates; Mac-detected kinds reach the phone through an outbox (`notification_events`) read by a second input of the existing `ask_alert` source. The Mac gates every post with a Swift port of the rule (`NotificationRule`) over a snapshot of the tables; the phone reads the settings from a new one-record slice and writes through a new hub action kind.

**Tech Stack:** Go 1.26 (`database/sql`, goose, SQLCipher), the tower interface generator, SwiftUI (macOS 14) + GRDB + DesignKit, `WatchtowerKit` (`WatchtowerSync`, `WatchtowerKit`), the iPhone app (iOS 17).

**Spec:** `docs/superpowers/specs/2026-12-20-notifications-module-design.md` (approved, ask #1324). **Layout:** `docs/design/mockups/notifications/README.md` (approved, ask #1321).

**Board:** #1327. **Umbrella:** `feature/notifications-module`. Each task runs in its own worktree and branch off the umbrella and is merged into it locally; one pull request, umbrella → `main`.

## Deviations from spec

Code reality forces these; each keeps the spec's decision and changes only the mechanism.

1. **Rail position.** `SidebarDestination.toolItems` is `[.connections, .usage, .mcpServer]`; Workbench lives in `rootItems`. The bell goes **last in `toolItems`**, after MCP Server — where the approved mockup draws it.
2. **The phone reads and writes through the hub, not by calling tower commands.** The phone has no generic tower call. It reads a new slice kind **`notification_settings`** (one record, `notification_settings-tower`, payload = the `notifications.get` result, built by the hub through `Tower.Call`) and writes through a new hub action kind **`notifications_act`** (`{command, params}`, the `watchman_act` pattern), which lists `notifications.set_route`, `notifications.set_category` and `notifications.set_settings`. `notifications.reset` is not listed (the phone has no Reset); the tower still checks the grant for a hub caller.
3. **The Mac store refreshes on the tower watch, not on GRDB observation.** Every write goes through the daemon (another process), and GRDB's `ValueObservation` never sees a cross-process write (add-desktop-feature gotcha). `NotificationRoutesStore` reads the tables with GRDB, re-reads on each `notifications.watch` changed event and on a 60 s backstop.
4. **`linked_phones` comes from the hub's sidecar.** The tower process has no phone table. `notify.PhoneCounter` (late-bound) is set by the hub while it runs; it reads 0 when the hub is off. The Mac's store refreshes the count with `notifications.get` on start and on its 60 s backstop; the count is used **for the screen caption only**. Emitting does not depend on the count (deviation 12).
5. **`Kind` gains `HubNative bool`** (true for `agent.ask`, `agent.permission`, `agent.session_stopped`, `agent.session_failed`, `agent.chat_answer`). `notifications.emit` refuses a hub-native kind and the Mac never emits one, so a hub-pushed kind is never pushed twice.
6. **`notifications.set_settings` gains `mark_imported` (socket only)**, the import's last write of `imported_at`. A hub caller may set only `paused_mac`, `paused_phone`, `quiet_*` and `phone_mode` (the phone's "global rules"); `reminder_minutes` and `mark_imported` from the hub are refused.
7. **Watermark by `(created_at, key)`, not rowid.** `notification_events` is pruned to 7 days, so SQLite can reuse rowids after a full prune; the hub keeps `created_at` + key in hub meta.
8. **Under MobileSync `workbench_only`** the notice input publishes only kinds of category `agents` (others carry company data: meeting titles, briefings). The `notification_settings` slice is published under both modes. Visible to the user (approved with the plan, ask #1328): under `workbench_only`, `notifications.get` reports `phone_limited_to_agents: true`. The Mac screen (Task 11) and the iPhone screen (Task 13) show the iPhone control of every non-`agents` kind disabled, with the caption "Your organization limits iPhone notifications to agent alerts."
9. **`DeliveredAlertCleaner` removes a delivered `ntc-` notice by age** (7 days, `WorkAlertLifetime`): the replica snapshot it reads holds no alert records, and the hub publishes a notice for exactly that lifetime.
10. **Before the import has run** (`imported_at` null), the Mac gate evaluates with the routes and pause the old `UserDefaults` keys imply (the same mapping the import writes), so the launch window before the import lands neither drops nor adds a notification.
11. **Phone deeplinks map to the phone's tabs.** The iPhone has no Home or Automations tab, so `tab:home`, empty and unknown deeplinks open **Inbox**, its first tab, and `tab:automations` opens **Workbench**, where automation runs appear on the phone. `tab:calendar` opens Calendar and `tab:inbox` opens Inbox.
12. **No `linked_phones` gate on emit.** The spec's "emit only while `linked_phones > 0`" kept the outbox small. `emit`'s own 7-day prune already bounds it, and the Mac's count can be up to 60 s stale after a phone links or the hub starts, which would drop notices silently. So the Mac emits every phone-capable, non-hub-native notice it detects and leaves the phone decision to the hub (deviation 13). The emit-failure caption shows only while `linked_phones > 0`, so a user with no iPhone never sees it.
13. **One emit per notice, at detection, with one key; the hub alone decides for the phone.** Every phone-capable, non-hub-native notice is emitted once, when the Mac first detects it, whatever the routes say. A center that holds while the Mac is paused (`DigestWatcher`, `MeetingReminderCenter`, `UpdateService`, `PlanUsageCenter`, `AccountPurgeCenter`) does the same and keeps holding for the Mac exactly as today, so the Mac shows the backlog after the pause ends.
    - **The key.** The emit key is always the notification's `request.identifier`, the same one `post` would use later. Centers build their request at detection; re-detection on each poll and the later `post` after a pause both repeat that key, and `INSERT OR IGNORE` makes them no-ops. The row's `created_at` is the first detection.
    - **The decision.** The hub's notice input applies `Resolve(kind, phone, now)`, the away rule and the 5-minute freshness at the row's first sight. A refused row is passed by the watermark and never pushed ("suppressed means dropped"). So a notice detected during quiet hours or an iPhone pause never arrives late, and the Mac no longer evaluates the phone decision at all.

## Global Constraints

- Defaults reproduce today's behaviour: iPhone on only for `agent.ask`, `agent.permission`, `agent.session_stopped`, `agent.session_failed`, `agent.chat_answer`; Mac on for every Mac-capable kind; `LockedMac` = `meeting.still_recording`, `account.purge`.
- Categories, in order: `agents`, `meetings`, `briefing`, `automations`, `targets`, `account`; titles "Agents & Workbench", "Meetings", "Briefing & Decisions", "Automations", "Targets", "Account & System".
- Settings defaults: `paused_mac 0`, `paused_phone 0`, `quiet_enabled 0`, `quiet_start_min 1320`, `quiet_end_min 480`, `phone_mode 'away'`, `reminder_minutes 5` (0…60).
- `Resolve` order: pause → capability → locked (Mac) → route → quiet → ok. Reasons `paused`, `route_off`, `quiet`, `not_capable`, `ok`. Window `[start, end)`, wraps when `start > end`, empty when `start == end`. Quiet hours use the Mac's local time.
- The away rule is not in `Resolve`. `phone_mode = 'always'` skips the slice's `awaySince`, the 30-minute departure window and the pusher's `owner_back` re-check; a switch flip is not retroactive. The 20 s stop hold, the 5-minute push freshness and the 7-day alert lifetime stay.
- Suppressed means dropped: an alert or notice `Resolve` refuses when it would push is never pushed later.
- The test notification ignores every rule.
- A phone's `set_*` needs the `permissions` grant; reads are open. Phone writes only `device: phone` and the global rules.
- `notifications.emit` is the signed Desktop's only (`Origin.Desktop` on the socket; review fix of PR #1280, with field caps), `INSERT OR IGNORE` on `key`, and prunes rows older than 7 days in the same transaction. The Mac emits every phone-capable, non-hub-native notice once at detection, key = `request.identifier` (deviation 13; no `linked_phones` check, the 7-day prune bounds the table); a failed emit is not retried, is logged as a code and sets `UserDefaults` `notifications.lastEmitFailureAt`, which a successful emit clears.
- Write transactions are one short `BEGIN IMMEDIATE` (`Ctx.Write`): no network or render inside.
- The repository is public: fixtures use `acme`, `example.com`, "colleague A". No live data.
- UI strings are English and exact as written in this plan (from the spec and the layout).
- JSON fields added to shipped payloads are `omitempty` in Go and `decodeIfPresent` in Swift; the Kit's `WorkAlertPayload.Event` gains `notice` only.
- A migration number is claimed when its task starts (next free at plan time: `00250`; renumbered to `00252` + `00253` when main took 250 and 251). Follow `.claude/skills/add-migration`.
- Inventory: new `docs/inventory/notifications.md` (NOTIFY-01…04). Existing entries untouched; PROJ-11 (session notices only while the app is inactive) stays on top of the gate.
- Each task runs only its inner loop: `go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=…`, `make interface-test FILTER=…`, `make lint-diff`. Never `go test ./...` per task. The full gate (CLAUDE.md "Build & Test") runs once per phase and before the umbrella PR.
- Swift views use DesignKit and `docs/design/desktop-style-guide.md`; Swift conventions: `docs/review/review-rules.md` "Swift / Desktop conventions".

## Review Focus

1. **Upgrade with the old Pause on** — the phone keeps getting agent pushes (only `paused_mac` imported), and the Mac stays silent from the first launch, before and after the import. Tests: Task 1 vector `paused_mac_alone_phone_ok`; Task 9 `testGateHonoursOldKeysBeforeImport`; Task 10 `testNotify03_…`.
2. **A notice emitted while the owner sits at the Mac in `away` mode** is dropped, not pushed when they leave an hour later (watermark passes it). Test: Task 5 `TestNoticeInput_AtTheMacIsDroppedNotHeld`.
3. **Outbox fully pruned, then a new emit** — the hub still sees it (no rowid reuse below the watermark). Test: Task 5 `TestNoticeInput_WatermarkSurvivesFullPrune`.
4. **Switching to `always` with asks already open** pushes none of them; a new one pushes at once. Test: Task 4 `TestWorkAlert_AlwaysModeIsNotRetroactive`.
5. **The Mac's routes store unreadable at launch** (daemon not up, read fails) — every Mac notification still posts with catalog defaults, one log line. Test: Task 8 `testUnreadableStoreFailsOpenAndLogsOnce`.

---

## File map

| Area | Create | Modify |
|---|---|---|
| Go catalog/rule/store/commands | `internal/notify/{catalog,resolve,store,commands,phones}.go` + tests, `internal/notify/testdata/{resolve_vectors,catalog}.json` | — |
| Schema | `internal/db/migrations/00252_notifications.sql` | `internal/db/schema.sql`, `internal/db/db_test.go`, `internal/db/testdata/*.golden`, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` |
| Tower | `internal/tower/api/notifications.go`, `internal/tower/api/testdata/Notifications*.json` | `internal/tower/commands/commands.go`, `cmd/sync.go`, generated Swift + `internal/tower/interface_version.go` |
| Hub | `internal/hub/notify_rule.go`, `internal/hub/slices/sources/notice_input.go`, `internal/hub/slices/sources/notification_settings.go`, `internal/hub/actions/handlers/notifications_act.go` | `work_alert.go`, `registry.go`, `chat_turn_watch.go`, `alerts_wiring.go`, `wiring.go`, `slices/kinds.go`, `secure/record.go`, `state/workalerts.go`, `actions/handlers/{deps,nudge}.go` |
| Kit | `WatchtowerKit/Sources/WatchtowerKit/Models/{NotificationSettingsModel,NotificationSettingsReader}.swift` | `AlertOpener.swift`, `WorkAlertContent.swift`, `SliceRecord.swift`, `ActionRequestPayload.swift`, `ActionEffectKinds.swift` |
| Mac core | `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/{NotificationKind,NotificationRule,NotificationRoutesStore,LegacyNotificationImport}.swift` | `NotificationPreferences.swift` (kept for the import only) |
| Mac app | `Sources/Views/Notifications/NotificationsView*.swift`, `Sources/ViewModels/NotificationsViewModel.swift`, `Sources/DesignKit/ToggleChip.swift` | `NotificationService.swift`, the centers, `SidebarDestination.swift`, `Navigation.swift`, `AppState.swift`, `NotificationSettings.swift`, `MeetingReminderCenter.swift` |
| iPhone | `WatchtowerMobile/Sources/Features/Settings/{NotificationsSettingsView,NotificationsCategoryView}.swift` | `NotificationRouter.swift`, `SharedAlertPoster.swift`, `SettingsView.swift`, `AlertSubscriptionRegistrar.swift` (`WorkAlertsCopy`) |
| Docs | `docs/features/notifications.md`, `docs/inventory/notifications.md`, `docs/guide/features/notifications.md` | `CLAUDE.md`, `docs/features/README.md`, `docs/features/mobile-companion.md`, `docs/inventory/README.md`, `docs/guide/reference/settings.md`, `docs/guide/features/iphone-alerts.md`, `docs/guide/README.md` |

---

### Task 1: Catalog, `Resolve` and the shared vectors

**Depends on:** none

**Files:**
- Create: `internal/notify/catalog.go`, `internal/notify/resolve.go`, `internal/notify/catalog_test.go`, `internal/notify/resolve_test.go`, `internal/notify/testdata/resolve_vectors.json`, `internal/notify/testdata/catalog.json`

**Interfaces:**
- Produces:
  - `type Device string` with `DeviceMac Device = "mac"`, `DevicePhone Device = "phone"`.
  - `type Category struct{ ID, Title string }`; `func Categories() []Category` (order above).
  - `type Kind struct{ ID, Category, Title, Caption string; MacCapable, PhoneCapable, DefaultMac, DefaultPhone, LockedMac, HubNative bool }`; `func Kinds() []Kind` (spec table order); `func Lookup(id string) (Kind, bool)`; `func (k Kind) Capable(d Device) bool`; `func (k Kind) Default(d Device) bool`.
  - `type Settings struct{ PausedMac, PausedPhone, QuietEnabled bool; QuietStartMin, QuietEndMin int; PhoneMode string; ReminderMinutes int; ImportedAt *time.Time }`; `func DefaultSettings() Settings`; `const PhoneModeAway = "away"`, `PhoneModeAlways = "always"`.
  - `type Route struct{ Mac, Phone bool }`; routes are `map[string]Route` (overrides only).
  - `type Reason string` with `ReasonOK`, `ReasonPaused`, `ReasonRouteOff`, `ReasonQuiet`, `ReasonNotCapable` (values `ok`, `paused`, `route_off`, `quiet`, `not_capable`).
  - `type Decision struct{ Deliver bool; Reason Reason }`.
  - `func Resolve(kindID string, d Device, now time.Time, s Settings, routes map[string]Route) Decision` — `now` read in its own location (`now.Hour()*60 + now.Minute()`).
  - `func Effective(k Kind, routes map[string]Route) Route` — override when present, else defaults; an incapable column is always false.
  - `func InQuiet(minute, start, end int) bool`.

- [ ] **Step 1: Write the vectors file.** `internal/notify/testdata/resolve_vectors.json`, shape:

```json
{"cases":[{"name":"locked_mac_quiet","kind":"meeting.still_recording","device":"mac","now":"23:30",
  "settings":{"quiet_enabled":true},"routes":[{"kind_id":"meeting.still_recording","mac":false,"phone":false}],
  "want":{"deliver":true,"reason":"ok"}}]}
```

Omitted settings fields take `DefaultSettings()`. At least 32 cases, named: `default_agent_ask_mac`, `default_agent_ask_phone`, `default_briefing_phone_off` (`route_off`), `paused_mac_silences_mac`, `paused_mac_alone_phone_ok`, `paused_phone_alone_mac_ok`, `paused_phone_silences_phone`, `locked_mac_paused` (`paused`), `locked_mac_route_off` (`ok`), `locked_mac_quiet` (`ok`), `locked_phone_follows_route` (`account.purge` phone default → `route_off`), `chat_answer_on_mac` (`not_capable`), `call_audio_on_phone` (`not_capable`), `unknown_kind` (`not_capable`), `unknown_kind_paused` (`paused`), `unknown_route_row_ignored` (route for `x.gone` changes nothing), `route_off_mac`, `route_on_phone_override` (`briefing.ready` phone on → `ok`), `route_off_with_quiet` (`route_off` wins), `quiet_inside_wrap_23_30`, `quiet_inside_wrap_00_00`, `quiet_inside_wrap_07_59`, `quiet_end_exclusive_08_00` (`ok`), `quiet_start_inclusive_22_00` (`quiet`), `quiet_before_start_21_59` (`ok`), `quiet_non_wrap_inside` (start 60, end 120, now 01:30), `quiet_non_wrap_end_exclusive` (02:00 → `ok`), `quiet_empty_window` (start = end = 600, now 10:00 → `ok`), `quiet_off_ignores_window`, `quiet_boundary_minute_0`, `quiet_boundary_minute_1439`, `quiet_applies_to_phone`.

- [ ] **Step 2: Write the failing tests** in `resolve_test.go` and `catalog_test.go`:
  - `TestNotify04_ResolveMatchesEveryVector`: loads the file, `len(cases) >= 30`, every case's `Resolve` equals `want`; `now` "HH:MM" parsed into a `time.Date(2026,1,15,h,m,0,0,time.Local)`.
  - `TestNotify01_DevicePauseSilencesEveryKind`: for every `Kinds()` entry and each device, `paused_<device>` gives `{false, paused}`; `paused_mac` alone leaves every phone-default kind `{true, ok}` on the phone.
  - `TestNotify02_LockedKindPostsOnMacWhateverRouteOrQuiet`: for `meeting.still_recording` and `account.purge`, Mac route off + quiet hours covering `now` → `{true, ok}`.
  - `TestNotify03_DefaultsMatchPreModuleBehaviour`: the set of kinds with `DefaultPhone` is exactly the five hub kinds above; every `MacCapable` kind has `DefaultMac`; `LockedMac` set is exactly the two; `HubNative` set is exactly the five.
  - `TestCatalog_Table`: `len(Kinds()) == 22`, IDs unique, each `Category` is a `Categories()` ID, `MacCapable`/`PhoneCapable` per the spec table (`agent.chat_answer` phone only; `meeting.call_audio_silent`, `targets.extract`, `account.update`, `account.phone_typing`, `account.board_config` Mac only).
  - `TestCatalog_Golden`: `catalog.json` equals the marshalled `{"categories":…,"kinds":…}`; `-update` rewrites it (Swift parity reads it in Task 8).

- [ ] **Step 3: Run** `go test ./internal/notify` — Expected: FAIL (package has no code).

- [ ] **Step 4: Implement** `catalog.go` and `resolve.go`. Titles (exact): `agent.ask` "Agent asks a question or opens an ask", `agent.permission` "Permission needed", `agent.session_stopped` "Session stopped or finished", `agent.session_failed` "Session failed", `agent.target_done` "Target done", `agent.action_approval` "Action awaits approval", `agent.chat_answer` "Chat answer ready", `meeting.reminder` "Meeting reminder", `meeting.still_recording` "Meeting ended — still recording", `meeting.call_audio_silent` "Call audio silent", `meeting.transcript` "Transcript ready / failed", `meeting.voices_to_label` "Voices to label", `briefing.ready` "Briefing ready", `briefing.decision` "New decision", `automation.run` "Run finished", `automation.disabled` "Automation turned off", `targets.extract` "Extraction ready or failed", `account.plan_limit` "Plan limits", `account.purge` "Data removal after revoked access", `account.update` "Update available", `account.phone_typing` "A phone asks to type on this Mac", `account.board_config` "Jira board settings changed". Captions: `agent.session_stopped` "Stopped, finished, a goal reached or a check-in.", `meeting.call_audio_silent` "Withdrawn when the call's audio comes back.", `meeting.voices_to_label` "Also needs Voice recognition in Settings → Meetings."; every other caption "".

- [ ] **Step 5: Run** `go test ./internal/notify -run TestCatalog_Golden -update && go test ./internal/notify` — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 6: Commit** `feat(notify): notification catalog and the Resolve rule with shared vectors`.

---

### Task 2: Migration and the Go store

**Depends on:** Task 1

**Files:**
- Create: `internal/db/migrations/00252_notifications.sql` (claim the number at start), `internal/notify/store.go`, `internal/notify/store_test.go`
- Modify: `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), `internal/db/testdata/*.golden`, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`

**Interfaces:**
- Consumes: Task 1 types.
- Produces (all take `db.Querier`, so a `*sql.Tx` from `Ctx.Write` or a read handle works):
  - `func Load(ctx context.Context, q db.Querier) (Settings, map[string]Route, error)` — a missing settings row reads `DefaultSettings()`; unknown route rows are returned (and ignored by `Resolve`).
  - `func SetRoute(ctx context.Context, q db.Querier, kindID string, d Device, on bool, now time.Time) error` — upsert from `Effective`, other column unchanged.
  - `func SetCategory(ctx context.Context, q db.Querier, category string, d Device, on bool, now time.Time) error` — every capable kind of the category, skipping `LockedMac` on the Mac.
  - `type SettingsPatch struct{ PausedMac, PausedPhone, QuietEnabled *bool; QuietStartMin, QuietEndMin *int; PhoneMode *string; ReminderMinutes *int; MarkImported bool }`; `func ApplySettings(ctx context.Context, q db.Querier, p SettingsPatch, now time.Time) error` — inserts row `id = 1` if missing; `MarkImported` sets `imported_at`.
  - `func ValidatePatch(cur Settings, p SettingsPatch) error` — `ErrQuietEmpty` when the result has `start == end` with quiet on or a quiet field in the patch; `ErrOutOfRange{Field string}` for minutes outside 0…1439, reminder outside 0…60, a mode not `away`/`always`.
  - `func Reset(ctx context.Context, q db.Querier) error` — deletes every route row.
  - `type Event struct{ Key, KindID, Title, Body, Deeplink string; CreatedAt time.Time }`; `func Emit(ctx context.Context, q db.Querier, e Event, now time.Time) error` — `INSERT OR IGNORE`, then `DELETE … WHERE created_at < now-7d`; `created_at` written as `now.UTC().Format("2006-01-02T15:04:05.000Z")` (`EventTimeLayout`).
  - `func EventsAfter(ctx context.Context, q db.Querier, afterAt time.Time, afterKey string, limit int) ([]Event, error)` — ordered by `(created_at, key)`, strictly after.
  - `const OutboxRetention = 7 * 24 * time.Hour`.

- [ ] **Step 1: Write the migration** with the spec's three `CREATE TABLE` statements verbatim and `CREATE INDEX idx_notification_events_created ON notification_events(created_at, key)`; Down drops all three. No seeded row (absent row = defaults). Mirror into `schema.sql`; add the three tables to `TestAllTablesExist`.

- [ ] **Step 2: Write the failing store tests** (`store_test.go`, file DB via the package's usual `db.Open(t.TempDir()…)`):
  - `TestLoad_EmptyIsDefaults`: no rows → `DefaultSettings()`, empty routes.
  - `TestSetRoute_KeepsOtherColumn`: `SetRoute(briefing.ready, phone, true)` → row `{mac:1, phone:1}`; then `SetRoute(briefing.ready, mac, false)` → `{0,1}`.
  - `TestSetCategory_SkipsLockedAndIncapable`: `SetCategory(meetings, mac, false)` writes no row for `meeting.still_recording`; `SetCategory(agents, phone, true)` leaves `agent.chat_answer` mac false.
  - `TestUnknownRouteRowIsKept`: insert `x.gone`; `SetCategory`, `Load`, `SetRoute` leave it in the table.
  - `TestValidatePatch`: equal start/end with quiet on → `ErrQuietEmpty`; 1440 → `ErrOutOfRange{"quiet_start_min"}`; 61 reminder → out of range; `"never"` mode → out of range.
  - `TestEmit_IdempotentAndPrunes`: two emits of key `k1` → one row; a row 8 days old is gone after the next emit.
  - `TestEventsAfter_OrderAndStrictness`: same `created_at`, keys `a`,`b` → after `(t,"a")` returns only `b`.
  - `TestConcurrentSetRouteIsConsistent`: two goroutines `SetRoute` the same kind through `d.WithTx` — the row ends as one of the two writes with the other column intact, no error.

- [ ] **Step 3: Run** `go test ./internal/notify` — Expected: FAIL (functions undefined).

- [ ] **Step 4: Implement** `store.go`.

- [ ] **Step 5: Regenerate and verify.**
  Run: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update && go test ./internal/db/ -run 'TestMigrationIdempotent|TestAllTablesExist|TestSchemaGolden|TestDesktopTestSchema' && go test ./internal/notify`
  Expected: PASS. `make lint-diff` clean.

- [ ] **Step 6: Commit** `feat(db): notification routes, settings and outbox tables` (migration, schema, goldens, Swift test schema, store).

---

### Task 3: Tower commands and the generated interface

**Depends on:** Task 2

**Files:**
- Create: `internal/tower/api/notifications.go`, `internal/notify/commands.go`, `internal/notify/phones.go`, `internal/notify/commands_test.go`, `internal/tower/api/testdata/Notifications*.json` (one per new type with fields)
- Modify: `internal/tower/commands/commands.go`, `cmd/sync.go` (`commands.Deps` wiring), generated `WatchtowerInterface/…/Generated/*`, `internal/tower/interface_version.go`

**Interfaces:**
- Consumes: Task 2 store.
- Produces (`internal/tower/api/notifications.go`):
  - `NotificationsGetRequest struct{}`; `NotificationsState{ Categories []NotificationCategory "categories"; Kinds []NotificationKindState "kinds"; Settings NotificationSettings "settings"; LinkedPhones int "linked_phones"; PhoneLimitedToAgents bool "phone_limited_to_agents" }` (true under MobileSync `workbench_only`, from a late-bound `notify.PhoneScope` the hub sets; false when the hub is off). Test `TestGet_PhoneLimitedToAgentsUnderWorkbenchOnly`.
  - `NotificationCategory{ID "id", Title "title"}`; `NotificationKindState{ID, Category, Title, Caption string; MacCapable, PhoneCapable, LockedMac, HubNative, DefaultMac, DefaultPhone, Mac, Phone bool}` (snake_case tags; `Mac`/`Phone` are the effective route).
  - `NotificationSettings{PausedMac "paused_mac", PausedPhone, QuietEnabled bool; QuietStartMin, QuietEndMin int; PhoneMode string; ReminderMinutes int; ImportedAt *string "imported_at,omitempty"}`.
  - `NotificationsSetRouteRequest{WriteParams; KindID "kind_id"; Device "device"; On "on"}`, `NotificationsSetCategoryRequest{WriteParams; Category; Device; On}`, `NotificationsSetSettingsRequest{WriteParams; PausedMac, PausedPhone, QuietEnabled *bool; QuietStartMin, QuietEndMin *int; PhoneMode *string; ReminderMinutes *int; MarkImported bool "mark_imported,omitempty"}` (pointers `omitempty`), `NotificationsResetRequest{WriteParams}`, `NotificationsEmitRequest{WriteParams; Key, KindID, Title, Body, Deeplink string}`.
  - Every write answers `NotificationsWriteResult{State NotificationsState "state"}`; `notifications.watch` answers `WatchResponse`.
- Produces (`internal/notify`):
  - `func RegisterCommands(r *tower.Registry, linkedPhones func() int)`.
  - `type PhoneCounter struct{ … }` (an `atomic.Pointer[func() (int, error)]`); `func (p *PhoneCounter) Set(fn func() (int, error))`; `func (p *PhoneCounter) Count() int` (unset or error → 0, error logged once).
  - `type PhoneScope struct{ … }` (an `atomic.Bool`); `func (p *PhoneScope) Set(limitedToAgents bool)`; `func (p *PhoneScope) LimitedToAgents() bool` (unset → false). `notifications.get` fills `phone_limited_to_agents` from it.
  - `func State(ctx context.Context, q db.Querier, linkedPhones int) (api.NotificationsState, error)`.
  - `const permissionsGrant = "permissions"`; `var ChangeTables = []string{"notification_routes", "notification_settings"}`.
- `commands.Deps` gains `LinkedPhones func() int` (nil = 0); `RegisterAll` calls `notify.RegisterCommands(r, d.LinkedPhones)`. `cmd/sync.go` builds one `notify.PhoneCounter` before `newDaemonTower` and passes `counter.Count` here; Task 6 hands the same counter to the hub.

Specs: `notifications.get` `{Read: true, ChangeTables}`; `notifications.watch` `{Watch: true, ChangeTables}`; `set_route`, `set_category`, `set_settings`, `reset` `{Idempotent: true, Grant: "permissions", ChangeTables}`; `emit` `{Idempotent: true, ChangeTables: ["notification_events"]}`.

Refusals (exact sentences):
- hub caller without `permissions`: `not_permitted`, "Couldn't change the notification settings: this iPhone is not allowed to change them."
- hub `set_route`/`set_category` with `device: mac`: `not_permitted`, "Couldn't change this notification: Mac delivery is set on the Mac."
- hub `set_settings` with `reminder_minutes` or `mark_imported`: `not_permitted`, "Couldn't change the notification settings: this one is set on the Mac."
- locked Mac route: `unsupported`, "Couldn't change this notification: it is always on for the Mac."
- device the kind can't use, or unknown kind/category/device: `unsupported`, "Couldn't change this notification: it can't go to that device."
- `ErrQuietEmpty`: `unsupported`, "Couldn't save quiet hours: the start and end are the same."
- `ErrOutOfRange`: `unsupported`, "Couldn't save the notification settings: <field> is out of range."
- `emit` with `Origin.Transport != "socket"`: `not_permitted`, "Couldn't send this notice: only Watchtower on the Mac sends notices."
- `emit` of an unknown, non-phone-capable or hub-native kind, or an empty key: `unsupported`, "Couldn't send this notice: <kind_id> can't be sent to the iPhone."

- [ ] **Step 1: Write the failing tests** (`commands_test.go`, a `tower.New` over a temp DB as `internal/watchmanact/settings_commands_test.go` does):
  - `TestGet_ReturnsCatalogEffectiveRoutesSettingsAndPhones`: 6 categories, 22 kinds, `briefing.ready` `{mac:true, phone:false}`, `linked_phones` from the injected func (2).
  - `TestSetRoute_FromPhoneNeedsGrant`, `TestSetRoute_FromPhoneMacDeviceRefused`, `TestSetRoute_LockedMacRefused`, `TestSetRoute_IncapableRefused` — codes and sentences above.
  - `TestSetSettings_PhoneMayNotSetReminderOrImport`, `TestSetSettings_QuietEmptyRefused`, `TestSetSettings_PartialKeepsOthers` (set only `phone_mode: "always"`; `quiet_start_min` stays 1320).
  - `TestSetCategory_OneTransaction` (an injected failure after the first kind leaves no row).
  - `TestReset_KeepsSettings`.
  - `TestEmit_SocketOnlyIdempotentAndRefusesHubNative`: hub origin refused; two socket emits of one key → one row; `agent.ask` and `meeting.call_audio_silent` refused.
  - `TestWrites_ReportChangedTables`: a write calls `Options.Changed` with `ChangeTables` after commit, not on a refusal.

- [ ] **Step 2: Run** `go test ./internal/notify -run 'TestGet|TestSet|TestReset|TestEmit|TestWrites'` — Expected: FAIL.

- [ ] **Step 3: Implement** the api types, the handlers (origin check like `watchmanact.ownerAllowed`: hub callers by their grant, socket callers only as the signed Desktop, `Origin.Desktop` — review fix of PR #1280), `PhoneCounter`, the registration and `Deps`. Add one golden JSON per new type with fields under `internal/tower/api/testdata/` (synthetic values).

- [ ] **Step 4: Regenerate.** Run: `make gen-interface && make gen-interface-check && go test ./internal/notify ./internal/tower/... && make interface-test FILTER=GoldenRoundTripTests`
  Expected: PASS; the generated Swift has `TowerCommand.notificationsGet`… and the new types.

- [ ] **Step 5:** `go build ./cmd/... && make lint-diff` — clean.

- [ ] **Step 6: Commit** `feat(tower): notifications.* commands`.

---

### Task 4: Hub — agent alerts gated by `Resolve`, `phone_mode` in the three away gates

**Depends on:** Task 2

**Files:**
- Create: `internal/hub/notify_rule.go`, `internal/hub/notify_rule_test.go`
- Modify: `internal/hub/slices/sources/work_alert.go`, `work_alert_test.go`, `internal/hub/slices/sources/registry.go` (`Config.Notify`, `ChangeTables`), `internal/hub/state/workalerts.go` (`MetaNotifyAlwaysSince`), `internal/hub/chat_turn_watch.go`, `chat_turn_watch_test.go`, `internal/hub/alerts_wiring.go`, `internal/hub/wiring.go`, `internal/hub/secure/record.go` (`WorkAlertFields.KindID`)

**Interfaces:**
- Consumes: `notify.Load`, `notify.Resolve`, `notify.Lookup`.
- Produces:
  - `sources.NotifyRule interface{ Phone(ctx context.Context, kindID string, now time.Time) notify.Decision; Mode(ctx context.Context) string }` (nil in `WorkAlertConfig.Notify` = today's behaviour: deliver, `away`).
  - `hub.newNotifyRule(d *db.DB) *notifyRule` implementing it: loads per call, a read error logs once ("hub: notification settings unreadable (<class>), defaults used") and answers defaults.
  - `hub.modeAway{inner platform.Away; mode func() string}` — `Away()` is true when mode is `always`, else `inner`. Used for `alerts.Config.Away` and the publisher's `Config.Away` (Resignal).
  - `secure.WorkAlertFields.KindID string "kind_id,omitempty"`.
  - `func sources.KindOfEvent(event string) string`: `ask`→`agent.ask`, `permission`→`agent.permission`, `session_stopped`→`agent.session_stopped`, `session_failed`→`agent.session_failed`, `chat_answer`→`agent.chat_answer`.
  - `state.MetaNotifyAlwaysSince = "notify_always_since"`; ledger key `mutedKey(k) = "muted-" + k`.

Slice behaviour (`workAlertSource.Items`):
- `mode = away`: as today. `mode = always`: `away = true`, `since` from `EnsureMetaTime(MetaNotifyAlwaysSince)`; a candidate pushes iff `!startedAt.Before(alwaysSince)`; the `inZone` filter is skipped. An `away`-mode pass deletes `MetaNotifyAlwaysSince`.
- A candidate that would push (and has no muted mark) but `Phone(KindOfEvent(event))` refuses is noted `muted-<key>` (seen only) and not pushed; a muted key is never pushed again; muted keys stay in `keeping` while the candidate exists.
- `alertPayload` sets `KindID`.
- `chatPushWatch` gains `rule sources.NotifyRule`; `send` returns before `enqueue` when `rule.Phone(ctx, "agent.chat_answer", now)` refuses. The pusher, not the watch, applies away (its `Away` is `modeAway`).
- `ChangeTables` gains `"notification_routes"` and `"notification_settings"` → `ask_alert` (and the Task 6 kind).

- [ ] **Step 1: Write the failing tests** (`work_alert_test.go` / `work_alert_policy_test.go` fixtures, a fake `NotifyRule`):
  - `TestWorkAlert_RouteOffDropsNotHolds`: away, `agent.ask` phone → `route_off`: no item; next pass with the route on: still no item (muted).
  - `TestWorkAlert_QuietDropsAndQuietEndPushesNothingLate`.
  - `TestWorkAlert_PausedMacAloneStillPushes`: fake rule built from real `notify.Resolve` with `paused_mac` only → item pushed.
  - `TestWorkAlert_AlwaysModePushesAtTheMac`: owner not away, mode `always`, an ask created after `alwaysSince` → pushed although the owner is at the Mac; a session stop that began before `alwaysSince` → not pushed.
  - `TestWorkAlert_AlwaysModeIsNotRetroactive`: asks open before the mode flip → none pushed; one created after → pushed.
  - `TestWorkAlert_GoalAndCheckinUseSessionStopped`: a goal candidate is gated as `agent.session_stopped`.
  - `TestWorkAlert_PayloadCarriesKindID`: `kind_id` = `agent.permission` for a permission alert.
  - `TestModeAway_AlwaysReadsAway` (`notify_rule_test.go`): inner says at the Mac, mode `always` → true; mode `away` → inner.
  - `TestNotifyRule_UnreadableFailsOpenLogsOnce`: dropped tables → `Phone` answers defaults (`agent.ask` deliver), one log line over two calls.
  - `TestChatPush_RefusedByRule` (`chat_turn_watch_test.go`): rule refuses → `enqueue` not called; allows → called once.
  - `TestPusher_AlwaysModeNoOwnerBack` (`alerts_wiring_test.go`): a pusher whose `Away` is `modeAway{inner: atMac, mode: always}` sends instead of settling `owner_back`.

- [ ] **Step 2: Run** `go test ./internal/hub/slices/sources -run TestWorkAlert && go test ./internal/hub -run 'TestModeAway|TestNotifyRule|TestChatPush|TestPusher_Always'` — Expected: FAIL.

- [ ] **Step 3: Implement.** Wire in `wiring.go`: one `notifyRule` over `o.DB`, passed to `sources.Config.Notify` → `WorkAlertConfig.Notify`, to `newChatPushWatch`, and `modeAway` built in `Options.awayInput` callers (`newPusher`, `withAlerts`).

- [ ] **Step 4: Run** `go test ./internal/hub/... -run 'WorkAlert|ModeAway|NotifyRule|ChatPush|Pusher|Alert'` then `go test ./internal/hub/slices/sources ./internal/hub/alerts ./internal/hub/secure` — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(hub): route agent alerts and chat answers through notify.Resolve; phone_mode always`.

---

### Task 5: Hub — the notice outbox input and the `notice` event

**Depends on:** Task 3 (`PhoneScope`), Task 4

**Files:**
- Create: `internal/hub/slices/sources/notice_input.go`, `notice_input_test.go`
- Modify: `internal/hub/slices/sources/work_alert.go` (calls the input), `registry.go` (`ChangeTables["notification_events"]` → `ask_alert`; mode passed), `internal/hub/secure/record.go` (`WorkAlertFields` gains `Category "category,omitempty"`, `Deeplink "deeplink,omitempty"`), `internal/hub/state/workalerts.go` (`MetaNoticeWatermark`), `internal/hub/slices/alert_signal_test.go`

**Interfaces:**
- Consumes: `notify.EventsAfter`, `notify.Lookup`, `NotifyRule` (Task 4).
- Produces:
  - `const EventNotice = "notice"`; record id `ntc-<key>` (plain name `ask_alert-ntc-<key>`).
  - `state.MetaNoticeWatermark = "notice_watermark"` (value `<created_at>\x00<key>`).
  - `func noticeItems(ctx context.Context, c WorkAlertConfig, workbenchOnly bool, away bool, stamp time.Time) ([]slices.Item, error)` — called from `workAlertSource.Items`, its items appended.

Input rules:
- Reads rows after the watermark (page of 200, loop). For each: unknown kind or not phone-capable → skip; `workbenchOnly` and category ≠ `agents` → skip; `stamp - created_at > alerts.Freshness` (5 min) → seen, not pushed; `Phone(kind)` refuses → seen, not pushed; away rule: mode `always` or `away` → push, else seen, not pushed. Ledger: `NoteWorkAlerts(keys "ntc-<key>", pushing)`; then the watermark moves to the last row read (after the ledger commit).
- Items: every row within `WorkAlertLifetime` whose `ntc-<key>` mark is pushed (`m.Pushed()`, current generation, within lifetime), payload `WorkAlertFields{Event: "notice", Key: "ntc-<key>", KindID, Category, Title (clip 60), Body (clip 120), Deeplink}`. `ntc-` keys stay in `keeping` while the row exists.

- [ ] **Step 1: Write the failing tests:**
  - `TestNoticeInput_PushesFreshAllowedRowWhileAway`: away, `briefing.ready` phone route on, row 10 s old → one item `ntc-k1`, event `notice`, `kind_id`, `category` `briefing`, deeplink `tab:inbox`.
  - `TestNoticeInput_RouteOffDropsAndWatermarkPasses`.
  - `TestNoticeInput_AtTheMacIsDroppedNotHeld`: not away in `away` mode → no item; the owner leaves next pass → still none.
  - `TestNoticeInput_AlwaysModePushesAtTheMac`.
  - `TestNoticeInput_StaleRowSkipped`: row 6 min old at first sight → no item (hub restart case); the watermark persists across a new source over the same `state.Store`.
  - `TestNoticeInput_WatermarkSurvivesFullPrune`: rows emitted, all pruned, new row emitted with a later `created_at` → pushed.
  - `TestNoticeInput_WorkbenchOnlyKeepsAgentsOnly`: `agent.target_done` pushed, `meeting.transcript` skipped.
  - `TestNoticeInput_EmitTwiceOneAlert`: `notify.Emit` the same key twice → one item.
  - `TestNoticeInput_KeptForLifetime`: a pushed item is returned on later passes until 7 days, then dropped.
  - `TestAlertSignal_NoticeGetsSignalOnCloudKit` (`slices/alert_signal_test.go`): an `ask_alert-ntc-…` saved on a CloudKit transport gets its `sig-` record.
  - `TestAlertPush_NoticeEnqueuedOnRelay` (`slices/alert_push_test.go`): its first relay save reaches `OnAlertSaved` with `KindID`.

- [ ] **Step 2: Run** `go test ./internal/hub/slices/sources -run TestNoticeInput && go test ./internal/hub/slices -run 'TestAlertSignal_Notice|TestAlertPush_Notice'` — Expected: FAIL.

- [ ] **Step 3: Implement.** Deeplink is the producer's; the hub passes it through unchanged.

- [ ] **Step 4: Run** `go test ./internal/hub/slices/... ./internal/hub/secure ./internal/hub/state` — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(hub): Mac-detected notices reach the phone through the ask_alert source`.

---

### Task 6: Hub and Kit — the phone's settings slice and `notifications_act`

**Depends on:** Task 3

**Files:**
- Create: `internal/hub/slices/sources/notification_settings.go` + test, `internal/hub/actions/handlers/notifications_act.go` + test
- Modify: `internal/hub/slices/kinds.go` (`KindNotificationSettings`, `AllKinds`), `internal/hub/secure/record.go` (`dataKinds`), `internal/hub/slices/sources/registry.go` (source in both modes, `WorkbenchOnlyKinds`, `ChangeTables`), `internal/hub/actions/handlers/deps.go` (register), `nudge.go` (`"notifications_act": {KindNotificationSettings}`), `internal/hub/wiring.go` / `hub.go` (new `Options.PhoneCounter *notify.PhoneCounter`: `Set` on start with a count of linked phones from `state.Store.Devices()`, `Set(nil)` on stop; also `Options.PhoneScope *notify.PhoneScope`: `Set(limitedToAgents bool)` from the hub's MobileSync mode on start and on every mode change, which also republishes the `notification_settings` slice; `Set(false)` on stop), `cmd/sync.go` (`startGoHub` passes the Task 3 counter as `o.PhoneCounter` and the Task 3 scope as `o.PhoneScope`), `WatchtowerKit/Sources/WatchtowerSync/Sync/SliceRecord.swift` (`case notificationSettings = "notification_settings"`), `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionRequestPayload.swift` (`case notificationsAct = "notifications_act"`), `ActionEffectKinds.swift` (`"notifications_act": ["notification_settings"]`), Kit `SliceKindTests`

**Interfaces:**
- Consumes: `notify.State`, `tower.Tower.Call`, `PhoneCounter`.
- Produces:
  - Slice `notification_settings`, record id `tower`, payload = `api.NotificationsState` JSON from `Tower.Call("notifications.get")`; rebuilt when its tables change (`ChangeTables`: `notification_routes`, `notification_settings`).
  - Action `notifications_act`, params `{command, params}`; listed: `notifications.set_route`, `notifications.set_category`, `notifications.set_settings` (all `grant: permissions`, idempotent); `MaxAge` 10 min (as `watchman_act`); hub refusals: not listed → `reasonNotSupported` "Update Watchtower on your tower to do this from the phone"; no grant → `reasonDeviceNotAllowed` "This iPhone is not allowed to change notification settings"; the tower's refusal passes through `towerNotDone`.

- [ ] **Step 1: Write the failing tests:**
  - `TestNotificationSettingsSource_OneRecordFromTower`: id `tower`, payload decodes to 22 kinds and `linked_phones`.
  - `TestNotificationSettingsSource_PublishedUnderWorkbenchOnly` (`registry_test.go`).
  - `TestNotificationsAct_SetRouteWithGrant` (applied, row written), `TestNotificationsAct_NoGrantRefused`, `TestNotificationsAct_ResetNotListed`, `TestNotificationsAct_MacDeviceRefusedByTower`.
  - `TestPhoneCounter_SetByHub` (`internal/hub`): two linked devices → `Count() == 2`; after stop → 0.
  - `TestPhoneScope_FollowsMobileSyncAndRepublishes` (`internal/hub`): `workbench_only` → `notifications.get` reports `phone_limited_to_agents: true` and the slice record is republished with it; switching back → false and republished.
  - The notice input (Task 5) reads the same `PhoneScope` for its agents-only filter.
  - `TestKinds_KitParity` — the existing kinds parity tests (`kinds_test.go`, `registry_test.go`) updated with the new kind; Kit `SliceKindTests` lists `notification_settings`.

- [ ] **Step 2: Run** `go test ./internal/hub/slices/... ./internal/hub/actions/... -run 'NotificationSettings|NotificationsAct|Kinds'` — Expected: FAIL.

- [ ] **Step 3: Implement** (handler on the `watchmanAct` template; the slice source on the `Usage` source template without its rebuild gap).

- [ ] **Step 4: Run** `go test ./internal/hub/slices/... ./internal/hub/actions/... ./internal/hub/secure && go test ./internal/hub -run 'PhoneCounter|Wiring' && make kit-test FILTER='SliceKindTests|ActionEffectKinds'` — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(hub): notification_settings slice and notifications_act for the phone`.

---

### Task 7: Kit — the `notice` event and the phone's settings model

**Depends on:** Task 5, Task 6

**Files:**
- Create: `WatchtowerKit/Sources/WatchtowerKit/Models/NotificationSettingsModel.swift`, `NotificationSettingsReader.swift`, `WatchtowerKit/Tests/WatchtowerKitTests/NotificationSettingsModelTests.swift`
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Secure/AlertOpener.swift` (`WorkAlertPayload`), `WorkAlertContent.swift`, `WatchtowerKit/Tests/WatchtowerSyncTests/WorkAlertContentTests.swift`, `AlertOpenerTests.swift`

**Interfaces:**
- Consumes: generated `NotificationsState`, `NotificationsSetRouteRequest`, `NotificationsSetCategoryRequest`, `NotificationsSetSettingsRequest` (WatchtowerInterface); `ActionKind.notificationsAct`.
- Produces:
  - `WorkAlertPayload.Event.notice`; payload gains `kindID: String?`, `category: String?`, `deeplink: String?` (`decodeIfPresent`; init params defaulted to nil).
  - `WorkAlertContent`: `notice` → `threadID "notice-<category>"`; `userInfo` adds `WorkAlertContent.Key.deeplink = "wt_deeplink"` when present.
  - `@MainActor @Observable public final class NotificationSettingsModel` with `public struct Link { send: (id, command: TowerCommand, params: Data) async throws; dismiss; sendError; undelivered }` (the `WatchmanSettingsModel.Link` shape), `public init(link:now:)`, `func apply(record: NotificationsState?)`, inputs `var online: Bool`, `var canEdit: Bool` (holds `permissions`).
  - Read-outs: `sharedEditable: Bool` (`online && canEdit`), `sharedFooter: String?` (offline → "Connect to your Mac to change these."; else no grant → "This iPhone can view these settings but not change them."; else "These settings are shared with your Mac."), `pauseAllOn: Bool` (either flag), `pauseCaption: String?` ("Paused on the Mac only." / "Paused on iPhones only." / nil), `categoryRows: [CategoryRow]` (`title`, `value`: "Off" when 0 phone-on, else "N of M" over phone-capable kinds), `phoneLimitedToAgents: Bool` (from the payload, `decodeIfPresent`, default false), `kinds(in category:) -> [KindRow]` (`enabled` = `phoneCapable && sharedEditable && (!phoneLimitedToAgents || category == "agents")`), `limitedFooter: String?` ("Your organization limits iPhone notifications to agent alerts." for a non-`agents` category while limited); test `testLimitedToAgentsDisablesNonAgentKinds`, `quietCaption = "In this Mac's time."`, `phoneModeTitle` ("When away from Mac" / "Always"), `lastError: String?`.
  - Writes: `setPhone(kindID:on:)`, `setCategory(_:on:)`, `setPauseAll(_:)` (sets or clears both flags), `setQuiet(enabled:start:end:)` (refuses `start == end` locally with "Pick different start and end times."), `setPhoneMode(_:)`. Each shows at once and reverts to the record's value with `lastError` set when `send` throws or the outcome is refused or unanswered in 600 s.

- [ ] **Step 1: Write the failing tests:**
  - `WorkAlertContentTests.testNoticeThreadAndDeeplink`: `notice` with category `meetings`, deeplink `tab:calendar` → thread `notice-meetings`, `userInfo["wt_deeplink"] == "tab:calendar"`, `wt_event == "notice"`.
  - `AlertOpenerTests.testNoticePayloadDecodes` and `testOldPayloadWithoutKindIDStillDecodes`.
  - `NotificationSettingsModelTests`: `testOfflineFooterAndDisabled`, `testNoGrantFooterAndDisabled`, `testDeviceSwitchNotModelled` (the model has no device switch), `testPauseAllReadsEitherFlagWithCaption` (mac only → "Paused on the Mac only."; phone only → "Paused on iPhones only."), `testPauseAllOffClearsBoth` (params carry `paused_mac: false, paused_phone: false`), `testCategoryCount` ("5 of 7" for agents with defaults; targets "Off"), `testFailedSendRevertsWithInlineError` (failing `send` → value back, `lastError` set), `testQuietEqualRefusedLocally`.

- [ ] **Step 2: Run** `make kit-test FILTER='WorkAlertContentTests|AlertOpenerTests|NotificationSettingsModelTests'` — Expected: FAIL.

- [ ] **Step 3: Implement.** `NotificationSettingsReader` reads `notification_settings-tower` from the replica (the `UsageReplicaModel` pattern: `store.payloads(of: .notificationSettings, from:)`).

- [ ] **Step 4: Run** the same command — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(kit): notice alerts and the phone's notification settings model`.

---

### Task 8: Mac core — `NotificationKind`, `NotificationRule` and the routes store

**Depends on:** Task 1, Task 2

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/NotificationKind.swift`, `NotificationRule.swift`, `NotificationRoutesStore.swift`, `WatchtowerDesktop/Tests/Core/NotificationRuleTests.swift`, `NotificationRoutesStoreTests.swift`

**Interfaces:**
- Produces:
  - `package enum NotificationKind: String, CaseIterable, Sendable` — the 22 ids as raw values, each case the camelCase of its id without the dot (`agentAsk = "agent.ask"`, `agentSessionStopped = "agent.session_stopped"`, `targetsExtract = "targets.extract"` …); `package struct NotificationKindInfo { category, macCapable, phoneCapable, defaultMac, defaultPhone, lockedMac, hubNative }`; `var info: NotificationKindInfo`.
  - `package enum NotificationDevice: String { case mac, phone }`; `package enum NotificationReason: String { case ok, paused, routeOff = "route_off", quiet, notCapable = "not_capable" }`; `package struct NotificationDecision: Equatable { deliver: Bool; reason: NotificationReason }`.
  - `package struct NotificationSettingsSnapshot` (fields as Go `Settings`; `static let defaults`), `package struct NotificationRoute { mac, phone: Bool }`.
  - `package enum NotificationRule { static func resolve(kindID: String, device: NotificationDevice, now: Date, calendar: Calendar, settings: NotificationSettingsSnapshot, routes: [String: NotificationRoute]) -> NotificationDecision }`.
  - `package protocol NotificationRouting: Sendable { func decision(_ kind: NotificationKind, _ device: NotificationDevice, now: Date) -> NotificationDecision; var linkedPhones: Int { get }; var reminderMinutes: Int { get }; var importedAt: Date? { get } }`.
  - `package final class NotificationRoutesStore: NotificationRouting` (lock-protected snapshot); `init(read: @Sendable () throws -> (NotificationSettingsSnapshot, [String: NotificationRoute]), log: @Sendable (String) -> Void)`; `func refresh()`; `func start(dbPool: DatabasePool, tower: TowerClient?)` (initial read, `notifications.watch` changed → `refresh()`, 60 s backstop that also reads `linked_phones` via `notifications.get`); `func setOverlay(_ overlay: (NotificationSettingsSnapshot, [String: NotificationRoute])?)` (Task 10 uses it before import); `package static let shared`.
  - `package enum NotificationQueries { static func load(_ db: Database) throws -> (NotificationSettingsSnapshot, [String: NotificationRoute]) }`.

- [ ] **Step 1: Write the failing tests:**
  - `NotificationRuleTests.testNotify04_RuleMatchesEveryVector`: reads `internal/notify/testdata/resolve_vectors.json` (path from `#filePath`, as `InboxListFeeds`), every case equal; at least 30.
  - `NotificationRuleTests.testCatalogMatchesGo`: `internal/notify/testdata/catalog.json` kinds (ids, order, capabilities, defaults, locked, hub-native) equal `NotificationKind.allCases`' info.
  - `NotificationRoutesStoreTests.testReadsOverridesFromTestSchema` (`TestDatabase.createDatabaseManager()`, insert a `briefing.ready` phone-on row → phone `ok`).
  - `testUnreadableStoreFailsOpenAndLogsOnce`: a throwing `read` → `decision(.briefingDecision, .mac)` is `ok`; two refreshes → one log line.
  - `testOverlayAppliesUntilCleared`.

- [ ] **Step 2: Run** `make test-swift FILTER='NotificationRuleTests|NotificationRoutesStoreTests'` — Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run** the same — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(desktop): NotificationRule port and the routes store`.

---

### Task 9: Mac — the gate in `NotificationService`, emit, emit failure, reminder minutes, dead code

**Depends on:** Task 3, Task 8

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/NotificationService.swift`, `DigestWatcher.swift`, `WorkbenchNotificationCenter.swift`, `SessionAgentStateCenter.swift`, `PlanUsageCenter.swift`, `AccountPurgeCenter.swift`, `MeetingReminderCenter.swift`, `MeetingRecorderCenter.swift` (voice notices), `Transcription/TranscriptionEngine.swift` (drop `voiceNotifications` config), `UpdateService.swift`, `WatchtowerCore/Services/SessionAgentNoticePolicy.swift` (`Notice.kind`), `App/AppState.swift` (start the store, inject the tower for emit)
- Test: `WatchtowerDesktop/Tests/NotificationServiceGateTests.swift` (new), `DigestWatcherTests.swift`, `WorkbenchNotificationCenterTests.swift`, `MeetingReminderCenterTests.swift`

**Interfaces:**
- Consumes: `NotificationRouting`, `NotificationKind`, generated `NotificationsEmitRequest`, `TowerSending.perform`.
- Produces:
  - `NotificationService.init(routes: NotificationRouting = NotificationRoutesStore.shared, center: NotificationPosting = .live, emitter: NoticeEmitting? = nil, defaults: UserDefaults = .standard, now: @escaping () -> Date = Date.init)`; `private func post(_ request: UNNotificationRequest, kind: NotificationKind, deeplink: String)`.
  - `post`: Mac decision `deliver` → add the request. Independently, when `!kind.info.hubNative` and `kind.info.phoneCapable` → `emitter.emit(key: request.identifier, kind:, title:, body:, deeplink:)` in a detached task; never blocks the Mac post. No phone decision on the Mac (deviation 13). Tests `testEmitKeyIsRequestIdentifier`, `testEmitsEvenWhenPhoneRouteOff` (the hub decides).
  - `protocol NoticeEmitting: Sendable { func emit(key: String, kind: NotificationKind, title: String, body: String, deeplink: String) async throws }`; the live one calls `notifications.emit` through `screenTower`.
  - `static let lastEmitFailureKey = "notifications.lastEmitFailureAt"`; a throw sets it to `now()` and logs `NSLog("NotificationService: notice not sent to iPhone (%@)", code)` (code only); a success removes it.
  - Kind map (each `send*`): decision → `briefingDecision`; briefing → `briefingReady`; update → `accountUpdate`; board config → `accountBoardConfig`; typing request → `accountPhoneTyping`; target extract ready/failed → `targetsExtract`; transcript ready/failed → `meetingTranscript`; call audio → `meetingCallAudioSilent`; voices → `meetingVoicesToLabel`; workbench notice `agentAsks`/`askOpened` → `agentAsk`, `targetDone` → `agentTargetDone`, `actionAwaitsApproval` → `agentActionApproval`; session notice `needsApproval` → `agentPermission`, `failed` → `agentSessionFailed`, `stopped`/`finished` → `agentSessionStopped`; plan usage → `accountPlanLimit`; purge → `accountPurge`; automation run + summary → `automationRun`; disabled → `automationDisabled`; meeting reminder → `meetingReminder`; stop recording → `meetingStillRecording`.
  - Deeplinks: `meeting.*` → `tab:calendar`; `automation.*` → `tab:automations`; `briefing.*`, `agent.target_done`, `agent.action_approval`, `account.plan_limit`, `account.purge` → `tab:inbox`; anything else `tab:home`.
  - Centers: each pre-check (`isPaused`, the old keys) becomes `routes.decision(kind, .mac)` plus the phone decision; a center that today **holds** while paused (`DigestWatcher`, `MeetingReminderCenter`, `UpdateService`, `PlanUsageCenter`, `AccountPurgeCenter`) keeps holding while the Mac reason is `paused`, exactly as today, and calls `NotificationService.emitOnly(kind:, request:)` at detection with the request it will later post (deviation 13). Test `testHeldNoticeEmitsOnceWithOneKeyAndMacShowsItAfterUnpause` (fake emitter sees one key across three polls and the post after unpause); a center that today **consumes** (`WorkbenchNotificationCenter`, `SessionAgentStateCenter`) keeps consuming. PROJ-11's `!isAppActive()` stays in `SessionAgentStateCenter` on top.
  - `MeetingReminderCenter.reminderMinutes` reads `routes`' `reminder_minutes` (exposed as `NotificationRouting.reminderMinutes: Int`); `reminderMinutesKey` and `remindersEnabledKey` go.
  - Removed: `sendTrackNotification` and `sendTrackUpdateNotification` (no callers); `fnv1aHash` stays (other senders use it).

- [ ] **Step 1: Write the failing tests** (`NotificationServiceGateTests`, fake `NotificationRouting`, fake center, fake emitter):
  - `testNotify01_TestNotificationIgnoresPause`: `paused_mac` → `sendTestNotification` still adds; `sendDecisionNotification` does not.
  - `testNotify02_StillRecordingPostsWithRouteOffAndQuiet`.
  - `testRouteOffMacStillEmitsWhenPhoneOn`: decision Mac `route_off`, phone `ok`, 1 phone → no Mac add, one emit with key `decision-7`, deeplink `tab:inbox`.
  - `testNoEmitWithoutLinkedPhones`, `testHubNativeKindNeverEmits` (`sendWorkbenchNotice(.agentAsks)` → no emit).
  - `testEmitFailureDoesNotBlockPostAndSetsFailureTime`, `testEmitSuccessClearsFailureTime`.
  - `testGateHonoursOldKeysBeforeImport` (store overlay from `notifyDecisions=false` → no decision post before import).
  - `DigestWatcherTests.testPausedMacHoldsWatermarkWhenPhoneOff` and `testPausedMacPhoneOnConsumes`.
  - `MeetingReminderCenterTests.testReminderMinutesFromSettings` (store `reminder_minutes = 10` → push at 10 min, banner too).
  - Existing tests that set the old keys are updated to drive the fake routes instead (same expectations).

- [ ] **Step 2: Run** `make test-swift FILTER='NotificationServiceGateTests|DigestWatcherTests|WorkbenchNotificationCenterTests|MeetingReminderCenterTests|SessionAgentState|PlanUsageCenter|AccountPurgeCenter'` — Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run** the same — Expected: PASS. `grep -rn 'notifyDecisions\|projects.notifications\|planUsage.notifications\|notifyMeetingReminders\|transcription.voiceNotifications' WatchtowerDesktop/Sources/Services` finds nothing (the old page and the import still name the keys until Tasks 10–11). `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(desktop): every notification goes through the routes gate; Mac-detected kinds emit to the phone`.

---

### Task 10: Mac — one-time import of the old switches

**Depends on:** Task 3, Task 8

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/LegacyNotificationImport.swift`, `WatchtowerDesktop/Tests/Core/LegacyNotificationImportTests.swift`
- Modify: `WatchtowerDesktop/Sources/App/AppState.swift` (run after the tower is reachable, once per launch until done), `NotificationPreferences.swift` (keys kept, read only by the import)

**Interfaces:**
- Consumes: `TowerSending.perform`, generated set requests, `NotificationRoutesStore.setOverlay`.
- Produces:
  - `package enum LegacyNotificationImport { static func plan(_ defaults: UserDefaults) -> Plan; static func overlay(_ defaults: UserDefaults) -> (NotificationSettingsSnapshot, [String: NotificationRoute]); static func run(tower: any TowerSending, defaults: UserDefaults, importedAt: Date?) async -> Bool }`.
  - `struct Plan: Equatable { pausedMac: Bool; reminderMinutes: Int; macOff: [NotificationKind] }`.
  - Mapping: `quietHoursEnabled` → `pausedMac`; `notifyDecisions=false` → `briefingDecision`; `notifyDailySummary=false` → `briefingReady`; `projects.notifications=false` → every `agent.*` Mac-capable kind; `planUsage.notifications=false` → `accountPlanLimit`; `notifyMeetingReminders=false` → `meetingReminder`; `transcription.voiceNotifications=false` → `meetingVoicesToLabel`; `calendar.reminderMinutes` (absent 5, clamped 0…60) → `reminderMinutes`. Absent bool keys mean on.
  - `run`: returns true without calls when `importedAt != nil`; else `set_settings{paused_mac, reminder_minutes}`, one `set_route{kind, mac, false}` per `macOff`, then `set_settings{mark_imported: true}`; stops at the first failure (false). Never sends `paused_phone`. Keys are not deleted. The phone's `notifications.workAlerts` is not touched.
  - `AppState`: `store.setOverlay(overlay(defaults))` while `importedAt == nil`; clears it after `run` returns true.

- [ ] **Step 1: Write the failing tests:**
  - `testNotify03_ImportOfEveryOldKeyKeepsPreModuleRoutes`: for each old key off (one at a time) and the old Pause on, `overlay(defaults)` evaluated with `NotificationRule` gives, for every kind and device, the pre-module answer (table in the test: the kind(s) the key covered refused on the Mac; every other kind default; the phone column unchanged — `agent.ask` phone `ok` with the old Pause on).
  - `testFreshInstallPlansNothingButMarksImported`: no keys → calls are `set_settings{paused_mac:false, reminder_minutes:5}`, `set_settings{mark_imported:true}`.
  - `testFailureOnSecondCallStopsAndRetriesNextLaunch`: fake tower fails call 2 → `run` false, no `mark_imported` sent; a second `run` sends all again (idempotent upserts).
  - `testAlreadyImportedSendsNothing`.
  - `testReminderMinutesClamped` (99 → 60).

- [ ] **Step 2: Run** `make test-swift FILTER=LegacyNotificationImportTests` — Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run** the same — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(desktop): import the old notification switches once`.

---

### Task 11: Mac — the Notifications rail item and screen; the old settings page

**Depends on:** Task 9, Task 10

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Notifications/NotificationsView.swift`, `NotificationsKindCard.swift`, `WatchtowerDesktop/Sources/ViewModels/NotificationsViewModel.swift`, `WatchtowerDesktop/Sources/DesignKit/ToggleChip.swift` (+ its `CatalogPage` entry in `Sources/DesignKitCatalog/`), `WatchtowerDesktop/Tests/NotificationsViewModelTests.swift`, `Tests/DesignShots/DesignShotFixtures+Notifications.swift`
- Modify: `Sources/App/SidebarDestination.swift` (`case notifications`, title "Notifications", icon `bell`, last in `toolItems`; `requiredFeatures` returns nil for it, so no feature hides it, pinned by `testNotificationsDestinationHasNoFeatureGate`), `Sources/App/Navigation.swift`, `Sources/App/AppState.swift` (`notificationsViewModel`), `Sources/Views/Settings/NotificationSettings.swift` (one row), `Tests/DesignShots/DesignShotCatalog.swift`, `Tests/NotificationSettingsViewTests.swift`

**Interfaces:**
- Consumes: `notifications.get`/`set_*`/`reset` via `TowerSending.perform`; `NotificationRoutesStore` (refresh on watch); `NotificationService.lastEmitFailureKey`; `NotificationService.sendTestNotification`.
- Produces:
  - `@MainActor @Observable final class NotificationsViewModel` — `init(tower: (any TowerSending)?, defaults: UserDefaults, now: @escaping () -> Date)`; `state: NotificationsState?`; `writeError: String?`; `permissionDenied: Bool`; `func load() async`; `func setRoute(_ kindID: String, _ device: NotificationDevice, _ on: Bool) async`; `func setCategory(_ category: String, _ device: NotificationDevice, _ on: Bool) async`; `func setPauseAll(_ on: Bool) async` (both flags); `func setQuiet(enabled: Bool, start: Int, end: Int) async`; `func setPhoneMode(_ mode: String) async`; `func setReminderMinutes(_ m: Int) async`; `func reset() async`; read-outs `pauseCaption` ("Paused on this Mac only. Turn off, then on, to pause everywhere." when only `paused_mac`), `phonesCaption` ("No iPhone linked" / "1 iPhone linked" / "N iPhones linked"), `emitFailureCaption` ("Some notices could not be sent to iPhone · HH:mm" from `lastEmitFailureAt`, nil when absent), `categoryChip(_:_:) -> ToggleChip.State` (`.on`, `.off`, `.mixed`, `.disabled`).
  - A failed write reverts the control (state re-read) and sets `writeError` for a `WriteErrorBanner`.
  - `ToggleChip(title:state:action:)` with `State { on, off, mixed, disabled }`; mixed draws dashed.
  - Copy (exact): header "Notifications", subtitle "Choose where each kind of notification goes. Applies to this Mac and every linked iPhone."; banner "Notifications are disabled for Watchtower in System Settings." + "Open Settings"; "Pause all notifications" / "Silences everything, including always-on alerts, until you turn it off."; "Quiet hours" / "Nothing but always-on alerts between these times, every day." + "In this Mac's time."; "Send to iPhone" with segments "When I'm away from this Mac" / "Always"; "Remind before a meeting" (stepper 0…60, "Off" at 0, "N min"); "Send Test Notification"; section "By kind", "Reset to defaults"; locked label "🔒 Always on · Mac". Old page row: "Notifications moved to the sidebar" + "Open" (selects `.notifications`).
  - Quiet time pickers refuse equal start/end (Save disabled, caption "Pick different start and end times.").

- [ ] **Step 1: Write the failing tests** (`NotificationsViewModelTests`, fake tower):
  - `testLoadShowsSixCategories`, `testFailedSetRevertsAndShowsBanner` (fake tower throws → chip back, `writeError` = the refusal sentence), `testPauseAllSetsBoth`, `testMacOnlyPauseCaption`, `testEmitFailureCaptionFromDefaults`, `testNoEmitFailureCaptionWithoutLinkedPhones` and `testNoCaptionAfterSuccess`, `testCategoryChipMixed`, `testLockedRowHasNoMacChip`, `testQuietEqualRefused`, `testResetCallsReset`, `testWorkbenchOnlyDisablesIPhoneChipOfNonAgentKindsWithCaption` (`phone_limited_to_agents: true` → every non-`agents` iPhone chip disabled and the category card captioned "Your organization limits iPhone notifications to agent alerts."; `agents` chips stay enabled).
  - `NotificationSettingsViewTests.testOldPageIsOneRowOpeningTheRailItem`.
  - `SidebarDestination` test: `toolItems == [.connections, .usage, .mcpServer, .notifications]`.

- [ ] **Step 2: Run** `make test-swift FILTER='NotificationsViewModelTests|NotificationSettingsViewTests|SidebarDestination'` — Expected: FAIL.

- [ ] **Step 3: Implement** the VM, the view from DesignKit (`SettingsSection`, `SettingRow`, `KitSegmentedPicker`, `ToggleChip`), the nav wiring.

- [ ] **Step 4: Shots.** Add `DesignShotCatalog` entries `notifications-normal`, `notifications-permission-denied`, `notifications-emit-failure`, `notifications-mac-only-pause`, `notifications-phone-limited` on fixture state. Run `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and look at every light and dark PNG against `docs/design/mockups/notifications/mac-notifications.png`.

- [ ] **Step 5: Run** the Step 2 command and `make lint-diff` — Expected: PASS / clean.

- [ ] **Step 6: Commit** `feat(desktop): Notifications rail item and screen`.

---

### Task 12: iPhone — notice taps, the cleaner and shared-scope posting

**Depends on:** Task 7

**Files:**
- Modify: `WatchtowerMobile/Sources/App/NotificationRouter.swift`, `WatchtowerMobile/Sources/App/AppRoot.swift` (route `.notice`), `WatchtowerMobile/Sources/App/Hubs/SharedAlertPoster.swift` (only if a test shows a gap), `WatchtowerMobile/Tests/NotificationRouterTests.swift`, `SharedAlertWiringTests.swift`

**Interfaces:**
- Consumes: `WorkAlertPayload.Event.notice`, `WorkAlertContent.Key.deeplink`.
- Produces:
  - `AlertDestination.notice(hubID: String, deeplink: String)`; `destination(userInfo:)` maps a `notice` event to it (deeplink `""` when absent).
  - `enum NoticeTab { static func route(_ deeplink: String) -> (tab: RootTabView.Tab, apps: AppsRoute?) }`: `tab:calendar` → `(.apps, .calendar)`; `tab:inbox` → `(.inbox, nil)`; `tab:automations` → `(.workbench, nil)`; anything else (`tab:home`, unknown, empty) → `(.inbox, nil)`.
  - `ResolvedAlerts.isResolved`: key with prefix `ntc-` → resolved when `now - deliveredAt >= 7 days` (needs `now`; pass it down).

- [ ] **Step 1: Write the failing tests:**
  - `NotificationRouterTests.testNoticeDestination`, `testNoticeUnknownDeeplinkGoesToInbox`, `testNoticeCalendarOpensAppsCalendar`, `testNoticeKeyRemovedAfterSevenDays` (6 days stays, 7 days goes), `testNoticeKeyWithDashesParsed` (`ntc-meeting-reminder-123`).
  - `SharedAlertWiringTests.testNoticePostedOnSharedHub` (a stored `notice` envelope → one request, thread `notice-briefing`) and `testNoticeNotPostedWhenSwitchOff`.

- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='NotificationRouterTests|SharedAlertWiringTests'` — Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run** the same — Expected: PASS. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(mobile): open and clear notice alerts`.

---

### Task 13: iPhone — Settings → Notifications

**Depends on:** Task 6, Task 7

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Settings/NotificationsSettingsView.swift`, `NotificationsCategoryView.swift`, `WatchtowerMobile/Tests/NotificationsSettingsWiringTests.swift`
- Modify: `WatchtowerMobile/Sources/Features/Settings/SettingsView.swift` (`notificationsSection` → a row "Notifications" pushing the screen; the permission-off line stays there), `WatchtowerMobile/Sources/App/Hubs/AlertSubscriptionRegistrar.swift` (`WorkAlertsCopy.title = "Notifications on this iPhone"`, `footer = "Off: this iPhone gets nothing. Other phones and the Mac are not affected."`), the app environment (build one `NotificationSettingsModel` per active hub with its `Link` over `notifications_act`, `online = macReachability(now:).isOnline`, `canEdit = grant?.permissionsAllowed == true`)

**Interfaces:**
- Consumes: `NotificationSettingsModel` (Task 7), `DeviceSettings.workAlerts` (unchanged key and behaviour).
- Produces: screens per the layout — "Notifications on this iPhone" switch (bound to `DeviceSettings.workAlerts`, always editable); section "For all devices": "Pause all" (+ caption), "Quiet hours" (`HH:mm – HH:mm`, caption "In this Mac's time."), "Send to iPhone" ("When away from Mac" / "Always"), footer `sharedFooter`; section "By kind": category rows with `value`; drill-in titled with the category, header "Send to iPhone", one switch per kind, footer "Where these show on the Mac is set in Watchtower on the Mac."; inline error text under a reverted row.

- [ ] **Step 1: Write the failing tests** (`NotificationsSettingsWiringTests`, demo replica + fake link):
  - `testDeviceSwitchEditableOffline`, `testSharedRowsDisabledOfflineWithFooter`, `testSharedRowsDisabledWithoutGrantWithFooter`, `testCategoryDrillInSendsSetRoutePhone` (params `{command: "notifications.set_route", params: {kind_id, device: "phone", on}}`), `testRelabelledSwitchCopy`, `testWorkbenchOnlyDisablesNonAgentSwitchesWithFooter` (non-`agents` drill-in switches disabled, footer "Your organization limits iPhone notifications to agent alerts.").

- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=NotificationsSettingsWiringTests` — Expected: FAIL.

- [ ] **Step 3: Implement.** Run `make mobile-gen` if `project.yml` needs the new files listed.

- [ ] **Step 4: Run** the same — Expected: PASS. Simulator shots of the four states (normal, offline, no grant, limited to agents) saved for the PR. `make lint-diff` clean.

- [ ] **Step 5: Commit** `feat(mobile): Settings → Notifications`.

---

### Task 14: Docs and inventory

**Depends on:** Task 1–13

**Files:**
- Create: `docs/features/notifications.md`, `docs/inventory/notifications.md`, `docs/guide/features/notifications.md`
- Modify: `CLAUDE.md` (Feature Notes line "Notifications module — `notifications.md`"), `docs/features/README.md` (one-paragraph summary: `internal/notify` catalog + `Resolve`, migration 00252 tables, `notifications.*` commands, `notification_settings` slice, `notifications_act`, `notice` event, `NotificationRule`, NOTIFY-01…04), `docs/features/mobile-companion.md` ("Work alerts and pushes": the `notice` event, `ntc-` records, `phone_mode`), `docs/inventory/README.md` (row: Notifications → `notifications.md`, code paths `internal/notify/`, `internal/hub/slices/sources/{work_alert,notice_input}.go`, `internal/hub/chat_turn_watch.go`, `WatchtowerDesktop/Sources/Services/NotificationService.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/`), `docs/guide/reference/settings.md` (Notifications section → pointer), `docs/guide/features/iphone-alerts.md` (the renamed switch, kinds beyond agent alerts), `docs/guide/README.md` (index line)

- [ ] **Step 1: Write the inventory** — NOTIFY-01…04 with the spec's wording and their guards: `TestNotify01_DevicePauseSilencesEveryKind` + `testNotify01_TestNotificationIgnoresPause`; `TestNotify02_LockedKindPostsOnMacWhateverRouteOrQuiet` + `testNotify02_StillRecordingPostsWithRouteOffAndQuiet`; `testNotify03_ImportOfEveryOldKeyKeepsPreModuleRoutes` + `TestNotify03_DefaultsMatchPreModuleBehaviour`; `TestNotify04_ResolveMatchesEveryVector` + `testNotify04_RuleMatchesEveryVector`. Note that PROJ-11 stays on top of the gate.

- [ ] **Step 2: Write the feature note** — architecture, the dual path (vectors), the deviations above as built, v1 limits (no per-phone routes; Mac-detected kinds only while the app runs; quiet hours in the Mac's zone; phone's local recorder notices ungated).

- [ ] **Step 3: Write the guide page** per `docs/guide/WRITING.md`.

- [ ] **Step 4: Run** `go test ./docs/guide/` — Expected: PASS. `scripts/leak-check.sh` over the branch — clean.

- [ ] **Step 5: Commit** `docs(notifications): feature note, inventory, guide`.

---

## Phase gate (controller)

After Tasks 1–6 (Go phase) and again after 7–14: `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `go test ./cmd/...`, `scripts/leak-check.sh`, and the other `.github/workflows/*.yml` jobs by their own commands. Any failure blocks the merge into the umbrella.
