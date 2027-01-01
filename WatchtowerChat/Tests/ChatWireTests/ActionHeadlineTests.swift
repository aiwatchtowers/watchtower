@testable import ChatWire
import XCTest

/// An agent action in one line of plain words, and the short local time of a reminder (spec
/// 2026-12-06-chat-compact-action-cards goals 1, 3, 4, 6).
final class ActionHeadlineTests: XCTestCase {
    private func builtin(_ tool: String, _ input: String, status: String = "applied", error: String = "") -> ChatAgentAction {
        ChatAgentAction(id: 3, tool: BuiltinCallProposal.tool, external: true,
                        argsJSON: #"{"tool":"\#(tool)","input":\#(input),"cwd":"/Users/owner/IdeaProjects/acme"}"#,
                        status: status, error: error)
    }

    private func headline(_ action: ChatAgentAction, title: String? = nil) -> String {
        ActionHeadline.headline(for: action, proposal: BuiltinCallProposal(action: action), title: title, home: "/Users/owner")
    }

    func testHeadlines() {
        let long = "/Users/owner/IdeaProjects/acme/Sources/Features/Settings/Panels/Config.swift"
        let cases: [(String, ChatAgentAction, String)] = [
            ("Bash with its description", builtin("Bash", #"{"command":"F=/tmp/x; jq . $F","description":"Read the tool result"}"#),
             "Read the tool result"),
            ("a description over lines keeps its first", builtin("Bash", #"{"command":"ls","description":"List files\nand more"}"#),
             "List files …"),
            ("Bash without one", builtin("Bash", #"{"command":"git log --oneline -5"}"#), "Run · git log --oneline -5"),
            ("Read", builtin("Read", #"{"file_path":"Config.swift"}"#), "Read · Config.swift"),
            ("Edit with its stat", builtin("Edit", #"{"file_path":"Config.swift","old_string":"a","new_string":"b\nc\nd"}"#),
             "Edit · Config.swift (+3 −1)"),
            ("a long path is cut in the middle", builtin("Read", #"{"file_path":"\#(long)"}"#),
             "Read · ~/IdeaProjects/acme/Sources/Featur…/Config.swift"),
            ("WebFetch names the host", builtin("WebFetch", #"{"url":"https://example.com/docs/api?x=1"}"#),
             "Fetch · example.com"),
            ("Skill", builtin("Skill", #"{"skill":"weekly-report"}"#), "Skill · weekly-report"),
            ("an unknown tool with no object", builtin("TodoWrite", #"{"todos":[]}"#), "Use TodoWrite"),
            ("remind_me with a reason",
             ChatAgentAction(id: 4, tool: "remind_me", argsJSON: #"{"remind_at":"2026-12-07T10:00:00+01:00"}"#,
                             reason: "So you call the vendor back"), "So you call the vendor back"),
            ("an action with no reason keeps its title", ChatAgentAction(id: 5, tool: "create_target", argsJSON: #"{"text":"x"}"#),
             ActionToolCatalog.title(for: "create_target")),
            ("the screen's title wins over the catalog's", ChatAgentAction(id: 6, tool: "save_automation"), "Save “Digest”")
        ]
        for (name, action, expected) in cases {
            XCTAssertEqual(headline(action, title: name.hasPrefix("the screen") ? "Save “Digest”" : nil), expected, name)
        }
        XCTAssertLessThanOrEqual(headline(builtin("Read", #"{"file_path":"\#(long)"}"#)).count, "Read · ".count + 48)
    }

    func testClippedPayloadHeadline() {
        let clipped = ChatAgentAction(
            id: 7, tool: BuiltinCallProposal.tool, external: true,
            argsJSON: "{\n  \"tool\": \"Write\",\n  \"input\": {\n    \"file_path\": \"/src/acme/big.txt\",\n    \"content\": \"aaa…",
            argsStored: false, argsSHA256: "abc", argsComplete: false)
        XCTAssertEqual(ActionHeadline.headline(for: clipped, proposal: nil, home: nil), "Write · /src/acme/big.txt")
        let unreadable = ChatAgentAction(id: 8, tool: BuiltinCallProposal.tool, argsJSON: "{", argsStored: false,
                                         argsComplete: false)
        XCTAssertEqual(ActionHeadline.headline(for: unreadable, proposal: nil, home: nil), "Built-in call")
        let colons = ChatAgentAction(id: 9, tool: BuiltinCallProposal.tool, argsJSON: #"{"tool":":","input":{"#,
                                     argsStored: false, argsComplete: false)
        XCTAssertFalse(ActionHeadline.headline(for: colons, proposal: nil, home: nil).isEmpty, "a tool named ':' does not trap")
    }

    func testRemindMeWithoutReasonNamesTheTime() {
        let remind = ChatAgentAction(id: 4, tool: "remind_me", argsJSON: #"{"remind_at":"garbage"}"#)
        XCTAssertEqual(headline(remind), "\(ActionToolCatalog.title(for: "remind_me")) · garbage")
    }

    /// The goal chat's close has a title of its own, and no reason means the title is the headline.
    func testCloseSessionHasATitle() {
        XCTAssertEqual(ActionToolCatalog.title(for: "close_session"), "Close a session")
        let close = ChatAgentAction(id: 5, tool: "close_session", argsJSON: #"{"session_id":12}"#)
        XCTAssertEqual(ActionHeadline.headline(for: close, proposal: nil, home: nil), "Close a session")
    }

    /// Watchman's channel post shows its channel and its whole text, as Go's `inboxfeed.watchmanLines` does.
    func testWatchmanChannelPostShowsItsChannelAndText() {
        XCTAssertEqual(ActionToolCatalog.title(for: "watchman_channel_post"), "Post in a channel")
        let post = ChatAgentAction(id: 5, tool: "watchman_channel_post",
                                   argsJSON: #"{"channel":"target:12","text":"Use the shared helper","reason":"r"}"#)
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: post), ["In channel target:12:", "Use the shared helper"])
    }

    /// The owner's decision shows what is recorded, as Go's `inboxfeed.watchmanLines` does, and not the
    /// model's `owner_quote`: nothing has checked it against the owner's message when the card is drawn.
    func testWatchmanDecisionShowsTheDecisionOnly() {
        XCTAssertEqual(ActionToolCatalog.title(for: "watchman_decision_record"), "Record your decision")
        let decision = ChatAgentAction(id: 5, tool: "watchman_decision_record",
                                       argsJSON: #"{"decision":"Keep task 8","owner_quote":"do all, keep T8","reason":"r"}"#)
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: decision), ["Keep task 8"])
    }

    /// A criterion's tasks show as Go's `inboxfeed.watchmanLines` shows them.
    func testWatchmanCriterionTasksShowTheTasks() {
        XCTAssertEqual(ActionToolCatalog.title(for: "watchman_criterion_tasks"), "Set a criterion's tasks")
        func lines(_ ids: String) -> [String] {
            ActionSummaryLines.summaryLines(for: ChatAgentAction(
                id: 5, tool: "watchman_criterion_tasks",
                argsJSON: #"{"criterion":2,"revision":3,"target_ids":\#(ids),"reason":"r"}"#))
        }
        XCTAssertEqual(lines("[14,15]"), ["Criterion 2 waits for:", "#14, #15"])
        XCTAssertEqual(lines("[]"), ["Criterion 2 waits for no task"])
    }

    func testSettledAndFailure() {
        for status in ["applied", "rejected", "failed"] {
            XCTAssertTrue(ActionHeadline.isSettled(ChatAgentAction(id: 1, tool: "create_target", status: status)), status)
        }
        for status in ["pending", "approved", "executing", ""] {
            XCTAssertFalse(ActionHeadline.isSettled(ChatAgentAction(id: 1, tool: "create_target", status: status)), status)
        }
        func failure(_ action: ChatAgentAction) -> Bool {
            ActionHeadline.isFailure(action, proposal: BuiltinCallProposal(action: action))
        }
        XCTAssertTrue(failure(ChatAgentAction(id: 1, tool: "create_target", status: "failed", error: "db busy")))
        XCTAssertFalse(failure(ChatAgentAction(id: 1, tool: "create_target", status: "rejected")))
        XCTAssertTrue(failure(builtin("Bash", #"{"command":"ls"}"#, status: "failed", error: "exit 1")), "the call failed")
        XCTAssertTrue(failure(builtin("Bash", #"{"command":"ls"}"#, status: "failed",
                                      error: ConnectorCallProposal.sessionEndedWhileRunning)), "interrupted")
        XCTAssertFalse(failure(builtin("Bash", #"{"command":"ls"}"#, status: "failed",
                                       error: ConnectorCallProposal.sessionEndedBeforeApproval)), "expired")
        XCTAssertFalse(failure(builtin("Bash", #"{"command":"ls"}"#, status: "failed", error: ConnectorCallProposal.stopped)),
                       "stopped")
        XCTAssertFalse(failure(ChatAgentAction(id: 1, tool: "create_target", status: "failed", error: "db busy",
                                               dismissedAt: "2026-12-06T10:00:00Z")), "dismissed")
        for error in [ConnectorCallProposal.sessionEndedBeforeApproval, ConnectorCallProposal.stopped] {
            XCTAssertFalse(failure(ChatAgentAction(id: 2, tool: ConnectorCallProposal.tool, status: "failed", error: error)),
                           "a connector call that never ran: \(error)")
        }
        XCTAssertTrue(failure(ChatAgentAction(id: 2, tool: ConnectorCallProposal.tool, status: "failed", error: "HTTP 500")))
    }

    func testMiddleTruncation() {
        XCTAssertEqual(ActionHeadline.middleTruncated("abcdefghij", limit: 5), "ab…ij")
        XCTAssertEqual(ActionHeadline.middleTruncated("abc", limit: 5), "abc")
    }

    // MARK: - Dates

    private var berlin: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "Europe/Berlin") ?? .gmt
        return calendar
    }

    private let posix = Locale(identifier: "en_US_POSIX")
    private var december: Date { ISO8601DateFormatter().date(from: "2026-12-01T00:00:00Z") ?? Date() }

    func testShortDates() {
        func short(_ iso: String) -> String { ActionDates.short(iso, now: december, calendar: berlin, locale: posix) }
        XCTAssertEqual(short("2026-12-07T10:00:00+01:00"), "Mon 7 Dec 10:00", "with an offset")
        XCTAssertEqual(short("2026-12-07T09:00:00Z"), "Mon 7 Dec 10:00", "UTC, shown in the local zone")
        XCTAssertEqual(short("2026-12-07T09:00:00.250Z"), "Mon 7 Dec 10:00", "fractional seconds")
        XCTAssertEqual(short("2026-12-07T10:00"), "Mon 7 Dec 10:00", "owner-local, as Go accepts it: local time")
        XCTAssertEqual(short("2026-12-07T10:00:00"), "2026-12-07T10:00:00", "a shape Go refuses is shown raw")
        XCTAssertEqual(short("2026-12-07 10:00"), "2026-12-07 10:00", "a shape Go refuses is shown raw")
        XCTAssertEqual(short("2027-01-04T08:30:00+01:00"), "Mon 4 Jan 2027 08:30", "another year names it")
        XCTAssertEqual(short("tomorrow at ten"), "tomorrow at ten", "garbage is shown as it came")
        XCTAssertEqual(short(""), "")
        XCTAssertEqual(short("2026-12-07T10:00:00Z trailing"), "2026-12-07T10:00:00Z trailing", "trailing text: raw")
        XCTAssertEqual(short("2026-12-07T10:00junk"), "2026-12-07T10:00junk", "trailing text: raw")
        XCTAssertEqual(short("2026-02-31T10:00:00Z"), "2026-02-31T10:00:00Z", "31 February is not rolled into March")
        XCTAssertEqual(short("2026-02-31T10:00"), "2026-02-31T10:00", "31 February is not rolled into March")
        XCTAssertEqual(short("2026-12-07T25:00:00+01:00"), "2026-12-07T25:00:00+01:00", "hour 25: raw")
        XCTAssertEqual(short("2026-12-07T05:30:00-04:30"), "Mon 7 Dec 11:00", "a half-hour negative offset")
    }

    func testDisplayLinesFormatTheReminderAndSummaryLinesKeepTheRawValue() {
        let remind = ChatAgentAction(id: 4, tool: "remind_me", argsJSON: #"{"remind_at":"2026-12-07T10:00:00+01:00","note":"Call back"}"#)
        XCTAssertEqual(ActionSummaryLines.displayLines(for: remind, now: december, calendar: berlin, locale: posix),
                       ["Remind at: Mon 7 Dec 10:00", "Call back"])
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: remind), ["Remind at: 2026-12-07T10:00:00+01:00", "Call back"],
                       "the Go-pinned text stays raw")
        let other = ChatAgentAction(id: 5, tool: "create_target", argsJSON: #"{"text":"Remind at: x"}"#)
        XCTAssertEqual(ActionSummaryLines.displayLines(for: other), ActionSummaryLines.summaryLines(for: other))
    }
}
