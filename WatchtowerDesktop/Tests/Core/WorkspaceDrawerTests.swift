import XCTest
@testable import WatchtowerCore

/// Which pane a drawer takes on a page with two (spec
/// 2026-12-27-ask-replaces-side-pane), and the widths of both.
final class WorkspaceDrawerTests: XCTestCase {
    private func split(_ first: WorkspacePane, _ second: WorkspacePane) -> WorkspaceLayout {
        WorkspaceLayout(primary: first, secondary: second, expanded: nil, dividerFraction: 0.5)
    }

    private func placed(
        _ layout: WorkspaceLayout, asks: WorkspaceDrawer.Content? = nil, browsers: Set<Int64> = [], tuning: Int64? = nil
    ) -> WorkspaceDrawer? {
        WorkspaceDrawer.placed(in: layout, asks: asks, browsers: browsers, tuning: tuning)
    }

    private func frames(
        _ total: CGFloat, fraction: Double = 0.5, covered: Int?, expanded: Bool = false
    ) -> WorkspaceSplitFrames {
        .frames(total: total, handle: 7, fraction: fraction, coveredSlot: covered, expanded: expanded, minDrawer: 320, minHost: 200)
    }

    // MARK: - Which pane

    /// B1: every kind of host, in either slot.
    func testTheDrawerTakesTheSlotOfThePaneThatIsNotItsHost() {
        for host in [WorkspacePane.session(1), .sessionChat(1), .sessionWatchman(1), .changes(1), .analytics] {
            let expected = WorkspaceDrawer(content: .asks(sessionID: 1), host: host, covered: .board)
            XCTAssertEqual(placed(split(host, .board), asks: .asks(sessionID: 1), tuning: 1), expected)
            XCTAssertEqual(placed(split(.board, host), asks: .asks(sessionID: 1), tuning: 1), expected, "the host on the right")
        }
        XCTAssertNil(placed(split(.analytics, .board), asks: .asks(sessionID: 1), tuning: 2), "another session is tuned")
    }

    /// Two panes of one session: its terminal hosts, then its Workchat.
    func testOneSessionInBothPanesHasOneHost() {
        XCTAssertEqual(placed(split(.sessionChat(1), .session(1)), asks: .asks(sessionID: 1))?.host, .session(1))
        XCTAssertEqual(placed(split(.changes(1), .sessionChat(1)), asks: .asks(sessionID: 1))?.host, .sessionChat(1))
        XCTAssertEqual(placed(split(.sessionChat(1), .session(1)), browsers: [1])?.host, .session(1))
    }

    /// B2.
    func testAnAskWithNoSessionTakesTheSecondSlot() {
        XCTAssertEqual(placed(split(.session(1), .board), asks: .asks(sessionID: nil), browsers: [1]),
                       WorkspaceDrawer(content: .asks(sessionID: nil), host: nil, covered: .board))
    }

    /// B9.
    func testAnAskWinsOverABrowserAndTheFirstPanesBrowserOverTheSecond() {
        let both = split(.session(1), .session(2))
        XCTAssertEqual(placed(both, asks: .asks(sessionID: 2), browsers: [1, 2]),
                       WorkspaceDrawer(content: .asks(sessionID: 2), host: .session(2), covered: .session(1)))
        XCTAssertEqual(placed(both, browsers: [1, 2]),
                       WorkspaceDrawer(content: .browser(sessionID: 1), host: .session(1), covered: .session(2)))
        XCTAssertEqual(placed(both, browsers: [2])?.covered, .session(1))
        XCTAssertEqual(placed(both, asks: .asks(sessionID: 3), browsers: [2])?.content, .browser(sessionID: 2),
                       "an ask of a session off screen takes nothing")
    }

    /// A browser sits beside its session, not beside its Branch review.
    func testABrowserHasNoHostInBranchReviewOrAnalytics() {
        XCTAssertNil(placed(split(.changes(1), .analytics), browsers: [1], tuning: 1))
    }

    /// B10.
    func testOnePaneOnScreenHasNoSplitDrawer() {
        var layout = split(.session(1), .board)
        layout.toggleExpand(.session(1))
        XCTAssertNil(placed(layout, asks: .asks(sessionID: 1), browsers: [1]))
        layout.unsplit()
        XCTAssertNil(placed(layout, asks: .asks(sessionID: nil)))
    }

    // MARK: - Widths

    /// B1: the drawer has the slot's width and the host keeps its own.
    func testTheDrawerHasTheCoveredSlotsWidth() {
        let none = frames(1207, fraction: 0.6, covered: nil)
        XCTAssertEqual(none.slots, [720, 480])
        XCTAssertEqual(none.drawer, 0)
        let right = frames(1207, fraction: 0.6, covered: 1)
        XCTAssertEqual(right.slots, none.slots)
        XCTAssertEqual(right.panes, none.panes)
        XCTAssertEqual([right.drawerX, right.drawer], [727, 480])
        let left = frames(1207, fraction: 0.6, covered: 0)
        XCTAssertEqual(left.slots, none.slots)
        XCTAssertEqual([left.drawerX, left.drawer], [0, 720])
        XCTAssertFalse(left.covers || right.covers)
    }

    /// B5: a narrow slot grows, the pane under the drawer keeps its size.
    func testANarrowSlotGrowsWhileTheHostKeepsItsMinimum() {
        let right = frames(807, fraction: 0.75, covered: 1)
        XCTAssertEqual(right, .init(slots: [480, 320], panes: [480, 200], drawerX: 487, drawer: 320, covers: false))
        let left = frames(807, fraction: 0.25, covered: 0)
        XCTAssertEqual(left, .init(slots: [320, 480], panes: [200, 480], drawerX: 0, drawer: 320, covers: false))
        XCTAssertEqual(frames(527, fraction: 0.5, covered: 1).slots, [200, 320], "the last width with room")
    }

    /// B5: no room for both, so the drawer covers the page and resizes nothing.
    func testWithoutRoomForBothTheDrawerCoversThePage() {
        let tight = frames(526, fraction: 0.5, covered: 1)
        XCTAssertTrue(tight.covers)
        XCTAssertEqual([tight.drawerX, tight.drawer], [0, 526])
        XCTAssertEqual(tight.panes, frames(526, fraction: 0.5, covered: nil).panes)
    }

    /// B5: the page's width alone decides, so dragging the divider never flips it.
    func testRoomForBothDoesNotDependOnTheDivider() {
        for fraction in [0.1, 0.3, 0.5, 0.9] {
            for covered in [0, 1] {
                XCTAssertTrue(frames(526, fraction: fraction, covered: covered).covers, "\(fraction) \(covered)")
                XCTAssertFalse(frames(527, fraction: fraction, covered: covered).covers, "\(fraction) \(covered)")
            }
        }
        XCTAssertEqual(frames(807, fraction: 0.1, covered: 1).slots, [80, 720], "a host the owner made narrow stays so")
    }

    /// B6: over both panes, which keep the widths they had beside it.
    func testExpandedCoversBothPanesAndResizesNone() {
        for total in [807.0, 1207] {
            let beside = frames(total, fraction: 0.75, covered: 1)
            let expanded = frames(total, fraction: 0.75, covered: 1, expanded: true)
            XCTAssertTrue(expanded.covers)
            XCTAssertEqual([expanded.drawerX, expanded.drawer], [0, total])
            XCTAssertEqual(expanded.panes, beside.panes)
            XCTAssertEqual(expanded.slots, beside.slots)
        }
    }
}
