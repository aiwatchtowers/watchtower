import GRDB
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Workbench tab's list and menu (spec §4.2, §13 B2) over the demo seed.
@MainActor
final class WorkbenchWiringTests: XCTestCase {
    private let now = Date()

    private func card(_ id: Int64) throws -> WorkbenchCardModel {
        let snapshot = try demoSnapshot(now: now)
        return WorkbenchCardModel(try XCTUnwrap(snapshot.workbench(id)))
    }

    // MARK: - Level 1: the list

    func testTheListOrdersByLatestSessionActivity() throws {
        let snapshot = try demoSnapshot(now: now)
        XCTAssertEqual(snapshot.orderedWorkbenches.map(\.name), ["Acme", "Acme Website", "Notes"])
    }

    func testACardShowsFolderBranchWaitingCountsAndProgress() throws {
        let acme = try card(DemoSeed.acmeID)
        XCTAssertEqual(acme.folder, "~/Projects/acme")
        XCTAssertEqual(acme.branch, "main")
        XCTAssertEqual(acme.waitingCount, 3)
        XCTAssertEqual(acme.stateCounts.map(\.text), [
            "3 working", "1 waiting for you", "1 needs approval", "2 finished", "1 failed", "1 stopped"
        ])
        XCTAssertEqual(try XCTUnwrap(acme.progress), 1.0 / 10.0, accuracy: 0.0001)
        XCTAssertEqual(acme.doneLine, "1/10 done")
        XCTAssertEqual(acme.pills.map(\.text), ["3 waiting", "1 error"])
        XCTAssertEqual(try card(DemoSeed.websiteID).pills.map(\.text), [], "a working workbench is not idle")
    }

    func testAZeroOfZeroBoardHasNoProgressBar() throws {
        let notes = try card(DemoSeed.notesID)
        XCTAssertNil(notes.progress)
        XCTAssertEqual(notes.doneLine, "No targets", "0 of 0 draws no bar and says so")
        XCTAssertTrue(notes.stateCounts.isEmpty)
        XCTAssertEqual(notes.pills.map(\.text), ["idle"])
    }

    /// #1788: the badge is on Now, where the asks are answered, and counts
    /// what Now's Waiting for you lists: open asks plus pending permission
    /// requests. Workbench and Calendar carry none.
    func testTheNowTabBadgeCountsAsksAndPermissionRequests() throws {
        let snapshot = try demoSnapshot(now: now)
        XCTAssertEqual(snapshot.openAskCount, snapshot.openAsks().count + snapshot.pendingPermissions.count)
        XCTAssertEqual(RootTabView.Tab.inbox.badge(waitingCount: snapshot.openAskCount), snapshot.openAskCount)
        XCTAssertEqual(RootTabView.Tab.workbench.badge(waitingCount: 3), 0)
        XCTAssertEqual(RootTabView.Tab.apps.badge(waitingCount: 3), 0)
        XCTAssertEqual(RootTabView.Tab.inbox.badge(waitingCount: 0), 0)
    }

    func testADetachedHeadReadsAsDetached() throws {
        let detached = WorkbenchCardModel(try mirror(Workbench.self, DemoSeed.JSON.workbench(9, ["branch": "", "detached": true])))
        XCTAssertEqual(detached.branch, "detached")
    }

    // MARK: - Level 2: the menu

