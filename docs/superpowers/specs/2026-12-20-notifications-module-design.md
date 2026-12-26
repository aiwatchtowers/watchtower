# Notifications module — design

**Board:** #1327 · **Layout:** [docs/design/mockups/notifications/README.md](../../design/mockups/notifications/README.md) · **Status:** approved (ask #1324)

## Intent

Watchtower users get notifications on the Mac and the iPhone. Today they cannot control them well:

- On the Mac, eight switches cover some of about twenty-two kinds.
- On the iPhone, one switch covers the agent alerts, and no other kind ever reaches the phone.

This module gives every user one place to choose where each kind of notification goes: the Mac, the iPhone, both, or neither. On top of that come a few global rules: pause, quiet hours, and when the iPhone gets them. This is a product feature for all users, not tuned to the owner (ask #1317).

## Goals

- **One catalog.** One catalog of every notification kind, grouped in categories and owned by the Go backend.
- **A route per kind.** Each kind has its own route: Mac on or off, iPhone on or off.
- **Global rules.** Pause (as today), quiet hours (new), and a mode for sending to the iPhone: only when the owner is away from this Mac (today's rule) or always.
- **Shared settings.** The settings live in the database and are shared by the Mac and every linked iPhone. Either one can change them: the Mac changes everything, and the iPhone changes the iPhone column and the global rules.
- **Any kind can reach the phone.** Any kind the catalog marks phone-capable can reach the iPhone, not only agent alerts.
- **A rail item.** A new **Notifications** item in the Mac rail's tools group. The old Settings page points to it.
- **Upgrades change nothing.** After an upgrade, every user gets exactly the notifications they got before. Existing switches are carried over.

## Non-goals (v1)

- **No rules inside a kind** (ask #1318): no filters by person, channel, priority or workbench.
- **No history or notification centre.** Nothing lists the notifications already sent.
- **No per-phone routes.** The iPhone column applies to every linked phone. Each phone keeps only its own master switch.
- **The phone's own local notices stay ungated.** These are the recorder's cap and auto-finish notices (`RecorderNotices.swift`). They are about a recording running on that phone.
- **Detection does not move into the daemon** (ask #1320). Kinds the Mac app detects reach the phone only while the app runs.

## Anti-goals

- **Silence after an upgrade.** It would be a failure if an upgrade silently stops a notification someone relied on.
- **Noise after an upgrade.** It would also be a failure if it starts a phone buzzing with new kinds nobody chose.
- **Disagreeing evaluators.** It would be a failure if the Mac and the hub disagree on whether a kind is on. One rule, pinned by shared vectors (see Dual path).

## Current state (recon)

- **The Mac posts everything.** The Desktop app posts every Mac notification through `NotificationService` (`WatchtowerDesktop/Sources/Services/NotificationService.swift`), mostly after polling the database or CLI output that the daemon writes. Go never posts a macOS notification.
- **Mac settings are in `UserDefaults`.**
  - The keys are `quietHoursEnabled` (Pause), `notifyDecisions`, `notifyDailySummary`, `projects.notifications`, `planUsage.notifications`, `notifyMeetingReminders`, `calendar.reminderMinutes` and `transcription.voiceNotifications`.
  - Automations have no switch on purpose (R-P3-17).
  - "Meeting ended — still recording" is always on, and only Pause silences it.
  - `sendTrackNotification` and `sendTrackUpdateNotification` have no callers.
- **Phone alerts come from the hub.**
  - The source is `internal/hub/slices/sources/work_alert.go`: events `ask`, `permission`, `session_stopped` and `session_failed`, plus `chat_answer`.
  - An alert is raised only while the owner is away (`platform.Away`).
  - It is sealed as class `alert` (`secure.WorkAlertFields`) and pushed by `internal/hub/alerts.Pusher`.
  - A phone's master switch is `DeviceSettings.workAlerts`, which reaches the Mac as `work_alerts_off`.
  - On the Kit side, `WorkAlertPayload.Event` is a closed enum, and an unknown payload falls back to generic text.

## Approaches

These were laid out in conversation; the owner picked **A** (ask #1319).

- **A — catalog and settings in Go, shared (chosen).**
  - Kinds are registered in Go and settings are stored in the database.
  - The Desktop gate and the hub read the same rule.
  - Tower commands let both the Mac and the phone read and edit the settings.
  - Cost: the most work up front.
- **B — settings stay in the Mac app, which decides for the phone.** This is faster, but the phone cannot edit the settings, and events raised in Go bypass the gate. It gives two sources of truth.
- **C — the hub pushes everything and the phone filters.** CloudKit subscription pushes display without the app. Dropping them in the extension needs Apple's notification-filtering entitlement. It also wastes relay quota.

## Design

### 1. Catalog (`internal/notify`)

**The `Kind` record.** A static, ordered registry. Each `Kind` has these fields:

- `ID`, stable and dotted, such as `agent.ask`
- `Category`
- `Title` and `Caption`, the English UI strings
- `MacCapable` and `PhoneCapable`
- `DefaultMac` and `DefaultPhone`
- `LockedMac`: always on for the Mac, and only Pause silences it

**Categories, in order:** `agents`, `meetings`, `briefing`, `automations`, `targets`, `account`.

**Kinds.** Defaults reproduce today's behaviour (ask #1320: only agent alerts on the iPhone, as today).

| ID | Category | Mac | iPhone | Default Mac / iPhone | Notes |
|---|---|---|---|---|---|
| `agent.ask` | agents | ✓ | ✓ | on / on | the Desktop's agentAsks and askOpened notices, and the hub's `ask` |
| `agent.permission` | agents | ✓ | ✓ | on / on | the Desktop's needsApproval notice, and the hub's `permission` |
| `agent.session_stopped` | agents | ✓ | ✓ | on / on | stopped, finished, goal reached, check-in |
| `agent.session_failed` | agents | ✓ | ✓ | on / on | |
| `agent.target_done` | agents | ✓ | ✓ | on / off | |
| `agent.action_approval` | agents | ✓ | ✓ | on / off | |
| `agent.chat_answer` | agents | — | ✓ | — / on | the hub's `chat_answer` |
| `meeting.reminder` | meetings | ✓ | ✓ | on / off | the minutes live in the settings |
| `meeting.still_recording` | meetings | ✓ | ✓ | locked / off | |
| `meeting.call_audio_silent` | meetings | ✓ | — | on / — | the notice is withdrawn when audio returns |
| `meeting.transcript` | meetings | ✓ | ✓ | on / off | covers ready and failed |
| `meeting.voices_to_label` | meetings | ✓ | ✓ | on / off | still also needs Voice recognition |
| `briefing.ready` | briefing | ✓ | ✓ | on / off | |
| `briefing.decision` | briefing | ✓ | ✓ | on / off | |
| `automation.run` | automations | ✓ | ✓ | on / off | finished, and the summary |
| `automation.disabled` | automations | ✓ | ✓ | on / off | |
| `targets.extract` | targets | ✓ | — | on / — | covers ready and failed |
| `account.plan_limit` | account | ✓ | ✓ | on / off | |
| `account.purge` | account | ✓ | ✓ | locked / off | |
| `account.update` | account | ✓ | — | on / — | |
| `account.phone_typing` | account | ✓ | — | on / — | |
| `account.board_config` | account | ✓ | — | on / — | |

**Test notifications.** The test notification is not a kind. It ignores every rule, as today.

### 2. Storage

There is one goose migration, mirrored into `schema.sql` and `TestAllTablesExist`, with the golden files regenerated.

**`notification_routes`** holds overrides only. A kind with no row uses its defaults.

```sql
CREATE TABLE notification_routes (
  kind_id    TEXT PRIMARY KEY,
  mac        INTEGER NOT NULL CHECK (mac IN (0,1)),
  phone      INTEGER NOT NULL CHECK (phone IN (0,1)),
  updated_at TEXT NOT NULL
);
```

**`notification_settings`** is a single row.

```sql
CREATE TABLE notification_settings (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  paused_mac       INTEGER NOT NULL DEFAULT 0 CHECK (paused_mac IN (0,1)),
  paused_phone     INTEGER NOT NULL DEFAULT 0 CHECK (paused_phone IN (0,1)),
  quiet_enabled    INTEGER NOT NULL DEFAULT 0 CHECK (quiet_enabled IN (0,1)),
  quiet_start_min  INTEGER NOT NULL DEFAULT 1320 CHECK (quiet_start_min BETWEEN 0 AND 1439),
  quiet_end_min    INTEGER NOT NULL DEFAULT 480  CHECK (quiet_end_min BETWEEN 0 AND 1439),
  phone_mode       TEXT    NOT NULL DEFAULT 'away' CHECK (phone_mode IN ('away','always')),
  reminder_minutes INTEGER NOT NULL DEFAULT 5 CHECK (reminder_minutes BETWEEN 0 AND 60),
  imported_at      TEXT,
  updated_at       TEXT NOT NULL
);
```

**Rows the reader does not know.** A route row whose `kind_id` the reader does not know is ignored and kept. It comes from a newer build or from a removed kind.

**`notification_events`** is the outbox for Mac-detected kinds that go to the phone (see §5).

```sql
CREATE TABLE notification_events (
  key        TEXT PRIMARY KEY,
  kind_id    TEXT NOT NULL,
  title      TEXT NOT NULL,
  body       TEXT NOT NULL,
  deeplink   TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
```

The key is the producer's idempotency key. **Pruning:** `notifications.emit` deletes rows older than 7 days in the same transaction as its insert, so the table never outgrows a week of notices, whether or not a hub reads it. The Desktop calls `emit` only while `linked_phones > 0`.

**Pause has a device scope.** The old Pause silenced only the Mac. Importing it into one shared flag would silently stop the phone's agent pushes after an upgrade, the anti-goal above. So pause is stored per device. **Pause all notifications** on either screen sets or clears both flags. When only `paused_mac` is set (an imported old Pause), the row reads on, with the caption "Paused on this Mac only. Turn off, then on, to pause everywhere." The iPhone's **Pause all** row follows the same rule. It reads on when either flag is set; when only one is set, it carries the caption "Paused on the Mac only." or "Paused on iPhones only.", and turning it off clears both flags.

### 3. The rule (`notify.Resolve`)

The rule is a pure function: `Resolve(kind, device, now, settings, routes) → Decision{Deliver bool, Reason}`. The reason is one of `paused`, `route_off`, `quiet`, `not_capable` or `ok`. The checks run in order:

1. **Pause.** If the device's pause flag (`paused_mac` or `paused_phone`) is set, the answer is `paused`. This holds for every kind, locked kinds included.
2. **Capability.** If the kind cannot go to this device, the answer is `not_capable`.
3. **Locked kinds.** If the device is the Mac and the kind is `LockedMac`, the answer is `ok`. Quiet hours do not apply.
4. **Route.** If the route for this device is off, the answer is `route_off`.
5. **Quiet hours.** If quiet hours are on and `now` (the Mac's local time) falls in the window, the answer is `quiet`.
   - The window runs from `start` up to, but not including, `end`.
   - When `start > end` the window wraps past midnight.
   - `start == end` means an empty window. The UI refuses to save it.
6. **Otherwise** the answer is `ok`.

**The away rule is not part of `Resolve`.** The hub applies it after `Resolve`: when `phone_mode = 'away'`, it uses today's `platform.Away` and `pushesWhileAway` rules; when `phone_mode = 'always'`, it skips the away check. The 20-second stop hold and the 7-day alert lifetime stay.

**Dual path.** Swift has a port in `WatchtowerCore` (`NotificationRule`). Both the Go and Swift tests read the same `internal/notify/testdata/resolve_vectors.json`, at least 30 cases. The cases include wrap-around, the boundary minutes, locked plus pause, locked plus quiet, an unknown kind, and route off with quiet.

### 4. Tower commands

Reading (`notifications.get`) is open to every linked phone. The `set_*` and `reset` commands from a phone need the `permissions` grant, the same one `watchman.settings_set` requires (my call: these are the owner's shared settings). A phone without that grant shows the shared rows read-only, with the footer "This iPhone can view these settings but not change them." Its own device switch stays editable. All commands carry `ChangeTables` and `Watch` on the two tables, and replicated to the phone. `make gen-interface` regenerates the Swift.

- **`notifications.get` (read).** It returns:
  - the catalog: categories and kinds with titles, captions and capabilities;
  - the effective route of every kind;
  - the settings;
  - `linked_phones`, a count.
- **`notifications.set_route {kind_id, device: mac|phone, on}`.**
  - It is refused for a locked kind on the Mac and for a device the kind does not support. The phone may set only `device: phone`.
  - It upserts the row from the effective values, so the other column keeps its current value.
- **`notifications.set_category {category, device, on}`.** One transaction over every capable, unlocked kind in the category.
- **`notifications.set_settings {paused_mac?, paused_phone?, quiet_enabled?, quiet_start_min?, quiet_end_min?, phone_mode?, reminder_minutes?}`.**
  - It takes a partial update.
  - It refuses quiet hours with `start == end`, and values out of range.
- **`notifications.reset`.** Deletes every route row. The settings are kept.
- **`notifications.emit {key, kind_id, title, body, deeplink}`.**
  - Mac socket only.
  - It inserts with `INSERT OR IGNORE` on `key`, so it is idempotent.
  - It is refused for an unknown or non-phone-capable kind.

**Concurrency.** A write is one short `BEGIN IMMEDIATE` transaction. When the phone and the Mac change the same kind at once, the last write wins. Both screens follow the table watch.

### 5. Getting a kind to the phone

**Hub-native kinds.** These are `agent.ask`, `agent.permission`, `agent.session_*` and `agent.chat_answer`.

- **The ask, permission and session events** are raised by the `work_alert.go` slice source. It maps each event to its kind. Before raising an alert, it calls `Resolve(kind, phone, …)`.
- **The chat answer** is not a slice record. `chatPushWatch` (`internal/hub/chat_turn_watch.go`) enqueues it straight on the pusher. The `Resolve(agent.chat_answer, phone, …)` gate goes there, before `Pusher.Enqueue`.
- **The payload** gains `kind_id` (additive). The Kit enum stays as it is.

**The away rule sits in three places today**, and `phone_mode` governs all three:

- the slice's `awaySince` check;
- the 30-minute departure window of `pushesWhileAway`;
- the pusher's re-check before every send and retry, which expires a push `owner_back`.

With `phone_mode = 'always'` all three are skipped. The pusher reads the current `phone_mode` from the settings at each send, so it is not frozen into the item. A switch flip affects only alerts raised after it. Open asks and stops already waiting at the Mac are not pushed retroactively (my call: a backfill burst is noise).

**Suppressed means dropped, not held** (my call). An alert that `Resolve` refuses (`paused`, `quiet`, `route_off`) is recorded as seen in the slice's ledger and is never pushed later. When quiet hours end, nothing arrives late: the alert would be past the pusher's 5-minute freshness anyway. The item itself stays in the app (the ask list, the session) for whenever the owner looks. The same holds for outbox notices: the watermark moves past a refused row.

**Mac-detected kinds** — everything else that is phone-capable:

1. The Desktop builds the notice and checks the Mac route as usual.
2. Independently, when the phone route resolves to deliver, it calls `notifications.emit`.
3. The **existing** `ask_alert` slice source (`work_alert.go`) gains a second input. The publisher works per slice kind, so a separate source of the same kind is not an option. That input reads the rows of `notification_events` newer than a watermark kept in hub meta. For each row it checks `Resolve(kind, phone, now)` and the away rule.
4. It raises an `ask_alert`-class record `ntc-<key>` with the new payload event `notice`:
   - `kind_id`, `category`, `title`, `body`, `deeplink`
   - sealed under `K_alert`
   - pushed by the existing pusher, with the per-phone `work_alerts_off` still honoured.
5. **Freshness.** As for agent alerts, a row older than 5 minutes when the hub first sees it is not pushed. This covers a hub restart and a long time away.
6. **Both transports.** On a CloudKit hub, a `ntc-` record is saved with its `sig-` signal, as an ask alert is, so the phone's query subscription fires. The phone's own switch works there as today: off removes the subscription, and `SharedAlertPoster` posts nothing. On the relay, the pusher's per-phone `work_alerts_off` check (`Eligible`) applies.

**Phone (Kit and app):**

- **Kit.** `WorkAlertPayload.Event` gains `notice`. Phones on an older app version fail to decode it and show the existing generic text. That is acceptable.
- **Content.** `WorkAlertContent` maps `notice` to its title and body, with the thread `notice-<category>`.
- **Destination.** `AlertDestination` gains `.notice(deeplink)`, which opens the app on the tab the deeplink names: Calendar, Inbox, Automations or Home.
- **Clean-up.** `DeliveredAlertCleaner` removes a delivered `ntc-` alert when its record leaves the replica, after the 7-day lifetime.
- **Shared-scope hubs.** `SharedAlertPoster` handles `notice` the same way it handles the other events.

### 6. The Mac app

**The gate.**

- `NotificationService.post` takes a `NotificationKind`, and every `send*` passes one.
- The gate reads a `NotificationRoutesStore`: a GRDB observation of the two tables and an in-memory snapshot. It calls `NotificationRule`.
- It replaces every `UserDefaults` check listed under Current state.
- The session-notice rule of PROJ-11, which posts only while the app is inactive, stays on top of the gate.

**When the store is unreadable** — the tables are missing or a read fails — the gate uses the catalog defaults and logs the error once. Failing open means notifications still show.

**One-time import of the old switches**, on the first launch of the new version:

1. If `imported_at` is null, the app reads the old keys.
2. It sends one `set_settings` plus one `set_route` per switch that is off. `projects.notifications` maps to every `agent.*` Mac route. The old Pause (`quietHoursEnabled`) maps to `paused_mac` only; `paused_phone` stays off, so phone pushes continue as before the upgrade.
3. It then writes `imported_at`.
4. If the import fails, it retries at the next launch. The old keys stay until a later release.
5. The phone's `notifications.workAlerts` is not imported. It stays as that phone's master switch.

**Meeting reminder minutes.** `MeetingReminderCenter` reads `reminder_minutes` from the settings. It also drives the in-app banner, as today.

**The rail item.** `SidebarDestination.notifications`, icon `bell`, sits in `toolItems` after workbench. The screen follows the layout doc, built from DesignKit. Settings → Features → Notifications becomes one row: "Notifications moved to the sidebar" with an **Open** button.

**Removed.** `sendTrackNotification` and `sendTrackUpdateNotification` (no callers).

### 7. The iPhone app

- Settings → Notifications follows the layout doc. It reads `notifications.get` and edits through the `set_*` commands over the live link.
- The **Notifications on this iPhone** switch is today's `DeviceSettings.workAlerts`, relabelled. Its key and its behaviour do not change.
- **While the phone has no live connection to its Mac**, the shared rows show their last known values and are disabled. The footer reads "Connect to your Mac to change these." Only the device switch stays editable.

## Failure paths

| Path | Outcome | Test |
|---|---|---|
| A `set_*` fails: the socket is down or the command is refused | The Mac screen reverts the control and shows a `WriteErrorBanner`; the phone shows an inline error and reverts | Swift VM tests with a failing client, both apps |
| The phone and the Mac write the same kind at once | Last write wins; both screens refresh from the watch | Go test with two concurrent `set_route` calls; the row is consistent |
| `emit` fails: the daemon is down | Logged as a code; the Mac banner is unaffected; not retried. A retry would land past the 5-minute freshness and be dropped anyway, and with the daemon down the hub cannot push either. The Notifications screen shows "Some notices could not be sent to iPhone" with the time of the last failure until the next success. The failure time is kept in the Desktop's `UserDefaults` (`notifications.lastEmitFailureAt`), so it survives a restart, and a successful `emit` clears it | Swift test: the failure does not block `post`, and it sets the screen's notice |
| The old Pause was on before the upgrade | `paused_mac` set, `paused_phone` off; the phone's agent pushes continue exactly as before | Swift import test; Go vector: `paused_mac` alone does not stop a phone alert |
| `emit` is repeated for one event | `INSERT OR IGNORE`, so there is one alert | Go test |
| The hub restarts with outbox rows | Rows past 5 minutes are skipped; the watermark is persisted in hub meta | Go test |
| A route row for an unknown kind | Ignored and kept | Go and Swift vectors |
| The routes cannot be read on the Mac | Defaults are used, the error is logged once, nothing is silenced | Swift test |
| The import fails part-way | `imported_at` is not set; it retries at the next launch; the upserts are idempotent | Swift test with a failing client on the second call |
| A phone on an older app version gets `notice` | Generic text (the existing fallback) | Existing Kit decode test, plus a `notice` case on the new version |
| Quiet hours crossing midnight, or a time-zone change | Evaluated at send time in the Mac's local time; both screens caption the window "in this Mac's time". A phone travelling in another time zone sees the window shifted, which is a v1 limit | Vectors |

## Behaviour inventory

New file `docs/inventory/notifications.md`:

- **NOTIFY-01:** A device's pause silences every kind on that device. Only the test notification passes. An imported old Pause covers the Mac only.
- **NOTIFY-02:** A locked kind posts on the Mac whatever its route or quiet hours say.
- **NOTIFY-03:** After an upgrade, the effective routes equal the pre-module behaviour. Guard: an import test over every old key.
- **NOTIFY-04:** The Go `Resolve` and the Swift `NotificationRule` agree on every vector.

Existing entries are untouched. PROJ-11 keeps its rule, posting only while the app is inactive, on top of the gate.

## Docs

- A new feature note, `docs/features/notifications.md`, with its line in CLAUDE.md and the README summary.
- The `mobile-companion.md` "Work alerts" section gains the `notice` event.
- The guide page for notifications is rewritten per `docs/guide/WRITING.md`.

## Decisions

- Product feature for all users, flexible settings per kind and category — ask #1317.
- v1 is "kind → where" plus global rules; no rules inside a kind — ask #1318.
- Approach A: catalog and settings in Go, shared by the Mac and the phone — ask #1319.
- The layout: two chips per row, a rail item in the tools group, the iPhone editing its own column and the global rules — ask #1321 (approved).
- Automation notices get routes like every kind, overturning R-P3-17 — ask #1320.
- Mac-detected kinds reach the phone only while the Mac app runs; moving detection into the daemon is later work — ask #1320.
- Locked on the Mac (only Pause silences them): `meeting.still_recording` and `account.purge` — ask #1320.
- iPhone defaults after an upgrade = today: only the hub agent alerts — ask #1320.

- The author's calls listed below are adopted — spec approved in ask #1324.

## Left to the builder

- The exact DesignKit components for the chips and the category header.
- The deeplink format (`tab:<destination>`), as long as the phone maps every value it does not know to Home.
- How the second input is factored inside the `ask_alert` source.

**Screens follow the style guide's review step:** the new Mac screen and its states (normal, permission denied, emit failure, Mac-only pause) get `DesignShotCatalog` entries, and `make desktop-shots` images go with the PR. The iPhone screens (normal, offline, no grant) get simulator shots.

## Calls made while writing (check these)

The author made these calls; they are listed for the owner in spec review ask #1322, whose approval adopts them as decisions.


- `phone_mode = 'always'` skips all three away gates. A switch flip is not retroactive.
- A suppressed alert is dropped, not held until quiet hours end.
- Phones read the settings freely. Edits need the `permissions` grant.
- Notices are published on CloudKit hubs too, with signals.
- Defaults for the quiet-hours window are 22:00–08:00. The switch is off.
- A failed `emit` is not retried; the screen shows the failure.
- Pause is stored per device. The old Mac Pause imports as Mac-only.
- Quiet hours use the Mac's time zone (v1).
