import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Home's Waiting for you with its New / Older switch (Home switches spec
/// §1, D15): each view's lines, the more lines and where they open, no
/// prominent row button, the rows that fill Day's floor, and the owner's
/// press on the switch.
@MainActor
extension HomeViewTests {
    /// A feed with `new` New approvals and `older` older ones listed, its
    /// approvals folder counting `newCount` New and `olderCount` older.
    private static func waitingFeed(new: Int, older: Int, newCount: Int? = nil, olderCount: Int? = nil) throws -> Feed {
        let now = Date()
        var cards = try (0..<new).map { index in
            var card = try InboxListFeeds.approval("a\(index + 1)", title: "Create target “New \(index + 1)”")
            card.stamp = ISO8601DateFormatter().string(from: now.addingTimeInterval(-Double(index + 1) * 600))
            return card
        }
        cards += try (0..<older).map { index in
            var card = try InboxListFeeds.olderApproval("a\(new + index + 1)", title: "Create target “Old \(index + 1)”")
            card.stamp = ISO8601DateFormatter().string(from: now.addingTimeInterval(-Double(8 + index) * 86400))
            return card
        }
        var approvals = InboxListFeeds.approvals
        approvals.waiting = (newCount ?? new) + (olderCount ?? older)
        approvals.count = approvals.waiting
        approvals.waitingOlder = olderCount ?? older
        return InboxListFeeds.feed(folders: [InboxListFeeds.root, approvals, InboxListFeeds.release], cards: cards)
    }

    private static func waitingModel(new: Int, older: Int, newCount: Int? = nil, olderCount: Int? = nil) throws -> HomeWaitingModel {
        HomeWaitingModel(
            feed: try waitingFeed(new: new, older: older, newCount: newCount, olderCount: olderCount), records: [:],
            now: Date())
    }

