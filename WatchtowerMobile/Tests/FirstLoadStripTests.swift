import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The first load behind the tabs (#3549): the strip under the Inbox's header. A hosted `InboxTabView()` over both
/// demo towers, whose loads the test sets by hand (no mark in the store, so no session rewrites them).
@MainActor
final class FirstLoadStripTests: XCTestCase {
    private let title = "Getting your data"
    private let gapTitle = "Some data is not loaded yet"

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    func testStripAfterOpenNow() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading, openedEarly: true)
        let host = stage.host()
        defer { host.close() }

        try await settle(host) { self.labels(host).contains(self.title) }

        XCTAssertEqual(values(host, title), ["62%"])
    }

    /// VoiceOver reads the percent as the strip's value; the bar inside must not say it again as an element of its own.
    func testThePercentIsReadOnce() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading, openedEarly: true)
        let host = stage.host()
        defer { host.close() }
        try await settle(host) { self.labels(host).contains(self.title) }

        XCTAssertEqual(labels(host).filter { $0.contains("percent") }, [])
    }

    /// The first-load screen says it all while it is up.
    func testNoStripWhileTheFirstLoadScreenIsUp() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading)
        stage.root.linking.showFirstLoad(hubID: stage.session.hubID, macName: "Acme Mac")
        let host = stage.host()
        defer { host.close() }
        try await settle(host) { self.labels(host).contains { $0.hasPrefix(InboxRootScreen.waitingTitle) } }
        await turnAWhile(host)

        XCTAssertFalse(labels(host).contains(title), "\(labels(host))")

        stage.root.linking.dismiss()
        try await settle(host) { self.labels(host).contains(self.title) }
    }

    /// A load that never got the screen (a scan closed over it, a replaced screen) still shows.
    func testStripForALoadNeverOpenedEarly() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading, openedEarly: false)
        XCTAssertEqual(stage.root.linking.phase, .idle)
        let host = stage.host()
        defer { host.close() }

        try await settle(host) { self.labels(host).contains(self.title) }
    }

    func testStripWithAGap() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.gap, openedEarly: true)
        let host = stage.host()
        defer { host.close() }

        try await settle(host) { self.labels(host).contains(self.gapTitle) }

        XCTAssertFalse(labels(host).contains(title))
        XCTAssertEqual(values(host, gapTitle), [])
    }

    /// With no count: the label and the moving bar, no percent.
    func testStripWithNoCount() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading, total: nil, percent: nil)
        let host = stage.host()
        defer { host.close() }

        try await settle(host) { self.labels(host).contains(self.title) }

        XCTAssertEqual(values(host, title), ["Loading"])
    }

    func testStripIsATouchTarget() {
        let strip = FirstLoadStrip(progress: load(.gap)) {}
        let size = UIHostingController(rootView: strip).sizeThatFits(in: CGSize(width: 320, height: 0))

        XCTAssertGreaterThanOrEqual(size.height, PhoneMetrics.minTouch)
    }

    /// The header above ends right at the strip: at the accessibility sizes the bar would read as its underline.
    func testOnlyTheAccessibilitySizesAddATopInset() {
        func height(_ size: DynamicTypeSize) -> CGFloat {
            let strip = FirstLoadStrip(progress: load(.loading)) {}.dynamicTypeSize(size)
            return UIHostingController(rootView: strip).sizeThatFits(in: CGSize(width: 2_000, height: 2_000)).height
        }

        XCTAssertEqual(height(.large), PhoneMetrics.minTouch)
        let text = UIHostingController(rootView: Text("Getting your data").font(TypeScale.meta).dynamicTypeSize(.accessibility5))
            .sizeThatFits(in: CGSize(width: 2_000, height: 2_000)).height
        XCTAssertEqual(
            height(.accessibility5), text + Spacing.regular + PhoneMetrics.progressBar + Spacing.regular, accuracy: 1)
    }

    func testTapReopensTheScreen() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading, openedEarly: true)
        let host = stage.host()
        defer { host.close() }
        try await settle(host) { self.labels(host).contains(self.title) }

        XCTAssertTrue(WorkbenchHostedDemo.activate(title))

        XCTAssertEqual(stage.root.linking.phase, .linked(macName: DemoSeed.primary.macName))
        XCTAssertEqual(stage.root.linking.linkedHubID, stage.session.hubID)
        try await settle(host) { !self.labels(host).contains(self.title) }
    }

    func testStripGoesAtTheEndAndAfterAnUnlink() async throws {
        let stage = try await makeStage()
        stage.session.firstLoad = load(.loading)
        let host = stage.host()
        defer { host.close() }
        try await settle(host) { self.labels(host).contains(self.title) }

        stage.session.firstLoad = nil
        try await settle(host) { !self.labels(host).contains(self.title) }

        // A pending mark no fetch of this session ends, then the Mac removes this phone.
        try stage.session.store.beginFirstLoad(link: "nonce-1")
        stage.session.firstLoadTracker = FirstLoadTracker(link: "nonce-1", markSerial: .max)
        stage.session.refreshFirstLoad()
        try await settle(host) { self.labels(host).contains(self.title) }

        await stage.session.freeze()

        try await settle(host) { !self.labels(host).contains(self.title) }
        XCTAssertNil(try stage.session.store.firstLoadMark())
    }

    func testTwoTowersEachItsOwnStrip() async throws {
        let stage = try await makeStage()
        let other = try XCTUnwrap(stage.root.env.session(DemoSeed.secondary.hubID))
        stage.session.firstLoad = load(.loading)
        other.firstLoad = load(.loading, percent: 30)
        let host = stage.host()
        defer { host.close() }
        try await settle(host) { self.values(host, self.title) == ["62%"] }

        stage.root.env.activate(other.hubID)
        try await settle(host) { self.values(host, self.title) == ["30%"] }
        other.firstLoad = nil
        try await settle(host) { !self.labels(host).contains(self.title) }

        stage.root.env.activate(stage.session.hubID)
        try await settle(host) { self.values(host, self.title) == ["62%"] }
    }

    // MARK: - Fixtures

    private struct Stage {
        let root: AppRoot
        /// The primary demo tower, on screen.
        let session: HubSession

        @MainActor
        func host() -> HostedStack {
            HostedStack(InboxTabView(), env: root.env, linking: root.linking)
        }
    }

    /// Both demo towers, the primary on screen, once its replica holds the hub's heartbeat.
    private func makeStage() async throws -> Stage {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        for hub in DemoSeed.hubs {
            let session = try HubSession(
                transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
                hubID: hub.hubID, defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()
            )
            addTeardownBlock { @MainActor in session.stop() }
            env.add(session)
        }
        env.activate(DemoSeed.primary.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await pollBounded({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return Stage(root: root, session: env.activeSession)
    }

    private func load(
        _ phase: FirstLoadPhase, total: Int? = 2_000, percent: Int? = 62, openedEarly: Bool = false
    ) -> FirstLoadProgress {
        var progress = FirstLoadProgress.sample(phase, total: total, percent: percent)
        progress.openedEarly = openedEarly
        return progress
    }

    private func labels(_ host: HostedStack) -> [String] {
        HostedStack.accessibilityLabels(in: host.window)
    }

    private func values(_ host: HostedStack, _ label: String) -> [String] {
        HostedStack.accessibilityValues(in: host.window, labelled: label)
    }

    /// Turns the run loop and yields, so SwiftUI's own tasks and the test's both run, until `condition` holds.
    private func settle(_ host: HostedStack, _ condition: () -> Bool) async throws {
        try await host.settle(condition)
    }

    /// Turns enough for whatever was started to end, for a test that nothing more happens.
    private func turnAWhile(_ host: HostedStack) async {
        for _ in 0..<20 {
            _ = host.pump { false }
            await Task.yield()
        }
    }
}
