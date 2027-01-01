import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The workbench's panes as the arming in the database moves (spec 2026-12-31-watchman-sub-sessions-view §1); the
/// layout's own rules are in `WorkspaceLayoutTests`.
@MainActor
final class WatchmanPanesTests: XCTestCase {
    /// One workbench with an armed goal, `first` and `second` on a task of it, `first` showing its Watchman view.
    private struct Page {
        let pool: DatabasePool
        let defaults: UserDefaults
        let center: WatchmanCenter
        let vm: WorkbenchesViewModel
        let project: Int64
        let goal: Int64
        let first: Int64
        let second: Int64

        @MainActor var slots: [WorkspacePane] { vm.layout(projectID: project).slots }
        var saved: [WorkspacePane] {
            WorkspaceLayout.decode(defaults.data(forKey: WorkspaceLayout.key(workbenchID: project))).slots
        }

        @MainActor
        func show(_ primary: WorkspacePane, _ secondary: WorkspacePane? = nil) {
            var layout = WorkspaceLayout.default
            (layout.primary, layout.secondary) = (primary, secondary)
            vm.setLayout(layout, projectID: project)
        }

        func write(_ change: @escaping @Sendable (Database) throws -> Void) async throws {
            try await pool.write(change)
        }
    }

    nonisolated private static func session(_ db: Database, project: Int64, target: Int64) throws -> Int64 {
        let id = try TerminalSessionQueries.create(db, .init(
            projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
            agentSessionID: UUID().uuidString.lowercased())).id
        try TestDatabase.setSessionTarget(db, session: id, target: target)
        return id
    }

