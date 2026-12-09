import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Older's "Dismiss all older than 30 days" (Home switches spec §1, D6):
/// the button only with a proposal past 30 days, the dialog naming the
/// count, the progress on the disabled button, and the lines under it.
@MainActor
extension HomeViewTests {
    /// A feed read now with older pending proposals `days` old.
    private static func dismissFeed(_ days: [Double]) throws -> Feed {
        let now = Date()
        let cards = try days.enumerated().map { index, age in
            var card = try InboxListFeeds.olderApproval("a\(index + 1)", title: "Create target “Old \(index + 1)”")
            card.stamp = ISO8601DateFormatter().string(from: now.addingTimeInterval(-age * 86400))
            return card
        }
        var feed = InboxListFeeds.counted(InboxListFeeds.feed(cards: cards))
        feed.builtAt = ISO8601DateFormatter().string(from: now)
        return feed
    }

    private static func dismissZone(
        _ days: [Double],
        view: HomeWaitingView = .older,
        dismiss: HomeDismissState = HomeDismissState(),
        onConfirm: @escaping ([Int64]) -> Void = { _ in },
        onCancel: @escaping () -> Void = {},
        onDismiss: @escaping () -> Void = {}
    ) throws -> HomeWaitingZoneView {
        let waiting = HomeWaitingModel(feed: try dismissFeed(days), records: [:], now: Date())
        return HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting), view: view, onView: { _ in }, onAct: { _ in }, onOpen: { _ in },
            onRetry: {}, dismiss: dismiss, onDismiss: onDismiss, onConfirmDismiss: onConfirm, onCancelDismiss: onCancel)
    }

    private static let dismissTitle = "Dismiss all older than 30 days"

    func testDismissButtonOnlyWithOldProposals() throws {
        var pressed = 0
        let older = try Self.dismissZone([10, 40]) { pressed += 1 }
        try older.inspect().find(button: Self.dismissTitle).tap()
        XCTAssertEqual(pressed, 1)
        XCTAssertThrowsError(try Self.dismissZone([10, 40], view: .new).inspect().find(button: Self.dismissTitle),
                             "New never offers it")
        XCTAssertThrowsError(try Self.dismissZone([10, 29]).inspect().find(button: Self.dismissTitle),
                             "nothing past 30 days")
    }

    func testDismissConfirmationText() throws {
        var confirmed: [[Int64]] = []
        var cancelled = 0
        let zone = try Self.dismissZone(
            [40, 50, 60], dismiss: HomeDismissState(confirm: [3, 2, 1]),
            onConfirm: { confirmed.append($0) }, onCancel: { cancelled += 1 })
        let dialog = try zone.inspect().find(ViewType.ConfirmationDialog.self)
        XCTAssertEqual(try dialog.title().string(), "Dismiss 3 proposals older than 30 days?")
        XCTAssertEqual(try dialog.titleVisibility(), .visible)
        XCTAssertEqual(try dialog.message().find(ViewType.Text.self).string(),
                       "They are rejected and nothing is sent. They leave the Inbox and Home.")
        let dismissButton = try dialog.actions().find(button: "Dismiss 3")
        XCTAssertEqual(try dismissButton.role(), .destructive)
        XCTAssertEqual(try dialog.actions().find(button: "Cancel").role(), .cancel)
        try dismissButton.tap()
        XCTAssertEqual(confirmed, [[3, 2, 1]], "the button hands over the presented plan")
        try dialog.actions().find(button: "Cancel").tap()
        XCTAssertEqual(cancelled, 1)

        XCTAssertThrowsError(try Self.dismissZone([40]).inspect().find(ViewType.ConfirmationDialog.self),
                             "no plan, no dialog")
    }

    func testDismissProgressDisablesButton() throws {
        let zone = try Self.dismissZone([40, 50, 60], dismiss: HomeDismissState(progressDone: 2, progressOf: 3))
        let button = try zone.inspect().find(button: "Dismissing… 2 of 3")
        XCTAssertTrue(button.isDisabled())
        XCTAssertThrowsError(try zone.inspect().find(button: Self.dismissTitle))
    }

    func testDismissPartialLine() throws {
        var retried = 0
        let zone = try Self.dismissZone(
            [40, 50, 60], dismiss: HomeDismissState(resultLine: "Dismissed 2 of 3. 1 couldn't be dismissed.")
        ) { retried += 1 }
        XCTAssertNoThrow(try zone.inspect().find(text: "Dismissed 2 of 3. 1 couldn't be dismissed."))
        try zone.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, 1, "Retry plans again from a fresh read")
        XCTAssertNoThrow(try zone.inspect().find(button: Self.dismissTitle))
    }

    func testDismissReadFailedLine() throws {
        var retried = 0
        let zone = try Self.dismissZone(
            [40, 50], dismiss: HomeDismissState(readFailed: true)
        ) { retried += 1 }
        let texts = try texts(zone)
        XCTAssertTrue(texts.contains("Couldn't read the Inbox."), "\(texts)")
        XCTAssertTrue(texts.contains("Create target “Old 1”"), "Older's rows stay as last shown")
        XCTAssertTrue(texts.contains("Older · 2"), "the counts stay as last shown")
        try zone.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, 1)
    }

    /// No tower at the press: `TowerText.couldNotSend`, no Retry (the
    /// button itself presses again), never "Couldn't read the Inbox.".
    func testDismissNoTowerLine() throws {
        let zone = try Self.dismissZone([40, 50], dismiss: HomeDismissState(noTower: true))
        let texts = try texts(zone)
        XCTAssertTrue(texts.contains(TowerText.couldNotSend), "\(texts)")
        XCTAssertFalse(texts.contains("Couldn't read the Inbox."))
        XCTAssertThrowsError(try zone.inspect().find(button: "Retry"))
        XCTAssertNoThrow(try zone.inspect().find(button: Self.dismissTitle))
    }
}
