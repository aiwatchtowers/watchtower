# Notifications

Every notification Watchtower can raise is a **kind** in one Go catalog. Each kind has a **route** (Mac on or off, iPhone on or off). A few **global rules** sit on top: pause per device, quiet hours, and when the iPhone gets notices (away from the Mac, or always). The settings live in the database, and the Mac and every linked iPhone share them.

- How a notice reaches the phone and the Mac, and the two screens: [notifications-delivery.md](notifications-delivery.md).
- Spec: `docs/superpowers/specs/2026-12-20-notifications-module-design.md`. Where it differs, this note is right.
- Layout: `docs/design/mockups/notifications/README.md`. Inventory: [NOTIFY-01…04](../inventory/notifications.md). Guide: [Notifications](../guide/features/notifications.md).

## How it works

```
            internal/notify (catalog, Resolve, store, tower commands)
                 │                         │
   notifications.* on the tower      hub (internal/hub)
   ├─ Mac app over the socket        ├─ work_alert.go: hub-native kinds, gated by Resolve(phone) + phone_mode
   │   (NotificationRoutesStore,     ├─ notice_input.go: the notification_events outbox → ntc- records
   │    NotificationRule, emit)      ├─ chat_turn_watch.go: agent.chat_answer, gated before Pusher.Enqueue
   └─ hub as caller "hub"            ├─ notification_settings slice (read) / notifications_act action (write)
                                     └─ alerts.Pusher (relay) or CloudKit sig- records
```

- **Go owns the catalog and the rule.** The Mac decides for the Mac; the hub alone decides for the phone. Neither decides for the other device.
- **Kinds the Mac detects reach the phone through an outbox.** The Mac app hands each phone-capable notice to `notifications.emit`; the hub reads the outbox, applies the phone rules and pushes.
- **Hub-native kinds** (the agent alerts and the chat answer) are raised by the hub and never emitted by the Mac, so no kind is pushed twice.

## Catalog (`internal/notify/catalog.go`)

`notify.Kinds()` is an ordered static list of 25 kinds. `notify.Categories()` gives the six categories in screen order: `agents`, `meetings`, `briefing`, `automations`, `targets`, `account`. A `Kind` has `ID` (dotted, stable), `Category`, `Title`, `Caption`, `MacCapable`, `PhoneCapable`, `DefaultMac`, `DefaultPhone`, `LockedMac` and `HubNative`.

| Group | Kinds |
|---|---|
| Hub-native (on for Mac and iPhone) | `agent.ask`, `agent.permission`, `agent.session_stopped`, `agent.session_failed`; `agent.chat_answer` (iPhone only) |
| Both devices, Mac on / iPhone off | `agent.target_done`, `agent.task_needs_you`, `agent.action_approval`, `meeting.reminder`, `meeting.transcript`, `meeting.voices_to_label`, `briefing.ready`, `briefing.decision`, `automation.run`, `automation.disabled`, `automation.not_pushed`, `account.plan_limit` |
| Locked on the Mac (only Pause silences it), iPhone off | `meeting.still_recording`, `account.purge` |
| Mac only | `meeting.call_audio_silent`, `targets.extract`, `account.update`, `account.phone_typing`, `account.board_config`, `account.local_sent` |

- **Defaults** (NOTIFY-03): the iPhone gets only the hub-native kinds; the Mac gets every kind it can show.
- **The test notification** is not a kind and ignores every rule.
- **`agent.task_needs_you`** says `<task> needs you: <question>` when a held task starts to need the owner (`targets.needs_owner_at`, stamped by `watchmanact.CheckBlocks`): once per block. A block that is an ask has the ask's own notification and gets no second one. The question is answered on the Mac. See [watchman.md](watchman.md).

## Storage (migrations `00252_notifications.sql`, `00253`)

- **`notification_routes`** (`kind_id` PK, `mac`, `phone`, `updated_at`) holds overrides only; a kind without a row
  uses its defaults. A row for a kind this build does not know is ignored and kept (a newer build, a removed kind).
  `notifications.reset` deletes every row.
