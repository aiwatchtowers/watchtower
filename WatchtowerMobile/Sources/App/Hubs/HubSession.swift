import Foundation
import Observation
import os
import UIKit
import WatchtowerHostedRelay
@_spi(DemoTransport) import WatchtowerSync

/// What a `HubSession` runs on: a live transport (CloudKit or the hosted
/// relay, by the hub's route) or the in-memory demo. Chosen by
/// `AppEnvironment`'s live and demo builders, injectable through the
/// designated init for tests. `.live` NEVER seeds: a real install starts
/// empty and hydrates from the user's own zones. (The Kit's
/// `TransportKind` names the live transport itself.)
enum SessionBackend: String, Sendable {
    case live
    case inMemoryDemo
}

/// What started a fetch (`HubSession.refresh(_:)`): counted per day for
/// the battery diagnostics.
enum FetchTrigger: Sendable {
    /// The safety poll's timed cycle.
    case loop
    /// A silent push.
    case push
    /// Pull to refresh.
    case pull
    /// The loop's first cycle on the return to the foreground.
    case foreground
    /// The boot's first fetch.
    case launch
    /// The link flow's grant reads.
    case link

    var energyEvent: EnergyEvent {
        switch self {
        case .loop: .fetchLoop
        case .push: .fetchPush
        case .pull: .fetchPull
        case .foreground: .fetchForeground
        case .launch: .fetchLaunch
        case .link: .fetchLink
        }
    }
}

/// What one fetch brought: a silent push reports it to iOS
/// (`UIBackgroundFetchResult`).
enum FetchOutcome: Sendable, Equatable {
    /// The replica or the relay feed took something in.
    case newData
    case noData
    /// The data fetch failed.
    case failed
}

/// How far a fetch reaches into CloudKit (board #724).
enum RemoteFetchDepth: Sendable, Equatable {
    /// The engine fetch plus the forced zone poll of both zones
    /// (`CloudKitTransport.pull()`): the safety poll, pull to refresh, the
    /// return to the foreground, the launch and the link flow.
    case full
    /// A silent push that arrived at `since`: CKSyncEngine's own run for
    /// it, or a fallback engine fetch (`CloudKitTransport.fetchForPush`),
    /// with the forced zone poll when `pollOnFallback` (a push in the
    /// foreground: the owner is looking) and without it in the background.
    case push(since: Date, pollOnFallback: Bool)
}

/// What the CloudKit transport tells the link flow (spec §9).
enum LinkSignal: Sendable {
    /// `shared` scope: the Mac's zones are gone (`TransportEvent.unlinked`).
    case unlinked
    /// An iCloud account sign-out or switch reset the transport.
    case accountChanged
}

/// A silent push's arrival: how many fetches had begun, when, and whether
/// the app was in the foreground.
struct PushArrival {
    let serial: Int
    let at: Date
    let inForeground: Bool
}

/// The phone's E2E key material for one hub (mobile E2E spec §2.6): the key store and the hub id its link is
/// stored under. The live app passes the Keychain store and the session's hub (`HubSessionFactory.live`).
struct PhoneKeys {
    let store: any PhoneKeyStore
    let hubID: String

    /// No link material: every seal throws `keysUnavailable` and the replica refuses every batch. Its throwaway
    /// identity lives in memory only.
    static func unlinked() -> Self {
        Self(store: InMemoryPhoneKeyStore(), hubID: HubSession.placeholderHubID)
    }
}

/// Why a hub session could not be built (mobile E2E).
enum HubSessionError: LocalizedError, Equatable {
    /// The session was handed another hub's keys: it would seal for, and
    /// open with, the wrong hub.
    case keysOfAnotherHub

    var errorDescription: String? {
        switch self {
        case .keysOfAnotherHub: "This tower's keys do not belong to it. Scan its code again."
        }
    }
}

/// Whether a hub's link keys are in the Keychain (its public signing key copy, readable after the first unlock).
enum HubLinkPresence: Equatable {
    case present
    case absent
    /// The Keychain could not say (a read error): nothing is decided.
    case unknown
}

/// The transport follower's hooks on a session (relay client Phase 3 Task 11), set by `AppRoot.wire`: the feed's
/// `transport_switched` / `hub_on_relay` controls and the hydrator's transport marker reach them, and the feed's
/// `transport_switch_rejected` reaches the upgrade (Phase 3b Task 19); with none set, nothing is decided (false) and
/// the feed keeps the control.
@MainActor
final class TransportSignals {
    var onControl: (@MainActor (ControlPayload) async -> Bool)?
    var onMarker: (@MainActor (TransportMarker) async -> Bool)?
    var onRejection: (@MainActor (ControlPayload) async -> Bool)?

    func control(_ control: ControlPayload) async -> Bool {
        await onControl?(control) ?? false
    }

    func rejection(_ control: ControlPayload) async -> Bool {
        await onRejection?(control) ?? false
    }

    func marker(_ marker: TransportMarker) async -> Bool {
        await onMarker?(marker) ?? false
    }
}

/// The handler of the keybox signal (`HubSession.onKeyboxChanged`), set after the hydrator that fires it.
@MainActor
private final class KeyboxSignal {
    var handler: (@MainActor () -> Void)?
}

/// One linked hub's whole object graph (multi-hub spec §5.3): the
/// on-device replica, the hydrator that pulls DataZone into it, and the
/// relay pair (`ActionOutbox` out, `RelayFeed` echoes in) over the same
/// transport and store, with the recorder and the uploader of its own
/// recordings folder. `AppEnvironment` holds one per hub, for the app's
/// lifetime, so its loop and in-flight work survive any navigation. Every
/// write goes out sealed, and the replica opens with, this phone's keys for
/// the hub (mobile E2E).
///
/// Every fetch feeds both consumers: it reaches CloudKit once (`RemoteFetchDepth`),
/// then hydrates DataZone and reads RelayZone from what that buffered.
/// The phone fetches when something changed (board #724): a silent push is
/// fetched at once, pushes landing during a fetch share one follow-up; a
/// safety poll (`SessionCadence`: every minute for the session on screen)
/// runs while the app is active and pauses whenever it is not, whatever
/// background mode keeps it alive.
@MainActor
@Observable
final class HubSession {
    /// The hub id of the key-less wiring (`PhoneKeys.unlinked()`): no hub has it, and it parses as a UUID.
    nonisolated static let placeholderHubID = "00000000-0000-0000-0000-000000000000"

    let store: ReplicaStore
    let backend: SessionBackend
    let outbox: ActionOutbox
    /// The cutoff of the relay actions this session owes a listing (`LinkRecord.relayActionsOwed`, F4), taken at init
    /// before anything could queue: the saved one, else the outbox's next seq. nil when the link it opened on owed none.
    let relayActionsCutoff: UInt64?
    /// `session_report_request` on opening a session detail, throttled per
    /// session for the app's lifetime.
    let reportRequests: SessionReportRequester
    /// `session_chat_request`, repeating while a chat screen is open.
    let chatRequests: SessionChatRequester
    /// The phone's board writes (status, priority, comments, new targets).
    let boardWriter: BoardWriter
    /// This hub's optimistic overlays (live link R5): the board writes and ask answers shown at tap time.
    let overlays: OverlayBook
    /// The owner's unsent ask answers, per ask: they survive navigation.
    let askDrafts = AskDraftStore()
    /// The phone's ask answers and what the Mac did with them.
    let askAnswerer: AskAnswerer
    /// The phone's session starts (with their progress) and stops.
    let sessionStarts: SessionStarter
    /// The phone's lines to sessions and Finish (PROJ-16).
    let sessionInputs: SessionInputSender
    let deviceSettings: DeviceSettings
    /// This hub's work-alert push subscription; nil for the demo.
    let alertRegistrar: AlertSubscriptionRegistrar?
    /// A shared-scope hub's local work alerts, posted after each fetch (ask #622); nil in any other scope.
    @ObservationIgnored private let sharedAlerts: SharedAlertPoster?
    /// The Workbench slices as the Inbox root, the Workbench tab and the tab badge
    /// draw them: one observation for the app's lifetime.
    let workbenchReplica = WorkbenchReplicaModel()
    /// This hub's AI chats (iPhone chat spec §6): the chat records, the sender, the list's search and row actions.
    let chats: ChatsCenter
    /// This hub's Inbox (mobile Inbox spec §7): the tab's tower client over the replica and the outbox.
    let inbox: InboxCenter
    let watchman: HubWatchman
    /// Settings → Notifications: the shared settings and the phone's writes to them.
    let notificationSettings: NotificationSettingsCenter
    /// The chat uploads waiting for their echo (the Kit's uploader keeps no ledger).
    @ObservationIgnored let chatUploads: ChatUploadLedger
    /// The workbench images uploading for a workchat line, a session start or a new target (`stagedImages`).
    @ObservationIgnored let workbenchUploads: WorkbenchUploadLedger
    /// Takes settled work alerts out of Notification Center after each successful fetch or engine apply.
    private let alertCleaner: DeliveredAlertCleaner
    /// The sweep's own decode cache: its reads never race the screens' observation over one cache.
    @ObservationIgnored private let alertSweepCache = ReplicaDecodeCache()
    /// The calendar slices as the Apps tab's agenda and the Inbox's meeting row draw them.
    let calendarReplica = CalendarReplicaModel()
    /// The tower's plan limits and AI spend as the usage line, the Apps tile and the Usage screen draw them.
    let usageReplica = UsageReplicaModel()
    /// This Mac's load on the Usage screen, asked for while it is looked at.
    @ObservationIgnored private(set) lazy var macLoad = Self.makeMacLoad(outbox, route: route, foreground: isActive)
    /// The ordered outbox as the phone shows it (relay client Phase 1): waiting and Not delivered counts, and
    /// whether the outbox's last flush stopped on a refusal. Always empty for a hub on today's path.
    private(set) var outboxBacklog = OutboxBacklog.empty
    @ObservationIgnored private var backlogObservation: ResilientObservation?
    /// The last flush (and sweep) the session started without waiting for it (`startOutboxWork`).
    @ObservationIgnored private(set) var outboxWork: Task<Void, Never>?
    /// The last `epoch_ack` the session queued after a raised epoch (`keysMerged`), not awaited (tests wait on it).
    @ObservationIgnored private(set) var epochAckWork: Task<Void, Never>?
    /// How long `shutDown()` waits for the outbox's chain before it goes on.
    @ObservationIgnored var outboxDrainCap: Duration = .seconds(10)
    /// Waits out `outboxDrainCap` in `shutDown()`, cancelled once the chain drained; tests replace it.
    @ObservationIgnored var outboxDrainSleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// The phone recorder (record a meeting or a voice note), owned for the
    /// app's lifetime so a capture survives any navigation.
    let recorder: PhoneRecorderController
    /// The phone's recordings and their way to the Mac.
    let phoneRecordings = PhoneRecordingsModel()
    /// The hub whose zones this session syncs: held recordings of this hub
    /// are adopted here.
    let hubID: String
    /// Where this session's link lives, which a silent push names
    /// (`AppEnvironment.handlePush`); nil for the demo.
    let route: HubRoute?
    /// A `hub_on_relay` control reached this session's mailbox (relay client Phase 3 Task 10).
    @ObservationIgnored private let hubOnRelay = HubOnRelaySighting()
    /// Recordings a wipe carried over (board #63), outside the replica,
    /// shared by every hub; nil holds nothing.
    @ObservationIgnored let hold: RecordingHold?
    /// The hold's manifest as this session last read it (its boot's
    /// adoption, `reloadHeldRecordings`): every hub's held recordings,
    /// this one's only when its adoption failed. Another session may adopt
    /// its own since, so the list can be stale for other hubs: the
    /// Recordings list reads `AppEnvironment.heldRecordings`, which keeps
    /// none of another linked hub's.
    var heldRecordings: [HeldRecording] = []
    /// Where each of `heldRecordings`' audio was when the hold was last
    /// read (`RecordingHold.audioURL(of:)`), by id, for Share; a recording
    /// whose audio is gone has none.
    var heldAudioURLs: [String: URL] = [:]
    /// The audio in the hold's `unreadable` folder as this session last
    /// read it (with `heldRecordings`): shared by every hub, never sent.
    var unreadableAudio: [UnreadableAudio] = []
    /// The hub's name as the switcher shows it (`HubDisplayName`), set by
    /// the root from the registry; nil before (tests, the demo).
    var hubName: String?

    /// This phone's link, nil until the link flow sets one. The demo
    /// transport is linked to `DemoSeed.device`.
    private(set) var linkedDevice: LinkedDevice?
    /// false while the link stands but nothing may be sent (a hub the Mac
    /// removed, frozen: multi-hub spec §6.1): the outbox and the uploader
    /// refuse as if unlinked.
    private(set) var writesAllowed = true

