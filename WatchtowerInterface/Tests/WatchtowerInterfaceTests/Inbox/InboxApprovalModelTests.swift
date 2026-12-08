import WatchtowerInterface
import XCTest

final class InboxApprovalModelTests: XCTestCase {
    private typealias Fix = InboxFixtures
    private let noGrants = Grants(permissions: false, typing: false)

    func testApproveNeedsPermissionsOnThePhone() throws {
        let card = try Fix.approval()
        let granted = InboxApprovalModel(card: card, platform: .phone, grants: .all)
        XCTAssertTrue(granted.canApprove)
        XCTAssertNil(granted.approveNote)
        let without = InboxApprovalModel(card: card, platform: .phone, grants: noGrants)
        XCTAssertFalse(without.canApprove)
        XCTAssertEqual(without.approveNote, "Approve on the Mac")
        XCTAssertTrue(without.canReject)
        XCTAssertTrue(InboxApprovalModel(card: card, platform: .mac, grants: noGrants).canApprove)

        let draft = InboxApprovalModel(card: try Fix.approval { $0.tool = "save_automation" }, platform: .phone, grants: .all)
        XCTAssertFalse(draft.canApprove)
        XCTAssertEqual(draft.approveNote, "Open Draft — on your Mac")
    }

    func testApprovePinsTheShownArgsHash() throws {
        let model = InboxApprovalModel(card: try Fix.approval { $0.argsSHA256 = "beef" }, platform: .phone, grants: .all)
        XCTAssertEqual(model.approve(requestID: "r1"), ActRequest(
            requestID: "r1", target: "a5", verb: .approval, params: ActParams(approvalVerb: .approve, argsSHA256: "beef")
        ))
        XCTAssertEqual(model.request(.reject, requestID: "r2")?.params.argsSHA256, "beef")
    }

    /// The tower decides only a proposal's own card (`a<id>`, `inboxfeed` `KindAction`): the needs-approval
    /// recipe's artifact (`o<id>`) carrying the proposal names the one Go picked (`Approval.actionID`), never a row
    /// of its document, so two action refs in either order decide the same proposal.
    func testRecipeCardDecidesItsPickedProposal() throws {
        var card = try Fix.approval("o12") { $0.actionID = 9 }
        card.cardKind = .artifact
        card.refFacts = [Fix.ref(.action, 7), Fix.ref(.action, 9)]
        let model = InboxApprovalModel(card: card, platform: .phone, grants: .all)
        XCTAssertEqual(model.target, "a9")
        XCTAssertEqual(model.approve(requestID: "r1")?.target, "a9")
        XCTAssertEqual(model.request(.reject, requestID: "r2")?.target, "a9")
        card.refFacts.reverse()
        XCTAssertEqual(InboxApprovalModel(card: card, platform: .phone, grants: .all).target, "a9")
        XCTAssertEqual(InboxApprovalModel(card: try Fix.approval(), platform: .phone, grants: .all).target, "a5")
    }

    /// A recipe card from an older tower names no proposal: nothing is offered, since the tower would refuse it.
    func testRecipeCardWithoutAProposalIDOffersNoDecision() throws {
        var card = try Fix.approval("o12")
        card.cardKind = .artifact
        card.refFacts = [Fix.ref(.action, 7)]
        let model = InboxApprovalModel(card: card, platform: .phone, grants: .all)
        XCTAssertNil(model.target)
        XCTAssertNil(model.approve(requestID: "r1"), "nothing to send")
        XCTAssertFalse(model.canApprove)
        XCTAssertFalse(model.canReject)
        var failed = try Fix.approval("o13") { $0.status = "failed" }
        failed.cardKind = .artifact
        XCTAssertFalse(InboxApprovalModel(card: failed, platform: .phone, grants: .all).canRetry)
    }

    /// Board #1237: Reject closes a failed row that waits on a Retry too (Go `Registry.Reject`), with no grant, on
    /// either device; a no-retry tool's or a session call's failure is not Reject's.
    func testRejectClosesAFailedRow() throws {
        let failed = try Fix.approval { $0.status = "failed" }
        XCTAssertTrue(InboxApprovalModel(card: failed, platform: .phone, grants: noGrants).canReject)
        XCTAssertTrue(InboxApprovalModel(card: failed, platform: .mac, grants: .all).canReject)
        for tool in ["propose_inbox_route", "builtin_tool_call", "claude_ai_connector_call"] {
            let card = try Fix.approval { $0.status = "failed"; $0.tool = tool }
            XCTAssertFalse(InboxApprovalModel(card: card, platform: .phone, grants: .all).canReject, tool)
        }
        let applied = try Fix.approval { $0.status = "applied" }
        XCTAssertFalse(InboxApprovalModel(card: applied, platform: .phone, grants: .all).canReject)
    }

