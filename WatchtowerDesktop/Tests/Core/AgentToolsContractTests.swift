import ChatWire
import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

final class AgentToolsContractTests: XCTestCase {
    func testMainBlockListsBothWriteTools() {
        let block = AgentToolsContract.promptBlock(surface: .main)
        XCTAssertTrue(block.contains("=== AGENT ACTIONS ==="))
        XCTAssertTrue(block.contains("create_target"))
        XCTAssertTrue(block.contains("create_jira_issue"))
        XCTAssertTrue(block.contains("list_jira_projects"))
        XCTAssertTrue(block.contains("get_action"))
        XCTAssertTrue(block.contains("never claim"))
        XCTAssertTrue(block.contains("awaits their approval"))
    }

    /// Since ask #2094 the target block names main's whole set (spec 2026-12-03 §1) and keeps the line: this task's
    /// vertical line through `watchtower-action` blocks, anything else through the tools' cards.
    func testTargetBlockOffersMainSetAndDrawsTheLine() {
        let block = AgentToolsContract.promptBlock(surface: .target)
        XCTAssertEqual(Self.named(block), Self.named(AgentToolsContract.promptBlock(surface: .main)))
        XCTAssertTrue(block.contains("- create_target — "))
        XCTAssertTrue(block.contains("watchtower-action"), "coexistence rule with the block grammar")
        XCTAssertFalse(block.contains("Never create other Watchtower tasks from here"))
    }

    func testNoToolsBlockIsHonest() {
        XCTAssertTrue(AgentToolsContract.noToolsBlock.contains("No tools are connected"))
        XCTAssertFalse(AgentToolsContract.noToolsBlock.contains("create_"))
    }

