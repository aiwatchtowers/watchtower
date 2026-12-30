import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore

/// Home's grid (Home switches spec, "Layout"): two aligned columns at 3 : 2,
/// the left column sets the height of rows 1–2, Day never does; row 3 as
/// tall as its taller side; one column below the breakpoint. And the header:
/// "Home" and the date, nothing else.
@MainActor
extension HomeViewTests {
    private static func gridHeights(
        waiting: CGFloat = 300,
        workbench: CGFloat? = 200,
        dayFloor: CGFloat = 400,
        dayNatural: CGFloat = 400,
        learn: CGFloat? = nil,
        watchman: CGFloat? = 60,
        numbers: CGFloat? = 120,
        modules: CGFloat? = nil
    ) -> HomeGridHeights {
        HomeGridHeights(
            waiting: waiting, workbench: workbench, dayFloor: dayFloor, dayNatural: dayNatural, learn: learn,
            watchman: watchman, numbers: numbers, modules: modules)
    }

    private static func gridFrames(width: CGFloat = 1_000, _ heights: HomeGridHeights) -> [HomeGridSlot: CGRect] {
        HomeGridLayout.frames(width: width, spacing: 20, heights: heights)
    }

    func testGridLeftColumnSetsRowHeight() throws {
        let frames = Self.gridFrames(Self.gridHeights())
        let day = try XCTUnwrap(frames[.day])
        XCTAssertEqual(day, CGRect(x: 608, y: 0, width: 392, height: 520), "Day fills waiting + spacing + workbench")
        XCTAssertEqual(frames[.waiting], CGRect(x: 0, y: 0, width: 588, height: 300))
        XCTAssertEqual(frames[.workbench], CGRect(x: 0, y: 320, width: 588, height: 200))
    }

    func testGridDayNeverDrivesRowHeight() throws {
        let frames = Self.gridFrames(Self.gridHeights(dayNatural: 1_200))
        XCTAssertEqual(frames[.day]?.height, 520)
        XCTAssertEqual(frames[.workbench]?.height, 200, "no empty band under Workbench")
        XCTAssertEqual(frames[.watchman]?.minY, 540, "row 3 starts under the left column")
    }

    func testGridLeftShorterThanDayFloorStretchesLastLeftBlock() throws {
        let frames = Self.gridFrames(Self.gridHeights(waiting: 260, workbench: nil, dayFloor: 430))
        XCTAssertEqual(frames[.waiting], CGRect(x: 0, y: 0, width: 588, height: 430))
        XCTAssertEqual(frames[.day]?.height, 430)
        XCTAssertNil(frames[.workbench])
        // With Workbench shown it is the last left block, top-aligned under Waiting.
        let both = Self.gridFrames(Self.gridHeights(waiting: 100, workbench: 100, dayFloor: 430))
        XCTAssertEqual(both[.waiting]?.height, 100)
        XCTAssertEqual(both[.workbench], CGRect(x: 0, y: 120, width: 588, height: 310))
    }

    func testGridRowThreeNumbersTakesDifference() throws {
        let frames = Self.gridFrames(Self.gridHeights(learn: 300, watchman: 60, numbers: 120))
        XCTAssertEqual(frames[.learn], CGRect(x: 0, y: 540, width: 588, height: 300))
        XCTAssertEqual(frames[.watchman], CGRect(x: 608, y: 540, width: 392, height: 60), "Watchman never stretches")
        XCTAssertEqual(frames[.numbers], CGRect(x: 608, y: 620, width: 392, height: 220))
        // The right side taller: Learn takes its height.
        let tall = Self.gridFrames(Self.gridHeights(learn: 100, watchman: 60, numbers: 120))
        XCTAssertEqual(tall[.learn]?.height, 200)
        XCTAssertEqual(tall[.numbers]?.height, 120)
    }

    func testLearnHiddenRowThreeNumbersLeftWatchmanRight() throws {
        let frames = Self.gridFrames(Self.gridHeights(learn: nil, watchman: 60, numbers: 120))
        XCTAssertNil(frames[.learn])
        XCTAssertEqual(frames[.numbers], CGRect(x: 0, y: 540, width: 588, height: 120))
        XCTAssertEqual(frames[.watchman], CGRect(x: 608, y: 540, width: 392, height: 120))
        XCTAssertEqual(
            HomeGridLayout.columnWidths(width: 1_000, spacing: 20, hasLearn: false, hasWatchman: true)[.numbers], 588,
            "Numbers is measured at the left column's width")
    }

