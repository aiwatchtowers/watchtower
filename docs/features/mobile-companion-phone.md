# Mobile companion: the phone app

The shell of the iPhone app: how it starts, its tabs, Settings, the first load after linking, the line that tells how old the data is, usage, and the diagnostics. Overview: [mobile-companion.md](mobile-companion.md). How the phone fetches and reads the data: [mobile-companion-sync.md](mobile-companion-sync.md). Two columns on the foldable: [iphone-duo.md](iphone-duo.md).

## The hub is a "tower" on screen

- The phone calls a hub by its name ("Acme Mac is asleep", `TowerText.name`), else "your tower" or "Tower". "Mac" is wrong there: a hub can also be a server.
- The heartbeat's optional `hub_kind` (`mac` or `server`, written by the Go hub) picks the instructions. `TowerHost` points into the Mac app (Watchtower → Settings → Mobile) only for `mac` or for a hub that sends no kind. For `server`, and for any kind it does not know, it names `watchtower hub allow <phone> …`.
- Pairing (`PairingText`) cannot know the kind yet, so it explains the word and gives both steps.
- Mac-only strings live in `Features/Hubs/TowerText.swift`. `TowerWordGuardTests` fails on a new "Mac" string literal elsewhere under `Sources`, and in the shared chat views the phone draws (`WatchtowerChat/Sources/ChatUI` without `Platform/macOS`; those name the machine through `ChatHostText`).
- The Go hub's messages to the phone and the Kit's permission notes say "tower" too. A `device_not_allowed` refusal follows the hub kind (`handlers.Deps.ServerHost`): a Mac hub names the Settings step, a server hub names the `hub allow` command with the phone's id.
- The recording texts still say Mac, on purpose: the transcriber runs only on a Mac.

## Design layer

`Sources/DesignSystem/` holds the shared values and parts: tones (`PhoneTone`), spacing, radii, type scale, target status and priority marks, cards, rows, chips, bars. There is no custom colour or font: semantic SwiftUI colours, Dynamic Type, SF Symbols. Spec: `docs/superpowers/specs/2026-10-11-mobile-design-pass-design.md`.

- **Orange means "waiting for you" and nothing else.** Views paint only the tones their screen model hands them. Each model lists its `ToneUse`s with a role. `OrangeToneTests` runs every demo screen and fails on orange outside a waiting or ask role. The SwiftLint rule `orange_outside_phone_tone` forbids naming orange under `Sources/Features/` and `Sources/DesignSystem/` outside `PhoneTone.swift`.
- Pure screen models (`NowModel`, `BoardModel`, `SessionRowModel`, …) carry every string and tone a screen draws; the views only lay them out. The project has no snapshot library.

## Boot

- `WatchtowerMobileApp` builds one `AppRoot` for the app's lifetime. It owns the current `AppEnvironment` and the link flow, or shows `BootFailureView` when the boot fails (the Keychain, the registry).
- The replica lives in the app group `group.com.aiwatchtowers.watchtower.mobile`, so the notification extensions can read it. A signed build without that container refuses to boot rather than keep the replica elsewhere. One hub whose replica cannot open does not fail the boot; that hub is unopened ([mobile-companion-multi-hub.md](mobile-companion-multi-hub.md)).
- A build with the iCloud entitlement (a signed device build or TestFlight) runs the real transports and starts empty. Any other build (simulator, CI) runs `InMemoryCloudTransport` with `DemoSeed`. The demo pushes records through the transport as a hub would, so hydration and every decode path run end to end. Record names are fixed, so a re-seed upserts.

## Demo tour in the signed build

Welcome's **Try the Demo** runs `DemoTour.start(over:)`. App Review needs it: it has no tower.

