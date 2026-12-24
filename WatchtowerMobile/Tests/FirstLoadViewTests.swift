import SwiftUI
import UIKit
import WatchtowerE2ETesting
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The first sync after linking (#3549): what `FirstLoadContent` says in each state, and how `FirstLoadView` opens and
/// closes. Hosted screens, no wall-clock wait: the one-second pause is an injected sleep on a `ManualTestClock`.
@MainActor
final class FirstLoadViewTests: XCTestCase {
    private let mac = "Acme Mac"
    private let hubID = TestHub.acme
    private let keepOpen = "Keep Watchtower open. This happens only once."

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    // MARK: - The content

    func testLoadingTexts() throws {
        let screen = try draw(progress(.loading))

        for text in ["Linked to Acme Mac", "Getting your data from the tower", "1,240 of 2,000", "62%", keepOpen, "Open now"] {
            XCTAssertTrue(screen.labels.contains(text), "\(text): \(screen.labels)")
        }
        XCTAssertEqual(rows(screen.labels), [
            "Workbenches and sessions, loaded", "Inbox, loading", "Calendar and recordings, waiting"
        ])
        XCTAssertTrue(screen.values.contains("62%"), "the bar speaks its percent: \(screen.values)")
        XCTAssertFalse(screen.labels.contains("Try again"))
    }

    func testNumbersUseTheLocalesGrouping() throws {
        let screen = try draw(progress(.loading), locale: "de_DE")

        XCTAssertTrue(screen.labels.contains("1.240 of 2.000"), "\(screen.labels)")
    }

    func testNoCountShowsNoNumbers() throws {
        let screen = try draw(progress(.loading, total: nil, percent: nil))

        assertNoNumbers(screen)
        XCTAssertEqual(rows(screen.labels).count, 3)
        XCTAssertTrue(screen.values.contains("Loading"), "the bar with no count: \(screen.values)")
    }

    func testSlowText() throws {
        let screen = try draw(progress(.slow))

        XCTAssertTrue(screen.labels.contains("Taking longer than usual. Check that Acme Mac is awake."), "\(screen.labels)")
        XCTAssertFalse(screen.labels.contains(keepOpen), "one line at a time")
        XCTAssertTrue(screen.labels.contains("Linked to Acme Mac"))
        XCTAssertTrue(screen.labels.contains("62%"))
        XCTAssertTrue(screen.labels.contains("Open now"))
    }

    func testStoppedTexts() throws {
        for (offline, title) in [(true, "No internet connection"), (false, "Couldn't load your data")] {
            let screen = try draw(progress(.stopped(offline: offline)))

            for text in [title, "Loading stopped at 62%. It will go on from here.", "1,240 of 2,000", "Try again", "Open now"] {
                XCTAssertTrue(screen.labels.contains(text), "\(text): \(screen.labels)")
            }
            XCTAssertFalse(screen.labels.contains("Linked to Acme Mac"))
            XCTAssertFalse(screen.labels.contains(keepOpen))
            XCTAssertEqual(rows(screen.labels), [
                "Workbenches and sessions, loaded", "Inbox, waiting", "Calendar and recordings, waiting"
            ], "nothing spins while nothing runs")
        }
        let taps = Taps()
        let host = try hostContent(progress(.stopped(offline: true)), taps: taps)
        defer { host.close() }
        XCTAssertTrue(host.pump { WorkbenchHostedDemo.activate("Try again") })
        XCTAssertTrue(WorkbenchHostedDemo.activate("Open now"))
        XCTAssertEqual(taps.all, ["retry", "openNow"])
    }

    func testStoppedWithNoPercent() throws {
        let screen = try draw(progress(.stopped(offline: false), total: nil, percent: nil))

        XCTAssertTrue(screen.labels.contains("Loading stopped. It will go on from here."), "\(screen.labels)")
        assertNoNumbers(screen)
        XCTAssertFalse(screen.values.contains("Loading"), "no bar moves while nothing loads")
        XCTAssertTrue(screen.labels.contains("Try again"))
        XCTAssertTrue(screen.labels.contains("Open now"))
    }

    func testGap() async throws {
        let load = progress(.gap, rows: [.done, .empty, .missing])
        let screen = try draw(load)

        for text in [
            "Linked to Acme Mac", "Almost everything is here",
            "Calendar and recordings: not loaded yet. Acme Mac will keep trying.", "Open Inbox"
        ] {
            XCTAssertTrue(screen.labels.contains(text), "\(text): \(screen.labels)")
        }
        assertNoNumbers(screen)
        XCTAssertEqual(rows(screen.labels), [
            "Workbenches and sessions, loaded", "Inbox, nothing here yet", "Calendar and recordings, not loaded yet"
        ])
        XCTAssertFalse(screen.labels.contains("Open now"))

        // The screen stays until the owner's tap.
        let stage = try makeStage(load: load)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open Inbox") }
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
        XCTAssertTrue(WorkbenchHostedDemo.activate("Open Inbox"))
        try await stage.settle(host) { stage.root.linking.phase == .idle }
        XCTAssertNil(stage.session.firstLoad, "Open Inbox ends the load")
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    func testGapOutsideTheRows() throws {
        let screen = try draw(progress(.gap, rows: [.done, .done, .done]))

        XCTAssertTrue(screen.labels.contains("Some data is not loaded yet. Acme Mac will keep trying."), "\(screen.labels)")
        XCTAssertTrue(screen.labels.contains("Open Inbox"))
    }

    func testNoInboxRowUnderPolicyOff() async throws {
        var load = progress(.loading)
        load.rows.removeAll { $0.section == .inbox }
        XCTAssertEqual(rows(try draw(load).labels), ["Workbenches and sessions, loaded", "Calendar and recordings, loading"])

        let stage = try makeStage(load: load)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }
        stage.session.firstLoad = nil
        try await stage.settle(host) { stage.root.linking.phase == .idle }
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// The largest text on the smallest phone: the content scrolls, so its last button is still there.
    func testLargestTextScrolls() throws {
        let host = try hostContent(progress(.stopped(offline: true)), taps: Taps(), size: .accessibility5)
        defer { host.close() }
        XCTAssertTrue(host.pump { Self.scrollView(in: host.window) != nil }, "the content is in a scroll view")
        XCTAssertTrue(HostedStack.accessibilityLabels(in: host.window).contains("Open now"))
    }

    // MARK: - Closing

    func testEndOpensTheInbox() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("62%") }

        stage.session.firstLoad = nil
        try await stage.settle(host) { stage.root.linking.phase == .idle }

        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
        XCTAssertFalse(stage.clock.hasSleeper(within: .seconds(60)), "no pause after a load")
    }

    /// After a restart a gap shows as loading until the launch fetch ends: the screen goes on through the change.
    func testAChangeOfPhaseKeepsTheScreen() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        stage.session.firstLoad = progress(.gap, rows: [.done, .done, .missing])
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open Inbox") }

        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
    }

    /// Open now closes the screen and keeps the load, with its flag in the mark.
    func testOpenNowKeepsTheLoad() async throws {
        let stage = try makeStage(load: progress(.loading))
        // A pending mark no fetch of this session ends.
        try stage.session.store.beginFirstLoad(link: "nonce-1")
        stage.session.firstLoadTracker = FirstLoadTracker(link: "nonce-1", markSerial: .max)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { WorkbenchHostedDemo.activate("Open now") }

        try await stage.settle(host) { stage.root.linking.phase == .idle }

        XCTAssertEqual(try stage.session.store.firstLoadMark()?.openedEarly, true)
        XCTAssertEqual(stage.session.firstLoad?.openedEarly, true, "the load goes on")
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// Also the mark that could not be written: never a stuck screen.
    func testNothingToLoadWaitsOneSecond() async throws {
        let stage = try makeStage(load: nil)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { stage.clock.hasSleeper(within: .seconds(1)) }
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
        let labels = HostedStack.accessibilityLabels(in: host.window)
        XCTAssertTrue(labels.contains("Linked to Acme Mac"), "\(labels)")
        XCTAssertFalse(labels.contains("Open now"))

        stage.clock.advance(by: .milliseconds(999))
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac), "not before the second is over")

        stage.clock.advance(by: .milliseconds(1))
        try await stage.settle(host) { stage.root.linking.phase == .idle }
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// The Mac removed this phone while the screen was open: the mark goes, and the screen with it.
    func testUnlinkClosesTheScreen() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        let session = try XCTUnwrap(root.env.session(hubID))
        await root.launch { [] }.value
        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        let host = HostedStack(FirstLoadView(macName: mac, hubID: hubID), env: root.env, linking: root.linking)
        defer { host.close() }
        try await settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        await root.markRemovedByMac(hubID)
        try await settle(host) { root.linking.phase == .idle }

        XCTAssertNil(try session.store.firstLoadMark())
    }

    /// The tower itself went away (the account check): no session is left to say that the load ended.
    func testARemovedTowerClosesTheScreen() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        stage.root.env.remove(stage.session.hubID)

        try await stage.settle(host) { stage.root.linking.phase == .idle }
    }

    // MARK: - The prompt

    func testPromptComesFirstAndOnce() async throws {
        let bench = try await LinkBench.linked(self)
        let (model, linkHost) = (bench.model, bench.host)
        XCTAssertEqual(model.phase, .linked(macName: mac))
        XCTAssertEqual(model.linkedHubID, hubID)
        XCTAssertEqual(linkHost.permissionRequests, 0, "not before the screen is there")

        let stage = try makeStage(load: progress(.loading, received: 0, percent: 0))
        let first = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        try await settle(first) { linkHost.permissionRequests == 1 }
        XCTAssertEqual(model.phase, .linked(macName: mac), "asked while the load is at 0")
        first.close()

        // The same link drawn again asks nothing.
        let second = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        try await settle(second) { HostedStack.accessibilityLabels(in: second.window).contains("Open now") }
        second.close()
        XCTAssertEqual(linkHost.permissionRequests, 1)

        // Reopened from the strip or after a restart: not asked.
        model.dismiss()
        model.showFirstLoad(hubID: hubID, macName: mac)
        let third = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        defer { third.close() }
        try await settle(third) { HostedStack.accessibilityLabels(in: third.window).contains("Open now") }
        XCTAssertEqual(model.phase, .linked(macName: mac))
        XCTAssertEqual(linkHost.permissionRequests, 1)
    }

    /// A scan of a tower already linked names its hub too, for the screen.
    func testARescanNamesItsHub() async throws {
        let bench = try await LinkBench.linked(self)
        await bench.model.finish()

        await bench.model.open(try bench.url())

        XCTAssertEqual(bench.model.phase, .linked(macName: mac))
        XCTAssertEqual(bench.model.linkedHubID, hubID)
    }

    // MARK: - Launch

    func testLaunchBringsTheScreenBack() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        XCTAssertEqual(root.linking.linkedHubID, hubID)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, false)
    }

    func testLaunchAfterOpenNowDoesNot() async throws {
        let root = try liveRoot {
            try $0.store.beginFirstLoad(link: "nonce-1")
            try $0.store.noteFirstLoadOpenedEarly(link: "nonce-1")
        }

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .idle)
        XCTAssertNotNil(root.env.session(hubID)?.firstLoad, "still pending, for the strip")
    }

    func testLaunchWithNoMarkShowsNothing() async throws {
        let root = try liveRoot { _ in }

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .idle)
    }

    /// A scan already on screen at launch (the app opened by a link) wins.
    func testAScanInProgressWinsAtLaunch() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        root.linking.startScan()

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .scanning)
        XCTAssertNil(root.linking.linkedHubID)
    }

    // MARK: - Auto-lock

    func testIdleTimer() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        let timer = stage.idleTimer
        try await stage.settle(host) { timer.isIdleTimerDisabled }

        stage.session.firstLoad = progress(.stopped(offline: true))
        try await stage.settle(host) { !timer.isIdleTimerDisabled }
        stage.session.firstLoad = progress(.slow)
        try await stage.settle(host) { timer.isIdleTimerDisabled }
        stage.session.firstLoad = progress(.gap, rows: [.done, .done, .missing])
        try await stage.settle(host) { !timer.isIdleTimerDisabled }

        stage.session.firstLoad = progress(.loading)
        try await stage.settle(host) { timer.isIdleTimerDisabled }
        stage.scene.phase = .inactive
        try await stage.settle(host) { !timer.isIdleTimerDisabled }
        stage.scene.phase = .active
        try await stage.settle(host) { timer.isIdleTimerDisabled }
        stage.scene.shown = false
        try await stage.settle(host) { !timer.isIdleTimerDisabled }
    }
}

