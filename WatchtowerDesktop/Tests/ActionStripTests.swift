import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Inbox's Watchman section after the journal moved into each project's
/// console (#2731 §4.2): what waits for the owner stays, the decisions go.
@MainActor
final class ActionStripTests: XCTestCase {
    nonisolated private static func date(_ text: String) -> Date {
        ISO8601DateFormatter().date(from: text) ?? .distantPast
    }

    func testNoJournalSection() async throws {
        let night = Self.date("2026-12-09T12:00:00Z")
        let waiting = WatchmanItem(id: 31, workbenchID: 1, workbenchName: "acme-web", sessionID: 62, kind: "ask",
                                   state: "parked", outcome: "parked", question: "Ship the billing migration?",
                                   parkReason: "needs your call", createdAt: night)
        let decided = WatchmanItem(id: 30, workbenchID: 1, workbenchName: "acme-web", sessionID: 62, kind: "check",
                                   question: "Use EUR for the invoice total?", choice: "yes", createdAt: night)
        let model = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: night, waiting: [waiting], decided: [decided])], deciding: []) },
            now: { Self.date("2026-12-10T09:00:00Z") })
        await model.load()
        XCTAssertEqual(model.allWaiting.count, 1)

        var opened = 0
        let view = WatchmanWaitingContent(model: model) { opened += 1 }
        XCTAssertNoThrow(try view.inspect().find(text: "Ship the billing migration?"))
        XCTAssertThrowsError(try view.inspect().find(text: "Use EUR for the invoice total?"),
                             "the twin's decisions live in the project's Watchman tab now")
        XCTAssertThrowsError(try view.inspect().find(WatchmanJournalContent.self))
        XCTAssertNoThrow(try view.inspect().find(text: WatchmanWaitingView.movedLine))
        try view.inspect().find(button: WatchmanWaitingView.openConsoleTitle).tap()
        XCTAssertEqual(opened, 1)
    }
}
