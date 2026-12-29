import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Try, Remove and Bring Back over one store (quiet start spec Part 2,
/// promises P19, P20, P40–P44).
@MainActor
final class ModuleStateStoreTests: XCTestCase {
    /// A features CLI whose list follows its own switches and whose dry run
    /// answers from a dependency table, as `watchtower features` does.
    private final class FeaturesCLI: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var on: [String: Bool]
        private var recorded: [[String]] = []
        private var failing: [String: String] = [:]
        private var duringDisable: (@Sendable (String) async -> Void)?

        static let titles = [
            "slack-digests": "Slack Digests", "stream-digests": "Stream Digests", "tracks": "Tracks",
            "people-cards": "People Cards", "ideas": "Ideas & Decisions", "briefing": "Daily Briefing",
            "day-plan": "Day Plan", "memory": "Memory", "secretary-inbox": "Attention detection"
        ]
        /// `FeedsInto` of `internal/features/registry.go`.
        static let feeds = [
            "slack-digests": ["tracks", "people-cards", "ideas", "briefing"],
            "stream-digests": ["ideas", "secretary-inbox"],
            "secretary-inbox": ["briefing"], "tracks": ["briefing", "memory"],
            "people-cards": ["briefing", "day-plan"], "memory": ["briefing", "day-plan"], "briefing": ["day-plan"]
        ]
        /// The registry's order, in which the dry run lists them.
        static let order = [
            "secretary-inbox", "slack-digests", "stream-digests", "tracks", "people-cards", "ideas", "memory",
            "briefing", "day-plan"
        ]

        init(off: Set<String> = []) {
            on = Self.titles.mapValues { _ in true }
            for id in off { on[id] = false }
        }

        /// Every switch that was turned, in order: "disable tracks".
        var switches: [String] {
            lock.withLock { recorded.filter { $0.count == 3 && $0[1] != "list" }.map { "\($0[1]) \($0[2])" } }
        }
        func isOn(_ id: String) -> Bool { lock.withLock { on[id] == true } }
        /// `key`: a feature id for its switch, "list" or "dry-run" for a read; nil works again.
        func fail(_ key: String, _ reason: String?) { lock.withLock { failing[key] = reason } }
        func onDisable(_ hook: @escaping @Sendable (String) async -> Void) { lock.withLock { duringDisable = hook } }

        func run(args: [String]) async throws -> Data {
            let isDryRun = args.contains("--dry-run")
            let hook: (@Sendable (String) async -> Void)? = try lock.withLock {
                recorded.append(args)
                let key = isDryRun ? "dry-run" : args[1] == "list" ? "list" : args[2]
                if let reason = failing[key] { throw CLIRunnerError.nonZeroExit(code: 1, stderr: reason) }
                if args[1] != "list", !isDryRun { on[args[2]] = args[1] == "enable" }
                return args[1] == "disable" && !isDryRun ? duringDisable : nil
            }
            if let hook { await hook(args[2]) }
            return try lock.withLock { try isDryRun ? dependentsJSON(args[2]) : listJSON() }
        }

        private func dependentsJSON(_ id: String) throws -> Data {
            var reached: Set<String> = []
            var queue = Self.feeds[id] ?? []
            while let next = queue.popLast() {
                guard on[next] == true, next != id, reached.insert(next).inserted else { continue }
                queue += Self.feeds[next] ?? []
            }
            let rows = Self.order.filter(reached.contains)
                .map { ["id": $0, "title": Self.titles[$0] ?? $0] }
            return try JSONSerialization.data(withJSONObject: ["feature": id, "dependents": rows])
        }

        private func listJSON() throws -> Data {
            let rows: [[String: Any]] = on.keys.sorted().map { id in
                ["id": id, "title": Self.titles[id] ?? id, "description": "", "tagline": "", "benefits": [String](),
                 "icon": "", "state": on[id] == true ? "enabled" : "disabled", "core": false, "parent": "",
                 "config_key": "", "cost": "light", "feeds_into": [String](), "sub_toggles": [String]()]
            }
            return try JSONSerialization.data(withJSONObject: ["features": rows])
        }
    }

    /// The store's four reads and its doors, set per test.
    @MainActor
    private final class World {
        var featuresRead = true
        var sourcesRead = true
        var readinessRead = true
        var connected = ConnectedSources.none
        var policy = ManagedPolicy.none
        var ai = BackgroundAIConsent.State.allowedByOwner
        var boards = true
        var restartError: Error?
        var restarts = 0
        var opened: [ModuleStep] = []
        var left: [ModuleID] = []
        let cli: FeaturesCLI
        let manager: FeatureManagerService
        init(_ cli: FeaturesCLI) {
            self.cli = cli
            manager = FeatureManagerService(runner: cli)
        }

        var inputs: ReadinessInputs? {
            guard readinessRead else { return nil }
            return ReadinessInputs(
                now: Date(timeIntervalSince1970: 0), disabledFeatureIDs: manager.savedDisabledFeatureIDs, connected: connected,
                daemonRunning: true, daemonNotRunningSince: nil, syncProgress: nil, lastSyncTime: nil, latestRuns: [:],
                contentPresent: [], stamps: ReadinessStamps(), briefingHour: 8, pollIntervalMinutes: 15,
                runningBackfillStarts: [], memoryHasRun: false, backfillOff: false, jiraBoardsSelected: boards,
                slackLiveOnly: false, backgroundAI: ai)
        }

        func store(_ pool: DatabasePool, at: Int64 = 100) -> ModuleStateStore {
            let store = ModuleStateStore(manager: manager, environment: ModuleStateStore.Environment(
                featuresRead: { self.featuresRead }, sourcesRead: { self.sourcesRead }, inputs: { self.inputs },
                policy: { self.policy },
                turnOn: { ids in
                    await self.manager.enableNow(ids) {}
                    return self.manager.loadError
                },
                restart: {
                    self.restarts += 1
                    if let error = self.restartError { throw error }
                },
                open: { step, _ in self.opened.append(step) },
                onRemoved: { self.left.append($0.id) },
                now: { Date(timeIntervalSince1970: TimeInterval(at)) }))
            store.start(pool: pool)
            return store
        }
    }

    private struct Boom: LocalizedError { var errorDescription: String? { "the daemon did not stop in time" } }

    /// All that hangs on Slack Digests or Stream Digests, without Attention detection.
    private static let digestsDependents = ["tracks", "people-cards", "ideas", "memory", "briefing", "day-plan"]

    private var paths: [String] = []

    override func tearDown() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        super.tearDown()
    }

    private func makePool() throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        return pool
    }

    /// A store that has read everything; `off` switches are off.
    private func ready(
        off: Set<String> = [], found: Set<ModuleID> = [], _ setUp: (World) -> Void = { _ in }
    ) async throws -> (ModuleStateStore, World, DatabasePool) {
        let world = World(FeaturesCLI(off: off))
        setUp(world)
        await world.manager.load()
        let pool = try makePool()
        let store = world.store(pool)
        await store.outputsChanged(found)
        return (store, world, pool)
    }

    private func state(_ pool: DatabasePool, _ id: ModuleID) throws -> ModuleState? {
        try pool.read { db in try ModuleStateQueries.fetch(db)[id] }
    }

    /// The button, then the dialog's answer, as `ModuleNotSetUpView` does.
    private func pressRemove(_ store: ModuleStateStore, _ id: ModuleID, withDependents: Bool) async -> RemovalResult {
        let asked = await store.removalDependents(id)
        return await store.remove(id, withDependents: withDependents, asked: asked)
    }

    private func dependentIDs(_ preview: RemovalPreview) -> [String]? {
        if case .ask(let dependents, _) = preview { return dependents.map(\.id) }
        return nil
    }

    // MARK: - Unknown (P42, C32)

    func testUnknownUntilAllFourReads() async throws {
        let (store, world, pool) = try await ready()
        XCTAssertEqual(store.presence(.memory), .notSetUp)

        world.featuresRead = false
        XCTAssertEqual(store.presence(.memory), .unknown)
        world.featuresRead = true
        world.sourcesRead = false
        XCTAssertEqual(store.presence(.memory), .unknown)
        world.sourcesRead = true
        world.readinessRead = false
        XCTAssertEqual(store.presence(.memory), .unknown)
        XCTAssertNil(store.tryModule(.memory))
        world.readinessRead = true

        let fresh = world.store(pool)
        XCTAssertEqual(fresh.presence(.memory), .unknown, "module_state is not read yet")
        XCTAssertTrue(fresh.notSetUp.isEmpty)
        try await pool.write { db in try db.execute(sql: "ALTER TABLE module_state RENAME TO parked") }
        await fresh.outputsChanged([])
        XCTAssertEqual(fresh.presence(.memory), .unknown, "a failed read says nothing")
        try await pool.write { db in try db.execute(sql: "ALTER TABLE parked RENAME TO module_state") }
        await fresh.outputsChanged([])
        XCTAssertEqual(fresh.presence(.memory), .notSetUp, "the next tick reads it")
    }

    func testUnknownPresenceOffersNothingAndTheTabKeepsItsEmptyState() async throws {
        let (store, world, _) = try await ready(off: ["memory"])
        var context = EmptyStateContext()
        context.readiness = { _ in .off }
        context.modules = store
        let own = try XCTUnwrap(EmptyStateCopyTable.copy(for: "memory", briefingHour: 8)).title

        let known = TabEmptyState(.memory, context: context) { Text("kept inside") }
        XCTAssertNoThrow(try known.inspect().find(button: "Try"))
        XCTAssertNoThrow(try known.inspect().find(button: "Remove"))
        XCTAssertNoThrow(try known.inspect().find(text: "kept inside"))
        XCTAssertThrowsError(try known.inspect().find(text: own))

        world.sourcesRead = false
        let unknown = TabEmptyState(.memory, context: context)
        XCTAssertThrowsError(try unknown.inspect().find(button: "Try"))
        XCTAssertNoThrow(try unknown.inspect().find(text: own))
        XCTAssertNoThrow(try unknown.inspect().find(button: "Turn on"))
    }

    /// Workbench's Try would only lead to its own tab, so there the tab's button stays.
    func testWorkbenchTabKeepsItsOwnButton() async throws {
        let (store, _, _) = try await ready()
        var context = EmptyStateContext()
        context.modules = store
        var pressed = 0
        let tab = TabEmptyState(.workbench, context: context, onTabAction: { pressed += 1 }, extra: { EmptyView() })
        try tab.inspect().find(button: "Add a folder").tap()
        XCTAssertEqual(pressed, 1)
        XCTAssertThrowsError(try tab.inspect().find(button: "Try"))
        let row = ModuleNotSetUpView(row: ModuleTable.row(.workbench), store: store, size: .compact)
        XCTAssertNoThrow(try row.inspect().find(button: "Try"))
    }

    /// The daemon made the first memory while the app was closed: the first
    /// read marks it, and Try is never shown in between.
    func testFirstOutputsAreReadAtStart() async throws {
        let pool = try makePool()
        try await pool.write { db in
            try db.execute(sql: "INSERT INTO briefings (user_id, date) VALUES ('U1', '2026-01-05')")
        }
        let world = World(FeaturesCLI(off: ["briefing", "day-plan"]))
        await world.manager.load()
        let store = world.store(pool)
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        var seen: [ModuleStateStore.Presence] = []
        center.onModuleOutputs = {
            seen.append(store.presence(.morningBrief))
            await store.outputsChanged($0)
            seen.append(store.presence(.morningBrief))
        }
        center.start(pool: pool)
        defer { center.stop() }
        await untilObserved { store.presence(.morningBrief) != .unknown }
        XCTAssertEqual(Array(seen.prefix(2)), [.unknown, .setUp])
        XCTAssertEqual(try state(pool, .morningBrief), ModuleState(setUpAt: 100))
    }

    // MARK: - Set up (P20)

    /// The first workbench is made in the app: it counts at once, not on the
    /// next tick.
    func testAWriteOfThisProcessIsSeenWithoutATick() async throws {
        let pool = try makePool()
        let world = World(FeaturesCLI())
        await world.manager.load()
        let store = world.store(pool)
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        center.tickSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        center.onModuleOutputs = { await store.outputsChanged($0) }
        center.start(pool: pool)
        defer { center.stop() }
        await untilObserved { store.presence(.workbench) == .notSetUp }
        try await pool.write { db in
            try db.execute(sql: "INSERT INTO projects (id, name, folder_path) VALUES (1, 'Acme', '/acme')")
        }
        await untilObserved { store.presence(.workbench) == .setUp }
    }

    func testOnWithSourceAndNoOutputIsGettingReady() async throws {
        let (store, _, _) = try await ready { $0.connected = .init(slack: true) }
        XCTAssertEqual(store.presence(.digests), .gettingReady)
        XCTAssertNil(store.tryModule(.digests))
        XCTAssertFalse(store.notSetUp.contains { $0.id == .digests })
        XCTAssertEqual(store.presence(.meetings), .notSetUp)
    }

    func testSetUpNeverGoesBack() async throws {
        let (store, world, _) = try await ready(found: [.memory])
        await store.outputsChanged([])
        await world.manager.disableNow(["memory"]) {}
        XCTAssertFalse(world.cli.isOn("memory"))
        XCTAssertEqual(store.presence(.memory), .setUp)
    }

    func testSetUpThenRemove() async throws {
        let (store, world, pool) = try await ready(found: [.memory])
        let result = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(result, .notRemoved("Memory is in use now, so it was not removed."))
        XCTAssertEqual(try state(pool, .memory), ModuleState(setUpAt: 100))
        XCTAssertEqual(world.cli.switches, [])
    }

    func testRemoveThenSetUp() async throws {
        let (store, _, pool) = try await ready()
        let result = await pressRemove(store, .catchUp, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(store.presence(.catchUp), .removed)
        await store.outputsChanged([.catchUp])
        XCTAssertEqual(store.presence(.catchUp), .setUp)
        XCTAssertEqual(try state(pool, .catchUp), ModuleState(setUpAt: 100))
    }

    func testRemoveOffersNothingWhenSetUp() async throws {
        let (store, world, _) = try await ready(found: [.digests])
        let preview = await store.removalDependents(.digests)
        XCTAssertEqual(preview, .none)
        XCTAssertEqual(world.cli.switches, [])
        XCTAssertFalse(store.notSetUp.contains { $0.id == .digests })
    }

    /// The module made its first result after its switch went off and before
    /// the mark: it stays, set up.
    func testOutputBetweenTheSwitchAndTheMarkWins() async throws {
        let (store, world, pool) = try await ready()
        world.cli.onDisable { _ in
            try? await pool.write { db in try ModuleStateQueries.markSetUp(db, .memory, at: 50) }
        }
        let result = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(result, .notRemoved("Memory is in use now, so it was not removed."))
        XCTAssertEqual(store.presence(.memory), .setUp)
        XCTAssertEqual(try state(pool, .memory), ModuleState(setUpAt: 50))
    }

    // MARK: - Remove (P19)

    func testRemoveTurnsTheSwitchOffFirst() async throws {
        let (store, world, pool) = try await ready()
        world.cli.onDisable { _ in
            let marked = try? await pool.read { db in try ModuleStateQueries.fetch(db) }
            XCTAssertEqual(marked, [:], "the mark comes after the switch")
        }
        let result = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(world.cli.switches, ["disable memory"])
        XCTAssertEqual(world.restarts, 1)
        XCTAssertEqual(try state(pool, .memory), ModuleState(removedAt: 100))
        XCTAssertEqual(store.removed.map(\.id), [.memory])
        XCTAssertEqual(world.left, [.memory])
    }

    func testRemoveWithAFailedSwitchMarksNothing() async throws {
        let (store, world, pool) = try await ready()
        world.cli.fail("memory", "config locked")
        let result = await pressRemove(store, .memory, withDependents: false)
        guard case .notRemoved(let reason) = result else { return XCTFail("removed") }
        XCTAssertTrue(reason.hasPrefix("Still on: Memory. "), reason)
        XCTAssertTrue(reason.contains("config locked"), reason)
        XCTAssertEqual(store.errors[.memory], reason)
        XCTAssertNil(try state(pool, .memory))
        XCTAssertEqual(world.left, [])
    }

    func testRemoveWhileBusyMarksNothing() async throws {
        let (store, world, pool) = try await ready()
        world.manager.isApplying = true
        let preview = await store.removalDependents(.memory)
        XCTAssertEqual(preview, .failed(AppState.featureChangesBusy))
        let result = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(result, .notRemoved(AppState.featureChangesBusy))
        XCTAssertNil(try state(pool, .memory))
        XCTAssertEqual(world.cli.switches, [])
    }

    /// The switches cannot be read back: nothing is claimed.
    func testRemoveWithAnUnreadableListMarksNothing() async throws {
        let (store, world, pool) = try await ready()
        world.cli.fail("list", "no config")
        let result = await pressRemove(store, .memory, withDependents: false)
        guard case .notRemoved(let reason) = result else { return XCTFail("removed") }
        XCTAssertTrue(reason.contains("no config"), reason)
        XCTAssertNil(try state(pool, .memory))
        XCTAssertTrue(world.cli.isOn("memory"))
    }

    func testRemoveWithAFailedDependentMarksNothing() async throws {
        let (store, world, pool) = try await ready()
        world.cli.fail("people-cards", "config locked")
        let first = await store.removalDependents(.digests)
        XCTAssertEqual(dependentIDs(first), Self.digestsDependents)
        let result = await pressRemove(store, .digests, withDependents: true)
        guard case .notRemoved(let reason) = result else { return XCTFail("removed") }
        XCTAssertTrue(reason.hasPrefix(
            "Turned off: Tracks. Still on: People Cards, Ideas & Decisions, Memory, Daily Briefing, Day Plan, "
                + "Slack Digests, Stream Digests. "
        ), reason)
        XCTAssertTrue(world.cli.isOn("slack-digests"), "its own switches go last")
        XCTAssertNil(try state(pool, .digests))

        world.cli.fail("people-cards", nil)
        // As after a restart of the app: nothing is remembered but the switches.
        let later = world.store(pool)
        await later.outputsChanged([])
        let second = await later.removalDependents(.digests)
        XCTAssertEqual(dependentIDs(second), ["people-cards", "ideas", "briefing", "day-plan"], "Memory hung on Tracks")
        let finished = await pressRemove(later, .digests, withDependents: true)
        XCTAssertEqual(finished, .removed)
        XCTAssertEqual(later.presence(.digests), .removed)
    }

    func testQuitBetweenTheTwoWrites() async throws {
        let (store, world, pool) = try await ready(off: ["memory"])
        XCTAssertEqual(store.presence(.memory), .notSetUp)
        let fresh = world.store(pool)
        await fresh.outputsChanged([])
        XCTAssertEqual(fresh.presence(.memory), .notSetUp)
        XCTAssertEqual(fresh.tryModule(.memory), .turnOn(["memory"]))
    }

    func testBringBackLeavesItOffAndTryTurnsItOn() async throws {
        let (store, world, pool) = try await ready { $0.connected = .none }
        _ = await pressRemove(store, .memory, withDependents: false)
        let reason = await store.bringBack(.memory)
        XCTAssertNil(reason)
        XCTAssertFalse(world.cli.isOn("memory"))
        XCTAssertEqual(store.presence(.memory), .notSetUp)
        XCTAssertEqual(try state(pool, .memory), ModuleState())

        await store.runTry(.memory)
        XCTAssertTrue(world.cli.isOn("memory"))
        XCTAssertEqual(store.tryModule(.memory), .connect(Set(ModuleSource.allCases)))
        await store.runTry(.memory)
        XCTAssertEqual(world.opened, [.connect(Set(ModuleSource.allCases))])
    }

    func testFailedWriteShowsTheReason() async throws {
        let (store, _, pool) = try await ready()
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER no_more BEFORE INSERT ON module_state BEGIN SELECT RAISE(ABORT, 'disk is full'); END
                """)
        }
        let result = await pressRemove(store, .catchUp, withDependents: false)
        guard case .notRemoved(let reason) = result else { return XCTFail("removed") }
        XCTAssertTrue(reason.contains("disk is full"), reason)
        XCTAssertEqual(store.presence(.catchUp), .notSetUp)
        let view = ModuleNotSetUpView(row: ModuleTable.row(.catchUp), store: store, size: .compact)
        XCTAssertNoThrow(try view.inspect().find(text: reason))
    }

    func testRemoveOfASharedSwitch() async throws {
        for (first, second) in [(ModuleID.tracks, ModuleID.trackMyThreads), (.trackMyThreads, .tracks)] {
            let (store, world, _) = try await ready()
            let preview = await store.removalDependents(first)
            XCTAssertEqual(preview, .none, "nothing goes off, so nothing is asked")
            let one = await pressRemove(store, first, withDependents: false)
            XCTAssertEqual(one, .removed)
            XCTAssertEqual(world.cli.switches, [])
            let two = await pressRemove(store, second, withDependents: false)
            XCTAssertEqual(two, .removed)
            XCTAssertEqual(world.cli.switches, ["disable tracks"])
        }
    }

    /// Pressed one right after the other: the second waits for the first and
    /// then finds that the switch is its to turn off, which its dialog never
    /// said. Nothing is changed until the owner has seen that.
    func testTwoRemovesAtOnceOfASharedSwitch() async throws {
        let (store, world, pool) = try await ready()
        async let one = store.remove(.tracks, withDependents: false)
        async let two = store.remove(.trackMyThreads, withDependents: false)
        let results = await [one, two]
        XCTAssertEqual(results.filter { $0 == .removed }.count, 1)
        XCTAssertEqual(results.filter { $0 == .notRemoved(ModuleStateStore.changedMeanwhile) }.count, 1)
        XCTAssertTrue(world.cli.isOn("tracks"))

        let left = try XCTUnwrap([ModuleID.tracks, .trackMyThreads].first { store.presence($0) == .notSetUp })
        let result = await pressRemove(store, left, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertFalse(world.cli.isOn("tracks"), "both are gone, so the switch is off")
        XCTAssertEqual(try state(pool, .tracks), ModuleState(removedAt: 100))
        XCTAssertEqual(try state(pool, .trackMyThreads), ModuleState(removedAt: 100))
    }

    /// The owner said yes to two names; a third was turned on meanwhile.
    func testRemoveTurnsOffOnlyWhatTheDialogNamed() async throws {
        let (store, world, _) = try await ready(off: ["briefing"])
        let asked = await store.removalDependents(.memory)
        XCTAssertEqual(dependentIDs(asked), ["day-plan"])
        await world.manager.enableNow("briefing") {}
        let result = await store.remove(.memory, withDependents: true, asked: asked)
        XCTAssertEqual(result, .notRemoved(ModuleStateStore.changedMeanwhile))
        XCTAssertEqual(world.cli.switches, ["enable briefing"])
    }

    /// Staged on in Settings and not saved: a later Save must not turn a
    /// removed module on again.
    func testRemoveDropsAStagedTurnOn() async throws {
        let (store, world, _) = try await ready(off: ["memory", "ideas"])
        world.manager.setPending("memory", enabled: true)
        world.manager.setPending("ideas", enabled: true)
        let result = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(world.manager.pending, ["ideas": true])
    }

    func testRemoveWithoutASwitchOnlyMarks() async throws {
        let (store, world, _) = try await ready()
        let preview = await store.removalDependents(.catchUp)
        XCTAssertEqual(preview, .none)
        let result = await pressRemove(store, .catchUp, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(world.cli.switches, [])
        XCTAssertTrue(world.cli.isOn("slack-digests"))
        XCTAssertEqual(world.restarts, 0)
    }

    // MARK: - The dialog (P41, C33, FEAT-04)

    func testRemoveKeepsAlwaysOnFeatures() async throws {
        let (store, world, _) = try await ready()
        let preview = await store.removalDependents(.digests)
        XCTAssertEqual(dependentIDs(preview)?.contains("secretary-inbox"), false)
        let result = await pressRemove(store, .digests, withDependents: true)
        XCTAssertEqual(result, .removed)
        XCTAssertTrue(world.cli.isOn("secretary-inbox"))
        XCTAssertEqual(world.cli.switches, [
            "disable tracks", "disable people-cards", "disable ideas", "disable memory", "disable briefing",
            "disable day-plan", "disable slack-digests", "disable stream-digests"
        ])
    }

    func testRemoveDigestsNamesJiraComments() async throws {
        let dependents: Set<String> = ["tracks", "people-cards", "ideas", "briefing"]
        // Jira waits for its boards, so Digests is not set up.
        let jira: (World) -> Void = { $0.connected = .init(jira: true); $0.boards = false }
        let (alone, world, _) = try await ready(off: dependents, jira)
        let only = await alone.removalDependents(.digests)
        XCTAssertEqual(only, .ask([], losesJiraComments: true))
        _ = await pressRemove(alone, .digests, withDependents: false)
        XCTAssertEqual(world.cli.switches, ["disable slack-digests", "disable stream-digests"])

        let (noStream, _, _) = try await ready(off: dependents.union(["stream-digests"]), jira)
        let off = await noStream.removalDependents(.digests)
        XCTAssertEqual(off, .none)
        let (noJira, _, _) = try await ready(off: dependents)
        let none = await noJira.removalDependents(.digests)
        XCTAssertEqual(none, .none)
    }

    func testRemoveAsksAboutDependents() async throws {
        let (store, world, pool) = try await ready()
        let preview = await store.removalDependents(.digests)
        XCTAssertNotNil(dependentIDs(preview))
        XCTAssertEqual(world.cli.switches, [], "Cancel changes nothing")
        XCTAssertNil(try state(pool, .digests))

        world.cli.fail("dry-run", "no config")
        let failed = await store.removalDependents(.digests)
        guard case .failed(let reason) = failed else { return XCTFail("asked") }
        XCTAssertTrue(reason.contains("no config"))
        XCTAssertEqual(store.errors[.digests], reason)
        XCTAssertEqual(world.cli.switches, [])

        world.cli.fail("dry-run", nil)
        _ = await store.removalDependents(.digests)
        let result = await pressRemove(store, .digests, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(world.cli.switches, ["disable slack-digests", "disable stream-digests"])
        XCTAssertTrue(world.cli.isOn("tracks"))
    }

    func testOneDialogForTwoSwitches() async throws {
        let (store, world, _) = try await ready()
        let digests = await store.removalDependents(.digests)
        XCTAssertEqual(dependentIDs(digests), Self.digestsDependents, "each named once")
        let brief = await store.removalDependents(.morningBrief)
        XCTAssertEqual(brief, .none, "Day Plan is its own switch, not a dependant")
        XCTAssertEqual(world.cli.switches, [])
    }

    func testSecondSwitchFails() async throws {
        for (id, first, second, retry) in [
            (ModuleID.digests, "slack-digests", "stream-digests", ["slack-digests"]),
            (.morningBrief, "briefing", "day-plan", ["briefing"])
        ] {
            let (store, world, pool) = try await ready()
            world.cli.fail(second, "config locked")
            _ = await pressRemove(store, id, withDependents: false)
            XCTAssertFalse(world.cli.isOn(first))
            XCTAssertTrue(world.cli.isOn(second))
            XCTAssertNil(try state(pool, id))
            XCTAssertEqual(store.presence(id), .notSetUp)
            XCTAssertEqual(store.tryModule(id), .turnOn(retry), "Try turns the first back on")
            XCTAssertTrue(store.errors[id]?.contains("Still on: \(FeaturesCLI.titles[second] ?? "")") == true)

            world.cli.fail(second, nil)
            let again = await pressRemove(store, id, withDependents: false)
            XCTAssertEqual(again, .removed)
            XCTAssertFalse(world.cli.isOn(second))
            XCTAssertNil(store.errors[id])
        }
    }

    func testRemovalDialogWords() {
        func dependent(_ id: String) -> FeatureDependents.Dependent {
            .init(id: id, title: FeaturesCLI.titles[id] ?? id)
        }
        let digests = ModuleTable.row(.digests)
        let all = ModuleRemovalQuestion(
            row: digests, dependents: ["tracks", "people-cards", "ideas", "briefing"].map(dependent),
            losesJiraComments: true)
        XCTAssertEqual(all.title, "Remove Digests?")
        XCTAssertEqual(all.message, """
            This also affects: Tracks, People Cards, Ideas & Decisions, Daily Briefing
            Tracks and People Cards stop running too while Slack Digests is off.
            Mentions in Jira comments stop reaching your Inbox.
            """)
        XCTAssertEqual(all.removeOnlyLabel, "Remove only Digests")
        XCTAssertEqual(all.removeAllLabel, "Remove Digests and turn off 4 dependents")

        let one = ModuleRemovalQuestion(row: digests, dependents: [dependent("ideas")], losesJiraComments: false)
        XCTAssertEqual(one.message, "This also affects: Ideas & Decisions")
        XCTAssertEqual(one.removeAllLabel, "Remove Digests and turn off 1 dependent")

        let jira = ModuleRemovalQuestion(row: digests, dependents: [], losesJiraComments: true)
        XCTAssertEqual(jira.message, "Mentions in Jira comments stop reaching your Inbox.")
        XCTAssertEqual(jira.removeOnlyLabel, "Remove Digests")
        XCTAssertNil(jira.removeAllLabel, "two answers")
    }

    // MARK: - Closed (P40, D30)

    func testClosedModuleSaysWhyAndCanBeRemoved() async throws {
        let (store, _, _) = try await ready(found: [.people]) { $0.policy.allowedSources = [] }
        XCTAssertEqual(store.presence(.people), .setUp, "a used module is never closed")
        XCTAssertEqual(store.presence(.statistics), .closedByOrganization)
        XCTAssertFalse(store.notSetUp.contains { $0.id == .statistics })
        XCTAssertNil(store.tryModule(.statistics))

        var context = EmptyStateContext()
        context.modules = store
        let tab = TabEmptyState(.statistics, context: context)
        XCTAssertNoThrow(try tab.inspect().find(text: "Turned off by your organization."))
        XCTAssertThrowsError(try tab.inspect().find(button: "Try"))
        XCTAssertNoThrow(try tab.inspect().find(button: "Remove"))
        let meetings = CalendarEventsView.notConnectedState(context: context) { Text("Connect Google Calendar") }
        XCTAssertNoThrow(try meetings.inspect().find(text: "Turned off by your organization."))
        XCTAssertThrowsError(try meetings.inspect().find(text: "Connect Google Calendar"))
        let result = await pressRemove(store, .statistics, withDependents: false)
        XCTAssertEqual(result, .removed)
    }

    // MARK: - The app's wiring

    /// The app's own four reads, none of them done yet.
    private func unreadApp(_ cli: FeaturesCLI) throws -> (AppState, FakeDaemon, DatabasePool) {
        let app = AppState.isolated(featuresRunner: cli)
        let daemon = FakeDaemon()
        daemon.running = true
        app.daemonControlOverride = daemon
        app.readinessEnvironmentOverride = FakeReadinessEnvironment()
        app.wireFeatureVisibility()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        app.databaseManager = manager
        app.startModules(pool: manager.dbPool)
        return (app, daemon, manager.dbPool)
    }

    /// Everything read; no source is connected.
    private func app(_ cli: FeaturesCLI) async throws -> (AppState, FakeDaemon) {
        let (app, daemon, pool) = try unreadApp(cli)
        await app.featureManager.load()
        await app.refreshConnectedSources()
        app.readinessCenter.start(pool: pool)
        await untilObserved { app.modules.presence(.meetings) != .unknown }
        return (app, daemon)
    }

    /// The features list and the sources fail at launch: nothing is said
    /// about a module, and the tick reads both again.
    func testAppReadsAgainWhatFailedAtLaunch() async throws {
        let cli = FeaturesCLI()
        cli.fail("list", "no config")
        let (app, _, pool) = try unreadApp(cli)
        let ticks = HandOpenedSleeps()
        app.readinessCenter.tickSleep = { _ in await ticks.sleep() }
        await app.featureManager.load()
        try await pool.write { db in try db.execute(sql: "ALTER TABLE linear_accounts RENAME TO parked") }
        await app.refreshConnectedSources()
        XCTAssertFalse(app.featureVisibility.sourcesRead, "a failed read is no read")
        app.readinessCenter.start(pool: pool)
        defer { app.readinessCenter.stop() }
        await untilObserved { app.readinessCenter.inputs != nil }
        XCTAssertEqual(app.modules.presence(.meetings), .unknown)

        try await pool.write { db in try db.execute(sql: "ALTER TABLE parked RENAME TO linear_accounts") }
        cli.fail("list", nil)
        ticks.open()
        await untilObserved { app.modules.presence(.meetings) != .unknown }
        XCTAssertEqual(app.modules.presence(.meetings), .notSetUp, "not the fail-open: no calendar is connected")
        XCTAssertTrue(app.featureVisibility.sourcesRead)
        XCTAssertTrue(app.featureVisibility.isLoaded)
    }

    /// A change staged in Settings and not saved is not in force: the module
    /// stays as the saved switch has it, and Remove still works.
    func testAStagedChangeDoesNotMoveAModule() async throws {
        let cli = FeaturesCLI(off: ["memory"])
        let (app, _) = try await app(cli)
        defer { app.readinessCenter.stop() }
        app.featureVisibility.connectedSources = .init(slack: true)
        XCTAssertEqual(app.modules.presence(.memory), .notSetUp)
        XCTAssertEqual(app.modules.presence(.digests), .gettingReady)

        app.featureManager.setPending("memory", enabled: true)
        app.featureManager.setPending("slack-digests", enabled: false)
        await app.featureManager.load()
        XCTAssertEqual(app.modules.presence(.memory), .notSetUp)
        XCTAssertEqual(app.modules.presence(.digests), .gettingReady)

        let result = await pressRemove(app.modules, .memory, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(app.featureManager.pending, ["slack-digests": false], "a later Save does not turn it on")
    }

    func testTryTurnsTheSwitchOnThroughTheApp() async throws {
        let cli = FeaturesCLI(off: ["memory"])
        let (app, daemon) = try await app(cli)
        defer { app.readinessCenter.stop() }
        await app.modules.runTry(.memory)
        XCTAssertTrue(cli.isOn("memory"))
        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertNil(app.modules.errors[.memory])
    }

    func testEachStepOpensItsPlace() async throws {
        let (app, _) = try await app(FeaturesCLI())
        defer { app.readinessCenter.stop() }
        app.openModuleStep(.connectFullSlack, of: ModuleTable.row(.statistics))
        XCTAssertEqual(app.selectedConnection, .slack)
        app.openModuleStep(.chooseJiraBoards, of: ModuleTable.row(.memory))
        XCTAssertEqual(app.selectedConnection, .jira)
        XCTAssertEqual(app.selectedDestination, .connections)
        app.openModuleStep(.explain, of: ModuleTable.row(.workbench))
        XCTAssertEqual(app.selectedDestination, .workbench)
        app.selectedDestination = .home
        app.openModuleStep(.explain, of: ModuleTable.row(.watchman))
        await untilObserved { app.selectedDestination == .workbench }
    }

    func testRemoveWithAFailedRestartRemovesAndShowsTheBanner() async throws {
        let (app, daemon) = try await app(FeaturesCLI(off: ["slack-digests"]))
        defer { app.readinessCenter.stop() }
        app.selectedDestination = .memory
        daemon.restartError = Boom()
        let result = await pressRemove(app.modules, .memory, withDependents: false)
        XCTAssertEqual(result, .removed)
        XCTAssertEqual(app.daemonStartFailure, "The background sync did not restart: the daemon did not stop in time")
        XCTAssertEqual(app.selectedDestination, .home, "the open tab of a removed module closes")
        XCTAssertNil(app.modules.errors[.memory])
    }

    func testTryOpensConnectionsOnTheServiceThatWouldDo() async throws {
        let (app, _) = try await app(FeaturesCLI())
        defer { app.readinessCenter.stop() }
        await app.modules.runTry(.meetings)
        XCTAssertEqual(app.selectedDestination, .connections)
        XCTAssertEqual(app.selectedConnection, .calendar)

        var policy = ManagedPolicy()
        XCTAssertNil(AppState.connection(for: [.mail], policy: policy), "Google or IMAP: the overview")
        policy.allowedSources = ["google"]
        XCTAssertEqual(AppState.connection(for: [.mail, .calendar], policy: policy), .google)
        XCTAssertEqual(AppState.connection(for: [.calendar], policy: policy), .google)
        XCTAssertEqual(AppState.connection(for: [.slack], policy: .none), .slack)
    }
}
