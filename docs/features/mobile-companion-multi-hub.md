# Several towers on one phone

One iPhone links up to four towers (`HubRegistry.limit`). Each tower is its own session with its own files and keys; the towers share only the app-wide parts and the hold for unsent recordings. Part of [mobile-companion.md](mobile-companion.md). Spec: `docs/superpowers/specs/2026-10-11-mobile-multi-hub-design.md`. The link flow itself is in [mobile-companion-linking.md](mobile-companion-linking.md); which transport a tower uses, in [relay-client.md](relay-client.md).

Code: `WatchtowerMobile/Sources/App/Hubs/`, `App/AppRoot.swift`, `App/AppEnvironment.swift`, `Features/Hubs/`, `Features/Settings/MacsView.swift` and `MacsModel.swift`.

## Registry and files

- **`HubRegistry`** is `hubs.sqlite` (GRDB): one `HubRow` per tower (the link record as JSON, flavor, `sort_order`, state `linked` or `unlinked_by_mac`, `grant_missing_since`, last heartbeat, `linked_on`) plus the active hub id. `upsert` refuses a fifth hub (`HubRegistryError.full`); `remove` and `move` renumber.
- **Where files live.** The registry and the transport stores are in the app's own Application Support, **outside the app group**: iOS kills an app that is suspended holding a lock on an app-group file (exit code 0xdead10cc). Do not move them into the group. `HubPaths` gives the paths per hub id:

  | What | Path |
  |---|---|
  | Replica | `<app group>/hubs/<hub_id>/replica.sqlite` |
  | Transport stores | `<Application Support>/hubs/<hub_id>/cloudkit-transport.sqlite`, `relay-transport.sqlite` |
  | Recordings | `phone-recordings/hubs/<hub_id>/` |
  | The hold, shared by all hubs | `phone-recordings/.held`, behind `HoldGate` |

