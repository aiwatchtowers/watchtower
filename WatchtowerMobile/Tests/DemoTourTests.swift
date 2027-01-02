import XCTest
@testable import WatchtowerMobile

/// The signed build's demo (#174): Welcome's Try the Demo builds a demo
/// root whose files and settings live apart from a linked Mac's, Exit Demo
/// removes them, and a new tour waits for the last one to end.
@MainActor
final class DemoTourTests: XCTestCase {
    private var directory: URL {
        get throws { try AppRoot.tourDirectory() }
    }

    private var suite: UserDefaults {
        get throws { try XCTUnwrap(UserDefaults(suiteName: AppRoot.tourDefaultsSuite)) }
    }

    /// Ends whatever tour a test left on screen, also when it failed early.
    private func managed(_ tour: DemoTour) -> DemoTour {
        addTeardownBlock { @MainActor in
            tour.exit()
            await tour.ending?.value
        }
        return tour
    }

    private func hydrated(_ root: AppRoot) async throws {
        try await poll({
            root.env.sessions.values.allSatisfy { !$0.workbenchReplica.snapshot.workbenches.isEmpty }
        }, "both demo towers hydrated")
    }

    /// The tour seeds from its own directory and suite: the live replica
    /// path and `UserDefaults.standard` stay as they were, and Exit Demo
    /// removes the tour's files and settings.
    func testTheTourKeepsItsFilesAndSettingsApartAndExitRemovesThem() async throws {
        let liveReplica = try AppEnvironment.applicationSupportDirectory().appendingPathComponent("replica.sqlite")
        let liveReplicaBefore = try? FileManager.default.attributesOfItem(atPath: liveReplica.path)[.modificationDate] as? Date
        let standardSeq = UserDefaults.standard.string(forKey: DemoSeed.hubSeqCeilingKey)

        let live = try AppRoot.demo(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults()), defaults: try makeDefaults())
        let tour = managed(DemoTour())
        await tour.start(over: live)
        let root = try XCTUnwrap(tour.root)
        XCTAssertTrue(root.isDemo)
        XCTAssertFalse(root.showsOnboarding, "the tour opens on the tabs")
        XCTAssertEqual(root.linking.links.map(\.link.macName), ["Acme Mac", "Home Mac"])
        try await hydrated(root)

        XCTAssertTrue(FileManager.default.fileExists(atPath: try directory.appendingPathComponent("replica.sqlite").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: try directory.appendingPathComponent("recordings").path))
        XCTAssertNotNil(try suite.string(forKey: DemoSeed.hubSeqCeilingKey), "the seed's seqs go to the tour's suite")
        XCTAssertEqual(UserDefaults.standard.string(forKey: DemoSeed.hubSeqCeilingKey), standardSeq, "not to the app's")
        let liveReplicaAfter = try? FileManager.default.attributesOfItem(atPath: liveReplica.path)[.modificationDate] as? Date
        XCTAssertEqual(liveReplicaAfter, liveReplicaBefore, "the app's own replica path is untouched")

        tour.exit()
        XCTAssertNil(tour.root, "Exit Demo takes the tour off screen at once")
        await tour.ending?.value

