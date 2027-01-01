import Foundation
import Observation
import os
import UserNotifications
import WatchtowerHostedRelay
import WatchtowerSync

/// The app's root for its lifetime: one `AppEnvironment` (a session per
/// linked hub, kept for good), the hub registry, and the link flow, which
/// adds, removes and freezes hubs through it (multi-hub spec §5.7, §6). A
/// scan builds the scanned hub's session in its own directories; a link
/// adds its row and puts it on screen; an unlink removes one hub; the
/// Mac's removal freezes that hub read-only until Forget; an iCloud
/// account change removes every hub. Each session seals and opens with
/// this phone's keys for its hub (mobile E2E); the link flow keeps those
/// keys in step with the hub's keybox.
///
/// The demo (unsigned builds) keeps its one environment, linked as
/// `DemoSeed.device`, and never shows onboarding.
@MainActor
@Observable
final class AppRoot {
    /// How an unlink's `unlinked` record is waited for: it is sealed and
    /// goes through the removed hub's own transport (which holds the
    /// record's server state), and the removal waits until the sealed
    /// record has left the send queue, `sendNow()` again every `pause`;
    /// `cap` bounds the whole wait, a send that hangs included. The sealed
    /// record is kept in the registry before the wait (`PendingFarewell`,
    /// #143) and dropped once it left; still queued at the cap, it stays
    /// kept and is sent again later. The removal goes on either way.
    struct FarewellDelivery {
        /// Whether the sealed `record` still waits in `session`'s send queue.
        let isPending: @MainActor (_ session: HubSession, _ record: CloudRecord) -> Bool
        var cap: Duration = .seconds(10)
        var pause: Duration = .milliseconds(500)
        /// One push of the send queue (`HubSession.sendNow()`); tests
        /// replace it.
        var send: @MainActor (_ session: HubSession) async -> Void = { await $0.sendNow() }
        /// One more try of a kept farewell, its hub's session long gone:
        /// true once it went out. Tests replace it.
        var resend: @MainActor (_ farewell: PendingFarewell) async -> Bool = { _ in false }

        /// The live app: the send queue of the hub's own transport store
        /// (`TransportStore.isPending`). A session with no store, or a queue
        /// that cannot be read, reads as settled: the removal does not wait
        /// on what it cannot see. A kept farewell goes out by a direct save
        /// of its sealed record within `cap` (`resendDirectly`,
        /// `transports.sendDirectly`, on the farewell's own route).
        static func live(transports: TransportFactory) -> Self {
            var delivery = Self { session, record in
                guard let store = session.transportStore else { return false }
                do {
                    return try store.isPending(recordName: record.recordName, zone: record.zone)
                } catch {
                    AppRoot.logger.warning("send queue unreadable: \(error.localizedDescription, privacy: .public)")
                    return false
                }
            }
            delivery.resend = { [cap = delivery.cap] farewell in
                await AppRoot.resendDirectly(farewell, cap: cap) { farewell in
                    try await transports.sendDirectly(farewell.record, farewell.route, farewell.hubID)
                }
            }
            return delivery
        }
    }

    let env: AppEnvironment
    let linking: LinkingViewModel

