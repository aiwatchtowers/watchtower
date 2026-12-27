import AppKit
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// An ask drawer on a page with two panes takes the other pane's place (spec
/// 2026-12-27-ask-replaces-side-pane): when it opens, what closes it, and
/// what the panes on the real page keep.
@MainActor
final class SplitDrawerTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var appState: AppState!
    private var folder: URL!
    private var project: Int64 = 0
    /// Two sessions, an open question ask of each, one from outside the app.
    private var a: TerminalSession!
    private var b: TerminalSession!
    private var askA: Int64 = 0
    private var askB: Int64 = 0
    private var outside: Int64 = 0

    private static let questions = #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-split-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let dir = folder.path
        let questions = Self.questions
        (project, a, b, askA, askB, outside) = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, name: "acme", folder: dir)
            let session = { (title: String) in
                try TerminalSessionQueries.create(d, .init(projectID: p, kind: .claude, title: title, folderPath: dir,
                                                           agentSessionID: UUID().uuidString.lowercased()))
            }
            let (a, b) = (try session("a"), try session("b"))
            let ask = { (id: Int64?) in try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: id, payload: questions) }
            return (p, a, b, try ask(a.id), try ask(b.id), try ask(nil))
        }
        appState = AppState(workbenchDefaults: AppState.isolatedDefaults)
        appState.terminalCenter.makeProcess = { FakeTerminalSession(pid: 0) }
        appState.terminalCenter.transcriptExists = { _ in true }
        appState.workbenchDefaults.removeObject(forKey: WorkspaceLayout.key(workbenchID: project))
        appState.initWorkbenches(dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
                                 sessionNotifier: RecordingSessionNotifier())
    }

    override func tearDown() async throws {
        appState.workbenchNotificationCenter?.stop()
        appState.sessionAgentStateCenter?.stop()
        appState.workbenchDefaults.removeObject(forKey: WorkspaceLayout.key(workbenchID: project))
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        appState = nil
    }

    /// The workbench's page with both sessions running and `panes` side by
    /// side; the keyboard is in `keyboard`'s pane, or read off the page
    /// (`readsKeyboard`), as in the app.
    private func page(
        _ panes: (WorkspacePane, WorkspacePane), keyboard: WorkspacePane? = nil, readsKeyboard: Bool = false
    ) async throws -> WorkbenchesViewModel {
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        await vm.reload()
        vm.selectedWorkbenchID = project
        await vm.showSession(id: b.id)
        await vm.showSession(id: a.id)
        set(vm, panes)
        await vm.asks.load(projectID: project)
        if !readsKeyboard { vm.paneHoldsKeyboard = { pane, _ in pane == keyboard } }
        return vm
    }

    private func set(_ vm: WorkbenchesViewModel, _ panes: (WorkspacePane, WorkspacePane)) {
        vm.setLayout(.init(primary: panes.0, secondary: panes.1, expanded: nil, dividerFraction: 0.5), projectID: project)
    }

    private var terminalA: WorkspacePane { .session(a.id) }
    private var terminalB: WorkspacePane { .session(b.id) }

    private func shownAsk(_ vm: WorkbenchesViewModel) -> Int64? { vm.asks.drawerAsk(projectID: project)?.id }

    // MARK: - Which pane

    /// B1, B2, B9 through the view model, and what a covered terminal takes.
    func testTheDrawerCoversTheOtherPaneAndNotItsOwnSession() async throws {
        let vm = try await page((terminalA, terminalB))
        await vm.showAsk(askA, projectID: project)
        XCTAssertEqual(vm.splitDrawer(projectID: project), .init(content: .asks(sessionID: a.id), host: terminalA, covered: terminalB))
        XCTAssertEqual([a.id, b.id].map { vm.isObscured(sessionID: $0, projectID: project) }, [false, true])
        XCTAssertEqual(vm.ownerPresenceScreen().selectedSession, a.id, "the owner does not see the covered session")

        await vm.showNextAsk(after: askA, projectID: project)
        XCTAssertEqual(shownAsk(vm), askB)
        XCTAssertEqual(vm.coveredPane(projectID: project), terminalA, "a host on the right")
        XCTAssertEqual(vm.asks.dismissedAskIDs[project] ?? [], [], "moving on to the next ask dismisses none")

        await vm.showAsk(outside, projectID: project)
        XCTAssertEqual(vm.coveredPane(projectID: project), terminalB)
        XCTAssertEqual([a.id, b.id].map { vm.isObscured(sessionID: $0, projectID: project) }, [false, true])
    }

    /// B2: a closed list with no session.
    func testASessionlessClosedListTakesTheSecondSlot() async throws {
        let vm = try await page((terminalA, .board))
        await vm.showClosedList(projectID: project, sessionID: nil)
        XCTAssertEqual(vm.splitDrawer(projectID: project), .init(content: .asks(sessionID: nil), host: nil, covered: .board))
    }

    /// B6.
    func testExpandCoversBothTerminalsAndCollapseReturns() async throws {
        let vm = try await page((terminalA, terminalB))
        await vm.showAsk(askA, projectID: project)
        vm.asks.drawerExpanded = true
        XCTAssertEqual([a.id, b.id].map { vm.isObscured(sessionID: $0, projectID: project) }, [true, true])
        vm.asks.drawerExpanded = false
        XCTAssertEqual([a.id, b.id].map { vm.isObscured(sessionID: $0, projectID: project) }, [false, true])
    }

    /// B10: one pane alone, also of an expanded split.
    func testOnePaneKeepsTheDrawerInside() async throws {
        let vm = try await page((terminalA, .board))
        vm.toggleExpand(terminalA, projectID: project)
        await vm.showAsk(askA, projectID: project)
        // Showing the session drops the expansion, as before.
        vm.toggleExpand(terminalA, projectID: project)
        XCTAssertEqual(shownAsk(vm), askA)
        XCTAssertFalse(vm.drawsDrawerInSplit(projectID: project))
        XCTAssertNil(vm.splitDrawer(projectID: project))
        XCTAssertFalse(vm.isObscured(sessionID: a.id, projectID: project))
    }

    // MARK: - By itself (B7)

    func testANewAskNeverOpensOverThePaneWithTheKeyboard() async throws {
        let vm = try await page((terminalA, .board), keyboard: .board)
        vm.sessionPaneMeasured(a.id, projectID: project, fits: true)
        XCTAssertNil(shownAsk(vm))
        XCTAssertEqual(vm.asks.dismissedAskIDs[project] ?? [], [], "not dismissed")
        await vm.showAsk(askA, projectID: project)
        XCTAssertEqual(shownAsk(vm), askA, "the owner's click opens it")

        vm.asks.hideDrawer(projectID: project)
        vm.paneHoldsKeyboard = { [terminalA] pane, _ in pane == terminalA }
        vm.openNewAsk(projectID: project)
        XCTAssertEqual(shownAsk(vm), askA, "the keyboard in its own terminal is no reason to wait")
    }

    /// Of two sessions the one whose drawer would cover the keyboard waits.
    func testTheOtherSessionsAskOpensInstead() async throws {
        let vm = try await page((terminalA, terminalB), keyboard: terminalB)
        vm.asks.setRoomBeside(true, sessionID: a.id)
        vm.sessionPaneMeasured(b.id, projectID: project, fits: true)
        XCTAssertEqual(shownAsk(vm), askB, "the older ask of a would cover b")
    }

    // MARK: - The owner asks for the covered pane (B8)

    func testAnOwnersActionShowsTheCoveredPane() async throws {
        let vm = try await page((terminalA, .board))
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        let session = try XCTUnwrap(vm.session(b.id, projectID: project))
        func check(_ name: String, covering pane: WorkspacePane, _ act: () async -> Void) async {
            set(vm, (terminalA, pane))
            vm.asks.editDraft(askA) { $0.note = "half done" }
            await vm.showAsk(askA, projectID: project)
            XCTAssertEqual(vm.coveredPane(projectID: project), pane, name)
            await act()
            XCTAssertNil(shownAsk(vm), name)
            XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA, pane], "\(name): the pane is not removed")
            XCTAssertEqual(vm.asks.drafts.askDraft(for: askA).note, "half done", name)
        }
        await check("the Board tab", covering: .board) { await vm.showView(.board, project: bench) }
        await check("a target on the Board", covering: .board) { vm.showTargetOnBoard(1, projectID: project) }
        await check("Analytics", covering: .analytics) { await vm.showView(.analytics, project: bench) }
        await check("the strip's Report", covering: .sessionReport(a.id)) {
            vm.showBesideItsSession(.sessionReport(a.id), sessionID: a.id, projectID: project)
        }
        await check("a session in the panel", covering: terminalB) { await vm.openSessionRow(id: b.id) }
        await check("Go to…", covering: terminalB) { await vm.goTo(.session(session, workbench: bench)) }
        await check("open beside", covering: terminalB) { await vm.openInSplit(session: session) }

        await check("the Session tab", covering: terminalB) { await vm.showSessionTab(project: bench) }
        await check("the Files tab", covering: .files) { vm.showFilesPane(projectID: project) }

        // It stays closed: the owner put it away.
        vm.sessionPaneMeasured(a.id, projectID: project, fits: true)
        XCTAssertNil(shownAsk(vm))
    }

    /// A pane the owner puts into the covered slot is seen too.
    func testAnotherPaneAskedForIsShown() async throws {
        let vm = try await page((terminalA, .board))
        await vm.showAsk(askA, projectID: project)
        await vm.showSession(id: b.id)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA, terminalB])
        XCTAssertNil(shownAsk(vm))

        // Split pressed beside an open drawer.
        vm.toggleSplit(projectID: project)
        await vm.showAsk(askA, projectID: project)
        vm.toggleSplit(projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA, .board])
        XCTAssertNil(shownAsk(vm))
    }

    /// B4, B8: a change the owner did not ask for, and a divider drag.
    func testOtherLayoutChangesCloseNothing() async throws {
        let vm = try await page((terminalA, .board))
        await vm.showAsk(askA, projectID: project)
        vm.setDividerFraction(0.7, projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).dividerFraction, 0.7)
        await vm.loadSessions(projectID: project)
        vm.keepWatchmanPanes()
        var layout = vm.layout(projectID: project)
        layout.secondary = .analytics
        vm.setLayout(layout, projectID: project)
        XCTAssertEqual(shownAsk(vm), askA)
        XCTAssertEqual(vm.coveredPane(projectID: project), .analytics)
        XCTAssertEqual(vm.asks.drawerWidth, OwnerAsksViewModel.defaultDrawerWidth, "the drawer's own width is not used")
    }

    func testTheTitleRowDoesNotLightTheCoveredPane() async throws {
        let vm = try await page((terminalA, .board))
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        func lit(_ title: String) throws -> Bool {
            let row = WorkbenchHeaderControls(vm: vm, project: bench, onDelete: {}, onCleanUpOldWorktrees: {})
            return try row.inspect().find(ViewType.Toggle.self) { try $0.find(text: title).string() == title }.isOn()
        }
        XCTAssertTrue(try lit("Board"))
        await vm.showAsk(askA, projectID: project)
        XCTAssertFalse(try lit("Board"))
        XCTAssertTrue(try lit("Session"))
        vm.asks.closeDrawer(projectID: project)
        XCTAssertTrue(try lit("Board"))
    }

    /// The covered pane swaps to the mode asked for, and is seen.
    func testShowInTerminalFromACoveredWorkchatShowsTheTerminal() async throws {
        let vm = try await page((terminalA, .sessionChat(b.id)))
        await vm.showAsk(askA, projectID: project)
        await vm.showTerminalFromWorkchat(sessionID: b.id, projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA, terminalB])
        XCTAssertNil(shownAsk(vm))
    }

    /// The strip's mode button and ⌃` ask for the session's other mode, here the covered pane.
    func testTheModeButtonShowsACoveredOtherMode() async throws {
        let vm = try await page((terminalA, .sessionChat(a.id)))
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        func button(_ title: String, on pane: WorkspacePane) throws -> InspectableView<ViewType.Toggle> {
            let strip = WorkbenchSessionStrip(vm: vm, project: bench, pane: pane, sessionID: a.id, isSplit: true, isExpanded: false)
            return try strip.inspect().find(ViewType.Toggle.self) { try $0.find(text: title).string() == title }
        }
        XCTAssertTrue(try button("Workchat", on: terminalA).isDisabled(), "side by side it changes nothing")
        XCTAssertNil(vm.workchatToggleSession(projectID: project))
        for (name, act) in [("the strip", { try button("Workchat", on: self.terminalA).tap() }),
                            ("⌃`", { vm.toggleWorkchat(projectID: self.project) })] as [(String, () throws -> Void)] {
            await vm.showAsk(askA, projectID: project)
            XCTAssertEqual(vm.coveredPane(projectID: project), .sessionChat(a.id), name)
            XCTAssertFalse(try button("Workchat", on: terminalA).isDisabled(), name)
            XCTAssertEqual(vm.workchatTogglePane(projectID: project), terminalA, name)
            try act()
            XCTAssertNil(shownAsk(vm), name)
            XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA, .sessionChat(a.id)], name)
            XCTAssertEqual(vm.layout(projectID: project).pane(forSession: a.id), .sessionChat(a.id), "\(name): the mode is kept")
        }
        // Over the session's report the button names its remembered mode.
        set(vm, (.sessionReport(a.id), terminalA))
        await vm.showAsk(outside, projectID: project)
        XCTAssertEqual(vm.coveredPane(projectID: project), terminalA)
        try button("Terminal", on: .sessionReport(a.id)).tap()
        for _ in 0..<1000 where shownAsk(vm) != nil { await Task.yield() }
        XCTAssertNil(shownAsk(vm))
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [.sessionReport(a.id), terminalA])
    }

    /// Its other mode under the drawer is no answer to "Show in Workchat": the pane clicked shows it.
    func testShowInWorkchatNeverShowsACoveredTerminal() async throws {
        let vm = try await page((.sessionReport(a.id), terminalA))
        await vm.showAsk(outside, projectID: project)
        XCTAssertEqual(vm.coveredPane(projectID: project), terminalA)
        await vm.showSession(a.id, workchat: true, inPane: .sessionReport(a.id), projectID: project)
        XCTAssertEqual(vm.uncoveredPanes(projectID: project), [.sessionChat(a.id)])
        XCTAssertEqual(vm.layout(projectID: project).pane(forSession: a.id), .sessionChat(a.id))

        // The Workchat itself under the drawer is what was asked for.
        set(vm, (.sessionReport(a.id), .sessionChat(a.id)))
        await vm.showAsk(outside, projectID: project)
        XCTAssertEqual(vm.coveredPane(projectID: project), .sessionChat(a.id))
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        let popover = SessionStatusPopover(
            vm: vm, project: bench, sessionID: a.id, pane: .sessionReport(a.id),
            content: SessionStatusPopoverPresentation.content(
                state: .live(.background, openAsks: 0, oldestAskID: nil, backgroundAgents: 1, backgroundShells: 0), asks: [], children: [])
        ) {}
        XCTAssertFalse(try popover.inspect().find(button: "Show in Workchat").isDisabled(), "the chip offers it")
        await vm.showSession(a.id, workchat: true, inPane: .sessionReport(a.id), projectID: project)
        XCTAssertNil(shownAsk(vm))
        XCTAssertEqual(vm.uncoveredPanes(projectID: project), [.sessionReport(a.id), .sessionChat(a.id)])
    }

    /// Only a drawer that was open when the owner clicked may close for what he clicked.
    func testASlowOpenLeavesADrawerThatCameMeanwhile() async throws {
        let vm = try await page((terminalA, .board))
        let rows = try XCTUnwrap(vm.terminalSessions[project])
        func openB(meanwhile: @escaping @MainActor () -> Void) async {
            set(vm, (terminalA, .board))
            // Not listed yet: the open reads the list first.
            vm.terminalSessions[project] = rows.filter { $0.id != b.id }
            vm.readWorkbenchSessions = { _ in
                await meanwhile()
                return rows
            }
            await vm.showSession(id: b.id)
            XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA, terminalB])
        }
        await openB { vm.openNewAsk(projectID: self.project) }
        XCTAssertNil(shownAsk(vm), "no room was measured: nothing came")
        vm.asks.setRoomBeside(true, sessionID: a.id)
        await openB { vm.openNewAsk(projectID: self.project) }
        XCTAssertEqual(shownAsk(vm), askA)
        XCTAssertEqual(vm.asks.dismissedAskIDs[project] ?? [], [])

        await openB {}
        XCTAssertNil(shownAsk(vm), "open before the click, it closes")
        XCTAssertEqual(vm.asks.dismissedAskIDs[project], [askA])
    }

    func testABackgroundOrInPlaceOpenClosesNothing() async throws {
        let vm = try await page((terminalA, terminalB))
        let row = try XCTUnwrap(vm.session(b.id, projectID: project))
        for placement in [WorkbenchesViewModel.Placement.background, .inPlace] {
            await vm.showAsk(askA, projectID: project)
            await vm.open(row, placement: placement)
            XCTAssertEqual(shownAsk(vm), askA, "\(placement)")
            XCTAssertEqual(vm.coveredPane(projectID: project), terminalB, "\(placement)")
        }
    }

    /// What the page takes its session from is what the owner sees.
    func testThePagesSessionIsNeverTheCoveredOne() async throws {
        let vm = try await page((terminalA, terminalB))
        appState.terminalCenter.focus(b.id)
        XCTAssertEqual(vm.contextSession(projectID: project)?.id, b.id)
        XCTAssertEqual(vm.panelSelection, terminalB)
        XCTAssertEqual(vm.headerSession?.id, b.id)
        await vm.showAsk(askA, projectID: project)
        appState.terminalCenter.focus(b.id)
        XCTAssertEqual(vm.contextSession(projectID: project)?.id, a.id)
        XCTAssertEqual(vm.panelSelection, terminalA)
        XCTAssertEqual(vm.headerSession?.id, a.id)
    }

    /// A withdrawn Quick ask's note covers no pane the owner has there.
    func testAWithdrawnQuickAskOpensNoDrawerInASplit() async throws {
        let vm = try await page((terminalA, .board))
        let ask = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == askA })
        try await pool.write { [askA] in
            try $0.execute(sql: "UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent' WHERE id = ?", arguments: [askA])
        }
        let result = await vm.answerQuick(ask, with: .dismissal)
        XCTAssertEqual(result, .notOpen)
        XCTAssertNil(shownAsk(vm))
        XCTAssertNotNil(vm.asks.quickAnswered[askA], "the notice says it")
        vm.closePane(.board, projectID: project)
        await vm.answerQuick(ask, with: .dismissal)
        XCTAssertEqual(shownAsk(vm), askA, "beside its session it covers nothing")
    }

    /// An answer that reached session A puts A on screen, but never closes B's ask over it.
    func testAnAnswerToOneSessionLeavesTheOthersAskOpen() async throws {
        let vm = try await page((terminalA, terminalB))
        for delivery in [SessionLineDelivery.Delivery.submitted, .typed] {
            await vm.showAsk(askB, projectID: project)
            XCTAssertEqual(vm.coveredPane(projectID: project), terminalA)
            vm.asks.onDelivered?(project, a.id, delivery)
            XCTAssertEqual(shownAsk(vm), askB, "\(delivery)")
            XCTAssertFalse(vm.asks.dismissedAskIDs[project]?.contains(askB) ?? false)
            XCTAssertTrue(vm.isObscured(sessionID: a.id, projectID: project))
        }
    }

    /// The page became a split while the withdrawn ask was read: its note covers nothing there either.
    func testAWithdrawnQuickAskOpensNoDrawerInASplitThatCameMeanwhile() async throws {
        let vm = try await page((terminalA, .board))
        let ask = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == askA })
        try await pool.write { [askA] in
            try $0.execute(sql: "UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent' WHERE id = ?", arguments: [askA])
        }
        vm.closePane(.board, projectID: project)
        vm.asks.closeDrawer(projectID: project)
        // The read keeps the closed ask it found: that is the moment between the two checks.
        var splits = 0
        withObservationTracking { _ = vm.asks.shownAsks } onChange: {
            MainActor.assumeIsolated {
                splits += 1
                self.set(vm, (self.terminalA, .board))
            }
        }
        let result = await vm.answerQuick(ask, with: .dismissal)
        XCTAssertEqual(result, .notOpen)
        XCTAssertEqual(splits, 1, "the ask was read")
        XCTAssertNil(shownAsk(vm))
        XCTAssertEqual(vm.uncoveredPanes(projectID: project), [terminalA, .board])
    }

    /// A file link in an ask (ask #1510's default): the file shows, the ask waits on its banner.
    func testAFileLinkShowsTheFileAndLeavesTheAskWaiting() async throws {
        try "package a\n".write(to: folder.appendingPathComponent("a.go"), atomically: true, encoding: .utf8)
        let vm = try await page((terminalA, .board))
        vm.askPlaceTimeout = .zero
        await vm.showAsk(askA, projectID: project)
        vm.asks.drawerExpanded = true
        vm.asks.editDraft(askA) { $0.note = "half done" }
        let opened = await vm.openAskLink(OpenQuicklyTarget(path: "a.go", line: 1, col: nil), projectID: project, sessionID: a.id)
        XCTAssertTrue(opened)
        XCTAssertEqual(vm.uncoveredPanes(projectID: project), [terminalA, .files])
        XCTAssertNil(shownAsk(vm))
        XCTAssertFalse(vm.asks.drawerExpanded)
        vm.openNewAsk(projectID: project)
        XCTAssertNil(shownAsk(vm), "never over the file by itself")
        XCTAssertEqual(vm.asks.drafts.askDraft(for: askA).note, "half done")
        await vm.showAsk(askA, projectID: project)
        XCTAssertEqual(shownAsk(vm), askA, "the banner's Open")
    }

    // MARK: - Failure paths

    /// The covered pane closes or the split goes off: the drawer moves beside its host.
    func testTheDrawerMovesBesideItsHostWhenTheSplitGoes() async throws {
        let vm = try await page((terminalA, .board))
        for unsplit in [{ vm.closePane(.board, projectID: self.project) }, { vm.toggleSplit(projectID: self.project) }] {
            set(vm, (terminalA, .board))
            await vm.showAsk(askA, projectID: project)
            vm.asks.editDraft(askA) { $0.note = "half done" }
            unsplit()
            XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA])
            XCTAssertEqual(shownAsk(vm), askA)
            XCTAssertNil(vm.splitDrawer(projectID: project))
            XCTAssertEqual(vm.asks.drafts.askDraft(for: askA).note, "half done")
        }
    }

    /// The split goes off with the host on the right: the host is the pane that stays.
    func testTheHostStaysWhenTheSplitGoesOff() async throws {
        let vm = try await page((.board, terminalA))
        await vm.showAsk(askA, projectID: project)
        vm.asks.editDraft(askA) { $0.note = "half done" }
        vm.toggleSplit(projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA])
        XCTAssertFalse(vm.layout(projectID: project).isSplit)
        XCTAssertEqual(shownAsk(vm), askA)
        XCTAssertEqual(vm.asks.drafts.askDraft(for: askA).note, "half done")

        // Expanded, it is the only pane on screen.
        set(vm, (.board, terminalA))
        vm.toggleExpand(terminalA, projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA])
        XCTAssertEqual(shownAsk(vm), askA)
        vm.toggleSplit(projectID: project)
        XCTAssertFalse(vm.layout(projectID: project).isSplit)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [terminalA])
        XCTAssertEqual(shownAsk(vm), askA)

        set(vm, (.board, terminalA))
        vm.asks.closeDrawer(projectID: project)
        vm.toggleSplit(projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).visiblePanes, [.board], "with no drawer the first pane stays")
    }

    /// Branch review hosts its session's ask: it keeps it as the terminal does.
    func testABranchReviewKeepsItsDrawerUntilItIsReplaced() async throws {
        let vm = try await page((.changes(a.id), .board))
        vm.asks.openDrawer(askID: askA, projectID: project)
        XCTAssertEqual(vm.splitDrawer(projectID: project), .init(content: .asks(sessionID: a.id), host: .changes(a.id), covered: .board))
        vm.setDividerFraction(0.7, projectID: project)
        XCTAssertEqual(shownAsk(vm), askA)
        await vm.showInPane(.changes(a.id), item: .analytics, projectID: project)
        XCTAssertNil(shownAsk(vm))
    }

    func testTheDrawerLeavesWithAReplacedHost() async throws {
        let vm = try await page((terminalA, .board))
        await vm.showAsk(askA, projectID: project)
        await vm.showInPane(terminalA, item: .analytics, projectID: project)
        XCTAssertNil(shownAsk(vm))
        XCTAssertEqual(vm.asks.dismissedAskIDs[project] ?? [], [], "it comes back with its session")
    }

    /// Withdrawn or answered elsewhere, the drawer shows the ask read-only, as
    /// in one pane; closed, the covered pane is back.
    func testAnAskClosedElsewhereGivesThePaneBackOnceTheDrawerCloses() async throws {
        let vm = try await page((terminalA, .board))
        for (id, status, answer) in [(askA, "withdrawn", ""), (askB, "answered", "{}")] {
            set(vm, (id == askA ? terminalA : terminalB, .board))
            await vm.showAsk(id, projectID: project)
            try await pool.write {
                try $0.execute(sql: "UPDATE owner_asks SET status = ?, answer = ? WHERE id = ?", arguments: [status, answer, id])
            }
            await vm.asks.load(projectID: project)
            XCTAssertEqual(shownAsk(vm), id, status)
            XCTAssertEqual(vm.asks.drawerAsk(projectID: project)?.isOpen, false, status)
            XCTAssertEqual(vm.coveredPane(projectID: project), .board, status)
            vm.asks.closeDrawer(projectID: project)
            XCTAssertNil(vm.coveredPane(projectID: project), status)
            XCTAssertEqual(vm.uncoveredPanes(projectID: project).last, .board, status)
        }
    }

    // MARK: - The real page

    private struct Hosted {
        let window: NSWindow
        let vm: WorkbenchesViewModel
    }

    /// A window the owner works in.
    private final class MainWindow: NSWindow {
        override var isMainWindow: Bool { true }
    }

    private func host(_ vm: WorkbenchesViewModel, width: CGFloat, isMain: Bool = false) throws -> Hosted {
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        let host = NSHostingView(rootView: WorkbenchCoveredWorkspace(vm: vm, project: bench).environment(appState))
        host.frame = NSRect(x: 0, y: 0, width: width, height: 500)
        let window = isMain
            ? MainWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
            : NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        settle()
        return Hosted(window: window, vm: vm)
    }

    private func settle(_ seconds: TimeInterval = 0.1) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    /// `settle`, and what it queued on the main queue: a terminal takes the
    /// keyboard, and a drawer hands it back, a turn later.
    private func settleKeyboard() async {
        for _ in 0..<3 {
            settle(0.05)
            await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
        }
    }

    private func terminal(_ session: TerminalSession) throws -> NSView {
        try XCTUnwrap(appState.terminalCenter.process(for: session.id)).view
    }

    private func catchers(in view: NSView?) -> [OwnerAskKeyCatcher.CatcherView] {
        guard let view else { return [] }
        return (view as? OwnerAskKeyCatcher.CatcherView).map { [$0] } ?? view.subviews.flatMap { catchers(in: $0) }
    }

    /// B1, B3: neither terminal is re-hosted or resized as the drawer comes
    /// and goes; the drawer is drawn once, over the other pane, whose
    /// terminal gives up the keyboard and takes none.
    func testTerminalsKeepTheirHostAndSizeUnderADrawer() async throws {
        let vm = try await page((terminalA, terminalB))
        vm.asks.hideDrawer(projectID: project)
        let hosted = try host(vm, width: 1207)
        defer { hosted.window.close() }
        vm.asks.closeDrawer(projectID: project)
        settle()
        let views = [try terminal(a), try terminal(b)]
        let hosts = views.map(\.superview)
        let frames = views.map { $0.convert($0.bounds, to: nil) }
        XCTAssertTrue(hosts.allSatisfy { $0 is TerminalContainerView })
        XCTAssertTrue(catchers(in: hosted.window.contentView).isEmpty)

        for (ask, host, covered) in [(askA, 0, 1), (askB, 1, 0)] {
            hosted.window.makeFirstResponder(views[covered])
            await vm.showAsk(ask, projectID: project)
            settle()
            XCTAssertEqual(views.map(\.superview), hosts)
            let now = views.map { $0.convert($0.bounds, to: nil) }
            XCTAssertEqual(now[covered], frames[covered])
            // Its banner of waiting asks goes with the drawer, so it is taller.
            XCTAssertEqual([now[host].minX, now[host].width], [frames[host].minX, frames[host].width])
            let drawers = catchers(in: hosted.window.contentView)
            XCTAssertEqual(drawers.count, 1, "drawn once")
            let drawer = try XCTUnwrap(drawers.first)
            let place = drawer.convert(drawer.bounds, to: nil)
            XCTAssertEqual(place.width, 600, accuracy: 1, "the slot's width")
            XCTAssertTrue(place.contains(frames[covered]))
            XCTAssertFalse(place.intersects(frames[host]))
            XCTAssertFalse(hosted.window.firstResponder === views[covered], "the covered terminal lets the keyboard go")
            let covering = try XCTUnwrap([a, b][covered])
            appState.terminalCenter.requestKeyboardFocus(covering.id)
            await settleKeyboard()
            XCTAssertFalse(hosted.window.firstResponder === views[covered], "and takes none")
        }
        vm.asks.closeDrawer(projectID: project)
        settle()
        XCTAssertEqual(views.map(\.superview), hosts)
        XCTAssertEqual(views.map { $0.convert($0.bounds, to: nil) }, frames)
        XCTAssertTrue(catchers(in: hosted.window.contentView).isEmpty)
    }

    /// The owner picks the covered session: its terminal gets the keyboard, not the one
    /// a click in the drawer had taken it from.
    func testTheAskedSessionGetsTheKeyboardAndNotTheLender() async throws {
        let vm = try await page((terminalA, terminalB))
        await vm.showAsk(askA, projectID: project)
        let hosted = try host(vm, width: 1207)
        defer { hosted.window.close() }
        // The sessions panel reports each move of the keyboard, as in the app.
        let moves = hosted.window.observe(\.firstResponder) { window, _ in
            MainActor.assumeIsolated { TerminalContainerView.keyboardMoved(in: window) }
        }
        defer { moves.invalidate() }
        await settleKeyboard()
        hosted.window.makeFirstResponder(nil)
        vm.asks.keyboardLoan(projectID: project).lender = try terminal(a)
        await vm.openSessionRow(id: b.id, since: TerminalContainerView.keyboardEventCount)
        await settleKeyboard()
        XCTAssertNil(shownAsk(vm))
        XCTAssertNil(vm.asks.keyboardLoan(projectID: project).lender)
        XCTAssertTrue(hosted.window.firstResponder === (try terminal(b)))
    }

    /// B5: opened by a click where nothing fits beside it, the drawer covers the
    /// page, and the host's terminal does not keep the keyboard.
    func testWithoutRoomTheHostsTerminalLetsTheKeyboardGo() async throws {
        let vm = try await page((terminalA, .board))
        vm.asks.closeDrawer(projectID: project)
        let hosted = try host(vm, width: 500)
        defer { hosted.window.close() }
        let view = try terminal(a)
        await settleKeyboard()
        hosted.window.makeFirstResponder(view)
        XCTAssertTrue(hosted.window.firstResponder === view)
        await vm.showAsk(askA, projectID: project)
        await settleKeyboard()
        XCTAssertEqual(catchers(in: hosted.window.contentView).first?.bounds.width ?? 0, 500, accuracy: 1)
        XCTAssertFalse(hosted.window.firstResponder === view)
        appState.terminalCenter.requestKeyboardFocus(a.id)
        await settleKeyboard()
        XCTAssertFalse(hosted.window.firstResponder === view)
    }

    /// Every host stands aside: one drawer on the page, in the covered pane's place.
    func testEveryHostsDrawerIsDrawnOnce() async throws {
        let vm = try await page((terminalA, .board))
        vm.asks.closeDrawer(projectID: project)
        let hosted = try host(vm, width: 1207)
        defer { hosted.window.close() }
        for (host, ask) in [(.sessionChat(a.id), askA), (.changes(a.id), askA), (.changes(a.id), outside), (terminalA, outside)]
            as [(WorkspacePane, Int64)] {
            vm.asks.closeDrawer(projectID: project)
            set(vm, (host, .board))
            vm.asks.openDrawer(askID: ask, projectID: project)
            settle()
            let drawers = catchers(in: hosted.window.contentView)
            XCTAssertEqual(drawers.count, 1, "\(host), ask \(ask)")
            let drawer = try XCTUnwrap(drawers.first)
            XCTAssertEqual(drawer.convert(drawer.bounds, to: nil).minX, 607, accuracy: 1, "\(host), ask \(ask)")
        }
    }

    /// The keyboard in the drawer is not in the Branch review it covers: a file link opens Files.
    func testACoveredBranchReviewTakesNoJump() async throws {
        try "package a\n".write(to: folder.appendingPathComponent("a.go"), atomically: true, encoding: .utf8)
        let vm = try await page((terminalA, .changes(a.id)))
        vm.askPlaceTimeout = .zero
        let hosted = try host(vm, width: 1207, isMain: true)
        defer { hosted.window.close() }
        // The page, measured, opened the ask by itself.
        vm.asks.closeDrawer(projectID: project)
        settle()
        XCTAssertNil(vm.coveredPane(projectID: project))
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        let root = vm.codeRoot(sessionID: a.id, project: bench)
        // In the right pane, and in the drawer once it is there.
        let editor = NSTextView(frame: NSRect(x: 850, y: 200, width: 100, height: 40))
        hosted.window.contentView?.addSubview(editor)
        hosted.window.makeFirstResponder(editor)
        XCTAssertTrue(vm.keyDestination(for: root) is ReviewNavigationDestination, "on screen it takes the jump")

        await vm.showAsk(askA, projectID: project)
        settle()
        XCTAssertEqual(vm.coveredPane(projectID: project), .changes(a.id))
        hosted.window.makeFirstResponder(editor)
        XCTAssertNil(vm.keyDestination(for: root))
        let opened = await vm.openAskLink(OpenQuicklyTarget(path: "a.go", line: 1, col: nil), projectID: project, sessionID: a.id)
        XCTAssertTrue(opened)
        XCTAssertEqual(vm.uncoveredPanes(projectID: project), [terminalA, .files])
    }

    /// The panel's kept section is that of the session the owner sees.
    func testTheKeptPanelSectionFollowsTheDrawer() async throws {
        let vm = try await page((terminalA, terminalB))
        vm.asks.closeDrawer(projectID: project)
        let hosted = try host(vm, width: 1207)
        defer { hosted.window.close() }
        XCTAssertEqual(vm.stickySection?.sessionID, b.id)
        await vm.showAsk(askA, projectID: project)
        settle()
        XCTAssertEqual(vm.stickySection?.sessionID, a.id)
        vm.asks.closeDrawer(projectID: project)
        settle()
        XCTAssertEqual(vm.stickySection?.sessionID, b.id)
    }

    private func field(in view: NSView?) -> NSTextField? {
        guard let view else { return nil }
        if let field = view as? NSTextField, field.isEditable { return field }
        return view.subviews.lazy.compactMap { self.field(in: $0) }.first
    }

    /// B7 as the app reads it: a text field of the Board has the keyboard.
    func testAFieldOfTheOtherPaneHoldsTheDrawerBack() async throws {
        appState.databaseManager = DatabaseManager(pool: pool)
        let vm = try await page((terminalA, .board), readsKeyboard: true)
        // Too narrow for a drawer until the field has the keyboard.
        let hosted = try host(vm, width: 520)
        defer { hosted.window.close() }
        let field = try XCTUnwrap(field(in: hosted.window.contentView), "the Board's search")
        await settleKeyboard()
        hosted.window.makeFirstResponder(field)
        XCTAssertTrue(field.currentEditor() != nil && hosted.window.firstResponder === field.currentEditor())
        XCTAssertEqual([terminalA, .board].filter { vm.paneHoldsKeyboard($0, project) }, [.board])
        hosted.window.setContentSize(NSSize(width: 1207, height: 500))
        settle()
        XCTAssertTrue(vm.asks.roomySessions.contains(a.id))
        XCTAssertNil(shownAsk(vm))
        hosted.window.makeFirstResponder(nil)
        vm.openNewAsk(projectID: project)
        XCTAssertEqual(shownAsk(vm), askA)
    }

    /// The keyboard in a pane, told from the real first responder.
    func testThePageKnowsWhichPaneHasTheKeyboard() async throws {
        let vm = try await page((terminalA, terminalB), readsKeyboard: true)
        let hosted = try host(vm, width: 1207)
        defer { hosted.window.close() }
        vm.asks.closeDrawer(projectID: project)
        settle()
        for (session, pane) in [(a, terminalA), (b, terminalB)] {
            hosted.window.makeFirstResponder(try terminal(try XCTUnwrap(session)))
            XCTAssertEqual([terminalA, terminalB].filter { vm.paneHoldsKeyboard($0, project) }, [pane])
        }
        hosted.window.makeFirstResponder(nil)
        XCTAssertFalse(vm.paneHoldsKeyboard(terminalA, project) || vm.paneHoldsKeyboard(terminalB, project))
    }

    /// B5: in a split the room is the page's. A pane 300 pt wide, too narrow
    /// for a drawer of its own, opens it over the other one; a page without
    /// room for both opens nothing.
    func testRoomInASplitIsThePages() async throws {
        let vm = try await page((terminalA, .board))
        vm.asks.hideDrawer(projectID: project)
        let hosted = try host(vm, width: 500)
        defer { hosted.window.close() }
        XCTAssertFalse(vm.asks.roomySessions.contains(a.id))
        XCTAssertNil(shownAsk(vm))
        hosted.window.setContentSize(NSSize(width: 607, height: 500))
        settle()
        XCTAssertTrue(vm.asks.roomySessions.contains(a.id))
        XCTAssertEqual(shownAsk(vm), askA)
        XCTAssertEqual(vm.layout(projectID: project).dividerFraction, 0.5, "the slot grew, the divider is where it was")
        let drawer = try XCTUnwrap(catchers(in: hosted.window.contentView).first)
        XCTAssertEqual(drawer.bounds.width, 320, accuracy: 1)
        // The split off: the pane measures itself again.
        hosted.window.setContentSize(NSSize(width: 500, height: 500))
        vm.toggleSplit(projectID: project)
        settle()
        XCTAssertFalse(vm.asks.roomySessions.contains(a.id))
        XCTAssertEqual(shownAsk(vm), askA)
        XCTAssertEqual(catchers(in: hosted.window.contentView).count, 1, "beside its host now, drawn once")
    }

    /// B3: the covered pane is not made anew and keeps its size, whatever the
    /// drawer does; its environment tells it that it is covered.
    func testTheCoveredPaneKeepsItsViewAndSize() throws {
        let probe = CoverProbe()
        func root(covered: Int?, expanded: Bool) -> some View {
            WorkspaceSplitView(
                panes: [.board, .files], expanded: nil, fraction: 0.75, coveredSlot: covered, isDrawerExpanded: expanded,
                onCommit: { _ in },
                pane: { CoverPane(pane: $0, probe: probe) },
                drawer: { Color.blue }
            )
        }
        let host = NSHostingView(rootView: root(covered: nil, expanded: false))
        host.frame = NSRect(x: 0, y: 0, width: 807, height: 300)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        settle()
        XCTAssertEqual(probe.widths, [.board: 600, .files: 200])
        for (covered, expanded, state) in [
            (1, false, [WorkspacePane.board: false, .files: true]), (1, true, [.board: true, .files: true]),
            (nil, false, [.board: false, .files: false])
        ] as [(Int?, Bool, [WorkspacePane: Bool])] {
            host.rootView = root(covered: covered, expanded: expanded)
            settle()
            XCTAssertEqual(probe.covered, state)
            XCTAssertEqual(probe.widths[.files], 200, "its slot grew to 320, it did not")
            XCTAssertEqual(probe.widths[.board], covered == nil ? 600 : 480)
        }
        XCTAssertEqual(probe.made, 2, "each pane was made once")
    }
}

@MainActor
private final class CoverProbe {
    var made = 0
    var covered: [WorkspacePane: Bool] = [:]
    var widths: [WorkspacePane: CGFloat] = [:]
}

private struct CoverPane: NSViewRepresentable {
    let pane: WorkspacePane
    let probe: CoverProbe

    final class View: NSView {
        var onWidth: ((CGFloat) -> Void)?
        override func setFrameSize(_ newSize: NSSize) {
            super.setFrameSize(newSize)
            onWidth?(newSize.width)
        }
    }

    func makeNSView(context: Context) -> View {
        probe.made += 1
        let view = View()
        view.onWidth = { [probe, pane] in probe.widths[pane] = $0 }
        return view
    }

    func updateNSView(_ view: View, context: Context) {
        probe.covered[pane] = context.environment.askDrawerCovers
    }
}
