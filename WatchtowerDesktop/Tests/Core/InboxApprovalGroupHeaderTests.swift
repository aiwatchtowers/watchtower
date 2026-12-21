import ChatWire
import XCTest
@testable import WatchtowerCore
import WatchtowerInterface

/// Needs approval's header over one external agent's proposals (spec
/// 2026-12-20-personal-target-hierarchy, "Inbox: cards and Approve all").
final class InboxApprovalGroupHeaderTests: XCTestCase {
    private func card(_ id: Int64, group: String?, client: String = "Claude Code", status: String = "pending") -> Card {
        Card(
            id: "a\(id)", folderID: 2, cardKind: .approvalNative, title: "Move", sourceLine: "", preview: "",
            stamp: "2026-12-20T09:00:00Z", living: false, unread: true, priority: "medium", pinned: false,
            waiting: 1, waitingOlder: 0, group: .waiting, blocks: "", body: "", bodyClipped: false, link: "",
            contentHash: "h\(id)", actions: [], refFacts: [],
            approval: Approval(
                tool: "update_personal_target", title: "Move", summary: "", argsSHA256: "h\(id)", status: status,
                error: status == "failed" ? "the target changed since the proposal" : "", proposer: "", reason: "",
                editOnMac: false, recipient: "", target: "", targetNote: "", targetUntil: "", superseded: false,
                disclosure: "", recipeText: "", diff: [], recipeClipped: false),
            approvalGroup: group.map { ApprovalGroup(key: $0, client: client) })
    }

    private func feed(_ cards: [Card]) -> Feed {
        Feed(v: 1, builtAt: "2026-12-20T10:00:00Z", folders: [], cards: cards)
    }

    func testTwoAgentsAreTwoGroupsWithTheirOwnCounts() throws {
        let feed = feed([
            card(1, group: "conn-a"), card(2, group: "conn-a"), card(3, group: "conn-b", client: "Codex"),
            card(4, group: "conn-a"), card(5, group: nil)
        ])
        let a = try XCTUnwrap(InboxApprovalGroupHeader.header(for: 2, feed: feed))
        XCTAssertEqual(a.title, "Targets · Claude Code · 3 changes")
        XCTAssertEqual(a.approveAllLabel, "Approve all (3)")
        XCTAssertTrue(a.showsApproveAll)
        XCTAssertEqual(a.items, [
            ApproveAllItem(id: 1, argsSHA256: "h1"), ApproveAllItem(id: 2, argsSHA256: "h2"),
            ApproveAllItem(id: 4, argsSHA256: "h4")
        ])
        let b = try XCTUnwrap(InboxApprovalGroupHeader.header(for: 3, feed: feed))
        XCTAssertEqual(b.title, "Targets · Codex · 1 change")
        XCTAssertNil(InboxApprovalGroupHeader.header(for: 5, feed: feed), "a proposal of no group has no header")
    }

    func testAGroupOfOneShowsNoApproveAll() throws {
        let header = try XCTUnwrap(InboxApprovalGroupHeader.header(for: 1, feed: feed([card(1, group: "conn-a", client: "")])))
        XCTAssertFalse(header.showsApproveAll)
        XCTAssertEqual(header.title, "Targets · 1 change")
    }

    func testApproveAllSendsOnlyThePendingOnes() throws {
        let header = try XCTUnwrap(InboxApprovalGroupHeader.header(for: 1, feed: feed([
            card(1, group: "conn-a"), card(2, group: "conn-a", status: "failed")
        ])))
        XCTAssertEqual(header.title, "Targets · Claude Code · 2 changes")
        XCTAssertFalse(header.showsApproveAll, "one pending left: its card's own Approve")
        XCTAssertEqual(header.items, [ApproveAllItem(id: 1, argsSHA256: "h1")])
    }

