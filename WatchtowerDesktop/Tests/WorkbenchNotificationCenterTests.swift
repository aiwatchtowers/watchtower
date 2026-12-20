import XCTest
import GRDB
import UserNotifications
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

final class RecordingWorkbenchNotifier: WorkbenchNotifying, @unchecked Sendable {
    private(set) var sent: [WorkbenchNotice] = []
    /// What went to the phone only: (kind, request identifier).
    private(set) var emitted: [(kind: NotificationKind, key: String)] = []
    func sendWorkbenchNotice(_ notice: WorkbenchNotice) { sent.append(notice) }
    func emitOnly(kind: NotificationKind, request: UNNotificationRequest) { emitted.append((kind, request.identifier)) }
}

/// Fails one named project's read and delegates every other one to the real
/// reader, so a test can pin that one project's error never skips the rest
/// of the poll (T18).
struct FailingWorkbenchActivityReader: WorkbenchActivityReading {
    struct Boom: Error {}
    let failingWorkbenchID: Int64
    func snapshot(_ db: Database, project: Workbench, afterAgentCommentID: Int64) throws -> WorkbenchNotificationPolicy.Snapshot {
        if project.id == failingWorkbenchID { throw Boom() }
        return try DefaultWorkbenchActivityReader().snapshot(db, project: project, afterAgentCommentID: afterAgentCommentID)
    }
}

/// Holds every project read until released, telling the test once it is
/// inside one (board #593: a stop arriving mid-read).
final class HeldWorkbenchActivityReader: WorkbenchActivityReading, @unchecked Sendable {
    let entered: AsyncStream<Void>
    private let enteredContinuation: AsyncStream<Void>.Continuation
    private let release = DispatchSemaphore(value: 0)

    init() {
        (entered, enteredContinuation) = AsyncStream<Void>.makeStream()
    }

    func open() { release.signal() }

    func snapshot(_ db: Database, project: Workbench, afterAgentCommentID: Int64) throws -> WorkbenchNotificationPolicy.Snapshot {
        enteredContinuation.yield()
        release.wait()
        return try DefaultWorkbenchActivityReader().snapshot(db, project: project, afterAgentCommentID: afterAgentCommentID)
    }
}

/// The Workbench rename keeps every persisted UserDefaults key byte for byte
/// (spec 2026-10-02 A1): a renamed key would silently reset layouts, panel
/// widths and board modes, and lose the notification watermark (a burst of
/// re-notifications). The `@AppStorage` panel keys in `WorkbenchesView` are
/// literals beside a comment saying the same.
@MainActor
final class WorkbenchPersistedKeysTests: XCTestCase {
    func testKeysKeepTheirPreRenameBytes() {
        XCTAssertEqual(WorkspaceLayout.key(workbenchID: 7), "projects.layout.7")
        XCTAssertEqual(TerminalSessionOrder.key(workbenchID: 7), "projects.sessionOrder.7")
        XCTAssertEqual(TerminalSessionOrder.key(workbenchID: nil), "projects.sessionOrder.standalone")
        XCTAssertEqual(WorkbenchNotificationCenter.snapshotKey(7), "projects.notificationSnapshot.7")
        XCTAssertEqual(NotificationForwarding.workbenchIDKey, "projectId")
    }

    func testBoardPreferencesKeepTheirPreRenameKeys() throws {
        let suite = "WorkbenchPersistedKeysTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set("kanban", forKey: "projects.boardMode.7")
        defaults.set(42, forKey: "projects.boardKanbanFilter.7")
        let prefs = WorkbenchBoardPreferences(workbenchID: 7, defaults: defaults)
        XCTAssertEqual(prefs.mode, .kanban, "a board mode saved before the rename still reads")
        XCTAssertEqual(prefs.boardScopeID, 42)
    }
}