    /// `observing`: the arming is read before this returns.
    private func page(observing: Bool = true) async throws -> Page {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let suite = "WatchmanPanesTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { UserDefaults().removePersistentDomain(forName: suite) }
        let (project, goal, first, second) = try await pool.write { db -> (Int64, Int64, Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", goal)
            return (project, goal, try Self.session(db, project: project, target: task),
                    try Self.session(db, project: project, target: task))
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let time = StepSleep()
        let center = WatchmanCenter(runner: FakeCLIRunner()) { try await time.sleep($0) }
        vm.watchman = center
        let page = Page(pool: pool, defaults: defaults, center: center, vm: vm, project: project, goal: goal,
                        first: first, second: second)
        if observing { await observe(page) }
        return page
    }

    private func observe(_ page: Page) async {
        page.center.observeArming(pool: page.pool)
        await untilObserved { page.center.armings != nil }
    }

    /// Waits for a reading in which `id` shows the goal's view: true under any rule for the panes.
    private func untilHeld(_ page: Page, _ ids: Set<Int64>) async {
        await untilObserved { page.center.heldSessions == ids }
    }

    func testAnOpenViewFollowsItsGoalByABindAndByAHandOver() async throws {
        let p = try await page()
        let (goal, first, second) = (p.goal, p.first, p.second)
        p.show(.board, .session(first))
        XCTAssertEqual(p.slots, [.board, .sessionWatchman(first)])

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        XCTAssertEqual(p.slots, [.board, .sessionWatchman(second)], "bound to the goal's own target")
        XCTAssertEqual(p.saved, p.slots)

        try await p.write { try TestDatabase.armWatchman($0, "session", first) }
        await untilHeld(p, [first])
        XCTAssertEqual(p.slots, [.board, .sessionWatchman(first)], "handed over itself")
        XCTAssertEqual(p.saved, p.slots)
    }

    /// The hand-over was never saved for a workbench whose layout was not read yet: what its page shows still follows.
    func testAViewShownButNotSavedFollows() async throws {
        let p = try await page(observing: false)
        let (goal, first, second) = (p.goal, p.first, p.second)
        var stored = WorkspaceLayout.default
        stored.show(.session(first))
        p.defaults.set(try JSONEncoder().encode(stored), forKey: WorkspaceLayout.key(workbenchID: p.project))
        await observe(p)
        await p.vm.loadSessions(projectID: p.project)
        XCTAssertEqual(p.saved, [.session(first)])
        XCTAssertEqual(p.slots, [.sessionWatchman(first)])

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        XCTAssertEqual(p.slots, [.sessionWatchman(second)])
    }

    /// Files stands in the place of the goal's view: its last file closed, the view that comes back is the goal's.
    func testTheViewFilesReplacedFollowsToo() async throws {
        let p = try await page()
        let (goal, first, second) = (p.goal, p.first, p.second)
        p.show(.session(first))
        p.show(.files)
        XCTAssertEqual(p.vm.filesReplacedPanes[p.project], .sessionWatchman(first))

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        XCTAssertEqual(p.slots, [.files])
        XCTAssertEqual(p.vm.filesReplacedPanes[p.project], .sessionWatchman(second))
    }

    /// A correction being written over the view: its sheet and text go with the view, and the old pane's sheet closing
    /// does not drop them. One opened elsewhere is not touched.
    func testACorrectionBeingWrittenGoesWithTheView() async throws {
        let p = try await page()
        let (goal, first, second) = (p.goal, p.first, p.second)
        let journal = WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        p.center.journal = { journal }
        p.show(.session(first))
        journal.correcting = .init(id: 5, question: "Ship?", choice: nil, note: "", origin: first, text: "Only after the tests")

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        journal.correctSheet(of: first).wrappedValue = nil
        XCTAssertEqual(journal.correctSheet(of: second).wrappedValue?.text, "Only after the tests")

        journal.correcting?.origin = nil
        try await p.write { try TestDatabase.armWatchman($0, "session", first) }
        await untilHeld(p, [first])
        XCTAssertNotNil(journal.correctSheet(of: nil).wrappedValue, "the journal's own sheet stays there")
    }

    /// The umbrella finishes, not moves: its own pane is its terminal again, the next session's becomes the view.
    func testAFinishedUmbrellasPaneDoesNotFollow() async throws {
        let p = try await page()
        let (first, second) = (p.first, p.second)
        p.show(.session(first), .session(second))
        XCTAssertEqual(p.slots, [.sessionWatchman(first), .session(second)])
        try await p.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T03:00:00Z' WHERE id = ?", arguments: [first])
        }
        await untilHeld(p, [second])
        XCTAssertEqual(p.slots, [.session(first), .sessionWatchman(second)])
    }

    /// The goal is taken back: both sessions keep their own panes.
    func testTakeBackGivesEachSessionItsOwnPane() async throws {
        let p = try await page()
        p.show(.session(p.first), .session(p.second))
        try await p.write { try $0.execute(sql: "DELETE FROM watchman_arming") }
        await untilHeld(p, [])
        XCTAssertEqual(p.slots, [.session(p.first), .session(p.second)])
    }

    /// Nobody knows who has a session before the first read: the stored panes stay, whatever they are.
    func testStoredPanesStayUntilTheArmingIsRead() async throws {
        let p = try await page(observing: false)
        let (first, second) = (p.first, p.second)
        for panes: [WorkspacePane] in [[.sessionWatchman(second)], [.sessionWatchman(second), .session(first)]] {
            p.show(panes[0], panes.dropFirst().first)
            p.vm.keepWatchmanPanes()
            XCTAssertEqual(p.slots, panes)
            XCTAssertEqual(p.saved, panes)
        }
        await observe(p)
        XCTAssertEqual(p.slots, [.session(second), .sessionWatchman(first)], "an older build's view of a covered session goes")
        XCTAssertEqual(p.saved, p.slots)
    }

    /// A goal under the armed one is reached while the outer arming goes on, so its sessions are still Watchman's: a
    /// stored view of one that another shows the goal for does not stay beside that view.
    func testAReachedNestedGoalHasOneView() async throws {
        let p = try await page(observing: false)
        let (project, goal) = (p.project, p.goal)
        let nested = try await p.pool.write { db -> [Int64] in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met"])
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T16:05:00Z' WHERE target_id = ?", arguments: [target])
            return try (0..<2).map { _ in try Self.session(db, project: project, target: target) }
        }
        p.show(.sessionWatchman(nested[0]), .sessionWatchman(nested[1]))
        await observe(p)
        XCTAssertEqual(p.center.armedState(sessionID: nested[1]).umbrella, nested[0])
        XCTAssertTrue(p.center.reachedSessions.isSuperset(of: nested))
        XCTAssertEqual(p.slots, [.sessionWatchman(nested[0]), .session(nested[1])])
        XCTAssertEqual(p.saved, p.slots)
    }
}