        XCTAssertFalse(FileManager.default.fileExists(atPath: try directory.path), "and removes its files")
        XCTAssertNil(try suite.string(forKey: DemoSeed.hubSeqCeilingKey), "and its settings")
    }

    /// Try the Demo right after Exit Demo waits for the old tour to end, so
    /// the old teardown never removes the new tour's files.
    func testANewTourWaitsForTheLastOneToEnd() async throws {
        let live = try AppRoot.demo(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults()), defaults: try makeDefaults())
        let tour = managed(DemoTour())
        await tour.start(over: live)
        let first = try XCTUnwrap(tour.root)
        try await hydrated(first)

        tour.exit()
        await tour.start(over: live)
        let second = try XCTUnwrap(tour.root)
        XCTAssertFalse(first === second)
        try await hydrated(second)

        XCTAssertTrue(
            FileManager.default.fileExists(atPath: try directory.appendingPathComponent("replica.sqlite").path),
            "the first tour's teardown left the second tour's replica"
        )
        XCTAssertNotNil(try suite.string(forKey: DemoSeed.hubSeqCeilingKey))
    }

    /// A link URL from the Camera during the tour ends it: the live root
    /// gets the URL.
    func testALinkURLEndsTheTour() async throws {
        let live = try AppRoot.demo(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults()), defaults: try makeDefaults())
        let tour = managed(DemoTour())
        await tour.start(over: live)
        let root = try XCTUnwrap(tour.root)

        await root.open(try XCTUnwrap(URL(string: "watchtower://link?c=demo")))

        XCTAssertNil(tour.root)
        XCTAssertNil(live.forwardsLinks, "only the tour forwards")
    }

    /// A tour that cannot start says so instead of doing nothing.
    func testATourThatCannotStartLeavesAFailure() async throws {
        let live = try AppRoot.demo(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults()), defaults: try makeDefaults())
        let tour = DemoTour { _ in throw CocoaError(.fileWriteNoPermission) }

        await tour.start(over: live)

        XCTAssertNil(tour.root)
        XCTAssertNotNil(tour.failure)
        tour.dismissFailure()
        XCTAssertNil(tour.failure)
    }

    /// The tour lends the live app's Relay account and its deletion (#3353, ask #2821; #3349): App Review has no Mac, so the card and the
    /// subscription screen are the live ones; the demo Macs stay on iCloud (a transport line, no Mac
    /// screen). Exit leaves the live center as it was.
    func testTheTourShowsTheLiveRelayCardButKeepsItsMacsOnICloud() async throws {
        let relay = RelaySpies().relay()
        guard case .available = relay.availability else { return XCTFail("the relay is on") }
        let liveEnv = AppEnvironment(backend: .live, defaults: try makeDefaults(), relay: relay)
        let center = RelayAccountCenter(
            link: RelayAccountLink(hasIdentity: { false }, account: { nil }, events: { nil }), store: FakeSubscriptionStore(),
            defaults: try makeDefaults()
        ) { [] }
        liveEnv.relayAccount = center
        let deletion = RelayAccountDeletion(
            link: RelayAccountLink(hasIdentity: { false }, account: { nil }, events: { nil }), towers: FakeDeletionTowers([]),
            defaults: try makeDefaults()
        )
        liveEnv.relayDeletion = deletion
        let entitlement: @Sendable () async -> StoreKitSubscription = { .active }
        liveEnv.relayEntitlement = entitlement
        let live = try AppRoot.demo(liveEnv, defaults: try makeDefaults())
        let tour = managed(DemoTour())

        await tour.start(over: live)
        let env = try XCTUnwrap(tour.root).env

        XCTAssertTrue(env.relayAccount === center, "the card and the subscription screen read the live account")
        XCTAssertTrue(env.relayDeletion === deletion, "the card's Delete Relay Account deletes the live account (5.1.1(v))")
        XCTAssertNotNil(env.relayEntitlement, "the deletion's result reads the live subscription")
        XCTAssertEqual(env.relay.availability, relay.availability)
        let items = env.hubListItems(try XCTUnwrap(tour.root).linking.links, now: Date())
        XCTAssertEqual(items.count, 2)
        XCTAssertTrue(items.allSatisfy { $0.transportLine != nil }, "each demo Mac shows its transport, so the card shows")
        for item in items {
            let row = try XCTUnwrap(tour.root).linking.links.first { $0.hubID == item.id }
            XCTAssertFalse(
                MacsView.opensDetail(account: env.relayAccount, availability: env.relay.availability, row: row, session: env.session(item.id)),
                "a demo Mac never opens its transport screen"
            )
        }

        tour.exit()
        await tour.ending?.value
        XCTAssertTrue(live.env.relayAccount === center, "the live app keeps its account")
        XCTAssertTrue(live.env.relayDeletion === deletion, "and its deletion")
    }

    /// A kill mid-tour leaves its files: the live launch and the next tour
    /// clear them.
    func testLeftoversOfAKilledTourAreCleared() throws {
        try FileManager.default.createDirectory(at: try directory, withIntermediateDirectories: true)
        let leftover = try directory.appendingPathComponent("leftover")
        try Data("x".utf8).write(to: leftover)
        try suite.set("1", forKey: DemoSeed.hubSeqCeilingKey)

        AppRoot.clearTourLeftovers()

        XCTAssertFalse(FileManager.default.fileExists(atPath: leftover.path))
        XCTAssertNil(try suite.string(forKey: DemoSeed.hubSeqCeilingKey))
    }

    /// Only a live build offers Add Mac: the tour's scan would reach the
    /// owner's iCloud.
    func testTheDemoOffersNoAddMac() {
        XCTAssertFalse(MacsView.offersAdd(backend: .inMemoryDemo))
        XCTAssertTrue(MacsView.offersAdd(backend: .live))
    }

    /// Mobile Inbox spec §11: every frame of mockup §§1–6, and the quiet start's two phone frames (mockup screens 8
    /// and 13), has one named shot in `ScreenshotTourTests.testTheInboxShots`.
    func testEveryInboxMockupFrameHasAShot() {
        XCTAssertEqual(InboxTourFrames.all.map(\.slug), [
            "inbox-root", "inbox-owner-folder", "inbox-waiting-swiped", "inbox-row-busy-failed", "inbox-row-detail",
            "inbox-reply-sheet", "inbox-approvals", "inbox-approve-changed", "inbox-artifact", "inbox-artifact-table",
            "inbox-card-menu", "inbox-card-unsupported", "inbox-legacy-brief", "inbox-legacy-tracks", "inbox-legacy-ideas",
            "inbox-loading", "inbox-empty", "inbox-empty-folder", "inbox-mac-away", "inbox-too-old", "inbox-policy",
            "inbox-didnt-confirm", "inbox-older-cards", "inbox-list-swiped", "inbox-list-pressed", "inbox-brief-history",
            "inbox-brief-day", "inbox-tune-sheet", "inbox-tune-scrolled-back", "inbox-watchman-scrolled-back",
            "inbox-setup-line", "inbox-fresh-start-folded", "inbox-short-brief", "inbox-short-brief-target",
            "inbox-short-brief-waiting", "inbox-short-brief-rest-open"
        ])
        XCTAssertEqual(Set(InboxTourFrames.all.map(\.slug)).count, 36, "one shot per frame")
        // Each frame builds its own screen: a path, a state or a view of its own.
        let now = Date()
        for (_, slug) in InboxTourFrames.all where slug != "inbox-root" {
            let frame = ScreenshotTourTests.inboxFrame(slug, now: now)
            let base = ScreenshotTourTests.inboxFrame("inbox-root", now: now)
            let differs = !frame.path.isEmpty || frame.alone != nil || frame.shot.inputs.capability != base.shot.inputs.capability
                || frame.shot.inputs.macAway != nil || frame.shot.center.feed != base.shot.center.feed
                || !frame.shot.revealed.isEmpty || frame.shot.center.tourRows != base.shot.center.tourRows
            XCTAssertTrue(differs, "\(slug) draws its own frame")
        }
    }
}
