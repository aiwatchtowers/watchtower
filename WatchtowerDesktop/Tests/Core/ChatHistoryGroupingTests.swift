import ChatWire
import XCTest
@testable import WatchtowerCore

/// The Chats panel's Pinned / Recent / older sections over the engine's list.
final class ChatHistoryGroupingTests: XCTestCase {
    private let now = Date(timeIntervalSinceReferenceDate: 800_000_000)
    private let day: TimeInterval = 86_400
    private var calendar: Calendar {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "UTC") ?? .current
        return cal
    }

    private func conversations(_ ages: [(String, TimeInterval, Bool)]) -> [ChatList.Conversation] {
        ages.enumerated().map { index, row in
            ChatList.Conversation(id: Int64(index + 1), title: row.0, pinned: row.2,
                                  updatedAt: now.addingTimeInterval(-row.1), state: .read)
        }
    }

    func testPinnedRecentOlder() {
        let convs = conversations([
            ("today", 3600, false), ("yesterday", day, false), ("week", 6 * day, false),
            ("month", 20 * day, false), ("old", 60 * day, false), ("pinned-old", 90 * day, true),
            ("pinned-new", 60, true)
        ])
        let sections = ChatHistoryGrouping.group(convs, now: now, calendar: calendar)
        XCTAssertEqual(sections.map(\.kind), [.pinned, .recent, .older])
        XCTAssertEqual(sections.map { $0.items.map(\.title) },
                       [["pinned-new", "pinned-old"], ["today", "yesterday", "week"], ["month", "old"]])
        XCTAssertEqual(sections.map(\.kind.title), ["Pinned", "Recent", "Older"])
    }

    /// The boundary counts calendar days from the start of today: seven days
    /// back is still recent, eight is older, whatever the hour.
    func testSevenDayBoundaryOnStartOfDay() throws {
        let startOfToday = calendar.startOfDay(for: now)
        let sevenBack = startOfToday.addingTimeInterval(-7 * day + 1)
        let eightBack = startOfToday.addingTimeInterval(-7 * day - 1)
        let convs = conversations([
            ("seven", now.timeIntervalSince(sevenBack), false), ("eight", now.timeIntervalSince(eightBack), false)
        ])
        let seven = try XCTUnwrap(convs.first { $0.title == "seven" })
        let eight = try XCTUnwrap(convs.first { $0.title == "eight" })
        XCTAssertEqual(ChatHistoryGrouping.kind(of: seven, now: now, calendar: calendar), .recent)
        XCTAssertEqual(ChatHistoryGrouping.kind(of: eight, now: now, calendar: calendar), .older)
    }

    func testEmptyInputHasNoSections() {
        XCTAssertTrue(ChatHistoryGrouping.group([], now: now, calendar: calendar).isEmpty)
    }

    func testNewestFirstInsideASection() throws {
        let convs = conversations([("older", 7200, false), ("newer", 60, false)])
        let recent = try XCTUnwrap(ChatHistoryGrouping.group(convs, now: now, calendar: calendar).first)
        XCTAssertEqual(recent.items.map(\.title), ["newer", "older"])
    }

    // MARK: - Waiting for you

    private func chat(
        _ id: Int64, pinned: Bool = false, state: ChatList.State = .read, minutesAgo: Double = 1, pendingAgo: Double? = nil
    ) -> ChatList.Conversation {
        ChatList.Conversation(id: id, title: "c\(id)", pinned: pinned, updatedAt: now.addingTimeInterval(-minutesAgo * 60),
                              state: state, pendingAt: pendingAgo.map { now.addingTimeInterval(-$0 * 60) })
    }

    func testAWaitingChatIsListedOnceInTheFirstSection() {
        let sections = ChatHistoryGrouping.group(
            [chat(1, pinned: true, state: .waiting), chat(2, pinned: true), chat(3), chat(4, state: .waiting, minutesAgo: 90_000)],
            now: now, calendar: calendar)
        XCTAssertEqual(sections.map(\.kind), [.waiting, .pinned, .recent])
        XCTAssertEqual(sections.map { $0.items.map(\.id) }, [[1, 4], [2], [3]])
        XCTAssertEqual(ChatHistorySectionKind.allCases, [.waiting, .pinned, .recent, .older])
        XCTAssertEqual(ChatHistorySectionKind.waiting.title, "Waiting for you")
    }

    /// Oldest approval first; chats of an older engine (no time) last, newest change first.
    func testWaitingChatsGoOldestApprovalFirst() {
        let sections = ChatHistoryGrouping.group([
            chat(1, state: .waiting, minutesAgo: 9), chat(2, state: .waiting, pendingAgo: 3),
            chat(3, state: .waiting, minutesAgo: 4), chat(4, state: .waiting, minutesAgo: 60, pendingAgo: 8)
        ], now: now, calendar: calendar)
        XCTAssertEqual(sections.map { $0.items.map(\.id) }, [[4, 2, 3, 1]])
    }

    /// Equal times: the same order whatever order the list came in.
    func testEqualTimesKeepOneOrder() {
        let chats = [
            chat(1, state: .waiting, pendingAgo: 3), chat(2, state: .waiting, pendingAgo: 3), chat(3, state: .waiting),
            chat(4, state: .waiting), chat(5, pinned: true), chat(6, pinned: true), chat(7), chat(8)
        ]
        for list in [chats, chats.reversed()] {
            let sections = ChatHistoryGrouping.group(list, now: now, calendar: calendar)
            XCTAssertEqual(sections.map { $0.items.map(\.id) }, [[2, 1, 4, 3], [6, 5], [8, 7]])
        }
    }

    /// `state` decides: a time left behind on a chat that no longer waits changes nothing.
    func testAPendingTimeWithoutTheStateIsNotWaiting() {
        XCTAssertEqual(ChatHistoryGrouping.group([chat(1, pendingAgo: 3)], now: now, calendar: calendar).map(\.kind), [.recent])
    }
}
