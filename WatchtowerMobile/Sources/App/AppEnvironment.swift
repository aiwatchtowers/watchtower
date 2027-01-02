import ChatUI
import CryptoKit
import Foundation
import Observation
import os
import UIKit
import UserNotifications
import WatchtowerKit
@_spi(DemoTransport) import WatchtowerSync

/// Why the environment could not boot (shown by `BootFailureView`).
enum AppEnvironmentError: LocalizedError {
    /// A signed build without its app group container: the notification
    /// extensions could never read the replica, so the app refuses to boot
    /// instead of silently keeping it somewhere else.
    case appGroupUnavailable

    var errorDescription: String? {
        switch self {
        case .appGroupUnavailable:
            "The shared app group container is not available. Reinstall Watchtower."
        }
    }
}

/// Root object for the app (multi-hub spec §5.3): the app-wide parts (the
/// tab and the Calendar stack, the recaps seen, the app icon's badge) and
/// one `HubSession` per linked Mac, the one on screen among them. Injected
/// into the view tree with `.environment`; the per-hub API the views read
/// is forwarded to the active session, which the root always has while it
/// shows the tabs.
@MainActor
@Observable
final class AppEnvironment {
    /// The phone's app group (spec §2.1). The replica lives in its container
    /// so the notification extensions can read it.
    nonisolated static let appGroupID = "group.com.aiwatchtowers.watchtower.mobile"

    /// The transport every session runs on (`Boot.make` registers for
    /// pushes on the live one only).
    let backend: SessionBackend
    /// The process's one hosted relay session (R2), built on first use and only while the relay is available;
    /// `.off` on the demo and in tests.
    @ObservationIgnored let relay: SharedRelaySession
    /// The Relay subscription, built only while the relay is available (`AppRoot.wireRelayAccount`).
    var relayAccount: RelayAccountCenter?
    /// The relay account's deletion, built with the center (`AppRoot.wireRelayAccount`).
    var relayDeletion: RelayAccountDeletion?
    /// Whether StoreKit holds a current Relay subscription on this device, read without a sync (`AppRoot.live`);
    /// `.unknown` when StoreKit gave no answer in time. The reader is nil on the demo and in tests. The Deleted card offers
    /// **Manage Subscription** unless StoreKit definitely reports none (D4, D7).
    @ObservationIgnored var relayEntitlement: (@Sendable () async -> StoreKitSubscription)?
    /// The selected tab and the Calendar stack.
    let navigation = AppNavigation()
    /// The ready recaps the owner has opened on this phone.
    let recordingsSeen: RecordingsSeenStore
    /// The boards' folded groups and lanes, per hub (#1781).
    let boardFolds: BoardFoldStore
    /// The goals opened in the With Watchman block, per hub.
    let watchmanFolds: WatchmanFoldStore
    /// Where the reader left each hub's chats.
    let readingPlaces: ChatReadingPlaceStores
    /// The ended sessions the owner marked seen on Now, per hub.
    let endedSeen: NowEndedSeenStore
    /// Every hub's session, by hub id.
    private(set) var sessions: [String: HubSession] = [:]
    /// The sessions on screen, in the registry's order.
    private(set) var order: [String] = []
    /// The hub on screen; nil before one is activated.
    private(set) var activeHubID: String?
    /// Registry hubs with no session: one whose session could not be built
    /// (`live`, `AppRoot.reopenHubs`) or whose row cannot be read. Listed
    /// with their problem, offered Forget, never put on screen.
    private(set) var unopenedHubIDs: Set<String> = []

    /// The last active session after `remove` took it off screen with no
    /// hub left to activate: the forwarders read it (shut down, its data
    /// as it was) until another hub activates. Never synced or written.
    @ObservationIgnored private var retained: HubSession?
    /// Told of the hub a switch puts on screen (`activate`): the root
    /// re-evaluates the stale notice for it.
    @ObservationIgnored var onActivate: (@MainActor (HubSession) -> Void)?

    /// Persists the active hub; nil persists nothing (tests, the demo).
    @ObservationIgnored private let registry: HubRegistry?
    @ObservationIgnored private let setBadge: @MainActor (Int) -> Void
    /// The total the badge was last set to, or seeded with at init (the
    /// badge is not written for it: a launch never flashes 0).
    @ObservationIgnored private var badgeTotal: Int?
    /// The scene phase as `setActive` last had it: a session added later
    /// takes it too. nil before the first.
    @ObservationIgnored private var sceneActive: Bool? // swiftlint:disable:this discouraged_optional_boolean

