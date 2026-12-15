import XCTest
@testable import ChatUI

/// The `‹ i/n ›` switcher the main chat's row and the Watchman goal chat share (#3014 D7b).
final class ChatBranchSwitcherTests: XCTestCase {
    func testArrowsStepTheIndex() {
        XCTAssertNil(ChatBranchSwitcher.target(-1, from: 1, count: 3), "‹ is off on the first version")
        XCTAssertEqual(ChatBranchSwitcher.target(1, from: 1, count: 3), 2)
        XCTAssertEqual(ChatBranchSwitcher.target(-1, from: 3, count: 3), 2)
        XCTAssertNil(ChatBranchSwitcher.target(1, from: 3, count: 3), "› is off on the last version")
        XCTAssertNil(ChatBranchSwitcher.target(1, from: 1, count: 0), "no versions, no step")
    }

    /// The Mac's embedded look keeps a reply's actions for complete replies, but a failed, stopped or running
    /// version still shows its switcher; the main chat's look (actions on every reply) is unchanged.
    func testAReplyWithVersionsShowsTheSwitcherWhateverItsStatus() {
        for status in [ChatMessageStatus.error, ChatMessageStatus.partial, ChatMessageStatus.pending] {
            XCTAssertEqual(ChatMessageRow.actionsShown(status: status, isOwner: false, completeOnly: true, hasSiblings: true),
                           .switcherOnly, status)
            XCTAssertEqual(ChatMessageRow.actionsShown(status: status, isOwner: false, completeOnly: true, hasSiblings: false),
                           .none, status)
        }
        XCTAssertEqual(ChatMessageRow.actionsShown(status: ChatMessageStatus.complete, isOwner: false, completeOnly: true,
                                                   hasSiblings: true), .all)
        XCTAssertEqual(ChatMessageRow.actionsShown(status: ChatMessageStatus.error, isOwner: false, completeOnly: false,
                                                   hasSiblings: true), .all, "the main chat's look shows every action")
        XCTAssertEqual(ChatMessageRow.actionsShown(status: ChatMessageStatus.pending, isOwner: false, completeOnly: false,
                                                   hasSiblings: true), .none, "the main chat's pending row is unchanged")
    }

    /// A failed or stopped reply in the embedded look offers Regenerate (with the switcher when it has siblings): on
    /// an older version it is the only rerun. No Regenerate (another surface, a turn running) leaves the old line, and
    /// the main chat's look is unchanged.
    func testAFailedOrStoppedReplyOffersRegenerateInTheEmbeddedLook() {
        for status in [ChatMessageStatus.error, ChatMessageStatus.partial] {
            for siblings in [true, false] {
                XCTAssertEqual(ChatMessageRow.actionsShown(status: status, isOwner: false, completeOnly: true,
                                                           hasSiblings: siblings, canRegenerate: true), .rerun, status)
            }
            XCTAssertEqual(ChatMessageRow.actionsShown(status: status, isOwner: false, completeOnly: true,
                                                       hasSiblings: false, canRegenerate: false), .none, status)
            XCTAssertEqual(ChatMessageRow.actionsShown(status: status, isOwner: false, completeOnly: false,
                                                       hasSiblings: true, canRegenerate: true), .all, status)
        }
        XCTAssertEqual(ChatMessageRow.actionsShown(status: ChatMessageStatus.pending, isOwner: false, completeOnly: true,
                                                   hasSiblings: true, canRegenerate: true), .switcherOnly)
    }

    /// A reply the quota stopped is never rerun: the row withholds Regenerate from it (its switcher stays).
    func testAQuotaStoppedReplyGetsNoRegenerate() {
        XCTAssertTrue(ChatMessageRow.isQuotaStopped("quota_exhausted"))
        XCTAssertFalse(ChatMessageRow.isQuotaStopped("rate_limit"))
        XCTAssertFalse(ChatMessageRow.isQuotaStopped(nil))
    }
}
