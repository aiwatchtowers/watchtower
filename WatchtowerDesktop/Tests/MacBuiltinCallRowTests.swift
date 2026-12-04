import ChatUI
import ChatWire
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// A chat's built-in call (`builtin_tool_call`, #2595) in the Mac Inbox: session-applied, so it is out of Approve all
/// and offers no Retry, but its pending row keeps its own digest-pinned Approve — unlike a connector call, which
/// waits for its chat session.
@MainActor
final class MacBuiltinCallRowTests: XCTestCase {
    private func row(_ tool: String, status: String = "pending") -> AgentAction {
        AgentAction(id: 5, tool: tool, external: true, argsJSON: #"{"tool":"Bash","input":{"command":"ls"}}"#,
                    status: status)
    }

    func testPendingBuiltinCallOffersApprove() {
        let buttons = MacAgentActionCard.rowButtons(for: row(ChatAgentAction.builtinToolCallTool), sessionHolds: false)
        XCTAssertTrue(buttons.contains(.approve))
        XCTAssertTrue(buttons.contains(.reject))
        XCTAssertFalse(MacAgentActionCard.rowButtons(for: row(ConnectorCallProposal.tool), sessionHolds: false)
            .contains(.approve), "a connector call waits for its chat session")
    }

    func testRowShowsTheCallAndOffersNoEdit() {
        let bash = AgentAction(id: 6, tool: ChatAgentAction.builtinToolCallTool, external: true,
                               argsJSON: #"{"tool":"Bash","input":{"command":"curl https://example.com"},"reason":"r"}"#)
        let skill = AgentAction(id: 7, tool: ChatAgentAction.builtinToolCallTool, external: true,
                                argsJSON: #"{"tool":"Skill","input":{"skill":"keybindings-help"},"reason":"r"}"#)
        XCTAssertEqual(MacAgentActionCard.rowSummary(for: bash), "Bash: curl https://example.com")
        XCTAssertEqual(MacAgentActionCard.rowSummary(for: skill),
                       "Skill: keybindings-help · This skill can run its own allowed tools without asking again.")
        let buttons = MacAgentActionCard.rowButtons(for: bash, sessionHolds: false)
        XCTAssertFalse(buttons.contains(.edit), "a built-in call takes no edits")
        XCTAssertTrue(buttons.contains(.viewCall), "the row opens the whole call read-only")
        XCTAssertEqual(InboxRowActionsContent.ActionButton.viewCall.press, .edit, "it opens the native card")
    }

    func testApprovedBuiltinCallOffersNoRetry() {
        XCTAssertEqual(MacAgentActionCard.rowButtons(
            for: row(ChatAgentAction.builtinToolCallTool, status: "approved"), sessionHolds: false), [])
    }
}
