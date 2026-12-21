import Foundation
import GRDB
import WatchtowerInterface
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Inbox's Approve all press (spec 2026-12-20-personal-target-hierarchy):
/// one `approve_all` of the group's pending proposals through the tower, the
/// outcome on the group's header until a feed read shows the group changed,
/// a refusal in the Inbox's line.
@MainActor
final class ActionStripApproveAllTests: XCTestCase {
    private var path = ""
    private var pool: DatabasePool!

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() async throws {
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    private func card(_ id: Int64, group: String = "conn-a", status: String = "pending") -> Card {
        Card(
            id: "a\(id)", folderID: 2, cardKind: .approvalNative, title: "Move", sourceLine: "", preview: "",
            stamp: "2026-12-20T09:00:00Z", living: false, unread: true, priority: "medium", pinned: false,
            waiting: 1, waitingOlder: 0, group: .waiting, blocks: "", body: "", bodyClipped: false, link: "",
            contentHash: "h\(id)", actions: [], refFacts: [],
            approval: Approval(
                tool: "update_personal_target", title: "Move", summary: "", argsSHA256: "h\(id)", status: status,
                error: "", proposer: "", reason: "", editOnMac: false, recipient: "", target: "", targetNote: "",
                targetUntil: "", superseded: false, disclosure: "", recipeText: "", diff: [], recipeClipped: false),
            approvalGroup: ApprovalGroup(key: group, client: "Claude Code"))
    }

    private func feed(_ cards: [Card]) -> Feed {
        Feed(v: 1, builtAt: "2026-12-20T10:00:00Z", folders: [], cards: cards)
    }

    private func writing(_ transport: ScriptedFeedTransport) async throws -> ActionStripViewModel {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: UUID().uuidString))
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults)
        await vm.refresh()
        let client = TowerClient(transport: transport, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
        vm.attachWrites(InboxTowerWrites(client: client))
        return vm
    }

    /// A group that already held a failed card: the press sends the pending
    /// ones, the header says "1 applied, 1 failed", and the line survives the
    /// feed read that shows #1 (failed before) and #3 (failed now) — until a
    /// newer proposal of the agent arrives.
    func testApproveAllSendsThePendingAndKeepsItsLineUntilTheGroupGrows() async throws {
        let transport = ScriptedFeedTransport()
        let vm = try await writing(transport)
        vm.receiveTowerFeed(feed([card(1, status: "failed"), card(2), card(3)]))
        transport.answerActs(ActResult(applied: 1, failed: 1, results: [
            ApproveAllResult(id: 2, status: "applied"), ApproveAllResult(id: 3, status: "failed", error: "Gone")
        ]))
        let header = try XCTUnwrap(vm.approvalGroupHeader(for: 2))
        await vm.approveAll(header)

        let act = try XCTUnwrap(transport.acts.last)
        XCTAssertEqual(act.verb, .approval)
        XCTAssertEqual(act.target, "a2")
        XCTAssertEqual(act.params.approvalVerb, .approveAll)
        XCTAssertEqual(act.params.items, [ApproveAllItem(id: 2, argsSHA256: "h2"), ApproveAllItem(id: 3, argsSHA256: "h3")])
        XCTAssertEqual(vm.approvalGroupHeader(for: 2)?.outcomeLine, "1 applied, 1 failed")
        XCTAssertTrue(vm.approveAllState.running.isEmpty)

        vm.receiveTowerFeed(feed([card(1, status: "failed"), card(3, status: "failed")]))
        XCTAssertEqual(vm.approvalGroupHeader(for: 3)?.outcomeLine, "1 applied, 1 failed",
                       "the failed card from before the press does not void the line")

        vm.receiveTowerFeed(feed([card(1, status: "failed"), card(3, status: "failed"), card(9)]))
        XCTAssertNil(vm.approvalGroupHeader(for: 3)?.outcomeLine, "a newer proposal: the line is about another group")
        XCTAssertNil(vm.approveAllState.shown["conn-a"])
        await vm.refresh()
    }

    /// A row refused at its decision (its args changed on the Mac) stays
    /// pending after the press: the header counts it failed and its card's
    /// reason is Go's sentence for that row, not a bare Approve.
    func testARowRefusedAtItsDecisionShowsItsReason() async throws {
        let transport = ScriptedFeedTransport()
        let vm = try await writing(transport)
        vm.receiveTowerFeed(feed([card(1), card(2)]))
        let reason = "This proposal changed on the Mac — look again before approving."
        transport.answerActs(ActResult(applied: 1, failed: 1, results: [
            ApproveAllResult(id: 1, status: "applied"), ApproveAllResult(id: 2, status: "failed", error: reason)
        ]))
        await vm.approveAll(try XCTUnwrap(vm.approvalGroupHeader(for: 1)))

        vm.receiveTowerFeed(feed([card(2)]))
        let header = try XCTUnwrap(vm.approvalGroupHeader(for: 2))
        XCTAssertEqual(header.outcomeLine, "1 applied, 1 failed")
        XCTAssertEqual(header.rowError(for: 2), reason)
        await vm.refresh()
    }

    /// A refused press stores no outcome and says why in the Inbox's line.
    func testARefusedApproveAllSaysWhyInTheInboxLine() async throws {
        let transport = ScriptedFeedTransport()
        let vm = try await writing(transport)
        vm.receiveTowerFeed(feed([card(1), card(2)]))
        let sentence = "Couldn't approve them all: these changes are not all from one agent — look again."
        transport.answerActs(refusal: Refusal(code: .changed, sentence: sentence))
        await vm.approveAll(try XCTUnwrap(vm.approvalGroupHeader(for: 1)))

        XCTAssertEqual(vm.lastError, sentence)
        XCTAssertNil(vm.approvalGroupHeader(for: 1)?.outcomeLine)
        XCTAssertTrue(vm.approveAllState.running.isEmpty)
    }
}
