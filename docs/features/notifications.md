# Notifications module — one catalog, a route per kind, shared by the Mac and the iPhone (2026-12-20, board #1327)

Every notification Watchtower can raise is a **kind** in one Go catalog. Each kind has a **route** (Mac on or off,
iPhone on or off), and a few **global rules** sit on top: pause per device, quiet hours, and when the iPhone gets them
(away from the Mac, or always). The settings live in the database. The Mac and every linked iPhone share them: the Mac
edits everything, a phone edits the iPhone column and the global rules.

- Spec: `docs/superpowers/specs/2026-12-20-notifications-module-design.md` (approved, ask #1324).
- Plan: `docs/superpowers/plans/2026-12-20-notifications-module.md` (approved, ask #1328); its "Deviations from spec"
  section is the source of the mechanisms below.
- Layout: `docs/design/mockups/notifications/README.md` (approved, ask #1321).
- Inventory: [docs/inventory/notifications.md](../inventory/notifications.md) (NOTIFY-01…04).
- User guide: [docs/guide/features/notifications.md](../guide/features/notifications.md).

## Architecture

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

- **Go owns the catalog and the rule.** The Mac decides for the Mac; the hub alone decides for the phone. Neither
  decides for the other device.
- **Mac-detected kinds reach the phone through an outbox.** The Mac app hands every phone-capable notice it detects to
  `notifications.emit`; the hub reads the outbox, applies the phone rules and pushes.
- **Hub-native kinds** (the agent alerts and the chat answer) are raised by the hub itself and never emitted by the Mac,
  so no kind is pushed twice.

## Catalog (`internal/notify/catalog.go`)

`notify.Kinds()` is an ordered static registry of 25 kinds; `notify.Categories()` gives the six categories in screen
order: `agents` "Agents & Workbench", `meetings` "Meetings", `briefing` "Briefing & Decisions", `automations`
"Automations", `targets` "Targets", `account` "Account & System". A `Kind` has `ID` (dotted, stable), `Category`,
`Title`, `Caption`, `MacCapable`, `PhoneCapable`, `DefaultMac`, `DefaultPhone`, `LockedMac` and `HubNative`.

| Group | Kinds |
|---|---|
| Hub-native (on for Mac and iPhone) | `agent.ask`, `agent.permission`, `agent.session_stopped`, `agent.session_failed`; `agent.chat_answer` (iPhone only) |
| Both devices, Mac on / iPhone off | `agent.target_done`, `agent.task_needs_you`, `agent.action_approval`, `meeting.reminder`, `meeting.transcript`, `meeting.voices_to_label`, `briefing.ready`, `briefing.decision`, `automation.run`, `automation.disabled`, `automation.not_pushed`, `account.plan_limit` |
| Locked on the Mac (only Pause silences it), iPhone off | `meeting.still_recording`, `account.purge` |
| Mac only | `meeting.call_audio_silent`, `targets.extract`, `account.update`, `account.phone_typing`, `account.board_config`, `account.local_sent` |

The defaults reproduce the behaviour before the module (NOTIFY-03): the iPhone gets only the hub-native kinds, the Mac
gets every kind it can show. The test notification is not a kind and ignores every rule.

**`agent.task_needs_you`** ("Task needs you", 2026-12-25, #1393) says `<task> needs you: <question>` when a held task
starts to need the owner (`targets.needs_owner_at`, stamped by `watchmanact.CheckBlocks`): once per block, and a click
opens the task. A block that is an ask has the ask's own notification and gets no second one; blocks from before the
update send none. It is off for the iPhone until the owner turns it on, so NOTIFY-03's list of kinds that reach the
iPhone by default is unchanged. The question is answered on the Mac in this version. See
[watchman.md](watchman.md#blocks-that-end-by-themselves-watchmanactcheckblocks).

## Storage (migration `00252_notifications.sql`)

- **`notification_routes`** (`kind_id` PK, `mac`, `phone`, `updated_at`) holds overrides only; a kind without a row
  uses its defaults. A row for a kind this build does not know is ignored and kept (a newer build, a removed kind).
  `notifications.reset` deletes every row.
- **`notification_settings`**, one row (`id = 1`): `paused_mac`, `paused_phone`, `quiet_enabled`, `quiet_start_min`
  (default 1320), `quiet_end_min` (default 480), `phone_mode` (`away` | `always`, default `away`),
  `reminder_minutes` (0…60, default 5), `imported_at`, `updated_at`, and `quiet_tz` (migration `00253`: the Mac's IANA
  time zone, `''` until the Mac stamps it). A missing row reads as `notify.DefaultSettings()`.
- **`notification_events`** (`key` PK, `kind_id`, `title`, `body`, `deeplink`, `created_at`) is the outbox of
  Mac-detected notices. `created_at` is `notify.EventTimeLayout` (UTC, milliseconds, fixed width, so text order is
  time order). Every `Emit` prunes rows older than 7 days (`OutboxRetention`) in the same transaction.
- **Always-on hub** (`internal/aoh/journal`): `notification_routes` and `notification_settings` are `Config` (the
  primary's choices travel in the config record); `notification_events` is `HostLocal` (each host's hub pushes the
  notices it detected itself).

`internal/notify/store.go` reads and writes them: `Load`, `SetRoute`, `SetCategory` (every capable kind of the category;
locked kinds are skipped for the Mac), `ApplySettings` (`SettingsPatch`, validated by `ValidatePatch`: values in range,
no empty quiet window), `Reset`, `Emit` (`INSERT OR IGNORE` on `key`), `EventsAfter` (ordered by `(created_at, key)`;
an unparseable row is skipped and logged once). Every write is one short `BEGIN IMMEDIATE` through `tower.Ctx.Write`.

**Pause is per device.** The old Mac Pause imports as `paused_mac` only, so an upgrade never silences the phone's agent
pushes. "Pause all" on either screen sets or clears both flags; each screen captions a one-device pause.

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

The away rule is not part of `Resolve`: the hub applies `phone_mode` after it.

## Dual path (Go ↔ Swift)

`NotificationRule` in `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/NotificationRule.swift` is the
Swift port of `Resolve`; `NotificationKind` (`NotificationKind.swift`) is the Swift twin of the catalog, same order,
camelCase case names (`agentAsk`, `briefingDecision`, `meetingCallAudioSilent`, …) over the dotted raw values.

- `internal/notify/testdata/resolve_vectors.json` (38 cases: wrap-around, boundary minutes, locked plus pause, locked
  plus quiet, an unknown kind, an unknown route row, route off with quiet, `paused_mac` alone on the phone) is read by
  `TestNotify04_ResolveMatchesEveryVector` and `NotificationRuleTests.testNotify04_RuleMatchesEveryVector` (NOTIFY-04).
- `internal/notify/testdata/catalog.json` is the golden of the Go catalog; `NotificationRuleTests` pins the Swift
  `NotificationKind` table to it. A kind added in Go fails the Swift tests until the twin follows.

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
| `notifications.emit {key, kind_id, title, body, deeplink}` | the signed Desktop on the socket only | `INSERT OR IGNORE` + 7-day prune; refused for an unknown, non-phone-capable or hub-native kind, an empty key and a field over its cap (`MaxEmitKeyBytes` 160, `MaxEmitDeeplinkBytes` 200, counted in bytes as the push encodes them (`EncodedLen`: `/`, `"` and `\` take two, a control character up to six) — both go into the push unclipped, so a notice at the caps still fits the 1 KiB push frame —, `MaxEmitTitleRunes` 512, `MaxEmitBodyRunes` 4096) |

Refusal sentences are English and name the cause ("Couldn't change this notification: it is always on for the Mac.",
"Couldn't save quiet hours: the start and end are the same.", …). Concurrent writes from the Mac and a phone: last
write wins; both screens follow the watch.

**`linked_phones` and `phone_limited_to_agents`** come from the hub (plan deviation 4, 8): the tower process has no
phone table, so the hub sets `PhoneCounter` (the sidecar's linked devices) and `PhoneScope` (`true` under MobileSync
`workbench_only`) while it runs; a stopped hub reads 0 and `false`. A count that fails is unknown, not 0:
`PhoneCounter.Count()` returns `(n, ok)` and `notifications.get` then leaves `linked_phones` out (the Mac reads that
as `PhoneCount.unknown`). The Mac uses the count for a caption only.

## The hub (phone side)

Detail in [go-hub.md](go-hub.md) ("Notification settings from the phone") and
[mobile-companion.md](mobile-companion.md) ("Work alerts and pushes").

- **The rule object.** `internal/hub/notify_rule.go` (`notifyRule`, the `sources.NotifyRule` interface: `Phone`,
  `Mode`, `Snapshot`) reads the tables on every call (a pass takes one `Snapshot`); quiet hours in the Mac's time
  zone: `quiet_tz` when set and loadable on the host, else the hub's local time (a zone that does not load is logged
  once per value, without its name), so an always-on host in UTC applies the Mac's 22:00–08:00; an unreadable store
  answers the defaults and logs once per run of failures (a good read resets it).
- **Hub-native alerts** (`slices/sources/work_alert.go`): `KindOfEvent` maps `ask`, `permission`, `session_stopped`
  (also goal reached and check-in), `session_failed`, `chat_answer` to their kinds. A candidate is gated by
  `Resolve(kind, phone)` at the moment it would push. A refused one is noted in the work-alert ledger as
  `muted-<key>` (seen, never pushed) and never pushed later: **suppressed means dropped**, not held until quiet hours
  end. A push whose publish failed (marked pushing, no `slice_state` record yet) is decided again on each retry, so a
  Pause, a route turned off or quiet hours begun since drop it the same way; an alert already in the zone is never
  re-decided, so it is never muted and deleted. The payload gains `kind_id` (omitempty).
- **`agent.chat_answer`** is gated in `chatPushWatch` (`internal/hub/chat_turn_watch.go`) before `Pusher.Enqueue`.
  Its `approval` event (a main-chat action waiting for the owner) never overlaps the Mac's `agent.action_approval`:
  the hub reads pending actions of a main chat (conversation `context_type` NULL, a turn id), the Mac's
  `WorkbenchNotificationCenter` only rows with `agent_actions.context_type = 'project'`, which `newProposalRow` writes
  only for a call off the chat surfaces (a workbench session's); a chat's row keeps the chat's own context.
- **`phone_mode`** governs all three away gates: the slice's `awaySince`, the 30-minute departure window of
  `pushesWhileAway`, and the pusher's `owner_back` re-check (`modeAway`, read at each send). Under `always` the owner
  reads away from the mode's first pass (`hub_meta` `notify_always_since`); only stops that begin at or after it push,
  so a switch is **not retroactive**. A flip to `always` made while the hub is down counts from the hub's next pass,
  not from the flip. Switching back to `away` while away behaves like a normal departure (still-open,
  never-muted asks push). The 20 s stop hold, the 5-minute push freshness and the 7-day alert lifetime stay.
- **The notice input** (`slices/sources/notice_input.go`, the second input of the `ask_alert` source): reads
  `notification_events` after a watermark kept in `hub_meta` `notice_watermark` as `(created_at, key)` (not rowid:
  the prune lets SQLite reuse rowids), re-reading 5 minutes before it (`noticeLookback` = `alerts.Freshness`) so a row
  another process committed late is not missed; the ledger keeps each row decided once. At a row's first sight it is
  skipped if the catalog does not know it or it is not phone-capable, or (under `workbench_only`) not of category
  `agents`; it is noted seen-only when older than 5 minutes, refused by `Resolve(kind, phone)`, or met while the owner
  is at the Mac (phone mode `away`); else it is pushed. A pushed row becomes record `ask_alert-ntc-<key>`, event
  `notice`, payload `kind_id`, `category`, `title`, `body`, `deeplink`, sealed under `K_alert`, published for 7 days.
  On CloudKit it saves with its `sig-` signal; on the relay the pusher's per-phone `work_alerts_off` (`Eligible`)
  applies. The pusher counts its freshness from the record's first save, so a pushed notice that has not reached the
  zone (no `slice_state` row: the publish failed, the Mac slept, the owner came back first) is published only while
  its push is at most 5 minutes old and skipped for good after; `WipeSyncState` carries over by the same rule. `WipeSyncState` keeps `muted-` rows and carries a recently pushed, unpublished `ntc-` row into the new
  generation.
- **`notification_settings` slice** (one record `notification_settings-tower`, the `notifications.get` result read
  through `Tower.Call` as the hub) and **`notifications_act` action** (`{command, params}`, lists `set_route`,
  `set_category`, `set_settings`, grant `permissions`): the phone's read and write path (plan deviation 2). The
  record's `linked_phones` refreshes on a settings change or a hub restart.

## The Mac app

- **The gate.** `NotificationService.post(_:kind:)` (`WatchtowerDesktop/Sources/Services/NotificationService.swift`):
  every `send*` names its `NotificationKind`; the notice is added when `NotificationRoutesStore` decides `deliver` for
  the Mac. It replaced every old `UserDefaults` check (`notifyDecisions`, `notifyDailySummary`,
  `projects.notifications`, `planUsage.notifications`, `notifyMeetingReminders`, `transcription.voiceNotifications`,
  `quietHoursEnabled`). `sendTestNotification` skips the routes. PROJ-11 (session notices only while the app is
  inactive) stays on top of the gate. `sendTrackNotification` and `sendTrackUpdateNotification` are removed.
- **`NotificationRoutesStore`** (`WatchtowerCore/Services/Notifications/NotificationRoutesStore.swift`) reads the two
  tables with GRDB and re-reads on every `notifications.watch` change event and on a 60 s backstop, which also reads
  `linked_phones` through `notifications.get` (plan deviation 3: GRDB observation never sees the daemon's writes).
  Until a read succeeds, and when one fails, it decides with the last good state, at first the catalog defaults: an
  unreadable store never silences the Mac (failure logged once per run of failures). `waitUntilLoaded(timeout:)`
  returns once a read applied or the import overlay is set: the launch's update check waits there (10 s, then decides
  with the defaults, failing open), so it cannot announce on a paused Mac before the rules are read. The phone count
  is a `PhoneCount` (`unread`, `known(n)`, `unknown`): a failed count is unknown, never zero. The store also stamps
  the Mac's zone: when a good `notifications.get` answers a `quiet_tz` other than `TimeZone.current`, and on
  `NSSystemTimeZoneDidChange` (observed while the store runs, stopped by `stop()`), it sends `set_settings` with only
  `quiet_tz`; a zone that landed is not sent again in the run, and a stamp that did not land (the hub unreachable,
  or an unsigned dev build's socket refusing the Mac's writes) fails open and is tried again on the next pass (the
  60 s backstop, a watch re-read, a zone change), logged once per run of failures for that zone. Saving quiet hours on the screen
  carries the zone too, so a fresh install stamps at once. The app wires the
  importer (first, so its overlay is in place before the store's first read), the store and the emitter through one
  call, `NotificationRoutesLauncher.start`; a second start stops the previous importer.
- **Emit at detection** (plan deviations 12, 13). Every phone-capable, non-hub-native notice is emitted once, when the
  Mac first detects it, whatever the Mac decided: key = the notice's `request.identifier`, deeplink from the kind
  (`NotificationKind.deeplink`: `tab:calendar`, `tab:inbox`, `tab:automations`, `tab:home`). Centers that hand a notice
  to the phone without posting it on the Mac (`DigestWatcher`, `MeetingReminderCenter` for the reminder and the
  still-recording notice, `PlanUsageCenter`, `AccountPurgeCenter`, `WorkbenchNotificationCenter`) emit through
  `emitOnly(kind:request:)` and keep holding for the Mac where they hold; `UpdateService` emits nothing
  (`account.update` is Mac-only). Every re-detection and the later `post` repeat the key, so `INSERT OR IGNORE` and
  an in-memory set of the last 512 keys keep it one row. A `send*` whose identifier is a Mac "replace" id (reused so a
  newer banner replaces the older one) passes its own emit key per occurrence instead, or the phone would get only the
  first: the automations use `automation.run:<run id>`, `automation.disabled:<automation id>:<run id, else the
  disable's time>` and `<kind>:summary:<poll time>` (`AutomationRunNotifier`); the "N automations were disabled"
  summary is an `automation.disabled` notice. "Automation not pushed" (`AutomationPushNotifier`) replaces its Mac banner
  by `automation.not_pushed:<path hash>:<generation>` and emits under a key that also names the refusal's state. The holding centers keep key = identifier (deviation 13).
  `DigestWatcher`'s 5-per-poll Mac cap does not cap the phone: the tail is emitted too. There is no `linked_phones`
  check: the 7-day prune bounds the outbox. The Mac never evaluates the phone decision.
- **`account.local_sent`** ("Ticked data is being sent") is posted by `LocalSentWatch`, once per outage of the local
  model, when the outage's first entry appears in `ai_local_sent` (a 30 s poll, since Go writes the list). The outage
  counts as told (`UserDefaults` `localSent.lastOutageTold`) also when the notice was held back, so it never comes
  later. At the app's start it is posted only while the outage goes on. It names every ticked source; a click opens
  Settings → System.
- **A failed emit** is logged as a code, not retried (it would land past the 5-minute freshness), and recorded in
  `UserDefaults` `notifications.lastEmitFailureAt`, which a successful emit clears. The screen shows "Some notices could
  not be sent to iPhone · <time>" unless no iPhone is linked (an unknown count still shows it). The screen's count is
  the routes store's when it has one (fresher while the screen stays open; a change re-reads the screen), else the
  last answer's; while unknown the "N iPhones linked" caption is hidden.
- **Suppressed means dropped on the Mac too** where a center consumes: a route-off or quiet `account.update` or
  `account.plan_limit` is consumed; only the Mac's pause holds.
- **`MeetingReminderCenter`** reads `reminder_minutes` from the settings for the notification and the in-app banner.
- **One-time import of the old switches** (`LegacyNotificationImport`, `LegacyNotificationImporter`). When
  `imported_at` is null the app sends one `set_settings` (`paused_mac` from `quietHoursEnabled`, `reminder_minutes`
  from `calendar.reminderMinutes`), one `set_route` (Mac off) per old switch that is off (`projects.notifications` →
  every Mac-capable `agent.*` kind), then `set_settings {mark_imported}`. The old Pause maps to `paused_mac` only;
  `paused_phone` stays off. The phone's `notifications.workAlerts` is not imported. Until the import lands the gate
  decides with an overlay built from the same mapping (plan deviation 10), so the first launch neither drops nor adds a
  notice. A failed attempt retries **within the session** (backoff 5 s doubling to 60 s) and again at the next launch;
  the writes are upserts. A failed first database read moves the read into the retry loop; nothing is written until a
  read succeeds (importing over an unknown state could undo the owner's edits), and a good read that finds
  `imported_at` set clears the overlay. Until that read the old keys' overlay applies only while this Mac has never
  seen the import done (`UserDefaults` `notifications.legacyImportSeen`, set once an import lands or a read finds
  `imported_at`): an unreadable store never re-imposes the old Pause on an owner who changed the rules after the
  import. The overlay is cleared only after the routes store's re-read succeeds; a failed re-read keeps it and the next
  attempt (which writes nothing) tries again. A failed read is logged once per run of failures. The old keys
  stay until a later release.
- **The screen.** `SidebarDestination.notifications` (icon `bell`), last in `toolItems` after MCP Server (plan
  deviation 1), built from DesignKit per the layout: a General card (Pause all notifications with the Mac-only
  caption "Paused on this Mac only. Turn off, then on, to pause everywhere.", Quiet hours with "In this Mac's time.",
  Send to iPhone **When I'm away from this Mac** / **Always** with the linked-phone caption and the emit-failure line,
  Remind before a meeting, Send Test Notification) and one card per category with **Mac** and **iPhone** chips per row
  and on the header (dashed when mixed), "Always on" in place of a locked Mac chip, dimmed chips where a delivery does
  not exist, and **Reset to defaults**. Under `phone_limited_to_agents` every non-agent iPhone chip is disabled and the
  card says "Your organization limits iPhone notifications to agent alerts." A failed write reverts the control and
  shows a `WriteErrorBanner`. Edits apply in order: an answer or a revert lands only while its write is the newest,
  and a re-read follows once no write is in flight. A failed re-read keeps the screen and shows "Couldn't refresh
  notification settings." until the next good read. Settings → Features → Notifications is one row, "Notifications moved to the sidebar",
  with **Open**.

## The iPhone app

- **Kit.** `WorkAlertPayload.Event` gains `notice` (with `kindID`, `category`, `deeplink` decoded if present); an older
  app shows the generic fallback text. `WorkAlertContent` threads a notice as `notice-<category>`. `AlertDestination`
  gains `.notice(hubID:deeplink:)` (`NotificationRouter.swift`).
- **Deeplinks map to the phone's tabs** (plan deviation 11): `tab:calendar` → Calendar, `tab:inbox` → Inbox,
  `tab:automations` → Workbench, `tab:home`, empty or unknown → Inbox; each opens the tab at its root.
- **Clean-up.** `DeliveredAlertCleaner` (`NotificationRouter.swift`) removes a delivered `ntc-` notice by age, 7 days
  (plan deviation 9).
- **Settings → Notifications** (`WatchtowerMobile/Sources/Features/Settings/NotificationsSettingsView.swift` over the
  Kit's `NotificationSettingsModel` and `NotificationSettingsReader`, which read the `notification_settings` record and
  write through `notifications_act`):
  - **Notifications on this iPhone** is the old **When work stops** switch, relabelled: the same
    `DeviceSettings.workAlerts` key and behaviour (`work_alerts_off` to the hub, the CloudKit subscription). It stays
    editable in every state.
  - **For all devices**: **Pause all** (on when either device is paused; captions "Paused on the Mac only." /
    "Paused on iPhones only."), **Quiet hours** (the row reads "Off" while off, else "22:00 – 08:00"; caption "In this
    Mac's time."), **Send to iPhone** ("When away from Mac" / "Always").
  - **By kind**: one row per category with a phone-capable kind ("Off" or "N of M"); Targets, with no such kind, is
    hidden. The drill-in has one iPhone switch per phone-capable kind; Mac-only kinds are not listed.
  - **Read-only states**: no live connection to the Mac → "Connect to your Mac to change these."; no `permissions`
    grant → "This iPhone can view these settings but not change them." Shared rows show their last known values,
    disabled. A hub that predates the module publishes no record: once the replica holds the hub's heartbeat without the
    `first_load` capability (#3549) but no record, the footer is "Update Watchtower on your Mac" ("…on your tower" on a server); an empty replica keeps the
    usual footer. The By kind card is hidden while there is no record. A failed write reverts the row with an inline
    error; an unanswered write gives up after 10 minutes and is withdrawn.
  - Under `phone_limited_to_agents` the non-agent switches are disabled with "Your organization limits iPhone
    notifications to agent alerts."

## v1 limits

- **No per-phone routes.** The iPhone column applies to every linked phone; each phone keeps only its own master
  switch.
- **Mac-detected kinds reach the phone only while the Mac app runs.** Detection stays in the app (ask #1320); moving it
  into the daemon is later work.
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