    /// The APNs token's registrar; nil while the relay is off (`wireRelayPush`).
    @ObservationIgnored private(set) var relayPush: RelayPushRegistrar?
    @ObservationIgnored private let registry: HubRegistry
    @ObservationIgnored private let paths: HubPaths
    @ObservationIgnored private let factory: HubSessionFactory
    @ObservationIgnored private let identity: DeviceIdentity
    /// Where the hubs' Settings choices are kept (a removal deletes them).
    @ObservationIgnored private let defaults: UserDefaults
    /// Keeps a removal, a freeze or the account-change wipe running, and
    /// the replica usable, when it runs in the background (a push fetch
    /// found it): the hand-over reads the old replica (`BackgroundWork`).
    /// nil holds nothing (tests).
    @ObservationIgnored private let startWork: BackgroundWork.Starter?
    @ObservationIgnored private let farewellDelivery: FarewellDelivery
    /// One push of a session's send queue after `linked`'s record; tests replace it.
    @ObservationIgnored var sendLinkedQueue: @MainActor (_ session: HubSession) async -> Void = { await $0.sendNow() }
    /// The removal running per hub: a second one for the same hub waits
    /// for it and counts nothing.
    @ObservationIgnored private var removals: [String: Task<LocalWipe, Never>] = [:]
    /// The resend of a kept farewell running per hub: a scan of that hub
    /// waits for it.
    @ObservationIgnored private var resends: [String: Task<Bool, Never>] = [:]
    /// The launch's orphan pass (`launch`): a `prepare` waits for it.
    @ObservationIgnored private(set) var orphanPass: Task<Void, Never>?
    /// The whole launch (`launch`): a retry of the kept farewells waits for
    /// its account check.
    @ObservationIgnored private var launched: Task<Void, Never>?
    /// The retry of the kept farewells running (`becameActive`): one at a
    /// time.
    @ObservationIgnored private var farewellRetry: Task<Void, Never>?
    /// The link check of each hub's last fetch (`checkLink`); a test awaits
    /// it.
    @ObservationIgnored private(set) var linkChecks: [String: Task<Void, Never>] = [:]
    /// Hubs whose unreadable keybox was logged; a readable one resets it.
    @ObservationIgnored private var loggedUnreadableGrants: Set<String> = []
    /// The seq ceiling (F29) of each hub a removal took off this phone in
    /// this process: a new session for the same hub (a rescan) starts its
    /// seqs above it. A relaunch forgets it; the hub's re-link absorbs a
    /// restart (`HubSyncState.linkDevice`).
    @ObservationIgnored private var seqFloors: [String: UInt64] = [:]
    /// The hubs whose session is a Relay link's pairing session (`preparePairing`): its `prepare` after
    /// `promote_pairing` rebuilds it on the Mac's data zone, its files kept.
    @ObservationIgnored private var pairingHubs: Set<String> = []
    /// The route move running per hub (`moveSession`): a session rebuilt on its row's new route; a test awaits it.
    @ObservationIgnored private(set) var routeMoves: [String: Task<Void, Never>] = [:]
    /// The side mailbox readers' clock and wait (relay client Phase 3 Task 12).
    @ObservationIgnored private let sideMailbox: SideMailboxTiming
    /// What this launch's side mailbox readers share: refused drains (sim rule 16), mailboxes read from the start.
    @ObservationIgnored private let sideLedger = SideDrainLedger()
    /// The upgrades' clock (relay client Phase 3b Task 19): the 24 h reader wait, `retry_after_s`, the pass cadence.
    @ObservationIgnored private let upgradeClock: @MainActor () -> Date
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "AppRoot")

    /// The iOS notification permission now; tests replace it.
    @ObservationIgnored var notificationStatus: @MainActor () async -> UNAuthorizationStatus = {
        await UNUserNotificationCenter.current().notificationSettings().authorizationStatus
    }

    /// iOS's own prompt; tests replace it, so none stays on their simulator.
    @ObservationIgnored var promptForNotifications: @MainActor () async throws -> Void = {
        _ = try await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge])
    }

    /// The running permission read (a test awaits it).
    @ObservationIgnored private(set) var notificationNote: Task<Void, Never>?

    init(
        env: AppEnvironment,
        registry: HubRegistry,
        paths: HubPaths,
        factory: HubSessionFactory,
        identity: DeviceIdentity,
        defaults: UserDefaults,
        linking: LinkingViewModel,
        startWork: BackgroundWork.Starter?,
        farewellDelivery: FarewellDelivery,
        sideMailbox: SideMailboxTiming = .live,
        upgradeClock: @escaping @MainActor () -> Date = { Date() }
    ) {
        self.sideMailbox = sideMailbox
        self.upgradeClock = upgradeClock
        self.env = env
        self.registry = registry
        self.paths = paths
        self.factory = factory
        self.identity = identity
        self.defaults = defaults
        self.linking = linking
        self.startWork = startWork
        self.farewellDelivery = farewellDelivery
        for hubID in env.order {
            if let session = env.session(hubID) {
                wire(session)
            }
        }
        linking.host = self
        // A switch re-evaluates the stale notice for the hub it puts on
        // screen: the old hub's never shows over a healthy Mac.
        env.onActivate = { [weak self] session in
            guard let self, !self.isDemo else { return }
            self.linking.activated(hubID: session.hubID, heartbeat: session.heartbeat)
        }
    }

    var isDemo: Bool { env.backend == .inMemoryDemo }

    /// The tour's hand-off of a link URL to the live root (`DemoTour`); nil
    /// on every other root.
    @ObservationIgnored var forwardsLinks: (@MainActor (URL) -> Void)?

    /// Welcome and the scan instead of the tabs: a live build with no saved
    /// link, or none on screen (the last one was just removed).
    var showsOnboarding: Bool { !isDemo && (linking.links.isEmpty || env.active == nil) }

    /// With no hub on screen, the registry still holds Macs: every one left
    /// could not be opened or its row cannot be read (at launch, or after
    /// the last that opened went). The idle onboarding shows them with
    /// Forget and Try Again instead of Welcome (`UnopenedMacsView`, #222):
    /// the links still exist.
    var showsUnopenedMacs: Bool {
        showsOnboarding && !(linking.links.isEmpty && linking.unreadableHubIDs.isEmpty)
    }

    /// Try Again on the unopened Macs: each readable row with no session is
    /// built again as the launch builds it (`AppEnvironment.makeSession`);
    /// one that opens is wired and added, and with no hub on screen the
    /// first in order goes on screen. One that fails stays unopened. A row
    /// that cannot be read stays as it is (a build that reads it opens it).
    /// A reopened link made before encryption is dropped as at launch.
    func reopenHubs() async {
        let rows = linkedHubs()
        var opened = false
        for row in rows where env.session(row.hubID) == nil && env.unopenedHubIDs.contains(row.hubID) {
            do {
                let session = try AppEnvironment.makeSession(for: row, factory: factory, identity: identity)
                wire(session)
                env.add(session)
                opened = true
            } catch {
                env.markUnopened(row.hubID, error: error)
            }
        }
        guard opened else { return }
        env.nameHubs(rows)
        if env.active == nil, let first = rows.first(where: { env.session($0.hubID) != nil }) {
            env.activate(first.hubID)
        }
        await linking.dropUnencryptedLinks()
    }

    /// The app's root: the demo on an unsigned build, else every linked
    /// hub from the registry (an F1 phone's link moved into it first), then
    /// the orphans' clean-up and a link a kill interrupted. Throws
    /// `KeyStoreError.locked` before the first unlock since a restart (the
    /// boot waits for it).
    static func live() throws -> AppRoot {
        let defaults = UserDefaults.standard
        guard TransportFactory.cloudKit.isAvailable() else {
            return try demo(try AppEnvironment.demo(energy: BatteryDiagnostics.shared.counter), defaults: defaults)
        }
        // A demo tour a kill cut short (#174): its files and settings go.
        clearTourLeftovers()
        StagedImages.clearLeftovers()
        let store = LinkStore(defaults: defaults)
        let keys = try PhoneKeychain.store()
        // F14: reads the device id (works while locked), never creates it.
        let identity = try DeviceIdentity.current(keys: keys)
        LegacyDeviceID.remove(defaults: defaults)
        let group = try AppEnvironment.appGroupDirectory()
        let paths = HubPaths(
            groupDirectory: group,
            localDirectory: try AppEnvironment.applicationSupportDirectory(),
            recordingsBase: try PhoneRecorderController.defaultDirectory()
        )
        // Resolved (and an earlier build's store moved out of the group)
        // once, before the migration moves it into its hub's directory.
        let legacyTransportStorePath = try AppEnvironment.liveTransportStorePath()
        let registry = try HubRegistry(path: paths.registryPath)
        try HubBoot.migrateF1(
            store: store,
            registry: registry,
            paths: paths,
            legacyGroupDirectory: group,
            legacyTransportStorePath: legacyTransportStorePath,
            legacyRecordings: paths.recordingsBase,
            defaults: defaults,
            now: Date()
        )
        // The process's one relay session (built on first use, never while the relay is off) and the transports on it.
        let relay = AppEnvironment.liveRelay(defaults: defaults)
        let transports = TransportFactory.live(relay: relay)
        let factory = HubSessionFactory.live(paths: paths, keys: keys, transports: transports)
        let env = try AppEnvironment.live(
            registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults, relay: relay,
            workspaceKeys: AOHWorkspaceKeys(keys: keys, store: try PhoneKeychain.workspaceKeyRing())
        )
        let relayConfig = RelayConfig.from(bundle: .main)
        let productID = relayConfig.productID
        // One StoreKit read at a time, however many scans wait on it; each scan waits at most `SharedEntitlementRead.bound`.
        let entitlementRead = SharedEntitlementRead(clock: SystemLinkClock()) {
            guard let productID else { return false }
            return await StoreKitRelayStore.holdsCurrentEntitlement(productID: productID, now: Date())
        }
        let linkOps = HostedRelayLinkOps(relay: relay) { await entitlementRead() }
        env.relayEntitlement = { await entitlementRead.answer() }
        let root = AppRoot(
            env: env,
            registry: registry,
            paths: paths,
            factory: factory,
            identity: identity,
            defaults: defaults,
            linking: LinkingViewModel(access: CloudKitLinkAccess(), store: store, identity: identity, keys: keys, relay: linkOps),
            startWork: BackgroundWork.starter(),
            farewellDelivery: .live(transports: transports)
        )
        root.wireRelayAccount { relayConfig.productID.map { StoreKitRelayStore(productID: $0) } }
        root.wireRelayPush(environment: relayConfig.pushEnvironment)
        root.launch { Set([store.pending?.link.hubID].compactMap { $0 } + store.promoted.keys + store.unreadablePromotedHubIDs) }
        return root
    }

    /// A root that keeps the demo's environment, linked as
    /// `DemoSeed.device`. The demo supplies its Macs the way a live build
    /// does: an in-memory registry holds a row for each demo hub the
    /// environment has a session for, so `linking.links` drives the chip,
    /// the switcher and Settings → Macs unchanged. The demo never links or
    /// ends a link (its link flow has no transport): reorder and switching
    /// work, Unlink and Forget are not offered (`MacsView.offersRemoval`).
    static func demo(_ env: AppEnvironment, defaults: UserDefaults) throws -> AppRoot {
        let device = DemoSeed.device
        let identity = DeviceIdentity(deviceID: device.deviceID, name: device.name, model: device.model, appVersion: device.appVersion)
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("demo-hubs", isDirectory: true)
        let registry = try HubRegistry.inMemory()
        let now = Date()
        for hub in DemoSeed.hubs where env.session(hub.hubID) != nil {
            try registry.upsert(DemoSeed.link(for: hub, now: now), now: now)
            try registry.noteHeartbeat(flavor: hub.flavor.rawValue, at: now, for: hub.hubID)
        }
        env.nameHubs(try registry.rows())
        return AppRoot(
            env: env,
            registry: registry,
            paths: HubPaths(groupDirectory: base, localDirectory: base, recordingsBase: base),
            factory: HubSessionFactory { _, _, _, _ in throw CocoaError(.featureUnsupported) },
            identity: identity,
            defaults: defaults,
            linking: LinkingViewModel(
                access: CloudKitLinkAccess(), store: LinkStore(defaults: defaults), identity: identity,
                keys: InMemoryPhoneKeyStore()
            ),
            startWork: nil,
            farewellDelivery: FarewellDelivery { _, _ in false }
        )
    }

    /// Builds and starts the Relay account center and the account's deletion, only while the relay is available: with
    /// an empty origin `makeStore` is never called, so nothing touches StoreKit.
    func wireRelayAccount(makeStore: () -> (any RelaySubscriptionStore)?) {
        guard case .available = env.relay.availability, let store = makeStore() else { return }
        let targets: @MainActor () -> [any RelayLapseTarget] = { [weak env] in
            env.map { Array($0.sessions.values) } ?? []
        }
        let center = RelayAccountCenter(link: .live(env.relay), store: store, defaults: defaults, targets: targets)
        let deletion = RelayAccountDeletion(
            link: .live(env.relay), towers: RelayDeletionLinks(linking: linking, targets: targets), defaults: defaults
        )
        deletion.center = center
        center.onAccountDeleted = { [weak deletion] in await deletion?.accountWasDeleted() }
        linking.onRelayAccountDeleted = { [weak deletion] in await deletion?.accountWasDeleted() }
        env.relayAccount = center
        env.relayDeletion = deletion
        linking.followSubscription(center)
        center.start()
    }

    /// Builds the APNs token's registrar, only while the relay is available. The account center forwards its identity
    /// points and `.reachable(true)` to it.
    func wireRelayPush(environment: RelayPushEnvironment?) {
        guard case .available = env.relay.availability else { return }
        let registrar = RelayPushRegistrar.live(relay: env.relay, environment: environment)
        relayPush = registrar
        env.relayAccount?.pushRegistrar = registrar
        env.relayDeletion?.pushRegistrar = registrar
        registrar.onAccountDeleted = { [weak env] in await env?.relayDeletion?.accountWasDeleted() }
    }

    /// The launch's clean-up: links saved before encryption go first (their
    /// sessions were built stopped), so the orphan pass sees the pending link
    /// that is left (`pendingHubID`, read once they are gone); then the hub
    /// files with no row are removed inside background work (a push launch
    /// runs it too), then `resumeLink`. The pass is kept in `orphanPass`
    /// before the first await: a `prepare` for a hub (a cold launch by a
    /// link URL) waits for it, so the pass never deletes the files of the
    /// hub being linked. Returns the whole launch (a test awaits it); a
    /// retry of the kept farewells waits for it (`becameActive`).
    @discardableResult
    func launch(pendingHubID: @escaping @MainActor () -> String?) -> Task<Void, Never> {
        launch { Set([pendingHubID()].compactMap { $0 }) }
    }

    /// `launch(pendingHubID:)` keeping every hub `keeping` names: the pending link's and the confirmed Relay links'.
    @discardableResult
    func launch(keeping: @escaping @MainActor () -> Set<String>) -> Task<Void, Never> {
        showPendingFirstLoad()
        let pass = Task { [linking, registry, paths, factory, startWork] in
            await linking.dropUnencryptedLinks()
            let end = startWork?("hub-orphans")
            defer { end?() }
            do {
                try await HubBoot.removeOrphans(registry: registry, paths: paths, keepingAll: keeping(), factory: factory)
            } catch {
                Self.logger.error("orphan hub files not removed: \(error.localizedDescription, privacy: .public)")
            }
        }
        orphanPass = pass
        let whole = Task {
            await pass.value
            await resumeLink()
        }
        launched = whole
        return whole
    }

    /// The app closed during the first sync: its screen comes back before the tabs show, unless the owner had opened
    /// them (#3549). A link that finishes after that takes the screen over.
    private func showPendingFirstLoad() {
        guard let hubID = env.activeHubID, env.session(hubID)?.firstLoad?.openedEarly == false,
              let row = linkedHubs().first(where: { $0.hubID == hubID && $0.state == .linked }) else { return }
        linking.showFirstLoad(hubID: hubID, macName: row.link.macName)
    }

    /// At launch: links saved before encryption are dropped (scan again),
    /// a link a kill left waiting resumes, then the account check (the
    /// account may have changed while the app was not running).
    func resumeLink() async {
        await linking.dropUnencryptedLinks()
        await linking.resumePendingLink()
        await linking.resumePromotedLinks()
        await accountCheck()
        await resumeRelayUpgrades()
    }

    /// Every hub's pending upgrade from iCloud to the relay goes on (at launch and on the return to the foreground);
    /// a hub with none makes no relay call. Returns once each ran a pass.
    func resumeRelayUpgrades() async {
        for hubID in env.order {
            await env.session(hubID)?.relayUpgrader?.resume()
            await env.session(hubID)?.transportRequester?.resume()
        }
    }

    /// The app became active (the scene's phase; a cold launch in the
    /// foreground too): the unlink farewells an earlier removal kept are
    /// sent again (#143), after the launch's account check, inside
    /// background work. Never on a background or push launch: the
    /// background stays frugal. One retry at a time: a second activation
    /// meanwhile joins it. Returns the retry (a test awaits it).
    @discardableResult
    func becameActive() -> Task<Void, Never> {
        env.relayAccount?.foreground()
        relayPush?.foreground()
        noteNotificationPermission()
        if let farewellRetry { return farewellRetry }
        let retry = Task {
            await launched?.value
            if !isDemo {
                let endWork = startWork?("hub-farewells")
                // A pending deletion first: its relay farewells are its own, and a wipe drops what is kept.
                await env.relayDeletion?.resume()
                await linking.retryFarewells()
                // A Relay Mac's farewell first, then its slot removal; then the confirmed links go on.
                await linking.retrySlotRemovals()
                await linking.resumePromotedLinks()
                await resumeRelayUpgrades()
                await runRelayTerms()
                endWork?()
            }
            farewellRetry = nil
        }
        farewellRetry = retry
        return retry
    }

    /// Reads the iOS notification permission (each activation, the first one is the launch's) and tells every hub's
    /// settings, which send it when it changed. The demo has no Mac to tell. A read that has not finished when the next
    /// activation starts is replaced: the newer read is the one that counts.
    private func noteNotificationPermission() {
        guard !isDemo else { return }
        notificationNote?.cancel()
        notificationNote = Task { [weak self] in
            guard let self else { return }
            let status = await notificationStatus()
            guard !Task.isCancelled else { return }
            await env.noteNotificationPermission(status)
        }
    }

    /// The term of every relay-only link the relay refuses (relay client Phase 5, Task 17), in the foreground only
    /// (`becameActive`; never on a background or push launch, ask #1098): after the foreground's account pass, each hub's
    /// session checks its own (`HubSession.runTerm`), one at a time, and a link whose refusal stood on two reads at
    /// least five minutes apart ends (`LinkingViewModel.endAtTerm`). Nothing without the relay's account center. The
    /// scene is checked before each hub's step and again before an end (review M2): the retries ahead of this can take
    /// seconds, and a person who left the app meanwhile must not lose a link with no S60 on screen.
    func runRelayTerms() async {
        guard let center = env.relayAccount else { return }
        await center.passTask?.value
        for hubID in env.order {
            guard env.isSceneActive else { return }
            guard let session = env.session(hubID) else { continue }
            let ends = await session.runTerm(now: upgradeClock) { mac, holds in
                await center.termCheck(mac: mac, purchaseHolds: holds)
            }
            guard env.isSceneActive else { return }
            if ends { await linking.endAtTerm(hubID) }
        }
    }

    /// A `watchtower://link` URL from the system Camera app. The demo has no
    /// link to change: the signed build's tour hands it on (`forwardsLinks`,
    /// the tour ends and the live root links), the unsigned build drops it.
    func open(_ url: URL) async {
        guard !isDemo else {
            if let forwardsLinks {
                forwardsLinks(url)
            } else {
                Self.logger.notice("link URL ignored: the demo build has no link")
            }
            return
        }
        await linking.open(url)
    }

    // MARK: - Sessions

    /// The link flow's hooks on one hub's session: its link signals, the
    /// checks after each fetch, its heartbeat's moves, its keybox indexed (a rotation, a removal)
    /// and the unlock (the keybox's epoch keys reconciled with the Keychain,
    /// final review Phone I-1).
    private func wire(_ session: HubSession) {
        let hubID = session.hubID
        session.linkOnRow = { [weak self] in self?.followerLink(hubID: hubID) }
        session.readLinkOnRow = { [weak self] in try self?.followerLinkThrowing(hubID: hubID) }
        session.writeLinkOnRow = { [weak self] link in self?.persistRoute(link) ?? false }
        session.onLinkSignal = { [weak self] signal in self?.handle(signal, hubID: hubID) }
        session.onFetched = { [weak self, weak session] in
            self?.checkLink(hubID: hubID)
            self?.env.workspaceFetched(hubID: hubID)
            // A pending upgrade goes on at the feed's cadence while the app is active (at most every 30 s).
            if session?.isActive == true {
                session?.relayUpgrader?.resumeAfterFetch()
                session?.transportRequester?.resumeAfterFetch()
            }
        }
        session.onHeartbeatMoved = { [weak self, weak session] in self?.recheckStaleNotice(hubID: hubID, heartbeat: session?.heartbeat) }
        session.onKeyboxChanged = { [weak self] in
            guard let self, !self.isDemo else { return }
            let linking = self.linking
            Task { await linking.keyboxChanged(hubID: hubID) }
        }
        session.onKeysAvailable = { [weak self] in
            guard let self, !self.isDemo else { return }
            let linking = self.linking
            Task { await linking.reconcileKeyboxKeys(hubID: hubID) }
        }
        guard !isDemo else { return }
        // The hub's switch controls and transport marker (relay client Phase 3 Task 11), read on this session's route.
        let follower = TransportFollower(hubID: hubID, outbox: session.outbox, host: self, now: upgradeClock)
        follower.onHubOnRelayEnded = { [weak session] in session?.forgetHubOnRelay() }
        let on = session.route.map(HubSession.transportKind(of:)) ?? .cloudKit
        session.transportSignals.onControl = { control in await follower.handle(control: control, on: on) }
        session.transportSignals.onMarker = { marker in await follower.handle(marker: marker, on: on) }
        // The upgrade from iCloud to the relay (Phase 3b Task 19) and the hub's rejections of its request.
        let upgrader = RelayUpgrader(session: session, follower: follower, host: self, now: upgradeClock)
        session.attach(upgrader)
        // Relay client Phase 4 Task 5: the request toward iCloud (the owner's, the lapse's). A rejection answers the
        // request when one is open, else the upgrade.
        let requester = TransportRequester(session: session, follower: follower, host: self, now: upgradeClock)
        session.attach(requester)
        session.transportSignals.onRejection = { control in
            if requester.awaitsAnswer { return requester.rejected(control) }
            return await upgrader.rejected(control)
        }
        // The mailbox on the hub's other transport (Task 12), only for a hub with both routes.
        if session.sideReader == nil, followerLink(hubID: hubID)?.otherRoute != nil {
            let factory = factory
            session.attach(SideMailboxReader(
                session: session, follower: follower, host: self, ledger: sideLedger, timing: sideMailbox
            ) { route in try factory.makeSide(hubID, route) })
        }
    }

    /// Takes the link flow's and the follower's hooks off a session that is being closed.
    private func unwire(_ session: HubSession) {
        session.onLinkSignal = nil
        session.onFetched = nil
        session.onHeartbeatMoved = nil
        session.onKeyboxChanged = nil
        session.onKeysAvailable = nil
        session.transportSignals.onControl = nil
        session.transportSignals.onMarker = nil
        session.transportSignals.onRejection = nil
        session.relayUpgrader?.stop()
        session.transportRequester?.stop()
    }

    private func handle(_ signal: LinkSignal, hubID: String) {
        Task { [weak self] in
            switch signal {
            case .unlinked: await self?.linking.removedByMac(hubID)
            case .accountChanged: await self?.accountCheck()
            }
        }
    }

    /// The account check, inside one piece of background work: a change
    /// removes every hub, and the hand-overs read the old replicas.
    private func accountCheck() async {
        let endWork = startWork?("hub-remove")
        defer { endWork?() }
        await linking.accountChanged()
    }

    /// The heartbeat of `hubID` moved, maybe while its data still loads (#2771): the day-old notice on screen is judged
    /// again, for the hub on screen only. It never raises one: a stamp read midway may be followed by a newer one, so
    /// that waits for the fetch's end (`checkLink`), as do the Mac's Remove and the grants.
    private func recheckStaleNotice(hubID: String, heartbeat: HeartbeatPayload?) {
        guard !isDemo, env.activeHubID == hubID, let heartbeat, case .stale = linking.storedNotice else { return }
        linking.activated(hubID: hubID, heartbeat: heartbeat)
    }

    /// After each fetch of `hubID`: its heartbeat noted on its row (flavor,
    /// time), the stale check for the hub on screen, and the Mac's Remove
    /// read from this phone's grant there (#64). The grant is the one of
    /// the device id the link was made with (`LinkRecord.deviceID`), never
    /// the Keychain's current id; a link without it is judged on the
    /// heartbeat only. A hub with no `linked` row (a candidate, a frozen
    /// hub) is not judged. E2E: the grant rides in this phone's keybox
    /// (`ReplicaStore.keybox(deviceID:from:)`, opened with the device's
    /// key), whose epoch keys are reconciled with the Keychain first (final
    /// review Phone I-1); a revoked keybox (D9) reads `linked: false` here
    /// too, though `keyboxChanged` acts on it first.
    private func checkLink(hubID: String) {
        guard !isDemo, let session = env.session(hubID) else { return }
        if let heartbeat = session.heartbeat {
            do {
                try registry.noteHeartbeat(flavor: heartbeat.flavor.rawValue, at: heartbeat.updatedAt, for: hubID)
            } catch {
                Self.logger.error("heartbeat not noted: \(error.localizedDescription, privacy: .public)")
            }
        }
        guard let row = linking.links.first(where: { $0.hubID == hubID }), row.state == .linked else { return }
        let store = session.store
        let deviceID = row.link.deviceID.flatMap(UUID.init(uuidString:))
        let heartbeat: HeartbeatPayload?
        let reading: Result<Keybox?, Error>?
        do {
            // The DataZone heartbeat only, never the merged one (`ReplicaStore.heartbeat(from:store:)`, #2771, spec
            // 2026-12-09-relay-heartbeat-first-design "Phone — app"): the removal check takes a heartbeat newer than the
            // link as proof the data after linking arrived, and the mailbox's copy of the Mac's stamp proves nothing
            // about the data zone.
            (heartbeat, reading) = try store.reader.read { db in
                (
                    try SettingsSnapshot.decode(HeartbeatPayload.self, recordName: HeartbeatPayload.recordName, store: store, from: db),
                    deviceID.map { id in Result { try store.keybox(deviceID: id, from: db) } }
                )
            }
        } catch {
            Self.logger.error("heartbeat or grant read failed: \(String(describing: error), privacy: .public)")
            return
        }
        let grant = reading.map { readGrant($0, hubID: hubID) } ?? .unreadable
        let keybox: Keybox? = if case let .success(stored)? = reading { stored } else { nil }
        let isActive = env.activeHubID == hubID
        let linking = linking
        let onRelay = row.link.route.cloudKitScope != nil && session.runsOnRelay()
        linkChecks[hubID] = Task { [weak session] in
            if onRelay { await linking.hubRunsOnRelay(hubID) }
            if let keybox { await linking.reconcileKeyboxKeys(hubID: hubID, keybox: keybox) }
            // The day-old notice asks whether the Mac is alive: the merged heartbeat, as a switch's `activated` takes,
            // read now, so a stamp that came since the fetch (`recheckStaleNotice`) is not judged by an older one.
            await linking.evaluate(hubID: hubID, heartbeat: session?.heartbeat, isActive: isActive)
            switch grant {
            case .absent: await linking.evaluate(hubID: hubID, grant: nil, heartbeat: heartbeat)
            case let .decoded(value): await linking.evaluate(hubID: hubID, grant: value, heartbeat: heartbeat)
            case .unreadable: break
            }
        }
    }

    /// The linked device's stored grant as the removal check may judge it.
    private enum GrantReading {
        case absent
        case decoded(DeviceGrant)
        /// Stored but not readable (a newer Mac's format, an envelope that
        /// does not open, keys locked), or no device id to read it by: never
        /// judged — unreadable is not absent.
        case unreadable
    }

    /// The keybox read as a grant reading. An unreadable one is logged once
    /// per hub until a readable one comes, not on every fetch.
    private func readGrant(_ reading: Result<Keybox?, Error>, hubID: String) -> GrantReading {
        switch reading {
        case .success(nil):
            return .absent
        case .success(let keybox?):
            loggedUnreadableGrants.remove(hubID)
            return .decoded(keybox.grant)
        case .failure(let error):
            if loggedUnreadableGrants.insert(hubID).inserted {
                Self.logger.warning("unreadable device keybox kept, not judged: \(String(describing: error), privacy: .public)")
            }
            return .unreadable
        }
    }

    /// The hub that takes the screen when `hubID` goes: the next linked
    /// row in order, else the one before it; nil when none is left.
    private func successor(of hubID: String, in rows: [HubRow]) -> String? {
        guard let index = rows.firstIndex(where: { $0.hubID == hubID }) else { return rows.first?.hubID }
        let rest = rows.filter { $0.hubID != hubID && env.session($0.hubID) != nil }
        return rest.first { $0.sortOrder > rows[index].sortOrder }?.hubID ?? rest.last?.hubID
    }

    /// One removal of `hubID` (see `removeHub`). The row goes first, with
    /// no wait before it: a kill anywhere after leaves no row that would
    /// bring the hub back at the next launch (its files, if any are left,
    /// are an orphan the next launch hands over and deletes). An unlink's
    /// `farewell` then goes out through the session's own transport,
    /// before the session stops.
    private func performRemoval(_ hubID: String, keepRecordings: Bool, farewell: CloudRecord?) async -> LocalWipe {
        let endWork = startWork?("hub-remove")
        defer { endWork?() }
        guard HubPaths.isValidHubID(hubID) else {
            // Never a hub this app built: no path is made from it.
            Self.logger.fault("removal of an unusable hub id refused")
            return LocalWipe()
        }
        let rows: [HubRow]
        do {
            rows = try registry.rows()
            try registry.remove(hubID)
        } catch {
            Self.logger.error("hub row not removed: \(error.localizedDescription, privacy: .public)")
            return LocalWipe()
        }
        if env.activeHubID == hubID {
            if let next = successor(of: hubID, in: rows) {
                env.activate(next)
            }
        }
        var outcome = LocalWipe()
        var filesFree = true
        if let session = env.session(hubID) {
            session.onLinkSignal = nil
            session.onFetched = nil
            session.onHeartbeatMoved = nil
            session.onKeyboxChanged = nil
            session.onKeysAvailable = nil
            var farewellKept = false
            var farewellOut = false
            if let farewell {
                (farewellKept, farewellOut) = await deliver(farewell, through: session, of: rows.first { $0.hubID == hubID })
            }
            let stoppedCapture = await session.recorder.stopForWipe()
            // After the shutdown the boot (and its launch recovery) has
            // ended: the hand-over never races it.
            await session.shutDown()
            do {
                seqFloors[hubID] = max(seqFloors[hubID] ?? 0, try session.envelopeSeqCeiling())
            } catch {
                // Unreadable: a new session restarts its own ceiling (logged; the hub's re-link absorbs it).
                Self.logger.error("seq ceiling unreadable at the removal: \(error.localizedDescription, privacy: .public)")
            }
            let handover = await session.handOverRecordings(stoppedCapture: stoppedCapture, keep: keepRecordings)
            outcome = LocalWipe(
                notSent: Self.pendingActionCount(session) + handover.lost,
                stoppedRecording: handover.stoppedCaptureKept,
                problem: handover.problem,
                farewellKept: farewellKept,
                farewellOut: farewellOut
            )
            // The last read of its databases is done: closed before their
            // files go (or before the next launch's orphan pass opens them).
            session.closeDatabases()
            env.remove(hubID)
            // Audio the hold could not take may still be in the hub's
            // folder: its files stay for the next launch's orphan pass.
            filesFree = handover.problem == nil
        } else {
            // A hub whose session could not be built at launch: it leaves
            // the unopened list with its row, and nothing is deleted. Its
            // recordings were never handed over, so its files are an orphan
            // the next launch builds a session on, hands to the hold and
            // only then deletes (`HubBoot.removeOrphans`).
            if env.unopenedHubIDs.contains(hubID) {
                filesFree = false
            }
            env.remove(hubID)
        }
        linkChecks[hubID] = nil
        pairingHubs.remove(hubID)
        loggedUnreadableGrants.remove(hubID)
        DeviceSettings.removeChoices(of: hubID, defaults: defaults)
        env.boardFolds.forget(hubID: hubID)
        env.watchmanFolds.forget(hubID: hubID)
        env.readingPlaces.remove(scope: hubID)
        if filesFree {
            do {
                try paths.removeHubFiles(hubID)
            } catch {
                // The row is gone: the next launch removes them as an orphan.
                Self.logger.error("hub files not removed: \(error.localizedDescription, privacy: .public)")
            }
        } else {
            Self.logger.error("hub files kept for the next launch: recordings not handed over")
        }
        for remaining in env.sessions.values {
            remaining.reloadHeldRecordings()
        }
        env.nameHubs(linkedHubs())
        return outcome
    }

    /// Seals `record` and saves it through `session`'s own transport, keeps
    /// the sealed record for `row`'s hub in the registry (#143) before the
    /// wait, so a kill during it keeps it too, then waits until it has left
    /// the send queue (`FarewellDelivery`) and stops keeping it. Returns
    /// whether it stays kept (still queued at the cap) and whether it went
    /// out; neither when it could not be queued or kept (logged).
    private func deliver(_ record: CloudRecord, through session: HubSession, of row: HubRow?) async -> (kept: Bool, out: Bool) {
        let sealed: CloudRecord
        do {
            sealed = try await session.saveSealing(record)
        } catch {
            Self.logger.warning("unlinked record not queued: \(error.localizedDescription, privacy: .public)")
            return (false, false)
        }
        let kept = keepFarewell(sealed, of: row)
        let delivery = farewellDelivery
        let sent = await Self.waitUntilSent(
            cap: delivery.cap, pause: delivery.pause,
            send: { await delivery.send(session) },
            isPending: { delivery.isPending(session, sealed) }
        )
        if sent {
            if let kept { dropFarewell(kept) }
            return (false, true)
        }
        Self.logger.warning("unlinked record still queued when the hub went: kept to send again")
        return (kept != nil, false)
    }

    /// Pushes a send queue (`send`) until `isPending` reads false, again
    /// every `pause`. The whole wait races `cap`: when the cap wins it
    /// returns false at once, and a send still running is left to its
    /// transport's `stop()` to cancel.
    private static func waitUntilSent(
        cap: Duration,
        pause: Duration,
        send: @escaping @MainActor () async -> Void,
        isPending: @escaping @MainActor () -> Bool
    ) async -> Bool {
        let race = FirstOf()
        let sending = Task { @MainActor in
            while !Task.isCancelled {
                await send()
                guard isPending() else { break }
                do {
                    try await Task.sleep(for: pause)
                } catch {
                    break
                }
            }
            race.finish(.send)
        }
        let timer = Task { @MainActor in
            try? await Task.sleep(for: cap)
            race.finish(.cap)
        }
        let winner = await race.wait()
        sending.cancel()
        timer.cancel()
        return winner == .send
    }

    /// Keeps the sealed farewell of the removed hub (`row`, read before its
    /// removal) in the registry for a later resend (#143). nil when it
    /// could not be kept (logged): the shares are then left as usual.
    private func keepFarewell(_ sealed: CloudRecord, of row: HubRow?) -> PendingFarewell? {
        guard let row else { return nil }
        let farewell = PendingFarewell(
            hubID: row.hubID, route: row.link.route, userRecordName: row.link.userRecordName,
            record: sealed, since: Date()
        )
        do {
            try registry.savePendingFarewell(farewell)
            return farewell
        } catch {
            Self.logger.error("unsent unlinked record not kept: \(error.localizedDescription, privacy: .public)")
            return nil
        }
    }

    /// Stops keeping `farewell`, unless the registry now holds another one
    /// for its hub (a later unlink's).
    private func dropFarewell(_ farewell: PendingFarewell) {
        guard pendingFarewells().contains(where: { $0.isSame(as: farewell) }) else { return }
        dropFarewell(farewell.hubID)
    }

    /// A kept farewell sent by one direct save of its sealed record
    /// (`save`; live: `CloudKitTransport.saveDirectly`, no engine, a
    /// compare-and-swap over the server's copy, so a save cancelled at the
    /// cap that lands late never replaces a relink's record, #261): the
    /// record is already sealed, so the deleted hub keys are not needed.
    /// On a relay route the save (`HostedRelayTransport.saveDirectly`) is
    /// unconditional: the relay has no compare-and-swap over a copy read.
    /// True once the save returned; a failure, or a save still running at
    /// `cap` (cancelled), reads false (logged) and the farewell stays kept.
    static func resendDirectly(
        _ farewell: PendingFarewell,
        cap: Duration,
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) },
        save: @escaping @Sendable (PendingFarewell) async throws -> Void
    ) async -> Bool {
        let race = FirstOf()
        let saving = Task { @MainActor in
            do {
                try await save(farewell)
                race.finish(.send)
            } catch {
                logger.warning("kept unlinked record not sent: \(error.localizedDescription, privacy: .public)")
                race.finish(.failed)
            }
        }
        let timer = Task { @MainActor in
            await sleep(cap)
            race.finish(.cap)
        }
        let winner = await race.wait()
        saving.cancel()
        timer.cancel()
        if winner == .cap {
            logger.warning("kept unlinked record still sending at the cap")
        }
        return winner == .send
    }

    /// The first of two main-actor tasks to finish: the send (done or
    /// failed) or the cap. Later finishes do nothing.
    @MainActor
    private final class FirstOf {
        enum Winner { case send, failed, cap }

        private var winner: Winner?
        private var waiter: CheckedContinuation<Winner, Never>?

        func finish(_ first: Winner) {
            guard winner == nil else { return }
            winner = first
            waiter?.resume(returning: first)
            waiter = nil
        }

        func wait() async -> Winner {
            if let winner { return winner }
            return await withCheckedContinuation { waiter = $0 }
        }
    }

    /// Outbox items still waiting for the Mac: what a removal loses besides
    /// recordings it could not keep ("Not sent"). An ordered action is one
    /// while `queued` (not written) or `sent` (no final answer yet).
    static func pendingActionCount(_ session: HubSession) -> Int {
        do {
            return try session.store.pendingActions().filter {
                $0.state == .pending || $0.delivery == .queued || $0.delivery == .sent
            }.count
        } catch {
            logger.error("not-sent count failed: \(error.localizedDescription, privacy: .public)")
            return 0
        }
    }
}

