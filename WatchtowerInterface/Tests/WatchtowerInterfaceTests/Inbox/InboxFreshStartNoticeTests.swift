import WatchtowerInterface
import XCTest

/// The line about the one-time clearing (quiet start spec §1.5, screens 8 and 13).
final class InboxFreshStartNoticeTests: XCTestCase {
    private static let states = ["new", "rules", "skipped"]
    private static let coming = "Watchtower will clear the old Inbox once, with its folders. "
        + "Your words and rules stay. A folder you make before that is deleted too."

    private func setup(_ state: String, _ freshStart: String, at: Int64 = 0, error: String = "") -> FeedSetup {
        FeedSetup(state: state, freshStart: freshStart, freshStartAt: at, freshStartError: error, waiting: 0)
    }

    func testFreshStartNoticeTable() {
        for state in Self.states {
            let pending = InboxFreshStartNotice.line(setup: setup(state, "pending"), closedAt: 0)
            XCTAssertEqual(pending, InboxFreshStartNotice(title: nil, text: Self.coming, failure: nil, closes: nil), state)

            let failed = InboxFreshStartNotice.line(setup: setup(state, "pending", error: "the disk is full"), closedAt: 0)
            XCTAssertEqual(failed?.text, Self.coming, state)
            XCTAssertEqual(
                failed?.failure, "It did not work last time: the disk is full. It tries again when Watchtower starts.", state)
            XCTAssertNil(failed?.closes, "a clearing still to come cannot be closed")

            let done = InboxFreshStartNotice.line(setup: setup(state, "done", at: 1_800_000_000), closedAt: 0)
            XCTAssertEqual(done, InboxFreshStartNotice(
                title: "The Inbox starts fresh in this version",
                text: "Everything that was in it is deleted, including folders. Your targets, workbenches, automations, rules, "
                    + "chats and synced messages are where they were.",
                failure: nil, closes: 1_800_000_000), state)

            XCTAssertNil(InboxFreshStartNotice.line(setup: setup(state, "none"), closedAt: 0), state)
            XCTAssertNil(
                InboxFreshStartNotice.line(setup: setup(state, "done", at: 1_800_000_000), closedAt: 1_800_000_000), "\(state): closed")
        }
    }

    /// Closed for one clearing only: a restored backup clears again and says so.
    func testAnotherClearingShowsAgain() {
        let again = InboxFreshStartNotice.line(setup: setup("rules", "done", at: 1_800_000_500), closedAt: 1_800_000_000)
        XCTAssertEqual(again?.closes, 1_800_000_500)
    }

    /// The reason may end its own sentence.
    func testReasonKeepsOneFullStop() {
        let failed = InboxFreshStartNotice.line(setup: setup("new", "pending", error: "database is locked. "), closedAt: 0)
        XCTAssertEqual(
            failed?.failure, "It did not work last time: database is locked. It tries again when Watchtower starts.")
    }

    /// A newer tower's state this build does not know says nothing.
    func testUnknownStateSaysNothing() {
        XCTAssertNil(InboxFreshStartNotice.line(setup: setup("rules", "paused"), closedAt: 0))
    }
}
