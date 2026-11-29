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
    /// naming it decodes to `.default`, as a pane this build does not know
    /// always has (the Files precedent).
    func testASavedLayoutNamingTheDocumentsPaneDecodesToDefault() {
        let saved = { (pane: String) in
            Data(#"{"primary":{"session":{"_0":3}},"secondary":{"\#(pane)":{}},"dividerFraction":0.4}"#.utf8)
        }
        XCTAssertEqual(WorkspaceLayout.decode(saved("files")).visiblePanes, [.session(3), .files],
                       "the same layout with a known pane still reads")
        XCTAssertEqual(WorkspaceLayout.decode(saved("documents")), .default)
        let expanded = #"{"primary":{"board":{}},"secondary":{"files":{}},"expanded":{"documents":{}},"dividerFraction":0.5}"#
        XCTAssertEqual(WorkspaceLayout.decode(Data(expanded.utf8)), .default)
    }

    func testTheHeaderViewsAreTerminalSessionBoardFilesAnalyticsChangesAndChat() {
        XCTAssertEqual(WorkspaceView.allCases, [.terminal, .report, .board, .files, .analytics, .changes, .chat])
        XCTAssertEqual(WorkspaceView(.sessionReport(4)), .report)
        XCTAssertEqual(WorkspaceView(.sessionChat(4)), .chat)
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

    /// A layout saved before the Session view decodes as it was; one naming
    /// a pane this build does not know decodes to `.default`.
    func testOldLayoutsStillDecodeAndAnUnknownPaneGivesDefault() throws {
        let old = #"{"primary":{"session":{"_0":3}},"secondary":{"board":{}},"expanded":{"board":{}},"dividerFraction":0.4}"#
        let decoded = WorkspaceLayout.decode(Data(old.utf8))
        XCTAssertEqual(decoded.visiblePanes, [.board])
        XCTAssertEqual(decoded.primary, .session(3))
        XCTAssertEqual(decoded.dividerFraction, 0.4)
        let unknown = #"{"primary":{"session":{"_0":3}},"secondary":{"timeline":{"_0":3}},"dividerFraction":0.4}"#
        XCTAssertEqual(WorkspaceLayout.decode(Data(unknown.utf8)), .default)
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

    /// A fresh start opens in the mode last chosen (#2465): Terminal until
    /// the owner picks one, even over an id remembered in Workchat.
    func testNewSessionDefaultsToTerminal() {
        var l = WorkspaceLayout.default
        XCTAssertEqual(l.pane(forSession: 9), .session(9))
        l.setMode(true, sessionID: 9)
        l.setFreshMode(sessionID: 9)
        l.show(l.pane(forSession: 9))
        XCTAssertEqual(l.visiblePanes, [.session(9)])
    }

    /// An explicit choice is the session's mode and the workbench's: the
    /// next fresh start opens in it; `setMode` records the session only.
    func testChooseModeIsTheModeAFreshStartOpensIn() {
        var l = WorkspaceLayout.default
        l.setMode(true, sessionID: 1)
        XCTAssertFalse(l.prefersWorkchat, "a plain record is not a choice")
        l.chooseMode(true, sessionID: 2)
        XCTAssertEqual(l.workchatSessions, [1, 2])
        XCTAssertTrue(l.prefersWorkchat)
        l.setFreshMode(sessionID: 3)
        XCTAssertEqual(l.pane(forSession: 3), .sessionChat(3), "a new session opens in Workchat")
        l.chooseMode(false, sessionID: 2)
        l.setFreshMode(sessionID: 4)
        XCTAssertEqual(l.pane(forSession: 4), .session(4), "and in Terminal once Terminal was chosen")
        XCTAssertEqual(l.pane(forSession: 3), .sessionChat(3), "an existing session keeps its own mode")
    }

    /// The strip's switch and ⌃` are choices; a detour to the terminal
    /// (`remembered: false`, Show in Terminal) moves the session only.
    func testToggleModeRemembersTheChoiceUnlessADetour() {
        var l = WorkspaceLayout(primary: .session(7), secondary: nil, expanded: nil, dividerFraction: 0.5)
        l.toggleMode(sessionID: 7)
        XCTAssertTrue(l.prefersWorkchat)
        l.toggleMode(sessionID: 7, remembered: false)
        XCTAssertEqual(l.visiblePanes, [.session(7)])
        XCTAssertFalse(l.workchatSessions.contains(7))
        XCTAssertTrue(l.prefersWorkchat, "the detour keeps the preferred mode")
        // Neither mode on screen: only the mode flips, and it is a choice.
        var off = WorkspaceLayout.default
        off.toggleMode(sessionID: 5)
        XCTAssertEqual(off.workchatSessions, [5])
        XCTAssertTrue(off.prefersWorkchat)
    }

    /// Both modes in a split, one expanded: the expansion moves to the
    /// other, and that destination is the mode recorded (codex P2-6).
    func testToggleModeOfAnExpandedSplitRecordsTheDestination() {
        var l = WorkspaceLayout(primary: .session(7), secondary: .sessionChat(7), expanded: .session(7), dividerFraction: 0.5)
        l.setMode(true, sessionID: 7) // a record that disagrees with the expansion
        l.toggleMode(sessionID: 7)
        XCTAssertEqual(l.expanded, .sessionChat(7))
        XCTAssertTrue(l.workchatSessions.contains(7))
        XCTAssertTrue(l.prefersWorkchat)
        l.setMode(false, sessionID: 7)
        l.toggleMode(sessionID: 7)
        XCTAssertEqual(l.expanded, .session(7))
        XCTAssertFalse(l.workchatSessions.contains(7))
        XCTAssertFalse(l.prefersWorkchat)
    }

    /// A layout saved before #2465 has no `prefersWorkchat`: Terminal, with
    /// its remembered sessions as saved; the field round-trips.
    func testOldLayoutDecodesWithoutThePreferredMode() throws {
        let old = #"{"primary":{"sessionChat":{"_0":3}},"dividerFraction":0.5,"workchatSessions":[3]}"#
        let decoded = WorkspaceLayout.decode(Data(old.utf8))
        XCTAssertEqual(decoded.primary, .sessionChat(3))
        XCTAssertEqual(decoded.workchatSessions, [3])
        XCTAssertFalse(decoded.prefersWorkchat)
        var l = decoded
        l.chooseMode(true, sessionID: 3)
        XCTAssertEqual(WorkspaceLayout.decode(try JSONEncoder().encode(l)), l)
        XCTAssertTrue(WorkspaceLayout.decode(try JSONEncoder().encode(l)).prefersWorkchat)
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
}
