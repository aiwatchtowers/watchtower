# A Push That Does Not Reach the Phone Is No Longer Silent — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner sees on the Mac when APNs refuses alerts to a phone, and on both the Mac and the phone when the iPhone's notifications are off.

**Architecture:** The relay keeps each phone's last final APNs outcome for alert pushes and puts a change into the account state, with a `PUSH_HEALTH_CHANGED` control to the Macs. The hub reads the account state into `status.json` (`apns_failures`), and `hub phones` serves it. The phone reports its notification permission in its device record; the hub stores it in `devices.notifications_off`. Desktop and the phone draw the lines from the approved mockup.

**Tech Stack:** TypeScript Cloudflare worker (relay repo), protobuf, Go hub (`internal/hub`, `cmd`), Swift (WatchtowerKit, WatchtowerMobile, WatchtowerDesktop).

**Spec:** `docs/superpowers/specs/2026-12-12-push-failure-visible-design.md` (approved, ask #2408). Mockup: `docs/design/mockups/push-failure-visible/index.html` (approved, ask #2406).

## Global Constraints

- Copy, verbatim from the mockup:
  - Desktop refusal (error tone): `Apple refuses alerts to this iPhone (<reason>) since <d MMM, HH:mm>.`; for `BadEnvironmentKeyInToken`, `InvalidProviderToken`, `TopicDisallowed`, `BadTopic` and any `provider_token_*` append ` This is a relay setup problem, not your phone.`
  - Desktop notifications off (warning tone): `Notifications are off on this iPhone. Turn them on in iOS Settings → Watchtower.`
  - Phone line: `Notifications are off for Watchtower in iOS Settings, so alerts can't show.` with a button `Open Settings`.
- Desktop line order: notifications-off, refusal, then today's alerts line (unchanged, always shown as today).
- `.notDetermined` sends nothing (unknown). `.denied` → `true`. `.authorized`, `.provisional`, `.ephemeral` → `false`.
- Silent pushes never write `push_health`. `dropToken` outcomes never write it.
- `apns_failures` is `null` when unknown, with the same meaning as `paying_phones`. Only phones with a failure appear. `at` is RFC 3339 UTC, rounded down to the minute.
- Public repo hygiene: no live ids, tokens, key ids or paths in tests, fixtures or docs.
- Inner loop only per task (`go test ./internal/<pkg>`, `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=…`, `make test-swift FILTER=…`, `make lint-diff` plus `make lint-swift` for Swift). The full gate runs once, before the umbrella PR.

## Review Focus

1. **A relay without the new fields (old deploy) and a hub with them.** Expect: no refusal line, `apns_failures` is `{}` on the relay (known, empty). Pinned in Task 3, `TestPushFailureAbsentInAccountState`.
2. **The hub restarts while a refusal stands.** Expect: the first status reads `apns_failures: null` until the account read, then the refusal again. Pinned in Task 3, `TestApnsFailuresNullBeforeAccountRead`.
3. **The hub dies and the status file stays.** Expect: `hub phones` shows no refusal. Pinned in Task 3, `TestReadStatusDeadProcessDropsApnsFailures`.
4. **A phone in the account state that is not linked to this Mac.** Expect: it is left out of `apns_failures`, like `paying_phones` does. Pinned in Task 3, `TestApnsFailuresOnlyLinkedPhones`.
5. **Fresh install, iOS prompt not answered.** Expect: no "off" line anywhere. Pinned in Task 5, `testNotDeterminedSendsNothing`.

---

### Task 1: Relay — push health in the DeviceDO and the account state (relay repo)

Done in `~/IdeaProjects/relay` on its own branch off `origin/main` and its own PR there; deployed to staging before Task 3's tests against the local stand are trusted.

**Files:**
- Modify: `proto/relay/v1/relay.proto` — `CONTROL_KIND_PUSH_HEALTH_CHANGED = 7;` (comment: to a hub, detail = the phone's device id, best effort); `SlotHolder`: `string push_failure = 3;`, `int64 push_failure_at = 4;` (ms). Regenerate `gen/`.
- Modify: `worker/src/push/consumer.ts` — after a final outcome of an alert message (`ok`, `permanent`, `retryable` with retries exhausted), call the DeviceDO's `notePushOutcome`.
- Modify: `worker/src/do/device/push.ts` — `push_health` record `{failure, at, notified_failure}` and `notePushOutcome(failure: string, at: number)`.
- Modify: `worker/src/do/account/slots.ts`, `worker/src/do/account/state.ts`, `worker/src/do/account/outbox.ts` — `notePushHealth(phoneId, failure, at)`; slot row columns; account state fields; the control into each slot-holding Mac's outbox.
- Test: `worker/test/push.test.ts`, the account tests next to `worker/test/helpers/accounts.ts`.

**Interfaces:**
- Produces: proto `CONTROL_KIND_PUSH_HEALTH_CHANGED = 7`, `SlotHolder.push_failure` (3), `SlotHolder.push_failure_at` (4).
- `failure` is `""` for `ok`, else the APNs `reason` field, or `status_<code>` when the body has none.

- [ ] **Step 1: Write the failing tests** in `push.test.ts`: `pushHealthWriteFailureAcksMessage` (the DeviceDO call throws after APNs answered → the consumer logs it and acks the message: no retry, so no second push; the outcome is lost until the next alert push writes again), `pushHealthNewestWins` (an outcome with an older `at` than the stored one leaves it), `pushHealthSkipsDropToken` (410 / `BadDeviceToken` / `Unregistered` write nothing), `silentPushLeavesPushHealth`, `pushHealthChangeQueuesControl` (first `BadEnvironmentKeyInToken` → one `PUSH_HEALTH_CHANGED` with detail = phone id in each Mac's outbox), `repeatFailureSendsNoControl` (the same failure twice → still one control, `at` moved), `pushHealthClearedByOk` (`ok` after a failure → `failure` `""` and a second control), `pushHealthNotifyRetriedOnNextOutcome` (AccountDO throws once → `notified_failure` unchanged; the next outcome calls again), `accountStateCarriesPushFailure` (`get_account_state` → `push_failure`, `push_failure_at`).
- [ ] **Step 2: Run** `npm test -- push` in `worker/`. Expected: the new cases FAIL.
- [ ] **Step 3: Implement** the proto change and regenerate; in the consumer the `notePushOutcome` call sits in its own `try`/`catch` that logs and never rethrows (the push was already sent); `notePushOutcome` on the DeviceDO (drop older `at`; write; if `failure != notified_failure` call the AccountDO, then set `notified_failure`); `notePushHealth` on the AccountDO (drop older `at`; store on the slot row; enqueue the control for every Mac holding a slot); the two fields in the account state.
- [ ] **Step 4: Run** `npm test` in `worker/` and the repo's proto check. Expected: PASS.
- [ ] **Step 5: Commit**, open the relay PR, merge it after its review.
- [ ] **Step 6: Deploy** staging (`wrangler deploy --env staging`), check one alert push to a linked phone lands `push_failure` `""` in `get_account_state`, then deploy prod (the relay repo's documented prod command). Both go out before the umbrella PR merges (spec, Order).

### Task 2: Hub — proto sync and the control

**Depends on:** Task 1 (its commit).

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerRelayProto/relay.proto` and the generated Go/Swift via `make relay-proto REF=<Task 1 commit>`.
- Modify: `internal/hub/transport/transport.go` — `PushHealthChanged` after `SlotAdded` in the `ControlKind` iota.
- Modify: `internal/hub/transport/relay/transport.go:301` `controlOf` — map the new kind. `pump` keeps its `default` branch for it (`t.refreshAccount()`, the background read every other control takes); no synchronous `readAccountNow`, so a slow relay never holds the event pump.
- Modify: `internal/hub/paying.go:56` `PayingWatch.Observe` — `transport.PushHealthChanged` joins `EntitlementExpired`/`SlotRemoved` in calling `Recheck` (spec §3). The status picks the new account state up at the supervisor's next refresh (`checkEvery`, 5 s); `onControl` needs no case.
- Test: `internal/hub/transport/relay/transport_test.go`, `internal/hub/paying_test.go`.

**Interfaces:**
- Produces: `transport.PushHealthChanged`; after the recheck the transport's `KnownAccountState()` carries the new `push_failure` fields.

- [ ] **Step 1: Write the failing tests**: `TestControlOfPushHealthChanged` (kind maps, detail kept), `TestControlOfSkipsUnknownKind` (kind 99 → `ok == false`; pins the default branch, F5), `TestPushHealthChangedRechecks` (`Observe` with the control → one kick on `PayingWatch`; a `PairingOpened` control → none).
- [ ] **Step 2: Run** `go test ./internal/hub/transport/relay ./internal/hub -run 'ControlOf|PushHealthChanged'`. Expected: FAIL.
- [ ] **Step 3: Implement** as listed above.
- [ ] **Step 4: Run** the same command plus `go test ./internal/hub/transport/...` and `make gen-interface-check`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(hub): read the relay's push health control (#2837)`.

### Task 3: Hub — `apns_failures` in the status and in `hub phones`

**Depends on:** Task 2.

**Files:**
- Modify: `internal/hub/status.go` — `ApnsFailures map[string]ApnsFailure \`json:"apns_failures"\`` on `Status`, `type ApnsFailure struct { Reason string \`json:"reason"\`; At string \`json:"at"\` }`; the dead-process branch of `ReadStatus` (`:186`) also sets it to nil.
- Modify: `internal/hub/relayhealth.go` — `relayFacts` returns the map too; new `apnsFailures(active transport.Kind, acct *relayv1.AccountState, known bool, devices []state.Device) map[string]ApnsFailure` beside `payingPhones` with the same nil/empty rules (only linked phones, matched by `RelayDeviceID` as `payingPhones` does).
- Modify: `internal/hub/hub.go:776` — assign it in `refreshStatus`.
- Modify: `cmd/hub_link.go` — `ApnsFailure *string \`json:"apns_failure"\``, `ApnsFailureAt *string \`json:"apns_failure_at"\`` on the phone JSON, filled from the status map (`""` when the phone has none or the map is unknown — spec §3: a string or `""`).
- Test: `internal/hub/status_test.go`, `internal/hub/relayhealth_test.go`, `cmd/hub_test.go`.

**Interfaces:**
- Consumes: `KnownAccountState()` with `SlotHolder.GetPushFailure()`, `GetPushFailureAt()`.
- Produces: `hub phones --json` keys `apns_failure`, `apns_failure_at` (strings or null). Task 6 decodes them.

- [ ] **Step 1: Write the failing tests**: `TestStatusApnsFailures` (one linked phone with `BadEnvironmentKeyInToken` at 14:05:37 → `{"<id>": {"reason": "BadEnvironmentKeyInToken", "at": "…T14:05:00Z"}}`), `TestApnsFailuresNullBeforeAccountRead`, `TestPushFailureReadAtStart` (F2/F3: a fake account state with a failure is read at hub start, the first status after that read carries it), `TestPushFailureAbsentInAccountState` (→ `{}`), `TestApnsFailuresOnlyLinkedPhones`, `TestPushFailureClearedOnRecheck` (failure `""` → phone gone from the map), `TestReadStatusDeadProcessDropsApnsFailures`, `TestHubPhonesApnsFailure` (through the real status file). Extend `TestHubStatusJSONKeys` with `apns_failures` and `TestHubPhonesJSONKeys` with `apns_failure`, `apns_failure_at` — every old key stays.
- [ ] **Step 2: Run** `go test ./internal/hub -run 'ApnsFailure|ReadStatus' && go test ./cmd -run 'TestHubStatusJSONKeys|TestHubPhones'`. Expected: FAIL.
- [ ] **Step 3: Implement** as listed above.
- [ ] **Step 4: Run** `go test ./internal/hub ./cmd -run 'Hub|Status|Apns|Paying'`, then `make lint-diff`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(hub): APNs refusals in the status and hub phones (#2837)`.

### Task 4: Hub — `notifications_off` from the device record

**Depends on:** none.

**Files:**
- Modify: `internal/hub/wire/payloads.go:270` — `NotificationsOff *bool \`json:"notifications_off,omitempty"\`` beside `WorkAlertsOff`.
- Create: `internal/hub/state/migrations/00022_device_notifications_off.sql` (renumbered from 00021 when main took 00021 for `device_facts`, #2865) — `ALTER TABLE devices ADD COLUMN notifications_off INTEGER NOT NULL DEFAULT 0;` (Down drops it, as 00014).
- Modify: `internal/hub/state/devices.go` — `NotificationsOff bool`, in `deviceRead` and the scan.
- Modify: `internal/hub/link/device_record.go:201-205` — write `p.NotificationsOff != nil && *p.NotificationsOff`.
- Modify: `cmd/hub_link.go` — `NotificationsOff bool \`json:"notifications_off"\`` on the phone JSON.
- Modify: the Go-only column list in `internal/hub/state/swift_file_test.go`, `internal/hub/state/columns_test.go` classification (boolean).
- Test: `internal/hub/link/device_record_test.go`, the `wire` package test that covers `WorkAlertsOff`, `cmd/hub_test.go`.

**Interfaces:**
- Produces: `hub phones --json` key `notifications_off` (bool). Task 6 decodes it; Task 5 sends the field.

- [ ] **Step 1: Write the failing tests**: `TestDeviceRecordNotificationsOff` (true stored, false clears), `TestDeviceRecordWithoutNotificationsOff` (absent → 0), `TestDevicePayloadNotificationsOffUnknownToOlderHub` (a payload with the key decodes into a struct without the field), `TestHubPhonesJSONKeys` gains `notifications_off`.
- [ ] **Step 2: Run** `go test ./internal/hub/link ./internal/hub/wire ./internal/hub/state && go test ./cmd -run TestHubPhones`. Expected: FAIL (and the two guard tests fail until the column is listed).
- [ ] **Step 3: Implement** as listed above.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit** `feat(hub): the phone's notification permission in its device record (#2837)`.

### Task 5: Kit and phone — report the permission, show the line

**Depends on:** none (the hub ignores the field until Task 4).

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Relay/DevicePayload.swift` — `notificationsOff: Bool?`, key `notifications_off`, omitted when nil.
- Modify: `WatchtowerMobile/Sources/App/DeviceSettings.swift` — `var notificationsOff: Bool?` set through `func noteNotificationPermission(_ status: UNAuthorizationStatus) async` (maps per Global Constraints; when the value differs from the last written one it queues a device-record write behind `lastWrite`, as `sendWorkAlertsChange` does, and a failed write clears `keys.lastDeviceWrite` so the next foreground retries); `devicePayload(for:)` passes it.
- Modify: `WatchtowerMobile/Sources/App/AppRoot.swift` — at launch and on `scenePhase == .active` read `UNUserNotificationCenter.current().notificationSettings()` and call `noteNotificationPermission`.
- Modify: `WatchtowerMobile/Sources/Features/Settings/SettingsView.swift` `notificationsSection` — the line and an `Open Settings` button (`UIApplication.openNotificationSettingsURLString`) above the "When work stops" switch while `notificationsOff == true`; copy in `WorkAlertsCopy`.
- Test: the Kit test file that round-trips `DevicePayload` (find it with `grep -rl workAlertsOff WatchtowerKit/Tests`), `WatchtowerMobile/Tests/SettingsWiringTests.swift`.

- [ ] **Step 1: Write the failing tests**: Kit `testNotificationsOffRoundTrip` (true/false encoded, nil omitted); phone `testNotificationsOffWrittenOnChange` (`.denied` after `.authorized` → one write with `true`; the same status again → no write), `testNotDeterminedSendsNothing` (payload has no key), `testNotificationsOffRewrittenAfterFailedWrite` (a failing write then the next foreground writes again), `testNotificationsOffBannerShown`.
- [ ] **Step 2: Run** `make kit-test FILTER=DevicePayloadTests` and `make mobile-test MOBILE_FILTER=SettingsWiringTests`. Expected: FAIL.
- [ ] **Step 3: Implement** as listed above.
- [ ] **Step 4: Run** the same commands, `make lint-swift`, then `make mobile-shots` and compare the Settings shot with the mockup's iPhone card. Expected: PASS, the shot matches.
- [ ] **Step 5: Commit** `feat(mobile): tell the Mac when notifications are off, and say so in Settings (#2837)`.

### Task 6: Desktop — the two lines

**Depends on:** Task 3, Task 4 (the keys).

**Files:**
- Modify: `WatchtowerDesktop/Sources/ViewModels/MobileHubCLI.swift` (`Phone`) — `apnsFailure: String?`, `apnsFailureAt: String?`, `notificationsOff: Bool?` (absent keys decode as nil: an older CLI).
- Modify: `WatchtowerDesktop/Sources/ViewModels/MobileSettingsModel+Indicators.swift` — `notificationsOffLine`, `apnsFailureLine(reason:at:)` (copy per Global Constraints; time in the user's locale `d MMM, HH:mm`), fields on `PhoneRow`, `indicatorLines` order `[notificationsOffLine, apnsFailureLine, mailboxLine, updatesLine, undeliveredLine, alertsLine]`.
- Test: `WatchtowerDesktop/Tests/MobileSettingsModelTests.swift`.

- [ ] **Step 1: Write the failing tests**: `testNotificationsOffLine`, `testApnsFailureLine`, `testApnsFailureLineNamesRelayProblem` (each of the five relay reasons gets the suffix; `PayloadTooLarge` does not), `testBothLinesShowTogether` (order), `testAlertsLineKeptUnderRefusal`, `testOlderCLIWithoutNewKeys` (no new lines).
- [ ] **Step 2: Run** `make test-swift FILTER=MobileSettingsModelTests`. Expected: FAIL.
- [ ] **Step 3: Implement** as listed above.
- [ ] **Step 4: Run** the same command, `make lint-swift`, and `make desktop-shots DESKTOP_SHOTS=<dir>`; compare the Phones row with mockup states A–C. Expected: PASS, the shots match.
- [ ] **Step 5: Commit** `feat(desktop): APNs refusal and notifications-off lines on the phone row (#2837)`.

### Task 7: Docs

**Depends on:** Tasks 1–6.

**Files:**
- Modify: `docs/features/go-hub.md` (status `apns_failures`, `hub phones` keys, the control), `docs/features/relay-client.md` (`PUSH_HEALTH_CHANGED`, `SlotHolder` fields), `docs/features/mobile-companion.md` (`notifications_off`, the v1 limit F9: a change while the app is never opened is not seen), `docs/features/README.md` summaries, the user guide page for Mobile settings in `docs/guide/`.

- [ ] **Step 1: Edit** the pages.
- [ ] **Step 2: Run** `go test ./docs/guide`. Expected: PASS (8 KB page cap).
- [ ] **Step 3: Commit** `docs: push failures and notification permission (#2837)`.

---

Order: Task 1 → Task 2 → Task 3. Tasks 4 and 5 run in parallel lanes from the start: the spec orders T4 → T5, but T5 only sends a field an older hub ignores (F6) and Task 6 waits for T4, so nothing ships against a hub without the column. Task 6 after Tasks 3 and 4. Task 7 last. Umbrella branch: `feature/push-failure-visible`. The relay deploy (staging, then prod, Task 1 Step 6) goes out before the umbrella PR merges; the hub works without it (F4).

Out of scope: pushes arriving with no body (the extension looked up the alert key under an upper-case hub id while a lower-case link stored it, and some of its failure exits logged nothing). That is a separate fix on `fix/push-alert-hubid-case` (target #2857, owner's go in ask #2411), straight into main.
