import XCTest
@testable import WatchtowerCore

final class WorkspaceLayoutTests: XCTestCase {
    private func split() -> WorkspaceLayout {
        var l = WorkspaceLayout.default
        l.split(with: .session(1))
        return l
    }

    func testExpandAndRestore() {
        var l = split()
        l.toggleExpand(.board)
        XCTAssertEqual(l.visiblePanes, [.board])
        l.toggleExpand(.board)
        XCTAssertEqual(l.visiblePanes, [.board, .session(1)])
    }

    func testSplitWithPrimaryIsNoOp() {
        var l = WorkspaceLayout.default
        l.split(with: .board)
        XCTAssertEqual(l, .default)
    }

    func testUnsplitKeepsPrimary() {
        var l = split()
        l.toggleExpand(.session(1))
        l.unsplit()
        XCTAssertEqual(l.primary, .board)
        XCTAssertNil(l.secondary)
        XCTAssertNil(l.expanded)
    }

    func testShowSingleReplacesPrimary() {
        var l = WorkspaceLayout.default
        l.show(.files)
        XCTAssertEqual(l.primary, .files)
        XCTAssertFalse(l.isSplit)
    }

    func testShowSplitReplacesSecondary() {
        var l = split()
        l.show(.files)
        XCTAssertEqual(l.primary, .board)
        XCTAssertEqual(l.secondary, .files)
    }

    func testShowVisibleIsNoOp() {
        var l = split()
        let before = l
        l.show(.session(1))
        l.show(.board)
        XCTAssertEqual(l, before)
    }

    func testShowWhileExpandedClearsExpansion() {
        var l = split()
        l.toggleExpand(.board)
        l.show(.files)
        XCTAssertNil(l.expanded)
        XCTAssertEqual(l.visiblePanes, [.board, .files])
    }

    func testShowSlottedPaneWhileExpandedRestoresSplit() {
        var l = split()
        l.toggleExpand(.session(1))
        l.show(.board)
        XCTAssertNil(l.expanded)
        XCTAssertEqual(l.visiblePanes, [.board, .session(1)])
    }

    func testToggleExpandSinglePaneIsNoOp() {
        var l = WorkspaceLayout.default
        l.toggleExpand(.board)
        XCTAssertEqual(l, .default)
    }

    func testForgetSecondaryBecomesSingle() {
        var l = split()
        l.forgetSession(1, fallback: .board)
        XCTAssertEqual(l, .default)
    }

    func testForgetPrimaryPromotesSecondaryOrFallsBack() {
        var l = WorkspaceLayout(primary: .session(7), secondary: .files, expanded: nil, dividerFraction: 0.5)
        l.forgetSession(7, fallback: .board)
        XCTAssertEqual(l.primary, .files)
        XCTAssertNil(l.secondary)

        var single = WorkspaceLayout(primary: .session(7), secondary: nil, expanded: nil, dividerFraction: 0.5)
        single.forgetSession(7, fallback: .board)
        XCTAssertEqual(single.primary, .board)
    }

    func testForgetExpandedClearsExpansion() {
        var l = split()
        l.toggleExpand(.session(1))
        l.forgetSession(1, fallback: .board)
        XCTAssertNil(l.expanded)
        XCTAssertEqual(l.visiblePanes, [.board])
    }

    func testForgetOtherSessionChangesNothing() {
        var l = split()
        l.forgetSession(99, fallback: .board)
        XCTAssertEqual(l, split())
    }

    func testJSONRoundTrip() throws {
        var l = split()
        l.toggleExpand(.session(1))
        l.dividerFraction = 0.3
        let data = try JSONEncoder().encode(l)
        XCTAssertEqual(WorkspaceLayout.decode(data), l)
    }

    func testDecodeJunkAndMissingGiveDefault() {
        XCTAssertEqual(WorkspaceLayout.decode(Data("junk".utf8)), .default)
        XCTAssertEqual(WorkspaceLayout.decode(nil), .default)
    }