    /// What the replica's badge needs of the phone's typing (#1785 follow-up), all observable: the device that may
    /// write to this hub (none while unlinked or frozen) and the owner's typing toggle.
    private var typingState: (deviceID: String?, requested: Bool) {
        (writesAllowed ? linkedDevice?.deviceID : nil, deviceSettings.typingRequested)
    }

    /// The link flow's hooks (`AppRoot`): the transport's link signals, and
    /// a call after every successful fetch (the heartbeat checks).
    @ObservationIgnored var onLinkSignal: (@MainActor (LinkSignal) -> Void)?
    @ObservationIgnored var onFetched: (@MainActor () -> Void)?
    /// `heartbeat`'s stamp moved (`readHeartbeat`), maybe midway through a fetch (#2771).
    @ObservationIgnored var onHeartbeatMoved: (@MainActor () -> Void)?
    /// A keybox (this phone's `device_grant`) was indexed: a rotation's new
    /// epoch keys, or Remove on the Mac. Fires after unlock, from the
    /// hydrator's `onRecordsApplied`.
    var onKeyboxChanged: (@MainActor () -> Void)? {
        get { keyboxSignal.handler }
        set { keyboxSignal.handler = newValue }
    }
    @ObservationIgnored private let keyboxSignal: KeyboxSignal
    /// The transport follower's hooks (`AppRoot.wire`): the hub's switch controls and its transport marker.
    @ObservationIgnored let transportSignals = TransportSignals()
    /// The unlock signal reached the environment (after its own indexing): the link flow reconciles the
    /// keybox's epoch keys with the Keychain (final review Phone I-1).
    @ObservationIgnored var onKeysAvailable: (@MainActor () -> Void)?
    /// The environment seals and opens with this device's keys for its hub;
    /// false: the key-less wiring (no device keys yet, or no hub).
    @ObservationIgnored let hasDeviceKeys: Bool
    /// Whether this hub's link keys are stored (the demo always has them).
    @ObservationIgnored let hubLink: HubLinkPresence
    /// The CloudKit engine may start: only for a hub whose link keys are
    /// stored. A hub without them (a link made before E2E, kept by an
    /// earlier build) never sends its transport store's persisted queue,
    /// which may hold plaintext saves of that build; the queue is wiped at
    /// init and the link flow drops the hub (`dropUnencryptedLinks`).
    var startsEngine: Bool { hubLink == .present }

    /// When the phone last fetched from the Mac successfully (Settings →
    /// Your Mac → Last sync); nil before the first successful fetch.
    private(set) var lastSyncAt: Date?
    /// The Mac's heartbeat as the last read left it (`readHeartbeat`, merged with the mailbox stamp, #2771, its only
    /// writer: settable for `HubSession+LoadProgress`); nil before one, or when the replica's DataZone has none.
    var heartbeat: HeartbeatPayload?
    /// When the current load last moved (#2771); its writers and their order are in `HubSession+LoadProgress`.
    var loadProgressAt: Date?
    /// The pending first load of a tower just linked (#3549); this and the next two: written by `HubSession+FirstLoad` only.
    var firstLoad: FirstLoadProgress?
    @ObservationIgnored var firstLoadTracker: FirstLoadTracker?
    /// Whether the phone has a network, watched only while a first load is pending.
    @ObservationIgnored var networkPath: (any NetworkPathReading)?
    @ObservationIgnored let makeNetworkPath: @Sendable () -> any NetworkPathReading
    /// Why the last fetch failed (multi-hub spec §6.3: the hub's row shows
    /// it); a successful fetch clears it.
    private(set) var lastFetchError: String?
    /// Whether this session is the one on screen (multi-hub spec §5.3): it
    /// sets the safety poll's wait and the foreground-return rule.
    private(set) var role: SessionRole = .active
    /// How long a push waits for CKSyncEngine's own fetch run to begin
    /// before fetching through the engine itself.
    static let pushEngineGrace: TimeInterval = 2

    /// false while the app is not active (inactive or in the background):
    /// the safety poll is paused. Seeded from the app's state at launch, so
    /// a launch into the background (a silent push) never polls; the
    /// scene's first active phase sets it (`setActive`).
    private(set) var isActive: Bool
    /// true while the safety poll runs.
    var isLooping: Bool { loopTask != nil }
    /// Fetch cycles the loop has begun (a cancelled loop begins none).
    @ObservationIgnored private(set) var fetchCycles = 0

    @ObservationIgnored let transport: any CloudSyncTransport & Sendable
    /// The demo hub's sealing transport over the in-memory one (nil off the demo): the launch seed and the demo chat
    /// hub write through it, so one seq allocator orders both.
    @ObservationIgnored private let demoSealing: SecureTransport?
    /// The demo Mac's chat engine (#3353): answers the Chats tab with no Mac (nil off the demo).
    @ObservationIgnored let demoChats: DemoChatHub?
    /// `transport` when it has a lifecycle and live events (nil for an in-memory stand-in).
    @ObservationIgnored private let liveTransport: (any LiveTransport)?
    /// A background boot on the relay left `liveTransport.start()` to the first activation.
    @ObservationIgnored private var relayStartOwed = false
    /// That activation's start: `shutDown` waits for it before stopping the transport.
    @ObservationIgnored private var relayStart: Task<Void, Never>?
    /// The CloudKit transport's own store (nil for any other transport):
    /// read-only here, for what still waits in its send queue.
    @ObservationIgnored let transportStore: TransportStore?
    /// The demo hub's seq ceiling lives here (`DemoSeed.hubSeq`).
    @ObservationIgnored private let defaults: UserDefaults
    /// `transport` sealing and opening with the phone's keys: every write of
    /// the outbox, the uploader and the link flow goes through it.
    @ObservationIgnored private let secure: SecureTransport
    /// `secure`'s keys: the hub's other transport is sealed and opened with them (`sealing(_:)`).
    @ObservationIgnored private let sealKeys: any SecureKeyProvider
    /// The mailbox on the hub's other transport (relay client Phase 3 Task 12), set by `AppRoot.wire` for a hub with
    /// both routes; stopped with the session.
    @ObservationIgnored private(set) var sideReader: SideMailboxReader?
    /// The hub's upgrade from iCloud to the relay (relay client Phase 3b Task 19), set by `AppRoot.wire`; nil for the
    /// demo.
    @ObservationIgnored private(set) var relayUpgrader: RelayUpgrader?
    /// The hub's request to go back to iCloud and the lapse's (relay client Phase 4 Task 5), set by `AppRoot.wire`; nil
    /// for the demo.
    @ObservationIgnored private(set) var transportRequester: TransportRequester?
    /// On route `.relay`: since when this session's fetches find the relay unanswered (nil while it answers), on the
    /// session's clock: the start of an outage for the side reader's 60 s rule (sim rule 12) and Now's banner.
    private(set) var relayUnansweredSince: Date?
    @ObservationIgnored let hydrator: ReplicaHydrator
    @ObservationIgnored let feed: RelayFeed
    @ObservationIgnored let uploader: RecordingUploader
    /// Open while the app is active: only then may the uploader re-send a
    /// recording it saved before (board #724) — never on a launch into the
    /// background.
    @ObservationIgnored private let uploadRetries: UploadRetryGate
    /// Counts fetches by trigger (the battery diagnostics); nil counts
    /// nothing.
    @ObservationIgnored private let energy: EnergyCounter?
    /// Reaches CloudKit before each fetch hydrates; nil for a transport
    /// without an engine (the in-memory demo).
    @ObservationIgnored private let remoteFetch: (@Sendable (RemoteFetchDepth) async throws -> PullReach)?
    /// Brings the live transport's socket up on the return to the foreground, before its fetch reads (live
    /// link R6); nil for a transport without one.
    @ObservationIgnored private let wake: (@Sendable () async -> RelayWakeVerdict?)?
    /// When the app last became active: the start of the next `wake_ms` sample (live link R7).
    @ObservationIgnored var activatedAt: Date?
    /// The serial of the last fetch begun for a return to the foreground: cancelled when the app leaves again.
    @ObservationIgnored private var foregroundFetch: Int?
    @ObservationIgnored private var loopTask: Task<Void, Never>?
    /// The safety poll's wait; tests step it by hand.
    @ObservationIgnored let sleep: @Sendable (Duration) async throws -> Void
    @ObservationIgnored let now: @Sendable () -> Date
    /// Fetches begun so far: a push is served by any fetch begun after it.
    @ObservationIgnored private(set) var fetchSerial = 0
    /// Which fetches read every zone to its end, and since when (`HubSession+FirstLoad`).
    @ObservationIgnored var fullReads = FullReads()
    @ObservationIgnored private(set) var runningFetch: (serial: Int, task: Task<FetchOutcome, Never>)?
    @ObservationIgnored private var lastFinishedFetch: (serial: Int, outcome: FetchOutcome)?
    /// The one follow-up fetch for pushes that arrived while a fetch ran,
    /// and the latest of those pushes.
    @ObservationIgnored private var queuedPushTask: Task<FetchOutcome, Never>?
    @ObservationIgnored private var queuedPushArrival: PushArrival?
    /// Pushes waiting on that follow-up (observable in tests).
    @ObservationIgnored private(set) var followUpWaiters = 0
    /// Fetches still waiting on CloudKit (`remoteFetch`): each hydrates
    /// after it, so a local apply meanwhile would only repeat that.
    @ObservationIgnored private var fetchesAwaitingRemote = 0
    /// An engine-run apply was skipped while a fetch waited on CloudKit:
    /// owed if that fetch fails before it hydrates.
    @ObservationIgnored private var applyOwed = false
    /// `applyPulledPage`: one runs, pages stored meanwhile owe it a round, what it applied counts for the fetch's answer.
    @ObservationIgnored var pageApplyRunning = false
    @ObservationIgnored var pageApplyOwed = false
    @ObservationIgnored var pageApplied = 0
    /// `peekMailboxHeartbeat`'s own pair, the shape of the two above (never theirs: a relay page owes no data apply).
    @ObservationIgnored var heartbeatPeekRunning = false
    @ObservationIgnored var heartbeatPeekOwed = false
    @ObservationIgnored private var bootstrapTask: Task<Void, Never>?
    /// The boot's first fetch, begun as soon as the transport has started
    /// (`beginLaunchFetch`).
    @ObservationIgnored private var launchFetchTask: Task<FetchOutcome, Never>?
    /// The first silent push that arrived before the launch fetch began: a
    /// launch into the background for it takes the light reach.
    @ObservationIgnored private var pushBeforeLaunch: PushArrival?
    /// A silent push for another database arrived before the launch fetch
    /// began (`noteForeignPush`): a launch into the background for it
    /// skips the launch fetch.
    @ObservationIgnored private var foreignPushBeforeLaunch = false
    /// The launch took the light reach or none (a push launched the app):
    /// the first activation fetches in full whatever the last fetch's age.
    @ObservationIgnored private var fullFetchOwed = false
    /// Ends the boot's background work (`BackgroundWork`): run once, when the boot ends or the
    /// session stops.
    @ObservationIgnored private var endBootWork: (@MainActor () -> Void)?
    /// The boot's first part: the applied observer set and the CloudKit
    /// engine started (the demo seeded), before the first fetch.
    @ObservationIgnored private var transportStartTask: Task<Void, Never>?
    /// Adopts the held recordings of this session's hub
    /// (`adoptHeld`), started by the init; the launch sweep waits for it.
    @ObservationIgnored private(set) var adoption: Task<HeldAdoption, Never>?
    /// Test seam (board #3119): awaited by the boot right after the launch fetch ended, before its sweeps. A test
    /// sets it while the launch fetch is held, to act between the two; nil (the app) waits for nothing.
    @ObservationIgnored var afterLaunchFetch: (@MainActor () async -> Void)?
    /// The boot (seed or engine start, first fetch, recovery) is done.
    @ObservationIgnored private(set) var isBootstrapped = false
    @ObservationIgnored private(set) var stopped = false
    /// The phone's key store for this hub (relay client Phase 5): the merge, the offer and the clear go through its
    /// `updateHubLink`. nil without device keys (the session seals nothing).
    @ObservationIgnored private let keyStore: (any PhoneKeyStore)?
    /// This link reseals its own sealed bytes across epochs (ask #1066): a relay route, or a link that has moved
    /// routes. An iCloud-only link keeps today's bytes: its static keys exist for every epoch.
    @ObservationIgnored let resealsAcrossEpochs: Bool
    /// The phone has no relay key source for this hub (relay client Phase 5): the relay refused it (a lapse, a lost
    /// slot) or its link carries `relayRefused` or `macMoved`. While set, `SecureTransport.waitsForKeybox` is false, so a record
    /// waiting for a keybox stops the feed silently, with no parked mark. Read with no hop to the main actor.
    @ObservationIgnored private let noKeySource: OSAllocatedUnfairLock<Bool>
    /// A return to the foreground owes the relay feed a resume (it may have parked): taken by the next fetch, right
    /// before the feed reads, so no fetch of the return can run ahead of it.
    @ObservationIgnored private var feedResumeOwed = false
    /// The hub's registry row's link now (set by `AppRoot.wire`): a follow writes its route before the session is
    /// rebuilt on it, so a session leaving the relay offers no more meanwhile; its `leftTransport` holds a fetched
    /// merge's reseal back until the left mailbox is drained. nil: the session's own route, nothing left.
    @ObservationIgnored var linkOnRow: (@MainActor () -> LinkRecord?)?
    /// The same row read so that a failed read is told from no link (set by `AppRoot.wire`): throws when the registry
    /// cannot be read. nil: `linkOnRow` stands in (it cannot fail).
    @ObservationIgnored var readLinkOnRow: (@MainActor () throws -> LinkRecord?)?
    /// Saves the hub's registry row's link in one write (set by `AppRoot.wire`, the follower's `persistRoute`): the
    /// term mark an answered account read sets or clears, and the term's first read. false when it was not written.
    @ObservationIgnored var writeLinkOnRow: (@MainActor (LinkRecord) -> Bool)?
    /// Answered account reads seen (`relayAccountAnswered`), and whether the last one showed paying with this Mac in a
    /// slot: a lapse that such an answer overtook drops its mark (review M3).
    @ObservationIgnored private var answersSeen = 0
    @ObservationIgnored private var lastAnswerClears = false
    /// The uploader's pass after a raise (`keysMerged`): stale recordings re-armed and sent. Not awaited (tests wait).
    @ObservationIgnored private(set) var uploadKick: Task<Void, Never>?
    /// The upload pass the app's return to the foreground started (tests await it).
    @ObservationIgnored private(set) var uploadRetryPass: Task<Void, Never>?
    /// The unlock signal's registration (`protectedDataDidBecomeAvailable`), removed by `stop()`.
    @ObservationIgnored private var unlockObserver: NotificationToken?

