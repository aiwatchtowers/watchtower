import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Which rows Home's "Not set up" card has (module surfaces spec, "Which
/// rows Home shows").
@MainActor
final class HomeModuleRowsTests: XCTestCase {
    private static let allSwitches: Set<String> = [
        "slack-digests", "stream-digests", "tracks", "people-cards", "memory", "briefing", "day-plan", "ideas"
    ]
    private static let everySource = "Slack, mail, a calendar or a tracker. Most modules read them."

    private var paths: [String] = []

    override func tearDown() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        super.tearDown()
    }

    /// A store that has read everything; `used` modules are set up.
    private func ready(
        off: Set<String> = allSwitches,
        used: Set<ModuleID> = [],
        removed: Set<ModuleID> = [],
        _ change: (ModuleWorld) -> Void = { _ in }
    ) async throws -> (ModuleStateStore, ModuleWorld) {
        let world = ModuleWorld(FeaturesCLI(off: off))
        change(world)
        await world.manager.load()
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        try await pool.write { db in
            for id in removed { _ = try ModuleStateQueries.remove(db, id, at: 50) }
        }
        let store = world.store(pool)
        await store.outputsChanged(used)
        return (store, world)
    }

    private func rows(
        _ store: ModuleStateStore,
        _ world: ModuleWorld,
        zone: GettingReadyZone = .hidden,
        hasWorkbench: Bool = false,
        showsWatchman: Bool = false
    ) -> HomeModuleRows? {
        HomeModuleRows.make(
            notSetUp: store.notSetUp, nextStep: store.tryModule, gettingReady: zone,
            asksForAI: HomeBackgroundAICard.make(world.ai)?.actionTitle != nil, hasWorkbench: hasWorkbench,
            showsWatchman: showsWatchman, connected: world.connected, policy: world.policy)
    }

    private func ids(_ rows: HomeModuleRows?, isUnfolded: Bool = false) -> [ModuleID] {
        rows?.shown(isUnfolded: isUnfolded).map(\.id) ?? []
    }

    private static func card(_ feature: ReadinessFeature, _ readiness: Readiness = .preparing(detail: nil)) -> GettingReadyCard {
        GettingReadyCard(feature: feature, copy: FeatureCardCopy(title: "", whatItIs: ""), readiness: readiness)
    }

    private static func asking(_ source: ReadinessSource, for features: [ReadinessFeature]) -> GettingReadySourceRow {
        GettingReadySourceRow(source: source, features: features)
    }

    // MARK: - The spec's table

    func testHomeRowsByState() async throws {
        // Nothing set up, no goals.
        let (fresh, freshWorld) = try await ready()
        let first = try XCTUnwrap(rows(fresh, freshWorld))
        XCTAssertEqual(first.connect, Self.everySource)
        XCTAssertEqual(ids(first), [.workbench])
        XCTAssertEqual(first.more, 11)

        // Goals chosen, sources skipped: screen 5, with People off.
        let (goals, goalsWorld) = try await ready(off: Self.allSwitches.subtracting(["slack-digests"]))
        let zone = GettingReadyZone.shown(cards: [], sourceRows: [
            Self.asking(.slack, for: [.slackSync, .digests]), Self.asking(.calendar, for: [.calendar])
        ])
        let asked = try XCTUnwrap(rows(goals, goalsWorld, zone: zone))
        XCTAssertNil(asked.connect)
        XCTAssertEqual(ids(asked), [.workbench, .people])
        XCTAssertEqual(asked.more, 6)

        // A workbench, no source.
        let (bench, benchWorld) = try await ready(used: [.workbench])
        let offered = try XCTUnwrap(rows(bench, benchWorld, hasWorkbench: true))
        XCTAssertEqual(offered.connect, Self.everySource)
        XCTAssertEqual(ids(offered), [.watchman])
        XCTAssertEqual(offered.more, 10)

        // No workbench, Workbench removed.
        let (gone, goneWorld) = try await ready(removed: [.workbench])
        XCTAssertNotNil(rows(gone, goneWorld)?.connect)
        XCTAssertEqual(ids(rows(gone, goneWorld)), [.meetings])

        // Sources connected, some modules unused.
        let (some, someWorld) = try await ready(used: Set(ModuleID.allCases).subtracting([.memory, .tracks, .ideaFinder])) {
            $0.connected = .all
        }
        let unused = try XCTUnwrap(rows(some, someWorld, hasWorkbench: true))
        XCTAssertNil(unused.connect)
        XCTAssertEqual(ids(unused), [.memory, .tracks])
        XCTAssertEqual(unused.more, 1)

        // Everything used or removed.
        let (done, doneWorld) = try await ready(
            used: Set(ModuleID.allCases).subtracting([.memory]), removed: [.memory])
        XCTAssertNil(rows(done, doneWorld, hasWorkbench: true))
    }

    // MARK: - Nothing is asked for twice (D122, C121)

    func testRowsLeaveOutWhatGettingReadyNames() async throws {
        let (store, world) = try await ready { $0.connected = .init(slack: true) }
        let named: [ReadinessFeature: Set<ModuleID>] = [
            .digests: [.digests], .streamDigests: [.digests], .tracks: [.tracks, .trackMyThreads], .peopleCards: [.people],
            .briefing: [.morningBrief], .dayPlan: [.morningBrief], .ideas: [.ideaFinder], .memory: [.memory],
            .calendar: [.meetings], .slackSync: [.statistics], .inbox: [], .knowledgeIndex: [], .jira: [], .linear: []
        ]
        let all = Set(ids(rows(store, world), isUnfolded: true))
        for feature in ReadinessFeature.allCases {
            let expected = all.subtracting(try XCTUnwrap(named[feature]))
            let card = GettingReadyZone.shown(cards: [Self.card(feature)], sourceRows: [])
            XCTAssertEqual(Set(ids(rows(store, world, zone: card), isUnfolded: true)), expected, "\(feature)")
            let row = GettingReadyZone.shown(cards: [], sourceRows: [
                GettingReadySourceRow(source: .fullSlack, features: [feature], offersConnect: false)
            ])
            XCTAssertEqual(Set(ids(rows(store, world, zone: row), isUnfolded: true)), expected, "\(feature)")
        }
        XCTAssertEqual(Set(ids(rows(store, world, zone: .allReady), isUnfolded: true)), all)
    }

    /// A module whose next step is a source Getting ready asks for waits with it.
    func testRowsLeaveOutTheSourceGettingReadyAsksFor() async throws {
        let (store, world) = try await ready(off: ["people-cards"])
        let calendar = GettingReadyZone.shown(cards: [], sourceRows: [Self.asking(.calendar, for: [])])
        let left = ids(rows(store, world, zone: calendar), isUnfolded: true)
        XCTAssertFalse(left.contains(.meetings), "needs a calendar")
        XCTAssertFalse(left.contains(.catchUp), "any source would do, a calendar too")
        XCTAssertTrue(left.contains(.statistics), "needs Slack")
        XCTAssertTrue(left.contains(.people), "its next step is its switch")
        XCTAssertNotNil(rows(store, world, zone: .hidden)?.connect, "hidden: it asks for nothing")
        XCTAssertTrue(ids(rows(store, world), isUnfolded: true).contains(.meetings))

        world.connected = .init(jira: true)
        world.boards = false
        let boards = GettingReadyZone.shown(cards: [Self.card(.jira, .needsSource(.jiraBoards))], sourceRows: [])
        XCTAssertEqual(store.tryModule(.catchUp), .chooseJiraBoards)
        XCTAssertFalse(ids(rows(store, world, zone: boards), isUnfolded: true).contains(.catchUp))
    }

    func testRowsLeaveOutWhatTheConsentCardAsks() async throws {
        let (store, world) = try await ready(off: ["people-cards"], used: [.workbench]) {
            $0.connected = .init(slack: true)
            $0.ai = BackgroundAIConsent.resolve(answer: "paused", policy: nil)
        }
        XCTAssertEqual(store.tryModule(.memory), .allowBackgroundAI)
        let left = ids(rows(store, world, hasWorkbench: true), isUnfolded: true)
        XCTAssertFalse(left.contains(.memory))
        XCTAssertTrue(left.contains(.people), "its switch comes first")
        XCTAssertTrue(left.contains(.meetings))
    }

    // MARK: - Connect (D121, C122)

    func testConnectRow() async throws {
        let (store, world) = try await ready()
        for one in [
            ConnectedSources(slack: true), .init(mail: true), .init(calendar: true), .init(jira: true), .init(linear: true)
        ] {
            world.connected = one
            XCTAssertNil(rows(store, world)?.connect, "\(one)")
        }
        world.connected = .init(slackLive: true)
        XCTAssertEqual(rows(store, world)?.connect, Self.everySource, "Slack Live alone is no source")

        world.connected = .none
        let sentences: [([String], String?)] = [
            (["imap"], "Mail. Most modules read it."),
            (["caldav", "linear"], "A calendar or a tracker. Most modules read them."),
            (["google", "jira"], "Mail, a calendar or a tracker. Most modules read them."),
            ([], nil)
        ]
        for (allowed, sentence) in sentences {
            var policy = ManagedPolicy()
            policy.allowedSources = allowed
            world.policy = policy
            XCTAssertEqual(rows(store, world)?.connect, sentence, "\(allowed)")
        }

        // No module left on the list reads a source.
        let (few, fewWorld) = try await ready(used: Set(ModuleID.allCases).subtracting([.workbench, .ideaFinder]))
        XCTAssertNil(rows(few, fewWorld)?.connect)
        XCTAssertEqual(ids(rows(few, fewWorld)), [.workbench, .ideaFinder])

        // A Live-only row without its button asks for nothing.
        let mute = GettingReadyZone.shown(cards: [], sourceRows: [
            GettingReadySourceRow(source: .fullSlack, features: [.digests], offersConnect: false)
        ])
        world.policy = .none
        XCTAssertNotNil(rows(store, world, zone: mute)?.connect)
        let asking = GettingReadyZone.shown(cards: [Self.card(.briefing, .needsSource(.ownerIdentity))], sourceRows: [])
        XCTAssertNil(rows(store, world, zone: asking)?.connect)
    }

    // MARK: - Watchman

    func testWatchmanWaitsForAWorkbench() async throws {
        let (none, noneWorld) = try await ready()
        XCTAssertFalse(ids(rows(none, noneWorld)).contains(.watchman))
        XCTAssertEqual(ids(rows(none, noneWorld), isUnfolded: true).last, .watchman)

        let (removed, removedWorld) = try await ready(removed: [.workbench])
        XCTAssertFalse(ids(rows(removed, removedWorld)).contains(.watchman))

        // The last workbench was deleted: Workbench stays set up. One place stays empty.
        let used = Set(ModuleID.allCases).subtracting([.watchman, .memory])
        let (deleted, deletedWorld) = try await ready(used: used) { $0.connected = .all }
        let left = try XCTUnwrap(rows(deleted, deletedWorld))
        XCTAssertEqual(ids(left), [.memory])
        XCTAssertEqual(left.more, 1)

        let (alone, aloneWorld) = try await ready(used: Set(ModuleID.allCases).subtracting([.watchman]))
        XCTAssertNil(rows(alone, aloneWorld), "nothing else is left")
        XCTAssertEqual(ids(rows(alone, aloneWorld, hasWorkbench: true)), [.watchman])
    }

    /// Its own block and its row are never on the page together (C123).
    func testWatchmanHasOnePlace() async throws {
        let (store, world) = try await ready(used: [.workbench])
        XCTAssertFalse(ids(rows(store, world, hasWorkbench: true, showsWatchman: true), isUnfolded: true).contains(.watchman))

        func block(_ presence: ModuleStateStore.Presence, removed: Bool = false, off: Bool = false, failed: Bool = false) -> Bool {
            HomeModuleRows.showsWatchman(presence: presence, isRemoved: removed, off: off, failed: failed)
        }
        XCTAssertTrue(block(.setUp, off: true), "used once and turned off: Turn On")
        XCTAssertTrue(block(.setUp, failed: true))
        XCTAssertFalse(block(.notSetUp, off: true))
        XCTAssertTrue(block(.notSetUp), "on, not marked yet")
        XCTAssertFalse(block(.notSetUp, failed: true), "never used: there is no night to miss")
        XCTAssertFalse(block(.removed, removed: true, off: true))
        XCTAssertFalse(block(.unknown, off: true), "no Turn On that goes again")
        XCTAssertTrue(block(.unknown))
        XCTAssertTrue(block(.unknown, failed: true))
        XCTAssertFalse(block(.unknown, removed: true, failed: true), "the mark is known at launch")
    }

    /// Through the app: the first workbench brings Watchman's row, the last
    /// one's deletion takes its place away.
    func testWatchmanIsOfferedAfterTheFirstWorkbench() async throws {
        let app = AppState.isolated(featuresRunner: FeaturesCLI(off: Self.allSwitches), managedPolicy: [:])
        app.daemonControlOverride = FakeDaemon()
        let environment = FakeReadinessEnvironment()
        environment.connected = .none
        environment.disabledFeatureIDs = Self.allSwitches
        app.readinessEnvironmentOverride = environment
        app.readinessCenter.tickSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        app.wireFeatureVisibility()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        let pool = manager.dbPool
        app.databaseManager = manager
        app.startModules(pool: pool)
        app.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        addTeardownBlock { @MainActor in
            app.homeCenter.endReading()
            app.readinessCenter.stop()
            app.modules.stop()
            app.workbenchesViewModel?.stop()
            app.workbenchNotificationCenter?.stop()
        }
        XCTAssertNil(app.homeModuleRows, "nothing is read yet")
        await app.featureManager.load()
        await app.refreshConnectedSources()
        app.featureVisibility.connectedSources = .none
        app.readinessCenter.start(pool: pool)
        app.homeCenter.beginReading(pool: pool)
        await untilObserved { app.modules.presence(.watchman) != .unknown && app.homeCenter.snapshot?.watchmanOff == true }
        XCTAssertEqual(ids(app.homeModuleRows), [.workbench])
        XCTAssertFalse(app.showsWatchmanOnHome)

        let vm = try XCTUnwrap(app.workbenchesViewModel)
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        await vm.reload()
        await app.modules.outputsChanged([.workbench])
        XCTAssertNotNil(app.homeModuleRows?.connect)
        XCTAssertEqual(ids(app.homeModuleRows), [.watchman])

        try await pool.write { try $0.execute(sql: "DELETE FROM projects WHERE id = ?", arguments: [id]) }
        await vm.reload()
        XCTAssertEqual(ids(app.homeModuleRows), [.meetings], "the last workbench was deleted")

        await app.modules.outputsChanged([.watchman])
        XCTAssertTrue(app.showsWatchmanOnHome, "used, then turned off")
        XCTAssertFalse(ids(app.homeModuleRows, isUnfolded: true).contains(.watchman))
    }

    // MARK: - Failures

    func testUnknownStateDrawsNoCard() async throws {
        let (store, world) = try await ready()
        XCTAssertNotNil(rows(store, world))
        for path in [\ModuleWorld.featuresRead, \.sourcesRead, \.readinessRead] {
            world[keyPath: path] = false
            XCTAssertNil(rows(store, world), "no Connect row either")
            world[keyPath: path] = true
        }
    }
}