// MARK: - LinkHost

extension AppRoot: LinkHost {
    var activeHubID: String? { env.activeHubID }

    func linkedHubs() -> [HubRow] {
        do {
            return try registry.rows()
        } catch {
            Self.logger.error("hub registry unreadable: \(error.localizedDescription, privacy: .public)")
            return []
        }
    }

    func unreadableHubIDs() -> [String] {
        do {
            return try registry.unreadableHubIDs()
        } catch {
            Self.logger.error("hub registry unreadable: \(error.localizedDescription, privacy: .public)")
            return []
        }
    }

    /// Settings → Macs: `hubID` moves to `index` in the registry; the saved
    /// links and the sessions' order follow it.
    func moveHub(_ hubID: String, to index: Int) {
        do {
            try registry.move(hubID, to: index)
        } catch {
            Self.logger.error("hub not moved: \(error.localizedDescription, privacy: .public)")
            return
        }
        linking.refreshLinks()
        env.reorder(linking.links.map(\.hubID))
    }

    func prepare(route: HubRoute, hubID: String, fresh: Bool) async throws -> any CloudSyncTransport {
        guard HubPaths.isValidHubID(hubID) else { throw CocoaError(.fileWriteInvalidFileName) }
        // A finished relay link: its identity exists, so the account center starts with no relaunch.
        if case .hostedRelay = route { env.relayAccount?.identityAppeared() }
        // The launch's orphan pass never deletes the files of a hub being
        // linked (a cold launch by a link URL); a removal of this hub still
        // running decides what is left; a kept farewell being sent again
        // lands before the new link's records.
        await orphanPass?.value
        _ = await removals[hubID]?.value
        _ = await resends[hubID]?.value
        let frozen = (try registry.row(hubID))?.state == .unlinkedByMac
        if let session = env.session(hubID), pairingHubs.contains(hubID), session.route == route, !fresh {
            // After `promote_pairing`: the same store goes on with the Mac's data zone and mailbox.
            await closeSession(session)
        } else if let session = env.session(hubID) {
            if session.route == route, !frozen, !fresh {
                return session.linkTransport
            }
            // Another database's zones, a hub the Mac removed, or a new
            // pairing: it starts again from empty files, its recordings held.
            let wipe = await removeHub(hubID, keepRecordings: true, farewell: nil)
            if let problem = wipe.problem {
                Self.logger.error("recordings at a rescan: \(problem, privacy: .public)")
            }
        }
        let session = try factory.make(nil, hubID, route, nil)
        return adopt(session)
    }