    nonisolated static let logger = Logger(subsystem: "WatchtowerMobile", category: "HubSession")

    /// Designated init with an injectable transport and replica path, so
    /// wiring tests build isolated sessions. Throws when the replica
    /// cannot open (the app then shows `BootFailureView`). `makeRecorder`
    /// builds the recorder over the session's uploader; tests pass a
    /// fake audio engine and clock, the app the microphone. `sleep` is the
    /// safety poll's wait, `now` the clock
    /// of the foreground-return rule. `remoteFetch` replaces the CloudKit
    /// reach of each fetch (tests); nil derives it from a
    /// `CloudKitTransport` (none for any other transport). `wake` replaces
    /// the live transport's wake on the return to the foreground (tests); it returns the socket's verdict, nil when it has none. `linkedDevice`
    /// is the saved link (the demo kind is always `DemoSeed.device`). `keys` is the phone's
    /// E2E key material; nil: the demo pairing on the demo kind, none on
    /// the live backend. Keys whose store holds no device id yet, or whose
    /// hub id is not a UUID, wire no keys either (F14: the identity is never
    /// created here, only read; nothing is sealed or opened). `seqFloor`
    /// raises the phone's seq allocator above a wiped replica's ceiling.
    /// `notifications` carries the unlock signal
    /// (`protectedDataDidBecomeAvailable`): rows stored while locked are
    /// indexed and finished recordings sealed at once (Review Focus 1).
    /// `energy` counts the fetches and the upload attempts.
    /// `startsActive` seeds `isActive`: the app passes whether it launched
    /// active (`UIApplication`), so a launch into the background starts no
    /// safety poll; tests default to an active app.
    /// `uploadRetriesAllowed` is whether the app starts active (nil reads
    /// `UIApplication`; a cold launch reads not active there, and the
    /// scene's first active phase opens the gate through `setActive`).
    /// `replicaObservesSuspension` is for the live app-group replica, which
    /// `DatabaseSuspension` suspends while the app rests in the background;
    /// `startWork` then keeps the boot running and the replica usable until
    /// the boot ends (a launch into the background by a silent push).
    /// `hold` is the hold folder shared by every hub (nil holds nothing);
    /// `route` is the link's route, which routes silent pushes.
    init(
        transport: any CloudSyncTransport & Sendable,
        replicaPath: String,
        backend: SessionBackend = .inMemoryDemo,
        transportStore: TransportStore? = nil,
        hubID: String = DemoSeed.hubID,
        linkedDevice: LinkedDevice? = nil,
        keys: PhoneKeys? = nil,
        seqFloor: UInt64 = 0,
        defaults: UserDefaults = .standard,
        recordingsDirectory: URL? = nil,
        chatCopyPath: String? = nil,
        hold: RecordingHold? = nil,
        route: HubRoute? = nil,
        link: LinkRecord? = nil,
        notifications: NotificationCenter = .default,
        pushWake: (any PushWake)? = nil,
        alertCleaner: DeliveredAlertCleaner? = nil,
        alertPosting: LocalAlertPosting? = nil,
        startsActive: Bool = true,
        uploadRetriesAllowed: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        replicaObservesSuspension: Bool = false,
        makeRecorder: ((RecordingUploader) throws -> PhoneRecorderController)? = nil,
        now: @escaping @Sendable () -> Date = { Date() },
        remoteFetch: (@Sendable (RemoteFetchDepth) async throws -> Void)? = nil,
        remoteReach: (@Sendable (RemoteFetchDepth) async throws -> PullReach)? = nil,
        wake: (@Sendable () async -> RelayWakeVerdict?)? = nil,
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        energy: EnergyCounter? = nil,
        startWork: BackgroundWork.Starter? = nil,
        makeNetworkPath: @escaping @Sendable () -> any NetworkPathReading = { SystemNetworkPath() }
    ) throws {
        // The demo kind picks the fixed demo keys: never over CloudKit.
        precondition(
            !(transport is any LiveTransport && backend == .inMemoryDemo),
            "a live transport must not run under the demo kind"
        )
        let hubLink = try Self.ownHubLink(keys, hubID: hubID, kind: backend, transportStore: transportStore)
        (self.sleep, self.makeNetworkPath) = (sleep, makeNetworkPath)
        self.now = now
        self.energy = energy
        self.alertCleaner = alertCleaner ?? .live
        isActive = startsActive
        self.transport = transport
        liveTransport = transport as? any LiveTransport
        self.transportStore = transportStore
        self.backend = backend
        self.hubID = hubID
        (self.hold, self.route, self.defaults) = (hold, route, defaults)
        let device = backend == .inMemoryDemo ? DemoSeed.device : linkedDevice
        self.linkedDevice = device
        // The demo pairing only on the demo path: the demo kind over the in-memory transport.
        let demoKeys = backend == .inMemoryDemo && transport is InMemoryCloudTransport
        let sealed = try Self.sealedStack(
            transport: transport, replicaPath: replicaPath,
            keys: try keys ?? (demoKeys ? DemoSeed.phoneKeys() : nil), seqFloor: seqFloor,
            observesSuspension: replicaObservesSuspension, route: route
        )
        let (store, secure) = (sealed.store, sealed.secure)
        self.store = store
        self.secure = secure
        sealKeys = sealed.keys
        (hasDeviceKeys, keyStore) = (sealed.hasDeviceKeys, sealed.hasDeviceKeys ? keys?.store : nil)
        (resealsAcrossEpochs, noKeySource) = (Self.resealsAcrossEpochs(route: route, link: link), Self.keySourceFlag(link, secure))
        self.hubLink = hubLink

        // Each fetch reaches CloudKit once (`remoteFetch`); the hydrator and
        // the feed then read what that buffered, so neither pulls on its own.
        // An in-memory stand-in has no engine and gets nil.
        // The chat opens' numbers carry this process's wake (board #3119); kept in the replica until sent.
        let (openTimings, keyboxSignal) = (SessionChatOpenTimings.app(store: store), KeyboxSignal())
        (self.remoteFetch, self.wake) = (Self.reach(remoteReach, remoteFetch, else: transport), wake ?? liveTransport.map(Self.wake))
        self.keyboxSignal = keyboxSignal
        // Labelled: a trailing closure would bind to `pull`, the first closure parameter.
        try Self.restartPendingLoad(transport, store)
        let hydrator = Self.makeHydrator(transport, store, keyboxSignal, transportSignals)
        self.hydrator = hydrator
        // The route decides a queued control's outer bound (the hosted relay's mailbox TTL; none on CloudKit); the
        // session's clock times the 24 h withdrawal.
        // A link that owes its relay actions a listing (#3349, C4/F4) starts its outbox held: nothing flushes before the
        // listing (`listRelayActionsOwed`), even an action queued while it runs.
        relayActionsCutoff = Self.owedCutoff(link, store)
        let outbox = ActionOutbox(
            transport: secure, store: store, deviceID: device?.deviceID, route: route ?? .cloudKit(.private),
            heldUntilListed: link?.relayActionsOwed == true, now: now)
        self.outbox = outbox
        reportRequests = SessionReportRequester.sending(through: outbox)
        chatRequests = SessionChatRequester.sending(through: outbox, store: store, timings: openTimings)
        (overlays, boardWriter, askAnswerer) = Self.makeWriters(outbox: outbox, store: store, drafts: askDrafts, hubID: hubID, route: route)
        sessionStarts = SessionStarter.sending(through: outbox, store: store, now: now)
        sessionInputs = SessionInputSender.sending(through: outbox, store: store)
        let hydrateAfterEcho = Self.hydrateAfterEcho(hydrator)
        (demoSealing, demoChats) = Self.makeDemoChats(
            demoKeys ? transport : nil, defaults: defaults, hubID: hubID, hydrate: hydrateAfterEcho)
        (chats, chatUploads) = Self.makeChats(
            outbox, secure, demo: demoChats, hubID: hubID, copyPath: chatCopyPath, device: device?.deviceID,
            route, liveTransport)
        workbenchUploads = Self.makeWorkbenchUploads(secure, hubID: hubID, route: route, live: liveTransport)
        inbox = InboxCenter(transport: HubTransport(store: store, outbox: outbox))
        (watchman, notificationSettings) = Self.makeSettings(store: store, outbox: outbox, now: now, sleep: sleep)
        // D8: sealed recordings inherit the folder's class C; each capture sets its own class.
        let recordings = try recordingsDirectory ?? PhoneRecorderController.defaultDirectory()
        try FileProtection.protectDirectory(recordings)
        let retries = UploadRetryGate(uploadRetriesAllowed ?? (UIApplication.shared.applicationState == .active))
        uploadRetries = retries
        let uploader = Self.makeUploader(
            secure: secure, store: store, directory: recordings, deviceID: device?.deviceID, now: now, retries: retries,
            energy: energy, reseals: Self.resealsAcrossEpochs(route: route, link: link)
        )
        self.uploader = uploader
        recorder = try (makeRecorder ?? Self.liveRecorder)(uploader)
        if !startsActive {
            recorder.setForeground(false)
        }
        feed = Self.makeFeed(secure, store, outbox, uploader, chatUploads, workbenchUploads, hydrateAfterEcho, hubOnRelay)
        // Sealed like every other write: the hub drops a plaintext `device` record.
        (deviceSettings, alertRegistrar) = Self.makeDeviceSettings(
            secure: secure, defaults: defaults, kind: backend, hubID: hubID, device: device,
            route: route, link: link, wake: pushWake)
        sharedAlerts = Self.makeSharedAlerts(
            hubID: hubID, route: route, link: link, keys: sealed.hasDeviceKeys ? keys : nil, store: store, defaults: defaults,
            posting: alertPosting)
        workbenchReplica.start(store: store, overlays: overlays) { [weak self] in self?.typingState ?? (nil, false) }
        startReplicaModels()
        observeOutboxBacklog()

        startBoot(startWork, notifications: notifications)
    }

    /// An `applied` echo clears the queued row; hydrating right behind it (from what the same fetch buffered) lands
    /// the Mac's authoritative change at the same moment.
    private static func hydrateAfterEcho(_ hydrator: ReplicaHydrator) -> @Sendable () async -> Void {
        { [hydrator] in
            do {
                _ = try await hydrator.hydrateFresh()
            } catch {
                logger.warning("post-echo hydrate failed: \(error.localizedDescription, privacy: .public)")
            }
        }
    }

