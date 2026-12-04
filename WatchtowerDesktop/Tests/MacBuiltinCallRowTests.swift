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

    func testApprovedBuiltinCallOffersNoRetry() {
        XCTAssertEqual(MacAgentActionCard.rowButtons(
            for: row(ChatAgentAction.builtinToolCallTool, status: "approved"), sessionHolds: false), [])
    }
}
