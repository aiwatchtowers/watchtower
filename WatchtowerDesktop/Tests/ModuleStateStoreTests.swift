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
        off: Set<String> = [], found: Set<ModuleID> = [], _ setUp: (ModuleWorld) -> Void = { _ in }
    ) async throws -> (ModuleStateStore, ModuleWorld, DatabasePool) {
        let world = ModuleWorld(FeaturesCLI(off: off))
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

    /// Workbench's tab has its own explanation (`WorkbenchFirstFolderTests`);
    /// its row elsewhere has Try as every other.
    func testWorkbenchRowOffersTry() async throws {
        let (store, _, _) = try await ready()
        let row = ModuleNotSetUpView(row: ModuleTable.row(.workbench), store: store, size: .compact)
        XCTAssertNoThrow(try row.inspect().find(button: "Try"))
        XCTAssertNoThrow(try row.inspect().find(button: "Remove"))
    }

    /// The daemon made the first memory while the app was closed: the first
    /// read marks it, and Try is never shown in between.
    func testFirstOutputsAreReadAtStart() async throws {
        let pool = try makePool()
        try await pool.write { db in
            try db.execute(sql: "INSERT INTO briefings (user_id, date) VALUES ('U1', '2026-01-05')")
        }
        let world = ModuleWorld(FeaturesCLI(off: ["briefing", "day-plan"]))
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
        let world = ModuleWorld(FeaturesCLI())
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

    func testFailedBringBackKeepsTheReason() async throws {
        let (store, _, pool) = try await ready()
        _ = await pressRemove(store, .memory, withDependents: false)
        try await pool.write { db in
            try db.execute(sql: "CREATE TRIGGER refuse BEFORE UPDATE ON module_state BEGIN SELECT RAISE(ABORT, 'refused'); END")
            try db.execute(sql: "CREATE TRIGGER refuse_delete BEFORE DELETE ON module_state BEGIN SELECT RAISE(ABORT, 'refused'); END")
        }
        let reason = await store.bringBack(.memory)
        XCTAssertNotNil(reason)
        XCTAssertEqual(store.errors[.memory], reason)
        XCTAssertTrue(store.isRemoved(.memory))
        try await pool.write { try $0.execute(sql: "DROP TRIGGER refuse; DROP TRIGGER refuse_delete") }
        await store.bringBack(.memory)
        XCTAssertNil(store.errors[.memory])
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
        let jira: (ModuleWorld) -> Void = { $0.connected = .init(jira: true); $0.boards = false }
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

    // MARK: - A removed module turned on (C130)

    private static func deny(_ pool: DatabasePool) async throws {
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER no_more BEFORE UPDATE ON module_state BEGIN SELECT RAISE(ABORT, 'disk is full'); END
                """)
        }
    }

    /// Either switch of a module with two is enough.
    func testTurningOnBringsBack() async throws {
        for (id, switchID) in [
            (ModuleID.memory, "memory"), (.digests, "slack-digests"), (.digests, "stream-digests"),
            (.morningBrief, "day-plan")
        ] {
            let (store, world, pool) = try await ready()
            let removed = await pressRemove(store, id, withDependents: false)
            XCTAssertEqual(removed, .removed, switchID)
            XCTAssertTrue(store.isRemoved(id))
            await world.manager.enableNow(switchID) {}
            await untilObserved { !store.isRemoved(id) }
            XCTAssertEqual(try state(pool, id), ModuleState(), switchID)
            XCTAssertEqual(store.presence(id), .notSetUp, switchID)
        }
    }

    func testSharedSwitchBringsBackOnlyBoth() async throws {
        let (store, world, _) = try await ready()
        _ = await pressRemove(store, .tracks, withDependents: false)
        XCTAssertTrue(world.cli.isOn("tracks"), "Track my threads still has it")
        await store.outputsChanged([])
        XCTAssertTrue(store.isRemoved(.tracks))

        _ = await pressRemove(store, .trackMyThreads, withDependents: false)
        XCTAssertFalse(world.cli.isOn("tracks"))
        await world.manager.enableNow("tracks") {}
        await untilObserved { !store.isRemoved(.tracks) && !store.isRemoved(.trackMyThreads) }
        XCTAssertEqual(store.removed, [])
    }

    /// Turned on in another place right after Remove read it as off: the
    /// next read of the list finds it.
    func testSwitchOnAfterRemoveBringsItBack() async throws {
        let (store, world, _) = try await ready()
        _ = await pressRemove(store, .memory, withDependents: false)
        _ = try await world.cli.run(args: ["features", "enable", "memory"])
        await store.outputsChanged([])
        XCTAssertTrue(store.isRemoved(.memory), "the list was not read since")
        await world.manager.load()
        await untilObserved { !store.isRemoved(.memory) }
    }

    /// A list read before Remove arrives after it and says "on".
    func testAStaleFeaturesListDoesNotBringBack() async throws {
        let (store, world, _) = try await ready()
        world.manager.onDisabledChanged = nil
        let gate = HandOpenedSleeps()
        world.cli.afterNextList { await gate.sleep() }
        let late = Task { await world.manager.load() }
        await gate.untilCalled(1)
        let result = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(result, .removed)
        gate.open()
        await late.value
        XCTAssertFalse(world.manager.savedDisabledFeatureIDs.contains("memory"), "the stale list says on")

        await store.bringBackTurnedOn()
        XCTAssertTrue(store.isRemoved(.memory))
    }

    /// A removed Memory whose switch is on again, and nobody has looked yet.
    private func memoryTurnedOn(
        alsoRemoved: [ModuleID] = [], off: Set<String> = []
    ) async throws -> (ModuleStateStore, ModuleWorld) {
        let (store, world, _) = try await ready(off: off)
        for id in [.memory] + alsoRemoved { _ = await pressRemove(store, id, withDependents: false) }
        world.manager.onDisabledChanged = nil
        await world.manager.enableNow("memory") {}
        world.manager.onDisabledChanged = { [weak store] _ in store?.featuresListLoaded() }
        XCTAssertTrue(store.isRemoved(.memory))
        return (store, world)
    }

    /// The check's own list arrives after a change of the owner's: what the
    /// screens show is still that change and why it did not land.
    func testALateCheckOverwritesNoNewerListOrError() async throws {
        let (store, world) = try await memoryTurnedOn(off: ["ideas"])
        let gate = HandOpenedSleeps()
        world.cli.afterNextList { await gate.sleep() }
        let check = Task { await store.bringBackTurnedOn() }
        await gate.untilCalled(1)
        await world.manager.enableNow("ideas") { throw Boom() }
        gate.open()
        await check.value
        XCTAssertFalse(world.manager.savedDisabledFeatureIDs.contains("ideas"))
        XCTAssertEqual(world.manager.loadError, Boom().errorDescription)
        XCTAssertFalse(store.isRemoved(.memory))
    }

    func testAFailedCheckSaysNothingInTheManager() async throws {
        let (store, world) = try await memoryTurnedOn()
        world.cli.fail("list", "no config")
        await store.bringBackTurnedOn()
        XCTAssertNil(world.manager.loadError)
        XCTAssertTrue(store.isRemoved(.memory))
    }

    /// The check's list says "on", and by its arrival the module was brought
    /// back and removed again.
    func testAModuleRemovedAgainDuringTheCheckStaysRemoved() async throws {
        let (store, world) = try await memoryTurnedOn()
        let gate = HandOpenedSleeps()
        world.cli.afterNextList { await gate.sleep() }
        let check = Task { await store.bringBackTurnedOn() }
        await gate.untilCalled(1)
        await store.bringBack(.memory)
        let again = await pressRemove(store, .memory, withDependents: false)
        XCTAssertEqual(again, .removed)
        gate.open()
        await check.value
        XCTAssertTrue(store.isRemoved(.memory))
    }

    func testASecondModuleTurnedOnDuringTheCheckComesBack() async throws {
        let (store, world) = try await memoryTurnedOn(alsoRemoved: [.people])
        XCTAssertTrue(store.isRemoved(.people))
        let gate = HandOpenedSleeps()
        world.cli.afterNextList { await gate.sleep() }
        let check = Task { await store.bringBackTurnedOn() }
        await gate.untilCalled(1)
        await world.manager.enableNow("people-cards") {}
        XCTAssertTrue(store.isRemoved(.people))
        gate.open()
        await check.value
        XCTAssertFalse(store.isRemoved(.memory))
        XCTAssertFalse(store.isRemoved(.people))
    }

    /// Only the reason of a refusal goes when it no longer holds.
    func testARefusalGoesWithItsReasonAndAnotherErrorStays() async throws {
        let (store, world, _) = try await ready(off: ["memory"])
        world.blocker = "Not now."
        _ = await store.removalDependents(.catchUp)
        world.cli.fail("memory", "config locked")
        await store.runTry(.memory)
        let failed = try XCTUnwrap(store.errors[.memory])

        await store.outputsChanged([])
        XCTAssertEqual(store.errors, [.catchUp: "Not now.", .memory: failed], "it still holds")
        world.blocker = nil
        await store.outputsChanged([])
        XCTAssertEqual(store.errors, [.memory: failed])
    }

    /// A staged change is not in force.
    func testAStagedTurnOnDoesNotBringBack() async throws {
        let (store, world, _) = try await ready()
        _ = await pressRemove(store, .memory, withDependents: false)
        world.manager.setPending("memory", enabled: true)
        await store.bringBackTurnedOn()
        XCTAssertTrue(store.isRemoved(.memory))
    }

    func testFailedReturnIsTriedAgain() async throws {
        let (store, world, pool) = try await ready()
        _ = await pressRemove(store, .memory, withDependents: false)
        world.manager.onDisabledChanged = nil
        await world.manager.enableNow("memory") {}
        world.manager.onDisabledChanged = { [weak store] _ in store?.featuresListLoaded() }
        try await Self.deny(pool)
        let lists = world.cli.listCount
        await store.outputsChanged([])
        XCTAssertTrue(store.isRemoved(.memory))
        XCTAssertEqual(world.cli.listCount, lists + 1, "its own read does not start another")

        try await pool.write { db in try db.execute(sql: "DROP TRIGGER no_more") }
        await store.outputsChanged([])
        XCTAssertFalse(store.isRemoved(.memory))
    }

    /// The fresh read clears the slot that says why the owner's last change
    /// did not land.
    func testBringingBackKeepsTheReasonOfAnotherFailure() async throws {
        let (store, world, _) = try await ready()
        _ = await pressRemove(store, .memory, withDependents: false)
        await world.manager.enableNow("memory") { throw Boom() }
        await untilObserved { !store.isRemoved(.memory) }
        XCTAssertEqual(world.manager.loadError, Boom().errorDescription)
    }

    func testTryThatNeedsDigestsBringsItBack() async throws {
        let slack: (ModuleWorld) -> Void = { $0.connected = .init(slack: true) }
        for id in [ModuleID.people, .tracks, .trackMyThreads] {
            let (store, world, _) = try await ready(off: ["slack-digests", "stream-digests"], slack)
            XCTAssertNil(store.tryNote(id), "Digests is there")
            let removed = await pressRemove(store, .digests, withDependents: false)
            XCTAssertEqual(removed, .removed)
            XCTAssertEqual(store.tryModule(id), .turnOn(["slack-digests"]))
            XCTAssertEqual(store.tryNote(id), "Try also brings back Digests.")
            XCTAssertNil(store.tryNote(.meetings))

            await store.runTry(id)
            await untilObserved { !store.isRemoved(.digests) }
            XCTAssertTrue(world.cli.isOn("slack-digests"))
            XCTAssertEqual(store.presence(.digests), .gettingReady)
        }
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
