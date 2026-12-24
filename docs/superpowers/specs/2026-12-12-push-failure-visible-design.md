# A push that does not reach the phone is no longer silent — design

**Target:** board #2837 (group #2834). **Status:** draft for review.

## Problem

On 2026-12-12 the owner's work alerts had stopped reaching the iPhone for a week, and nothing said so:

- The relay answers the hub's `send_alert` with `Ok` once the push is queued (`worker/src/do/device/push.ts`, `push.alert`). APNs answers later, inside the queue consumer (`worker/src/push/consumer.ts`). Every alert got `403 BadEnvironmentKeyInToken`: the relay's APNs key was Sandbox-only, and a TestFlight phone holds a production token. The consumer logged `push rejected` and dropped the outcome. Nothing is stored and nothing goes back to the hub.
- The hub's ledger `alert_pushes` therefore read `accepted` for all 206 rows. Desktop showed "Last alert: sent to relay".
- The phone never reports whether iOS lets the app show notifications. If the owner turns them off, the alerts look fine end to end and still never appear. APNs answers 200 for an app whose notifications are off, so only the phone itself can tell.

## Goal

Two lines the owner sees without opening a log:

1. **APNs refused the push.** Desktop's phone row (Settings → Mobile) shows that APNs refused alerts to that phone, with the reason, until a later push goes through.
2. **Notifications are off on the iPhone.** Desktop's phone row says so. The phone shows it too, with a button that opens the app's notification settings.

The phone shows only line 2. It cannot show line 1: what APNs answers reaches the relay and the Mac, never the phone. Both lines show on the Mac when both apply.

**Mockup:** [`docs/design/mockups/push-failure-visible/index.html`](../../design/mockups/push-failure-visible/index.html), drawn on today's screens (Desktop Settings → Mobile → Phones, iPhone Settings → Notifications). It is published for review at https://claude.ai/artifact/VoFwE6XU3fD6vCLYP3XGmq.

Out of scope: per-push delivery receipts, changing what `accepted` means in `alert_pushes`, and alerting the relay operator (the operator already has the `apns_failed` metric).

## Design

### 1. Relay: keep the phone's push health and tell the account's Macs when it changes (relay repo)

- **The phone's DeviceDO keeps one record, `push_health`:** `{failure: string, at: ms, notified_failure: string}`. `failure` is `""` after a push APNs answered 200. Otherwise it is the APNs reason: the `reason` field, or `status_<code>` when the body has none.
  - The consumer writes it after every final outcome of an **alert** push: `ok`, `permanent`, and `retryable` once its retry budget runs out (`retries_exhausted`). Silent pushes do not write it, so a throttled or refused background wake never paints "Apple refuses alerts" while alerts get through.
  - `dropToken` (410, `BadDeviceToken`, `Unregistered`) does not write it. The token is deleted, and the hub already learns that through `NOT_FOUND` → `no_token` on its next push.
- **Only a change goes further.** `notified_failure` is the value the AccountDO last acknowledged. Whenever `failure` ≠ `notified_failure` after a write, the DeviceDO calls the account's `AccountDO.notePushHealth(phoneId, failure, at)` and, once it returns, sets `notified_failure = failure`. A repeat of the same failure (57 rejects in 10 minutes) only moves `at` locally and calls nothing. A call that throws leaves `notified_failure` behind, so the next outcome calls again (F1).
- **AccountDO:**
  - stores `failure` and `at` on the phone's slot row;
  - puts a control `PUSH_HEALTH_CHANGED` (new `ControlKind`, detail = phone device id) into the outbox of every Mac holding a slot;
  - adds the stored value to `get_account_state`: `SlotHolder.push_failure` (string, field 3) and `push_failure_at` (int64 ms, field 4).
- **Ordering rule (who wins a race).** Two consumer invocations may finish pushes for one phone at the same time, so outcomes can arrive out of order. Each outcome carries the time APNs answered. The DeviceDO drops a write whose `at` is older than the stored one, so the newest answer wins. The AccountDO applies the same rule to `notePushHealth`. A DO processes one request at a time, so the comparison and the write cannot interleave.
- **Proto:** `relay.proto` gains the control kind and the two `SlotHolder` fields. This repo takes them with `make relay-proto REF=<relay commit>`.

### 2. Hub: read the failure from the account state

