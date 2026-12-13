import XCTest
@testable import WatchtowerMobile

/// Every route Now's stack carried resolves to its screen on the Inbox stack (three tabs spec §2); the Inbox's own
/// routes are not Now's.
@MainActor
final class InboxStackRouteTests: XCTestCase {
    func testResolve() {
        let chat = SessionChatRoute(sessionID: 10, agentID: nil, toolUseID: nil)
        XCTAssertEqual(NowStackScreen.resolve("demo-evt-roadmap"), .event("demo-evt-roadmap"))
        XCTAssertEqual(NowStackScreen.resolve(CalendarRoute.recap(7)), .calendar(.recap(7)))
        XCTAssertEqual(NowStackScreen.resolve(CalendarRoute.recordings), .calendar(.recordings))
        XCTAssertEqual(NowStackScreen.resolve(CalendarRoute.event("e1")), .calendar(.event("e1")))
        XCTAssertEqual(NowStackScreen.resolve(AskRoute(id: 101)), .ask(101))
        XCTAssertEqual(NowStackScreen.resolve(SessionRoute(id: 12)), .session(12))
        XCTAssertEqual(NowStackScreen.resolve(chat), .sessionChat(chat))
        XCTAssertEqual(NowStackScreen.resolve(BoardTargetRoute(id: 400)), .boardTarget(400))
        XCTAssertEqual(NowStackScreen.resolve(UsageRoute()), .usage)
        XCTAssertNil(NowStackScreen.resolve(AppsRoute.usage), "the Apps tile's route is on the Apps stack")
        XCTAssertNil(NowStackScreen.resolve(InboxRoute.folder(1)), "the Inbox maps its own routes")
        XCTAssertNil(NowStackScreen.resolve(InboxRoute.card("c1")))
        XCTAssertNil(NowStackScreen.resolve(InboxRoute.notDelivered), "Not delivered is mapped once, by the Inbox's own routes")
        XCTAssertNil(NowStackScreen.resolve(AppsRoute.settings), "Settings is on the Apps stack")
    }
}