    /// The Documents pane is gone (spec 2026-10-03 Part 8): a layout saved
    /// naming it reads it as the Board, as any pane this build does not know
    /// (#3058); the rest of the layout survives.
    func testASavedLayoutNamingTheDocumentsPaneReadsItAsTheBoard() {
        let saved = { (pane: String) in
            Data(#"{"primary":{"session":{"_0":3}},"secondary":{"\#(pane)":{}},"dividerFraction":0.4}"#.utf8)
        }
        XCTAssertEqual(WorkspaceLayout.decode(saved("files")).visiblePanes, [.session(3), .files],
                       "the same layout with a known pane still reads")
        XCTAssertEqual(WorkspaceLayout.decode(saved("documents")).visiblePanes, [.session(3), .board])
        let expanded = #"{"primary":{"board":{}},"secondary":{"files":{}},"expanded":{"documents":{}},"dividerFraction":0.5}"#
        let read = WorkspaceLayout.decode(Data(expanded.utf8))
        XCTAssertEqual(read.visiblePanes, [.board], "the expansion reads as the Board, the primary")
        XCTAssertEqual(read.secondary, .files)
    }

    /// The project console tab is gone (#3058): a saved console pane, and
    /// any pane this build does not know, decodes to the Board, and the
    /// rest of a saved layout holding one survives.
    func testConsoleDecodesToBoard() throws {
        let pane = { (json: String) in try JSONDecoder().decode(WorkspacePane.self, from: Data(json.utf8)) }
        XCTAssertEqual(try pane(#"{"console":{}}"#), .board)
        XCTAssertEqual(try pane(#"{"someFuturePane":{}}"#), .board)
        XCTAssertEqual(try pane(#"{"sessionChat":{"_0":5}}"#), .sessionChat(5), "a known pane still reads")

        let saved = #"{"primary":{"session":{"_0":3}},"secondary":{"console":{}},"expanded":{"console":{}},"#
            + #""dividerFraction":0.4,"workchatSessions":[3]}"#
        let layout = WorkspaceLayout.decode(Data(saved.utf8))
        XCTAssertEqual(layout.primary, .session(3))
        XCTAssertEqual(layout.secondary, .board)
        XCTAssertEqual(layout.expanded, .board)
        XCTAssertEqual(layout.dividerFraction, 0.4)
        XCTAssertEqual(layout.workchatSessions, [3])
    }

    func testTheHeaderViewsAreTerminalSessionBoardFilesAnalyticsChangesAndChat() {
        XCTAssertEqual(WorkspaceView.allCases,
                       [.terminal, .report, .board, .files, .analytics, .changes, .chat, .watchman])
        XCTAssertEqual(WorkspaceView(.sessionReport(4)), .report)
        XCTAssertEqual(WorkspaceView(.sessionChat(4)), .chat)
        XCTAssertEqual(WorkspaceView(.sessionWatchman(4)), .watchman)
    }

    /// Files leaves the tabs (#2731 §4.1): its pane closes with the last
    /// open file — a split keeps the other pane, a single Files pane gives
    /// its place to `fallback`, an expansion on it goes; a layout without
    /// Files is left alone.
    func testFilesTabOnlyWithOpenFile() throws {
        var none = split()
        none.closeFiles(fallback: .session(1))
        XCTAssertEqual(none, split(), "no Files pane: nothing moves")

        var beside = WorkspaceLayout(primary: .files, secondary: .session(1), expanded: .files, dividerFraction: 0.5)
        beside.closeFiles(fallback: .board)
        XCTAssertEqual(beside.visiblePanes, [.session(1)], "the last file closed while shown")
        XCTAssertNil(beside.expanded)

        var stored = WorkspaceLayout.decode(try JSONEncoder().encode(
            WorkspaceLayout(primary: .files, secondary: nil, expanded: nil, dividerFraction: 0.5)))
        stored.closeFiles(fallback: .session(4))
        XCTAssertEqual(stored.visiblePanes, [.session(4)], "a stored Files layout with no file opens Session")
    }

    func testTheChatPaneRoundTripsThroughPersistence() throws {
        let l = WorkspaceLayout(primary: .session(7), secondary: .sessionChat(7), expanded: nil, dividerFraction: 0.4)
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)), l)
    }

    func testDeletingASessionClosesItsChatPane() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .sessionChat(1), expanded: .sessionChat(1), dividerFraction: 0.5)
        l.forgetSession(1, fallback: .board)
        XCTAssertEqual(l.visiblePanes, [.board])
        var other = WorkspaceLayout(primary: .session(2), secondary: .sessionChat(1), expanded: nil, dividerFraction: 0.5)
        other.forgetSession(1, fallback: .board)
        XCTAssertEqual(other.visiblePanes, [.session(2)])
    }

    func testTheChatViewShowsBesideItsSession() {
        var l = WorkspaceLayout(primary: .session(1), secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.split(with: .sessionChat(1))
        XCTAssertTrue(l.isShowing(.chat))
        l.hide(.chat)
        XCTAssertEqual(l.visiblePanes, [.session(1)])
    }

    // MARK: - Session view (spec 2026-10-03-workbench-session-report Part 7)

    /// A layout saved before the Session view decodes as it was; a pane this
    /// build does not know reads as the Board (#3058).
    func testOldLayoutsStillDecodeAndAnUnknownPaneReadsAsTheBoard() throws {
        let old = #"{"primary":{"session":{"_0":3}},"secondary":{"board":{}},"expanded":{"board":{}},"dividerFraction":0.4}"#
        let decoded = WorkspaceLayout.decode(Data(old.utf8))
        XCTAssertEqual(decoded.visiblePanes, [.board])
        XCTAssertEqual(decoded.primary, .session(3))
        XCTAssertEqual(decoded.dividerFraction, 0.4)
        let unknown = #"{"primary":{"session":{"_0":3}},"secondary":{"timeline":{"_0":3}},"dividerFraction":0.4}"#
        XCTAssertEqual(WorkspaceLayout.decode(Data(unknown.utf8)).visiblePanes, [.session(3), .board])
    }

    func testTheSessionViewRoundTrips() throws {
        var l = WorkspaceLayout.default
        l.show(.session(3))
        l.split(with: .sessionReport(3))
        l.toggleExpand(.sessionReport(3))
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)), l)
    }