    func testZeroSessionsShowNoSessionsYet() throws {
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.notesID, snapshot: try demoSnapshot(now: now), now: now, asOf: nil))
        XCTAssertTrue(menu.sections.isEmpty)
        XCTAssertTrue(menu.older.isEmpty)
        XCTAssertEqual(menu.sessionsEmptyText, "No sessions yet")
        XCTAssertTrue(menu.unattachedAsks.isEmpty)
    }

    func testTheMenuSublineAndWaitingStack() throws {
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: try demoSnapshot(now: now), now: now, asOf: nil))
        XCTAssertEqual(menu.title, "Acme")
        XCTAssertEqual(menu.branch, "main")
        XCTAssertEqual(menu.boardCounts.map(\.text), ["5 in progress", "3 todo", "1 blocked"])
        XCTAssertEqual(menu.boardCounts.map(\.tone), [.blue, .secondary, .red])
        XCTAssertTrue(menu.boardCounts.allSatisfy { $0.role == .status })
        XCTAssertNil(menu.sessionsEmptyText)
        XCTAssertTrue(menu.unattachedAsks.isEmpty, "every demo ask has its session in the list")
        XCTAssertEqual(menu.closedLabel, "3 closed", "the DisclosureGroup draws the only disclosure mark")
        XCTAssertEqual(menu.closedAsks.map(\.id), [107, 106, 105])
    }

    func testAnAskWithoutItsSessionStillWaits() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.asks.append(try mirror(OwnerAsk.self, DemoSeed.JSON.ask(120, workbench: DemoSeed.acmeID, [
            "kind": "question", "title": "Rename the board?", "created_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-60))
        ])))
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: nil))
        XCTAssertEqual(menu.unattachedAsks.map(\.id), [.ask(120)])
        XCTAssertEqual(menu.unattachedAsks.first?.kindLabel, "Question", "words, not codes (design pass N4)")
    }

    func testAnUnknownWorkbenchHasNoMenu() throws {
        XCTAssertNil(WorkbenchMenuModel(workbenchID: 999, snapshot: try demoSnapshot(now: now), now: now, asOf: nil))
    }

    // MARK: - Replica read

    /// The snapshot reads what the hydrator stored; an undecodable record is
    /// skipped, never a failed screen.
    func testTheSnapshotReadsTheHydratedDemoAndSkipsABadRecord() async throws {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport, .demo)
        try await DemoSeed.load(into: hub, now: now)
        try await hub.save([
            CloudRecordFactory.record(for: SliceRecord(kind: .workbench, id: "99", modifiedAt: now, payload: Data("{}".utf8)))
        ])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let model = WorkbenchReplicaModel()
        model.start(store: store)
        try await poll { model.snapshot.workbenches.count == 3 }
        XCTAssertEqual(model.snapshot.sessions.count, 13)
        XCTAssertEqual(model.snapshot.asks.count, 6)
        XCTAssertEqual(model.snapshot.targets.count, 18)
        XCTAssertEqual(model.snapshot.comments.count, 3)
        XCTAssertEqual(model.snapshot.heartbeat?.macName, DemoSeed.macName)
        XCTAssertEqual(model.snapshot.skippedRecords, [.workbench: 1])
    }

    /// A replica write the Workbench slices do not read publishes no new
    /// snapshot, and the tab badge's count is set only when it changes, so
    /// the tab bar is not re-rendered on every write.
    func testTheModelPublishesOnlyRealChangesAndTheBadgeOnlyItsOwn() async throws {
        let store = try makePoolStore()
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport)
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        try await hub.save(try DemoSeed.workbenchRecords(now: now))
        _ = try await hydrator.hydrateOnce()
        let model = WorkbenchReplicaModel()
        model.start(store: store)
        try await poll { model.snapshot.workbenches.count == 3 }
        XCTAssertEqual(model.waitingCount, 3)
        let published = PublishedValues(WorkbenchReplicaModel.observation(store: store).values(in: store.reader))
        defer { published.cancel() }
        try await poll({ published.values.count == 1 }, "the initial value was not published")
        XCTAssertEqual(published.values.first?.workbenches.count, 3)
        let badgeSets = ObservedSetCounter { _ = model.waitingCount }
        // A sibling observation proves the unrelated write was seen.
        let sentinel = CalendarReplicaModel()
        sentinel.start(store: store)

        try await hub.save(try DemoSeed.calendarRecords(now: now))
        _ = try await hydrator.hydrateOnce()
        try await poll { !sentinel.snapshot.events.isEmpty }

        try await hub.save([try DemoSeed.record(kind: .workbench, id: 98, json: DemoSeed.JSON.workbench(98), modifiedAt: now)])
        _ = try await hydrator.hydrateOnce()
        try await poll({ published.values.count >= 2 }, "the new workbench was not published")
        XCTAssertEqual(published.values.dropFirst().first?.workbenches.count, 4, "a calendar write must not republish the Workbench snapshot")
        try await poll { model.snapshot.workbenches.count == 4 }
        XCTAssertEqual(badgeSets.count, 0, "a new workbench leaves the open-ask count alone")

        try await hub.save([try DemoSeed.record(
            kind: .ownerAsk, id: 199, json: DemoSeed.JSON.ask(199, workbench: 98), modifiedAt: now
        )])
        _ = try await hydrator.hydrateOnce()
        try await poll { model.waitingCount == 4 }
        XCTAssertEqual(badgeSets.count, 1)
    }
}
