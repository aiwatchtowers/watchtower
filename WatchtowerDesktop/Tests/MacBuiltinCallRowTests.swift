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

    /// Board #1237: a failed row that waits on a Retry also offers Reject, which closes it; an approved row (Retry
    /// only), a no-retry tool's failure (Dismiss), a session call's and a settled failure offer no Reject.
    func testFailedRowOffersRejectBesideRetry() {
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: row("create_jira_issue", status: "failed"), sessionHolds: false),
                       [.retry, .reject])
        XCTAssertEqual(MacAgentActionCard.rowButtons(
            for: row("create_jira_issue", status: "failed"), sessionHolds: false, offersRetry: false), [.reject])
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: row("create_jira_issue", status: "approved"), sessionHolds: false),
                       [.retry])
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: row("propose_inbox_route", status: "failed"), sessionHolds: false),
                       [.dismiss])
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: row(ConnectorCallProposal.tool, status: "failed"),
                                                     sessionHolds: false), [])
        let settled = AgentAction(id: 8, tool: "send_slack_message", argsJSON: "{}", status: "failed",
                                  dismissedAt: "2026-12-08T09:00:00Z")
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: settled, sessionHolds: false), [])
    }

    func testApprovedBuiltinCallOffersNoRetry() {
        XCTAssertEqual(MacAgentActionCard.rowButtons(
            for: row(ChatAgentAction.builtinToolCallTool, status: "approved"), sessionHolds: false), [])
    }
}

/// A Watchman proposal is approved word for word, and the Inbox row cuts its summary to two lines: Approve stays on the
/// native card that Edit… opens, which shows the stored text whole.
@MainActor
final class MacWatchmanRowTests: XCTestCase {
    func testPendingRowOpensTheCardInsteadOfApproving() {
        for tool in ChatAgentAction.watchmanTools {
            let row = AgentAction(id: 8, tool: tool, external: true, argsJSON: #"{"text":"Run the tests"}"#, status: "pending")
            XCTAssertEqual(MacAgentActionCard.rowButtons(for: row, sessionHolds: false), [.reject, .edit], tool)
            XCTAssertEqual(ChatUI.AgentActionCard.pendingApproval(for: row, editsSlack: true), .plain, tool)
        }
    }

    func testPendingArtifactEditRowOpensTheCardInsteadOfApproving() {
        let row = AgentAction(id: 8, tool: "artifact_edit", argsJSON: #"{"old_text":"June 5"}"#, status: "pending")
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: row, sessionHolds: false), [.reject, .edit])
        XCTAssertEqual(ChatUI.AgentActionCard.pendingApproval(for: row, editsSlack: true), .plain)
    }
}

/// A chat's workbench-tool proposal pins `workbench_id` in its args (#2595 Task 2): the Mac Inbox row and card name the
/// workbench, not the raw id (carryover 6); "#<id>" when the workbench is gone.
@MainActor
final class MacWorkbenchNameRowTests: XCTestCase {
    private let comment = AgentAction(id: 9, tool: "add_comment", argsJSON: #"{"workbench_id":3,"body":"Looks good"}"#)

    func testRowNamesTheWorkbench() {
        let names: [Int64: String] = [3: "acme"]
        XCTAssertTrue(MacAgentActionCard.rowSummary(for: comment) { names[$0] }.hasPrefix("Workbench: acme · "))
        XCTAssertTrue(MacAgentActionCard.rowSummary(for: comment) { _ in nil }.hasPrefix("Workbench: #3 · "))
    }

    /// The Inbox row shows a reminder's time as a short local date, never the raw ISO value (spec 2026-12-06 goal 4).
    func testReminderRowShowsTheShortDate() {
        let remind = AgentAction(id: 11, tool: "remind_me", argsJSON: #"{"remind_at":"2026-12-07T10:00:00+01:00","note":"Call back"}"#)
        let summary = MacAgentActionCard.rowSummary(for: remind)
        XCTAssertTrue(summary.hasPrefix("Remind at: "), summary)
        XCTAssertFalse(summary.contains("2026-12-07T"), summary)
        XCTAssertTrue(summary.hasSuffix(" · Call back"), summary)
    }

    func testOtherArgsAreUnchanged() {
        let plain = AgentAction(id: 10, tool: "add_comment", argsJSON: #"{"body":"Looks good"}"#)
        XCTAssertFalse(MacAgentActionCard.rowSummary(for: plain) { _ in "acme" }.contains("Workbench"))
    }
}