- `AppRoot.tour()` has the two demo towers, keeps its files in `Caches/demo-tour` and its settings in the `demo-tour` defaults suite, sets no app badge and counts no battery events. A `DemoTourBanner` is above it. A tour that cannot start shows an alert.
- **Exit Demo** takes it off the screen at once. `endTour()` then stops a demo recording, shuts the sessions down, closes their databases and removes the directory and the suite. A new start waits for that, because both use one directory. A tour cut short by a kill is cleared by the next live launch (`clearTourLeftovers`) or by the next tour.
- A `watchtower://link` URL ends the tour and goes to the live root (`AppRoot.forwardsLinks`). The demo offers no way to add a tower (`MacsView.offersAdd`): a scan would run the real link flow against the owner's iCloud.
- The Relay card in the tour is the live one: `AppRoot.tour(over:)` uses the live `RelayAccountCenter`, so a purchase there is real and goes on after Exit. It may make the relay identity and send the push token. The tour changes nothing else of the live root.
- `DemoSeed`, `DemoHubKeys` and the in-memory transport therefore ship in Release. The fixed demo keys run only on the demo kind over `InMemoryCloudTransport` (`HubSession`'s precondition).
- The app and the NotifyService extension each carry a `PrivacyInfo.xcprivacy`; keep the two in step. Tests: `DemoTourTests`.

## Tabs

- **Inbox** (the Now cards, then the tower's Inbox), **Workbench**, **Chats**, and **Apps**: a round button beside the tab bar on iOS 26, a plain tab before it. Apps shows the next meeting with Record and the tiles for Calendar, Recordings, Usage, Towers and Settings.
- Tab roots have no large title. One header row carries the tower's status chip on every tab.
- The orange badge is on Inbox: `WorkbenchReplicaSnapshot.waitingCount` (open asks, pending permission requests, failed sessions this phone can continue) plus the Inbox's waiting rows (`InboxCenter.badge`). The app icon's badge counts only the first part, over every hub that can still answer.
- `RootTabView.configureTabBarAppearance()` sets the badge colour on every `UITabBarAppearance` item layout **and** through `UITabBarItem.appearance()`. With the latter alone iOS 26 draws it red.
- A minimized recording shows a red bar above the tabs.

## Settings

Pushed from the Settings tile; all of it is about the tower on screen.

- **This tower**: one status row (the name, then Online, Offline with its age, or Not connected). Online means a heartbeat under 2100 s old (`MacStatus.isOnline`); one stamped ahead of the phone's clock reads online. Under it: failed replica observations since launch (`ObservationHealth`; no row while healthy), **Last sync**, **Queued** (the outbox count) and a **Towers** row.
- **Accounts**: read-only, only when the heartbeat lists any.
- **Workbench**: three requests to the tower, kept per hub in `hub.<hub_id>.device.*`: **Type into sessions from this phone** (`typing_requested`, off by default), **Start sessions from this phone** (`start_sessions`, on) and **Answer permission prompts from this phone** (`permissions_requested`, off). Each shows "Waiting for your tower to confirm" until the grant record allows it.
- Each change rewrites that session's sealed `device` record. Writes run one at a time and the newest wins; a failed write reverts only its own change and shows the error. A choice made while unlinked is adopted by the hub whose link completes.
- **Notifications** opens its own screen ([notifications.md](notifications.md)). **Diagnostics** is below. Then the legal links and **Unlink** for the tower on screen (live builds only, with a confirmation). The other towers are in Settings → Towers.
- Tests: `SettingsWiringTests`, `RootTabTests`, `ReplicaWiringTests`.

## First load after linking

Spec: `docs/superpowers/specs/2026-12-24-phone-first-sync-design.md`. Code: `Sources/Features/FirstLoad/`, `HubSession+FirstLoad.swift`.

- **The mark.** `AppRoot.linked` calls `HubSession.beginFirstLoad` before the device goes on. The mark (`FirstLoadMark`) and the hub's hint (`FirstLoadHint`, sent in the mailbox, [relay-client.md](relay-client.md)) live in the replica's `replica_meta`, so a restart keeps both. `HubSession.firstLoad` is what the screen and the strip draw; nil means nothing is pending.
- **Its own fetch.** The session starts one full fetch right after linking, again after a restart, and once more when a ready hint leaves only a fetch to wait for. Only a fetch that read every zone counts.
- **Percent.** Received rows by kind, sealed at the link's epoch or later, each kind capped at the hint's count. At most 99 before the end, and it never goes back. With no count there is a moving bar and no number.
- **End.** A full fetch begun after the mark succeeded, the transport holds the whole data zone, and the heartbeat is in the replica. On the relay with `capabilities.first_load` also a `ready` hint of this link and a successful fetch begun after it. Over iCloud or with an older hub nothing more is known, and the hub publishes the heartbeat before the bulk: **the screen often closes there while the hub is still sending.** That is expected.
- **States.** Slow is 30 s in the foreground with nothing new. Stopped is a failed last fetch with none running (**Try again**). A `ready` hint with `missing` ends in "Almost everything is here" and does not open by itself: the mark stays until the hub sends the kinds or the owner taps **Open Inbox**. The iPhone does not auto-lock while the screen is loading.
- **Closing** opens the Inbox first, then asks for notification permission (only the system's first ask shows anything). **Open now** closes it early; a tap on a work alert does the same and opens the alert's screen.
- **The strip** (`FirstLoadStrip`, in the Inbox header) shows for the active tower while its load is pending and no linking flow or first-load screen is up. A tap reopens the screen.

## The data's age

`ReplicaFreshness` draws one line under the tower chip on the Inbox and Workbench roots, and as the first row of a workbench. It shows nothing while fresh, unlinked or before the first heartbeat. Spec: `docs/superpowers/specs/2026-11-16-phone-stale-data-line-design.md`; tests `ReplicaFreshnessTests`, `HubSessionLoadProgressTests`, `PushLaunchSocketTests`.

| State | When | Text |
|---|---|---|
| offline (red) | the relay has not answered for 60 s (`RelayBannerModel.unavailableAfter`) | "… this iPhone can't reach Relay" |
| stale (red) | the heartbeat is 35 min old or more | "… <tower> is not sending updates" |
| catchingUp (grey) | see below | "… loading from <tower>" |
| stuck (red) | the heartbeat's `stuck_since` is 10 min old or more | "… <tower> is not sending some updates" |

The order of the rows is the order of priority. The Inbox leaves offline to its own relay banner. An older hub sends no `stuck_since` and is never stuck.

- **Two stamps.** After a night away the data zone's heartbeat is at the tail of a long pull, so the hub also copies the stamp into the phone's mailbox ([relay-client.md](relay-client.md)). `ReplicaStore.heartbeat(from:store:)` gives `updatedAt`, the newer of the two: the tower is alive (chip, Towers list, Settings, board, chats gate, the day-old notice). `dataUpdatedAt` is the data zone's own: how old the data is (the as-of labels and this line). Do not merge them.
- **catchingUp** needs all three: alive by `updatedAt`, `dataUpdatedAt` 35 min old or more, and `HubSession.loadProgressAt` under 5 min old (`catchUpLimit`). Progress moves on every stored page, every new attachment and on coming to the foreground. A good end clears it, a failed one leaves it. So a load that delivers nothing for 5 min goes back to the red stale line.
- A phone with no data-zone heartbeat yet shows nothing from the mailbox stamp alone. The hub-removal check reads the data zone only.
- A tower whose clock runs more than 2 min ahead of the phone's loses the mailbox stamp (`ReplicaStore.mailboxStampFutureLimit`) and is seen only through the data zone.

## Usage on the phone

- **One record**, kind `usage`, name `usage-tower` (`internal/hub/slices/sources/usage.go`; the Kit's `UsageSnapshot`). It carries the plan limits exactly as `planusage.ReadStatus` publishes them (the hub never fetches or writes them) and the tower's AI spend for today, 7 days and 30 days. Percents are rounded, but a window under 100 % never rounds up to 100: the phone reads 100 as reached. At most 20 limits a plan. Failures arrive as a class, never as error text.
- **Only under `MobileSync = allowed`.** Under `workbench_only` the kind is not published and a published record is deleted (`TestWorkbenchOnlyPublishesNoUsage`, [mdm-policy.md](mdm-policy.md)).
- **Throttle.** The spend reads the whole ledger and every commit marks the kind dirty, so the payload is rebuilt at most every 5 min (`usageMinGap`; 30 s, doubling, while a read fails). A rebuild that moved only the clock keeps the cached bytes, so "updated …" reads the last change. After the tower's midnight the phone can have no "today" for about 6 min.
- **Screens** (`Sources/Features/Usage/`): a line at the top of Inbox, the **Usage** tile in Apps and the **Usage** screen. The line is hidden when the policy is off or when there is no plan to show and no spend today.
- **The text comes from the data** (the Kit's `UsagePresentation`), never from the provider's name: a plan with primary windows reads "5h N% · week N%", any other "N%".
- Plan limits older than 15 min (by the plan's `fetched_at`) show "as of HH:mm" in grey. Spend is never stale. A window whose `resets_at` has passed is last-known data: never reached, never toned, dimmed, and left out of the printed numbers unless every window has lapsed.
- **Read-only.** Pull to refresh there only redraws from the replica (`UsageScreenClock`): no fetch, no outbox flush.
- The screen also shows the tower's load ([mac-load.md](mac-load.md)).

## Diagnostics

Settings → Diagnostics → **Action timings and battery** (`DiagnosticsView`). It only measures.

**Battery.** One row per counter ("today · yesterday"), then the newest MetricKit daily report.

- The counters are the Kit's `EnergyCounter` (one integer per local day and `EnergyEvent`, 14 days kept): silent pushes, cold launches, fetches by trigger, CloudKit requests and recording upload attempts.
- `ColdLaunchClassifier` decides background or foreground once per process. It does not use `applicationState` at launch: a scene-based app reads `.background` there even on a tap. A prewarmed process counts only the owner's activation.
- The engine's own fetch runs are counted from `willFetchChanges`; a manual fetch's events are not.
- MetricKit reports go through `MetricSubscriber` into `MetricHistory` (`battery-metrics.json` beside the replica, 14 reports). MetricKit gives no foreground/background split of CPU time, so the split shown is run time.
- `BatteryDiagnostics.shared` holds both for the process, because the link flow replaces environments. Tests: `EnergyCounterTests` (Kit), `BatteryDiagnosticsTests`.

**Latency (measurements).** Three cards over the last 7 days, p50 and p90 per transport: "Action → result on screen" (`latency_samples`), "Tap → shown on this iPhone" (`latency_confirm`) and "Return to the app → data read" (`latency_wake`). The last two show only when the first has samples.

- The tables are in the replica. `HubSession.confirmWriter` writes the confirm times (`ConfirmInterval.ms`).
- One sample per intent: opening a session once per screen (`session_chat_request`), one per sent line (`session_input`), a start from the tap to the opened session (`session_start`).
- An attempt that failed, was closed, went to the background, was killed or was restored writes no sample, so the numbers describe only the good path.