    func testEditIsMacOnly() throws {
        let card = try Fix.approval()
        let mac = InboxApprovalModel(card: card, platform: .mac, grants: .all)
        XCTAssertTrue(mac.canEdit)
        XCTAssertNil(mac.editNote)
        let phone = InboxApprovalModel(card: card, platform: .phone, grants: .all)
        XCTAssertFalse(phone.canEdit)
        XCTAssertEqual(phone.editNote, "Edit on your Mac")
        let plain = InboxApprovalModel(card: try Fix.approval { $0.editOnMac = false }, platform: .phone, grants: .all)
        XCTAssertNil(plain.editNote)
    }

    /// Retry on a failed row, never on a superseded one. Dismiss is the shared card's own rule (`AgentActionCard.settledOffer`,
    /// a session call whose outcome is unknown, mobile Inbox spec §12.2): this model has none.
    func testFailedOffersRetryButNotOnASupersededRow() throws {
        let failed = try Fix.approval {
            $0.status = "failed"
            $0.error = "the team was archived"
        }
        let model = InboxApprovalModel(card: failed, platform: .phone, grants: .all)
        XCTAssertTrue(model.canRetry)
        XCTAssertFalse(model.canApprove)
        XCTAssertFalse(InboxApprovalModel(card: failed, platform: .phone, grants: noGrants).canRetry)
        let superseded = try Fix.approval {
            $0.status = "failed"
            $0.superseded = true
        }
        XCTAssertFalse(InboxApprovalModel(card: superseded, platform: .mac, grants: .all).canRetry)
    }

    /// A failed propose_inbox_route offers no Retry on either platform (FOLDER-02: its pinned revision is stale, Tune
    /// proposes it again); the tower refuses one too (Go `Tool.NoRetry`). Its Dismiss is the shared card's rule.
    func testFailedRouteOffersNoRetry() throws {
        let route = try Fix.approval {
            $0.tool = "propose_inbox_route"
            $0.status = "failed"
            $0.error = "the Inbox menu changed — reload it and try again"
        }
        XCTAssertFalse(InboxApprovalModel(card: route, platform: .mac, grants: .all).canRetry)
        XCTAssertFalse(InboxApprovalModel(card: route, platform: .phone, grants: .all).canRetry)
    }

    /// `noRetryTools` equals Go's `internal/tools/testdata/no_retry_tools.json` (the registry's NoRetry tools,
    /// pinned in cmd), so the sets never drift.
    func testNoRetryToolsMatchGoFixture() throws {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<5 { url.deleteLastPathComponent() }
        let names = try JSONDecoder().decode(
            [String].self, from: Data(contentsOf: url.appendingPathComponent("internal/tools/testdata/no_retry_tools.json")))
        XCTAssertEqual(InboxApprovalModel.noRetryTools, Set(names))
    }

    /// `sessionAppliedTools` equals Go's `internal/tools/testdata/session_applied_tools.json` (the registry's
    /// AppliedBySession tools, pinned in cmd), so the sets never drift.
    func testSessionAppliedToolsMatchGoFixture() throws {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<5 { url.deleteLastPathComponent() }
        let names = try JSONDecoder().decode(
            [String].self,
            from: Data(contentsOf: url.appendingPathComponent("internal/tools/testdata/session_applied_tools.json")))
        XCTAssertEqual(InboxApprovalModel.sessionAppliedTools, Set(names))
    }

    func testTargetRowFollowsTheMacMapping() throws {
        let now = try Fix.date("2026-11-16T12:00:00Z")
        func row(_ target: String, status: String = "approved", until: String = "") throws -> InboxApprovalModel.TargetRow {
            let card = try Fix.approval {
                $0.target = target
                $0.status = status
                $0.targetUntil = until
            }
            return InboxApprovalModel(card: card, platform: .mac, grants: .all, now: now).targetRow
        }
        XCTAssertEqual(try row("stuck"), .stuck)
        XCTAssertEqual(try row("failed", status: "applied"), .stuck)
        XCTAssertEqual(try row("failed", status: "failed"), .decision)
        XCTAssertEqual(try row("creating", until: "2026-11-16T12:01:00Z"), .inFlight)
        XCTAssertEqual(try row("creating", until: "2026-11-16T11:59:00Z"), .stuck)
        XCTAssertEqual(try row("waiting", status: "pending"), .decision)
        XCTAssertEqual(try row(""), .decision)
    }
}
