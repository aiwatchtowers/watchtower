# Behavior Inventory — Notifications

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: before adding a notification kind, changing the catalog's
> defaults, the rule (`notify.Resolve` / `NotificationRule`), the Mac gate in
> `NotificationService`, or the import of the old switches, read this file
> first. Any proposed change that would break a guard test must be raised as
> a question before touching code.

**Module:** `internal/notify/` (catalog, `Resolve`, store, tower commands, `testdata/resolve_vectors.json`, `testdata/catalog.json`), the hub's phone gates `internal/hub/slices/sources/{work_alert,notice_input,notification_settings}.go`, `internal/hub/chat_turn_watch.go`, `internal/hub/notify_rule.go`, `internal/hub/actions/handlers/notifications_act.go`; the Mac gate `WatchtowerDesktop/Sources/Services/NotificationService.swift` and `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/` (`NotificationKind`, `NotificationRule`, `NotificationRoutesStore`, `LegacyNotificationImport`, `LegacyNotificationImporter`).
**Spec:** `docs/superpowers/specs/2026-12-20-notifications-module-design.md` ("Behaviour inventory", §3, §6). Feature note: [docs/features/notifications.md](../features/notifications.md).

**Existing entries stay on top of the gate.** PROJ-11 ([workbench.md](workbench.md)) keeps its rule: a session notice posts only while the app is inactive. The routes decide after it; they never make a session notice post while the app is active.

## NOTIFY-01 — A device's pause silences every kind on that device; only the test notification passes

**Status:** Enforced

**Observable:** With `paused_mac` set, no kind posts on the Mac, the locked kinds (`meeting.still_recording`, `account.purge`) included; with `paused_phone` set, no kind is pushed to an iPhone. **Send Test Notification** posts whatever the rules say. An imported old Pause (`quietHoursEnabled`) sets `paused_mac` only, so it covers the Mac only: the iPhone's default kinds still resolve `ok` for the phone.

**Mechanism:** `notify.Resolve` checks the device's pause flag first, before capability, lock, route and quiet hours, and answers `paused`. `NotificationService.post` asks `NotificationRoutesStore.decision(kind, .mac)` (the Swift `NotificationRule`); `sendTestNotification` adds its request without asking.

**Why locked:** Pause is the one switch a user trusts to stop everything on a device, and the test notification is how they check the system lets Watchtower post at all. A pause that leaks a kind, or a test that stays silent while paused, breaks both.

**Test guards:**
- `internal/notify/resolve_test.go::TestNotify01_DevicePauseSilencesEveryKind` (every kind refused `paused` on each device; `paused_mac` alone leaves the phone's default kinds `ok`)
- `WatchtowerDesktop/Tests/NotificationServiceGateTests.swift::testNotify01_TestNotificationIgnoresPause` (a real `NotificationRoutesStore` paused on the Mac: only the test notification is added, the locked still-recording notice is not)

## NOTIFY-02 — A locked kind posts on the Mac whatever its route or quiet hours say

**Status:** Enforced

**Observable:** `meeting.still_recording` ("Meeting ended — still recording") and `account.purge` (data removal after revoked access) post on the Mac with their Mac route off and inside quiet hours. Only the Mac's pause silences them (NOTIFY-01). The Mac screen shows "Always on" in place of their Mac chip, and `notifications.set_route` refuses to turn their Mac route off.

**Mechanism:** `Kind.LockedMac`; `Resolve` answers `ok` for a locked kind on the Mac right after the capability check, before the route and quiet-hours checks. The Swift `NotificationRule` follows the same order.

**Why locked:** A recording left running after a meeting and the deletion of an account's data are things the user must hear about; a route or quiet hours set for other noise must not hide them (ask #1320).

**Test guards:**
- `internal/notify/resolve_test.go::TestNotify02_LockedKindPostsOnMacWhateverRouteOrQuiet`
- `WatchtowerDesktop/Tests/NotificationServiceGateTests.swift::testNotify02_StillRecordingPostsWithRouteOffAndQuiet` (a real `NotificationRoutesStore` with both locked kinds' routes off and quiet hours covering now: both post, an unlocked transcript notice does not)

## NOTIFY-03 — After an upgrade, the effective routes equal the behaviour before the module

**Status:** Enforced

**Observable:** A user upgrading gets exactly the notifications they got before. Untouched, the catalog defaults give the Mac every kind it can show and the iPhone only the hub's agent alerts (`agent.ask`, `agent.permission`, `agent.session_stopped`, `agent.session_failed`, `agent.chat_answer`). Every old Mac switch that was off is carried over as that kind's Mac route off (`projects.notifications` → every Mac-capable `agent.*` kind); the old Pause becomes `paused_mac` only; `calendar.reminderMinutes` becomes `reminder_minutes`. The phone's own switch (`notifications.workAlerts`) is not imported and keeps its meaning. Until the import lands, the Mac gate decides with the same mapping, so the first launch neither drops nor adds a notice.

**Mechanism:** the catalog's `DefaultMac`/`DefaultPhone`/`LockedMac`/`HubNative` flags; `LegacyNotificationImport.plan`/`overlay`/`run` (one `set_settings`, one `set_route` per switch that is off, then `mark_imported`); `LegacyNotificationImporter` retries within the session and at the next launch until `imported_at` is set.

**Why locked:** The two anti-goals of the module: an upgrade that silently stops a notification someone relied on, or one that starts a phone buzzing with kinds nobody chose.

**Test guards:**
- `internal/notify/catalog_test.go::TestNotify03_DefaultsMatchPreModuleBehaviour`
- `WatchtowerDesktop/Tests/Core/LegacyNotificationImportTests.swift::testNotify03_ImportOfEveryOldKeyKeepsPreModuleRoutes`

## NOTIFY-04 — Go `Resolve` and Swift `NotificationRule` agree on every vector

**Status:** Enforced

**Observable:** The Mac and the hub never disagree on whether a kind is delivered to a device: for the same kind, device, time, settings and routes they give the same `Deliver` and the same reason (`ok`, `paused`, `route_off`, `quiet`, `not_capable`).

**Mechanism:** one shared vector file, `internal/notify/testdata/resolve_vectors.json` (wrap-around and boundary minutes, locked plus pause, locked plus quiet, an unknown kind, a route row for an unknown kind, route off with quiet, a one-device pause), read by both test suites; the catalog golden `internal/notify/testdata/catalog.json` pins the Swift `NotificationKind` table to the Go catalog.

**Why locked:** Two evaluators that drift would show a kind as on in one place and silence it in another — the third anti-goal of the spec.

**Test guards:**
- `internal/notify/resolve_test.go::TestNotify04_ResolveMatchesEveryVector`
- `WatchtowerDesktop/Tests/Core/NotificationRuleTests.swift::testNotify04_RuleMatchesEveryVector`