@MainActor
final class WorkbenchNotificationCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var notifier: RecordingWorkbenchNotifier!
    private var projectID: Int64!
    private var targetID: Int64!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchNotificationCenterTests-\(UUID().uuidString)"))
        notifier = RecordingWorkbenchNotifier()
        (projectID, targetID) = try pool.write { d in
            let p = try TestDatabase.insertWorkbench(d)
            return (p, try TestDatabase.insertWorkbenchTarget(d, projectID: p, text: "Task 1"))
        }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeCenter(
        activityReader: WorkbenchActivityReading = DefaultWorkbenchActivityReader(),
        routes: TestNotificationRoutes = TestNotificationRoutes()
    ) -> WorkbenchNotificationCenter {
        WorkbenchNotificationCenter(
            dbPool: pool, notifier: notifier, activityReader: activityReader, defaults: defaults, routes: routes.store)
    }

    private func write(_ body: @escaping (Database) throws -> Void) async throws {
        try await pool.write { try body($0) }
    }

    func testFirstPollBaselinesSilentlyThenReportsWhatIsNew() async throws {
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, targetID: self.targetID) }
        let center = makeCenter()
        await center.poll()
        XCTAssertTrue(notifier.sent.isEmpty, "a project seen for the first time never replays its history")

        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, body: "Which queue?", targetID: self.targetID) }
        await center.poll()
        XCTAssertEqual(notifier.sent.map(\.title), ["Agent asks on Task 1"])
        await center.poll()
        XCTAssertEqual(notifier.sent.count, 1, "the watermark moved: no repeat")
    }

    func testWatermarkSurvivesRelaunch() async throws {
        await makeCenter().poll()
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, targetID: self.targetID) }
        await makeCenter().poll()   // a new center = a relaunched app, same defaults
        XCTAssertEqual(notifier.sent.count, 1)
        await makeCenter().poll()
        XCTAssertEqual(notifier.sent.count, 1)
    }

    func testOwnerCommentNeverNotifies() async throws {
        let center = makeCenter()
        await center.poll()
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, author: "owner", targetID: self.targetID) }
        await center.poll()
        XCTAssertTrue(notifier.sent.isEmpty)
    }

    /// Go hub 3 T9: a phone close the Go hub applied is an unclaimed status
    /// write (history actor `owner`) with no `recordOwnerWrite`; the history
    /// alone keeps it quiet. The agent's close, the control, is announced.
    func testAHubWrittenOwnerCloseIsNotAnnouncedWithoutOnOwnerWrite() async throws {
        let center = makeCenter()
        await center.poll()
        try await write { try $0.execute(sql: "UPDATE targets SET status = 'done' WHERE id = ?", arguments: [self.targetID]) }
        await center.poll()
        XCTAssertEqual(notifier.sent.map(\.title), [], "the owner's own phone edit is never announced")

        try await write {
            try $0.execute(sql: "UPDATE targets SET status = 'todo' WHERE id = ?", arguments: [self.targetID])
        }
        await center.poll()
        try await write {
            try $0.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'agent' WHERE id = ?", arguments: [self.targetID])
        }
        await center.poll()
        XCTAssertEqual(notifier.sent.map(\.title), ["Task 1 done"])
    }

    func testRouteOffOrPauseSendNothingButStillAdvanceTheWatermark() async throws {
        let routes = TestNotificationRoutes()
        let center = makeCenter(routes: routes)
        await center.poll()
        routes.route(.agentAsk, mac: false, phone: true)
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, targetID: self.targetID) }
        await center.poll()
        XCTAssertTrue(notifier.sent.isEmpty)
        XCTAssertEqual(notifier.emitted.map(\.kind), [.agentAsk],
                       "handed on for the phone; the service drops a hub-native kind (NotificationServiceGateTests)")

        routes.route(.agentAsk, mac: true, phone: true)
        routes.pauseMac(true)
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, targetID: self.targetID) }
        await center.poll()
        XCTAssertTrue(notifier.sent.isEmpty)

        routes.pauseMac(false)
        await center.poll()
        XCTAssertTrue(notifier.sent.isEmpty, "turning notifications back on never replays what happened while off")
    }

    func testRefusedTargetDoneIsEmittedForThePhone() async throws {
        let routes = TestNotificationRoutes(routes: [.agentTargetDone: NotificationRoute(mac: false, phone: true)])
        let center = makeCenter(routes: routes)
        await center.poll()
        try await write {
            try $0.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'agent' WHERE id = ?", arguments: [self.targetID])
        }
        await center.poll()
        XCTAssertTrue(notifier.sent.isEmpty, "the Mac route is off")
        XCTAssertEqual(notifier.emitted.map(\.kind), [.agentTargetDone])
    }

    /// Spec 2026-10-03 Part 8: a new open ask is announced once, routed to
    /// the session that filed it; the owner's answer is not announced.
    func testANewAskIsAnnouncedOnceAndItsAnswerIsNot() async throws {
        let center = makeCenter()
        await center.poll()
        let pid: Int64 = projectID
        let (session, ask) = try await pool.write { d -> (Int64, Int64) in
            let session = try TerminalSessionQueries.create(d, .init(projectID: pid, kind: .shell, title: "s", folderPath: "/tmp/acme")).id
            return (session, try TestDatabase.insertOwnerAsk(d, projectID: pid, sessionID: session, title: "Review the plan"))
        }
        await center.poll()
        XCTAssertEqual(notifier.sent.map(\.title), ["Agent asks: Review the plan"])
        XCTAssertEqual(notifier.sent.first?.route, WorkbenchRoute(projectID: projectID, pane: .terminal, subjectID: session, askID: ask))
        await center.poll()
        XCTAssertEqual(notifier.sent.count, 1, "still open: no repeat")

        try await write { try OwnerAskQueries.answer($0, askID: ask, projectID: self.projectID, with: OwnerAskAnswer()) }
        await center.poll()
        XCTAssertEqual(notifier.sent.count, 1, "the owner's own answer is not announced")
    }

    /// A workbench created in-app starts from an empty baseline, so an ask
    /// the agent files during setup is announced (re-pins `seedBaseline`).
    func testSeededBaselineReportsAnAskFiledRightAfterCreate() async throws {
        let center = makeCenter()
        let pid: Int64 = projectID
        let fetched = try await pool.read { try WorkbenchQueries.fetch($0, id: pid) }
        center.seedBaseline(project: try XCTUnwrap(fetched))
        try await write { _ = try TestDatabase.insertOwnerAsk($0, projectID: self.projectID, title: "Which stack?") }
        await center.poll()
        XCTAssertEqual(notifier.sent.map(\.title), ["Agent asks: Which stack?"])

        // Without a seed, the first poll baselines silently.
        notifier = RecordingWorkbenchNotifier()
        let other = try await pool.write { d -> Int64 in
            let p = try TestDatabase.insertWorkbench(d, name: "beta", folder: "/tmp/beta")
            _ = try TestDatabase.insertOwnerAsk(d, projectID: p)
            return p
        }
        await makeCenter().poll()
        XCTAssertTrue(notifier.sent.isEmpty, "workbench \(other) was discovered, not created: no replay")
    }

    /// A stop while a poll reads (board #593, the replaced center of a setup
    /// re-run): the poll then sends no notice, saves no snapshot and does
    /// not reload the list.
    func testStopMidPollSendsAndSavesNothing() async throws {
        await makeCenter().poll()   // the baseline
        let key = WorkbenchNotificationCenter.snapshotKey(projectID)
        let baseline = defaults.data(forKey: key)
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, body: "Which queue?", targetID: self.targetID) }
        let reader = HeldWorkbenchActivityReader()
        defer { reader.open() }
        let center = makeCenter(activityReader: reader)
        var reloaded = 0
        center.onPolled = { reloaded += 1 }
        var entered = reader.entered.makeAsyncIterator()
        let poll = Task { await center.poll() }
        _ = await entered.next()

        center.stop()
        reader.open()
        await poll.value

        XCTAssertTrue(notifier.sent.isEmpty, "no notice after the stop")
        XCTAssertEqual(defaults.data(forKey: key), baseline, "the snapshot and watermark stay")
        XCTAssertEqual(reloaded, 0, "no list reload after the stop")
    }

    func testPollReloadsTheProjectsList() async {
        let center = makeCenter()
        var reloaded = 0
        center.onPolled = { reloaded += 1 }
        await center.poll()
        XCTAssertEqual(reloaded, 1)
    }

    // T18: one project's read failing must not skip the others' polls (nor
    // abort the whole cycle's prune) — only that project stays unreported.
    func testOneProjectsFailingReadDoesNotSkipTheOthers() async throws {
        let (otherID, otherTarget) = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, name: "beta", folder: "/tmp/beta")
            return (p, try TestDatabase.insertWorkbenchTarget(d, projectID: p, text: "Other task"))
        }
        let center = makeCenter(activityReader: FailingWorkbenchActivityReader(failingWorkbenchID: projectID))
        await center.poll() // baseline both, projectID's read fails every time

        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: self.projectID, targetID: self.targetID) }
        try await write { _ = try TestDatabase.insertWorkbenchComment($0, projectID: otherID, targetID: otherTarget) }
        await center.poll()

        XCTAssertEqual(notifier.sent.map(\.title), ["Agent asks on Other task"],
                       "the healthy project is still reported despite the other one's read failing")
        XCTAssertNotNil(defaults.data(forKey: WorkbenchNotificationCenter.snapshotKey(otherID)),
                        "the healthy project's snapshot is still saved")
    }

    func testDeletedProjectSnapshotIsPruned() async throws {
        let center = makeCenter()
        await center.poll()
        XCTAssertNotNil(defaults.data(forKey: WorkbenchNotificationCenter.snapshotKey(projectID)))
        try await write { try $0.execute(sql: "DELETE FROM projects WHERE id = ?", arguments: [self.projectID]) }
        await center.poll()
        XCTAssertNil(defaults.data(forKey: WorkbenchNotificationCenter.snapshotKey(projectID)))
    }
}
