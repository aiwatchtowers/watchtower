# Mobile companion

The iPhone app is a remote for a Watchtower host, called a **tower** on screen: a Mac with the app, or a headless server. It shows sessions, the board, asks, the Inbox, the calendar, recordings, chats and usage, and sends the owner's actions back. All data is end-to-end encrypted between the two. This note is the overview: each part has its own note.

Specs: [business](../superpowers/specs/2026-10-07-mobile-poc-business.md), [technical design](../superpowers/specs/2026-10-07-mobile-poc-design.md), [phone-hub protocol](../superpowers/specs/2026-10-31-hub-phone-protocol-design.md).

## The notes

| To change | Read |
|---|---|
| keys, envelopes, the locked phone, metadata, vectors | [mobile-companion-encryption.md](mobile-companion-encryption.md) |
| linking, removing, key rotation | [mobile-companion-linking.md](mobile-companion-linking.md) |
| several towers on one phone | [mobile-companion-multi-hub.md](mobile-companion-multi-hub.md) |
| session records, Settings → Mobile (the lines and their tones), recordings on the Mac | [mobile-companion-hub.md](mobile-companion-hub.md) |
| the shared Kit: transports, the transport seam, replica, outbox | [mobile-companion-kit.md](mobile-companion-kit.md) |
| fetching, reading the replica, background rules | [mobile-companion-sync.md](mobile-companion-sync.md) |
| the app's shell, tabs, Settings, the data's age, usage on the phone, diagnostics (measurements) | [mobile-companion-phone.md](mobile-companion-phone.md) |
| Now and the Inbox tab | [mobile-companion-inbox.md](mobile-companion-inbox.md) |
| sessions, session start and session close, board, asks, typing, images, permission answers | [mobile-companion-workbench.md](mobile-companion-workbench.md) |
| calendar, recorder, uploads, recap | [mobile-companion-recordings.md](mobile-companion-recordings.md) |
| work alerts and pushes on the phone | [mobile-companion-alerts.md](mobile-companion-alerts.md) |
| build, test, signing, TestFlight, CloudKit environments | [mobile-companion-build.md](mobile-companion-build.md) |

Near by: the hub [go-hub.md](go-hub.md), the relay transport [relay-client.md](relay-client.md), the optimistic apply [live-link.md](live-link.md), the AI chat [iphone-chat.md](iphone-chat.md), the two-column layout [iphone-duo.md](iphone-duo.md), a headless host [always-on-hub.md](always-on-hub.md).

## Architecture

- **The hub** is Go code (`internal/hub`), run by the daemon. On a Mac with the app it runs once the owner turned Mobile on, on a headless host after `hub enable`. `hub.lock` allows one hub per state folder; while a hub holds it, the CLI writes through `hub.sock`. `WatchtowerCore` does not know the Kit (`PublicAPISurfaceTests`).
- **Two transports**, and `hub_meta.transport` names the active one:
  - **CloudKit**, on a Mac with the app only, through the signed helper `WatchtowerCloudBridge.app`. The helper carries sealed envelopes and holds no hub key.
  - **The hosted relay**, on any host, for a phone with a Relay subscription. A headless host has only this one. A Mac with the app links phones over CloudKit whichever transport is active.
- **Who writes where (CloudKit).** The hub is the only writer of `DataZone-<hub_id>`. Phones write requests to `RelayZone-<hub_id>`. Both zones are in the private database of the Mac's Apple ID. A phone with another Apple ID reaches them through shares: DataZone read-only, RelayZone read-write.
- **On the relay** the hub writes `data/<hub>`, reads one mailbox per phone (`relay/<hub>/<phone>`) and links new phones through `pair/<slot>`.
- **Kinds.** Hub records are `SliceKind`s, phone records are `RelayRecordKind`s (`action`, `recording_upload`, `workbench_upload`, `device`, `hello` and more). Inside the app a record is named `<kind>-<id>`. On the wire the kind is always `"wt"` and the name is an HMAC. Only `heartbeat`, `keybox-<device_id>` and `hello-<device_id>` keep fixed names, and an alert's signal is `sig-<wire name of the alert>`.
- **Sealing sits above every transport**: `SecureTransport` in the Kit, `internal/hub/secure` in the hub, where each transport refuses anything the sealer did not build. Hub records go sealed up to the replica, which verifies and opens them. Nothing is ever sent as plain text. On the phone itself the offline chat copy is the exception: it is kept in the clear ([mobile-companion-encryption.md](mobile-companion-encryption.md#file-protection-on-the-phone)).
- **The transport seam.** CloudKit types stay below it: `SeamBoundaryTests` keeps `import CloudKit` inside the Kit's `CloudKitTransport/`. Above it are the neutral types `RecordOrigin`, `HubRoute`, `LinkInvitation`, `PushWake`, `LiveTransport`.
- **The Desktop** reads the hub only through `watchtower hub … --json` and the control socket, never `hubstate.db`.

## Organization policy

The managed preference `MobileSync` decides the hub ([mdm-policy.md](mdm-policy.md)).

- `off` stops it (`policy_off`) and locks the toggle. It keeps the owner's switch as stored and **never unlinks a phone**; only the owner's switch does that.
- `workbench_only` publishes only the kinds of `sources.WorkbenchOnlyKinds`, the heartbeat and the device grants. Every other kind is published empty, so the phone deletes it, and recording uploads are refused.

## Keep the Mac awake

`HubKeepAwake` (Desktop) holds one `PreventUserIdleSystemSleep` assertion (`MacAwakeAssertion`) while **all** of these are true, checked every 30 s (`KeepAwakePolicy.shouldHold`): the hub runs, the owner's switch in Settings → Mobile is on (`mobileKeepAwake`, on by default), a board agent session is live (a plain shell does not count), and a phone was in touch in the last 24 h.

- The contact time is the hub's `phone_contact_at`: an accepted action, or a linked phone's own `device` record, which the phone rewrites on the return to the foreground when it is over an hour old (`DeviceSettings.touchIfStale`).
- Quitting the app drops the assertion. A Mac with a closed lid on battery still sleeps. Without the app nothing holds the machine awake for a phone; the daemon's own hold is only for Watchman's upkeep (`SetWatchmanAwake`).

## Known limits

- **Availability.** Apple, the relay or someone with the Apple ID can delete, hold back or delay records. In the shared scope a share member can overwrite other phones' requests until they are swept. The phone can show that data is old; it cannot prevent this.
- **No order in the relay zone** beyond the outbox's own rules: replay is stopped by the ledger of record names, the age window and the per-record `(epoch, seq)` guard.
- **A new phone, a reinstall or a new Mac means linking again.** No key is backed up or synced.
- **Linking with another Apple ID** is tested only against fakes. Its work alerts are best effort: the phone posts them after a fetch, as often as iOS wakes it.
- **No rotation by hand** after a suspected leak: the keyring has the reason `manual`, and nothing in the product calls it.
- An unknown `recording_upload` status reads as `pending` on both sides, so an older hub could take an upload again that a newer one already marked.
- The macOS notice of a phone's request to type opens nothing when clicked. The answer is in Settings → Mobile.
- A phone allowed to type without ever asking has no stored request, so turning its own toggle off does not revoke the grant. Revoke on the Mac does, and the phone sends nothing while its toggle is off.
- `permissions_requested` sent in the hello of a new link is not stored. Only the later `device` record counts.