    /// A new session of a hub put to use: the seq floor a removal left (before anything is sealed: no await since
    /// the build, F29), the link flow's hooks, the environment.
    private func adopt(_ session: HubSession) -> any CloudSyncTransport {
        if let floor = seqFloors[session.hubID] {
            do {
                try session.raiseSeqFloor(floor)
            } catch {
                Self.logger.error("seq floor not carried: \(error.localizedDescription, privacy: .public)")
            }
        }
        wire(session)
        env.add(session)
        return session.linkTransport
    }

    /// Stops and closes a session whose files stay (a pairing session handing its store on).
    private func closeSession(_ session: HubSession) async {
        unwire(session)
        await session.shutDown()
        do {
            seqFloors[session.hubID] = max(seqFloors[session.hubID] ?? 0, try session.envelopeSeqCeiling())
        } catch {
            Self.logger.error("seq ceiling unreadable at a pairing hand-over: \(error.localizedDescription, privacy: .public)")
        }
        session.closeDatabases()
        env.remove(session.hubID)
        pairingHubs.remove(session.hubID)
    }

    func preparePairing(macDeviceID: String, slot: String, hubID: String) async throws -> any CloudSyncTransport {
        guard HubPaths.isValidHubID(hubID) else { throw CocoaError(.fileWriteInvalidFileName) }
        await orphanPass?.value
        _ = await removals[hubID]?.value
        _ = await resends[hubID]?.value
        if let session = env.session(hubID) {
            if pairingHubs.contains(hubID) {
                // A resumed wait, or another slot: the files (and a keybox already buffered) stay.
                await closeSession(session)
            } else {
                let wipe = await removeHub(hubID, keepRecordings: true, farewell: nil)
                if let problem = wipe.problem {
                    Self.logger.error("recordings at a relay pairing: \(problem, privacy: .public)")
                }
            }
        }
        let session = try factory.makePairing(hubID, macDeviceID, slot)
        pairingHubs.insert(hubID)
        return adopt(session)
    }

