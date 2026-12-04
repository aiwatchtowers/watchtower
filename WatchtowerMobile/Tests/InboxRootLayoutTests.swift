import WatchtowerInterface
import XCTest
@testable import WatchtowerMobile

/// The Inbox root with Now merged in (three tabs spec §2) over the Inbox's list (ask #2053): the header, Now's top
/// blocks, Now's Waiting for you, Working, the next meeting, Ended, then the Inbox's list with its own Waiting for
/// you, Today and Earlier. The Inbox's own states touch only that last part.
final class InboxRootLayoutTests: XCTestCase {
    func testSectionOrder() {
        XCTAssertEqual(
            InboxRootLayout.sections(hasWaiting: true, hasWorking: true, hasMeeting: true, hasEnded: true),
            [.header, .nowTop, .waiting, .working, .nextMeeting, .ended, .inbox]
        )
        XCTAssertEqual(
            InboxRootLayout.sections(hasWaiting: true, hasWorking: false, hasMeeting: true, hasEnded: false),
            [.header, .nowTop, .waiting, .nextMeeting, .inbox]
        )
    }

    /// Ask #2053: two Waiting for you sections. Now's goes while no ask or prompt waits, so it never says "nothing is
    /// waiting" over the Inbox list's own waiting cards.
    func testNowWaitingOnlyWhileItHoldsCards() {
        XCTAssertEqual(
            InboxRootLayout.sections(hasWaiting: false, hasWorking: false, hasMeeting: false, hasEnded: false),
            [.header, .nowTop, .inbox]
        )
        XCTAssertFalse(
            InboxRootLayout.sections(hasWaiting: false, hasWorking: true, hasMeeting: true, hasEnded: true).contains(.waiting)
        )
    }

    /// Ask #1949: the meeting row sits right under Working.
    func testNextMeetingRowUnderWorking() throws {
        let sections = InboxRootLayout.sections(hasWaiting: true, hasWorking: true, hasMeeting: true, hasEnded: true)
        let working = try XCTUnwrap(sections.firstIndex(of: .working))
        XCTAssertEqual(sections.firstIndex(of: .nextMeeting), working + 1)
    }

    /// `sections` takes no Inbox state at all: every state (loading, empty, an older hub, a policy) draws the same
    /// parts above the Inbox's, which come first and last.
    func testInboxStateTouchesOnlyTheInboxPart() {
        for flags in 0..<16 {
            let sections = InboxRootLayout.sections(
                hasWaiting: flags & 1 != 0, hasWorking: flags & 2 != 0, hasMeeting: flags & 4 != 0, hasEnded: flags & 8 != 0
            )
            XCTAssertEqual(Array(sections.prefix(2)), [.header, .nowTop])
            XCTAssertEqual(sections.last, .inbox)
        }
    }

    /// The list's states that draw it (and so the header's "All ▾" filter).
    func testFilterShowsOnlyWithTheList() {
        XCTAssertTrue(InboxTabState.ready.showsList)
        XCTAssertTrue(InboxTabState.macAway(hub: "Work Mac", asOf: Date()).showsList)
        for state: InboxTabState in [.loading(hub: "Work Mac"), .empty(hub: "Work Mac"), .tooOld(hub: "Work Mac"), .policyOff] {
            XCTAssertFalse(state.showsList, "\(state)")
        }
    }
}
