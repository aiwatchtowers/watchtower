import XCTest
@testable import WatchtowerCore

final class ChatToolCatalogTests: XCTestCase {
    func testReadToolLabelsCarryTheirSubject() {
        XCTAssertEqual(ChatToolCatalog.label(name: "search_knowledge", args: #"{"queries":["payments rollout","платежи"]}"#),
                       "Searched knowledge: payments rollout, платежи")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_jira_issue", args: #"{"key":"PROJ-123"}"#), "Opened PROJ-123")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_messages", args: #"{"person":"anna"}"#), "Searched Slack: anna")
        XCTAssertEqual(ChatToolCatalog.label(name: "load_skill", args: #"{"name":"triage"}"#), "Loaded skill triage")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_automation_runs", args: #"{"automation":"digest"}"#), "Listed automation runs")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_automation_run", args: #"{"run_id":7}"#), "Opened a run")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_automations", args: #"{"query":"digest"}"#), "Listed automations")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_slack_channels", args: #"{"query":"acme"}"#), "Listed Slack channels")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_chat_history", args: #"{"query":"plan"}"#), "Read earlier messages: plan")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_chat_history", args: "{}"), "Read earlier messages of this chat")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_chat_artifacts", args: "{}"), "Listed this chat's artifacts")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_chat_artifact", args: #"{"key":"plan"}"#), "Opened an earlier artifact")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_automation", args: #"{"automation":"digest"}"#), "Opened a recipe")
    }

    func testEditorReadsHaveLabels() {
        let expected = [
            "list_inbox": "Listed Inbox cards", "list_emails": "Listed emails", "get_email": "Opened an email",
            "list_calendar_events": "Listed calendar events", "list_meeting_recaps": "Listed meeting recaps",
            "get_meeting_recap": "Opened a meeting recap", "list_meeting_notes": "Listed meeting notes",
            "list_day_plans": "Listed day plans", "get_day_plan": "Opened a day plan",
            "list_reminders": "Listed reminders", "list_jira_sprints": "Listed Jira sprints",
            "list_jira_releases": "Listed Jira releases", "get_confluence_page": "Opened a Confluence page"
        ]
        for (name, label) in expected { XCTAssertEqual(ChatToolCatalog.label(name: name, args: "{}"), label, name) }
        XCTAssertEqual(ChatToolCatalog.label(name: "list_emails", args: #"{"query":"invoice"}"#), "Searched email: invoice")
    }

    func testWebSearchStep() {
        XCTAssertEqual(ChatToolCatalog.label(name: "WebSearch", args: #"{"query":"swift 6 concurrency"}"#),
                       "Searched the web: swift 6 concurrency")
        XCTAssertEqual(ChatToolCatalog.label(name: "WebSearch", args: "{}"), "Searched the web")
        XCTAssertEqual(ChatToolCatalog.icon(name: "WebSearch"), "globe")
    }

    func testMissingSubjectFallsBack() {
        XCTAssertEqual(ChatToolCatalog.label(name: "get_jira_issue", args: "{}"), "Opened a Jira issue")
        XCTAssertEqual(ChatToolCatalog.label(name: "search_knowledge", args: "not json"), "Searched knowledge")
        XCTAssertEqual(ChatToolCatalog.label(name: "memory_map", args: "{}"), "Read the memory map")
    }

    func testLinearReadsHaveEntries() {
        XCTAssertEqual(ChatToolCatalog.label(name: "get_linear_issue", args: #"{"key":"ENG-12"}"#), "Opened ENG-12")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_linear_issue", args: "{}"), "Opened a Linear issue")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_linear_issues", args: #"{"team":"ENG"}"#), "Listed Linear issues: ENG")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_linear_issues", args: "{}"), "Listed Linear issues")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_linear_teams", args: "{}"), "Listed Linear teams")
        XCTAssertEqual(ChatToolCatalog.label(name: "get_linear_status_history", args: "{}"), "Read Linear status history")
        XCTAssertEqual(ChatToolCatalog.label(name: "list_linear_cycles", args: "{}"), "Listed Linear cycles")
        XCTAssertEqual(ChatToolCatalog.icon(name: "get_linear_issue"), "ticket")
    }

    func testWriteToolsReadAsProposals() {
        XCTAssertEqual(ChatToolCatalog.label(name: "create_jira_issue", args: "{}"), "Proposed: Create a Jira issue")
    }

    func testPersonalTargetSteps() {
        let expected = [
            "create_personal_targets": ("Proposing new targets", "text.badge.plus"),
            "update_personal_target": ("Proposing a target change", "square.and.pencil"),
            "delete_personal_target": ("Proposing to delete a target", "trash")
        ]
        for (name, step) in expected {
            for args in ["{}", "not json"] {
                XCTAssertEqual(ChatToolCatalog.label(name: name, args: args), step.0, "\(name) \(args)")
            }
            XCTAssertEqual(ChatToolCatalog.icon(name: name), step.1, name)
        }
    }

    func testExternalAndUnknownTools() {
        XCTAssertEqual(ChatToolCatalog.label(name: "confluence:search_pages", args: "{}"), "Used confluence: search pages")
        XCTAssertEqual(ChatToolCatalog.label(name: "brand_new_tool", args: "{}"), "Used brand new tool")
    }

    /// A long argument never becomes a long label.
    func testSubjectIsCapped() throws {
        let data = try JSONSerialization.data(withJSONObject: ["queries": [String(repeating: "x", count: 500)]])
        // Fixture data is always valid UTF-8 (just-serialized JSON).
        // swiftlint:disable:next optional_data_string_conversion
        let label = ChatToolCatalog.label(name: "search_knowledge", args: String(decoding: data, as: UTF8.self))
        XCTAssertLessThanOrEqual(label.count, 120)
        XCTAssertTrue(label.hasSuffix("…"))
    }

    func testIcons() {
        XCTAssertEqual(ChatToolCatalog.icon(name: "search_knowledge"), "magnifyingglass")
        XCTAssertEqual(ChatToolCatalog.icon(name: "get_jira_issue"), "ticket")
        XCTAssertEqual(ChatToolCatalog.icon(name: "create_target"), "hand.raised")
        XCTAssertEqual(ChatToolCatalog.icon(name: "x:y"), "puzzlepiece.extension")
        XCTAssertEqual(ChatToolCatalog.icon(name: "zzz"), "wrench.and.screwdriver")
    }
}