// MARK: - Helpers

extension FirstLoadViewTests {
    /// What the content's buttons called, in order.
    @MainActor
    final class Taps {
        var all: [String] = []
    }

    final class FakeIdleTimer: IdleTimerControlling {
        var isIdleTimerDisabled = false
    }

    /// The scene around the hosted screen: its phase, and whether the screen is there.
    @MainActor
    @Observable
    final class Scene {
        var phase: ScenePhase = .active
        var shown = true
    }

    private struct SceneView: View {
        let scene: Scene
        let content: FirstLoadView

        var body: some View {
            Group {
                if scene.shown { content }
            }
            .environment(\.scenePhase, scene.phase)
        }
    }

    /// A demo root whose link screen is up for its one tower, with a load the test sets by hand: the session holds no
    /// mark, so its own look at the store changes nothing.
    @MainActor
    struct Stage {
        let root: AppRoot
        let session: HubSession
        let clock = ManualTestClock()
        let idleTimer = FakeIdleTimer()
        let scene = Scene()

        func view(hubID: String) -> FirstLoadView {
            let clock = clock
            return FirstLoadView(
                macName: "Acme Mac", hubID: hubID, sleep: { try await clock.sleep(until: clock.now.advanced(by: $0)) }, idleTimer: idleTimer
            )
        }