    /// A panel click in a split with the Session view: the session takes the
    /// other slot and the report follows it.
    func testTheSessionViewFollowsTheSessionPutOnScreen() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .sessionReport(1), expanded: nil, dividerFraction: 0.5)
        l.show(.session(2))
        XCTAssertEqual(l.visiblePanes, [.session(2), .sessionReport(2)])

        var reportFirst = WorkspaceLayout(primary: .sessionReport(1), secondary: .board, expanded: nil, dividerFraction: 0.5)
        reportFirst.show(.session(2))
        XCTAssertEqual(reportFirst.visiblePanes, [.sessionReport(2), .session(2)], "the Board gives way, not the report")

        var expanded = WorkspaceLayout(primary: .board, secondary: .sessionReport(1), expanded: .sessionReport(1), dividerFraction: 0.5)
        expanded.show(.session(2))
        XCTAssertEqual(expanded.visiblePanes, [.session(2), .sessionReport(2)])
    }

    func testTheSessionViewFollowsEveryWayASessionComesOnScreen() {
        let paired = WorkspaceLayout(primary: .session(1), secondary: .sessionReport(1), expanded: nil, dividerFraction: 0.5)
        var replaced = paired
        replaced.replace(.session(1), with: .session(2))
        XCTAssertEqual(replaced.visiblePanes, [.session(2), .sessionReport(2)], "a pane's picker")
        var beside = paired
        beside.openBeside(.session(2), keeping: .sessionReport(1))
        XCTAssertEqual(beside.visiblePanes, [.session(2), .sessionReport(2)], "the go-to palette's ⌘↵")
        var revealed = paired
        revealed.reveal(.session(2), keeping: .sessionReport(1))
        XCTAssertEqual(revealed.visiblePanes, [.session(2), .sessionReport(2)], "the Terminal toggle, Work on it")
        var failed = paired
        XCTAssertFalse(failed.replace(.files, with: .session(2)))
        XCTAssertEqual(failed, paired, "a replace that places nothing moves nothing")
    }

    /// A single Session view gives way to the terminal on a panel click (the
    /// asks drawer needs the terminal on screen).
    func testASingleSessionViewGivesWayToTheTerminal() {
        var l = WorkspaceLayout(primary: .sessionReport(1), secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.show(.session(2))
        XCTAssertEqual(l.visiblePanes, [.session(2)])
    }

    func testTheSessionButtonPutsTheReportBesideTheTerminal() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .board, expanded: nil, dividerFraction: 0.5)
        l.showWorkbenchView(.sessionReport(1))
        XCTAssertEqual(l.visiblePanes, [.session(1), .sessionReport(1)])
        XCTAssertTrue(l.isShowing(.report))
        l.hide(.report)
        XCTAssertEqual(l.visiblePanes, [.session(1)])
    }

    func testDeletingTheReportedSessionKeepsTheSessionView() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .sessionReport(1), expanded: nil, dividerFraction: 0.5)
        l.forgetSession(1, fallback: .board)
        XCTAssertEqual(l.visiblePanes, [.sessionReport(1)], "it shows \"Pick a session\" until another one is picked")
    }

    func testDecodeClampsFraction() throws {
        var l = WorkspaceLayout.default
        l.dividerFraction = 1.5
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)).dividerFraction, 0.8)
        l.dividerFraction = -1
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)).dividerFraction, 0.2)
    }

    func testDecodeDropsSecondaryEqualToPrimary() throws {
        let stored = WorkspaceLayout(primary: .board, secondary: .board, expanded: .board, dividerFraction: 0.5)
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(stored)), .default)
    }

    func testDecodeDropsExpansionOutsideSlots() throws {
        let stored = WorkspaceLayout(primary: .board, secondary: .session(1), expanded: .files, dividerFraction: 0.5)
        let decoded = WorkspaceLayout.decode(try JSONEncoder().encode(stored))
        XCTAssertNil(decoded.expanded)
        XCTAssertEqual(decoded.visiblePanes, [.board, .session(1)])
    }

    func testKey() {
        XCTAssertEqual(WorkspaceLayout.key(workbenchID: 12), "projects.layout.12")
    }

    // MARK: - Pane pickers, close, reveal keeping a pane, divider

    func testReplaceSwapsWhenThePaneIsInTheOtherSlot() {
        var l = split()
        l.replace(.board, with: .session(1))
        XCTAssertEqual(l.primary, .session(1))
        XCTAssertEqual(l.secondary, .board)
    }

    func testReplaceFillsTheSlotAndKeepsTheExpansionOnIt() {
        var l = split()
        l.toggleExpand(.session(1))
        l.replace(.session(1), with: .files)
        XCTAssertEqual(l.secondary, .files)
        XCTAssertEqual(l.expanded, .files)
    }

    func testReplaceOfAPaneNotInASlotIsNoOp() {
        var l = split()
        let before = l
        XCTAssertFalse(l.replace(.files, with: .session(9)))
        XCTAssertEqual(l, before)
        XCTAssertTrue(l.replace(.board, with: .board), "a slot replaced by itself is applied, unchanged")
    }

    func testRemoveInSplitKeepsTheOtherPane() {
        var l = split()
        l.remove(.board)
        XCTAssertEqual(l.primary, .session(1))
        XCTAssertFalse(l.isSplit)
        var m = split()
        m.toggleExpand(.board)
        m.remove(.session(1))
        XCTAssertEqual(m.visiblePanes, [.board])
        XCTAssertNil(m.expanded)
    }

    func testRemoveTheOnlyPaneIsNoOp() {
        var l = WorkspaceLayout.default
        l.remove(.board)
        XCTAssertEqual(l, .default)
    }

    func testRevealVisiblePaneChangesNothing() {
        var l = split()
        let before = l
        l.reveal(.session(1), keeping: .board)
        XCTAssertEqual(l, before)
    }

    func testRevealInSplitReplacesThePaneThatIsNotKept() {
        var l = WorkspaceLayout.default
        l.split(with: .files)
        l.reveal(.session(3), keeping: .files)
        XCTAssertEqual(l.visiblePanes, [.session(3), .files])
        var m = WorkspaceLayout(primary: .files, secondary: .board, expanded: nil, dividerFraction: 0.5)
        m.reveal(.session(3), keeping: .files)
        XCTAssertEqual(m.visiblePanes, [.files, .session(3)])
    }

    func testRevealWhileTheKeptPaneIsExpandedShowsBoth() {
        var l = WorkspaceLayout(primary: .session(3), secondary: .files, expanded: .files, dividerFraction: 0.5)
        l.reveal(.session(3), keeping: .files)
        XCTAssertNil(l.expanded)
        XCTAssertEqual(l.visiblePanes, [.session(3), .files])
    }

    func testRevealInSinglePaneSwitchesToIt() {
        var l = WorkspaceLayout(primary: .files, secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.reveal(.session(3), keeping: .files)
        XCTAssertEqual(l.visiblePanes, [.session(3)])
    }

    func testDividerFractionIsClamped() {
        var l = split()
        l.setDividerFraction(0.05)
        XCTAssertEqual(l.dividerFraction, 0.2)
        l.setDividerFraction(0.65)
        XCTAssertEqual(l.dividerFraction, 0.65)
    }

    func testSessionIDs() {
        let l = WorkspaceLayout(primary: .session(4), secondary: .session(2), expanded: nil, dividerFraction: 0.5)
        XCTAssertEqual(l.sessionIDs, [4, 2])
        XCTAssertEqual(WorkspaceLayout.default.sessionIDs, [])
    }

    // MARK: - Header view buttons

    func testIsShowingFollowsTheVisiblePanes() {
        var l = split()
        XCTAssertTrue(l.isShowing(.board))
        XCTAssertTrue(l.isShowing(.terminal))
        XCTAssertFalse(l.isShowing(.files))
        l.toggleExpand(.session(1))
        XCTAssertFalse(l.isShowing(.board), "an expansion hides the other pane")
    }

    func testShowProjectViewNeverHidesTheTerminal() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .board, expanded: nil, dividerFraction: 0.5)
        l.showWorkbenchView(.files)
        XCTAssertEqual(l.visiblePanes, [.session(1), .files])

        l.toggleExpand(.files)
        l.showWorkbenchView(.board)
        XCTAssertEqual(l.visiblePanes, [.session(1), .board], "the expansion ends; the session stays")

        var single = WorkspaceLayout(primary: .session(1), secondary: nil, expanded: nil, dividerFraction: 0.5)
        single.showWorkbenchView(.board)
        XCTAssertEqual(single.visiblePanes, [.board], "a single pane switches")
    }

    func testShowProjectViewInASplitWithoutASession() {
        var l = WorkspaceLayout(primary: .board, secondary: .files, expanded: .files, dividerFraction: 0.5)
        l.showWorkbenchView(.board)
        XCTAssertEqual(l.visiblePanes, [.board, .files], "a pane in a slot comes back; the expansion ends")
    }

    func testHideClosesOnlyAPaneOfAVisibleSplit() {
        var l = split()
        l.hide(.board)
        XCTAssertEqual(l.visiblePanes, [.session(1)])
        XCTAssertFalse(l.isSplit)

        l.hide(.terminal)
        XCTAssertEqual(l.visiblePanes, [.session(1)], "the only pane stays")

        var expanded = split()
        expanded.toggleExpand(.board)
        expanded.hide(.board)
        XCTAssertEqual(expanded.visiblePanes, [.board], "an expanded pane stays")

        var other = split()
        other.hide(.files)
        XCTAssertEqual(other, split(), "a view not on screen changes nothing")
    }

    func testWorkspaceViewOfAPane() {
        XCTAssertEqual(WorkspaceView(.session(3)), .terminal)
        XCTAssertEqual(WorkspaceView(.board), .board)
        XCTAssertEqual(WorkspaceView(.files), .files)
        XCTAssertTrue(WorkspaceView.terminal.matches(.session(3)))
        XCTAssertFalse(WorkspaceView.board.matches(.files))
    }

    // POC (code viewer): the Files pane round-trips through the saved
    // layout, opens beside a terminal without displacing it, and is a
    // header view like the Board.
    func testFilesPaneRoundTripsAndKeepsTheTerminal() throws {
        var l = split()
        l.showWorkbenchView(.files)
        XCTAssertEqual(l.visiblePanes, [.files, .session(1)])
        XCTAssertEqual(WorkspaceView(.files), .files)
        XCTAssertTrue(l.isShowing(.files))
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)), l)
    }

    // #298: Analytics is a project-wide header view placed exactly like the Board.
    func testAnalyticsPlacesLikeTheBoardAndRoundTrips() throws {
        var l = split()
        l.showWorkbenchView(.analytics)
        XCTAssertEqual(l.visiblePanes, [.analytics, .session(1)])
        XCTAssertTrue(l.isShowing(.analytics))
        XCTAssertEqual(WorkspaceView(.analytics), .analytics)
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)), l)

        var single = WorkspaceLayout.default
        single.show(.analytics)
        XCTAssertEqual(single.primary, .analytics)
        var viaBoard = WorkspaceLayout.default
        viaBoard.show(.files)
        var viaAnalytics = viaBoard
        viaBoard.showWorkbenchView(.board)
        viaAnalytics.showWorkbenchView(.analytics)
        XCTAssertEqual(viaAnalytics.primary, .analytics)
        XCTAssertEqual(viaBoard.primary, .board)
    }

    // MARK: - ⌘↵ in the go-to palette

    func testOpenBesideSplitsASinglePaneWithItSecond() {
        var l = WorkspaceLayout(primary: .session(1), secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.openBeside(.session(2), keeping: .session(1))
        XCTAssertEqual(l.visiblePanes, [.session(1), .session(2)])
    }

    func testOpenBesideReplacesThePaneNotKept() {
        var l = WorkspaceLayout(primary: .board, secondary: .session(1), expanded: nil, dividerFraction: 0.5)
        l.openBeside(.session(2), keeping: .session(1))
        XCTAssertEqual(l.visiblePanes, [.session(2), .session(1)])

        l.openBeside(.session(3), keeping: .session(2))
        XCTAssertEqual(l.visiblePanes, [.session(2), .session(3)])
    }

    func testOpenBesideLeavesAPaneOnScreenAlone() {
        let l = WorkspaceLayout(primary: .board, secondary: .session(1), expanded: nil, dividerFraction: 0.5)
        var moved = l
        moved.openBeside(.session(1), keeping: .board)
        XCTAssertEqual(moved, l)

        var single = WorkspaceLayout(primary: .session(1), secondary: nil, expanded: nil, dividerFraction: 0.5)
        single.openBeside(.session(1), keeping: .session(1))
        XCTAssertFalse(single.isSplit)
    }

    func testOpenBesideOverAnExpansionShowsTheSplit() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .board, expanded: .session(1), dividerFraction: 0.5)
        l.openBeside(.session(2), keeping: .session(1))
        XCTAssertEqual(l.visiblePanes, [.session(1), .session(2)])
    }

    // MARK: - Workchat mode (#711)

    /// A layout saved before Workchat has no `workchatSessions` key: it
    /// decodes with no session in Workchat and every other field as saved.
    func testOldLayoutDecodesWithoutWorkchatSessions() {
        let old = #"{"primary":{"session":{"_0":3}},"secondary":{"board":{}},"expanded":{"board":{}},"dividerFraction":0.4}"#
        let decoded = WorkspaceLayout.decode(Data(old.utf8))
        XCTAssertEqual(decoded.primary, .session(3))
        XCTAssertEqual(decoded.secondary, .board)
        XCTAssertEqual(decoded.expanded, .board)
        XCTAssertEqual(decoded.dividerFraction, 0.4)
        XCTAssertEqual(decoded.workchatSessions, [])
    }

    func testWorkchatSessionsRoundTrip() throws {
        var l = WorkspaceLayout.default
        l.setMode(true, sessionID: 5)
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)), l)
    }

    /// A single pane swaps the session's terminal for its Workchat in the
    /// same slot, and back; the mode is recorded each time.
    func testToggleModeSwapsInPlace() {
        var l = WorkspaceLayout(primary: .session(7), secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.toggleMode(sessionID: 7)
        XCTAssertEqual(l.visiblePanes, [.sessionChat(7)])
        XCTAssertEqual(l.workchatSessions, [7])
        l.toggleMode(sessionID: 7)
        XCTAssertEqual(l.visiblePanes, [.session(7)])
        XCTAssertEqual(l.workchatSessions, [])
    }

    /// In a split only the slot holding the session swaps; the other slot
    /// and an expansion of the swapped slot follow as they should.
    func testToggleModeInSplitKeepsOtherSlot() {
        var l = WorkspaceLayout(primary: .board, secondary: .session(7), expanded: nil, dividerFraction: 0.5)
        l.toggleMode(sessionID: 7)
        XCTAssertEqual(l.primary, .board)
        XCTAssertEqual(l.secondary, .sessionChat(7))
        XCTAssertTrue(l.workchatSessions.contains(7))

        var expanded = WorkspaceLayout(primary: .sessionChat(7), secondary: .files, expanded: .sessionChat(7), dividerFraction: 0.5)
        expanded.setMode(true, sessionID: 7)
        expanded.toggleMode(sessionID: 7)
        XCTAssertEqual(expanded.primary, .session(7))
        XCTAssertEqual(expanded.secondary, .files)
        XCTAssertEqual(expanded.expanded, .session(7))
        XCTAssertFalse(expanded.workchatSessions.contains(7))

        // Both modes side by side: nothing moves, only the mode flips.
        var both = WorkspaceLayout(primary: .session(7), secondary: .sessionChat(7), expanded: nil, dividerFraction: 0.5)
        both.toggleMode(sessionID: 7)
        XCTAssertEqual(both.visiblePanes, [.session(7), .sessionChat(7)])
        XCTAssertEqual(both.workchatSessions, [7])
    }

    func testPaneForSessionUsesRememberedMode() {
        var l = WorkspaceLayout.default
        XCTAssertEqual(l.pane(forSession: 4), .session(4))
        l.setMode(true, sessionID: 4)
        XCTAssertEqual(l.pane(forSession: 4), .sessionChat(4))
        XCTAssertEqual(l.pane(forSession: 5), .session(5))
        l.setMode(false, sessionID: 4)
        XCTAssertEqual(l.pane(forSession: 4), .session(4))
    }

    func testForgetSessionDropsMode() {
        var l = WorkspaceLayout(primary: .sessionChat(7), secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.setMode(true, sessionID: 7)
        l.setMode(true, sessionID: 8)
        l.forgetSession(7, fallback: .board)
        XCTAssertEqual(l.visiblePanes, [.board])
        XCTAssertEqual(l.workchatSessions, [8])
    }

    /// A new session opens in the Terminal: creation records Terminal, even
    /// over an id remembered in Workchat.
    func testNewSessionDefaultsToTerminal() {
        var l = WorkspaceLayout.default
        XCTAssertEqual(l.pane(forSession: 9), .session(9))
        l.setMode(true, sessionID: 9)
        l.setMode(false, sessionID: 9)
        l.show(l.pane(forSession: 9))
        XCTAssertEqual(l.visiblePanes, [.session(9)])
    }

    /// The Session view follows a session put on screen in Workchat too.
    func testSessionReportFollowsAWorkchatPane() {
        var l = WorkspaceLayout(primary: .session(1), secondary: .sessionReport(1), expanded: nil, dividerFraction: 0.5)
        l.show(.sessionChat(2))
        XCTAssertEqual(l.visiblePanes, [.sessionChat(2), .sessionReport(2)])
    }

    /// Either mode counts as the session on screen; with both side by side
    /// ⌃` would change nothing visible, unless one of them is expanded.
    func testShowsSessionAndTogglesVisibly() {
        var l = WorkspaceLayout(primary: .sessionChat(7), secondary: nil, expanded: nil, dividerFraction: 0.5)
        XCTAssertTrue(l.showsSession(7))
        XCTAssertFalse(l.showsSession(8))
        XCTAssertTrue(l.togglesVisibly(sessionID: 7))
        l.split(with: .session(7))
        XCTAssertFalse(l.togglesVisibly(sessionID: 7))
        l.toggleExpand(.session(7))
        XCTAssertTrue(l.togglesVisibly(sessionID: 7))
    }

    func testShowsOtherMode() {
        var l = WorkspaceLayout(primary: .session(7), secondary: .sessionChat(7), expanded: nil, dividerFraction: 0.5)
        XCTAssertTrue(l.showsOtherMode(of: .session(7)))
        XCTAssertTrue(l.showsOtherMode(of: .sessionChat(7)))
        l.toggleExpand(.sessionChat(7))
        XCTAssertTrue(l.showsOtherMode(of: .session(7)), "the expanded Workchat holds the room")
        XCTAssertFalse(l.showsOtherMode(of: .sessionChat(7)))
        XCTAssertFalse(l.showsOtherMode(of: .board))
    }

    // MARK: - Session tab

    func testSessionTabLitForEverySessionFamilyPane() {
        for pane in [WorkspacePane.session(1), .sessionChat(1), .sessionReport(1), .changes(1)] {
            var l = WorkspaceLayout.default
            l.show(pane)
            XCTAssertTrue(l.isShowingSessionView, "\(pane)")
        }
        for pane in [WorkspacePane.board, .files, .analytics] {
            var l = WorkspaceLayout.default
            l.show(pane)
            XCTAssertFalse(l.isShowingSessionView, "\(pane)")
        }
        XCTAssertTrue(split().isShowingSessionView)
    }

    func testHideSessionViewsLeavesTheOtherPaneAlone() {
        var l = split()
        l.hideSessionViews()
        XCTAssertEqual(l.visiblePanes, [.board])
        XCTAssertFalse(l.isSplit)
    }

    func testHideSessionViewsNeverEmptiesThePage() {
        var single = WorkspaceLayout.default
        single.show(.session(1))
        let before = single
        single.hideSessionViews()
        XCTAssertEqual(single, before)

        var two = WorkspaceLayout.default
        two.show(.session(1))
        two.split(with: .sessionReport(1))
        let both = two
        two.hideSessionViews()
        XCTAssertEqual(two, both)
    }

    func testSessionIDOfAnySessionPane() {
        for pane in [WorkspacePane.session(7), .sessionChat(7), .sessionReport(7), .changes(7)] {
            XCTAssertEqual(WorkspaceLayout.sessionID(ofAny: pane), 7)
        }
        XCTAssertNil(WorkspaceLayout.sessionID(ofAny: .board))
    }

    // MARK: - Watchman (spec 2026-12-09-watchman-mode §4)

    /// A session Watchman has shows its Watchman view in its slot, whichever
    /// mode it was in, and no way of showing it brings the terminal back.
    func testArmedSessionPaneIsWatchman() {
        var l = split()
        l.toggleExpand(.session(1))
        l.reconcile(watchmanSessions: [1])
        XCTAssertEqual(l.secondary, .sessionWatchman(1))
        XCTAssertEqual(l.expanded, .sessionWatchman(1), "the expansion follows")
        XCTAssertEqual(l.pane(forSession: 1), .sessionWatchman(1))
        XCTAssertEqual(l.shownSessionIDs, [1])
        XCTAssertTrue(l.showsSession(1))

        for pane: WorkspacePane in [.session(1), .sessionChat(1)] {
            var shown = WorkspaceLayout.default
            shown.reconcile(watchmanSessions: [1])
            shown.show(pane)
            XCTAssertEqual(shown.visiblePanes, [.sessionWatchman(1)])
            shown = .default
            shown.reconcile(watchmanSessions: [1])
            shown.split(with: pane)
            XCTAssertEqual(shown.visiblePanes, [.board, .sessionWatchman(1)])
            shown.replace(.board, with: .files)
            shown.reveal(pane, keeping: .files)
            shown.openBeside(pane, keeping: .files)
            XCTAssertEqual(shown.visiblePanes, [.files, .sessionWatchman(1)])
        }
        // Another session is not touched.
        l.show(.session(2))
        XCTAssertEqual(l.secondary, .session(2))
        // Both modes side by side become one pane.
        var both = WorkspaceLayout.default
        both.show(.session(1))
        both.split(with: .sessionChat(1))
        both.reconcile(watchmanSessions: [1])
        XCTAssertEqual(both.visiblePanes, [.sessionWatchman(1)])
        XCTAssertFalse(both.isSplit)
    }

    /// Nothing done while Watchman has the session changes its remembered
    /// mode, so Take back returns to it.
    func testTakeBackRestoresMode() {
        for workchat in [true, false] {
            var l = WorkspaceLayout.default
            l.setMode(workchat, sessionID: 1)
            l.show(l.pane(forSession: 1))
            let before = l
            l.reconcile(watchmanSessions: [1])
            XCTAssertFalse(l.togglesVisibly(sessionID: 1))
            l.toggleMode(sessionID: 1)
            l.setMode(!workchat, sessionID: 1)
            XCTAssertEqual(l.visiblePanes, [.sessionWatchman(1)])
            l.reconcile(watchmanSessions: [])
            XCTAssertEqual(l, before)
        }
    }

    /// The Watchman view saved over the panes a hand-over found gives back
    /// exactly those panes on Take back — the secondary slot, the mode on
    /// screen, not the remembered one — after a restart too.
    func testTakeBackRestoresTheSecondarySlotAfterARestart() throws {
        var l = WorkspaceLayout.default
        l.split(with: .sessionChat(1))
        let before = l
        l.reconcile(watchmanSessions: [1])
        XCTAssertEqual(l.visiblePanes, [.board, .sessionWatchman(1)])
        var restored = WorkspaceLayout.decode(try JSONEncoder().encode(l))
        restored.reconcile(watchmanSessions: [1])
        XCTAssertEqual(restored.visiblePanes, [.board, .sessionWatchman(1)])
        restored.reconcile(watchmanSessions: [])
        XCTAssertEqual(restored, before)
        XCTAssertEqual(restored.workchatSessions, [], "the remembered mode is not touched")
    }

    /// A Terminal and Workchat of one session side by side become one
    /// Watchman view; Take back, after a restart, brings the split back with
    /// its expansion.
    func testTakeBackRestoresATerminalAndWorkchatSplit() throws {
        var l = WorkspaceLayout.default
        l.setMode(true, sessionID: 1)
        l.show(.session(1))
        l.split(with: .sessionChat(1))
        l.toggleExpand(.session(1))
        let before = l
        l.reconcile(watchmanSessions: [1])
        XCTAssertEqual(l.visiblePanes, [.sessionWatchman(1)])
        XCTAssertFalse(l.isSplit)
        var restored = WorkspaceLayout.decode(try JSONEncoder().encode(l))
        restored.reconcile(watchmanSessions: [1])
        restored.reconcile(watchmanSessions: [])
        XCTAssertEqual(restored, before)
    }

    /// The Workchat was expanded in a Terminal/Workchat split; Watchman's view, later split with the Board and
    /// expanded, gives its expansion on Take back to the pane that replaces it — never to one in no slot.
    func testTakeBackExpandsOnlyAPaneInASlot() {
        var l = WorkspaceLayout.default
        l.setMode(true, sessionID: 1)
        l.show(.session(1))
        l.split(with: .sessionChat(1))
        l.toggleExpand(.sessionChat(1))
        l.reconcile(watchmanSessions: [1])
        XCTAssertEqual(l.visiblePanes, [.sessionWatchman(1)])
        l.split(with: .board)
        l.toggleExpand(.sessionWatchman(1))
        l.reconcile(watchmanSessions: [])
        XCTAssertEqual(l.primary, .session(1))
        XCTAssertEqual(l.secondary, .board)
        XCTAssertEqual(l.expanded, .session(1), "the expansion moves to the pane that replaced the Watchman view")
        XCTAssertTrue([l.primary, l.secondary].contains(l.expanded))
    }

    /// Goal reached (spec 2026-12-09-watchman-mode D12): the Watchman view
    /// on screen stays with its report, though the session is the owner's
    /// again; nowhere else does it open, and the mode switch leaves it for
    /// the remembered mode. A restart that restores it keeps it too.
    func testReachedGoalKeepsWatchmanPane() {
        var l = WorkspaceLayout.default
        l.setMode(true, sessionID: 1)
        l.show(.session(1))
        l.reconcile(watchmanSessions: [1])
        XCTAssertEqual(l.visiblePanes, [.sessionWatchman(1)])
        l.reconcile(watchmanSessions: [], reached: [1])
        XCTAssertEqual(l.visiblePanes, [.sessionWatchman(1)], "the report stays on screen")
        XCTAssertFalse(l.isWithWatchman(1))
        XCTAssertEqual(l.pane(forSession: 1), .sessionChat(1), "opened anew, it is the owner's mode")
        var restored = WorkspaceLayout.decode(try? JSONEncoder().encode(l))
        restored.reconcile(watchmanSessions: [], reached: [1])
        XCTAssertEqual(restored.visiblePanes, [.sessionWatchman(1)], "a restart keeps the view")
        l.toggleMode(sessionID: 1)
        XCTAssertEqual(l.visiblePanes, [.sessionChat(1)])
        // Not reached any more (a new goal written): the view goes as before.
        var gone = restored
        gone.reconcile(watchmanSessions: [])
        XCTAssertEqual(gone.visiblePanes, [.sessionChat(1)])
        // Handed over again: the Watchman view as usual.
        restored.reconcile(watchmanSessions: [1], reached: [1])
        XCTAssertTrue(restored.isWithWatchman(1))
    }

    /// The pane an entry of the split's picker opens for an armed session.
    func testSplitPickerOffersWatchmanForArmed() {
        var l = split()
        XCTAssertFalse(l.isWithWatchman(1))
        XCTAssertEqual(l.offered(.sessionChat(1)), .sessionChat(1))
        l.reconcile(watchmanSessions: [1])
        XCTAssertTrue(l.isWithWatchman(1))
        XCTAssertEqual(l.offered(.sessionChat(1)), .sessionWatchman(1))
        XCTAssertEqual(l.offered(.session(1)), .sessionWatchman(1))
        XCTAssertEqual(l.offered(.sessionReport(1)), .sessionReport(1))
        XCTAssertEqual(l.offered(.session(2)), .session(2))
    }

    /// A session deleted while its Watchman view is open leaves the layout.
    func testForgetSessionDropsItsWatchmanPane() {
        var l = WorkspaceLayout.default
        l.reconcile(watchmanSessions: [1])
        l.show(.session(1))
        XCTAssertEqual(l.referencedSessionIDs, [1])
        l.forgetSession(1, fallback: .board)
        XCTAssertEqual(l.visiblePanes, [.board])
    }

    /// The saved layout keeps the pane, never who has the session; what it
    /// cannot restore falls back: a session taken back meanwhile to its
    /// mode, a pane this build does not know to the default.
    func testSavedWatchmanPaneIsRestoredOrFallsBack() throws {
        var l = WorkspaceLayout.default
        l.setMode(true, sessionID: 1)
        l.reconcile(watchmanSessions: [1])
        l.show(.session(1))
        let data = try JSONEncoder().encode(l)
        XCTAssertFalse(try XCTUnwrap(String(bytes: data, encoding: .utf8)).contains("watchmanSessions"))
        var restored = WorkspaceLayout.decode(data)
        XCTAssertEqual(restored.primary, .sessionWatchman(1))
        XCTAssertFalse(restored.togglesVisibly(sessionID: 1), "not known yet: nothing is offered")
        restored.reconcile(watchmanSessions: [])
        XCTAssertEqual(restored.primary, .sessionChat(1))

        let unknown = Data(#"{"primary":{"sessionFuture":{"_0":1}},"dividerFraction":0.5}"#.utf8)
        XCTAssertEqual(WorkspaceLayout.decode(unknown), .default)
    }
}