    func fetchKeybox(hubID: String, deviceID: String) async -> KeyboxRead {
        await fetchedKeybox(hubID: hubID, deviceID: deviceID, mailbox: false).read
    }

    func completionKeybox(hubID: String, deviceID: String) async -> (read: KeyboxRead, mailboxCovered: Bool) {
        await fetchedKeybox(hubID: hubID, deviceID: deviceID, mailbox: true)
    }

    /// One fetch that read the data zone (a pull skipped by a throttle or cut short does not count: the replica's copy
    /// would read as an absence), then the replica's keybox, and whether it read the mailbox too.
    private func fetchedKeybox(hubID: String, deviceID: String, mailbox: Bool) async -> (read: KeyboxRead, mailboxCovered: Bool) {
        guard let session = env.session(hubID) else { return (.unavailable(reason: "no session"), false) }
        let covered = await session.refreshForLink(mailbox: mailbox)
        guard covered.data else { return (.unavailable(reason: "the fetch did not read the zone"), false) }
        return (await replicaKeybox(session, deviceID: deviceID), covered.mailbox)
    }

    func serverKeybox(hubID: String, deviceID: String) async -> KeyboxRead {
        guard let session = env.session(hubID) else { return .unavailable(reason: "no session") }
        guard let id = UUID(uuidString: deviceID) else { return .unavailable(reason: "a device id that is not a UUID") }
        return await session.serverKeybox(deviceID: id)
    }