- **`transport/relay.controlOf`** maps `CONTROL_KIND_PUSH_HEALTH_CHANGED` to a new `transport.PushHealthChanged`. The relay transport re-reads the account state on it (`refreshAccount`, as on every control but PAIRING_OPENED and SLOT_ADDED), and on a headless hub `PayingWatch.Observe` calls `Recheck` too, the same path ENTITLEMENT_EXPIRED takes today. No new poll: the account state is already read at start, at the link upkeep, every `NeedsRelayPoll` on a headless hub, and on these kicks.
- **No copy is kept in the hub.** Each status refresh rebuilds the per-phone `push_failure` and `push_failure_at` from the relay transport's last known account state (`KnownAccountState`, in `relayFacts`), beside the paying set it builds for `paying_phones`, so a new read shows at the next refresh (at most 5 s later).
- **`status.json` carries it**, because `hub phones` is a separate CLI process that sees only the status file (it reads `PayingPhones` and `MailboxFullPhones` from there today, `cmd/hub_link.go:354-391`). `Status` gains `apns_failures`: a map from phone device id to `{reason, at}`. `at` is RFC 3339, rounded down to the minute. Only phones with a failure appear. The map is `null` when unknown (no hub, relay not active, no account state yet), with the same meaning as `paying_phones`. `supervisor.refreshStatus` builds it like `paying_phones`, so `setStatus` writes it and fires the `status` watch event only when it changes. A restart rebuilds it from the first account read. **A dead hub clears it too:** `hub.ReadStatus` (`internal/hub/status.go`, the dead-process branch) already drops the runtime's live facts (`Relay`, `PayingPhones`, `MailboxFullPhones`) when the status was written by a process that is gone; `ApnsFailures` joins that list, so a crashed run's refusal never shows as current.
- **`hub phones --json`** gains two keys per phone, read from that map: `apns_failure` (reason or `""`) and `apns_failure_at` (or `""`).
- **`alert_pushes` is not changed.** `accepted` keeps its documented meaning ("the relay queued it"), and the ledger needs no migration.

### 3. Phone: report notification permission

- **`DevicePayload`** (Go `wire.DevicePayload`, Swift `DevicePayload.swift`) gains `notifications_off *bool`, omitted when unknown. This follows the precedent of `work_alerts_off`.
- **The phone reads `UNUserNotificationCenter.notificationSettings()`** at launch and every time the scene becomes active.
  - `authorizationStatus` `.denied` → `true`. `.authorized`, `.provisional` and `.ephemeral` → `false`. `.notDetermined` → not sent (unknown): the app asks for permission at launch, so this state lasts only until the owner answers the iOS prompt, and a fresh install must not show "off" before that.
  - A value different from the last one written rewrites the device record at once, without waiting for the hourly `touchIfStale`.