- **`notification_settings`**, one row (`id = 1`): `paused_mac`, `paused_phone`, `quiet_enabled`, `quiet_start_min`
  (default 1320), `quiet_end_min` (default 480), `phone_mode` (`away` | `always`, default `away`),
  `reminder_minutes` (0…60, default 5), `imported_at`, `updated_at`, and `quiet_tz` (the Mac's IANA time zone, `''` until the Mac stamps it). A missing row reads as `notify.DefaultSettings()`.
- **`notification_events`** (`key` PK, `kind_id`, `title`, `body`, `deeplink`, `created_at`) is the outbox of
  Mac-detected notices. `created_at` is `notify.EventTimeLayout` (UTC, milliseconds, fixed width, so text order is
  time order). Every `Emit` prunes rows older than 7 days (`OutboxRetention`) in the same transaction.
- **Always-on hub** (`internal/aoh/journal`): `notification_routes` and `notification_settings` are `Config` (the
  primary's choices travel in the config record); `notification_events` is `HostLocal` (each host's hub pushes the
  notices it detected itself).

`internal/notify/store.go` reads and writes them. Every write is one short `BEGIN IMMEDIATE` through `tower.Ctx.Write`.

- `SetCategory` sets every capable kind of the category and skips locked kinds for the Mac.
- `ApplySettings` takes a `SettingsPatch`, checked by `ValidatePatch`: values in range, no empty quiet window.
- `Emit` is `INSERT OR IGNORE` on `key`.
- `EventsAfter` is ordered by `(created_at, key)`; an unparseable row is skipped and logged once.
- **Who wins.** Concurrent writes from the Mac and a phone: last write wins, and both screens follow the watch.

## The rule (`notify.Resolve`)

`Resolve(kindID, device, now, settings, routes) → Decision{Deliver, Reason}`. Checks in order:

1. **Pause:** the device's flag set → `paused` (every kind, locked ones included).
2. **Capability:** an unknown kind or one that cannot reach the device → `not_capable`.
3. **Locked:** the Mac and a `LockedMac` kind → `ok` (route and quiet hours do not apply).
4. **Route:** the effective route (`Effective`: the override, else the defaults, masked by capability) is off →
   `route_off`.
5. **Quiet hours:** on, and `now`'s minute of day in `[start, end)` → `quiet`. The window wraps past midnight when
   `start > end` and is empty when `start == end` (the commands refuse saving that). `now` is read in the Mac's local
   time.
6. Otherwise `ok`.

The away rule is not part of `Resolve`: the hub applies `phone_mode` after it. "Pause all" on either screen sets or clears both device flags; each screen captions a one-device pause.

## Dual path (Go and Swift)

Both Swift files are in `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/`.

- `NotificationRule.swift` is the Swift port of `Resolve`. `internal/notify/testdata/resolve_vectors.json` (38 cases) is read by `TestNotify04_ResolveMatchesEveryVector` and `NotificationRuleTests.testNotify04_RuleMatchesEveryVector` (NOTIFY-04).
- `NotificationKind.swift` is the Swift twin of the catalog: same order, camelCase case names over the dotted raw values. `internal/notify/testdata/catalog.json` is the golden of the Go catalog, and `NotificationRuleTests` pins the Swift table to it. A kind added in Go fails the Swift tests until the twin follows.

## Tower commands (`internal/notify/commands.go`)

`notify.RegisterCommands(r, linkedPhones, limited)`; `cmd/sync.go` hands it the daemon's `notify.PhoneCounter` and
`notify.PhoneScope`. `make gen-interface` generates the Swift requests (`NotificationsState`,
`NotificationsSetRouteRequest`, …).

| Command | Who | What |
|---|---|---|
| `notifications.get` | everyone | `NotificationsState`: categories, every kind with its catalog flags and effective `mac`/`phone`, the settings, `linked_phones`, `phone_limited_to_agents` |
| `notifications.watch` | everyone | change events on `notification_routes`, `notification_settings` |
| `notifications.set_route {kind_id, device, on}` | the signed Desktop on the socket (`Origin.Desktop`; any other socket caller, such as an agent's process, is refused, as `watchmanact.ownerAllowed`); phone with `permissions`, `device: phone` only | upserts the row from the effective values (the other column keeps its value); refused for a locked kind on the Mac and a device the kind cannot reach |
| `notifications.set_category {category, device, on}` | same | one transaction over every capable kind of the category (locked kinds skipped for the Mac) |
| `notifications.set_settings {…?}` | same | partial update; a hub caller may set only `paused_*`, `quiet_enabled`/`quiet_start_min`/`quiet_end_min`, `phone_mode`; `reminder_minutes`, `quiet_tz` (an IANA zone `time.LoadLocation` loads, `""` clears, `Local` refused) and `mark_imported` are the Mac's |
| `notifications.reset` | Mac (a hub caller with the grant is allowed, the phone has no Reset) | deletes every route row; settings kept |
| `notifications.emit {key, kind_id, title, body, deeplink}` | the signed Desktop on the socket only | `INSERT OR IGNORE` and the 7-day prune; refused for an unknown, non-phone-capable or hub-native kind, an empty key and a field over its cap |

- **Emit caps.** `MaxEmitKeyBytes` 160, `MaxEmitDeeplinkBytes` 200, `MaxEmitTitleRunes` 512, `MaxEmitBodyRunes` 4096. Key and deeplink are counted in bytes as the push encodes them (`EncodedLen`: `/`, `"` and `\` take two, a control character up to six). Both go into the push unclipped, so a notice at the caps still fits the 1 KiB push frame.
- **Refusals** are English sentences that name the cause ("Couldn't change this notification: it is always on for the Mac.").
- **`linked_phones` and `phone_limited_to_agents`** come from the hub, because the tower process has no phone table. While it runs, the hub sets `PhoneCounter` (the sidecar's linked devices) and `PhoneScope` (`true` under MobileSync `workbench_only`). A stopped hub reads 0 and `false`.
- **A count that fails is unknown, not 0.** `PhoneCounter.Count()` returns `(n, ok)`, and `notifications.get` then leaves `linked_phones` out. The Mac reads that as `PhoneCount.unknown` and uses the count for a caption only.

## Limits

- **No per-phone routes.** The iPhone column applies to every linked phone; each phone keeps only its own master
  switch.
- **Mac-detected kinds reach the phone only while the Mac app runs.** Detection stays in the app.
- **Quiet hours use the Mac's time zone.** A phone in another zone sees the window shifted; both screens caption it.
  The hub reads the zone from `quiet_tz`, which the Mac stamps at launch, on a zone change and with each quiet-hours
  save; until it does (or on a host without that zone's tzdata) the hub uses its own local time.
- **The phone's own local notices are ungated:** the recorder's cap and auto-finish notices (`RecorderNotices.swift`).
- **No rules inside a kind** (person, channel, workbench) and no history of sent notifications.
- **`linked_phones` in the `notification_settings` record** refreshes on a settings change or a hub restart, not on a
  link or unlink by itself; the Mac's own count refreshes on its 60 s backstop.
- **An emit that fails is lost for the phone** (by design: a retry would arrive stale).

## Tests

- Go: `go test ./internal/notify` (catalog, vectors, store, commands), `./internal/hub/slices/sources`
  (`work_alert_policy_test.go`, `notice_input_test.go`, `notification_settings_test.go`), `./internal/hub`
  (`notify_rule_test.go`, `notify_phones_test.go`, `chat_turn_watch_test.go`), `./internal/hub/actions/handlers` (`notifications_act`),
  `./internal/hub/state` (ledger carry-over).
- Swift: `make test-swift FILTER='NotificationRuleTests|LegacyNotificationImportTests|NotificationServiceGateTests|NotificationRoutesStoreTests'`;
  Kit `make kit-test FILTER=NotificationSettingsModelTests`; phone `make mobile-test MOBILE_FILTER='NotificationsSettingsWiringTests|NotificationRouterTests'`.