- **A hub id is a path component.** `HubPaths.isValidHubID` (not empty, no `/`, `\` or NUL, no leading `.`) gates every path and a removal's recursive delete.
- `HubPaths.prepare` creates the hub's directories in protection class C: they hold ciphertext that background work reads after the first unlock.

## Sessions

- **`HubSession`** holds everything of one tower: replica, hydrator, outbox and relay feed over one transport, the observed slices, the recorder and uploader, `DeviceSettings`, the fetch machinery and the safety poll. `HubSessionFactory` builds it.
- **`AppEnvironment`** holds the sessions in the registry's order and the app-wide parts (navigation, seen recaps, the badge), and forwards the per-hub API to the active session. `AppEnvironment.live` builds one session per row; the registry's active hub goes on screen, else the first. A row that the tower removed is built stopped and frozen. Tests build `AppEnvironment.single`.
- **Keys are per hub.** One device identity serves every hub; link keys live under the hub id. Each session has its own sealed stack, its own sequence ceiling (`raiseSeqFloor` carries a removed session's ceiling to a rebuilt one of the same hub), its own unlock observer and keybox signal. Keys of another hub throw `HubSessionError.keysOfAnotherHub` when a session is built; only the demo's towers share a pairing.
- **A hub without stored link keys never sends.** Its session wipes its transport store's queue at init and never starts its engine (`startsEngine`), because a store from a build before encryption may still queue plaintext. The launch removes such links with the re-scan notice (`dropUnencryptedLinks`), before the orphan pass. A Keychain that cannot answer starts no engine and wipes nothing in that launch.
- **Roles** (`SessionRole`, `SessionCadence`). The session on screen is `active`, the others `inactive`. Safety poll: active 60 s; inactive 300 s, or 60 s while it has unsent actions or uploads, so its echoes return. On return to the foreground the active session fetches unless its last success is under 5 s old, an inactive one when it is 300 s stale. Nothing polls in the background.
- **Pushes** go by origin: `PushWake.origin(ofRemoteNotification:)` against each `HubSession.route?.pushOrigin`. An unknown origin makes every session fetch. The outcome is `.newData` when any session brought something, `.failed` when all failed, else `.noData`.
- **Badge.** The sum of open asks over the hubs that can still answer them (`openAskTotal`). It is seeded silently, so a launch never shows 0 for a moment.
- **Settings per hub.** Workbench choices are keyed `hub.<hub_id>.device.*`. A choice made while no tower is linked is adopted by the hub whose link completes (`adoptUnlinkedChoices`); a removal deletes the hub's keys (`removeChoices(of:)`).

## One tower's failure stays its own

- **Its files do not open.** The row gets no session and goes into `AppEnvironment.unopenedHubIDs`; the other towers boot. The switcher shows "Couldn't open this tower's data on this iPhone", not selectable, and Settings → Towers offers **Forget**. Forget removes the row, its settings and its Keychain keys, sends no farewell (there is no transport), and still leaves the iCloud shares in `shared` scope, since nothing else would ever free that seat. The files stay for the orphan pass.
- **Its row does not decode.** `HubRegistry.unreadableHubIDs()` lists it; it shows as "Unknown tower" with "Couldn't read this tower's link on this iPhone" and **Forget**, in its own place in the order, and counts toward the limit. Its scope is unknown, so Forget touches no share. `HubBoot` compares disk with `hubIDs()`, which includes unreadable rows, so their files are never taken for orphans.
- **No tower opens but the registry is not empty.** The app shows `UnopenedMacsView` instead of Welcome (`AppRoot.showsUnopenedMacs`), with each tower's problem, **Forget**, **Try Again** (`reopenHubs`, the launch's own steps again) and adding a tower. Only forgetting the last one leads to Welcome.
- **The last tower goes.** `remove` keeps the closed active session as `retained` until another hub activates, because views still on screen read it. Once the onboarding branch has appeared, `releaseRetained` lets it go and its replica closes.

## Removing a tower

`AppRoot.removeHub` is the only removal path. A second call for the same hub waits for the first and counts nothing. The order matters:

1. Take the registry row, **before the first await**: a kill later leaves orphan files, never a hub that comes back.
2. Put the next tower on screen, or Welcome.
3. Send the `unlinked` farewell (10 s cap; a kept one is sent again later, see [linking](mobile-companion-linking.md)), stop a running capture, shut the session down.
4. Hand its recordings to the hold. If the hand-over reports a problem, the files stay for the next launch's orphan pass.
5. Close the replica and the transport store (`closeDatabases`), **then** delete the directories. A connection still open on deleted files breaks a new database at the same path (`disk I/O error`, `database is locked`) when the same tower is linked again.

Other endings:

- **The tower removed the phone**: the row becomes `unlinked_by_mac` and `HubSession.freeze(as:)` stops sync and writes. The replica stays readable until the owner chooses **Forget**. A new scan of a frozen hub starts from empty files.
- **The iCloud account changed** (`LinkingViewModel.accountChanged`): every tower linked over iCloud is removed and its recordings are not carried; they are reported "Not sent". Relay links depend on no iCloud account and stay. A sign-out removes nothing.
- **Orphans.** `HubBoot.removeOrphans` clears hub directories with no row, except the pending link's: it builds a session on each, hands the recordings to the hold, closes it and deletes. It runs inside background work (`hub-orphans`), and `LinkHost.prepare` waits for it, so a cold launch by a link URL never loses the files of the hub it is linking.
- **Single-hub data** of an old build moves into the hub's directories once (`HubBoot.migrateF1`): side files first, the database last, so a database at the target means the move finished. A failed move throws before the registry is written, and the next launch tries again.

## Recordings across towers

- **One microphone.** The recorder that owns it, or whose screen is open (`holdsMicrophoneOrScreen`), stays the app's recorder after a switch and blocks a new capture on every tower until it closes.
- **A recording goes to the tower it started on.** The recorder says "Recording for <tower>" when that is not the one on screen. **See recordings** puts that tower on screen first (`showRecordings`).
- **The list** shows the active tower's recordings plus held ones for towers with no session (`AppEnvironment.heldRecordings`), never those of another linked tower.
- **The hold** (`RecordingHold`): unsent audio of a removed tower waits with a manifest naming its hub and is adopted when that tower is linked again (`adoptHeld`): "Waiting for <tower> — link it again to send". It never goes to another owner's tower. Audio that the wipe could not classify goes to `.held/unreadable` and is never sent.

## Switcher and Settings → Towers

- **`HubSwitcherChip`** is in the header row of every tab root: the active tower's name and state, and the other towers' open asks in words ("+1 question on Home Mac"). With one tower it is plain status. With several it opens `HubListSheet`: name (a short id suffix when two are equal), flavor, online dot (heartbeat under 35 min old), "Offline N days", "Removed this phone", the last fetch's problem and the ask count.
- **A switch** (`AppEnvironment.activate`) resets navigation and rebuilds the tab content. The recorder cover, the scan cover and the banners live outside it, so a running capture survives.
- **Settings → Towers** reorders rows (`moveHub`, blocked while a link flow is busy) and has one destructive action per row (`MacsModel.action`): **Forget** for a tower that removed the phone, or that has been offline 7 days (`HubListModel.forgetAfterDays`), which also sends the farewell; else **Unlink**. The demo hides both (`MacsView.offersRemoval`). Adding a tower is off at the limit.
- **Demo.** `DemoSeed.hubs` seeds two in-memory towers ("Acme Mac", "Home Mac"), so the chip, the switcher and the list run unchanged.

## Tests

`HubRegistryTests`, `HubBootTests`, `MultiHubEnvironmentTests`, `MultiHubRecordingTests`, `HubSwitcherTests`, `MacsModelTests`, `FetchCadenceWiringTests`, `AppRootWiringTests`, `LinkingViewModelTests`.