    private static func waitingView(
        _ waiting: HomeWaitingModel?,
        view: HomeWaitingView = .new,
        readFailed: Bool = false,
        space: HomeWaitingSpace = HomeWaitingSpace(),
        onView: @escaping (HomeWaitingView) -> Void = { _ in },
        onRetry: @escaping () -> Void = {},
        onOpen: @escaping (HomeInboxDestination) -> Void = { _ in }
    ) -> HomeWaitingZoneView {
        HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting, readFailed: readFailed), view: view, onView: onView,
            onAct: { _ in }, onOpen: onOpen, onRetry: onRetry, space: space)
    }

    private static func rowButtons(_ zone: HomeWaitingZoneView) throws -> [InspectableView<ViewType.Button>] {
        try zone.inspect().findAll(ViewType.Button.self) { button in
            ["Approve", "Review", "Done", "Reply"].contains(try button.labelView().text().string())
        }
    }

    func testWaitingSwitchViews() throws {
        let waiting = try Self.waitingModel(new: 3, older: 5, olderCount: 234)
        let new = try texts(Self.waitingView(waiting))
        XCTAssertTrue(new.contains("New · 3"), "\(new)")
        XCTAssertTrue(new.contains("Older · 234"), "\(new)")
        XCTAssertTrue(new.contains("234 older than 7 days are under Older."), "\(new)")
        XCTAssertFalse(new.contains(HomeWaitingZoneView.olderLead), "New has no lead line")
        XCTAssertTrue(new.contains("Create target “New 1”"))
        XCTAssertFalse(new.contains("Create target “Old 1”"))

        let older = try texts(Self.waitingView(waiting, view: .older))
        XCTAssertTrue(older.contains("Older than 7 days, oldest first. Nothing here is sent until you approve it."), "\(older)")
        XCTAssertFalse(older.contains("234 older than 7 days are under Older."))
        XCTAssertTrue(older.contains("Create target “Old 1”"))
        XCTAssertFalse(older.contains("Create target “New 1”"))
        XCTAssertEqual(try Self.rowButtons(Self.waitingView(waiting, view: .older)).map { try $0.labelView().text().string() },
                       Array(repeating: "Review", count: 5))
    }

    func testAllClearWithOlderHint() throws {
        let all = try texts(Self.waitingView(try Self.waitingModel(new: 0, older: 2, olderCount: 120)))
        let clear = try XCTUnwrap(all.firstIndex(of: "All clear — nothing waits for you."), "\(all)")
        let hint = try XCTUnwrap(all.firstIndex(of: "120 older than 7 days are under Older."), "\(all)")
        XCTAssertLessThan(clear, hint, "the hint follows the all-clear")
        XCTAssertFalse(all.contains { $0.hasSuffix("more new ›") })

        // No older rows: no hint.
        let none = try texts(Self.waitingView(try Self.waitingModel(new: 0, older: 0)))
        XCTAssertTrue(none.contains("All clear — nothing waits for you."))
        XCTAssertFalse(none.contains { $0.contains("older than 7 days are under") })
    }

    /// Go counts rows this device hides (spec §8): with N or M above zero
    /// and no row listed, the view never claims all clear; it offers the
    /// Inbox instead.
    func testCountWithoutVisibleRowsNeverAllClear() throws {
        var opened: [HomeInboxDestination] = []
        let new = Self.waitingView(try Self.waitingModel(new: 0, older: 0, newCount: 3)) { opened.append($0) }
        let newTexts = try texts(new)
        XCTAssertTrue(newTexts.contains("New · 3"), "\(newTexts)")
        XCTAssertFalse(newTexts.contains("All clear — nothing waits for you."), "\(newTexts)")
        try new.inspect().find(button: "3 more in Inbox ›").tap()

        let older = Self.waitingView(try Self.waitingModel(new: 0, older: 0, olderCount: 4), view: .older) {
            opened.append($0)
        }
        let olderTexts = try texts(older)
        XCTAssertFalse(olderTexts.contains("Nothing older than 7 days."), "\(olderTexts)")
        try older.inspect().find(button: "4 more in Inbox ›").tap()
        XCTAssertEqual(opened, [.all, .allOlder])
    }

    func testOlderEmpty() throws {
        let all = try texts(Self.waitingView(try Self.waitingModel(new: 7, older: 0), view: .older))
        XCTAssertTrue(all.contains("Nothing older than 7 days."), "\(all)")
        XCTAssertFalse(all.contains("All clear — nothing waits for you."))
        XCTAssertFalse(all.contains { $0.hasPrefix("Create target") })
    }

    func testOlderReadFailedNeverEmpty() throws {
        var retried = 0
        let retry = { retried += 1 }
        let zone = Self.waitingView(try Self.waitingModel(new: 0, older: 0), view: .older, readFailed: true, onRetry: retry)
        let all = try texts(zone)
        XCTAssertTrue(all.contains("Couldn't read the Inbox."))
        XCTAssertFalse(all.contains("Nothing older than 7 days."))
        XCTAssertFalse(all.contains("All clear — nothing waits for you."))
        // The switch keeps its segments, greyed, with no counts.
        XCTAssertTrue(all.contains("New"), "\(all)")
        XCTAssertTrue(all.contains("Older"), "\(all)")
        let toggles = try zone.inspect().findAll(ViewType.Toggle.self)
        XCTAssertEqual(toggles.count, 2)
        XCTAssertTrue(try toggles.allSatisfy { try $0.isDisabled() })
        try zone.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, 1)
    }

    func testMoreNewOpensAll() throws {
        var opened: [HomeInboxDestination] = []
        let zone = Self.waitingView(try Self.waitingModel(new: 5, older: 0, newCount: 12)) { opened.append($0) }
        try zone.inspect().find(button: "7 more new ›").tap()
        XCTAssertEqual(opened, [.all])
    }

    func testMoreInInboxOpensOlder() throws {
        var opened: [HomeInboxDestination] = []
        let zone = Self.waitingView(try Self.waitingModel(new: 0, older: 5, olderCount: 234), view: .older) {
            opened.append($0)
        }
        try zone.inspect().find(button: "229 more in Inbox ›").tap()
        try zone.inspect().find(button: "Review").tap()
        XCTAssertEqual(opened.first, .allOlder)
        guard case .card = opened.last else { return XCTFail("an older row's Review opens its card: \(opened)") }
    }

    /// C7: no Home row is prominent, the first one included.
    func testNoPrimaryOnRows() throws {
        for view in [HomeWaitingView.new, .older] {
            let zone = Self.waitingView(try Self.waitingModel(new: 5, older: 5), view: view)
            let rows = try Self.rowButtons(zone)
            XCTAssertEqual(rows.count, 5, "\(view)")
            for button in rows {
                XCTAssertTrue(try button.buttonStyle() is KitSecondaryButtonStyle, "\(view)")
            }
            let all = try zone.inspect().findAll(ViewType.Button.self)
            XCTAssertFalse(all.contains { (try? $0.buttonStyle()) is KitPrimaryButtonStyle }, "\(view)")
        }
    }

    /// D15: given the height Day's floor gives it, the zone draws as many
    /// rows as fit (never fewer than five) and counts the rest.
    func testWaitingFillsDayFloorWhenWorkbenchHidden() throws {
        let space = HomeWaitingSpace(height: 600, chrome: 120, rowHeight: 36)
        let cap = HomeWaitingModel.rowCap(available: 600, chrome: 120, rowHeight: 36)
        XCTAssertGreaterThan(cap, HomeWaitingModel.rowsShown)
        let many = Self.waitingView(try Self.waitingModel(new: 20, older: 0), space: space)
        XCTAssertEqual(try Self.rowButtons(many).count, cap)
        XCTAssertNoThrow(try many.inspect().find(button: "\(20 - cap) more new ›"))

        let few = Self.waitingView(try Self.waitingModel(new: 3, older: 0), space: space)
        XCTAssertEqual(try Self.rowButtons(few).count, 3)
        XCTAssertFalse(try texts(few).contains { $0.hasSuffix("more new ›") })

        // Older fills the same way.
        let older = Self.waitingView(try Self.waitingModel(new: 0, older: 20), view: .older, space: space)
        XCTAssertEqual(try Self.rowButtons(older).count, cap)
        XCTAssertNoThrow(try older.inspect().find(button: "\(20 - cap) more in Inbox ›"))
    }

    /// The owner's press on "Older" writes the waiting switch only.
    func testPressWritesWaitingKey() throws {
        var pressed: [HomeSwitches] = []
        let page = HomeContent(
            snapshot: HomeSnapshot(gettingReady: .hidden, firstSync: nil, feed: Self.feed()),
            today: Date(), onLink: { _ in }, onHideGettingReady: {},
            switches: HomeSwitches(waiting: .new, day: .week, numbers: .week), onSwitches: { pressed.append($0) },
            inbox: HomeWaitingState(waiting: try Self.waitingModel(new: 2, older: 3)))
        let toggle = try page.inspect().find(ViewType.Toggle.self) { try $0.labelView().find(text: "Older · 3") != nil }
        try toggle.tap()
        XCTAssertEqual(pressed, [HomeSwitches(waiting: .older, day: .week, numbers: .week)])
    }
}
