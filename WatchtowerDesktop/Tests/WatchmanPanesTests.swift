import AppKit
import GRDB
import SwiftUI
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
    private func page(observing: Bool = true, reply: String = "") async throws -> Page {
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
        let center = WatchmanCenter(runner: FakeCLIRunner(stdout: Data(reply.utf8))) { try await time.sleep($0) }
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

    // MARK: - What the owner reads in the view

    nonisolated private static let progressReply = """
        {"ok":true,"progress":{"target_id":1,"met":0,"total":1,"merged":0,"tasks":0,"running":0,"rounds_today":0,
        "decisions":0,"corrections":0,"items":[],"timeline":[]}}
        """

    nonisolated private static func decision(_ id: Int64, in session: Int64, of goal: Int64) -> WatchmanItem {
        let at = Date(timeIntervalSince1970: 1_796_895_600)
        return WatchmanItem(id: id, sessionID: session, targetID: goal, outcome: "answered", question: "Ship?", choice: "Yes",
                            rationale: "", confidence: "low", createdAt: at, decidedAt: at, feedback: "")
    }

    /// The center's reads for the view, as the app wires them; decision 5 is older than the panel's list.
    private func wireReads(_ p: Page) {
        let (pool, goal, first) = (p.pool, p.goal, p.first)
        p.center.readPanel = { id in try await pool.read { try WatchmanSessionSnapshot.read($0, session: id) } }
        p.center.readItem = { Self.decision($0, in: first, of: goal) }
    }

    /// Progress and a decision's detail stay open at a move, with nothing to load: the goal is the same.
    func testAnOpenProgressAndDecisionGoWithTheView() async throws {
        let p = try await page(reply: Self.progressReply)
        wireReads(p)
        let (goal, first, second) = (p.goal, p.first, p.second)
        p.show(.session(first))
        let old = WatchmanSessionView.model(p.center, session: first)
        await old.load()
        await old.readProgress()
        await old.open(.decision(5))?.value
        old.openProgress()
        XCTAssertEqual(old.route, .decision(5))

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        let new = WatchmanSessionView.model(p.center, session: second)
        XCTAssertEqual(new.sessionID, second)
        for _ in 0..<2 {
            XCTAssertEqual(new.phase, .ready)
            XCTAssertTrue(new.showsProgress)
            XCTAssertNotNil(new.progress)
            XCTAssertEqual(new.route, .decision(5))
            XCTAssertNotNil(new.decision(5))
            await new.load() // the new session's own read changes none of it
        }
        XCTAssertEqual(new.panel?.targetID, goal)

        let journal = WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        p.center.journal = { journal }
        new.correct(try XCTUnwrap(new.decision(5)))
        XCTAssertEqual(journal.correcting?.origin, second, "Correct… opens over the view that is there now")
    }

    /// Two goals' views change places: each takes its own model.
    func testTwoViewsChangePlaces() async throws {
        let p = try await page()
        wireReads(p)
        let (one, two) = (WatchmanSessionView.model(p.center, session: p.first), WatchmanSessionView.model(p.center, session: p.second))
        p.center.openViews.follow([p.first: p.second, p.second: p.first]) { WatchmanSessionView.deps(p.center, session: $0) }
        XCTAssertTrue(WatchmanSessionView.model(p.center, session: p.second) === one)
        XCTAssertTrue(WatchmanSessionView.model(p.center, session: p.first) === two)
        XCTAssertEqual([one.sessionID, two.sessionID], [p.second, p.first])
    }

    /// The pane on screen: SwiftUI makes the view anew for the new session over the same model, and the view that
    /// leaves closes nothing of it.
    func testTheViewOnScreenKeepsItsPlaceAcrossAMove() async throws {
        let p = try await page(reply: Self.progressReply)
        wireReads(p)
        let (pool, goal, first, second) = (p.pool, p.goal, p.first, p.second)
        let engines = EmbeddedChatCenter { makeSurfaceEngine($0, dbPool: pool, ai: ScriptedAIService(), gate: $1) }
        let chats = WatchmanChats(find: { _ in 1 }, make: { target, conversation in
            WatchmanChat(targetID: target, conversationID: conversation, dbPool: pool, center: engines, writes: .fake(pool),
                         decide: { _, _ in nil }, lockHeld: { _ in false })
        })
        p.center.chats = chats
        p.show(.session(first))
        let (window, host) = try await hosted(p)
        defer { window.close() }
        weak var shown = WatchmanSessionView.model(p.center, session: first)
        try XCTUnwrap(shown, "the view on screen holds it").openProgress()
        await untilObserved { shown?.progress != nil && shown?.isFollowed == true }

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        try await settle(host)
        let after = WatchmanSessionView.model(p.center, session: second)
        XCTAssertTrue(after === shown)
        XCTAssertTrue(after.showsProgress)
        XCTAssertNil(after.progressError)
        XCTAssertTrue(after.isFollowed, "the view that left does not close the chat of the one that came")
        XCTAssertNotNil(chats.opened(target: goal))
    }

    /// Two windows on one session share its model and its chat: one window closed, the other's chat is still looked at.
    func testAClosedWindowLeavesTheOthersChatFollowed() async throws {
        let p = try await page(reply: Self.progressReply)
        wireReads(p)
        let pool = p.pool
        let engines = EmbeddedChatCenter { makeSurfaceEngine($0, dbPool: pool, ai: ScriptedAIService(), gate: $1) }
        p.center.chats = WatchmanChats(find: { _ in 1 }, make: { target, conversation in
            WatchmanChat(targetID: target, conversationID: conversation, dbPool: pool, center: engines, writes: .fake(pool),
                         decide: { _, _ in nil }, lockHeld: { _ in false })
        })
        p.show(.session(p.first))
        let (one, _) = try await hosted(p)
        defer { one.close() }
        let (two, _) = try await hosted(p)
        defer { two.close() }
        weak var shown = WatchmanSessionView.model(p.center, session: p.first)
        await untilObserved { shown?.progress != nil && shown?.isFollowed == true }

        two.contentView = nil
        try await settle(try XCTUnwrap(one.contentView))
        XCTAssertEqual(shown?.isFollowed, true, "the window still open follows its chat")
        one.contentView = nil
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertNotEqual(shown?.isFollowed, true, "no window is left")
    }

    /// Two goals in a split, `first` and `second` each on its own; `third` on a task of the second goal when asked for.
    private func twoGoals(_ p: Page, third: Bool) async throws -> (goalB: Int64, third: Int64?) {
        let (project, goal, first, second) = (p.project, p.goal, p.first, p.second)
        let made = try await p.pool.write { db -> (Int64, Int64?) in
            let other = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: other, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", other)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: other)
            try TestDatabase.setSessionTarget(db, session: first, target: goal)
            try TestDatabase.setSessionTarget(db, session: second, target: other)
            return (other, third ? try Self.session(db, project: project, target: task) : nil)
        }
        await untilHeld(p, [first, second])
        p.show(.session(first), .session(second))
        XCTAssertEqual(p.slots, [.sessionWatchman(first), .sessionWatchman(second)])
        return made
    }

    /// The workbench's real panes in a window, drawn: its layout moves them, as in the app.
    private func hosted(_ p: Page) async throws -> (NSWindow, NSView) {
        let project = try await p.pool.read { [id = p.project] in try XCTUnwrap(WorkbenchQueries.fetch($0, id: id)) }
        let appState = AppState(workbenchDefaults: p.defaults)
        let host = NSHostingView(rootView: WorkspaceAreaView(vm: p.vm, project: project).environment(appState))
        host.frame = NSRect(x: 0, y: 0, width: 1400, height: 500)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        try await settle(host)
        return (window, host)
    }

    private func settle(_ host: NSView) async throws {
        for _ in 0..<20 {
            host.layoutSubtreeIfNeeded()
            try await Task.sleep(for: .milliseconds(20))
        }
    }

    /// Two goals in a split move in one reading. `change` rebinds the sessions; `after` is the session and the goal of
    /// each pane then. The first goal is read at Progress, the second at its criterion.
    private func checkSplit(
        third: Bool = false,
        change: @escaping @Sendable (Database, Page, _ goalB: Int64) throws -> Void,
        after: (Page, _ goalB: Int64, _ third: Int64?) -> [(session: Int64, goal: Int64)]
    ) async throws {
        let p = try await page(reply: Self.progressReply)
        wireReads(p)
        let (goalB, thirdID) = try await twoGoals(p, third: third)
        let (window, host) = try await hosted(p)
        defer { window.close() }
        let model = { (session: Int64) in WatchmanSessionView.model(p.center, session: session) }
        await untilObserved { model(p.first).progress != nil && model(p.second).progress != nil }
        model(p.first).openProgress()
        let criterion = try XCTUnwrap(model(p.second).panel?.criteria.first?.id)
        model(p.second).open(.criterion(criterion))

        let panes = after(p, goalB, thirdID)
        try await p.write { try change($0, p, goalB) }
        await untilObserved { panes.allSatisfy { p.center.armings?[$0.session]?.goalTarget == $0.goal } }
        XCTAssertEqual(p.slots, panes.map { .sessionWatchman($0.session) })
        try await settle(host)
        for pane in panes {
            let shown = model(pane.session)
            XCTAssertEqual(shown.sessionID, pane.session)
            XCTAssertEqual(shown.panel?.targetID, pane.goal)
            XCTAssertEqual(shown.showsProgress, pane.goal == p.goal)
            XCTAssertEqual(shown.route, pane.goal == p.goal ? .status : .criterion(criterion))
        }
        // Which model the view on screen holds: it opens a pressed notice's task there, or sends one of another goal
        // to the Board.
        for pane in panes {
            p.vm.watchmanTasks[pane.session] = pane.goal
            await untilObserved { p.vm.watchmanTasks.isEmpty }
            try await settle(host)
            XCTAssertEqual(model(pane.session).route, .task(pane.goal))
            // The Board took a pane: no view may be left to wait for.
            guard p.vm.boardFocus[p.project] == nil else {
                return XCTFail("the view of session \(pane.session) shows another goal")
            }
        }
    }

    func testTwoGoalsOfASplitChangePlacesOnScreen() async throws {
        try await checkSplit(change: { db, p, goalB in
            try TestDatabase.setSessionTarget(db, session: p.first, target: goalB)
            try TestDatabase.setSessionTarget(db, session: p.second, target: p.goal)
        }, after: { p, goalB, _ in [(p.second, p.goal), (p.first, goalB)] })
    }

    /// The first goal goes to the second session, the second goal to a third one.
    func testTwoGoalsOfASplitMoveInAChainOnScreen() async throws {
        try await checkSplit(third: true, change: { db, p, _ in
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: p.project, parentID: p.goal)
            try TestDatabase.setSessionTarget(db, session: p.first, target: task)
            try TestDatabase.setSessionTarget(db, session: p.second, target: p.goal)
        }, after: { p, goalB, third in [(p.second, p.goal), (third ?? 0, goalB)] })
    }

    /// The second session leaves its goal, which nobody takes, for the first one: its pane shows that goal's place.
    func testASessionThatLeavesItsGoalShowsTheOneItTook() async throws {
        try await checkSplit(change: { db, p, _ in
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: p.project, parentID: p.goal)
            try TestDatabase.setSessionTarget(db, session: p.first, target: task)
            try TestDatabase.setSessionTarget(db, session: p.second, target: p.goal)
        }, after: { p, _, _ in [(p.second, p.goal)] })
    }

    /// A chat is there to show at once while a view has it open, and only then.
    func testAnOpenChatIsFoundWithoutWaiting() async throws {
        let p = try await page()
        let pool = p.pool
        let engines = EmbeddedChatCenter { makeSurfaceEngine($0, dbPool: pool, ai: ScriptedAIService(), gate: $1) }
        let chats = WatchmanChats(find: { _ in 1 }, make: { target, conversation in
            WatchmanChat(targetID: target, conversationID: conversation, dbPool: pool, center: engines, writes: .fake(pool),
                         decide: { _, _ in nil }, lockHeld: { _ in false })
        })
        XCTAssertNil(chats.opened(target: p.goal))
        let chat = try await chats.chat(target: p.goal)
        XCTAssertTrue(chats.opened(target: p.goal) === chat)
        XCTAssertNil(chats.opened(target: p.goal + 1))
    }

    /// A workbench not opened in this run: its stored view goes to the new umbrella all the same.
    func testAStoredViewOfAWorkbenchNotOpenedFollows() async throws {
        let p = try await page()
        let (goal, first, second) = (p.goal, p.first, p.second)
        var stored = WorkspaceLayout.default
        stored.primary = .sessionWatchman(first)
        p.defaults.set(try JSONEncoder().encode(stored), forKey: WorkspaceLayout.key(workbenchID: p.project))

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        XCTAssertEqual(p.saved, [.sessionWatchman(second)])
    }

    /// The write of a correction fails after the view moved: the sheet is over the new view, its text in it.
    func testACorrectionThatFailsToSaveStaysOverTheMovedView() async throws {
        struct Broken: LocalizedError { var errorDescription: String? { "database is locked" } }
        let p = try await page()
        let (goal, first, second) = (p.goal, p.first, p.second)
        let gate = HeldGate()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { _ in
            await gate.pass()
            throw Broken()
        }
        let journal = WatchmanJournalViewModel(read: { .init(nights: [], deciding: []) }, actions: actions)
        p.center.journal = { journal }
        p.show(.session(first))
        journal.know([Self.decision(5, in: first, of: goal)])
        journal.beginCorrect(5, origin: first)
        journal.correcting?.text = "Only after the tests"
        let sending = Task { await journal.sendCorrection() }
        await untilObserved { journal.correcting?.saving == true }

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        gate.release()
        await sending.value
        let sheet = journal.correctSheet(of: second).wrappedValue
        XCTAssertEqual(sheet?.text, "Only after the tests")
        XCTAssertEqual(sheet?.error, "Couldn't save: database is locked")
        XCTAssertNil(journal.correctSheet(of: first).wrappedValue)
    }

    /// A notice's task waits for the goal's view to open: the view that opens is the new umbrella's.
    func testAPressedNoticesTaskGoesWithTheView() async throws {
        let p = try await page()
        let (goal, first, second) = (p.goal, p.first, p.second)
        p.show(.session(first))
        p.vm.watchmanTasks[first] = 77

        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        XCTAssertNil(p.vm.takeWatchmanTask(sessionID: first))
        XCTAssertEqual(p.vm.takeWatchmanTask(sessionID: second), 77)
    }

    /// The goal moves while the notice's session is being opened: no view is there to take the task, so the Board has
    /// it, and no later visit to the new umbrella jumps to it.
    func testANoticeWhoseGoalMovesWhileItOpensGoesToTheBoard() async throws {
        let p = try await page()
        let (goal, first, second, project) = (p.goal, p.first, p.second, p.project)
        let task = try await p.pool.read {
            try XCTUnwrap(Int64.fetchOne($0, sql: "SELECT target_id FROM terminal_sessions WHERE id = ?", arguments: [first]))
        }
        let gate = HeldGate()
        let read = p.vm.readWorkbenchSessions
        p.vm.readWorkbenchSessions = { id in
            await gate.pass()
            return try await read(id)
        }
        let opening = p.vm.reveal(WorkbenchRoute(projectID: project, pane: .task, subjectID: task))
        await untilObserved { !p.vm.watchmanTasks.isEmpty }
        try await p.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await untilHeld(p, [second])
        gate.release()
        await opening?.value
        XCTAssertNil(p.vm.takeWatchmanTask(sessionID: second))
        XCTAssertEqual(p.vm.boardFocus[project], task)
    }
}