    func sendDirectly(_ record: CloudRecord, hubID: String) async -> Bool {
        guard let session = env.session(hubID) else { return false }
        return await session.sendDirectly(record)
    }

    func storedKeybox(hubID: String, deviceID: String) async -> Keybox? {
        guard let session = env.session(hubID), case .read(let keybox) = await replicaKeybox(session, deviceID: deviceID)
        else { return nil }
        return keybox
    }

    /// The replica's keybox of this phone (`HubSession.replicaKeybox`): an absence is `.read(nil)`, a copy that does
    /// not open `.opaque`, a failed read `.unavailable`.
    private func replicaKeybox(_ session: HubSession, deviceID: String) async -> KeyboxRead {
        guard let id = UUID(uuidString: deviceID) else {
            Self.logger.error("keybox read for a device id that is not a UUID")
            return .unavailable(reason: "a device id that is not a UUID")
        }
        let read = await session.replicaKeybox(deviceID: id)
        if case .unavailable(let reason) = read, reason != "cancelled" {
            Self.logger.error("keybox read failed: \(reason, privacy: .public)")
        }
        return read
    }

    func mergeKeybox(_ keys: KeyboxKeys, hubID: String, now: Date, reseal: KeyboxMergeReseal) async throws -> KeyboxMerge? {
        guard let session = env.session(hubID) else { return nil }
        return try await session.mergeKeybox(keys, now: now, reseal: reseal)
    }

