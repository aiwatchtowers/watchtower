# Go hub: pushes, notification settings and measurements

Part of [go-hub.md](go-hub.md). How an alert becomes a push on the phone, which rules can stop it, what the Mac shows about the relay's health, and the latency samples. What makes an alert is in [notifications.md](notifications.md) and [inbox-core.md](inbox-core.md). Plan: [`2026-10-31-go-hub-phase-4.md`](../superpowers/plans/2026-10-31-go-hub-phase-4.md).

## The push envelope

- `Sealer.AlertPush(key, WorkAlertFields)` (`internal/hub/secure`, protocol §4.8) seals the `ask_alert-<key>` frame as class `alert` under `K_alert[current]`, signed, with the AAD wire name `alert-push` (`AlertPushWireName`) in the data zone. `secure.WorkAlertFields` is the one JSON shape of the record and the push (the Kit's `WorkAlertPayload` keys).
- **Size.** The frame is padded to the 1 KiB bucket (a 1172-byte envelope). A payload whose frame does not fit 1024 bytes has its body, then its title, then its workbench name clipped one grapheme cluster at a time with "…". `ErrAlertTooLarge` only when all three are empty and it still does not fit. The last bound is `AlertPushMaxEnvelope` = 3021 bytes (the relay's `MAX_PAYLOAD_BYTES` 4096 less the 67-byte APNs body, in base64). The data-zone record keeps the full text.
- `secure.Push` has no exported constructor: only `AlertPush` makes one. So nothing unsealed can be sent. Pinned by `go-sealed.json` case `alertPush` and the Kit's `GoSealedEnvelopeTests.testGoSealedAlertPushOpensWithAlertOpener`.
- **`send_alert`** (`transport.Alerts`) is implemented by the relay transport only; `memfake` and `cloudkit` have none. `relay.Transport.SendAlert(ctx, phoneRelayID, secure.Push)` refuses an unsealed push before any I/O. On this op `NOT_FOUND` is `transport.ErrNoPushToken`, and `UNSPECIFIED` "not implemented" is `transport.ErrPushOff`; the rest maps through `MapError`. `relay.RetryAfter(err)` reads `retry_after_s`.

## The pusher

`internal/hub/alerts`, wired in `alerts_wiring.go`.

- **Start of a push.** The publisher calls `slices.Config.OnAlertSaved` once per alert key, after its first successful save, and only while the relay is the active transport. Republishes and rotations never call it; on CloudKit the `sig-` signal path runs instead.
- **Queue.** `Pusher.Enqueue` writes a `pending` row for every target in one short transaction, then queues the sealed push in memory: 64 per phone (`QueuePerPhone`), more settle `expired`/`overflow`. Each phone has one sender; the publisher never waits.
- **Targets** (`pushTargets`, `alerts.Eligible`): linked phones with a relay device id that the last account state holds in a paying slot and that the last accepted `set_hub_readers` names.
- **Checks before every send**, retries included: the owner-away input is read again (`platform.Away`; back at the Mac is `expired`/`owner_back`), and the alert is at most 5 minutes old, counted from its first save (`Freshness`).
- **Retries.** `RATE_LIMITED` and `TRAFFIC_LIMIT_EXCEEDED` wait `retry_after_s` (1 s default, 60 s cap). A relay-coded `UNAVAILABLE` waits for the next connect (`Pusher.Reconnected`) or 30 s. `not_paying` and `forbidden` run one shared account refresh. `HUB_NOT_VOUCHED` is `forbidden` plus the runtime's `noteNotVouched`.
- **No answer heard.** A request that may have reached the relay (cut by `Abandon`/`Stop`, the window's deadline, or a transport failure with no relay code) settles `expired`/`in_flight`. It is never resent and counts as received: a second push is worse than a lost one.
- **Restart and switch.** At start every `pending` row settles `expired`/`restart`. A switch toward CloudKit runs `Pusher.Abandon("switched")` and `Publisher.Resignal` with the keys it returns: unless the owner is back, each alert still open that some phone has not received is saved on CloudKit with its signal.
- **Outcome classes** (the `alert_pushes` ledger, `hub phones` `alerts`, logs): `accepted`, `no_token`, `not_paying`, `forbidden`, `push_off`, `too_large`, `expired` (reasons `freshness`, `owner_back`, `restart`, `switched`, `overflow`, `stopped`, `in_flight`), `failed`. `accepted` is the relay's `Ok`, not an APNs delivery. Rows are pruned after 7 days. Logs carry ids and classes only (FILES-01).

### The `chat_answer` push

`internal/hub/chat_turn_watch.go`; event `chat_answer` with the optional `conversation_id` of `WorkAlertFields`. It has no `ask_alert` zone record: it goes straight to `Pusher.Enqueue`, relay only.

- The ledger key is `chat:<turn_id>:<answer|stopped|approval>`, so each turn and event is pushed at most once per phone, across restarts. The title is the conversation title clipped at 60; the body is fixed (`Answer ready`, `The answer stopped`, `Waiting for your approval`), never answer text.
- **Sources.** Every turn runs on the daemon's one chat engine, whoever started it, so a turn's end is the engine's `OnTurnEnd` (`complete` = answer, `partial` or `error` = stopped). The approval case is a newly pending `agent_actions` row of a chat turn (`trust_at_create='ask'`), found by a check on every `data_version` change and every 5 s as a backstop. Main chats only (`context_type IS NULL`).
- The first look only records: nothing is pushed for what happened before the hub started.
- No push when an `open` `chat_feed_request` for the conversation arrived in the last 90 s (`ChatWatches.Open`; a prefetch never counts). The pusher's owner-away and paying-slot rules apply as to every alert.

## Notification settings from the phone

- **Slice `notification_settings`**, one record `notification_settings-tower` (`sources/notification_settings.go`). The payload is the `notifications.get` result read through the daemon's tower as the hub (`api.NotificationsState`: the catalog with every kind's routes, the global rules, `linked_phones`, `phone_limited_to_agents`). It is published under both MobileSync modes (`WorkbenchOnlyKinds`), rebuilt on every read and dirtied by `notification_routes` and `notification_settings` (`ChangeTables`). No tower, no source. `linked_phones` in it refreshes on a settings change or a hub restart only: a link or an unlink alone does not republish it.
- **Phone facts.** A starting hub sets the daemon's `notify.PhoneCounter` and `notify.PhoneScope` (`Options.PhoneCounter`, `Options.PhoneScope`, the ones `cmd/sync.go` hands its tower) before its publisher runs: the count reads the sidecar's linked devices, the scope is `true` under `workbench_only`. A stopped hub sets 0 and `false`. A mode change restarts the hub, so the new run's first cycle republishes the record with the new scope.
- **Action `notifications_act`** (`handlers/notifications_act.go`, the [`watchman_act`](go-hub-watchman.md) pattern): params `{command, params}`. Listed are `notifications.set_route`, `notifications.set_category` and `notifications.set_settings`, all `permissions` and idempotent; `notifications.reset` is the Mac's only. The applied echo has no result; the window is `watchmanActMaxAge` (10 min); the kind nudges `notification_settings`.
- **Its refusals**: a command outside the list `not_supported` ("Update Watchtower on your tower to do this from the phone"); no grant `device_not_allowed` ("This iPhone is not allowed to change notification settings"); unreadable params `invalid_params`; `MobileSync` `off` or no tower `not_supported`. The tower checks the grant again and keeps the phone to its own routes and the global rules; its refusals pass through as for `inbox_act`.

## Which alerts may push

- **The phone rules** (`internal/hub/notify_rule.go`, `sources.NotifyRule`). `Phone(kind, now)` is `notify.Resolve` for the phone in the Mac's local time, `Mode` the settings' `phone_mode`, and `Snapshot` both read once for a whole pass. The tables are read on every call, so a change on the Mac or the phone applies to the next alert. An unreadable store answers the defaults (deliver, mode `away`) and logs once per run.
- **`phone_mode` `always`** skips the three away gates: the `ask_alert` slice's `awaySince`, the 30-minute departure window of `pushesWhileAway`, and the pusher's `owner_back` re-check (the `Away` of the pusher and of `Publisher.Resignal` is `modeAway`, which reads the mode at each send).
- **A mode change is not retroactive.** The owner counts as away from the mode's first pass (`hub_meta` `notify_always_since`), so only stops that begin at or after it push. A pass in mode `away` removes the key. Back in `away` while away, still-open never-muted asks push as on a normal departure.
- **A session's stop older than 7 days** (`WorkAlertLifetime`) is never pushed, also when the session enters the published window only now.
- **The muted ledger.** An alert `Resolve` refuses when it would push (`paused`, `route_off`, `quiet`) is noted in `work_alerts` as `muted-<key>` (seen, never pushed) and never pushed later. `agent.chat_answer` is gated the same way in `chatPushWatch`, before `Pusher.Enqueue`. `WipeSyncState` keeps `muted-` rows.

### The notice input

`sources/notice_input.go` is the `ask_alert` source's second input. It is not a source of its own because the publisher works per slice kind.

- It reads `notification_events` page by page (200 rows) after the watermark `hub_meta` `notice_watermark` = `(created_at, key)`. Rowids are not used: they can be reused after the 7-day prune. It starts 5 minutes before the watermark (`noticeLookback` = `alerts.Freshness`), so a row committed late by another process is still read; the ledger keeps each `ntc-<key>` decided once.
- **At first sight** a row is skipped when its kind is unknown, not phone-capable, or not of category `agents` under `workbench_only`. It is noted seen-only when older than 5 minutes, refused by the phone rules, or met while the owner is at the Mac in mode `away`. Else it is pushed.
- Pushed rows within 7 days of the current generation are records `ask_alert-ntc-<key>`, event `notice`.
- **Failures.** An unreadable watermark restarts at now less the lookback, logged once. A failing notice input keeps the published `ntc-` records (`keptNotices`) instead of withdrawing them. `WipeSyncState` moves a `ntc-` row pushed within the freshness window before the wipe and never saved into the new generation; older ones stay.

## Relay health on the Mac

- **In the status file** (`relayhealth.go`, through `setStatus`, so every change emits the `status` watch event). `hub status --json` has `relay`, absent with no relay origin:
  - `state`: `connected`, `connecting` or `unavailable` (no connection for 60 s), and `since`;
  - `quota_hub`: set by a data-zone save refused as over quota, cleared by the next good one;
  - `push_off`: the relay has no push-config signal, so it is set by a `push_off` answer and cleared only by a later `accepted`, `not_paying`, `too_large` or `no_token` for any phone, read from the ledger;
  - `last_saved_at`: RFC 3339 rounded down to the minute, or "".
- **`paying_phones`** is empty unless the relay is active. Null means unknown (no hub, no account state yet, or forgotten after `HUB_NOT_VOUCHED`); never read it as "nobody pays".
- **`mailbox_full_phones`**, per phone, is set by a refused write to that phone's mailbox and cleared only by a good write to it or by unlinking it. It is kept in `hub_meta` `mailbox_full_phones`.
- **APNs refusals** ([spec](../superpowers/specs/2026-12-12-push-failure-visible-design.md)). The relay keeps each phone's last alert-push APNs outcome (`push_failure`, `push_failure_at` on the account state's `SlotHolder`) and sends `CONTROL_KIND_PUSH_HEALTH_CHANGED` when it changes. The transport maps it to `transport.PushHealthChanged`, and the runtime reads the account state again. `apnsFailures` builds the status file's `apns_failures` from that read, dropping empty entries.
  - A refusal clears when Apple accepts the next alert push for that phone, when the phone is unlinked, when the hub is off the relay, and while the account state is unknown (`apns_failures` null reads as "" in `hub phones`). It never expires by time; a new reason replaces the old one.
  - `apns_failure_at` can be "" while `apns_failure` is set (the relay sent no time); the Desktop then drops " since …". An older relay sends neither the control nor the fields: nothing is shown.
- **`devices.notifications_off`** is written only from the phone's `device` record (`link/device_record.go`); a flip fires the same watch event.
- **Desktop.** Settings → Mobile shows the relay row (connection, push off, storage full) and per-phone lines (mailbox full, free phone on a relay hub, not applied on this Mac's side, notifications not set up, last alert sent to the relay) from `hub status` and `hub phones` `--json` (`MobileHubCLI`, `MobileSettingsModel+Indicators.swift`). **Diagnostics** is a read-only sheet over `hub diagnostics --days 7 --json` (`MobileDiagnosticsModel`). The strings and tones are in [mobile-companion.md](mobile-companion.md).

## Latency samples

`internal/hub/measure`; nothing leaves the device. `hub diagnostics` reads both groupings (all kinds, per kind) in one read-only transaction; a sidecar older than migration 00018 gives the all-kinds rows only.

- **`read_applied`** (`Recorder.Applied`): an action applied on its first read, from the time the processor reached the record, not its page. A held action would measure the phone's gap, not the hub, so it gives no sample. Every sample of an action carries its kind (`latency_samples.kind`).
- **`nudge_saved`, `applied_saved`, `read_saved`** (`Recorder.Handled`): the publisher calls it for each kind it handled and each record of it, written or not. The first handling that shows a waiting apply writes `nudge_saved` (apply to handling done) and, only when it wrote a record, the other two. Which handling shows it, the `KindOptions.Measure` rules of the two session actions and the known limits are in [live-link.md](live-link.md), R7.
- **`event_read`** (`Recorder.EventRead`): from `transport.Event.ArrivedAt`, stamped by each transport's `emit`, to the start of the read it triggers. `PassEvent` stamps it after the own-echo check and only when that read reached the mailbox, so the hub's own echoes and an event an earlier read already took give no sample. An event the processor does not narrow to one phone's mailbox is stamped as its full pass starts.
- **`taken_started`, `started_text`** (transport `mac`), for a message to a Watchman chat: from the Mac storing it to the start of its reply's turn, and from that start to the first text of the reply.
- **Bounds.** At most 256 applies wait in memory. An apply stops waiting once a handling closed it, or after `SaveWait` (60 s). Samples are written in a batch once a second, never inside a pass transaction, and pruned once a minute to 7 days and 20 000 rows. The 500 ms line reads the relay p50 of `read_saved` (the all-kinds row).

## Limits

- The push-off line appears only after a first `send_alert` and leaves with the 7-day prune.
- The local stand has no APNs: CI and local runs see only `push_off`. A real push needs relay staging with APNs and the phone's `register_push`.
- The relay keeps at most 4 alerts in flight per phone and cancels the oldest, and APNs may drop one: `accepted` is not a delivery.
- A save the relay refuses whole names every zone in its batch. The hub's mailbox writes save one mailbox's queue per call, so in practice only the refused phone is flagged.
- An alert raised before the first readers sync succeeded, or between a phone's admission and the next readers sync, is not pushed to that phone. It still reaches the replica.
- A crash during a switch toward CloudKit leaves queued pushes `pending`: they settle `expired`/`restart` at the next start and get no CloudKit signal.
- An alert sealed in an epoch the phone's alert material no longer holds does not open: the notification extension shows the generic notification.
