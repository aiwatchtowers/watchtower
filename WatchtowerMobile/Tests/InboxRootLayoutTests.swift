import WatchtowerInterface
import XCTest
@testable import WatchtowerMobile

/// The Inbox root with Now merged in (three tabs spec §2): the header, Now's top blocks, Waiting for you (Now's cards,
/// then Needs approval), Working, the next meeting, Ended, then the rest of the Inbox. The Inbox's own states touch
/// only that last part and the Needs approval row.
final class InboxRootLayoutTests: XCTestCase {
    func testSectionOrder() {
        XCTAssertEqual(
            InboxRootLayout.sections(hasWorking: true, hasMeeting: true, hasEnded: true),
            [.header, .nowTop, .waiting, .working, .nextMeeting, .ended, .inbox]
        )
        XCTAssertEqual(
            InboxRootLayout.sections(hasWorking: false, hasMeeting: true, hasEnded: false),
            [.header, .nowTop, .waiting, .nextMeeting, .inbox]
        )
        XCTAssertEqual(
            InboxRootLayout.sections(hasWorking: false, hasMeeting: false, hasEnded: false),
            [.header, .nowTop, .waiting, .inbox], "Waiting for you always shows, with its empty line"
        )
    }

    /// Ask #1949: the meeting row sits right under Working.
    func testNextMeetingRowUnderWorking() throws {
        let sections = InboxRootLayout.sections(hasWorking: true, hasMeeting: true, hasEnded: true)
        let working = try XCTUnwrap(sections.firstIndex(of: .working))
        XCTAssertEqual(sections.firstIndex(of: .nextMeeting), working + 1)
    }

    /// The header's count is the Inbox tab's badge: Now's things and what waits in the Inbox.
    func testWaitingCountIsBothLists() {
        XCTAssertEqual(InboxRootLayout.waitingCount(now: 3, approvals: 2), 5)
        XCTAssertEqual(InboxRootLayout.waitingCount(now: 0, approvals: 0), 0)
        for (now, inbox) in [(0, 0), (3, 0), (0, 4), (9, 5)] {
            XCTAssertEqual(
                InboxRootLayout.waitingCount(now: now, approvals: inbox),
                RootTabView.Tab.inbox.badge(waitingCount: now, inboxWaiting: inbox)
            )
        }
    }

    /// One "Nothing is waiting for you" line, only while the header counts nothing.
    func testOneEmptyLineForBothLists() {
        XCTAssertTrue(InboxRootLayout.showsEmptyWaiting(now: 0, approvals: 0))
        XCTAssertFalse(InboxRootLayout.showsEmptyWaiting(now: 1, approvals: 0))
        XCTAssertFalse(InboxRootLayout.showsEmptyWaiting(now: 0, approvals: 1))
    }

    /// An older hub, a policy, a first load or an empty Inbox hide Needs approval and replace the rest of the Inbox;
    /// Now's parts never depend on the state.
    func testInboxStateTouchesOnlyTheInboxPart() {
        XCTAssertTrue(InboxRootLayout.showsApprovals(.ready))
        XCTAssertTrue(InboxRootLayout.showsApprovals(.macAway(hub: "Work Mac", asOf: Date())))
        for state: InboxTabState in [.loading(hub: "Work Mac"), .empty(hub: "Work Mac"), .tooOld(hub: "Work Mac"), .policyOff] {
            XCTAssertFalse(InboxRootLayout.showsApprovals(state), "\(state)")
        }
        // `sections` takes no state at all: every state draws the same parts above the Inbox's.
        for working in [false, true] {
            for meeting in [false, true] {
                for ended in [false, true] {
                    let sections = InboxRootLayout.sections(hasWorking: working, hasMeeting: meeting, hasEnded: ended)
                    XCTAssertEqual(Array(sections.prefix(3)), [.header, .nowTop, .waiting])
                    XCTAssertEqual(sections.last, .inbox)
                }
            }
        }
    }
}