    func keysMerged(hubID: String, newestEpochRaised: Bool, droppedNewestPair: Bool) async {
        await env.session(hubID)?.keysMerged(newestEpochRaised: newestEpochRaised, droppedNewestPair: droppedNewestPair)
    }

    func linked(_ record: LinkRecord, device: LinkedDevice) async throws {
        guard let session = env.session(record.hubID) else { throw CancellationError() }
        try registry.upsert(record, now: Date())
        // The new link supersedes an old unlink this hub never heard.
        dropFarewell(record.hubID)
        env.nameHubs(linkedHubs())
        let settings = session.deviceSettings
        settings.adoptUnlinkedChoices()
        settings.linkResetTheHubsCopy()
        // Before the device: from here on whatever arrives belongs to this link's first load.
        do {
            try session.beginFirstLoad(link: record.nonce)
        } catch {
            // The link goes on; the owner only sees no first-load screen.
            Self.logger.error("first load not marked: \(error.localizedDescription, privacy: .public)")
        }
        // The held recordings of this hub are in its replica before the
        // device goes on: the upload of the waiting ones starts at once.
        _ = await session.adoption?.value
        await session.setLinkedDevice(device, writesAllowed: true)
        env.activate(record.hubID)
        // The hub's switch starts on and its notifications_off false with every link, and the hello carries neither.
        // A switch that is off, or notifications already denied, is written now. The link screen waits on this
        // function, so only the saves are awaited: a dead network holds the send, not the screen.
        let wroteAlerts = settings.workAlerts ? false : await settings.sendWorkAlertsChange()
        // Skipped when the alerts write carried the permission.
        let wrotePermission = await settings.saveNotificationChange()
        if wroteAlerts || wrotePermission {
            Task { [sendLinkedQueue] in await sendLinkedQueue(session) }
        }
    }

    /// The phone's `device` record for `hubID`. While the hub's link has an upgrade to the relay
    /// (`LinkRecord.relayUpgrade`, Phase 3b Task 19) and the relay is available, it names this phone's relay id with
    /// its proof (`RelayIDProof`, R22); else it is the record of an iCloud link, byte for byte.
    func devicePayload(hubID: String, for device: LinkedDevice, linkNonce: String?, unlinked: Bool, now: Date) -> DevicePayload {
        guard let session = env.session(hubID) else {
            Self.logger.warning("device record of a hub with no session: the default choices")
            return DevicePayload(
                deviceID: device.deviceID, name: device.name, model: device.model, appVersion: device.appVersion,
                scope: device.scope, userRecordName: device.userRecordName, linkNonce: linkNonce,
                unlinked: unlinked ? true : nil, typingRequested: false, startSessions: true, permissionsRequested: false,
                updatedAt: now
            )
        }
        let payload = session.deviceSettings.devicePayload(for: device, linkNonce: linkNonce, unlinked: unlinked, now: now)
        return withRelayID(payload, hubID: hubID)
    }

    /// `payload` with this phone's relay id, its `relay_auth` key and the key's signature, while the hub's link is
    /// upgrading (or upgraded) to the relay; else `payload` as it is.
    private func withRelayID(_ payload: DevicePayload, hubID: String) -> DevicePayload {
        guard followerLink(hubID: hubID)?.relayUpgrade != nil, case .available = linking.relay.availability,
              let hub = UUID(uuidString: hubID), let device = UUID(uuidString: payload.deviceID) else { return payload }
        let claim: RelayIDClaim
        do {
            claim = try linking.relay.relayIDProof(hubID: hub, deviceID: device)
        } catch {
            Self.logger.error("device record without the relay id: no proof (\(String(describing: type(of: error)), privacy: .public))")
            return payload
        }
        return payload.withRelayID(claim.relayDeviceID, authPub: claim.authPub, sig: claim.sig)
    }

    func removeHub(_ hubID: String, keepRecordings: Bool, farewell: CloudRecord?) async -> LocalWipe {
        if let running = removals[hubID] {
            _ = await running.value
            return LocalWipe()
        }
        let task = Task { await self.performRemoval(hubID, keepRecordings: keepRecordings, farewell: farewell) }
        removals[hubID] = task
        let outcome = await task.value
        removals[hubID] = nil
        return outcome
    }

    func pendingFarewells() -> [PendingFarewell] {
        do {
            return try registry.pendingFarewells()
        } catch {
            Self.logger.error("kept farewells unreadable: \(error.localizedDescription, privacy: .public)")
            return []
        }
    }

    func resendFarewell(_ farewell: PendingFarewell) async -> Bool {
        if let running = resends[farewell.hubID] {
            return await running.value
        }
        let resend = farewellDelivery.resend
        let task = Task { await resend(farewell) }
        resends[farewell.hubID] = task
        let sent = await task.value
        resends[farewell.hubID] = nil
        if sent {
            dropFarewell(farewell)
        }
        return sent
    }

    func dropFarewell(_ hubID: String) {
        do {
            try registry.removePendingFarewell(hubID)
        } catch {
            Self.logger.error("kept farewell not dropped: \(error.localizedDescription, privacy: .public)")
        }
    }

    func keepFarewell(_ farewell: PendingFarewell) -> Bool {
        do {
            try registry.savePendingFarewell(farewell)
            return true
        } catch {
            Self.logger.error("relay farewell not kept: \(error.localizedDescription, privacy: .public)")
            return false
        }
    }

    func sealFarewell(hubID: String, route: HubRoute, record: CloudRecord) async -> CloudRecord? {
        var built: HubSession?
        let session: HubSession
        if let running = env.session(hubID) {
            session = running
        } else {
            // A confirmed link after a relaunch has no session: one on its files, stopped before its boot, seals.
            do {
                let stopped = try factory.make(nil, hubID, route, nil)
                stopped.stop()
                built = stopped
                session = stopped
            } catch {
                Self.logger.warning("farewell not sealed: \(error.localizedDescription, privacy: .public)")
                return nil
            }
        }
        let sealed: CloudRecord?
        do {
            sealed = try await session.seal(record)
        } catch {
            Self.logger.warning("farewell not sealed: \(error.localizedDescription, privacy: .public)")
            sealed = nil
        }
        // Closed before returning: the caller removes the hub's files next (a cancel), or a resume opens them.
        if let built {
            await built.shutDown()
            built.closeDatabases()
        }
        return sealed
    }

    func pendingSlotRemovals() -> [String] {
        do {
            return try registry.pendingSlotRemovals()
        } catch {
            Self.logger.error("kept slot removals unreadable: \(error.localizedDescription, privacy: .public)")
            return []
        }
    }

    func keepSlotRemoval(_ macDeviceID: String) {
        do {
            try registry.keepSlotRemoval(macDeviceID, since: Date())
        } catch {
            Self.logger.error("slot removal not kept: \(error.localizedDescription, privacy: .public)")
        }
    }

    func forgetSlotRemoval(_ macDeviceID: String) {
        do {
            try registry.removeSlotRemoval(macDeviceID)
        } catch {
            Self.logger.error("kept slot removal not dropped: \(error.localizedDescription, privacy: .public)")
        }
    }

    func hubRunsOnRelay(_ hubID: String) -> Bool {
        env.session(hubID)?.runsOnRelay() ?? false
    }

    func markRemovedByMac(_ hubID: String) async {
        let endWork = startWork?("hub-remove")
        defer { endWork?() }
        let row: HubRow?
        do {
            row = try registry.row(hubID)
            try registry.setState(.unlinkedByMac, for: hubID)
        } catch {
            Self.logger.error("hub not marked removed: \(error.localizedDescription, privacy: .public)")
            return
        }
        guard let row, let session = env.session(hubID) else { return }
        await session.freeze(as: identity.linkedDevice(for: row.link))
    }