    /// The workspace's peer zone as the last read left it (AOH Task 31, `refreshWorkspace`); nil before one.
    var aohZone: AOHPeerZoneView?
    /// The workspace link `aohZone` was read for: a view of another link is never folded into a new read.
    var aohZoneLink: String?
    /// The remembered workspace (`AOHWorkspaceMemory`), mirrored so the views follow it.
    var aohRemembered: AOHWorkspaceMemory.Entry?
    @ObservationIgnored let aohMemory: AOHWorkspaceMemory
    @ObservationIgnored var aohZoneFetch: AOHPeerZoneFetch
    /// The workspace keys this phone holds (Task 34's keyboxes, `AOHWorkspaceKeys`); empty until they arrive, which
    /// reads every lease as waiting for its key. `live` gives it the Keychain; the default takes no keybox.
    @ObservationIgnored var aohKeys = AOHWorkspaceKeys(keys: nil, store: nil)
    /// The hub whose Inbox the tab showed at the last `applyRoles` (its only writer); a change resets the Inbox stack.
    @ObservationIgnored var inboxHubShown: String?
    /// The primary's RelayAuth key a `removed/` record must be signed with (Task 35): the link's, as the Mac's
    /// code or grant gave it (`LinkRecord.relayAuthPub`); nil when the phone has none.
    @ObservationIgnored var aohRelayAuthKey: @MainActor (String) -> Curve25519.Signing.PublicKey? = { _ in nil }
    @ObservationIgnored var aohNow: @MainActor () -> Date = { Date() }
    /// When `refreshWorkspace` last began, for `workspaceFetched`'s pace.
    @ObservationIgnored var aohLastRead: Date?
    /// Between two lease reads of a `not_holder` resend that must recheck (`resendNotHolder`).
    @ObservationIgnored var aohRecheckPause: @Sendable () async throws -> Void = { try await Task.sleep(for: .seconds(5)) }

    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "AppEnvironment")

    /// `setBadge` sets the app icon's badge to the open asks across every
    /// hub (`openAskTotal`), called whenever that total changes.
    init(
        backend: SessionBackend,
        defaults: UserDefaults,
        registry: HubRegistry? = nil,
        relay: SharedRelaySession = .off,
        setBadge: @escaping @MainActor (Int) -> Void = AppEnvironment.setAppBadge
    ) {
        self.backend = backend
        self.relay = relay
        self.registry = registry
        self.setBadge = setBadge
        aohMemory = AOHWorkspaceMemory(defaults: defaults)
        aohRemembered = aohMemory.entry
        aohZoneFetch = AOHPeerZoneFetch.live(relay)
        if let registry {
            aohRelayAuthKey = { hubID in
                (try? registry.row(hubID))?.link.relayAuthPub
                    .flatMap(WireBytes.fromBase64URL)
                    .flatMap { try? Curve25519.Signing.PublicKey(rawRepresentation: $0) }
            }
        }
        recordingsSeen = RecordingsSeenStore(defaults: defaults)
        boardFolds = BoardFoldStore(defaults: defaults)
        watchmanFolds = WatchmanFoldStore(defaults: defaults)
        readingPlaces = ChatReadingPlaceStores(defaults: defaults)
        endedSeen = NowEndedSeenStore(defaults: defaults)
        observeBadge()
    }

    /// One session, active: the tests and the boot until the registry
    /// holds the hubs.
    static func single(_ session: HubSession, defaults: UserDefaults) -> AppEnvironment {
        let env = AppEnvironment(backend: session.backend, defaults: defaults)
        env.add(session)
        env.activate(session.hubID)
        return env
    }

    // MARK: - Sessions

    /// The session on screen. The root never shows the tabs without one.
    var active: HubSession? { activeHubID.flatMap { sessions[$0] } }

    func session(_ hubID: String) -> HubSession? { sessions[hubID] }

    /// The switcher's and Settings → Macs' rows for the registry's `rows`
    /// and the hub ids of its `unreadable` ones (`HubListModel.items`), over
    /// these sessions.
    func hubListItems(_ rows: [HubRow], unreadable: [String] = [], now: Date) -> [HubListItem] {
        let items = HubListModel.items(
            rows: rows, unreadable: unreadable, sessions: sessions, unopened: unopenedHubIDs,
            showsTransport: relayAccount != nil, subscriptionEnded: relayAccount?.phase.subscriptionEnded ?? false,
            accountDeletedAt: relayDeletion?.accountDeletedAt, accountReset: relayDeletion?.accountReset ?? false,
            termHold: relayAccount?.termHold ?? .none, activeHubID: activeHubID, now: now
        )
        return HubListModel.workspace(items, workspaceListing)
    }

    /// Adds (or replaces) `session` at the end of the order, with the
    /// scene phase the others have and its role.
    func add(_ session: HubSession) {
        // A route move replaces the hub's session under the same id, with no hub switch: the Automations runs read
        // and write through the closed one, so they go (final review C2).
        if let replaced = sessions[session.hubID], replaced !== session, session.hubID == activeHubID {
            navigation.forgetAutomationRuns()
        }
        sessions[session.hubID] = session
        session.chats.readingPlaces = readingPlaces.store(scope: session.hubID)
        if case .available = relay.availability { session.deviceSettings.reportsWorkAlertsOff = true }
        // A linked session added after a changed reading (Try Again reopening a Mac while the app is in the
        // foreground, so no touch fires) owes its record now.
        if let notificationStatus, session.deviceSettings.applyNotificationPermission(notificationStatus) {
            let settings = session.deviceSettings
            Task { await settings.sendNotificationChange() }
        }
        unopenedHubIDs.remove(session.hubID)
        if !order.contains(session.hubID) {
            order.append(session.hubID)
        }
        if let sceneActive {
            session.setActive(sceneActive)
        }
        wireWorkspace(session)
        applyRoles()
    }

    /// Drops a session the caller has already shut down. The caller
    /// activates another hub first when this one is on screen; otherwise
    /// no hub is active afterwards (never a dangling id), and the removed
    /// session is kept as `retained` until another hub activates: views
    /// still on screen while the root turns to onboarding read it through
    /// the forwarders instead of trapping.
    func remove(_ hubID: String) {
        // A hub that is gone gets no more alerts: drop its push subscription (best effort).
        if let registrar = sessions[hubID]?.alertRegistrar {
            Task { await registrar.apply(enabled: false) }
        }
        forgetWorkspace(hubID: hubID)
        dropSession(hubID)
    }

    /// `remove` for a hub still linked (a route move whose new session could not be built): its push subscription
    /// stays, so the hub's alerts go on reaching the phone while it is unopened.
    func dropSession(_ hubID: String) {
        if activeHubID == hubID {
            retained = sessions[hubID]
            activeHubID = nil
        }
        sessions[hubID] = nil
        unopenedHubIDs.remove(hubID)
        order.removeAll { $0 == hubID }
    }

    /// Lets go of the session `remove` kept (`retained`) once nothing reads
    /// it any more: the root calls it when Welcome (or the unopened Macs)
    /// replaced the tabs, so the removed hub's replica closes then rather
    /// than at the next activation (#222).
    func releaseRetained() {
        retained = nil
    }

    /// Whether `remove` keeps a session for the forwarders (tests).
    var holdsRetainedSession: Bool { retained != nil }

    /// Follows the registry's new order (Settings → Macs): the sessions
    /// listed, in that order; a hub missing from `hubIDs` keeps its place
    /// after them.
    func reorder(_ hubIDs: [String]) {
        let known = hubIDs.filter { sessions[$0] != nil }
        order = known + order.filter { !known.contains($0) }
    }

    /// Names every session as the switcher does (`HubDisplayName`), from
    /// the registry's `rows`: the recorder says which Mac a capture is for.
    func nameHubs(_ rows: [HubRow]) {
        let names = HubDisplayName.names(for: rows)
        for (hubID, session) in sessions {
            session.hubName = names[hubID]
        }
    }

    /// Puts `hubID`'s session on screen and keeps it as the active hub. A
    /// switch to another hub resets navigation to the root (multi-hub spec
    /// §5.6): no screen of the old hub stays pushed over the new one, and
    /// `onActivate` hears of the new hub. A hub with no session here (one
    /// whose session could not be built at launch) is never put on screen.
    func activate(_ hubID: String) {
        guard let session = sessions[hubID] else {
            Self.logger.error("a hub with no session was not activated")
            return
        }
        retained = nil
        let switched = activeHubID != hubID
        if switched {
            navigation.resetStacks()
            for other in sessions.values { other.inbox.resetList() }
        }
        activeHubID = hubID
        if switched {
            onActivate?(session)
        }
        if let registry {
            do {
                try registry.setActive(hubID)
            } catch {
                Self.logger.error("active hub not saved: \(error.localizedDescription, privacy: .public)")
            }
        }
        applyRoles()
    }

    /// The session on screen polls every minute, the others less often
    /// (`SessionCadence`). Before a hub is activated every session keeps
    /// its role, so `single` never flips a running session. In a workspace
    /// the hub whose Inbox the tab reads (`inboxSession`) keeps the active
    /// pace too (AOH Task 31): `refreshWorkspace` applies the roles again
    /// after each zone read.
    func applyRoles() {
        guard activeHubID != nil else { return }
        let inboxHubID = inboxSession.hubID
        // The Inbox tab moved to another hub (the workspace's lease changed holder, codex #5): the pushed card and
        // row screens named the other hub's card ids, so its stack goes back to the root.
        if let shown = inboxHubShown, shown != inboxHubID {
            navigation.resetInbox()
        }
        inboxHubShown = inboxHubID
        for (hubID, session) in sessions {
            session.setRole(hubID == activeHubID || hubID == inboxHubID ? .active : .inactive)
        }
    }

    /// The scene phase, for every session: each pauses its safety poll
    /// while the app is not active and decides on the return whether to
    /// fetch (`HubSession.setActive`).
    /// The scene is active now (`setActive(true)` was the last word): the relay term runs only then (review M2).
    var isSceneActive: Bool { sceneActive == true }

    func setActive(_ active: Bool) {
        sceneActive = active
        if active { AppProcess.noteActivated() }
        for hubID in order {
            sessions[hubID]?.setActive(active)
        }
        // iOS may end the app any time after this.
        if !active { readingPlaces.flushAll() }
    }

    /// One fetch of every session at once; true when any succeeded.
    @discardableResult
    func refreshAll(_ trigger: FetchTrigger) async -> Bool {
        let all = Array(sessions.values)
        return await withTaskGroup(of: Bool.self) { group in
            for session in all {
                group.addTask { await session.refresh(trigger) }
            }
            var fetched = false
            for await success in group where success {
                fetched = true
            }
            return fetched
        }
    }

    /// A silent push from `scope`'s database reaches the sessions linked
    /// there (every session when the scope is unknown, the demo always),
    /// each fetching it at once (`HubSession.handlePush`). The outcome is
    /// `.newData` when any brought something, `.failed` when every one
    /// failed, else `.noData`. The other sessions only note it: a push
    /// launching the app into the background leaves them unfetched until
    /// the first activation (`HubSession.noteForeignPush`).
    func handlePush(at arrival: Date? = nil, inForeground: Bool, scope: PushOrigin?) async -> FetchOutcome {
        var reached: [HubSession] = []
        for session in sessions.values {
            if let scope, let own = session.route?.pushOrigin, own != scope {
                session.noteForeignPush()
            } else {
                reached.append(session)
            }
        }
        guard !reached.isEmpty else { return .noData }
        let outcomes = await withTaskGroup(of: FetchOutcome.self) { group in
            for session in reached {
                group.addTask { await session.handlePush(at: arrival, inForeground: inForeground) }
            }
            var outcomes: [FetchOutcome] = []
            for await outcome in group {
                outcomes.append(outcome)
            }
            return outcomes
        }
        if outcomes.contains(.newData) { return .newData }
        return outcomes.allSatisfy { $0 == .failed } ? .failed : .noData
    }

    /// Returns once every session's boot has ended.
    func waitForBoot() async {
        for session in sessions.values {
            await session.waitForBoot()
        }
    }

    // MARK: - The badge

    /// What waits for the owner across every hub that can still answer it
    /// (`WorkbenchReplicaModel.waitingCount`: open asks, pending permission
    /// requests, failed sessions to continue): the app icon's badge. A hub
    /// the Mac removed (frozen, writes off) cannot, so its rows are not
    /// counted. The Inbox tab's badge takes the same count for the hub on
    /// screen only (#1788) and adds the Inbox's waiting rows.
    var openAskTotal: Int {
        sessions.values.filter(\.writesAllowed).reduce(0) { $0 + $1.workbenchReplica.waitingCount }
    }

    /// Sets the badge to `openAskTotal` when it changed from the last known
    /// total, and observes it again for the next change. The first call
    /// (the init's, before any session reports) only seeds the total.
    private func observeBadge() {
        let total = withObservationTracking {
            openAskTotal
        } onChange: { [weak self] in
            Task { @MainActor in self?.observeBadge() }
        }
        guard let known = badgeTotal else {
            badgeTotal = total
            return
        }
        guard total != known else { return }
        badgeTotal = total
        setBadge(total)
    }

    /// The app's badge: the notification center's count.
    static func setAppBadge(_ count: Int) {
        UNUserNotificationCenter.current().setBadgeCount(count) { error in
            if let error {
                logger.error("badge not set: \(error.localizedDescription, privacy: .public)")
            }
        }
    }

    // MARK: - The active session, for the views

    /// What the forwarders below read: the active session, else the one
    /// `remove` took off screen last (`retained`, while the root turns to
    /// onboarding), else the first session (a link being made before any
    /// hub is active). Total once the environment has held a session: the
    /// last hub's removal never traps a view still reading it. Only an
    /// environment that never held one traps, and the root shows no tabs
    /// for it (onboarding reads none of these).
    var activeSession: HubSession {
        if let session = active ?? retained ?? order.first.flatMap({ sessions[$0] }) {
            return session
        }
        preconditionFailure("no hub session")
    }

    /// Settings → Diagnostics reads every hub's timings, in the registry's order (relay client Phase 4 Task 15).
    func latencySources() -> [LatencyHubSource] {
        order.compactMap { sessions[$0] }.map { session in
            let store = session.store
            let outbox = session.outbox
            return LatencyHubSource(
                samples: { try store.latencySamples(since: $0) },
                confirm: { try store.confirmSamples(since: $0) },
                wake: { try store.wakeSamples(since: $0) },
                ordered: { try await outbox.orderedActions() }
            )
        }
    }

    var store: ReplicaStore { activeSession.store }
    var outbox: ActionOutbox { activeSession.outbox }
    var reportRequests: SessionReportRequester { activeSession.reportRequests }
    var chatRequests: SessionChatRequester { activeSession.chatRequests }
    var recordConfirm: (ActionKind, Int) -> Void { activeSession.recordConfirm }
    var boardWriter: BoardWriter { activeSession.boardWriter }
    var askDrafts: AskDraftStore { activeSession.askDrafts }
    var askAnswerer: AskAnswerer { activeSession.askAnswerer }
    var sessionStarts: SessionStarter { activeSession.sessionStarts }
    var sessionInputs: SessionInputSender { activeSession.sessionInputs }
    var deviceSettings: DeviceSettings { activeSession.deviceSettings }

    /// Whether any linked Mac is shared with this phone (its alerts can be late).
    var anyHubShared: Bool {
        sessions.values.contains { if case .cloudKit(.shared)? = $0.route { true } else { false } }
    }

    /// The phone-wide "Notifications on this iPhone" switch: every hub's settings follow, and each hub's push subscription is
    /// registered or removed. While the relay is available each hub also hears it in its `device` record, sent at once
    /// inside background work: a relay route's save only queues, and an owner who flips the switch and leaves would
    /// strand it until the next wake.
    func setWorkAlerts(_ enabled: Bool, startWork: BackgroundWork.Starter? = nil) async {
        for session in sessions.values { session.deviceSettings.workAlerts = enabled }
        var endWork: (@MainActor () -> Void)?
        if case .available = relay.availability {
            endWork = (startWork ?? BackgroundWork.starter())("work-alerts-switch")
        }
        for session in sessions.values {
            await session.alertRegistrar?.apply(enabled: enabled)
            if await session.deviceSettings.sendWorkAlertsChange() {
                await session.sendNow()
            }
        }
        endWork?()
    }
    /// The latest notification permission reading, kept at app scope: a hub added later (a link made while no Mac
    /// was open) takes it in `add`, and no activation has to come again.
    private(set) var notificationStatus: UNAuthorizationStatus?

    /// The phone-wide notification permission: every hub's settings take the reading at once, before any write, so a
    /// newer reading is never overtaken by an older one still sending; each hub then writes its own `device` record
    /// (the value is read when its write runs) independently of the others, so one hung hub holds up none.
    func noteNotificationPermission(_ status: UNAuthorizationStatus) async {
        notificationStatus = status
        let owing = sessions.values.filter { $0.deviceSettings.applyNotificationPermission(status) }
        await withTaskGroup(of: Void.self) { group in
            for session in owing {
                group.addTask { @MainActor in await session.deviceSettings.sendNotificationChange() }
            }
        }
    }

    var workbenchReplica: WorkbenchReplicaModel { activeSession.workbenchReplica }
    var calendarReplica: CalendarReplicaModel { activeSession.calendarReplica }
    var usageReplica: UsageReplicaModel { activeSession.usageReplica }
    var chats: ChatsCenter { activeSession.chats }
    var inbox: InboxCenter { inboxSession.inbox }
    var watchmanSettings: WatchmanSettingsCenter { activeSession.watchmanSettings }
    var watchmanChat: WatchmanChatClient { activeSession.watchmanChat }
    var watchmanSessions: WatchmanSessionCenter { activeSession.watchmanSessions }

    var watchmanStartForms: WatchmanStartForms { activeSession.watchmanStartForms }
    /// The active hub's Settings → Notifications (`NotificationSettingsCenter`); its inputs come from
    /// `notificationSettingsInputs(now:)`.
    var notificationSettings: NotificationSettingsCenter { activeSession.notificationSettings }
    var phoneRecordings: PhoneRecordingsModel { activeSession.phoneRecordings }
    /// The held recordings the active hub's Recordings list shows: its own
    /// not yet adopted, and those waiting for a Mac the phone no longer has
    /// (no session here) — never another linked hub's, which that hub's
    /// session adopts (multi-hub spec §5.4: the list shows the active hub's
    /// recordings). With one hub this is the whole hold, as before.
    var heldRecordings: [HeldRecording] {
        let active = activeSession
        return active.heldRecordings.filter { $0.hubID == active.hubID || sessions[$0.hubID] == nil }
    }
    /// The hubs this phone links: one with a session, or one whose session
    /// could not be opened. A held recording for any other hub waits for a
    /// Mac the phone no longer has: Recordings offers Share and Delete for
    /// it, never sending it elsewhere (board #171, ask #132).
    var linkedHubIDs: Set<String> { Set(sessions.keys).union(unopenedHubIDs) }
    /// Audio a wipe could not classify (`.held/unreadable`), never sent:
    /// Recordings lists it for Share and Delete.
    var unreadableAudio: [UnreadableAudio] { activeSession.unreadableAudio }

    /// Where a held recording's audio was when the hold was last read
    /// (the hold, or its hub's folder after a crash mid-move), for Share;
    /// nil when it was gone.
    func heldAudioURL(_ recording: HeldRecording) -> URL? {
        activeSession.heldAudioURLs[recording.id]
    }

    /// Deletes a held recording whose Mac is no longer linked, its audio
    /// and its manifest entry; one for a linked hub stays (that hub's
    /// session adopts it).
    func deleteHeld(_ recording: HeldRecording) async throws {
        guard !linkedHubIDs.contains(recording.hubID), let hold = activeSession.hold else { return }
        defer { reloadHold() }
        try await HoldGate.shared.run { try hold.discard(id: recording.id) }
    }

    /// Deletes audio from `.held/unreadable` by name (and the sealed
    /// copies once none is left); the first failure stops the rest.
    func deleteUnreadable(_ names: [String]) async throws {
        guard let hold = activeSession.hold else { return }
        defer { reloadHold() }
        try await HoldGate.shared.run { try hold.deleteUnreadable(named: names) }
    }

    /// Every session reads the shared hold again, the active one too (a
    /// removed hub's session can stay on screen without being in
    /// `sessions`).
    private func reloadHold() {
        let active = activeSession
        active.reloadHeldRecordings()
        for session in sessions.values where session !== active {
            session.reloadHeldRecordings()
        }
    }
    var linkedDevice: LinkedDevice? { activeSession.linkedDevice }
    var lastSyncAt: Date? { activeSession.lastSyncAt }
    var isLooping: Bool { activeSession.isLooping }

    /// The session whose recorder owns the microphone or the recorder
    /// screen (`PhoneRecorderController.holdsMicrophoneOrScreen`: starting,
    /// capturing or paused, saving, or showing its result until closed),
    /// if any: a capturing one first, then the active hub's, then any. One
    /// microphone, so a second capture never starts beside it (multi-hub
    /// spec §5.4).
    var capturingSession: HubSession? {
        let all = order.compactMap { sessions[$0] }
        if let capturing = all.first(where: { $0.recorder.isCapturing }) { return capturing }
        if let active, active.recorder.holdsMicrophoneOrScreen { return active }
        return all.first { $0.recorder.holdsMicrophoneOrScreen }
    }

    /// The recorder on screen: the owning one (`capturingSession`),
    /// whichever hub it is for, else the active hub's. A capture started on
    /// one hub stays with it after a switch, through its save and its
    /// result until closed: its session saves it and its uploader sends it
    /// to that Mac, polling while the upload is pending (`SessionCadence`).
    var recorder: PhoneRecorderController { capturingSession?.recorder ?? activeSession.recorder }

    /// No recorder on any hub owns the microphone or the recorder screen:
    /// the Record buttons are on.
    var canStartCapture: Bool { capturingSession == nil }

    /// The Mac a running capture is for when that is not the hub on screen
    /// ("Recording for <name>" on the recorder); nil otherwise. A hub with
    /// no name yet reads "another Mac".
    var captureHubName: String? {
        guard let capturing = capturingSession, capturing.hubID != activeHubID else { return nil }
        return capturing.hubName ?? "another tower"
    }

    /// Pull to refresh: the session on screen; with none (the last hub just
    /// removed), nothing is fetched.
    @discardableResult
    func refresh(_ trigger: FetchTrigger) async -> Bool {
        guard let active else { return false }
        guard aohPair?.contains(active.hubID) == true else { return await active.refresh(trigger) }
        return await refreshWorkspaceHubs(trigger, active: active)
    }

    /// The recorder's "See recordings": closes the finished recorder and
    /// opens the Recordings list on the Apps tab, of the hub the
    /// recording is for: a capture made for another Mac puts that Mac on
    /// screen first, as its list is the one that holds it.
    func showRecordings() {
        let owner = capturingSession
        recorder.close()
        if let owner, owner.hubID != activeHubID, sessions[owner.hubID] != nil {
            activate(owner.hubID)
        }
        navigation.showRecordings()
    }

    /// The active session's queue, sent now (`HubSession.sendNow`); with
    /// no hub on screen, nothing.
    func sendNow() async {
        await active?.sendNow()
    }

    // MARK: - Building the app's environment

    /// The live app on a signed build: one session per registry row, in
    /// the registry's order, each on its own files (`factory`). A row the
    /// Mac removed (`unlinked_by_mac`) is built frozen: stopped before its
    /// boot runs (no engine, no fetch, and no device until the freeze sets
    /// it with writes off), then frozen as a live removal freezes it
    /// (`HubSession.freeze(as:)`), its replica still readable. A row whose
    /// session cannot be built (its replica or transport store will not
    /// open) is logged and gets no session: the other hubs boot, and the
    /// switcher and Settings → Macs list it with its problem and offer
    /// Forget (multi-hub spec §6.3); a row that cannot be read is unopened
    /// too. The registry's active hub goes on screen when it has a session,
    /// else the first row that has one. With none on screen and Macs still
    /// in the registry, the root shows them with Forget and Try Again
    /// (`AppRoot.showsUnopenedMacs`, #222), never Welcome: the links still
    /// exist.
    static func live(
        registry: HubRegistry,
        paths _: HubPaths,
        factory: HubSessionFactory,
        identity: DeviceIdentity,
        defaults: UserDefaults,
        relay: SharedRelaySession = .off,
        workspaceKeys: AOHWorkspaceKeys? = nil,
        setBadge: @escaping @MainActor (Int) -> Void = AppEnvironment.setAppBadge
    ) throws -> AppEnvironment {
        let env = AppEnvironment(backend: .live, defaults: defaults, registry: registry, relay: relay, setBadge: setBadge)
        if let workspaceKeys { env.aohKeys = workspaceKeys }
        let rows = try registry.rows()
        for row in rows {
            do {
                env.add(try makeSession(for: row, factory: factory, identity: identity))
            } catch {
                env.markUnopened(row.hubID, error: error)
            }
        }
        env.unopenedHubIDs.formUnion(try registry.unreadableHubIDs())
        env.nameHubs(rows)
        let saved = try registry.activeHubID
        let opened = rows.filter { env.sessions[$0.hubID] != nil }
        if let active = opened.first(where: { $0.hubID == saved }) ?? opened.first {
            env.activate(active.hubID)
        }
        return env
    }

    /// A registry hub whose session could not be built: logged, listed
    /// unopened.
    func markUnopened(_ hubID: String, error: any Error) {
        Self.logger.error("hub session not built, the hub left unopened: \(error.localizedDescription, privacy: .public)")
        unopenedHubIDs.insert(hubID)
    }

    /// One registry row's session (see `live`; `AppRoot.reopenHubs` builds
    /// an unopened one again the same way).
    static func makeSession(for row: HubRow, factory: HubSessionFactory, identity: DeviceIdentity) throws -> HubSession {
        let device = identity.linkedDevice(for: row.link)
        guard row.state == .unlinkedByMac else {
            let session = try factory.make(row, row.hubID, row.link.route, device)
            // A hub without stored link keys (made before E2E) is built
            // stopped, before its boot runs: no engine, no fetch, no send;
            // the launch's `dropUnencryptedLinks` removes it.
            if session.backend == .live, !session.startsEngine {
                session.stop()
            }
            return session
        }
        let session = try factory.make(row, row.hubID, row.link.route, nil)
        session.stop()
        Task { await session.freeze(as: device) }
        return session
    }

    /// The live app's relay: the origin from Info.plist (`RelayConfig`); with none, nothing relay-shaped is built
    /// and DeviceCheck is never asked (the dark ship of every Release build). `defaults` say whether the account was
    /// deleted or reset here, which keeps every unasked use from making a new one, and whether its wipe is owed.
    nonisolated static func liveRelay(bundle: Bundle = .main, defaults: UserDefaults = .standard) -> SharedRelaySession {
        SharedRelaySession(
            config: RelayConfig.from(bundle: bundle),
            deletedHere: { RelayAccountDeletion.wipedHere(defaults) },
            wipeOwedTo: { defaults.string(forKey: RelayAccountDeletion.wipeOwedKey) },
            parts: { try RelayParts.live(bundle: bundle) }
        )
    }

    /// The demo on an unsigned build (simulator, CI): one session over the
    /// in-memory transport with DemoSeed, its replica in Application
    /// Support. `recordingsDirectory` is for tests: nil keeps the phone's
    /// own recordings folder.
    static func demoSingle(recordingsDirectory: URL? = nil, energy: EnergyCounter? = nil) throws -> AppEnvironment {
        let files = DemoFiles(
            replicas: try applicationSupportDirectory(),
            recordings: try recordingsDirectory ?? PhoneRecorderController.defaultDirectory()
        )
        let session = try demoSession(DemoSeed.primary, files: files, defaults: .standard, energy: energy)
        return single(session, defaults: .standard)
    }

    /// The demo as the app shows it: the two demo Macs (`DemoSeed.hubs`),
    /// each its own session on its own in-memory transport and replica,
    /// the primary on screen (multi-hub spec §7). `sandbox` keeps every file
    /// of the demo (replicas, recordings, the hold) in that one directory
    /// instead of the app's own places, and `defaults` its settings: the
    /// signed build's demo (`AppRoot.tour`) never touches a linked Mac's
    /// files or choices. `subscription` is the live app's environment: the
    /// tour shows its relay, Relay account center and the account's
    /// deletion (the card and the subscription screen, #3353, #3349), so
    /// App Review reaches the purchase and the deletion without a Mac; the demo Macs stay on iCloud. `setBadge` is the app
    /// icon's badge.
    static func demo(
        recordingsDirectory: URL? = nil,
        sandbox: URL? = nil,
        defaults: UserDefaults = .standard,
        energy: EnergyCounter? = nil,
        subscription: AppEnvironment? = nil,
        setBadge: @escaping @MainActor (Int) -> Void = AppEnvironment.setAppBadge
    ) throws -> AppEnvironment {
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults, relay: subscription?.relay ?? .off, setBadge: setBadge)
        env.relayAccount = subscription?.relayAccount
        // The card's Delete Relay Account acts on the live account too (5.1.1(v)): App Review deletes the account it
        // bought in the demo, and the result reads the live entitlement. Without it the row shows (the phone holds a key) and
        // its press does nothing.
        env.relayDeletion = subscription?.relayDeletion
        env.relayEntitlement = subscription?.relayEntitlement
        let files = try sandbox.map { DemoFiles(replicas: $0, recordings: $0.appendingPathComponent("recordings", isDirectory: true)) }
            ?? DemoFiles(
                replicas: applicationSupportDirectory(),
                recordings: recordingsDirectory ?? PhoneRecorderController.defaultDirectory()
            )
        for hub in DemoSeed.hubs {
            env.add(try demoSession(hub, files: files, defaults: defaults, energy: energy))
        }
        env.activate(DemoSeed.primary.hubID)
        return env
    }

    /// Where the demo keeps its replicas and its recordings.
    private struct DemoFiles {
        let replicas: URL
        let recordings: URL
    }

    /// One demo Mac's session. The primary keeps today's replica file; the
    /// others get their own, and a recordings folder of their own.
    private static func demoSession(
        _ hub: DemoSeed.Hub, files: DemoFiles, defaults: UserDefaults, energy: EnergyCounter?
    ) throws -> HubSession {
        let base = files.recordings
        let isPrimary = hub == DemoSeed.primary
        let recordings = isPrimary ? base : base.appendingPathComponent(hub.hubID, isDirectory: true)
        let replica = isPrimary ? "replica.sqlite" : "replica-\(hub.hubID).sqlite"
        return try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: files.replicas.appendingPathComponent(replica).path,
            backend: .inMemoryDemo,
            hubID: hub.hubID,
            defaults: defaults,
            recordingsDirectory: recordings,
            hold: RecordingHold(directory: base.appendingPathComponent(".held", isDirectory: true)),
            startsActive: UIApplication.shared.applicationState == .active,
            energy: energy
        )
    }

    /// The CloudKit transport's store file.
    nonisolated static let transportStoreFileName = "cloudkit-transport.sqlite"
    /// The relay transport's store file, beside the CloudKit one (R12).
    nonisolated static let relayTransportStoreFileName = "relay-transport.sqlite"

    /// The live CloudKit transport's store, in the app's own Application
    /// Support: outside the app group, which no extension reads it from,
    /// because CKSyncEngine writes it from its own callbacks at any moment —
    /// a lock on a file in the shared container when iOS suspends the app
    /// gets it killed (0xdead10cc). A store an earlier build kept in the
    /// app group moves over once (`moveTransportStore`), on the process's
    /// first call: every later call returns the same path without moving,
    /// so no move ever runs under a store this process has opened.
    nonisolated static func liveTransportStorePath() throws -> String {
        try liveTransportStore.path()
    }

    nonisolated private static let liveTransportStore = TransportStorePathResolver {
        try moveTransportStore(from: appGroupDirectory(), to: applicationSupportDirectory())
    }

    /// Moves the transport store (`transportStoreFileName` and its SQLite
    /// `-wal`, `-shm` and `-journal` files) from `old` into `new` unless
    /// `new` already has one, and returns the path to open. The side files
    /// go first and the database last, so a database in `new` means the
    /// move is complete. A failed move puts back what it moved and keeps
    /// the old path for this launch (the next launch tries again). Stashed
    /// asset files (`transport-assets`) stay where they are: the store
    /// refers to them by absolute path, and none is a database.
    nonisolated static func moveTransportStore(from old: URL, to new: URL) -> String {
        let fileManager = FileManager.default
        let name = transportStoreFileName
        let oldMain = old.appendingPathComponent(name)
        let newMain = new.appendingPathComponent(name)
        guard fileManager.fileExists(atPath: oldMain.path) else { return newMain.path }
        guard !fileManager.fileExists(atPath: newMain.path) else {
            logger.warning("transport store in both places: the app's own copy is used")
            return newMain.path
        }
        var moved: [(from: URL, to: URL)] = []
        do {
            for suffix in ["-wal", "-shm", "-journal"] {
                let from = old.appendingPathComponent(name + suffix)
                guard fileManager.fileExists(atPath: from.path) else { continue }
                let target = new.appendingPathComponent(name + suffix)
                // A side file left in `new` by an earlier attempt belongs to
                // no database there: the old one's is the live one.
                if fileManager.fileExists(atPath: target.path) {
                    try fileManager.removeItem(at: target)
                }
                try fileManager.moveItem(at: from, to: target)
                moved.append((from, target))
            }
            try fileManager.moveItem(at: oldMain, to: newMain)
            logger.notice("transport store moved out of the app group")
            return newMain.path
        } catch {
            logger.error("transport store not moved: \(error.localizedDescription, privacy: .public)")
            for file in moved.reversed() {
                do {
                    try fileManager.moveItem(at: file.to, to: file.from)
                } catch {
                    logger.fault("transport store side file not put back: \(error.localizedDescription, privacy: .public)")
                }
            }
            return oldMain.path
        }
    }

    /// The app group container's Application Support directory. A signed
    /// build without it throws instead of falling back silently.
    nonisolated static func appGroupDirectory() throws -> URL {
        guard let group = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: appGroupID) else {
            logger.fault("app group container \(appGroupID, privacy: .public) is unavailable")
            throw AppEnvironmentError.appGroupUnavailable
        }
        return try prepareLiveDirectory(group.appendingPathComponent("Library/Application Support", isDirectory: true))
    }

    /// Creates the live directory with its class (D8) before any database in it: the replica and the transport
    /// store hold ciphertext that background hydration and the notification extension reach after the first
    /// unlock (class C); every file SQLite creates there inherits it.
    nonisolated static func prepareLiveDirectory(_ directory: URL) throws -> URL {
        try FileProtection.protectDirectory(directory)
        return directory
    }

    /// A live CloudKit transport's store at `path` (`HubPaths.transportStorePath`): its folder and its incoming
    /// asset stash (sealed files) take class C (D8) before the store opens, wherever the store lives.
    static func liveTransportStore(path: String) throws -> TransportStore {
        try FileProtection.protectDirectory(URL(fileURLWithPath: path).deletingLastPathComponent())
        let store = try TransportStore(path: path, stashFolder: transportStashFolder(forStoreFile: path))
        if let stash = store.stashDirectory {
            try FileProtection.protectDirectory(stash)
        }
        return store
    }

    /// Each route's store keeps its fetched assets in its own folder (board #1496): the CloudKit store in the folder
    /// every store used to share (`transport-assets`, so an installed phone keeps its files), the relay store in
    /// `relay-transport-assets`, which adopts its own rows' files out of the shared one at open.
    nonisolated static func transportStashFolder(forStoreFile path: String) -> String {
        URL(fileURLWithPath: path).lastPathComponent == relayTransportStoreFileName
            ? "relay-transport-assets" : TransportStore.sharedStashFolder
    }

    /// Unsigned builds keep the replica in Application Support, which an
    /// uninstall removes (spec §10).
    nonisolated static func applicationSupportDirectory() throws -> URL {
        try FileManager.default.url(
            for: .applicationSupportDirectory,
            in: .userDomainMask,
            appropriateFor: nil,
            create: true
        )
    }
}

/// Resolves a path once per instance: the first successful `path()` runs
/// `resolve` (the transport store's move), every later call returns its
/// result. A throwing resolve caches nothing.
final class TransportStorePathResolver: Sendable {
    private let resolved = OSAllocatedUnfairLock<String?>(initialState: nil)
    private let resolve: @Sendable () throws -> String

    init(_ resolve: @escaping @Sendable () throws -> String) {
        self.resolve = resolve
    }

    func path() throws -> String {
        try resolved.withLock { cached in
            if let cached { return cached }
            let path = try resolve()
            cached = path
            return path
        }
    }
}