    /// After a press with one failure the header says so, and the failed
    /// proposal keeps its own Retry (and Reject) on its card.
    func testTheOutcomeLineAndTheFailedCardsRetry() throws {
        let result = ActResult(applied: 3, failed: 1, results: [
            ApproveAllResult(id: 1, status: "applied"), ApproveAllResult(id: 2, status: "failed", error: "gone"),
            ApproveAllResult(id: 3, status: "applied"), ApproveAllResult(id: 4, status: "applied")
        ])
        var header = try XCTUnwrap(InboxApprovalGroupHeader.header(
            for: 2, feed: feed([card(2, group: "conn-a", status: "failed")])))
        XCTAssertNil(header.outcomeLine)
        header.outcome = InboxApprovalGroupHeader.Outcome(result)
        XCTAssertEqual(header.outcomeLine, "3 applied, 1 failed")
        XCTAssertFalse(header.showsApproveAll)
        let failed = ChatAgentAction(id: 2, tool: "update_personal_target", argsJSON: "{}", status: "failed")
        XCTAssertTrue(failed.canRetry)
        XCTAssertTrue(failed.canRejectFailure)
    }

    /// Rows the answer left applying (the socket's wait cap) are counted on
    /// their own, never read as "0 applied, 0 failed" after real work.
    func testTheOutcomeLineCountsTheRowsStillApplying() throws {
        let result = ActResult(applied: 1, failed: 0, results: [
            ApproveAllResult(id: 1, status: "applied"), ApproveAllResult(id: 2, status: "applying"),
            ApproveAllResult(id: 3, status: "applying")
        ])
        var header = try XCTUnwrap(InboxApprovalGroupHeader.header(for: 2, feed: feed([card(2, group: "conn-a")])))
        header.outcome = InboxApprovalGroupHeader.Outcome(result)
        XCTAssertEqual(header.outcomeLine, "1 applied, 0 failed, 2 still applying")
        header.outcome = InboxApprovalGroupHeader.Outcome(ActResult(applied: 0, failed: 0, results: [
            ApproveAllResult(id: 2, status: "applying")
        ]))
        XCTAssertEqual(header.outcomeLine, "0 applied, 0 failed, 1 still applying")
    }

    /// A row the press could not approve (refused at its decision) keeps its
    /// card pending: its reason, in its own words, is the card's to show; a
    /// row that failed while applying shows its own error, so none here.
    func testARowRefusedAtItsDecisionCarriesItsReason() throws {
        let result = ActResult(applied: 1, failed: 2, results: [
            ApproveAllResult(id: 1, status: "applied"),
            ApproveAllResult(id: 2, status: "failed", error: "This proposal changed on the Mac — look again before approving."),
            ApproveAllResult(id: 3, status: "failed", error: "the target changed since the proposal")
        ])
        var header = try XCTUnwrap(InboxApprovalGroupHeader.header(for: 2, feed: feed([
            card(2, group: "conn-a"), card(3, group: "conn-a", status: "failed")
        ])))
        XCTAssertNil(header.rowError(for: 2), "no press yet")
        header.outcome = InboxApprovalGroupHeader.Outcome(result)
        XCTAssertEqual(header.rowError(for: 2), "This proposal changed on the Mac — look again before approving.")
        XCTAssertNil(header.rowError(for: 3), "a failed card shows its own error")
        XCTAssertNil(header.rowError(for: 1), "not a card of the group any more")
    }

    /// The outcome holds while its group is what the press left; it goes
    /// once the group is gone or holds a proposal the press did not send.
    func testTheOutcomeHoldsUntilTheGroupChanges() {
        let seen: Set<Int64> = [1, 2, 3]
        XCTAssertTrue(InboxApprovalGroupHeader.outcomeHolds(
            key: "conn-a", seen: seen, feed: feed([card(2, group: "conn-a", status: "failed")])))
        XCTAssertFalse(InboxApprovalGroupHeader.outcomeHolds(key: "conn-a", seen: seen, feed: feed([])))
        XCTAssertFalse(InboxApprovalGroupHeader.outcomeHolds(
            key: "conn-a", seen: seen, feed: feed([card(2, group: "conn-a", status: "failed"), card(9, group: "conn-a")])))
    }
}
