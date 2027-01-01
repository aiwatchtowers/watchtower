import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The sessions panel's keyboard as the view model serves it (board #480,
/// spec 2026-10-12-sessions-panel-design §4.4): the cursor, ⌘⌫ with or
/// without the confirmation, the neighbour after a delete, Esc and the
/// toast's batch. No subprocess is spawned: the terminal center runs fake
/// processes; the Undo window never ends on its own (cancelled in tearDown).
@MainActor
final class WorkbenchesViewModelPanelCursorTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var center: TerminalCenter!
    private var projectID: Int64 = 0
    private var models: [WorkbenchesViewModel] = []

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelPanelCursorTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt cursor \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        center = TerminalCenter { FakeTerminalSession(pid: 0) }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in true }
        models = []
        let path = folder.appendingPathComponent("acme").path
        try FileManager.default.createDirectory(atPath: path, withIntermediateDirectories: true)
        projectID = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: path) }
    }

    override func tearDown() async throws {
        for vm in models { vm.deleteCommitTask?.cancel() }
        models = []
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Harness

    private func makeVM() -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        // The Undo window stays open for the whole test.
        vm.deleteSleep = { try? await Task.sleep(for: $0 * 720) }
        models.append(vm)
        return vm
    }

    private func insertSession(_ title: String) async throws -> TerminalSession {
        let projectID = projectID
        let folderPath = folder.path
        return try await pool.write {
            try TerminalSessionQueries.create($0, .init(
                projectID: projectID, kind: .claude, title: title, folderPath: folderPath,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
    }

    /// Three sessions not running, listed newest first: C, B, A.
    private func threeRows(_ vm: WorkbenchesViewModel) async throws -> (TerminalSession, TerminalSession, TerminalSession) {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        await page(vm)
        XCTAssertEqual(vm.panelSections(projectID: projectID).visibleOrder, [c.id, b.id, a.id])
        return (a, b, c)
    }

    private func page(_ vm: WorkbenchesViewModel) async {
        await vm.reload()
        vm.selectedWorkbenchID = projectID
        await vm.loadSessions(projectID: projectID)
    }

    /// `session`'s panel row as the panel builds it.
    private func panelRow(
        _ session: TerminalSession,
        _ vm: WorkbenchesViewModel,
        actions: SessionRowActions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in })
    ) throws -> SessionsPanelSessionRow {
        let sections = vm.panelSections(projectID: projectID)
        let row = try XCTUnwrap((sections.main + sections.finished).first { $0.id == session.id })
        return SessionsPanelSessionRow(vm: vm, projectID: projectID, row: row, actions: actions, openAsks: 0,
                                       closedAsks: 0, hoveredRow: .constant(nil), panelHasKeyboard: false)
    }

    private func putOnScreen(_ session: TerminalSession, _ vm: WorkbenchesViewModel) {
        var layout = WorkspaceLayout.default
        layout.primary = .session(session.id)
        vm.setLayout(layout, projectID: projectID)
    }

    // MARK: - Tests

    /// ⌘⌫, the ✕ and a confirmed Delete… all move the cursor to the next
    /// row, else the previous one, so the owner clears in a row.
    func testDeleteMovesThePanelCursorToTheNeighbour() async throws {
        let vm = makeVM()
        let (a, b, c) = try await threeRows(vm)
        vm.panelCursor = b.id

        let intent = await vm.deleteAtPanelCursor(projectID: projectID)
        XCTAssertEqual(intent, .quick, "not running: deleted at once")
        XCTAssertEqual(vm.panelCursor, a.id, "⌘⌫: the next row")

        XCTAssertTrue(vm.isQuickDelete(a), "the ✕ shows and deletes at once")
        await vm.delete(a)
        XCTAssertEqual(vm.panelCursor, c.id, "✕ on the last row: the previous one")

        await vm.delete(c) // Delete… confirmed
        XCTAssertNil(vm.panelCursor, "nothing left")
        XCTAssertEqual(vm.pendingDeleteToast, "3 sessions deleted")
        let none = await vm.deleteAtPanelCursor(projectID: projectID)
        XCTAssertNil(none, "no cursor: ⌘⌫ does nothing")
    }

    /// A goal's sessions C (its umbrella), B and A folded under it, B on screen: ↑ ↓ and a delete go over the rows the
    /// panel shows, never to the hidden A or the fold's line.
    func testDeletingTheShownRowMovesTheCursorToAVisibleNeighbour() async throws {
        let vm = makeVM()
        let own = try await insertSession("Own")
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        await page(vm)
        let armings = Dictionary(uniqueKeysWithValues: [a, b, c].map { session in
            (session.id, WatchmanArmedState(
                arming: .viaTarget(since: nil), targets: [70], goal: .init(met: 0, total: 1), goalTarget: 70,
                umbrella: session.id == c.id ? nil : c.id, workbench: projectID))
        })
        let watchman = WatchmanCenter(runner: FakeCLIRunner(), armings: armings)
        vm.watchman = watchman
        putOnScreen(b, vm)
        XCTAssertEqual(vm.panelSections(projectID: projectID).visibleOrder, [c.id, b.id, own.id])

        vm.panelCursor = nil
        vm.enterPanelKeyboard(projectID: projectID)
        XCTAssertEqual(vm.panelCursor, b.id)
        vm.movePanelCursor(-1, projectID: projectID)
        XCTAssertEqual(vm.panelCursor, c.id)
        vm.movePanelCursor(1, projectID: projectID)
        XCTAssertEqual(vm.panelCursor, b.id)

        let intent = await vm.deleteAtPanelCursor(projectID: projectID)
        XCTAssertEqual(intent, .quick)
        XCTAssertEqual(vm.panelCursor, own.id)
        XCTAssertTrue(vm.panelSections(projectID: projectID).visibleOrder.contains(own.id))
        withExtendedLifetime(watchman) {}
    }

    /// Closing a fold with the cursor on a row it hides puts the cursor on the umbrella; the row on screen stays, and so
    /// does a cursor elsewhere.
    func testClosingAFoldTakesTheCursorFromAHiddenRow() async throws {
        let vm = makeVM()
        let (a, b, c) = try await threeRows(vm)
        let own = try await insertSession("Own")
        await vm.loadSessions(projectID: projectID)
        let armings = Dictionary(uniqueKeysWithValues: [a, b, c].map { session in
            (session.id, WatchmanArmedState(
                arming: .viaTarget(since: nil), targets: [70], goal: .init(met: 0, total: 1), goalTarget: 70,
                umbrella: session.id == c.id ? nil : c.id, workbench: projectID))
        })
        let watchman = WatchmanCenter(runner: FakeCLIRunner(), armings: armings)
        vm.watchman = watchman
        putOnScreen(b, vm)
        for (cursor, after) in [(a, c), (b, b), (c, c), (own, own)] {
            vm.setGoalFoldExpanded(true, goalTarget: 70, projectID: projectID)
            vm.panelCursor = cursor.id
            vm.setGoalFoldExpanded(false, goalTarget: 70, projectID: projectID)
            XCTAssertEqual(vm.panelCursor, after.id, cursor.title)
        }
        vm.panelCursor = nil
        vm.setGoalFoldExpanded(false, goalTarget: 70, projectID: projectID)
        XCTAssertNil(vm.panelCursor)
        withExtendedLifetime(watchman) {}
    }

    /// A live session whose agent may be working (no hook reported yet:
    /// running) is never deleted by ⌘⌫ alone: the page asks first.
    func testCommandDeleteOnAWorkingSessionAsksFirst() async throws {
        let vm = makeVM()
        let a = try await insertSession("Session A")
        await page(vm)
        await vm.showSession(id: a.id)
        XCTAssertTrue(center.liveIDs.contains(a.id))
        XCTAssertEqual(vm.sessionState(a).kind, .running)
        XCTAssertFalse(vm.isQuickDelete(a), "no ✕")
        vm.panelCursor = a.id

        let intent = await vm.deleteAtPanelCursor(projectID: projectID)
        guard case let .confirm(session)? = intent else { return XCTFail("expected the confirmation, got \(String(describing: intent))") }
        XCTAssertEqual(session.id, a.id)
        XCTAssertTrue(vm.pendingDeletes.batch.isEmpty, "nothing deleted before the owner confirms")
        XCTAssertTrue(center.liveIDs.contains(a.id), "the agent keeps running")
        XCTAssertEqual(vm.panelSections(projectID: projectID).visibleOrder, [a.id])
        XCTAssertEqual(vm.panelCursor, a.id)
    }

    /// ↑ ↓ only move the highlight, clamped at the ends: no session opens
    /// or starts (opening a finished one would resume its agent).
    func testCursorMovesNeverStartASession() async throws {
        let vm = makeVM()
        let (a, b, c) = try await threeRows(vm)
        let before = vm.layout(projectID: projectID)

        vm.movePanelCursor(1, projectID: projectID)
        XCTAssertEqual(vm.panelCursor, c.id, "no cursor yet: ↓ starts at the top")
        vm.movePanelCursor(1, projectID: projectID)
        vm.movePanelCursor(1, projectID: projectID)
        vm.movePanelCursor(1, projectID: projectID)
        XCTAssertEqual(vm.panelCursor, a.id, "clamped at the bottom")
        vm.movePanelCursor(-1, projectID: projectID)
        XCTAssertEqual(vm.panelCursor, b.id)

        XCTAssertTrue(center.liveIDs.isEmpty, "nothing started")
        XCTAssertEqual(vm.layout(projectID: projectID), before, "nothing opened")
    }

    /// The panel taking the keyboard starts the cursor on the session on
    /// screen; a cursor still listed is kept, one gone is replaced.
    func testEnteringThePanelPutsTheCursorOnTheSessionOnScreen() async throws {
        let vm = makeVM()
        let (a, b, _) = try await threeRows(vm)
        putOnScreen(b, vm)

        vm.enterPanelKeyboard(projectID: projectID)
        XCTAssertEqual(vm.panelCursor, b.id)
        vm.panelCursor = a.id
        vm.enterPanelKeyboard(projectID: projectID)
        XCTAssertEqual(vm.panelCursor, a.id, "a listed cursor is kept")
        vm.panelCursor = 9_999
        vm.enterPanelKeyboard(projectID: projectID)
        XCTAssertEqual(vm.panelCursor, b.id, "a cursor no longer listed restarts on screen")
        XCTAssertTrue(center.liveIDs.isEmpty)
    }

    /// Esc hands the keyboard to the running terminal on screen; with none
    /// on screen it reports so (the panel just lets the keyboard go).
    func testEscHandsTheKeyboardToTheRunningTerminalOnScreen() async throws {
        let vm = makeVM()
        let (a, _, _) = try await threeRows(vm)
        XCTAssertFalse(vm.returnKeyboardToTerminal(projectID: projectID), "no session on screen")

        await vm.showSession(id: a.id)
        XCTAssertTrue(center.liveIDs.contains(a.id))
        XCTAssertTrue(vm.returnKeyboardToTerminal(projectID: projectID))
        XCTAssertNotNil(center.keyboardFocusSerial(for: a.id), "the terminal on screen takes the keyboard")
    }

    /// Board #2621: a hovered Ready-to-check row's trailing controls (the
    /// ask count, Review Branch, the ✕) took most of its details line, and
    /// the gaps around them and the nesting indent did nothing. A clear
    /// layer behind the row opens the session: in the background, so the
    /// buttons above it keep their own clicks (an overlay would take them);
    /// inside the tab, so the tab's hover fill behind it never takes the
    /// click first; under `.disabled`, so a row being cleaned up does not
    /// open from it either.
    func testTheLayerBehindTheTabOpensTheSession() async throws {
        let vm = makeVM()
        let (a, _, _) = try await threeRows(vm)
        var opened: [Int64] = []
        let actions = SessionRowActions(open: { opened.append($0.id) }, rename: { _ in }, delete: { _ in })

        func layer() throws -> InspectableView<ViewType.Color> {
            try panelRow(a, vm, actions: actions).inspect().find(ViewType.Color.self) { color in
                (try? color.simultaneousGesture(TapGesture.self)) != nil
            }
        }
        let path = try layer().pathToRoot
        XCTAssertTrue(path.contains(".background()"), path)
        XCTAssertFalse(path.contains(".overlay("), path)
        XCTAssertTrue(try layer().accessibilityHidden(), "the title line's control reads the row out")
        XCTAssertFalse(try layer().isDisabled())
        try layer().simultaneousGesture(TapGesture.self).callOnEnded(value: ())
        XCTAssertEqual(opened, [a.id])

        vm.autoCleanupBusy.insert(a.id)
        XCTAssertTrue(try layer().isDisabled(), "a row being cleaned up opens from nowhere")
    }

    /// A row click puts the keyboard into the session's terminal (ask #195)
    /// — also the session already on screen (its row, or a split's other
    /// pane), whose host attaches nothing and so moves no focus itself.
    func testARowClickPutsTheKeyboardInItsTerminal() async throws {
        let vm = makeVM()
        let (a, b, _) = try await threeRows(vm)
        await vm.showSession(id: a.id)
        XCTAssertNil(center.keyboardFocusSerial(for: a.id), "a programmatic show requests nothing")

        await vm.openSessionRow(id: a.id)
        XCTAssertNotNil(center.keyboardFocusSerial(for: a.id), "the shown row's terminal")
        await vm.openSessionRow(id: b.id)
        XCTAssertNotNil(center.keyboardFocusSerial(for: b.id), "another row's terminal")

        await vm.openSessionRow(id: a.id, since: 7)
        XCTAssertEqual(center.keyboardFocusRequest?.since, 7, "weighed from the click")
    }

    /// A session Watchman has shows no terminal: neither its row's click nor
    /// Esc sends the keyboard into the running terminal behind its view.
    func testTheKeyboardSkipsASessionWatchmanHas() async throws {
        let vm = makeVM()
        let (a, _, _) = try await threeRows(vm)
        await vm.showSession(id: a.id)
        XCTAssertTrue(center.liveIDs.contains(a.id))
        let state = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, goal: .init(met: 0, total: 1))
        let watchman = WatchmanCenter(runner: FakeCLIRunner(), armings: [a.id: state])
        vm.watchman = watchman

        await vm.openSessionRow(id: a.id)
        XCTAssertEqual(vm.layout(projectID: projectID).visiblePanes, [.sessionWatchman(a.id)])
        XCTAssertFalse(vm.returnKeyboardToTerminal(projectID: projectID))
        XCTAssertNil(center.keyboardFocusSerial(for: a.id))
        withExtendedLifetime(watchman) {}
    }

    /// A standalone terminal's row click puts the keyboard into it the same
    /// way — also when it is on screen already.
    func testAStandaloneRowClickPutsTheKeyboardInItsTerminal() async throws {
        let folderPath = folder.path
        let shell = try await pool.write {
            try TerminalSessionQueries.create($0, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: folderPath))
        }
        let vm = makeVM()
        await vm.reload()
        await vm.loadSessions(projectID: nil)

        await vm.openStandaloneRow(shell, since: 3)
        XCTAssertEqual(center.keyboardFocusRequest?.since, 3)
        await vm.openStandaloneRow(shell, since: 4)
        XCTAssertEqual(center.keyboardFocusRequest?.since, 4, "on screen already")
    }

    /// A covered terminal (a page screen, an expanded ask drawer) takes no
    /// keyboard, so handing it back reports false and requests no focus —
    /// the host would drop the request and nothing would retry (#1150).
    func testHandingTheKeyboardToACoveredTerminalReportsFalse() async throws {
        let vm = makeVM()
        let (a, _, _) = try await threeRows(vm)
        await vm.showSession(id: a.id)
        vm.openProjectSetup(projectID: projectID)
        XCTAssertTrue(vm.isObscured(sessionID: a.id, projectID: projectID))

        XCTAssertFalse(vm.returnKeyboardToTerminal(projectID: projectID))
        XCTAssertNil(center.keyboardFocusSerial(for: a.id), "no focus request for a covered terminal")
    }

    /// A session on screen whose terminal is not running has nothing to
    /// take the keyboard: Esc reports so and requests no focus, so the
    /// panel's key view resigns the normal way.
    func testEscWithANotRunningSessionOnScreenLetsTheKeyboardGo() async throws {
        let vm = makeVM()
        let (a, _, _) = try await threeRows(vm)
        putOnScreen(a, vm)
        XCTAssertFalse(center.liveIDs.contains(a.id))

        XCTAssertFalse(vm.returnKeyboardToTerminal(projectID: projectID))
        XCTAssertNil(center.keyboardFocusSerial(for: a.id), "no focus request for a terminal that is not there")
    }

    /// The ✕ (and VoiceOver's "Delete session") exists only on a row whose
    /// agent is not working; it never moves the keyboard by itself.
    func testOnlyQuickRowsOfferTheCross() async throws {
        let vm = makeVM()
        let (a, b, _) = try await threeRows(vm)
        await vm.showSession(id: a.id)
        let serial = vm.panelKeyboardSerial

        XCTAssertNil(try panelRow(a, vm).quickDeleteAction, "running with no reported state: no ✕")
        let idle = try XCTUnwrap(try panelRow(b, vm).quickDeleteAction, "not running: the ✕")
        let deleted = expectation(description: "deleted")
        let watch = Task { while vm.pendingDeletes.batch.isEmpty { await Task.yield() }; deleted.fulfill() }
        idle()
        await fulfillment(of: [deleted], timeout: 2)
        watch.cancel()
        XCTAssertEqual(vm.pendingDeleteToast, "Session deleted")
        XCTAssertEqual(vm.panelKeyboardSerial, serial, "the action itself leaves the keyboard alone")
    }

    /// A ✕ shown while the row was idle, clicked after the session started
    /// working: the policy is re-checked and the confirmation asks first.
    func testCrossOnARowThatTurnedBusyAsksFirst() async throws {
        let vm = makeVM()
        let (a, _, _) = try await threeRows(vm)
        let confirmed = expectation(description: "confirmation asked")
        var asked: [Int64] = []
        let actions = SessionRowActions(open: { _ in }, rename: { _ in },
                                        delete: { asked.append($0.id); confirmed.fulfill() })
        let cross = try XCTUnwrap(try panelRow(a, vm, actions: actions).quickDeleteAction)

        await vm.showSession(id: a.id)
        XCTAssertEqual(vm.sessionState(a).kind, .running)
        cross()
        await fulfillment(of: [confirmed], timeout: 2)
        XCTAssertEqual(asked, [a.id])
        XCTAssertTrue(vm.pendingDeletes.batch.isEmpty, "nothing deleted before the owner confirms")
        XCTAssertTrue(center.liveIDs.contains(a.id))
    }

    /// The toast counts the batch; Undo brings every row of it back and
    /// the toast goes.
    func testToastShowsBatchCountAndUndoRestores() async throws {
        let vm = makeVM()
        let (a, b, c) = try await threeRows(vm)
        XCTAssertNil(vm.pendingDeleteToast)

        await vm.delete(b)
        XCTAssertEqual(vm.pendingDeleteToast, "Session deleted")
        await vm.delete(a)
        XCTAssertEqual(vm.pendingDeleteToast, "2 sessions deleted")
        XCTAssertEqual(vm.panelSections(projectID: projectID).visibleOrder, [c.id])

        await vm.undoPendingDeletes()
        XCTAssertNil(vm.pendingDeleteToast)
        XCTAssertEqual(vm.panelSections(projectID: projectID).visibleOrder, [c.id, b.id, a.id])
    }
}