    /// Takes this hub's settled alerts out of Notification Center after a successful fetch or engine apply, even
    /// one that changed nothing. The snapshot is read from the store right after that hydrate, never the screens'
    /// in-memory one, which lags it: an ask or a stopped state the hydrate just brought must not read as absent or
    /// still working under this fetch's time. Only while the app is active (so unlocked, every stored row open);
    /// the return to the foreground fetches or applies, and sweeps then.
    private func sweepDeliveredAlerts(fetchedAt: Date) {
        // A fetch ended: the chats' prefetch looks again (the hub may have woken or gone to sleep).
        chats.stepPrefetch()
        guard isActive else { return }
        let snapshot: WorkbenchReplicaSnapshot
        do {
            snapshot = try store.reader.read { [store, alertSweepCache] db in
                try WorkbenchReplicaSnapshot.read(from: db, store: store, cache: alertSweepCache)
            }
        } catch {
            Self.logger.error("alert sweep read failed: \(error.localizedDescription, privacy: .public)")
            return
        }
        let (cleaner, hubID) = (alertCleaner, hubID)
        Task { @MainActor in await cleaner.clear(hubID: hubID, snapshot: snapshot, fetchedAt: fetchedAt, now: Date()) }
    }

    /// The poster of a shared-scope hub's work alerts, over this phone's keys for the hub; nil in any other scope or
    /// without keys. A private-scope hub never posts locally: its push subscription delivers.
    /// The hydrator: a keybox it indexed fires `keyboxSignal`, and the hub's transport marker goes to `signals`.
    private static func makeHydrator(
        _ transport: any CloudSyncTransport & Sendable,
        _ store: ReplicaStore,
        _ keyboxSignal: KeyboxSignal,
        _ signals: TransportSignals
    ) -> ReplicaHydrator {
        ReplicaHydrator(
            transport: transport, store: store,
            onRecordsApplied: { records in
                guard records.contains(where: { $0.kind == .deviceGrant }) else { return }
                Task { @MainActor in keyboxSignal.handler?() }
            },
            onTransportMarker: { marker in await signals.marker(marker) }
        )
    }

    private static func makeSharedAlerts(
        hubID: String,
        route: HubRoute?,
        link: LinkRecord?,
        keys: PhoneKeys?,
        store: ReplicaStore,
        defaults: UserDefaults,
        posting: LocalAlertPosting?
    ) -> SharedAlertPoster? {
        if case .hostedRelay? = route, link != nil {
            SharedAlertPoster.forgetSeen(hubID: hubID, defaults: defaults)
        }
        guard case .cloudKit(.shared)? = route, let keys else { return nil }
        return SharedAlertPoster(hubID: hubID, store: store, keys: keys.store, defaults: defaults, posting: posting ?? .live)
    }

    /// Posts a shared-scope hub's new work alerts after a fetch or engine apply, in the background too (a silent
    /// push is when they matter); the phone's "Notifications on this iPhone" switch decides.
    private func postSharedAlerts() async {
        await sharedAlerts?.postNew(enabled: deviceSettings.workAlerts)
    }

    /// The `device` settings (sealed like every other write: the hub drops a plaintext `device` record) and the
    /// hub's alert subscription. The alerts switch is the phone's, kept in the app group's defaults; it works by
    /// saving or deleting the subscription (the notification extension never reads it).
    private static func makeDeviceSettings(
        secure: SecureTransport,
        defaults: UserDefaults,
        kind: SessionBackend,
        hubID: String,
        device: LinkedDevice?,
        route: HubRoute?,
        link: LinkRecord?,
        wake: (any PushWake)?
    ) -> (DeviceSettings, AlertSubscriptionRegistrar?) {
        let settings = DeviceSettings(
            transport: secure, defaults: defaults,
            alertDefaults: kind == .live ? UserDefaults(suiteName: AppEnvironment.appGroupID) : nil,
            hubID: hubID
        )
        settings.linkedDevice = device
        let registrar = makeAlertRegistrar(hubID: hubID, kind: kind, route: route, link: link, wake: wake)
        return (settings, registrar)
    }

    /// The hub's alert subscription, always on the hub's CloudKit route, whatever transport the session is on: any hub
    /// that offers CloudKit has one, a relay-only hub none (Open decision 18). A session with no link (a pairing's, a
    /// link being made) goes by its own route. Needs a wake (the boot passes one only in a process with the app's iCloud
    /// entitlement: CloudKit raises an uncatchable exception without it).
    private static func makeAlertRegistrar(
        hubID: String,
        kind: SessionBackend,
        route: HubRoute?,
        link: LinkRecord?,
        wake: (any PushWake)?
    ) -> AlertSubscriptionRegistrar? {
        guard kind == .live, let wake else { return nil }
        let target: HubRoute?
        if let link {
            target = link.offersCloudKit ? link.cloudKitRoute : nil
        } else {
            target = route
        }
        guard let target, target.cloudKitScope != nil else { return nil }
        return AlertSubscriptionRegistrar(hubID: hubID, route: target, wake: wake)
    }

    /// The recording uploader: sealed through `secure`, re-sending only
    /// while `retries` is open (the app is active).
    private static func makeUploader(
        secure: SecureTransport,
        store: ReplicaStore,
        directory: URL,
        deviceID: String?,
        now: @escaping @Sendable () -> Date,
        retries: UploadRetryGate,
        energy: EnergyCounter?,
        reseals: Bool
    ) -> RecordingUploader {
        // A row sealed in an epoch the hub retired is resealed in place (Task 9): on a relay route or a link that has
        // moved routes only (ask #1066).
        let resealsOlderEpochs: @Sendable () -> Bool = { reseals }
        return RecordingUploader(
            transport: secure,
            store: store,
            directory: directory,
            deviceID: deviceID,
            now: now,
            retriesAllowed: { retries.isOpen },
            // The relaunch re-save waits while the Mac sleeps: its upload
            // already waits in CloudKit's queue (no "Upload stuck" for it).
            // A locked keychain cannot prove the Mac online either.
            macOnline: { RelayFeed.isDesktopReachable(store: store, now: now()) },
            energy: energy,
            resealsOlderEpochs: resealsOlderEpochs
        )
    }

    /// The cutoff of the relay actions a link owes a listing (F4): the saved one, else the outbox's next seq now,
    /// before this session can queue anything; nil when it owes none (or the seq could not be read: the listing reads
    /// it then).
    nonisolated static func owedCutoff(_ link: LinkRecord?, _ store: ReplicaStore) -> UInt64? {
        guard let link, link.relayActionsOwed else { return nil }
        return link.relayActionsBelow ?? (try? store.nextActionSeq())
    }

    /// Whether a link reseals its own bytes across epochs (ask #1066): on route `.relay`, or once it has moved routes
    /// (`switchedAt`, or a transport left to drain). nil route and link (the demo): no.
    nonisolated static func resealsAcrossEpochs(route: HubRoute?, link: LinkRecord?) -> Bool {
        if let route, transportKind(of: route) == .relay { return true }
        guard let link else { return false }
        return link.switchedAt != nil || link.leftTransport != nil
    }

    /// A test's stand-in reach: `reach`, or `fetch` taken as one that always reads (one of them, never both); else
    /// `transport`'s own reach (`cloudReach`).
    private static func reach(
        _ reach: (@Sendable (RemoteFetchDepth) async throws -> PullReach)?,
        _ fetch: (@Sendable (RemoteFetchDepth) async throws -> Void)?,
        else transport: any CloudSyncTransport
    ) -> (@Sendable (RemoteFetchDepth) async throws -> PullReach)? {
        precondition(reach == nil || fetch == nil, "a stand-in reach is either remoteFetch or remoteReach")
        if let reach { return reach }
        guard let fetch else { return cloudReach(transport) }
        return { @Sendable depth in
            try await fetch(depth)
            return .read
        }
    }

    /// A live transport's reach for each fetch (`RemoteFetchDepth`), saying whether a full one read every zone
    /// (board #3119: a throttle or a resync on hold is `.held`); nil for any other transport (it has no engine).
    private static func cloudReach(
        _ transport: any CloudSyncTransport
    ) -> (@Sendable (RemoteFetchDepth) async throws -> PullReach)? {
        let grace = pushEngineGrace
        return (transport as? any LiveTransport).map { cloud in
            { @Sendable depth in
                switch depth {
                case .full:
                    return try await cloud.pullReporting()
                case let .push(since, pollOnFallback):
                    try await cloud.fetchForPush(since: since, grace: grace, pollOnFallback: pollOnFallback)
                    return .read
                }
            }
        }
    }

    /// The backlog's counts follow the replica for the session's lifetime.
    private func observeOutboxBacklog() {
        backlogObservation = OutboxBacklog.observe(store: store) { [weak self] counts in
            self?.outboxBacklog.apply(counts)
        }
    }

    /// Starts the boot. It writes the replica (the held recordings'
    /// adoption, the launch fetch, the outbox sweep, launch recovery): held
    /// from here, before a push can end its own work, until it is done.
    private func startBoot(_ startWork: BackgroundWork.Starter?, notifications: NotificationCenter) {
        if case .hostedRelay? = route {
            deviceSettings.sendAfterWrite = { [weak self] in await self?.sendNow() }
        }
        endBootWork = startWork?("app-boot")
        // A first load cut by the end of the app is on screen before any fetch.
        refreshFirstLoad()
        adoption = Task { await adoptHeld() }
        unlockObserver = NotificationToken(
            center: notifications, name: UIApplication.protectedDataDidBecomeAvailableNotification
        ) { [weak self] in
            Task { @MainActor in await self?.keysBecameAvailable() }
        }
        let transportStart = Task {
            await startTransport()
            beginLaunchFetch()
        }
        transportStartTask = transportStart
        bootstrapTask = Task {
            await transportStart.value
            await bootstrap()
            finishBootWork()
        }
    }

    /// Ends the boot's background work, once.
    private func finishBootWork() {
        endBootWork?()
        endBootWork = nil
    }

    /// The return a full launch fetch served (board #3119): an activation before the boot ended runs no foreground
    /// fetch of its own (the boot's loop starts without one), so the launch read is its read. Taken at the read's
    /// end, so a return during the read counts too; one already marked (left, skipped) is left as it is.
    private func launchActivation(_ trigger: FetchTrigger, _ depth: RemoteFetchDepth) -> SessionChatOpenTimings.Activation? {
        guard trigger == .launch, case .full = depth else { return nil }
        return chatRequests.timings.activation
    }

    /// The launch fetch, begun right after the transport started, so a push
    /// that arrived before it is served by it (`handlePush`). In the
    /// foreground it takes the full reach; a launch into the background for
    /// a push takes the push's light reach, without the forced zone poll;
    /// one for a push of another database only fetches nothing (#232's
    /// battery budget). Either way the first activation then fetches in full.
    private func beginLaunchFetch() {
        guard !stopped else { return }
        var depth = RemoteFetchDepth.full
        if !isActive, let push = pushBeforeLaunch {
            depth = .push(since: push.at, pollOnFallback: false)
            fullFetchOwed = true
        } else if !isActive, foreignPushBeforeLaunch {
            // No launch fetch: a push of this hub's own arriving later is
            // fetched on its own (`handlePush`).
            fullFetchOwed = true
            return
        }
        launchFetchTask = startFetch(.launch, depth: depth)
    }

    /// Returns once the boot has ended (a silent push keeps its own work
    /// until then).
    func waitForBoot() async {
        await bootstrapTask?.value
    }