        func host() -> HostedStack {
            HostedStack(SceneView(scene: scene, content: view(hubID: session.hubID)), env: root.env, linking: root.linking)
        }

        func settle(_ host: HostedStack, _ condition: () -> Bool) async throws {
            try await FirstLoadViewTests.turn(host, condition)
        }
    }

    private func makeStage(load: FirstLoadProgress?) throws -> Stage {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let session = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
            hubID: DemoSeed.primary.hubID, defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(session.hubID)
        env.navigation.tab = .chats
        let root = try AppRoot.demo(env, defaults: defaults)
        root.promptForNotifications = {}
        session.firstLoad = load
        root.linking.showFirstLoad(hubID: session.hubID, macName: mac)
        return Stage(root: root, session: session)
    }

    private func settle(_ host: HostedStack, _ condition: () -> Bool) async throws {
        try await Self.turn(host, condition)
    }

    /// Turns the run loop and yields, so SwiftUI's own tasks and the test's both run, until `condition` holds.
    private static func turn(_ host: HostedStack, _ condition: () -> Bool) async throws {
        for _ in 0..<500 {
            if host.pump(until: condition) { return }
            await Task.yield()
        }
        XCTFail("condition not met: \(HostedStack.accessibilityLabels(in: host.window))")
        throw CancellationError()
    }