    func setGrantMissingSince(_ date: Date?, hubID: String) {
        do {
            try registry.setGrantMissingSince(date, for: hubID)
        } catch {
            Self.logger.error("removal check's look not saved: \(error.localizedDescription, privacy: .public)")
        }
    }

    func requestNotificationPermission() async {
        do {
            try await promptForNotifications()
        } catch {
            Self.logger.warning("notification permission request failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    func openInbox() {
        env.navigation.tab = .inbox
    }

    /// A tapped work alert: the alert's hub on screen (a switch resets every stack), then its screen on the
    /// Workbench tab. A hub this phone no longer has opens nothing. The first sync's screen gives way as for Open now,
    /// without the Inbox (#3549); any other link screen stays.
    func open(_ destination: AlertDestination) {
        guard env.session(destination.hubID) != nil else {
            Self.logger.notice("alert tap for a hub with no session here")
            return
        }
        if case .linked = linking.phase {
            linking.linkedHubID.flatMap { env.session($0) }?.openFirstLoadEarly()
            linking.dismiss()
        }
        if env.activeHubID != destination.hubID {
            env.activate(destination.hubID)
        }
        env.navigation.show(destination)
    }
}

// MARK: - The upgrade from iCloud to the relay (relay client Phase 3b Task 19)

extension AppRoot: RelayUpgradeHost {
    var upgradeRelay: any RelayLinkOps { linking.relay }

    func rewriteDeviceRecord(hubID: String) async -> Bool {
        guard let session = env.session(hubID), let device = session.linkedDevice else { return false }
        let payload = devicePayload(hubID: hubID, for: device, linkNonce: nil, unlinked: false, now: upgradeClock())
        // An upgrade's first step made the relay identity (the record's proof): the account center starts with no relaunch.
        env.relayAccount?.identityAppeared()
        do {
            try await session.writeDeviceRecord(payload)
            return true
        } catch {
            Self.logger.warning("device record not rewritten: \(String(describing: type(of: error)), privacy: .public)")
            return false
        }
    }

    func mergeKeybox(_ sealed: Data, hubID: String) async -> RelayKeyboxMerge {
        guard let keybox = await env.session(hubID)?.openSwitchKeybox(sealed), keybox.keys != nil else { return .noKeys }
        return await linking.mergeSwitchKeys(keybox, hubID: hubID) ? .merged : .notStored
    }

    func makeRelaySide(hubID: String, mac: String) throws -> SideTransport {
        try factory.makeSide(hubID, .hostedRelay(macDeviceID: mac))
    }
}

// MARK: - The request toward iCloud (relay client Phase 4 Task 5)

extension AppRoot: TransportRequestHost {
    func makeOtherSide(hubID: String, route: HubRoute) throws -> SideTransport {
        try factory.makeSide(hubID, route)
    }
}

// MARK: - Following the hub's transport (relay client Phase 3 Task 11)

extension AppRoot: TransportFollowerHost {
    /// The linked row's link, nil when the hub has none; throws when the registry cannot be read.
    func followerLinkThrowing(hubID: String) throws -> LinkRecord? {
        guard let row = try registry.row(hubID), row.state == .linked else { return nil }
        return row.link
    }

    func followerLink(hubID: String) -> LinkRecord? {
        do {
            return try followerLinkThrowing(hubID: hubID)
        } catch {
            Self.logger.error("hub row unreadable for the transport follower: \(error.localizedDescription, privacy: .public)")
            return nil
        }
    }

    func newestEpoch(hubID: String) -> UInt32? {
        linking.newestEpoch(hubID: hubID)
    }

    func relayUse(for link: LinkRecord) async -> RelayUse {
        await linking.relayUse(for: link)
    }

    func iCloudAccount() async -> String? {
        await linking.currentAccount()
    }

    func openSwitchKeybox(_ sealed: Data, hubID: String) async -> Keybox? {
        await env.session(hubID)?.openSwitchKeybox(sealed)
    }

    func mergeSwitchKeys(_ keybox: Keybox, hubID: String) async -> Bool {
        await linking.mergeSwitchKeys(keybox, hubID: hubID)
    }

    func relayOffer(hubID: String) async throws -> Data? {
        try await env.session(hubID)?.relayOffer()
    }

    func clearEphemeral(hubID: String) -> Bool {
        linking.clearEphemeral(hubID: hubID)
    }

    func dropEphemeral(hubID: String) -> Bool {
        linking.dropEphemeral(hubID: hubID)
    }

    func relayKeySourceGone(hubID: String) async {
        await env.session(hubID)?.keySourceGone()
    }

    func relayKeySourceBack(hubID: String) async {
        await env.session(hubID)?.keySourceBack()
    }

    func persistRoute(_ link: LinkRecord) -> Bool {
        do {
            guard try registry.updateLink(link) else { return false }
        } catch {
            Self.logger.error("route move not saved: \(error.localizedDescription, privacy: .public)")
            return false
        }
        linking.refreshLinks()
        return true
    }

    func moveSession(hubID: String) {
        let previous = routeMoves[hubID]
        routeMoves[hubID] = Task {
            await previous?.value
            await self.performRouteMove(hubID)
        }
    }

    /// Whether `hubID`'s row may name another route than `session`'s. true when it cannot be read: a move is under way
    /// for a reason, and its wait for a hung fetch must end, or every later move of the hub waits behind it.
    private func routeDiffers(_ session: HubSession, _ hubID: String) -> Bool {
        do {
            guard let row = try registry.row(hubID), row.state == .linked else { return false }
            return session.route != row.link.route
        } catch {
            Self.logger.error("hub row unreadable before a route move: \(error.localizedDescription, privacy: .public)")
            return true
        }
    }

    /// Rebuilds `hubID`'s session on its row's route when the session runs on another: after the session's fetches
    /// ended (the feed marked and deleted the control on the old transport; a fetch that hangs on iCloud is cut off
    /// after a grace, `HubSession.endFetchesForRouteMove`), the old session stops its transport and closes its files,
    /// then a new one opens the same replica (its tokens reset there, `ReplicaStore.adoptRoute`) on the new route's own
    /// transport store, and takes its place on screen. A session whose transport was cut off is always rebuilt, even
    /// when its row went back to its route or cannot be read meanwhile: it would never fetch again. A row that cannot be
    /// read before the wait counts as another route, so the wait is bounded; one still unreadable after a cut leaves the
    /// hub unopened. One socket at a time: the old relay transport detaches before the new one attaches (carry-over 4). The old session's alert subscription call ends
    /// (or its cap passes) before the new session is built, so a queued delete or save does not overlap the new one's.
    /// The row is read again after those waits: a hub removed meanwhile is the removal's, and never comes back. A
    /// session that cannot be built leaves the hub unopened, as at launch, its alert subscription kept: it is still linked.
    private func performRouteMove(_ hubID: String) async {
        guard let old = env.session(hubID) else { return }
        var cutOff = false
        if routeDiffers(old, hubID) {
            cutOff = await old.endFetchesForRouteMove()
        } else {
            await old.waitForFetches()
        }
        do {
            guard let current = try registry.row(hubID), current.state == .linked,
                  cutOff || old.route != current.link.route else { return }
        } catch {
            Self.logger.error("hub row unreadable at a route move: \(error.localizedDescription, privacy: .public)")
            guard cutOff else { return }
        }
        guard env.session(hubID) === old else { return }
        // An upgrade's pass closes its relay transport first: the new session opens the same store.
        await old.relayUpgrader?.idle()
        unwire(old)
        await old.shutDown()
        // A fetch begun during the waits above ends before the replica closes; its transport is stopped.
        await old.waitForFetches()
        await old.alertRegistrar?.idle()
        do {
            guard let fresh = try registry.row(hubID), fresh.state == .linked, env.session(hubID) === old else { return }
            old.closeDatabases()
            // The old route's queue may still hold the last device record: the new route writes it again.
            old.deviceSettings.forgetTheLastWrite()
            let session = try AppEnvironment.makeSession(for: fresh, factory: factory, identity: identity)
            wire(session)
            env.add(session)
            env.nameHubs(linkedHubs())
        } catch {
            old.closeDatabases()
            env.dropSession(hubID)
            env.markUnopened(hubID, error: error)
        }
    }
}