    /// Demo seed or engine start: everything before the first fetch.
    private func startTransport() async {
        // Before anything flushes: relay actions a deletion's move left owed are listed as Not delivered (#3349).
        await listRelayActionsOwed()
        // Before any fetch: the feed's `resend_from` needs both ids (with the device id the init set), or it
        // throws and the feed keeps its token, stalling every later action.
        await outbox.setHubID(hubID)
        // Before any fetch: the hub's switch controls reach the transport follower.
        await feed.setTransportHandler { [transportSignals] control in await transportSignals.control(control) }
        // And the hub's answer to an upgrade's request reaches the upgrade.
        await feed.setRejectionHandler { [transportSignals] control in await transportSignals.rejection(control) }
        // Every flush's outcome, the ones an enqueue or a `resend_from` starts included.
        await outbox.setFlushReportObserver { [weak self] report in
            Task { @MainActor in self?.outboxBacklog.lastFlushStopped = report.stoppedOn != nil }
        }
        // Before any fetch, so no applied echo goes unseen: an ask answer's delivery, a start's session id.
        await outbox.setAppliedObserver(
            Self.appliedObserver(
                askAnswerer: askAnswerer, sessionStarts: sessionStarts, sessionInputs: sessionInputs, boardWriter: boardWriter,
                chats: chats, inbox: inbox, watchman: watchman, notifications: notificationSettings, overlays: overlays
            )
        )
        // The chats' prefetch asks this session whether the hub answers, never a screen.
        chats.setReachability { [weak self] in self?.chatsReachable(now: Date()) ?? false }
        // A chat upload's echo reaches the send waiting for it.
        await chatUploads.setEchoHandler { [weak chats] upload in
            await MainActor.run { chats?.sending.receiveUpload(upload) }
        }
        // A raise this phone has not acknowledged yet (no session was up, or the Keychain was locked).
        acknowledgeNewestEpoch()
        switch backend {
        case .inMemoryDemo:
            do {
                // Each launch builds a new in-memory transport whose change
                // cursor restarts, so the persisted replica's tokens must be
                // forgotten or the fresh seed never lands.
                try store.resetSyncTokens()
                // An unknown hub id is the primary demo Mac (tests build
                // sessions under their own ids); only that Mac has the phone
                // recording. Sealed by the demo hub, as a Mac's records are;
                // its seqs continue from the ceiling the last launch persisted
                // for this hub (a relaunch's seed must be newer than the
                // replica's rows).
                let hub = DemoSeed.hub(id: hubID) ?? DemoSeed.primary
                let sealing = demoSealing ?? DemoSeed.hubTransport(
                    inner: transport, seq: DemoSeed.hubSeq(defaults: defaults, now: Date(), hubID: hub.hubID)
                )
                try await DemoSeed.load(into: sealing, hub: hub)
                if hub == DemoSeed.primary {
                    try await DemoSeed.loadRecordingDemo(uploader: uploader, store: store, transport: sealing, now: Date())
                }
            } catch {
                Self.logger.error("DemoSeed failed: \(error.localizedDescription, privacy: .public)")
            }
        case .live:
            // A session stopped before its boot ran (a frozen hub, an
            // orphan being cleared) never starts its engine.
            // Nor does a hub without stored link keys (`startsEngine`): its
            // queue may hold an earlier build's plaintext saves.
            if !startsEngine {
                Self.logger.notice("no link keys for this hub: its CloudKit engine is not started")
            }
            if !stopped, startsEngine, let cloud = liveTransport {
                // Before the engine starts, so no signal goes unseen; each
                // reaches whatever hook the link flow set by then.
                await cloud.setEventHandler { [weak self] event in
                    guard event == .unlinked else { return }
                    Task { @MainActor in self?.onLinkSignal?(.unlinked) }
                }
                await cloud.setAccountResetHandler { [weak self] in
                    Task { @MainActor in self?.onLinkSignal?(.accountChanged) }
                }
                // CKSyncEngine's own push-driven fetch run: applied at once
                // while the app is active.
                await cloud.setEngineFetchedHandler { [weak self] in
                    Task { @MainActor in await self?.applyBuffered() }
                }
                // A relay pull's stored page (#2758), and each new attachment within one (#2771): the load moved.
                await cloud.setPageBufferedHandler { [weak self] zone in Task { @MainActor in await self?.pageBuffered(zone) } }
                await cloud.setProgressHandler { [weak self] in Task { @MainActor in self?.noteLoadProgress() } }
                // A launch into the background on the relay wants no socket: its fetches go over HTTPS, logging in when
                // they must, and the first activation starts the transport (`setActive`). Read and set with no suspension,
                // so an activation either finds this owed or came first and starts here.
                if !isActive, case .hostedRelay? = route {
                    relayStartOwed = true
                } else {
                    await cloud.start()
                }
                await alertRegistrar?.apply(enabled: deviceSettings.workAlerts)
            }
        }
    }

    /// After `startTransport`: a first fetch so the screens have content
    /// at once, the launch sweeps, then the safety poll.
    private func bootstrap() async {
        _ = await launchFetchTask?.value
        await afterLaunchFetch?()
        // An action the Mac never answered within 24 h is failed locally, so
        // the queued count never counts it forever.
        do {
            try await outbox.sweepSilentPending()
        } catch {
            Self.logger.warning("silent-pending sweep failed: \(error.localizedDescription, privacy: .public)")
        }
        // Held recordings of this hub get their rows first; the rest sit in
        // the hidden hold folder, which the sweep below never reaches.
        _ = await adoption?.value
        // A capture cut short by a kill is finalized from its file, and
        // files without a ledger row are deleted. Then, in the foreground
        // only, the upload pass with the relaunch retry: recordings saved
        // but not yet acknowledged go out again when their backoff is due
        // (the hub's processed set absorbs duplicates). A launch into the
        // background uploads nothing; the first activation runs the pass
        // (`setUploadRetries`; one opened during the boot is covered here).
        await recorder.recoverOnLaunch()
        if uploadRetries.isOpen {
            await recorder.uploadPending()
        }
        isBootstrapped = true
        // The launch fetch just ran: the safety poll waits a full interval.
        // A light launch (a push launched the app) whose scene turned active
        // during the boot still owes the full fetch: `setActive` could not
        // start it before the boot ended, so it runs now. So does a return
        // that came after the launch read ended (board #3119): no fetch
        // served it, and its numbers would say `running` until it left.
        let unserved = isActive && chatRequests.timings.activation?.wakeRead == .running
        restartLoop(firstCycle: fullFetchOwed || unserved ? .foreground : nil)
        refreshFirstLoad()
    }

    /// The device recorder: the microphone, recordings in Application
    /// Support, and local notifications for the 3-hour cap notice and the
    /// long-pause auto-finish (saved, or not saved).
    private static func liveRecorder(_ uploader: RecordingUploader) throws -> PhoneRecorderController {
        let recorder = PhoneRecorderController(uploader: uploader, engine: AVAudioCaptureEngine())
        recorder.onCapNotice = { RecorderNotices.postCapNotice() }
        recorder.onAutoFinish = { RecorderNotices.postAutoFinishNotice() }
        recorder.onAutoFinishFailed = { RecorderNotices.postAutoFinishFailedNotice() }
        holdReplica(for: recorder)
        return recorder
    }

    /// The recorder's holds on the replica: a running capture keeps the app
    /// alive in the background and writes the ledger, so the replica stays
    /// usable while its audio runs; every save runs as background work of
    /// its own (`recording-save`), since a paused capture holds nothing.
    static func holdReplica(
        for recorder: PhoneRecorderController,
        suspension: DatabaseSuspension? = nil,
        startWork: BackgroundWork.Starter? = nil
    ) {
        let suspension = suspension ?? .shared
        let startWork = startWork ?? BackgroundWork.starter(suspension: suspension)
        var release: (@MainActor () -> Void)?
        recorder.onAudioRunning = { running in
            if running {
                if release == nil { release = suspension.hold() }
            } else {
                release?()
                release = nil
            }
        }
        recorder.beginSave = { startWork("recording-save") }
    }

    /// One fetch: CloudKit once (`RemoteFetchDepth.full`), then DataZone
    /// and RelayZone echoes from what it buffered. Returns false when the
    /// data fetch failed. Used by pull to refresh, the launch and the link
    /// flow; every success stamps `lastSyncAt`. `trigger` is counted for the
    /// battery diagnostics.
    @discardableResult
    func refresh(_ trigger: FetchTrigger) async -> Bool {
        await startFetch(trigger).value != .failed
    }

    /// A silent push (`AppDelegate`), fetched at once in the foreground and
    /// the background alike (leading edge): a fetch begun after the push
    /// already serves it, and pushes arriving while a fetch runs share one
    /// follow-up fetch behind it. In the foreground the safety poll restarts
    /// from that fetch, and a fallback fetch polls the zones; the
    /// background keeps the light fetch and starts no poll. Each caller gets
    /// the outcome of the fetch that served its push. `at` is when the push
    /// arrived (the `AppDelegate` stamps it before any hop; nil: now): the
    /// CloudKit run that covers it began then or later. A push arriving
    /// before the launch fetch began is served by it, and a launch into the
    /// background for it takes the light reach.
    /// A frozen or stopped session fetches nothing for it.
    func handlePush(at arrival: Date? = nil, inForeground: Bool) async -> FetchOutcome {
        guard !stopped else { return .noData }
        let push = PushArrival(serial: fetchSerial, at: arrival ?? now(), inForeground: inForeground)
        if launchFetchTask == nil {
            if pushBeforeLaunch == nil {
                pushBeforeLaunch = push
            }
            // The launch fetch begins once the engine has started: the push
            // never fetches through an engine not yet built.
            await transportStartTask?.value
        }
        return await fetch(for: push)
    }

    /// A silent push for another database (`AppEnvironment.handlePush`):
    /// one arriving before the launch fetch began keeps a launch into the
    /// background from fetching this hub (`beginLaunchFetch`). Fetches
    /// nothing itself.
    func noteForeignPush() {
        guard !stopped, launchFetchTask == nil else { return }
        foreignPushBeforeLaunch = true
    }

    /// The fetch serving `push`: one begun after it, else one follow-up
    /// behind the running fetch, else a new push fetch.
    private func fetch(for push: PushArrival) async -> FetchOutcome {
        if let running = runningFetch {
            if running.serial > push.serial {
                return await running.task.value
            }
            // The follow-up serves the latest push, and polls on its
            // fallback if any push it serves came in the foreground.
            let foreground = push.inForeground || (queuedPushArrival?.inForeground ?? false)
            queuedPushArrival = PushArrival(serial: push.serial, at: push.at, inForeground: foreground)
            followUpWaiters += 1
            defer { followUpWaiters -= 1 }
            if let queued = queuedPushTask {
                return await queued.value
            }
            let queued = Task { [weak self] () -> FetchOutcome in
                _ = await running.task.value
                guard let self, !self.stopped else { return .noData }
                let latest = self.queuedPushArrival ?? push
                self.queuedPushTask = nil
                self.queuedPushArrival = nil
                return await self.fetch(for: latest)
            }
            queuedPushTask = queued
            return await queued.value
        }
        if let last = lastFinishedFetch, last.serial > push.serial {
            return last.outcome
        }
        let outcome = await startFetch(.push, push: push).value
        // The safety poll counts from this fetch: no poll right behind it.
        // In the background there is no poll to restart.
        if isActive {
            restartLoop(firstCycle: nil)
        }
        return outcome
    }

    /// Begins one fetch now and tracks it as the running one. A push
    /// fetch takes the light CloudKit reach, any other the full one unless
    /// `depth` says otherwise.
    func startFetch(
        _ trigger: FetchTrigger, push: PushArrival? = nil, depth: RemoteFetchDepth? = nil
    ) -> Task<FetchOutcome, Never> {
        fetchSerial += 1
        let serial = fetchSerial
        if trigger == .foreground { foregroundFetch = serial }
        let depth = depth ?? push.map { .push(since: $0.at, pollOnFallback: $0.inForeground) } ?? .full
        if depth == .full {
            fullFetchOwed = false
        }
        let task = Task { [weak self] () -> FetchOutcome in
            guard let self else { return .failed }
            let outcome = await self.performFetch(trigger, depth: depth, serial: serial)
            if serial > (self.lastFinishedFetch?.serial ?? 0) {
                self.lastFinishedFetch = (serial, outcome)
            }
            if self.runningFetch?.serial == serial {
                self.runningFetch = nil
            }
            await self.settleFirstLoad()
            return outcome
        }
        runningFetch = (serial, task)
        noteFirstLoadFetchBegan(serial, depth: depth)
        return task
    }

