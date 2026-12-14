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

    /// The bootstrap found a bundle with no connector-call names (an empty
    /// set): only the stored names are connector calls, so an unclassed
    /// ordinary tool is decided inline again.
    func testEmptyNamesKeepOrdinaryToolsInline() throws {
        InboxListEntry.setConnectorCallToolNames([])
        XCTAssertTrue(try entry { $0.toolClass = nil }.canDecideInline)
        XCTAssertTrue(try entry { $0.tool = "claude_ai_connector_call"; $0.toolClass = nil }.canDecideInline)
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
