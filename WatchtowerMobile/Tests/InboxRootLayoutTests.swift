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
        XCTAssertEqual(InboxRootLayout.waitingCount(now: 3, inboxWaiting: 2), 5)
        XCTAssertEqual(InboxRootLayout.waitingCount(now: 0, inboxWaiting: 0), 0)
        for (now, inbox) in [(0, 0), (3, 0), (0, 4), (9, 5)] {
            XCTAssertEqual(
                InboxRootLayout.waitingCount(now: now, inboxWaiting: inbox),
                RootTabView.Tab.inbox.badge(waitingCount: now, inboxWaiting: inbox)
            )
        }
    }

    /// One "Nothing is waiting for you" line, only while neither Now's cards nor a Needs approval row is drawn
    /// (spec §2.3).
    func testOneEmptyLineForBothLists() {
        XCTAssertTrue(InboxRootLayout.showsEmptyWaiting(nowCards: 0, approvalsRow: false))
        XCTAssertFalse(InboxRootLayout.showsEmptyWaiting(nowCards: 1, approvalsRow: false))
        XCTAssertFalse(InboxRootLayout.showsEmptyWaiting(nowCards: 0, approvalsRow: true))
    }

    /// The hub's `builtin_upgrade_notice_card` shape: Needs approval holds two notices and waits on nothing, no ask
    /// waits. The badge counts nothing, but the row is drawn, so no empty line sits above it.
    func testNoticesInNeedsApprovalHideTheEmptyLine() throws {
        let demo = DemoSeed.Inbox.feed(now: Date())
        let approvals = try XCTUnwrap(demo.folders.first { $0.kind == .approvals })
        let root = try XCTUnwrap(demo.folders.first { $0.kind == .root })
        var notices = approvals
        notices.count = 2
        notices.waiting = 0
        var emptyRoot = root
        emptyRoot.count = 0
        emptyRoot.waiting = 0
        let cards = Array(demo.cards.filter { $0.folderID == approvals.id }.prefix(2))
        XCTAssertEqual(cards.count, 2)
        let feed = Feed(v: 1, builtAt: demo.builtAt, folders: [emptyRoot, notices], cards: cards)

        let badge = InboxRootModel(feed: feed, platform: .phone).badge
        XCTAssertEqual(badge, 0, "nothing waits")
        let row = try XCTUnwrap(InboxRootScreen.approvalsRow(in: feed, hidden: InboxHiddenRows()), "the row is drawn")
        XCTAssertEqual(row.count, 2, "the row shows its two cards")
        XCTAssertFalse(InboxRootLayout.showsEmptyWaiting(nowCards: 0, approvalsRow: true))
        XCTAssertEqual(InboxRootLayout.waitingCount(now: 0, inboxWaiting: badge), 0)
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
