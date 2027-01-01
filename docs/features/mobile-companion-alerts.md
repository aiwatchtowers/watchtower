# Mobile companion: work alerts on the phone

How an alert about a stopped session, an ask or a permission request reaches the lock screen. Overview: [mobile-companion.md](mobile-companion.md). What is sent and when, channels and quiet hours: [notifications.md](notifications.md) and [go-hub.md](go-hub.md). The alert keys and the extension's Keychain copy: [mobile-companion-encryption.md](mobile-companion-encryption.md). Chat and live pushes: [iphone-chat.md](iphone-chat.md), [live-link.md](live-link.md).

Three paths, one content type. All of them build the notification from the Kit's `WorkAlertContent` (title, body, thread `session-<id>`, `chat-<id>`, `workbench-<id>` or `notice-<category>`, `userInfo` keys in `WorkAlertContent.Key`), so a tap routes and a settled alert is swept in the same way.

| The hub is reached over | Who shows the alert |
|---|---|
| Relay | an APNs push; the NotifyService extension opens the sealed body ([relay-client.md](relay-client.md)) |
| iCloud, private scope (the same Apple ID) | a CloudKit query subscription on the `WatchtowerSignal` record; the extension fetches and opens the alert |
| iCloud, shared scope (another Apple ID) | the app itself posts a local notification after a fetch |

On any failure the extension delivers a generic text.

## The subscription (private scope)

- `AlertSubscriptionRegistrar` registers it per hub after the engine starts, and removes it when the phone-wide **Notifications on this iPhone** switch is off (`DeviceSettings.workAlerts`, key `notifications.workAlerts` in the app-group suite) or the hub is unlinked or forgotten.
- It follows the link's CloudKit route whatever transport the session is on. On the relay the hub writes no signal, so it is silent there and in place for a switch back. A relay-only hub has none.
- Calls run one at a time and the newest request wins. A failed save or delete is retried by the next launch, foreground return or toggle. A permanent refusal (`CloudKitPushWake.isPermanentRefusal`, for example Production without the schema) is not sent again until the next launch or a toggle: otherwise every foreground return would repeat it.
- It fires on **record creation only**, so a re-raised alert needs a new `sig-` record.

## Local alerts (shared scope)

Apple allows no query subscription in the shared database, so `SharedAlertPoster` posts the alerts after every fetch of such a hub, in the background too.

- It reads the stored alert envelopes (`ReplicaStore.alertEnvelopes`; the class is in the plaintext header, so rows a locked phone could not index are listed too), opens each new one with `AlertOpener` over the hub's `AlertMaterial` (readable after the first unlock) and posts it under `work-alert-<hub_id>-<key>`.
- The first fetch of a hub posts nothing and takes every alert as seen: the hub keeps alerts for 7 days, and they must not arrive as a burst. Moving to the relay forgets the seen list for the same reason (`forgetSeen`).
- What was seen is in `hub.<hub_id>.sharedAlerts.seen`. It is saved **before** the first post, so two fetches never post one alert twice. An entry whose record left the replica is dropped. An alert whose key was already shown under another wire name counts as seen and is not posted again. It goes with the hub's other choices on unlink.
- With the switch off nothing is posted, and what arrives meanwhile counts as seen.
- A record that does not open is skipped, logged as a code and tried again on the next fetch.
- It runs only when iOS lets the app fetch, so an alert can be late. Settings says so (`WorkAlertsCopy.sharedFootnote`).

## After the alert

- After each fetch while the app is active the phone removes the alerts that are settled (`ResolvedAlerts`, `DeliveredAlertCleaner`). It reads the replica the fetch left, never the screens' snapshot, which lags. There is a 120 s grace. An absent record settles an alert only after a fetch later than the delivery.
- A session that works again settles its stop alert only when its state is newer than the stop or a fetch came after the delivery: the replica may still hold the state that the stop ended. A notice goes by age alone, after 7 days.
- `AppDelegate`'s two `UNUserNotificationCenterDelegate` methods are the completion-handler forms, and each completion runs on the main thread through `MainThread.run`. Do not turn them into the async forms: those complete from the cooperative pool, and UIKit's main-thread assertion then aborts the app on a tap.