    func testGridClosesTheGapWithoutWatchman() throws {
        let full = CGRect(x: 0, y: 540, width: 1_000, height: 120)
        let learn = Self.gridFrames(Self.gridHeights(learn: 300, watchman: nil, numbers: 120))
        XCTAssertNil(learn[.watchman])
        XCTAssertEqual(learn[.learn], CGRect(x: 0, y: 540, width: 588, height: 300))
        XCTAssertEqual(learn[.numbers], CGRect(x: 608, y: 540, width: 392, height: 300), "starts where Watchman would")

        let alone = Self.gridFrames(Self.gridHeights(learn: nil, watchman: nil, numbers: 120))
        XCTAssertEqual(alone[.numbers], full, "Learn hidden too")
        XCTAssertEqual(
            HomeGridLayout.columnWidths(width: 1_000, spacing: 20, hasLearn: false, hasWatchman: false)[.numbers], 1_000,
            "measured at the width it gets")

        let noNumbers = Self.gridFrames(Self.gridHeights(learn: 300, watchman: nil, numbers: nil))
        XCTAssertEqual(noNumbers.values.map(\.maxY).max(), 840)
        let bare = Self.gridFrames(Self.gridHeights(learn: nil, watchman: nil, numbers: nil))
        XCTAssertEqual(bare.values.map(\.maxY).max(), 520, "no empty row 3")

        let narrow = Self.gridFrames(width: 800, Self.gridHeights(learn: 300, watchman: nil, numbers: 120))
        XCTAssertEqual(narrow[.numbers]?.minY, (narrow[.learn]?.maxY ?? 0) + 20)
    }

    /// The whole width under rows 1–2; row 3 moves down by it.
    func testGridModulesCardStandsAboveRowThree() throws {
        let frames = Self.gridFrames(Self.gridHeights(learn: 300, modules: 90))
        XCTAssertEqual(frames[.modules], CGRect(x: 0, y: 540, width: 1_000, height: 90))
        XCTAssertEqual(frames[.learn]?.minY, 650)
        XCTAssertEqual(frames[.watchman]?.minY, 650)
        XCTAssertEqual(HomeGridLayout.columnWidths(width: 1_000, spacing: 20, hasLearn: true, hasWatchman: true)[.modules], 1_000)

        let narrow = Self.gridFrames(width: 800, Self.gridHeights(learn: 300, modules: 140))
        XCTAssertEqual(narrow[.modules]?.minY, (narrow[.workbench]?.maxY ?? 0) + 20)
        XCTAssertEqual(narrow[.learn]?.minY, (narrow[.modules]?.maxY ?? 0) + 20)
        XCTAssertEqual(narrow[.modules]?.width, 800)
    }

    func testGridColumnsThreeToTwo() {
        let split = HomeGridLayout.split(width: 1_000, spacing: 20)
        XCTAssertEqual(split.left, 588)
        XCTAssertEqual(split.right, 392)
        XCTAssertFalse(HomeColumnsLayout.isTwoColumn(899))
        XCTAssertTrue(HomeColumnsLayout.isTwoColumn(HomeContent.twoColumnWidth))
    }

    func testNarrowOrder() throws {
        let frames = Self.gridFrames(
            width: 800, Self.gridHeights(dayFloor: 400, dayNatural: 500, learn: 300, watchman: 60, numbers: 120))
        let order: [HomeGridSlot] = [.waiting, .day, .workbench, .learn, .watchman, .numbers]
        let tops = try order.map { try XCTUnwrap(frames[$0]).minY }
        XCTAssertEqual(tops, tops.sorted())
        XCTAssertEqual(Set(tops).count, order.count)
        XCTAssertEqual(frames[.day], CGRect(x: 0, y: 320, width: 800, height: 500), "Day: its floor or more, full width")
        XCTAssertTrue(order.allSatisfy { frames[$0]?.width == 800 && frames[$0]?.minX == 0 })
    }

    func testHeaderShowsHomeAndDateOnly() throws {
        var components = DateComponents()
        (components.year, components.month, components.day, components.hour) = (2026, 12, 8, 9)
        let tuesday = try XCTUnwrap(Calendar.current.date(from: components))
        let page = HomeContent(snapshot: nil, today: tuesday, onLink: { _ in }, onHideGettingReady: {})
        let all = try page.inspect().findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertTrue(all.contains("Home"))
        XCTAssertTrue(all.contains("Tuesday, December 8"))
        XCTAssertFalse(all.contains { $0.contains("Good") }, "no greeting: \(all)")
    }

    func testNoHelpLine() throws {
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current), numbers: HomeNumbers())
        for page in [
            HomeContent(snapshot: snapshot, today: Date(), onLink: { _ in }, onHideGettingReady: {}),
            HomeContent(snapshot: nil, today: Date(), onLink: { _ in }, onHideGettingReady: {})
        ] {
            let all = try page.inspect().findAll(ViewType.Text.self).map { try $0.string() }
            XCTAssertFalse(all.contains { $0.contains("Stuck?") }, "\(all)")
            XCTAssertThrowsError(try page.inspect().find(ViewType.Link.self))
            XCTAssertThrowsError(try page.inspect().find(text: "User Guide"))
        }
        // Watchman's block shows on a quiet night too.
        let all = try HomeContent(snapshot: snapshot, today: Date(), onLink: { _ in }, onHideGettingReady: {})
            .inspect().findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertTrue(all.contains(WatchmanHomeRow.quietLine))
    }
}
