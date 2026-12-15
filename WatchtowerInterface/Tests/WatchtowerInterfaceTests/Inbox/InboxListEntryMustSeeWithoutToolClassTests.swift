@testable import WatchtowerInterface
import XCTest

/// An approval from an older tower carries no `tool_class` (harness modules
/// Task 9): the row keys on the registry's connector-call names, and fails
/// closed (content must be seen, no inline Approve) until they are known.
final class InboxListEntryMustSeeWithoutToolClassTests: XCTestCase {
    private typealias Fix = InboxFixtures

    override func setUp() {
        super.setUp()
        InboxListEntry.resetConnectorCallToolNames()
    }

    override func tearDown() {
        InboxListEntry.resetConnectorCallToolNames()
        super.tearDown()
    }

    private func entry(_ edit: @escaping (inout Approval) -> Void) throws -> InboxListEntry {
        let card = try Fix.approval("a5", folder: 1, edit: edit)
        let list = InboxListModel(
            feed: Fix.feed(folders: [Fix.root], cards: [card]), filter: .all, platform: .mac, hidden: InboxHiddenRows(),
            now: try Fix.date("2026-11-16T12:00:00Z"), timeZone: try Fix.zone("UTC"), expanding: [], olderOpen: false
        )
        return try XCTUnwrap(list.groups.first?.entries.first)
    }

    /// Names never set (the bundle was not read, failed to decode or had no
    /// `tool_classes`, so the phone's bootstrap set nothing): any approval
    /// without a class must be seen, a connector call's failure gets no step.
    func testNamesUnsetMakesEveryUnclassedApprovalMustSee() throws {
        let plain = try entry { $0.toolClass = nil }
        XCTAssertFalse(plain.canDecideInline)
        XCTAssertEqual(plain.nextStep, "Review the edit")
        let connector = try entry { $0.tool = "claude_ai_connector_call"; $0.toolClass = nil }
        XCTAssertFalse(connector.canDecideInline)
    }

    /// A failed row whose class is unknown offers no step: it may be a
    /// connector call, which never retries. A known class brings Retry back.
    func testUnknownClassFailedRowOffersNoRetry() throws {
        let unknown = try entry { $0.status = "failed"; $0.toolClass = nil }
        XCTAssertNil(unknown.nextStep)
        let ordinary = try entry { $0.status = "failed"; $0.toolClass = "" }
        XCTAssertEqual(ordinary.nextStep, "Retry")
        InboxListEntry.setConnectorCallToolNames([])
        XCTAssertEqual(try entry { $0.status = "failed"; $0.toolClass = nil }.nextStep, "Retry", "names known")
    }

    /// The unknown class drops only the generic Retry: a no-retry tool (FOLDER-02's propose_inbox_route) is
    /// one of ours, never a connector call, and is still dismissed.
    func testUnknownClassNoRetryToolStillDismisses() throws {
        let route = try entry { $0.tool = "propose_inbox_route"; $0.status = "failed"; $0.toolClass = nil }
        XCTAssertEqual(route.nextStep, "Dismiss")
    }

    /// A failed connector call under a renamed tool is session-applied by its class: no Reject, as for the stored
    /// name; an ordinary failed row keeps Reject.
    func testFailedRenamedConnectorCallOffersNoReject() throws {
        func model(_ edit: @escaping (inout Approval) -> Void) throws -> InboxApprovalModel {
            let card = try Fix.approval("a5", folder: 1) { $0.status = "failed"; edit(&$0) }
            return InboxApprovalModel(card: card, platform: .mac, grants: .all)
        }
        XCTAssertFalse(try model { $0.tool = "renamed_call"; $0.toolClass = "connector_call" }.canReject)
        XCTAssertTrue(try model { $0.tool = "renamed_call"; $0.toolClass = "" }.canReject)
    }

    /// The bootstrap found a bundle with no connector-call names (an empty
    /// set): an unclassed ordinary tool is decided inline again; the stored
    /// floor is still a connector call (Go `db.ConnectorCallTools`).
    func testEmptyNamesKeepOrdinaryToolsInline() throws {
        InboxListEntry.setConnectorCallToolNames([])
        XCTAssertTrue(try entry { $0.toolClass = nil }.canDecideInline)
        XCTAssertFalse(try entry { $0.tool = "claude_ai_connector_call"; $0.toolClass = nil }.canDecideInline)
    }

    /// The stored floor `claude_ai_connector_call` is a connector call with or
    /// without names, as Go's `db.ConnectorCallTools` and ChatWire's
    /// `ConnectorCallProposal.isConnectorCall` count it: an older tower's
    /// failed row of it is never retried, a session-ended one is dismissed.
    func testStoredFloorIsAConnectorCallWithoutNames() throws {
        func floor(_ edit: @escaping (inout Approval) -> Void) throws -> InboxListEntry {
            try entry { $0.tool = "claude_ai_connector_call"; $0.toolClass = nil; $0.status = "failed"; edit(&$0) }
        }
        let card = try Fix.approval("a5", folder: 1) { $0.tool = "claude_ai_connector_call"; $0.toolClass = nil }
        XCTAssertTrue(InboxListEntry.isConnectorCall(try XCTUnwrap(card.approval)))
        XCTAssertNil(try floor { $0.error = "stopped" }.nextStep)
        XCTAssertEqual(try floor { $0.error = InboxListEntry.sessionEndedWhileRunning }.nextStep, "Dismiss")
        InboxListEntry.setConnectorCallToolNames(["other_connector_call"])
        XCTAssertTrue(InboxListEntry.isConnectorCall(try XCTUnwrap(card.approval)), "names only add to the floor")
    }

    func testNamesSetClassifyAnOldTowersRow() throws {
        InboxListEntry.setConnectorCallToolNames(["claude_ai_connector_call"])
        XCTAssertTrue(try entry { $0.toolClass = nil }.canDecideInline)
        let connector = try entry { $0.tool = "claude_ai_connector_call"; $0.toolClass = nil }
        XCTAssertFalse(connector.canDecideInline)
        XCTAssertEqual(connector.nextStep, "Review the edit")
        let failed = try entry {
            $0.tool = "claude_ai_connector_call"
            $0.toolClass = nil
            $0.status = "failed"
            $0.error = "stopped"
        }
        XCTAssertNil(failed.nextStep, "a failed connector call is never retried")
    }

    /// A current tower's class wins over the names either way.
    func testToolClassWinsOverNames() throws {
        XCTAssertTrue(try entry { $0.toolClass = "" }.canDecideInline)
        XCTAssertFalse(try entry { $0.tool = "renamed_connector_call"; $0.toolClass = "connector_call" }.canDecideInline)
        InboxListEntry.setConnectorCallToolNames(["create_target"])
        XCTAssertTrue(try entry { $0.toolClass = "" }.canDecideInline)
    }

    /// A later registry only adds names.
    func testNamesOnlyGrow() {
        InboxListEntry.setConnectorCallToolNames(["a"])
        InboxListEntry.setConnectorCallToolNames(["b"])
        XCTAssertEqual(InboxListEntry.connectorCallToolNames(), ["a", "b"])
    }
}
