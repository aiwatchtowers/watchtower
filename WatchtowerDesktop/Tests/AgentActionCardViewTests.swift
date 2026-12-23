@testable import ChatUI
import ChatWire
import XCTest
import GRDB
import os
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class AgentActionCardViewTests: XCTestCase {
    private func row(_ configure: (Database) throws -> Void) throws -> AgentAction {
        let queue = try TestDatabase.create()
        try queue.write(configure)
        return try queue.read { db in try AgentActionQueries.fetchByConversation(db, conversationID: 1) }[0]
    }

    func testJiraSummaryLinesAndTitle() throws {
        let args = #"{"project_key":"ABC","issue_type":"Task","summary":"Fix login","description":"body","labels":["a","b"],"reason":"r"}"#
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, argsJSON: args)
        }
        XCTAssertEqual(MacAgentActionCard.title(for: action), "Create a Jira issue")
        let lines = MacAgentActionCard.summaryLines(for: action)
        XCTAssertEqual(lines, ["Project: ABC · Task", "Summary: Fix login", "Description: body", "Labels: a, b"])
    }

    func testTargetSummaryLines() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, argsJSON: #"{"text":"Call Vasya","due":"2026-09-05T16:00","priority":"high","reason":"r"}"#)
        }
        XCTAssertEqual(MacAgentActionCard.title(for: action), "Create a target")
        XCTAssertEqual(MacAgentActionCard.summaryLines(for: action), ["Call Vasya", "Due: 2026-09-05T16:00 · Priority: high"])
    }

    /// The card names a tool with the shared human name the Inbox cheat
    /// sheet uses (`ReactionToolCatalog`), never a second vocabulary.
    func testBriefContextCardUsesTheSharedHumanName() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "brief_context", argsJSON: #"{"summary":"s"}"#)
        }
        XCTAssertEqual(MacAgentActionCard.title(for: action), "Brief me")
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertNoThrow(try view.inspect().find(text: "Brief me"))
    }

    /// dismiss_tracks renders what Go pinned at propose time: the summary,
    /// the sample titles, and how many more the preview leaves out.
    func testDismissTracksSummaryLines() throws {
        let args = #"{"filter":{"except_ids":[9]},"reason":"r","resolved_ids":[1,2,3,4,5,6,7],"#
            + #""summary":"Dismiss 7 tracks (keeping #9)","sample_titles":["One","Two","Three","Four","Five"]}"#
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "dismiss_tracks", argsJSON: args)
        }
        XCTAssertEqual(MacAgentActionCard.title(for: action), "Dismiss tracks")
        XCTAssertEqual(MacAgentActionCard.summaryLines(for: action), [
            "Dismiss 7 tracks (keeping #9)", "• One", "• Two", "• Three", "• Four", "• Five", "…and 2 more"
        ])
    }

    func testUnknownToolTitleFallsBackToTheToolID() throws {
        let action = try row { db in try TestDatabase.insertAgentAction(db, tool: "frobnicate") }
        XCTAssertEqual(MacAgentActionCard.title(for: action), "frobnicate")
    }

    func testPendingCardShowsApproveAndReject() throws {
        let action = try row { db in try TestDatabase.insertAgentAction(db) }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertNoThrow(try view.inspect().find(button: "Approve"))
        XCTAssertNoThrow(try view.inspect().find(button: "Reject"))
        XCTAssertThrowsError(try view.inspect().find(button: "Retry"))
    }

    func testFailedExternalCardShowsRetryWithDuplicateWarning() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, status: "failed", error: "boom")
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertNoThrow(try view.inspect().find(button: "Retry"))
        XCTAssertNoThrow(try view.inspect().find(text: "boom"))
        // swiftlint:disable:next trailing_closure
        XCTAssertNoThrow(try view.inspect().find(textWhere: { text, _ in text.contains("check Jira") }))
    }

    /// Backlog 2026-09-30: an approve that failed before reaching the row
    /// (SQLITE_BUSY) leaves it `pending`; the card says why and turns Approve
    /// into a Retry that re-runs the same approve.
    func testPendingCardWithGestureErrorShowsItAndRetriesApprove() throws {
        let action = try row { db in try TestDatabase.insertAgentAction(db) }
        var approved = 0
        var retried = 0
        let view = MacAgentActionCard(action: action, inFlight: false,
                                      onApprove: { approved += 1 }, onReject: {}, onRetry: { retried += 1 },
                                      gestureError: .init(verb: "approve", message: "database is locked (5) (SQLITE_BUSY)"))
        // swiftlint:disable:next trailing_closure
        XCTAssertNoThrow(try view.inspect().find(textWhere: { text, _ in text.contains("SQLITE_BUSY") }))
        XCTAssertThrowsError(try view.inspect().find(button: "Approve"))
        XCTAssertNoThrow(try view.inspect().find(button: "Reject"))
        try view.inspect().find(button: "Retry").tap()
        XCTAssertEqual(approved, 1, "a pending row's Retry re-runs approve")
        XCTAssertEqual(retried, 0, "never apply: the row was never approved")
    }

    /// A failed Reject leaves the row `pending` too, but the prominent button
    /// must stay "Approve": a "Retry" there would approve what the owner
    /// just tried to refuse.
    func testFailedRejectKeepsApproveLabel() throws {
        let action = try row { db in try TestDatabase.insertAgentAction(db) }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      gestureError: .init(verb: "reject", message: "SQLITE_BUSY"))
        XCTAssertNoThrow(try view.inspect().find(button: "Approve"))
        XCTAssertNoThrow(try view.inspect().find(button: "Reject"))
        XCTAssertThrowsError(try view.inspect().find(button: "Retry"))
        XCTAssertNoThrow(try view.inspect().find(text: "SQLITE_BUSY"))
    }

    /// A failed apply writes the message to the row's own `error` too — the
    /// CLI may wrap it (`recording failure "…": …`); the card shows it once.
    func testGestureErrorRepeatingTheRowErrorRendersOnce() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, status: "failed", error: "boom")
        }
        for message in ["boom", #"recording failure "boom": disk full"#] {
            let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                          gestureError: .init(verb: "approve", message: message))
            // swiftlint:disable:next trailing_closure
            let hits = try view.inspect().findAll(ViewType.Text.self, where: { try $0.string().contains("boom") })
            XCTAssertEqual(hits.count, 1, message)
            XCTAssertNoThrow(try view.inspect().find(button: "Retry"))
        }
    }

    /// A row decided elsewhere after the failure (the strip, another window)
    /// drops the stale red line rather than contradict its status.
    func testTerminalRowHidesAStaleGestureError() throws {
        let action = try row { db in try TestDatabase.insertAgentAction(db, status: "applied") }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      gestureError: .init(verb: "approve", message: "SQLITE_BUSY"))
        XCTAssertThrowsError(try view.inspect().find(text: "SQLITE_BUSY"))
    }

    /// A claimed row is mid-execution in another process — the card may only
    /// report it, never offer a second decision on it.
    func testExecutingCardShowsNoButtons() throws {
        let action = try row { db in try TestDatabase.insertAgentAction(db, status: "executing") }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertThrowsError(try view.inspect().find(button: "Approve"))
        XCTAssertThrowsError(try view.inspect().find(button: "Reject"))
        XCTAssertThrowsError(try view.inspect().find(button: "Retry"))
        XCTAssertNoThrow(try view.inspect().find(text: "Executing…"))
    }

    /// An approve whose CLI process died before Apply claimed the row leaves
    /// it `approved` forever; Retry is what gets it out. It never reached the
    /// tool, so it carries no duplicate warning.
    func testStrandedApprovedExternalCardOffersRetryWithoutADuplicateWarning() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, status: "approved")
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertNoThrow(try view.inspect().find(button: "Retry"))
        XCTAssertThrowsError(
            // swiftlint:disable:next trailing_closure
            try view.inspect().find(textWhere: { text, _ in text.contains("check Jira") }),
            "Apply claims the row before it runs the tool, so an approved row never reached Jira"
        )
    }

    /// The created issue's link IS the card's Open affordance — one link,
    /// shown even on a chat surface that passes no in-app navigation. Since
    /// spec 2026-09-26 §8 the label follows the generic label→key→url rule
    /// (no per-tool "Open X →" text) — `outcome`'s generic link renders it,
    /// and `links` skips a `.url` destination to avoid a duplicate.
    func testAppliedJiraCardShowsOneOpenLink() throws {
        let result = #"{"key":"ABC-7","url":"https://acme.atlassian.net/browse/ABC-7"}"#
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", status: "applied", resultJSON: result)
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        let link = try view.inspect().find(ViewType.Link.self)
        XCTAssertEqual(try link.labelView().text().string(), "ABC-7")
        XCTAssertEqual(try link.url().absoluteString, "https://acme.atlassian.net/browse/ABC-7")
        XCTAssertEqual(try view.inspect().findAll(ViewType.Link.self).count, 1)
    }

    func testAppliedIdeaCardOpenCallsBackWithItsDestination() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_idea", argsJSON: #"{"essence":"e"}"#,
                                               status: "applied", resultJSON: #"{"idea_id":42}"#)
        }
        var opened: AgentActionDestination?
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      onOpen: { opened = $0 })
        try view.inspect().find(button: "Open →").tap()
        XCTAssertEqual(opened, .idea(42))
    }

    /// Chat surfaces pass no navigation: no in-app Open button there.
    func testAppliedCardWithoutNavigationShowsNoOpenButton() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, status: "applied", resultJSON: #"{"target_id":7}"#)
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertThrowsError(try view.inspect().find(button: "Open →"))
        XCTAssertNoThrow(try view.inspect().find(text: "Task #7 created"))
    }

    func testPendingCardShowsNoOpenButton() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_idea", argsJSON: #"{"essence":"e"}"#,
                                               resultJSON: #"{"idea_id":42}"#)
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      onOpen: { _ in })
        XCTAssertThrowsError(try view.inspect().find(button: "Open →"))
    }

    func testAppliedBriefContextCardRendersTheResultSummary() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "brief_context", argsJSON: #"{"summary":"proposed"}"#,
                                               status: "applied", resultJSON: #"{"summary":"The thread agreed to ship Friday."}"#)
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      onOpen: { _ in })
        XCTAssertNoThrow(try view.inspect().find(text: "The thread agreed to ship Friday."))
        XCTAssertThrowsError(try view.inspect().find(button: "Open →"), "a brief has nothing to open")
    }

    func testReactionCardLinksItsSlackMessage() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_track", argsJSON: #"{"text":"Watch the rollout"}"#,
                                               contextType: "reaction", contextID: "2:C0ABC@1740000000.123456")
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        let link = try view.inspect().find(ViewType.Link.self)
        XCTAssertEqual(try link.labelView().text().string(), "Slack message ↗")
        XCTAssertEqual(try link.url().absoluteString, "https://slack.com/archives/C0ABC/p1740000000123456")
    }

    /// create_track's composer writes `text` (`internal/tools/tracks.go`).
    func testTrackSummaryReadsText() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_track", argsJSON: #"{"title":"stale","text":"Watch the rollout"}"#)
        }
        XCTAssertEqual(MacAgentActionCard.summaryLines(for: action), ["Watch the rollout"])
    }

    func testJiraIssueWriteSummaryLines() throws {
        func lines(_ tool: String, _ args: String) throws -> [String] {
            let action = try row { db in try TestDatabase.insertAgentAction(db, tool: tool, external: true, argsJSON: args) }
            return MacAgentActionCard.summaryLines(for: action)
        }
        XCTAssertEqual(try lines("add_jira_comment", #"{"key":"ABC-7","body":"Ship it","reason":"r"}"#),
                       ["Issue: ABC-7", "Ship it"])
        XCTAssertEqual(try lines("transition_jira_issue", #"{"key":"ABC-7","status":"Done","reason":"r"}"#),
                       ["Issue: ABC-7 → Done"])
        XCTAssertEqual(try lines("assign_jira_issue", #"{"key":"ABC-7","assignee":"me","reason":"r"}"#),
                       ["Issue: ABC-7 · Assignee: me"], "no pin → the raw string")
        // The card names the person Execute will assign (pinned at propose),
        // not the model's search words.
        let pinned = #"{"key":"ABC-7","assignee":"alex","resolved_assignee_name":"Alex Doe","#
            + #""resolved_assignee_account_id":"acc-123","reason":"r"}"#
        XCTAssertEqual(try lines("assign_jira_issue", pinned),
                       ["Issue: ABC-7 · Assignee: Alex Doe", "asked for \"alex\" · Jira account acc-123"])
        let exact = #"{"key":"ABC-7","assignee":"Alex Doe","resolved_assignee_name":"Alex Doe","reason":"r"}"#
        XCTAssertEqual(try lines("assign_jira_issue", exact), ["Issue: ABC-7 · Assignee: Alex Doe"])
        let updateArgs = #"{"key":"ABC-7","summary":"New","priority":"High","#
            + #""labels_add":["a","b"],"labels_remove":["c"],"due_date":"2026-10-01","reason":"r"}"#
        XCTAssertEqual(
            try lines("update_jira_issue", updateArgs),
            ["Issue: ABC-7", "Summary: New", "Priority: High", "Add labels: a, b", "Remove labels: c", "Due: 2026-10-01"])
    }

    func testLinearWriteSummaryLines() throws {
        func lines(_ tool: String, _ args: String) throws -> [String] {
            let action = try row { db in try TestDatabase.insertAgentAction(db, tool: tool, external: true, argsJSON: args) }
            return MacAgentActionCard.summaryLines(for: action)
        }
        XCTAssertEqual(
            try lines("create_linear_issue", #"{"team":"ENG","team_id":"t-1","title":"Fix","labels":["a","b"],"label_ids":["x"],"priority":"High"}"#),
            ["Team: ENG", "Title: Fix", "Labels: a, b", "Priority: High"])
        XCTAssertEqual(try lines("add_linear_comment", #"{"key":"ENG-7","issue_uuid":"u","body":"Ship it"}"#),
                       ["Issue: ENG-7", "Ship it"])
        XCTAssertEqual(try lines("transition_linear_issue", #"{"key":"ENG-7","state":"done","state_name":"Done","state_id":"s"}"#),
                       ["Issue: ENG-7 → Done"])
        XCTAssertEqual(try lines("transition_linear_issue", #"{"key":"ENG-7","state_type":"completed"}"#),
                       ["Issue: ENG-7 → completed"])
        XCTAssertEqual(try lines("assign_linear_issue", #"{"key":"ENG-7","assignee":"me","assignee_name":"Ada","assignee_id":"u"}"#),
                       ["Issue: ENG-7 · Assignee: Ada"])
        XCTAssertEqual(try lines("assign_linear_issue", #"{"key":"ENG-7","assignee":"me"}"#),
                       ["Issue: ENG-7 · Assignee: me"])
        XCTAssertEqual(
            try lines("update_linear_issue", #"{"key":"ENG-7","title":"New","labels_add":["a"],"label_ids":["x"],"estimate":3}"#),
            ["Issue: ENG-7", "Title: New", "Add labels: a", "Estimate: 3"])
    }

    /// Any applied row with a url renders as a link titled by `label`, then
    /// `key`, then the url itself — no per-tool code for new tools.
    func testAppliedResultWithURLRendersGenericLabelledLink() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "transition_jira_issue", external: true, status: "applied",
                                               resultJSON: #"{"key":"ABC-7","url":"https://acme.atlassian.net/browse/ABC-7","label":"ABC-7 → Done"}"#,
                                               appliedAt: "2026-09-26T10:00:00Z")
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        let link = try view.inspect().find(ViewType.Link.self)
        XCTAssertEqual(try link.labelView().text().string(), "ABC-7 → Done")
        XCTAssertEqual(try link.url(), URL(string: "https://acme.atlassian.net/browse/ABC-7"))
    }

    func testAppliedJiraIssueWithoutLabelStillShowsTheKey() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, status: "applied",
                                               resultJSON: #"{"key":"ABC-8","url":"https://acme.atlassian.net/browse/ABC-8"}"#,
                                               appliedAt: "2026-09-26T10:00:00Z")
        }
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertEqual(try view.inspect().find(ViewType.Link.self).labelView().text().string(), "ABC-8")
    }

    /// The generic url+label link reuses `AgentActionDestination.resultWebURL`'s
    /// http/https-only check (review round 1, Important 1) — a non-web scheme
    /// in `result.url` must never render as a clickable Link.
    func testAppliedResultWithNonWebSchemeRendersNoLink() throws {
        for url in ["javascript:alert(1)", "file:///etc/passwd", "data:text/html,x"] {
            let action = try row { db in
                try TestDatabase.insertAgentAction(db, tool: "transition_jira_issue", external: true, status: "applied",
                                                   resultJSON: #"{"key":"ABC-7","url":"\#(url)"}"#,
                                                   appliedAt: "2026-09-26T10:00:00Z")
            }
            let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
            XCTAssertThrowsError(try view.inspect().find(ViewType.Link.self), "\(url) must not render a Link")
        }
    }

    // MARK: - send_slack_message (#166)

    private static let slackArgs =
        ##"{"text":"build is green","reason":"r","target":{"account_id":3,"workspace":"Acme","channel_id":"C1","label":"#ops"}}"##

    func testSlackSendSummaryAndTitle() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: Self.slackArgs,
                                               status: "applied")
        }
        XCTAssertEqual(MacAgentActionCard.title(for: action), "Send to Slack")
        XCTAssertEqual(MacAgentActionCard.summaryLines(for: action), ["To: #ops in Acme", "build is green"])
    }

    /// Where the host wires edits (main chat, Inbox strip) the pending card
    /// shows the editor and "Approve & send"; elsewhere the plain card.
    func testPendingSlackSendIsEditableOnlyWhereTheHostWiresEdits() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: Self.slackArgs)
        }
        let editable = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                          onApproveEdited: { _ in })
        XCTAssertNoThrow(try editable.inspect().find(button: "Approve & send"))
        XCTAssertNoThrow(try editable.inspect().find(ApprovalTextEditor.self))
        XCTAssertNoThrow(try editable.inspect().find(button: "Reject"))

        let plain = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertNoThrow(try plain.inspect().find(button: "Approve"))
        XCTAssertThrowsError(try plain.inspect().find(ApprovalTextEditor.self))
        XCTAssertNoThrow(try plain.inspect().find(text: "build is green"))
    }

    func testFailedSlackSendForWantOfTheGrantOffersReconnect() async throws {
        let error = "slack workspace Acme has not granted Watchtower permission to send messages — sign in again to grant send"
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: Self.slackArgs,
                                               status: "failed", error: error)
        }
        // The card calls reconnect from its own task: wait for the call itself, not for a clock.
        let signal = StateSignal()
        let reconnectedIDs = OSAllocatedUnfairLock<[Int64]>(initialState: [])
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      onReconnectSlack: { id in
                                           reconnectedIDs.withLock { $0.append(id) }
                                           signal.changed()
                                           return .signedIn
                                       })
        try view.inspect().find(button: "Reconnect Slack").tap()
        await signal.until { reconnectedIDs.withLock { !$0.isEmpty } }
        XCTAssertEqual(reconnectedIDs.withLock { $0 }, [3], "reconnect called once, with the pinned account")
        XCTAssertNoThrow(try view.inspect().find(button: "Retry"))
        // swiftlint:disable:next trailing_closure
        XCTAssertNoThrow(try view.inspect().find(textWhere: { text, _ in text.contains("already reached Slack") }))
        // swiftlint:disable:next trailing_closure
        XCTAssertThrowsError(try view.inspect().find(textWhere: { text, _ in text.contains("check Jira") }))
    }

    /// Untouched text approves plainly (no edits to carry), through the
    /// editable card's own button; a card with candidates and no pick cannot
    /// approve at all. (ViewInspector cannot drive the editor's @State — see
    /// ConfigSaveBarTests — so the edited path is pinned on
    /// `SlackSendProposal.approval`.)
    func testApproveAndSendWithoutEditsIsAPlainApprove() throws {
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: Self.slackArgs)
        }
        var plain = 0
        var edited: [String] = []
        let view = MacAgentActionCard(action: action, inFlight: false, onApprove: { plain += 1 }, onReject: {}, onRetry: {},
                                      onApproveEdited: { edited.append($0) })
        try view.inspect().find(button: "Approve & send").tap()
        XCTAssertEqual(plain, 1)
        XCTAssertEqual(edited, [])

        let candidates = ##"{"text":"hi","candidates":["## +
            ##"{"account_id":1,"workspace":"A","channel_id":"C1","label":"#g"},"## +
            ##"{"account_id":2,"workspace":"B","channel_id":"C2","label":"#g"}]}"##
        let ambiguous = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: candidates)
        }
        let picker = MacAgentActionCard(action: ambiguous, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                        onApproveEdited: { _ in })
        XCTAssertTrue(try picker.inspect().find(button: "Approve & send").isDisabled(), "no workspace picked yet")
    }

    /// A Slack send still waiting for a workspace, on a Mac surface without the picker (the target chat, the automation
    /// editor: no `onApproveEdited`), says where the pick is — not "on the Mac", where the owner already is — and
    /// offers no Approve (unified chat T16 carry).
    func testSlackPickLineOnAMacSurfaceWithoutThePickerPointsToTheInbox() throws {
        let candidates = ##"{"text":"hi","candidates":["## +
            ##"{"account_id":1,"workspace":"A","channel_id":"C1","label":"#g"},"## +
            ##"{"account_id":2,"workspace":"B","channel_id":"C2","label":"#g"}]}"##
        let ambiguous = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: candidates)
        }
        let card = MacAgentActionCard(action: ambiguous, inFlight: false, onApprove: {}, onReject: {}, onRetry: {})
        XCTAssertNoThrow(try card.inspect().find(text: "Choose a workspace in Inbox › Needs approval before approving"))
        // swiftlint:disable:next trailing_closure
        XCTAssertThrowsError(try card.inspect().find(textWhere: { text, _ in text.contains("on the Mac") }))
        XCTAssertThrowsError(try card.inspect().find(button: "Approve"))
        XCTAssertThrowsError(try card.inspect().find(button: "Approve & send"))
        XCTAssertNoThrow(try card.inspect().find(button: "Reject"))
    }

    /// A DM's pinned identity is its own secondary Text, apart from the
    /// free-text label, on the To line and on each picker row (target 227).
    func testSlackDMIdentityIsShownApartFromTheLabel() throws {
        let dm = ##"{"text":"hi","target":{"account_id":1,"workspace":"Acme","user_id":"U123","label":"@Alice","##
            + ##""handle":"alice","real_name":"Alice Example"}}"##
        let action = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: dm)
        }
        let card = MacAgentActionCard(action: action, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      onApproveEdited: { _ in })
        XCTAssertNoThrow(try card.inspect().find(text: "To: @Alice (Alice Example) in Acme"))
        XCTAssertNoThrow(try card.inspect().find(text: "@alice · U123"))

        let candidates = ##"{"text":"hi","candidates":["##
            + ##"{"account_id":1,"workspace":"A","user_id":"U1","label":"@Alice","handle":"alice"},"##
            + ##"{"account_id":2,"workspace":"B","user_id":"U2","label":"@Alice","handle":"alice.b"}]}"##
        let ambiguous = try row { db in
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: candidates)
        }
        let picker = MacAgentActionCard(action: ambiguous, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                        onApproveEdited: { _ in })
        XCTAssertNoThrow(try picker.inspect().find(text: "@Alice in A"))
        XCTAssertNoThrow(try picker.inspect().find(text: "@alice · U1"))
        XCTAssertNoThrow(try picker.inspect().find(text: "@alice.b · U2"))
    }

    // MARK: - Settled elsewhere (unified chat T15)

    /// A gesture's error stays while the row is still open, and goes once the row settles (here: applied).
    func testGestureErrorHiddenOnceRowSettles() throws {
        let error = AgentActionFeed.RowError(verb: "approve", message: "the owner-confirm window timed out")
        let pending = try row { db in try TestDatabase.insertAgentAction(db) }
        let open = MacAgentActionCard(action: pending, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                      gestureError: error)
        XCTAssertNoThrow(try open.inspect().find(text: error.message))
        let applied = try row { db in try TestDatabase.insertAgentAction(db, status: "applied") }
        let settled = MacAgentActionCard(action: applied, inFlight: false, onApprove: {}, onReject: {}, onRetry: {},
                                         gestureError: error)
        XCTAssertThrowsError(try settled.inspect().find(text: error.message))
        XCTAssertThrowsError(try settled.inspect().find(button: "Retry"))
    }

    /// The owner edits a pending Slack send, then the row changes under the card — rejected elsewhere, or its args
    /// re-pinned: the edits belonged to the row as it was, so they are dropped and nothing approves them.
    func testSlackEditDroppedWhenRowSettlesElsewhere() throws {
        var answers: [ChatApprovalAnswer] = []
        var services = ChatApprovalServices(approveEdited: true)
        services.decide = { answers.append($1) }
        let shown = AgentAction(id: 5, tool: "send_slack_message", external: true, argsJSON: Self.slackArgs)
        let key = ChatUI.AgentActionCard.draftKey(shown)
        let edits = ChatUI.AgentActionCard.CardDrafts(key: key, slack: "an edit the owner made")
        func card(_ action: AgentAction) -> some View {
            ChatUI.AgentActionCard(action: action, services: services, fallbackTitle: nil, drafts: edits)
                .environment(\.chatUIStyle, DesignKitChatStyle())
        }
        // The row the edits were made on: the editor holds them and Approve & send carries them.
        XCTAssertEqual(try card(shown).inspect().find(ApprovalTextEditor.self).actualView().text, "an edit the owner made")
        try card(shown).inspect().find(button: "Approve & send").tap()
        guard case .approve(let patch?) = answers.last else { return XCTFail("the edit travels as a patch") }
        XCTAssertTrue(patch.contains("an edit the owner made"))

        // The same row with its args re-pinned: the editor shows the new text, and Approve & send is plain.
        let repinned = AgentAction(id: 5, tool: "send_slack_message", external: true,
                                   argsJSON: Self.slackArgs.replacingOccurrences(of: "build is green", with: "build is red again"))
        XCTAssertEqual(try card(repinned).inspect().find(ApprovalTextEditor.self).actualView().text, "build is red again")
        answers = []
        try card(repinned).inspect().find(button: "Approve & send").tap()
        XCTAssertEqual(answers, [.approve(patch: nil)])

        // Rejected elsewhere: no editor and no Approve & send.
        let rejected = AgentAction(id: 5, tool: "send_slack_message", external: true, argsJSON: Self.slackArgs,
                                   status: "rejected")
        XCTAssertThrowsError(try card(rejected).inspect().find(ApprovalTextEditor.self))
        XCTAssertThrowsError(try card(rejected).inspect().find(button: "Approve & send"))
    }
}