    private func progress(
        _ phase: FirstLoadPhase,
        received: Int = 1_240,
        total: Int? = 2_000,
        percent: Int? = 62,
        rows: [FirstLoadRowState] = [.done, .loading, .loading]
    ) -> FirstLoadProgress {
        .sample(phase, received: received, total: total, percent: percent, rows: rows)
    }

    private func hostContent(
        _ load: FirstLoadProgress?, taps: Taps, locale: String = "en_US", size: DynamicTypeSize = .large
    ) throws -> HostedStack {
        let root = try makeStage(load: nil).root
        let content = FirstLoadContent(
            macName: mac, progress: load,
            retry: { taps.all.append("retry") }, openNow: { taps.all.append("openNow") }, openInbox: { taps.all.append("openInbox") }
        )
        return HostedStack(
            content.environment(\.locale, Locale(identifier: locale)).dynamicTypeSize(size), env: root.env, linking: root.linking
        )
    }

    /// The content's accessibility labels and values.
    private func draw(_ load: FirstLoadProgress?, locale: String = "en_US") throws -> (labels: [String], values: [String]) {
        let host = try hostContent(load, taps: Taps(), locale: locale)
        defer { host.close() }
        XCTAssertTrue(host.pump { rows(HostedStack.accessibilityLabels(in: host.window)).count == load?.rows.count })
        return (HostedStack.accessibilityLabels(in: host.window), HostedStack.accessibilityValues(in: host.window))
    }

