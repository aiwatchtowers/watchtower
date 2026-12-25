import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Settings → On This Mac Only → Show: what was sent to Claude or Codex.
@MainActor
final class LocalSentSheetTests: XCTestCase {
    private let cli = LocalOnlyCLI()

    private func list() -> LocalSentList {
        LocalSentList { [cli] in try await cli.run(args: ["--config", "/c.yaml", "ai", "local", "sent", "--json"]) }
    }

    private func texts(_ list: LocalSentList) throws -> [String] {
        try LocalSentSheet(list: list) {}.inspect().findAll(ViewType.Text.self).map { try $0.string() }.filter { !$0.isEmpty }
    }

    func testSentSheet() async throws {
        cli.answer("sent", """
        {"items":[{"at":"2026-12-24T15:10:00Z","tag":"ideas.digest_email","sources":["email"],"provider":"claude"},
         {"at":"2026-12-24T14:52:00Z","tag":"briefing.daily","sources":["slack","email"],"provider":"codex"},
         {"at":"2026-12-24T14:50:00Z","tag":"brand.new_work","sources":["slack"],"provider":"claude"}]}
        """)
        let list = list()
        XCTAssertNoThrow(try LocalSentSheet(list: list) {}.inspect().find(ViewType.ProgressView.self), "until it is read")
        await list.load()
        let times = ["2026-12-24T15:10:00Z", "2026-12-24T14:52:00Z", "2026-12-24T14:50:00Z"].map {
            TimeFormatting.shortDateTime(from: ISO8601DateFormatter().date(from: $0) ?? .distantPast)
        }
        XCTAssertEqual(try texts(list), [
            "Sent to Claude or Codex",
            times[0], "Idea finder — email", "Email", "Claude",
            times[1], "Morning brief", "Slack, Email", "Codex",
            times[2], "brand.new_work", "Slack", "Claude",
            "Kept for 30 days. The text itself is not kept here.", "Close"
        ])
    }

    func testAnUnreadableListIsTriedAgain() async throws {
        cli.fail("sent", stderr: "2026/12/24 a log line\nError: Couldn't read the list.\n")
        let list = list()
        await list.load()
        XCTAssertEqual(try texts(list), ["Sent to Claude or Codex", "Couldn't read the list.", "Close", "Try Again"])

        cli.answer("sent", #"{"items":[{"at":"2026-12-24T14:50:00Z","tag":"digest.channel","sources":["slack"],"provider":"claude"}]}"#)
        cli.hold("sent")
        try LocalSentSheet(list: list) {}.inspect().find(button: "Try Again").tap()
        await cli.untilCalled("sent", times: 2)
        XCTAssertTrue(try LocalSentSheet(list: list) {}.inspect().find(button: "Try Again").isDisabled())
        cli.release("sent")
        let isRead = await settles { list.items != nil }
        XCTAssertTrue(isRead)
        XCTAssertTrue(try texts(list).contains("Slack digests"))
        XCTAssertFalse(try texts(list).contains("Couldn't read the list."))
    }

    /// An answer that is no list is not an empty one.
    func testADamagedAnswerIsUnreadable() async throws {
        for answer in ["{}", #"{"items":[{"at":"yesterday","tag":"t","sources":[],"provider":"claude"}]}"#] {
            cli.answer("sent", answer)
            let list = list()
            await list.load()
            XCTAssertTrue(list.isUnreadable, answer)
            XCTAssertNil(list.items, answer)
        }
    }

    func testCloseCloses() async throws {
        for fails in [true, false] {
            if fails { cli.fail("sent", stderr: "") } else { cli.answer("sent", #"{"items":[]}"#) }
            let list = list()
            await list.load()
            var closed = 0
            try LocalSentSheet(list: list) { closed += 1 }.inspect().find(button: "Close").tap()
            XCTAssertEqual(closed, 1)
        }
    }
}