    private func performFetch(_ trigger: FetchTrigger, depth: RemoteFetchDepth, serial: Int) async -> FetchOutcome {
        energy?.record(trigger.energyEvent)
        noteLoadStarted()
        let hydrated: (applied: Int, deleted: Int)
        var remoteError: (any Error)?
        var reach = PullReach.read
        fetchesAwaitingRemote += 1
        let pageAppliedBefore = pageApplied
        // The return this fetch reads for: its wake's verdict and read go to it, never to a later one.
        var activation = trigger == .foreground ? chatRequests.timings.activation : nil
        if trigger == .foreground {
            // The socket is checked first (at most the 300 ms ping; a silent one is dropped, the reads go over HTTPS).
            if let wake { await wakeNoting(wake, for: activation) }
        }
        do {
            // The app left during the wake (`setActive(false)` cancelled this fetch): nothing is read.
            try Task.checkCancellation()
            reach = try await remoteFetch?(depth) ?? .read
            activation = activation ?? launchActivation(trigger, depth)
            if trigger == .foreground || activation != nil {
                recordWake(activation, reach: reach, trigger: trigger)
            }
        } catch {
            remoteError = error
            activation = activation ?? launchActivation(trigger, depth)
            if let activation, !(error is CancellationError) { chatRequests.timings.noteWakeFailed(activation) }
        }
        fetchesAwaitingRemote -= 1
        let readSince = fullReads.ended(serial)
        // The last fetch off CloudKit settles a skipped engine-run apply:
        // its own hydrate covers it, a failure applies it here.
        let owed = applyOwed && fetchesAwaitingRemote == 0
        if owed {
            applyOwed = false
        }
        await noteRelayAnswer()
        if remoteError is CancellationError || Task.isCancelled {
            Self.logger.info("fetch stopped: the app left (\(String(describing: trigger), privacy: .public))")
            if owed {
                await applyBuffered()
            }
            return .failed
        }
        if let remoteError {
            lastFetchError = remoteError.localizedDescription
            let what = "\(trigger), \(Self.describe(depth))"
            Self.logger.error("CloudKit fetch failed (\(what, privacy: .public)): \(remoteError.localizedDescription, privacy: .public)")
            if owed {
                await applyBuffered()
            }
            return .failed
        }
        do {
            // A cycle begun after this fetch's pull, as the feed's below (#1795).
            hydrated = try await hydrator.hydrateFresh()
        } catch {
            lastFetchError = error.localizedDescription
            let what = "\(trigger), \(Self.describe(depth))"
            Self.logger.error("replica hydrate failed (\(what, privacy: .public)): \(error.localizedDescription, privacy: .public)")
            return .failed
        }
        let fetchedAt = now()
        lastSyncAt = fetchedAt
        lastFetchError = nil
        noteFirstLoadRead(reach, depth: depth, since: readSince)
        loadProgressAt = nil
        sweepDeliveredAlerts(fetchedAt: fetchedAt)
        await postSharedAlerts()
        await adoptOrderedActions()
        var routed = 0
        if feedResumeOwed {
            feedResumeOwed = false
            await feed.resumeIfParked()
        }
        do {
            // A cycle begun after this fetch's pull: one already running may have read before the pull buffered (#1795).
            routed = try await feed.pollFresh()
        } catch {
            Self.logger.error("relay fetch failed: \(error.localizedDescription, privacy: .public)")
        }
        // Once per fetch cycle, so a phone that stays up still withdraws an unanswered action after 24 h.
        startOutboxWork(sweep: true)
        readHeartbeat()
        onFetched?()
        if hydrated.applied + hydrated.deleted + routed + pageApplied - pageAppliedBefore > 0 { return .newData }
        // A relay transport held or stopped by App Attest answers a push with no call and no error: an earlier fetch of
        // this launch took the refusal. The push fetched nothing, and its data waits for the next open.
        if case .push = depth, let relay = await relayAvailability(), relay != .available { return .failed }
        return .noData
    }

    /// A depth for the log: `full` or `push`.
    nonisolated private static func describe(_ depth: RemoteFetchDepth) -> String {
        switch depth {
        case .full: "full"
        case let .push(_, poll): poll ? "push+poll" : "push"
        }
    }

    /// What the engine already buffered lands in the replica and the relay
    /// feed, while the app is active: after CKSyncEngine ended a fetch run
    /// of its own (a push), and on a quick return to the foreground that
    /// skips the fetch. Local reads only (neither the hydrator nor the feed
    /// pulls by itself). Skipped while a fetch still waits on CloudKit: it
    /// hydrates right after, or, if it fails first, runs the skipped apply.
    func applyBuffered() async {
        guard isActive, isBootstrapped, !stopped else { return }
        guard fetchesAwaitingRemote == 0 else {
            applyOwed = true
            return
        }
        do {
            _ = try await hydrator.hydrateFresh()
        } catch {
            Self.logger.error("engine fetch apply failed: \(error.localizedDescription, privacy: .public)")
            return
        }
        let appliedAt = now()
        lastSyncAt = appliedAt
        sweepDeliveredAlerts(fetchedAt: appliedAt)
        await postSharedAlerts()
        await adoptOrderedActions()
        do {
            _ = try await feed.pollFresh()
        } catch {
            Self.logger.error("relay apply failed: \(error.localizedDescription, privacy: .public)")
        }
        startOutboxWork(sweep: false)
        readHeartbeat()
        onFetched?()
        await settleFirstLoad()
    }

    /// Scene phase: the safety poll pauses while the app is not active. On
    /// the return it fetches at once, unless the last successful fetch is
    /// under `SessionCadence.foregroundRefetchAfter(role:)` old (a Control
    /// Center peek for the session on screen, five minutes for the others):
    /// then it only applies what the engine buffered meanwhile (no network).
    func setActive(_ active: Bool) {
        setUploadRetries(active)
        guard active != isActive else { return }
        isActive = active
        // The other transport's mailbox: looked at on the return, its CloudKit engine stopped on leaving.
        sideReader?.activeChanged(active)
        // A capture keeps going in the background, but its timer slows.
        recorder.setForeground(active)
        // The chats' prefetch runs in the foreground only.
        chats.setForeground(active)
        macLoad.setForeground(active)
        guard active else {
            // The return's wake and reads stop with the app (live link R6): the next return reads again from the
            // stored cursors.
            activatedAt = nil
            chatRequests.timings.noteLeft()
            if let foreground = foregroundFetch, runningFetch?.serial == foreground {
                runningFetch?.task.cancel()
                // The return's full fetch did not finish: it stays owed, so the next return reads in full
                // however recent a lighter fetch (a push's) made the last sync meanwhile.
                fullFetchOwed = true
            }
            restartLoop(firstCycle: nil)
            restartFirstLoadSlowCount()
            return
        }
        activatedAt = now()
        let activation = chatRequests.timings.noteActivated()
        noteForegroundLoad()
        startOwedRelay()
        // A relay feed parked while away reads again on the return (relay client Phase 5).
        feedResumeOwed = true
        // Review Focus 1: rows a locked background hydrate stored open now (the unlock signal may have passed
        // while the app was suspended), before the return's fetch.
        openStoredRows()
        startOutboxWork(sweep: false)
        Task { [deviceSettings] in await deviceSettings.touchIfStale() }
        // A subscription save or delete that failed earlier is retried; one already applied costs no CloudKit call.
        if isBootstrapped, let alertRegistrar {
            Task { [deviceSettings] in await alertRegistrar.apply(enabled: deviceSettings.workAlerts) }
        }
        let recent = !fullFetchOwed && (lastSyncAt.map { now().timeIntervalSince($0) < SessionCadence.foregroundRefetchAfter(role: role) } ?? false)
        restartLoop(firstCycle: recent ? nil : .foreground)
        // Behind the return's fetch: it serves the first load too.
        refreshFirstLoad()
        // No fetch, so no read for the chat opens' numbers: marked, never left looking like one still running.
        if recent { chatRequests.timings.noteWakeSkipped(activation) }
        if recent, isBootstrapped {
            Task { await applyBuffered() }
            // The socket is still checked, so live events keep coming.
            if let wake { Task { await wakeNoting(wake, for: activation) } }
        }
    }

    /// The first activation of a session booted in the background on the relay: the transport starts as a foreground
    /// boot's does (register, socket, flush, pull), and clears any App Attest hold a push's fetch ran into.
    private func startOwedRelay() {
        guard relayStartOwed, !stopped, let liveTransport else { return }
        relayStartOwed = false
        relayStart = Task { await liveTransport.start() }
    }

    /// Opens or closes the uploader's retries with the scene phase. Each
    /// opening after the boot runs an upload pass: due retries go out on
    /// the return to the foreground. The boot's own pass covers a gate
    /// open when it reaches it, so a cold launch runs one pass, not two.
    private func setUploadRetries(_ open: Bool) {
        guard uploadRetries.set(open), open, isBootstrapped, !stopped else { return }
        uploadRetryPass = Task { [weak self] in
            guard let self, !self.stopped else { return }
            await self.recorder.uploadPending()
        }
    }

    /// Whether this session is the one on screen: the new wait applies
    /// from now, with no fetch of its own.
    func setRole(_ role: SessionRole) {
        guard role != self.role else { return }
        self.role = role
        restartLoop(firstCycle: nil)
    }

    /// Something of this hub's is on its way to the Mac: an action the Mac
    /// has not answered, or a recording it has not acknowledged. An
    /// unreadable ledger counts as pending: the poll then keeps the faster
    /// pace rather than leave an echo unseen.
    var hasPendingWork: Bool {
        get async {
            do {
                if try store.pendingActions().contains(where: { $0.state == .pending }) { return true }
                return try store.phoneRecordings().contains(where: \.needsUpload)
            } catch {
                Self.logger.error("pending work read failed: \(error.localizedDescription, privacy: .public)")
                return true
            }
        }
    }

    /// The unlock signal: the rows a locked hydrate stored are indexed (they appear at once, no fetch needed),
    /// recordings finished while locked are sealed (their plain audio stays until the Mac confirms it, ask #89 A)
    /// and sent, and held recordings the
    /// locked boot could not read are adopted.
    func keysBecameAvailable() async {
        guard !stopped else { return }
        indexStoredRows()
        onKeysAvailable?()
        do {
            try await uploader.sealPending()
        } catch {
            Self.logger.error("seal after unlock failed: \(error.localizedDescription, privacy: .public)")
        }
        await readoptHeldIfNeeded()
        await recorder.uploadPending()
        startOutboxWork(sweep: false)
        acknowledgeNewestEpoch()
    }

    /// The link flow merged new epoch keys into the Keychain (`AppRoot.keysMerged`): the rows they unlock are
    /// opened and a parked relay feed reads again. When the newest epoch went up, an ordered hub gets `epoch_ack` for
    /// it (the outbox sends none to a hub on today's path, and never one for an epoch it already acknowledged), and on
    /// a link that reseals across epochs stale recordings are re-armed and sent (an iCloud-only link starts no upload
    /// pass, ask #1066). `droppedNewestPair` (the hub cleared this phone's relay keys) puts the offer out again: the
    /// ack's carried offer is forgotten first (`offerAgain`), so the same epoch is due once more. A locked keychain or
    /// a missing link leaves it to the next raise.
    func keysMerged(newestEpochRaised: Bool, droppedNewestPair: Bool) async {
        indexStoredRows()
        await feed.resumeIfParked()
        if newestEpochRaised, resealsAcrossEpochs { kickUploads() }
        guard newestEpochRaised || droppedNewestPair else { return }
        acknowledgeNewestEpoch(offerAgain: droppedNewestPair)
    }

    /// Merges `keys` (a keybox's) into this hub's stored link through the store's `updateHubLink`. A link that
    /// reseals across epochs goes through the outbox's merge (`ActionOutbox.mergeKeybox`), which keeps this phone's
    /// own rows readable when the merge drops their epoch; an iCloud-only link merges alone, its bytes unchanged
    /// (its static keys exist for every epoch, so no row leaves the list). nil when no link is stored (an unlink won:
    /// nothing written) or the session has no keys. Throws as the merge does, with nothing written. `now` stamps the
    /// epoch the keybox supersedes (the link flow's clock). `reseal` picks the own rows moved: every row below the
    /// newest (a fetched keybox), or only those of an epoch the merge drops (a switch's, which keeps sim rule 13's same
    /// bytes for the rest). While the row has a transport left to drain, a fetched merge moves only the rows of an
    /// epoch it drops too: a row resealed before the drain would make its old copy there read as rolled back, and the
    /// drain would skip it (a dropped epoch's old copy no longer opens anyway).
    func mergeKeybox(_ keys: KeyboxKeys, now at: Date, reseal: KeyboxMergeReseal) async throws -> KeyboxMerge? {
        guard let keyStore else { return nil }
        if resealsAcrossEpochs {
            let draining = linkOnRow?()?.leftTransport != nil
            return try await outbox.mergeKeybox(
                keys, into: keyStore, hubID: hubID, now: at, reseal: draining ? .droppedEpochs : reseal)
        }
        guard let hub = UUID(uuidString: hubID), let device = try keyStore.deviceID() else { return nil }
        let identity = try keyStore.identity()
        var merged: KeyboxMerge?
        guard try keyStore.updateHubLink(hubID, { current in
            let merge = try current.merging(keys, identity: identity, hubID: hub, deviceID: device, now: at)
            merged = merge
            return merge.keys
        }) != nil else { return nil }
        return merged
    }

    /// The uploader's pass after a raise, on a link that reseals across epochs only: rows sealed in an older epoch
    /// are re-armed (Task 9), then every waiting recording goes out.
    private func kickUploads() {
        guard !stopped else { return }
        let previous = uploadKick
        uploadKick = Task { [uploader, recorder] in
            await previous?.value
            do {
                try await uploader.epochRaised()
            } catch {
                Self.logger.warning("recordings not re-armed after a raise: \(error.localizedDescription, privacy: .public)")
            }
            // A shutdown cancels the pass: the re-armed rows go out from the next session.
            guard !Task.isCancelled else { return }
            await recorder.uploadPending()
        }
    }