    func testActionsSinceLastTurnRendersOutcomes() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", status: "applied",
                                               resultJSON: #"{"key":"ABC-7","url":"https://x/browse/ABC-7"}"#,
                                               appliedAt: "2026-09-04T10:05:00Z")
            try TestDatabase.insertAgentAction(db, status: "rejected", decidedAt: "2026-09-04T10:06:00Z")
            try TestDatabase.insertAgentAction(db, status: "failed", error: "issuetype: invalid", appliedAt: "2026-09-04T10:07:00Z")
        }
        let rows = try queue.read { db in try AgentActionQueries.fetchByConversation(db, conversationID: 1) }
        let block = try XCTUnwrap(AgentToolsContract.actionsSinceLastTurnBlock(rows))
        XCTAssertTrue(block.hasPrefix("=== ACTIONS SINCE YOUR LAST MESSAGE ==="))
        XCTAssertTrue(block.contains("#1 create_jira_issue: applied"))
        XCTAssertTrue(block.contains("ABC-7"))
        XCTAssertTrue(block.contains("#2 create_target: rejected"))
        XCTAssertTrue(block.contains("#3 create_target: failed — issuetype: invalid"))
        XCTAssertNil(AgentToolsContract.actionsSinceLastTurnBlock([]))
    }

    // MARK: - Shared Go fixtures (dual path, spec §4.1 item 4)

    /// `internal/chat/testdata` — the files Go's
    /// `TestActionsContract_MatchesSharedFixtures` pins `chat.ActionsContract`
    /// to. Both sides read the SAME files, so a one-sided edit fails here or there.
    private static func goFixture(_ surface: String) throws -> String {
        let path = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()              // …/Tests/Core
            .deletingLastPathComponent()              // …/Tests
            .deletingLastPathComponent()              // …/WatchtowerDesktop
            .deletingLastPathComponent()              // repo root
            .appendingPathComponent("internal/chat/testdata/actions_contract_\(surface).txt")
        let raw = try String(contentsOf: path, encoding: .utf8)
        return raw.hasSuffix("\n") ? String(raw.dropLast()) : raw
    }

    /// The Swift twin of Go's `TestActionsContractPin_BrowserCardsAreNotProposable` (#3215): Watchtower files the agent
    /// browser's cards itself, so no chat's contract names them to the model.
    func testContractPinBrowserCardsAreNotProposable() {
        for tool in [BrowserCardProposal.grantTool, BrowserCardProposal.signinTool] {
            for surface in [AgentSurface.main, .target, .automationEditor] {
                XCTAssertFalse(AgentToolsContract.promptBlock(surface: surface).contains(tool))
            }
            XCTAssertNotNil(ActionToolCatalog.info(for: tool), "its card has a title")
        }
    }

    func testPromptBlocksMatchTheGoFixturesByteForByte() throws {
        XCTAssertEqual(AgentToolsContract.promptBlock(surface: .main), try Self.goFixture("main"))
        XCTAssertEqual(AgentToolsContract.promptBlock(surface: .target), try Self.goFixture("target"))
        XCTAssertEqual(AgentToolsContract.promptBlock(surface: .automationEditor),
                       try Self.goFixture("automation_editor"))
    }

    /// The inbox Tune chat's block is byte-identical to Go's (the same fixture
    /// `TestActionsContract_InboxTuningGolden` reads): its own Inbox changes never
    /// run before Approve (plan P8), and it carries main's write tools (spec
    /// 2026-12-03 §1, asks #2068, #2078).
    func testInboxTuningMatchesGo() throws {
        let block = AgentToolsContract.promptBlock(surface: .inboxTuning)
        XCTAssertEqual(block, try Self.goFixture("inbox_tuning"))
        XCTAssertEqual(AgentSurface.inboxTuning.rawValue, "inbox_tuning")
        XCTAssertTrue(block.contains("an Inbox route waits for the owner to approve the route"))
        XCTAssertFalse(block.contains("Accept"), "the prompt serves the Mac and the iPhone: no device's control")
        XCTAssertTrue(block.contains("- draft_automation — "))
        let save = try XCTUnwrap(block.split(separator: "\n").first { $0.hasPrefix("- save_automation — ") })
        XCTAssertTrue(save.contains("the owner opens the draft from its card on the Mac and saves it in the automation editor there"))
        XCTAssertFalse(save.contains("Approve on the card"), "Tune's save card has no Approve")
        XCTAssertTrue(Set(Self.named(block)).isSuperset(of: Self.named(AgentToolsContract.promptBlock(surface: .main))))
    }

    /// The Watchman chat's prompt, its tools' rules included, is composed in Go
    /// (`internal/watchmangoal`): this block is empty, as `chat.ActionsContract`
    /// returns for it.
    func testWatchmanHasNoBlock() {
        XCTAssertEqual(AgentSurface.watchman.rawValue, "watchman")
        XCTAssertEqual(AgentToolsContract.promptBlock(surface: .watchman), "")
    }

    private static func named(_ block: String) -> [String] {
        block.split(separator: "\n").compactMap { line -> String? in
            guard line.hasPrefix("- "), let dash = line.range(of: " — ") else { return nil }
            return String(line[line.index(line.startIndex, offsetBy: 2)..<dash.lowerBound])
        }
    }

    /// Every agent surface is a chat surface, in the Go list's order.
    func testAgentSurfacesMatchTheChatSurfaceList() {
        XCTAssertEqual(AgentSurface.allCases.map(\.rawValue), AssistantToolSurface.chatSurfaces)
    }

    /// The editor chat names main's write tools plus the authoring pair (spec
    /// 2026-12-03-chat-workbench-parity-design §1, D1; asks #2068, #2078) and keeps
    /// the draft-first rule; the block grammar stays the target chat's.
    func testAutomationEditorBlockNamesMainWritesAndDraftSave() {
        XCTAssertEqual(AgentSurface.automationEditor.rawValue, "automation_editor")
        let block = AgentToolsContract.promptBlock(surface: .automationEditor)
        let named = Self.named(block)
        let main = Self.named(AgentToolsContract.promptBlock(surface: .main))
        XCTAssertTrue(Set(named).isSuperset(of: main))
        XCTAssertEqual(named.count, main.count + 1, "main's tools plus draft_automation")
        XCTAssertTrue(named.contains("draft_automation"))
        XCTAssertTrue(block.contains("draft and dry-run first; Save is the owner's Approve on the card"))
        XCTAssertFalse(block.contains("watchtower-action"))
        XCTAssertTrue(AgentToolsContract.promptBlock(surface: .main).contains("- save_automation — "))
        XCTAssertFalse(AgentToolsContract.promptBlock(surface: .target).contains("- draft_automation — "))
    }

    func testBothBlocksTeachConfluenceEditing() {
        for surface in [AgentSurface.main, .target] {
            let block = AgentToolsContract.promptBlock(surface: surface)
            XCTAssertTrue(block.contains("- edit_confluence_page — "), "\(surface)")
            XCTAssertTrue(block.contains("read it with get_confluence_page first"), "\(surface)")
            XCTAssertTrue(block.contains("pass its version as base_version"), "\(surface)")
            XCTAssertTrue(block.contains("Keep every ⟦…⟧ marker you do not mean to delete, verbatim"), "\(surface)")
        }
    }

    func testTargetBlockOffersTheJiraIssueWrites() {
        let block = AgentToolsContract.promptBlock(surface: .target)
        for tool in ["add_jira_comment", "transition_jira_issue", "assign_jira_issue", "update_jira_issue"] {
            XCTAssertTrue(block.contains("- \(tool) — "), tool)
        }
        for tool in ["create_track", "create_idea", "remind_me"] {
            XCTAssertTrue(block.contains("- \(tool) — "), "\(tool) is on every chat since ask #2094")
        }
    }
}