    private func rows(_ labels: [String]) -> [String] {
        labels.filter { label in FirstLoadSection.allCases.contains { label.hasPrefix($0.title + ", ") } }
    }

    private func assertNoNumbers(_ screen: (labels: [String], values: [String]), line: UInt = #line) {
        let all = screen.labels + screen.values
        XCTAssertFalse(all.contains { $0.contains("%") || $0.contains(" of ") }, "\(all)", line: line)
    }

    private static func scrollView(in view: UIView) -> UIScrollView? {
        (view as? UIScrollView) ?? view.subviews.lazy.compactMap { scrollView(in: $0) }.first
    }

    /// A live root with one linked tower; `before` runs on an earlier session over the same replica, as the run of the
    /// app before this launch.
    private func liveRoot(before: (HubSession) throws -> Void) throws -> AppRoot {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("first-load-\(UUID().uuidString)", isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let paths = HubPaths(
            groupDirectory: base.appendingPathComponent("group", isDirectory: true),
            localDirectory: base.appendingPathComponent("local", isDirectory: true),
            recordingsBase: base.appendingPathComponent("phone-recordings", isDirectory: true)
        )
        for directory in [paths.groupDirectory, paths.localDirectory, paths.recordingsBase] {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        }
        let keyStore = try TestE2E.phoneStore()
        let defaults = try makeDefaults()
        let registry = try HubRegistry(path: paths.registryPath)
        try registry.upsert(LinkRecord(
            hubID: hubID, macName: mac, scope: .private, ownerName: "_owner-acme", userRecordName: "_owner-acme",
            nonce: "nonce-1", dataShareURL: nil, relayShareURL: nil, deviceID: TestPhone.deviceID(),
            linkedAt: Date(timeIntervalSince1970: 1_800_000_000)
        ), now: Date())
        let identity = DeviceIdentity(deviceID: try keyStore.deviceID()?.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0")
        let factory = HubSessionFactory { [weak self] _, hubID, route, device in
            try paths.prepare(hubID)
            let session = try HubSession(
                transport: InMemoryCloudTransport(), replicaPath: paths.replicaPath(hubID), backend: .live, hubID: hubID,
                linkedDevice: device, keys: TestHub.keys(hubID, store: keyStore), defaults: defaults,
                recordingsDirectory: paths.recordingsDirectory(hubID), hold: RecordingHold(directory: paths.holdDirectory), route: route
            )
            self?.addTeardownBlock { @MainActor [weak session] in
                await session?.shutDown()
                session?.closeDatabases()
            }
            return session
        }
        let device = identity.linkedDevice(for: try XCTUnwrap(registry.row(hubID)).link)
        let earlier = try factory.make(nil, hubID, .cloudKit(.private), device)
        earlier.stop()
        try before(earlier)
        let env = try AppEnvironment.live(registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults) { _ in }
        let root = AppRoot(
            env: env, registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults,
            linking: LinkingViewModel(
                access: FakeLinkAccess(log: LinkEventLog()), store: LinkStore(defaults: defaults), identity: identity, keys: keyStore,
                clock: SystemLinkClock()
            ),
            startWork: nil,
            farewellDelivery: AppRoot.FarewellDelivery(isPending: { _, _ in false }, pause: .milliseconds(20))
        )
        root.promptForNotifications = {}
        return root
    }
}

extension FirstLoadProgress {
    /// The mockup's load; the screenshot tour draws it too.
    static func sample(
        _ phase: FirstLoadPhase,
        received: Int = 1_240,
        total: Int? = 2_000,
        percent: Int? = 62,
        rows: [FirstLoadRowState] = [.done, .loading, .loading]
    ) -> Self {
        Self(
            phase: phase, received: received, total: total, percent: percent,
            rows: zip(FirstLoadSection.allCases, rows).map { FirstLoadRow(section: $0, state: $1) }, openedEarly: false
        )
    }
}

extension FirstLoadContent {
    /// The screen for a picture: its buttons do nothing.
    static func sample(_ macName: String, _ progress: FirstLoadProgress = .sample(.loading)) -> Self {
        Self(macName: macName, progress: progress, retry: {}, openNow: {}, openInbox: {})
    }
}

/// A link flow with fakes that linked `TestHub.acme` over iCloud: its phase is `.linked`.
@MainActor
private struct LinkBench {
    let model: LinkingViewModel
    let host: FakeLinkHost
    private let payload: LinkPayload

    /// The same code scanned again.
    func url() throws -> URL { try payload.url() }

    static func linked(_ test: XCTestCase) async throws -> Self {
        let keyStore = try TestE2E.phoneStore()
        let clock = FakeLinkClock(now: Date(timeIntervalSince1970: 1_800_000_000))
        let log = LinkEventLog()
        let access = FakeLinkAccess(log: log)
        access.userRecordNameValue = "_owner-acme"
        let host = FakeLinkHost(log: log)
        host.keys = keyStore
        let identity = DeviceIdentity(
            deviceID: try keyStore.deviceID()?.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0"
        )
        let issued = Int64(clock.now().timeIntervalSince1970) - 10
        let payload = LinkPayload(
            v: LinkPayload.currentVersion, hubID: TestHub.acme, macName: "Acme Mac", ownerUser: "_owner-acme",
            nonce: LinkPayload.makeNonce(), iat: issued, exp: issued + LinkPayload.lifetime, dataShare: nil, relayShare: nil,
            hubSigningKey: WireBytes.base64URL(TestE2E.hubSigningKey.publicKey.rawRepresentation),
            hubAgreementKey: WireBytes.base64URL(TestE2E.hubAgreementKey.publicKey.rawRepresentation)
        )
        host.mac = { writes in
            guard writes.contains(where: { $0.linkNonce == payload.nonce }) else { return nil }
            return DeviceGrant(
                deviceID: identity.deviceID ?? "", hubID: payload.hubID, name: identity.name, scope: .private, linked: true,
                linkRefused: nil, linkedAt: clock.now(), typingAllowed: false, startSessionsAllowed: true, decidedAt: clock.now()
            )
        }
        let model = LinkingViewModel(
            access: access, store: LinkStore(defaults: try test.makeDefaults()), identity: identity, keys: keyStore, clock: clock
        )
        model.host = host
        await model.open(try payload.url())
        return Self(model: model, host: host, payload: payload)
    }
}