    /// Queues `epoch_ack` for the Keychain's newest epoch when it is above the last one acknowledged (the outbox
    /// decides, and sends none to a hub on today's path). Also when the ordered path turns on (one ack for the link's
    /// epoch), at boot and after the unlock, so a raise made while no session was up or the Keychain was locked is
    /// still acknowledged. On route `.relay` the ack carries this phone's offer (relay client Phase 5, "The scheme"
    /// step 1): drawn and saved in the Keychain before the ack is queued, so a kill in between leaves an offer the
    /// next boot sends (F12; the outbox finds the same epoch with an offer not yet carried due). Any other route
    /// sends none. `offerAgain` forgets the offer the last ack carried first. Kept in `epochAckWork` (tests).
    private func acknowledgeNewestEpoch(offerAgain: Bool = false) {
        guard !stopped, linkedDevice != nil else { return }
        let previous = epochAckWork
        epochAckWork = Task { [weak self, outbox, secure] in
            await previous?.value
            do {
                if offerAgain { try await outbox.offerAgain() }
                let epoch = try secure.currentEpoch()
                let nextKX: Data?
                // Read when the task runs, not when it was made: a follow to iCloud may have cleared the keys meanwhile.
                if self?.offersOnItsRoute == true {
                    guard let offer = try await self?.relayOffer() else { return }
                    nextKX = offer
                } else {
                    nextKX = nil
                }
                try await outbox.enqueueEpochAck(epoch: epoch, nextKX: nextKX)
            } catch {
                Self.logger.warning("epoch_ack not queued: \(error.localizedDescription, privacy: .public)")
            }
        }
    }

    /// Whether this session's acks carry an offer: on route `.relay`, while the row has not moved off it (a follow to
    /// iCloud persists the row before the keybox merge, whose raise acknowledges on the session still running).
    private var offersOnItsRoute: Bool {
        guard let route, Self.transportKind(of: route) == .relay else { return false }
        guard let onRow = linkOnRow?()?.route else { return true }
        return Self.transportKind(of: onRow) == .relay
    }

    /// This phone's offer for the hub (relay client Phase 5): the one the link holds, else a fresh key drawn and saved
    /// in the Keychain (`withOffer`, one `updateHubLink`). nil while the outbox is not on the ordered path (no ack
    /// would carry it, so none is drawn), and when no link is stored. Throws `KeyStoreError.locked` while locked.
    /// The route is read again after the outbox hop: a follow to iCloud may have moved the row and cleared the keys
    /// meanwhile, and an offer drawn then would outlive the clear on an iCloud link (nil, nothing drawn).
    func relayOffer() async throws -> Data? {
        guard let keyStore, try await outbox.orderedActions(), offersOnItsRoute else { return nil }
        return try keyStore.updateHubLink(hubID) { [self] in offersOnItsRoute ? $0.withOffer().0 : $0 }?.offeredKX?.publicKey
    }

    /// Opens what `ReplicaStore.indexPending` can now; a keybox among them reaches the link flow, as one indexed
    /// by a fetch does. Rows that still cannot open stay for the next pass. Also run once new epoch keys joined
    /// the Keychain (`keysMerged`).
    func indexStoredRows() {
        openStoredRows()
        // They count for a first load too, with no fetch behind them.
        refreshFirstLoad()
    }

