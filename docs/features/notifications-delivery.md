# Notifications: delivery and screens

How a notice passes the hub to the iPhone, how the Mac app shows and emits notices, and what the two settings screens do. The catalog, the rule, the tables and the tower commands are in [notifications.md](notifications.md).

## The hub (phone side)

See also [go-hub.md](go-hub.md) and [mobile-companion.md](mobile-companion.md).

- **The rule object** is `notifyRule` (`internal/hub/notify_rule.go`), behind the `sources.NotifyRule` interface (`Phone`, `Mode`, `Snapshot`). It reads the tables on every call; a pass takes one `Snapshot`. An unreadable store answers the defaults and logs once per run of failures.
- **Quiet hours use the Mac's zone**: `quiet_tz` when it is set and loads on the host, else the hub's local time. So an always-on host in UTC applies the Mac's hours. A zone that does not load is logged once per value, without its name.
- **Suppressed means dropped.** `KindOfEvent` (`internal/hub/slices/sources/work_alert.go`) maps an alert to its kind. A candidate is gated by `Resolve(kind, phone)` at the moment it would push. A refused one is noted in the work-alert ledger as `muted-<key>` and never pushed later, not even when quiet hours end.
- **A push whose publish failed is decided again on each retry**, so a Pause or quiet hours begun since drop it. An alert already in the zone is never decided again. The payload carries `kind_id`.
- **`agent.chat_answer`** is gated in `chatPushWatch` (`internal/hub/chat_turn_watch.go`) before `Pusher.Enqueue`.
- **The chat's `approval` event never overlaps the Mac's `agent.action_approval`.** The hub reads pending actions of a main chat (conversation `context_type` NULL, a turn id). `WorkbenchNotificationCenter` reads only rows with `agent_actions.context_type = 'project'`, which `newProposalRow` writes only for a call outside the chat surfaces.

### `phone_mode`

- It governs three gates: the slice's `awaySince`, the 30-minute departure window of `pushesWhileAway`, and the pusher's `owner_back` re-check (`modeAway`, read at each send).
- **A switch to `always` is not retroactive.** The owner reads away from the mode's first hub pass (`hub_meta` `notify_always_since`), and only stops that begin at or after it push. A switch made while the hub is down counts from the hub's next pass.
- Switching back to `away` while away behaves like a normal departure: asks still open and never muted push.
- The 20 s stop hold, the 5-minute push freshness and the 7-day alert lifetime apply in both modes.

### The notice input (`internal/hub/slices/sources/notice_input.go`)

It is the second input of the `ask_alert` source and reads the outbox `notification_events`.

- **Watermark** in `hub_meta` `notice_watermark` as `(created_at, key)`, not rowid: the prune lets SQLite reuse rowids. Each pass re-reads 5 minutes before it (`noticeLookback`), so a row another process committed late is not missed. The ledger keeps each row decided once.
- **Skipped at first sight**: a kind the catalog does not know or that cannot reach a phone, and under `workbench_only` any category but `agents`.
- **Noted as seen only, never pushed**: a row older than 5 minutes, one refused by `Resolve(kind, phone)`, or one met while the owner is at the Mac in mode `away`.
- **Pushed** rows become record `ask_alert-ntc-<key>`, event `notice`, payload `kind_id`, `category`, `title`, `body`, `deeplink`, sealed under `K_alert`, published for 7 days. On CloudKit the record saves with its `sig-` signal; on the relay the per-phone `work_alerts_off` (`Eligible`) applies.
- **Freshness counts from the record's first save.** A notice that has not reached the zone yet (no `slice_state` row) is published only while its push is at most 5 minutes old, then skipped for good.
- **`WipeSyncState`** keeps `muted-` rows and carries a recently pushed, unpublished `ntc-` row into the new generation by the same freshness rule.

### The phone's read and write path

- Slice `notification_settings`: one record `notification_settings-tower`, the `notifications.get` result read through `Tower.Call` as the hub. Its `linked_phones` refreshes on a settings change or a hub restart.
- Action `notifications_act`: `{command, params}` for `set_route`, `set_category` and `set_settings`. It needs the grant `permissions`.

## The Mac app

### The gate and the rules store

- **The gate** is `NotificationService.post(_:kind:)` (`WatchtowerDesktop/Sources/Services/NotificationService.swift`). Every `send*` names its `NotificationKind`, and the notice is added only when `NotificationRoutesStore` decides `deliver` for the Mac. `sendTestNotification` skips the routes. PROJ-11 (session notices only while the app is inactive) stays on top of the gate.
- **`NotificationRoutesStore`** (`WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/NotificationRoutesStore.swift`) reads the two tables with GRDB. It re-reads on every `notifications.watch` event and on a 60 s backstop, because GRDB observation never sees the daemon's writes. The backstop also reads `linked_phones`.
- **An unreadable store never silences the Mac.** Until a read succeeds, and when one fails, it decides with the last good state, at first the catalog defaults.
- **The launch's update check waits** in `waitUntilLoaded(timeout:)` for the first read or the import overlay, at most 10 s, then decides with the defaults. So it cannot announce on a paused Mac before the rules are read.
- **The zone stamp.** The store sends `set_settings` with only `quiet_tz` when `notifications.get` answers another zone than `TimeZone.current`, and on `NSSystemTimeZoneDidChange`. Saving quiet hours on the screen carries the zone too. A zone that landed is not sent again in the run; one that did not land is tried on the next pass and logged once per run of failures.
- **Start.** `NotificationRoutesLauncher.start` wires the importer first, so its overlay is in place before the store's first read, then the store and the emitter.
- **Suppressed means dropped here too**: a route-off or quiet `account.update` or `account.plan_limit` is consumed. Only the Mac's pause holds it.