- **The hub** applies the field in `link/device_record.go` to a new `devices.notifications_off` column (hubstate migration 00022 — renumbered from 00021, which #2865 took — `INTEGER NOT NULL DEFAULT 0` like 00014; absent in the record → 0). `hub phones --json` gains `notifications_off`.
- **The phone's own line:** Settings shows "Notifications are off for Watchtower in iOS Settings, so alerts can't show." with an "Open Settings" button (`UIApplication.openNotificationSettingsURLString`) while the value is `true`.

### 4. Desktop: the two lines

`MobileSettingsModel+Indicators` decodes the new `hub phones` keys. Each applicable line is added to the phone row's `indicatorLines` (already a list), in this order. One line never hides another: a relay-key failure hits every phone and must show even when this phone's notifications are off.

1. `notifications_off` → "Notifications are off on this iPhone. Turn them on in iOS Settings → Watchtower."
2. `apns_failure` ≠ "" → "Apple refuses alerts to this iPhone (<reason>) since <time>." (error tone). Reasons that mean the relay's key or topic (`BadEnvironmentKeyInToken`, `InvalidProviderToken`, `TopicDisallowed`, `BadTopic`, `provider_token_*`) add: "This is a relay setup problem, not your phone."
3. Today's `no_token` / `accepted` line, unchanged and always shown as today. Next to a refusal it still says what the hub knows ("sent to relay"); the refusal line above it says what happened after that.

The model already re-reads `hub phones` on the `status` watch event. A hub-side change of these keys calls the existing `setStatus` notify, so no new watch is needed.

## Writers of the same data, and who wins

| Data | Writers | Race rule |
|---|---|---|
| DeviceDO `push_health` | the push queue consumer (several invocations at once) | newest `at` wins; an older write is dropped |
| AccountDO slot `push_failure` | DeviceDO `notePushHealth` only | newest `at` wins |
| Relay transport's last account state (`KnownAccountState`) | the transport's account reads | the last account-state read wins; reads are sequential |
| `status.json` `apns_failures` | `supervisor.refreshStatus` only (supervisor loop goroutine), written by `setStatus` | single writer; the file is replaced atomically, so the `hub phones` CLI reads the old or the new map, never half; a reader (`hub.ReadStatus`) drops it when the writer's PID is dead |
| `devices.notifications_off` | `link/device_record.go` applying the phone's record (the phone is the only author) | the existing rule of the device record: a newer `updated_at` wins |

## Failure modes

| # | What fails | What happens | Test |
|---|---|---|---|
| F1 | `notePushHealth` throws (AccountDO reset or overloaded) | The DeviceDO keeps `notified_failure` apart from `failure` and retries the call on its next outcome whenever the two differ. The line lags by at most one push. | relay `push.test.ts`: `pushHealthNotifyRetriedOnNextOutcome` |
| F2 | The hub is offline when the control is queued | The outbox keeps it (existing). The hub also reads the account state at start, so it sees the failure even if the control is lost. | Go `TestPushFailureReadAtStart` (fake account state) |
| F3 | The hub restarts | The status the new run writes first carries `apns_failures: null` (unknown) until the first account read, which happens at start, so the previous run's map is never shown as current. | Go `TestPushFailureReadAtStart`, `TestApnsFailuresNullBeforeAccountRead` |
| F4 | Old relay + new hub | No field, no control. `apns_failure` = `""`, no line. | Go `TestPushFailureAbsentInAccountState` |
| F5 | New relay + old hub | `controlOf` skips the unknown kind (its default branch); proto3 ignores the unknown fields. | Go `TestControlOfSkipsUnknownKind` (new: no test pins the default branch today) |
| F6 | New phone + old hub | The hub decodes `DevicePayload` with `json.Unmarshal`, which ignores unknown keys (`contract_test.go` pins this decoder). | Go `TestDevicePayloadNotificationsOffUnknownToOlderHub` |
| F7 | Old phone + new hub | No field → column 0 → no line. | Go `TestDeviceRecordWithoutNotificationsOff` |
| F8 | The phone dies in the middle of a device-record write | The record is one upsert through the mailbox: it lands whole or not at all. The next foreground compares with the last written value and writes again. | Swift `testNotificationsOffRewrittenAfterFailedWrite` |
| F9 | The owner turns notifications off and never opens the app | The hub never learns. This is a v1 limit, written in the feature note: iOS gives an app no callback while it is not running. | — (documented) |
| F10 | A push fails for a reason the relay's key causes, for every phone | Each phone's row shows it; the "relay setup problem" suffix says it is not the phone. | Swift `testApnsFailureLineNamesRelayProblem` |
| F11 | A later push succeeds | `failure` → `""` → change → control → the hub re-reads → the line is gone. | relay `pushHealthClearedByOk`, Go `TestPushFailureClearedOnRecheck` |
| F12 | A silent push is refused or throttled while alerts go through | Silent outcomes do not write `push_health`, so no line appears. | relay `silentPushLeavesPushHealth` |
| F13 | Fresh install, the iOS prompt not answered yet | `.notDetermined` sends nothing, so no "off" line appears before the owner answers. | phone `testNotDeterminedSendsNothing` |
| F15 | The hub process dies (crash, kill) and nothing rewrites status | `ReadStatus` sees a dead PID and drops `apns_failures` with the other live facts, so `hub phones` and Desktop show no refusal line. | Go `TestReadStatusDeadProcessDropsApnsFailures` (next to the existing dead-process test) |
| F14 | The `hub phones` CLI runs while the hub rewrites status | The status file is replaced atomically (existing `writeStatusRun`), so the CLI reads the old map or the new one. | covered by the existing status-write tests; `TestHubPhonesApnsFailure` reads through the real file |

## Guard tests touched

Found by grep over `*_test.go`, Swift tests and `docs/inventory/` (no inventory entry covers these files).

| Test | Pins | Effect |
|---|---|---|
| `cmd/hub_test.go` `TestHubPhonesJSONKeys` | the key set of `hub phones --json` | Fails until the three new keys are added to its expected list. This is an extension, not a relaxation: every old key stays asserted. |
| `cmd/hub_test.go` `TestHubStatusJSONKeys` | the key set of status, the `relay` keys included | Fails until `apns_failures` joins its expected top-level keys. This is an extension: every old key stays asserted, and the `relay` keys are unchanged. |
| `cmd/hub_test.go` `TestHubPhonesPayingMailboxAndAlerts` | `alerts` = `no_token` / `""` | Unchanged. |
| `internal/hub/status_test.go` `TestPushOff*` (14) | which outcomes set or clear `push_off` | Unchanged: the ledger is not touched. |
| `internal/hub/state/alertpushes_test.go` (4), `columns_test.go` | the ledger and its enum columns | Unchanged. |
| `internal/hub/state/swift_file_test.go` `TestBaselineMatchesSwiftColumns` | Go-only `devices` columns | Fails until `notifications_off` joins the Go-only list (line 96), as `work_alerts_off` did. |
| `internal/hub/state/columns_test.go` | the class of every hubstate column | Fails until `devices.notifications_off` is classified (boolean, like `work_alerts_off`). |
| `alerts/pusher_test.go` `TestOutcomeClasses`, `transport/relay/alerts_test.go` `TestSendAlertErrorMapping`, `interop_test.go` `TestInterop_SendAlertOnTheLocalStandIsPushOff` | outcome mapping | Unchanged. |
| `wire/contract_test.go` decoder notes | `json.Unmarshal` without `DisallowUnknownFields` | Unchanged; F6 relies on it. |
| Swift `MobileSettingsModelTests` `testPushOffLineFollowsRelayHealth`, `testNoAlertsLineForAPhoneWithoutSubscription` | today's lines | Unchanged; new tests sit next to them. |
| Swift `HostedRelayAccountTests.testRegisterPushIsSentWithItsEnvironment`, `RelayPushRegistrarTests` | `register_push` | Unchanged. |
| `go-sealed.json` and its Swift readers | the alert envelope | Unchanged. |
| relay `push.test.ts` `badKeyIsPermanentAndSendsNothing` and the consumer suite | sender and consumer | Unchanged assertions; new cases added. |

## Promise → task → test

| Promise | Task | Test |
|---|---|---|
| The DeviceDO records the last final APNs outcome of an alert push; newest wins | T1 (relay) | `pushHealthNewestWins`, `pushHealthSkipsDropToken`, `silentPushLeavesPushHealth` |
| Only a change reaches the AccountDO; it queues `PUSH_HEALTH_CHANGED` and serves the fields | T1 | `pushHealthChangeQueuesControl`, `repeatFailureSendsNoControl`, `accountStateCarriesPushFailure` |
| A failed notify is retried (F1) | T1 | `pushHealthNotifyRetriedOnNextOutcome` |
| A success clears it (F11) | T1 | `pushHealthClearedByOk` |
| The proto in this repo matches the relay | T2 | `make relay-proto` + the existing proto pin check |
| The control triggers a re-read; the failure lands in `status.json` and `hub phones` | T3 | `TestPushHealthChangedRechecks`, `TestStatusApnsFailures`, `TestApnsFailuresNullBeforeAccountRead`, `TestReadStatusDeadProcessDropsApnsFailures`, `TestHubPhonesApnsFailure`, `TestPushFailureReadAtStart`, `TestPushFailureAbsentInAccountState`, `TestPushFailureClearedOnRecheck` |
| `notifications_off` travels phone → hub → `hub phones` | T4 (Go) + T5 (Kit/phone) | `TestDeviceRecordNotificationsOff`, `TestDeviceRecordWithoutNotificationsOff`, `TestDevicePayloadNotificationsOffUnknownToOlderHub`; Kit `DevicePayloadTests.testNotificationsOffRoundTrip`; phone `testNotificationsOffWrittenOnChange`, `testNotificationsOffRewrittenAfterFailedWrite`, `testNotDeterminedSendsNothing` |
| The phone shows its own line with Open Settings | T5 | phone `testNotificationsOffBannerShown` + `make mobile-shots` |
| Desktop shows each applicable line, notifications first, and keeps today's line under them | T6 | `testNotificationsOffLine`, `testApnsFailureLine`, `testBothLinesShowTogether`, `testAlertsLineKeptUnderRefusal`, `testApnsFailureLineNamesRelayProblem` + `make desktop-shots` matched against the mockup |
| Docs: `go-hub.md`, `relay-client.md`, `mobile-companion.md`, user guide page for Mobile settings, F9 limit | T7 | `go test ./docs/guide` |

Order: T1 → T2 → T3. T4 → T5. T6 after T3 and T4. T7 last. The relay deploy (staging, then prod) goes out before the umbrella PR merges. The hub works without it (F4).

## Decisions

- Fix the delivery first (new APNs key on relay-staging), then make the break visible — ask #2375 ("Ок, все 3").
- The old Sandbox-only APNs key stays; it is not revoked — ask #2404.
- The mockup (`docs/design/mockups/push-failure-visible/`) is approved as drawn — ask #2406.
- Proposed, for the owner's approval in this review:
  - The ledger keeps `accepted` = "queued by the relay". The APNs outcome travels through the account state and `status.json`, not through `alert_pushes`. That means no ledger migration and no rewrite of settled rows. The board's wording for #2837 said "into `alert_pushes`".
  - The phone's notification permission travels in its existing device record, written at launch and on every foreground. The board's wording said "heartbeat", but the phone has no heartbeat to the hub: the device record is the phone → hub channel that exists.
  - The phone shows only its own notifications line. The APNs refusal shows on the Mac only, because the phone never sees what APNs answers. The board's wording said both lines on both screens.
  - Silent pushes do not set the refusal line (F12). `.notDetermined` counts as unknown, not off (F13).