    private func openStoredRows() {
        do {
            // A frozen hub still opens its rows (the replica stays readable); its store keeps no chat copy (FEED-06).
            let indexed = try store.indexPending()
            // Slices that sat unopened until a key arrived are seen now, not when they were stored.
            store.stampLatencyEffects(of: indexed, at: Date())
            if indexed.contains(where: { $0.kind == .deviceGrant }) {
                keyboxSignal.handler?()
            }
            // A grant stored while locked opens now; any other pass costs one read.
            Task { [weak self] in await self?.adoptOrderedActions() }
        } catch {
            Self.logger.error("indexing stored rows failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// An adoption that failed at boot (a held file the locked phone could not move or read) runs again after
    /// unlock. Only after the boot, whose launch sweep must not race an adoption.
    private func readoptHeldIfNeeded() async {
        guard isBootstrapped, let previous = adoption, await previous.value.problem != nil else { return }
        let next = Task { await adoptHeld() }
        adoption = next
        if let problem = await next.value.problem {
            Self.logger.error("held recordings still not adopted: \(problem, privacy: .public)")
        }
    }

    /// The one place the phone's link changes (the link flow and unlink):
    /// Settings, the action outbox, the recording uploader and the chat uploads all take the
    /// new device id, then waiting recordings go out at once. With
    /// `writesAllowed: false` the link stands (Settings still shows it) but
    /// the outbox, the uploader and the Settings toggles get no device, so
    /// nothing is sent: a toggle meanwhile is only kept, like one made
    /// before linking. A frozen hub never gets its writes back (a rescan
    /// builds a new session).
    func setLinkedDevice(_ device: LinkedDevice?, writesAllowed: Bool = true) async {
        linkedDevice = device
        self.writesAllowed = writesAllowed
        deviceSettings.linkedDevice = writesAllowed ? device : nil
        let sendingID = writesAllowed ? device?.deviceID : nil
        await outbox.setDeviceID(sendingID)
        await uploader.setDeviceID(sendingID)
        await chatUploads.setDeviceID(sendingID)
        // The grant the link flow just read may already carry `ordered_actions`.
        await adoptOrderedActions()
        await recorder.uploadPending()
    }

    // MARK: - The ordered outbox (relay client Phase 1)

    /// A linked grant whose hub runs ordered actions turns the outbox's ordered path on for good: the flag is
    /// sticky in the replica, so a later grant without it, or a restart, never turns it off. Runs after every
    /// hydrate (which is what applies a keybox), at every indexing pass (a grant stored while locked) and when the
    /// link changes. A read that fails (a locked keychain) waits for the next one.
    private func adoptOrderedActions() async {
        guard let deviceID = linkedDevice?.deviceID else { return }
        let recordName = SliceKind.deviceGrant.recordName(id: deviceID)
        do {
            let grant = try await store.reader.read { [store] db in
                try SettingsSnapshot.decode(DeviceGrant.self, recordName: recordName, store: store, from: db)
            }
            guard let grant, grant.linked, grant.revoked != true, grant.runsOrderedActions,
                  try await !outbox.orderedActions() else { return }
            try await outbox.enableOrderedActions()
            Self.logger.notice("the hub runs ordered actions: the ordered path is on")
            // The hub takes an ack at or below its epoch as a no-op: from here on its acked epoch matches this phone's.
            acknowledgeNewestEpoch()
        } catch {
            Self.logger.notice("ordered-actions grant check skipped: \(String(describing: error), privacy: .public)")
        }
    }

    /// One flush pass, then (`sweep`, once per fetch cycle) the 24 h sweep, as one task nobody waits for: on
    /// CloudKit a flush writes one record per call, and a save that hangs must never hold up a fetch, an
    /// activation or the unlock. Both run on the outbox's serial chain. For a hub on today's path (no flag, no
    /// queued control) the flush returns at once without reaching the transport. Kept in `outboxWork` (tests).
    private func startOutboxWork(sweep: Bool) {
        guard !stopped else { return }
        outboxWork = Task { [outbox] in
            do {
                _ = try await outbox.flush()
            } catch {
                Self.logger.warning("outbox flush failed: \(error.localizedDescription, privacy: .public)")
            }
            guard sweep else { return }
            do {
                try await outbox.sweepSilentPending()
            } catch {
                Self.logger.warning("silent-pending sweep failed: \(error.localizedDescription, privacy: .public)")
            }
        }
    }

    /// Retry on a failed or Not delivered action: a new action with its kind, entity and params at the end of the
    /// queue, then the old row's Dismiss. A start of a session goes by `SessionStarter`'s rule: never a second one
    /// beside one on its way (`StartRetryError`).
    func retry(actionID: String) async throws {
        try await sessionStarts.retryUndelivered(actionID) { [outbox] in try await outbox.retry(id: actionID) }
    }

    /// Dismiss on one Not delivered row (one without Retry): only while it is still Not delivered — a row the
    /// hub's late echo settled keeps its answer, and a row gone already is a no-op (both false).
    @discardableResult
    func dismissUndelivered(actionID: String) throws -> Bool {
        try sessionStarts.dismissing { try store.dismissUndelivered(id: actionID) }
    }

    /// Dismiss All on the Not delivered list.
    func dismissAllUndelivered() throws {
        _ = try sessionStarts.dismissing { try store.dismissAllUndelivered() }
    }

    /// The transport the link flow writes this phone's hello and `device`
    /// record through: sealed with the phone's keys for this hub.
    var linkTransport: any CloudSyncTransport { secure }

    /// Seals `record` with this hub's keys, queues the sealed copy and
    /// returns it: an unlink's farewell, which is kept sealed if it does
    /// not leave the queue before the hub's files go (#143).
    func saveSealing(_ record: CloudRecord) async throws -> CloudRecord {
        let sealed = try await secure.seal(record)
        try await secure.saveSealed([sealed])
        return sealed
    }

    /// Seals `record` with this hub's keys without sending it (a confirmed Relay link's farewell, which goes
    /// straight into the mailbox).
    func seal(_ record: CloudRecord) async throws -> CloudRecord {
        try await secure.seal(record)
    }

    /// This session has seen its hub run over Relay (relay client Phase 3 Task 10, R4): a `hub_on_relay` control
    /// in its mailbox, or the newest transport marker in its data zone (plain kind `transport`, id `marker`) with
    /// `target: relay`. Rows stored but not opened yet are opened first.
    func runsOnRelay() -> Bool {
        if hubOnRelay.seen { return true }
        indexStoredRows()
        let store = store
        do {
            return try store.reader.read { db in
                guard let payload = try store.payload(forRecordName: Self.transportMarkerName, from: db) else { return false }
                return try RelayCoder.makeDecoder().decode(TransportMarkerTarget.self, from: payload).target == TransportKind.relay.rawValue
            }
        } catch {
            Self.logger.warning("transport marker unreadable: \(String(describing: type(of: error)), privacy: .public)")
            return false
        }
    }

    /// The follower ended `hubOnRelayAt` (a later move or the hub's answer for where it runs): a `hub_on_relay` this
    /// session read no longer says the hub runs on the relay.
    func forgetHubOnRelay() {
        hubOnRelay.forget()
    }

    /// The hub's transport marker's plain record name.
    static let transportMarkerName = TransportMarker.recordName

    // MARK: - The other transport's mailbox (relay client Phase 3 Task 12)

    /// Takes `reader` as this hub's side mailbox reader and starts it (`AppRoot.wire`).
    func attach(_ reader: SideMailboxReader) {
        sideReader = reader
        reader.start()
    }

    /// The upgrade from iCloud to the relay (relay client Phase 3b Task 19), set once by `AppRoot.wire`.
    func attach(_ upgrader: RelayUpgrader) {
        relayUpgrader = upgrader
    }

    /// Upgrades this iCloud link to the relay (steps 0–5 of Task 19): resumable, each step persisted on the hub's
    /// `LinkRecord` before the next. A definite refusal ends it and is kept there for Phase 4's screen. A session with
    /// no upgrade wired (the demo) cannot upgrade.
    func upgradeToRelay() async -> RelayUpgradeOutcome {
        guard let relayUpgrader else { return .refused(.relayOff) }
        return await relayUpgrader.upgrade()
    }

    /// The request that the hub move to iCloud (relay client Phase 4 Task 5).
    func attach(_ requester: TransportRequester) {
        transportRequester = requester
    }

    /// Asks the Mac to move this phone to iCloud: from route `.relay` only (toward the relay the owner goes through
    /// `upgradeToRelay()`; on an iCloud route the Mac is already there and nothing is written). The record is written
    /// first, then the same control id goes through the outbox and, sealed, into the iCloud mailbox; a pass retries
    /// what is missing. `reason` is the hub's own word for a move that spares its other phones; a **Try Again** passes
    /// the record's. A session with no request wired (the demo) cannot ask.
    func requestTransport(reason: String?) async -> TransportRequestOutcome {
        guard let transportRequester else { return .refused(.unavailable) }
        return await transportRequester.request(reason: reason)
    }

    /// The relay refused this phone because its subscription ended (a `ENTITLEMENT_INACTIVE` answer, a move learned
    /// from the account state): `TransportFollowerPolicy.decide(.relayLapsed)` asks the hub for iCloud once, and a
    /// repeated notice re-sends the request a failed copy left behind.
    /// A paying-with-slot answer that came while the lapse ran is newer than the refusal: the mark the lapse wrote goes
    /// again (review M3), so a spurious lapse leaves no term, no S61 line and no stopped feed behind it.
    func lapseRelay() async {
        let seen = answersSeen
        await transportRequester?.lapse()
        guard answersSeen != seen, lastAnswerClears, var link = linkOnRow?(), link.relayRefused != nil else { return }
        link.relayRefused = nil
        guard writeLinkOnRow?(link) == true else { return }
        Self.logger.notice("a lapse overtaken by a paying answer: its mark dropped")
        await keySourceBack()
    }

    /// The subscription is paying again: a lapse's request (open, or kept after its day) is withdrawn and cleared, so
    /// the Mac does not move behind the phone's back and a later lapse asks anew. An owner's request is left alone.
    /// The key source is back unless the link still carries `relayRefused` (cleared by an answered read), and a
    /// stopped feed reads again.
    func lapseEnded() async {
        await transportRequester?.lapseEnded()
        await keySourceBack()
    }

    /// The key source is back once the link carries neither `relayRefused` nor `macMoved` (relay client Phase 5): the
    /// flag goes and a stopped feed reads again. Nothing while a mark stands.
    func keySourceBack() async {
        let link = linkOnRow?()
        guard link?.relayRefused == nil, link?.macMoved == nil else { return }
        noKeySource.withLock { $0 = false }
        await feed.resumeIfParked()
    }

    /// An answered account read (relay client Phase 5, Task 17, review M7): on a link the relay refuses, paying with
    /// this Mac in a slot clears the term's mark (its first read with it), not paying makes the cause `.lapse`, paying
    /// with the Mac in no slot `.slot`; `since` never moves. A link with no mark is untouched. Clearing it brings the key
    /// source back (`waitsForKeybox`). The follower is the mark's other writer; both write on the main actor, each on the
    /// row as it reads it then, so the last write wins and neither ever moves `since`.
    func relayAccountAnswered(paying: Bool, macs: [String]) async {
        answersSeen += 1
        lastAnswerClears = paying && linkOnRow?()?.relayMacDeviceID.map(macs.contains) == true
        guard var link = linkOnRow?(), var refused = link.relayRefused, let mac = link.relayMacDeviceID else { return }
        if paying, macs.contains(mac) {
            link.relayRefused = nil
        } else {
            refused.cause = paying ? .slot : .lapse
            link.relayRefused = refused
        }
        guard link != linkOnRow?(), writeLinkOnRow?(link) == true else { return }
        if link.relayRefused == nil { await keySourceBack() }
    }

    /// The relay key source is gone (the follower, on a lapse, a lost slot or `hub_on_relay`): the parked mark goes,
    /// and a record waiting for a keybox stops the feed silently until a merge, a foreground or a launch. No key is
    /// erased: the hub may not have acted yet, and a slot given back must still open a keybox sealed to the offer.
    func keySourceGone() async {
        noKeySource.withLock { $0 = true }
        do {
            try await feed.keySourceGone()
        } catch {
            Self.logger.error("the parked mark was not cleared: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    /// The no-key-source flag, wired into `secure`'s `waitsForKeybox` (false while set); set at start for a link the relay
    /// refuses.
    private static func keySourceFlag(_ link: LinkRecord?, _ secure: SecureTransport) -> OSAllocatedUnfairLock<Bool> {
        let flag = OSAllocatedUnfairLock(initialState: link?.relayRefused != nil || link?.macMoved != nil)
        secure.setWaitsForKeybox { !flag.withLock { $0 } }
        return flag
    }

    /// Whether `SecureTransport.waitsForKeybox` answers yes (a test reads it).
    var waitsForKeybox: Bool { secure.waitsForKeybox() }

    /// The request toward iCloud, or the end it came to, as the hub's row holds it.
    var transportRequest: TransportRequestRecord? { transportRequester?.record }

    /// When the hub told this phone it stays on the relay for another paying phone, until the phone moves again.
    var hubOnRelayAt: Date? { transportRequester?.hubOnRelayAt }

    /// Saves the phone's `device` record `payload` (sealed) and sends it now.
    func writeDeviceRecord(_ payload: DevicePayload) async throws {
        try await secure.save([try CloudRecordFactory.record(for: payload, modifiedAt: payload.updatedAt)])
        await sendNow()
    }

    /// On route `.relay`: `.available` while the relay answered this session's last op (a refusal is an answer);
    /// nil on any other route or for a transport without a lifecycle.
    func relayAvailability() async -> CloudAvailability? {
        guard case .hostedRelay? = route, let liveTransport else { return nil }
        return await liveTransport.availability()
    }

    /// After a fetch's reach on route `.relay`: when the relay stopped answering, kept until it answers again.
    private func noteRelayAnswer() async {
        guard let availability = await relayAvailability() else { return }
        if availability == .available {
            relayUnansweredSince = nil
        } else if relayUnansweredSince == nil {
            relayUnansweredSince = now()
        }
    }

    /// `inner`, the hub's other transport, sealed and opened with this session's keys and rollback guard.
    func sealing(_ inner: any CloudSyncTransport & Sendable) -> SecureTransport {
        SecureTransport(inner: inner, keys: sealKeys, rollback: store)
    }

    /// Rule 12: the controls in the other transport's mailbox `side`, through this session's feed (`RelayFeed`).
    func readOtherControls(over side: SecureTransport, handler: @escaping RelayFeed.SideHandler) async throws -> Int {
        try await feed.readControls(over: side, handler: handler)
    }

    /// Rule 15: drains the mailbox `side` this phone left, through this session's feed.
    func drainOtherMailbox(
        over side: SecureTransport, keepingDeviceRecord: Bool, handler: @escaping RelayFeed.SideHandler
    ) async throws -> RelayFeed.DrainOutcome {
        try await feed.drainMailbox(over: side, keepingDeviceRecord: keepingDeviceRecord, handler: handler)
    }

    /// Opens the keybox a `transport_switched` carries (relay client Phase 3) with this phone's keys for the hub;
    /// nil when it does not open (logged by error type only: the envelope is a secret).
    func openSwitchKeybox(_ sealed: Data) async -> Keybox? {
        guard let deviceID = linkedDevice.flatMap({ UUID(uuidString: $0.deviceID) }) else { return nil }
        do {
            return try await secure.openKeybox(sealed: sealed, deviceID: deviceID)
        } catch {
            Self.logger.warning("switch keybox does not open: \(String(describing: type(of: error)), privacy: .public)")
            return nil
        }
    }

    /// Returns once no fetch of this session runs or waits (a route move replaces the session after them).
    func waitForFetches() async {
        _ = await launchFetchTask?.value
        while let running = runningFetch {
            _ = await running.task.value
            if runningFetch?.serial == running.serial { break }
        }
        _ = await queuedPushTask?.value
    }

    /// The one field of the marker the link flow reads.
    private struct TransportMarkerTarget: Decodable {
        let target: String?
    }

    /// This phone's keybox as the replica holds it (the epoch keys
    /// included); nil when absent. A locked keychain throws.
    func keybox(deviceID: UUID) throws -> Keybox? {
        let store = store
        return try store.reader.read { db in try store.keybox(deviceID: deviceID, from: db) }
    }

    /// The CloudKit transport and the sealer for the link flow's direct calls (`HubSession+LinkDirect`, #2189); nil
    /// off CloudKit (the relay, the demo).
    var directCloud: (cloud: CloudKitTransport, secure: SecureTransport)? {
        (transport as? CloudKitTransport).map { ($0, secure) }
    }

    /// The phone's seq ceiling (F29), carried over a wipe.
    func envelopeSeqCeiling() throws -> UInt64 {
        try store.envelopeSeqCeiling()
    }

    /// Raises the stored seq ceiling to `floor` (F29): the root calls it on a
    /// session it just built for a hub whose earlier session it removed, before
    /// anything is sealed, so no seq of the old replica is reused.
    func raiseSeqFloor(_ floor: UInt64) throws {
        try Self.persistSeqFloor(floor, in: store)
    }

    /// Asks a CloudKit transport to send its queue now (the unlinked record
    /// before a stop), once the boot has started its engine: it does not
    /// wait for the first fetch, which a slow network can hold for long.
    func sendNow() async {
        await transportStartTask?.value
        await liveTransport?.sendNow()
    }

    /// Stops the loop for good (tests' teardown; the app never stops).
    func stop() {
        stopped = true
        stopFirstLoadWatch()
        chats.closeFiles()
        inbox.stop()
        macLoad.setForeground(false)
        unlockObserver = nil
        transportStartTask?.cancel()
        finishBootWork()
        bootstrapTask?.cancel()
        loopTask?.cancel()
        loopTask = nil
    }

    /// Stops the loop and the CloudKit engine for good, after the boot has
    /// ended: the link flow then builds the next session on the same
    /// files.
    func shutDown() async {
        stop()
        // Its transport stops and its store closes before this session's files are closed or handed on.
        await sideReader?.stop()
        await bootstrapTask?.value
        // The last outbox pass ends before the transport stops and the caller closes the replica: the session's
        // own pass, then whatever else sits on the outbox's chain (an enqueue's flush, a resend, a withdrawal).
        await outboxWork?.value
        // A raise's upload pass must not go on over the transport about to stop (a switch's merge starts one).
        uploadKick?.cancel()
        await uploadKick?.value
        await Self.drain(outbox, cap: outboxDrainCap, sleep: outboxDrainSleep)
        // A start not yet run must not want its socket after the stop.
        await relayStart?.value
        await liveTransport?.stop()
    }

    /// `outbox.drain()`, raced against `cap`: a hung save never holds a shutdown. A write cut off this way is
    /// left `queued` or `sent` in the replica and heals at the next launch (its flush, `resend_from` or the 24 h
    /// rule).
    private static func drain(_ outbox: ActionOutbox, cap: Duration, sleep: @escaping @Sendable (Duration) async -> Void) async {
        let finished = OSAllocatedUnfairLock(initialState: false)
        var timer: Task<Void, Never>?
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let finish: @Sendable () -> Void = {
                if finished.withLock({ done in defer { done = true }; return !done }) { continuation.resume() }
            }
            Task { await outbox.drain(); finish() }
            timer = Task {
                await sleep(cap)
                if !Task.isCancelled {
                    logger.notice("outbox drain cut off at shutdown")
                }
                finish()
            }
        }
        timer?.cancel()
    }

    /// Closes the replica and the transport store, after `shutDown()` and
    /// the last read of them: the caller deletes their files next. A
    /// connection left open on the unlinked files, touched while a new
    /// database opens at the same path (the hub's re-link), breaks that one
    /// on iOS with `disk I/O error` or `database is locked` (#216). Later
    /// reads of a closed store throw without touching any file.
    func closeDatabases() {
        do {
            try store.reader.close()
        } catch {
            Self.logger.error("replica not closed: \(error.localizedDescription, privacy: .public)")
        }
        do {
            try transportStore?.close()
        } catch {
            Self.logger.error("transport store not closed: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Stops the safety poll and the CloudKit engine for good and turns
    /// writes off, keeping the replica open for reading: later pushes fetch
    /// nothing (`handlePush`), and the screens still show what it holds.
    func freeze() async {
        await freeze(as: linkedDevice)
    }

    /// `freeze()` with `device` as the link that stands: the one path a hub
    /// the Mac removed takes, live (its own device) or booted from its
    /// registry row (built with none, so nothing can send before this).
    func freeze(as device: LinkedDevice?) async {
        // No load is pending for a link that is over.
        finishFirstLoad()
        await shutDown()
        await setLinkedDevice(device, writesAllowed: false)
        // FEED-06: the kept chats leave with the hub's data; the Mac removed this phone, so none stays readable. The
        // store keeps none from here on, a fetch still in flight included.
        do {
            try store.dropAllKeptChats()
        } catch {
            Self.logger.error("kept chats not dropped at the freeze: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// The safety poll's next wait for this session's role and work.
    private func pollWait() async -> Duration {
        SessionCadence.pollInterval(role: role, hasPendingWork: await hasPendingWork)
    }

    /// Restarts the safety poll: `firstCycle` fetches at once (counted as
    /// that trigger), then one `.loop` fetch per `SessionCadence` wait, read
    /// before each cycle (so pending work shortens an inactive session's
    /// wait without a restart).
    /// The first fetch begins before this returns, so a push waiting on the
    /// return to the foreground finds it running.
    private func restartLoop(firstCycle: FetchTrigger?) {
        loopTask?.cancel()
        loopTask = nil
        guard isBootstrapped, isActive, !stopped else { return }
        var first: Task<FetchOutcome, Never>?
        if let firstCycle {
            fetchCycles += 1
            first = startFetch(firstCycle)
        }
        let sleep = sleep
        loopTask = Task { [weak self, first] in
            _ = await first?.value
            while !Task.isCancelled {
                guard let wait = await self?.pollWait() else { return }
                do {
                    try await sleep(wait)
                } catch {
                    return
                }
                guard let self, !Task.isCancelled else { return }
                self.fetchCycles += 1
                _ = await self.startFetch(.loop).value
            }
        }
    }
}