### Emit at detection

- **Every phone-capable kind that is not hub-native is emitted once**, when the Mac first detects it, whatever the Mac decided for itself. The Mac never evaluates the phone decision.
- **Key** = the notice's `request.identifier`; **deeplink** from `NotificationKind.deeplink` (`tab:calendar`, `tab:inbox`, `tab:automations`, `tab:home`). Every later detection or `post` repeats the key, so `INSERT OR IGNORE` and an in-memory set of the last 512 keys keep it one row.
- **`emitOnly(kind:request:)`** hands a notice to the phone without posting it on the Mac: `DigestWatcher`, `MeetingReminderCenter` (the reminder, the still-recording notice), `PlanUsageCenter`, `AccountPurgeCenter`, `WorkbenchNotificationCenter`. They keep holding for the Mac where they hold. `UpdateService` emits nothing: `account.update` is Mac-only.
- **A reused identifier needs its own emit key**, or the phone would get only the first notice. `AutomationRunNotifier` uses `automation.run:<run id>`, `automation.disabled:<automation id>:<run id, else the time>` and `<kind>:summary:<poll time>`. `AutomationPushNotifier` replaces its Mac banner by `automation.not_pushed:<path hash>:<generation>` and emits under a key that also names the refusal's state.
- **No other cap.** `DigestWatcher`'s 5 per poll on the Mac does not cap the phone. There is no `linked_phones` check: the 7-day prune bounds the outbox.
- **A failed emit is logged as a code and not retried**: it would land past the 5-minute freshness. It is recorded in `UserDefaults` `notifications.lastEmitFailureAt`, which the next good emit clears. The screen then shows "Some notices could not be sent to iPhone", unless no iPhone is linked; an unknown count still shows it.

### `account.local_sent`

- `LocalSentWatch` posts it once per outage of the local model, when the outage's first entry appears in `ai_local_sent` (a 30 s poll, since Go writes the list). It names every ticked source, and a click opens Settings → System.
- The outage counts as told (`UserDefaults` `localSent.lastOutageTold`) also when the notice was held back, so it never comes later. At the app's start it is posted only while the outage goes on.

### Import of the old switches

`LegacyNotificationImport` and `LegacyNotificationImporter` (same folder as the store) run once, while `imported_at` is null.

- **Writes**: one `set_settings` (`paused_mac` from `quietHoursEnabled`, `reminder_minutes` from `calendar.reminderMinutes`), one `set_route` (Mac off) per old switch that is off, then `set_settings {mark_imported}`. The writes are upserts, so a retry is safe. The old Pause sets `paused_mac` only, so the phone's agent pushes never go silent by the import. The phone's `notifications.workAlerts` is not imported.
- **Overlay.** Until the import lands, the gate decides with an overlay built from the same mapping. It is cleared only after the store's re-read succeeds.
- **Retries** in the session (5 s doubling to 60 s) and at the next launch. Nothing is written until a read succeeds: importing over an unknown state could undo the owner's edits.
- **The overlay never returns after an import.** Before a good read it applies only while this Mac has never seen the import done (`UserDefaults` `notifications.legacyImportSeen`). Otherwise an unreadable store would put the old Pause back on an owner who changed the rules since.

### The screen

`SidebarDestination.notifications`, last in `toolItems`. What it shows is in the [guide](../guide/features/notifications.md). Rules for a change:

- A locked Mac kind shows "Always on"; a delivery that does not exist is a dimmed chip; a mixed category header chip is dashed.
- Under `phone_limited_to_agents` every non-agent iPhone chip is disabled and the card says why.
- A failed write reverts the control and shows a `WriteErrorBanner`. An answer or a revert lands only while its write is the newest, and a re-read follows once no write is in flight. A failed re-read keeps the screen and says so until the next good one.
- The linked-phone count is the routes store's when it has one, else the last answer's. While it is unknown the caption is hidden.
- `MeetingReminderCenter` reads `reminder_minutes` from the settings for the notification and for the in-app banner.

## The iPhone app

- **Kit.** `WorkAlertPayload.Event` has `notice` (with `kindID`, `category`, `deeplink`); an app without it shows the generic fallback text. `WorkAlertContent` threads a notice as `notice-<category>`.
- **A tap** goes through `AlertDestination.notice(hubID:deeplink:)` (`NotificationRouter.swift`): `tab:calendar` → Calendar, `tab:inbox` → Inbox, `tab:automations` → Workbench, `tab:home`, empty or unknown → Inbox. Each opens the tab at its root.
- **Clean-up.** `DeliveredAlertCleaner` removes a delivered `ntc-` notice after 7 days.
- **Settings → Notifications** is `WatchtowerMobile/Sources/Features/Settings/NotificationsSettingsView.swift` over the Kit's `NotificationSettingsModel` and `NotificationSettingsReader`. They read the `notification_settings` record and write through `notifications_act`.
- **Notifications on this iPhone** is the phone's own master switch: the key `DeviceSettings.workAlerts` (`work_alerts_off` to the hub, the CloudKit subscription). It stays editable in every state.
- **Shared rows**: Pause all is on when either device is paused. By kind lists only categories and kinds a phone can get.
- **Read-only states**: no live connection to the Mac, no `permissions` grant, or a limited organization (`phone_limited_to_agents`, non-agent switches only). Shared rows then show their last known values, disabled, with the reason.
- **A hub without the module** publishes no record. Once the replica holds the hub's heartbeat without the `first_load` capability but no record, the footer asks to update Watchtower on the Mac or the tower. An empty replica keeps the usual footer.
- **Writes.** A failed write reverts the row with an inline error. An unanswered write gives up after 10 minutes and is withdrawn.
