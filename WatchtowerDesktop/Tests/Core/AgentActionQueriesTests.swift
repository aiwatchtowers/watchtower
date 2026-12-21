import XCTest
import GRDB
import ChatWire
@testable import WatchtowerCore
@testable import WatchtowerInterface
import WatchtowerTestSupport

final class AgentActionQueriesTests: XCTestCase {
    func testFetchByConversationOrdersAndDecodes() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "a", createdAt: "2026-09-04T10:00:01Z")
            try TestDatabase.insertAgentAction(
                db,
                tool: "create_jira_issue",
                external: true,
                argsJSON: #"{"project_key":"ABC","issue_type":"Task","summary":"Fix","reason":"r"}"#,
                conversationID: 1,
                turnID: "b",
                status: "applied",
                resultJSON: #"{"key":"ABC-7","url":"https://x/browse/ABC-7"}"#,
                createdAt: "2026-09-04T10:00:00Z",
                appliedAt: "2026-09-04T10:05:00Z"
            )
            try TestDatabase.insertAgentAction(db, conversationID: 2)
        }
        let rows = try queue.read { db in try AgentActionQueries.fetchByConversation(db, conversationID: 1) }
        XCTAssertEqual(rows.map(\.turnID), ["b", "a"], "oldest first by created_at")
        let jira = rows[0]
        XCTAssertTrue(jira.external)
        XCTAssertEqual(jira.argString("summary"), "Fix")
        XCTAssertEqual(jira.resultString("key"), "ABC-7")
        XCTAssertTrue(jira.isTerminal)
        XCTAssertFalse(jira.canRetry)
        XCTAssertTrue(rows[1].isPending)
    }

    func testFetchDecidedAfterUsesDecidedOrApplied() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertAgentAction(db, status: "rejected", decidedAt: "2026-09-04T10:00:00Z")
            try TestDatabase.insertAgentAction(db, status: "applied", decidedAt: "2026-09-04T09:00:00Z", appliedAt: "2026-09-04T10:30:00Z")
            try TestDatabase.insertAgentAction(db, status: "pending")
            try TestDatabase.insertAgentAction(db, status: "failed", appliedAt: "2026-09-04T08:00:00Z")
        }
        let rows = try queue.read { db in
            try AgentActionQueries.fetchDecidedAfter(db, conversationID: 1, after: "2026-09-04T09:30:00Z")
        }
        XCTAssertEqual(rows.map(\.status), ["rejected", "applied"])
        XCTAssertTrue(try queue.read { db in
            try AgentActionQueries.fetchDecidedAfter(db, conversationID: 1, after: "2026-09-05T00:00:00Z")
        }.isEmpty)
    }

    /// A row decided/applied in the SAME second as the floor must still be
    /// reported — the floor is a whole-second truncation of a sub-second
    /// `Date` (`AgentActionFeed.timestampString`), so a decision landing
    /// later within that same second, after the floor moment, must not be
    /// excluded forever by every subsequent (later) floor.
    func testFetchDecidedAfterIncludesASameSecondRow() throws {
        let queue = try TestDatabase.create()
        _ = try queue.write { db in
            try TestDatabase.insertAgentAction(db, status: "applied", appliedAt: "2026-09-04T10:00:00Z")
        }
        let rows = try queue.read { db in
            try AgentActionQueries.fetchDecidedAfter(db, conversationID: 1, after: "2026-09-04T10:00:00Z")
        }
        XCTAssertEqual(rows.map(\.status), ["applied"], "a same-second outcome is reported once more, not dropped forever")
    }

    func testStateFlags() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "failed", status: "failed", error: "boom")
            try TestDatabase.insertAgentAction(db, turnID: "executing", status: "executing")
            try TestDatabase.insertAgentAction(db, turnID: "approved", status: "approved")
        }
        let rows = try queue.read { db in try AgentActionQueries.fetchByConversation(db, conversationID: 1) }
        let byTurn = Dictionary(uniqueKeysWithValues: rows.map { ($0.turnID, $0) })

        let failed = try XCTUnwrap(byTurn["failed"])
        XCTAssertTrue(failed.canRetry)
        XCTAssertFalse(failed.isPending)
        XCTAssertFalse(failed.isTerminal)
        XCTAssertFalse(failed.isExecuting)
        XCTAssertEqual(failed.error, "boom")

        // `Registry.Apply` claimed this row and is running the tool right now,
        // in another process: nothing here is the owner's to decide.
        let executing = try XCTUnwrap(byTurn["executing"])
        XCTAssertTrue(executing.isExecuting)
        XCTAssertFalse(executing.canRetry)
        XCTAssertFalse(executing.isPending)
        XCTAssertFalse(executing.isTerminal)

        // Apply accepts `approved` too, so an approve whose CLI process died
        // before the claim is retriable rather than a dead end.
        let approved = try XCTUnwrap(byTurn["approved"])
        XCTAssertTrue(approved.canRetry)
        XCTAssertFalse(approved.isExecuting)
        XCTAssertFalse(approved.isTerminal)
    }

    /// STRIP-A: the strip aggregates non-terminal proposals across every
    /// conversation (not scoped to one), newest-created first — plus (spec
    /// §4.1) a bounded tail of recently applied/rejected rows so an
    /// execute-trust tool's result (e.g. `brief_context`, which auto-applies
    /// and has no non-terminal window to be caught in) still surfaces.
    func testFetchStripReturnsNonTerminalAcrossConversations() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "pending-1", status: "pending", createdAt: "2026-09-04T10:00:00Z")
            try TestDatabase.insertAgentAction(db, conversationID: 2, turnID: "approved-1", status: "approved", createdAt: "2026-09-04T11:00:00Z")
            try TestDatabase.insertAgentAction(db, conversationID: 3, turnID: "failed-1", status: "failed", createdAt: "2026-09-04T09:00:00Z")
            try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "executing-1", status: "executing", createdAt: "2026-09-04T12:00:00Z")
            // Recent terminal rows (decided_at within the window) — must appear, after the non-terminal rows.
            try TestDatabase.insertAgentAction(
                db, conversationID: 2, turnID: "applied-recent", status: "applied",
                createdAt: "2026-09-04T13:00:00Z", decidedAt: "2026-09-04T13:00:05Z", appliedAt: "2026-09-04T13:00:05Z"
            )
            try TestDatabase.insertAgentAction(
                db, conversationID: 3, turnID: "rejected-recent", status: "rejected",
                createdAt: "2026-09-04T14:00:00Z", decidedAt: "2026-09-04T14:00:05Z"
            )
            // Old terminal rows (decided_at before the window) — must be excluded.
            try TestDatabase.insertAgentAction(
                db, conversationID: 2, turnID: "applied-old", status: "applied",
                createdAt: "2026-09-03T13:00:00Z", decidedAt: "2026-09-03T13:00:05Z", appliedAt: "2026-09-03T13:00:05Z"
            )
            try TestDatabase.insertAgentAction(
                db, conversationID: 3, turnID: "rejected-old", status: "rejected",
                createdAt: "2026-09-03T14:00:00Z", decidedAt: "2026-09-03T14:00:05Z"
            )
        }
        let rows = try queue.read { db in
            try AgentActionQueries.fetchStrip(db, terminalSince: "2026-09-04T00:00:00Z")
        }
        XCTAssertEqual(
            rows.map(\.turnID),
            ["executing-1", "approved-1", "pending-1", "failed-1", "rejected-recent", "applied-recent"],
            "newest created_at first within each group; non-terminal rows before the recent-terminal tail; old terminal rows dropped"
        )
    }

    /// The Inbox badge counts what waits on the owner: pending + failed
    /// (retriable); in-flight and terminal rows are not decisions.
    func testAwaitingOwnerCountCountsPendingAndFailedOnly() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(db, turnID: "t1", status: "pending")
            _ = try TestDatabase.insertAgentAction(db, turnID: "t2", status: "failed")
            _ = try TestDatabase.insertAgentAction(db, turnID: "t3", status: "approved")
            _ = try TestDatabase.insertAgentAction(db, turnID: "t4", status: "executing")
            _ = try TestDatabase.insertAgentAction(db, turnID: "t5", status: "applied")
            _ = try TestDatabase.insertAgentAction(db, turnID: "t6", status: "rejected")
        }
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 2)
    }

    /// A failed row the owner dismissed no longer waits, whatever its tool (Go `db.AwaitingOwnerClause`;
    /// owner-approved 2026-11-30, ask #1971): off the badge and Home's Waiting on you, and in the strip's terminal
    /// tail by `dismissed_at` like a dismissed connector call. An undismissed failed row still waits.
    func testDismissedFailedRowNoLongerWaits() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            let route = try TestDatabase.insertAgentAction(
                db, tool: "propose_inbox_route", turnID: "route-dismissed", status: "failed",
                createdAt: "2026-11-30T09:00:00Z"
            )
            try db.execute(sql: "UPDATE agent_actions SET dismissed_at = '2026-11-30T09:05:00Z' WHERE id = ?",
                           arguments: [route])
            _ = try TestDatabase.insertAgentAction(
                db, tool: "propose_inbox_route", turnID: "route-failed", status: "failed",
                createdAt: "2026-11-30T08:00:00Z"
            )
        }
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 1)
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwner($0, limit: 10) }.map(\.turnID), ["route-failed"])
        let strip = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-11-30T00:00:00Z") }
        XCTAssertEqual(strip.map(\.turnID), ["route-failed", "route-dismissed"], "the dismissed row sorts into the tail")
        let old = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-11-30T10:00:00Z") }
        XCTAssertEqual(old.map(\.turnID), ["route-failed"], "dismissed before the window: gone from the strip")
    }

    /// STRIP-01: a project's direct-apply MCP audit rows (applied, or failed)
    /// are not owner decisions — neither the strip nor the badge shows them.
    func testStripAndBadgeExcludeProjectRows() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(
                db, contextType: "project", contextID: "7", turnID: "project-applied", status: "applied",
                createdAt: "2026-09-04T13:00:00Z", decidedAt: "2026-09-04T13:00:05Z", appliedAt: "2026-09-04T13:00:05Z"
            )
            _ = try TestDatabase.insertAgentAction(
                db, contextType: "project", contextID: "7", turnID: "project-failed", status: "failed",
                createdAt: "2026-09-04T13:01:00Z"
            )
            _ = try TestDatabase.insertAgentAction(db, turnID: "normal-pending", status: "pending")
        }
        let rows = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-09-04T00:00:00Z") }
        XCTAssertEqual(rows.map(\.turnID), ["normal-pending"])
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 1)
    }

    /// The Inbox's one-press tool (`apply_track_action`, proposed and approved
    /// by the same press) leaves no decision: neither strip nor badge.
    func testStripAndBadgeLeaveOutInboxPressRows() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(
                db, tool: "apply_track_action", surface: "inbox", turnID: "inbox-applied", status: "applied",
                createdAt: "2026-09-04T13:00:00Z", decidedAt: "2026-09-04T13:00:05Z", appliedAt: "2026-09-04T13:00:05Z"
            )
            _ = try TestDatabase.insertAgentAction(
                db, tool: "apply_track_action", surface: "inbox", turnID: "inbox-failed", status: "failed",
                createdAt: "2026-09-04T13:01:00Z"
            )
            _ = try TestDatabase.insertAgentAction(db, turnID: "normal-pending", status: "pending")
        }
        let rows = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-09-04T00:00:00Z") }
        XCTAssertEqual(rows.map(\.turnID), ["normal-pending"])
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 1)
    }

    /// STRIP-01 narrowing (ask #451): a Reply from an Inbox row is proposed on
    /// the `inbox` surface without `--approve` and waits for the owner's
    /// Approve — it shows on the strip and counts in the badge.
    func testStripShowsInboxReplyProposals() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            for (tool, turn, created) in [
                ("send_slack_message", "reply-slack", "2026-09-04T13:02:00Z"),
                ("add_jira_comment", "reply-jira", "2026-09-04T13:01:00Z"),
                ("add_linear_comment", "reply-linear", "2026-09-04T13:00:00Z")
            ] {
                _ = try TestDatabase.insertAgentAction(
                    db, tool: tool, external: true, surface: "inbox", conversationID: 0,
                    contextType: "inbox_item", contextID: "5", turnID: turn, status: "pending", createdAt: created
                )
            }
            _ = try TestDatabase.insertAgentAction(
                db, tool: "apply_track_action", surface: "inbox", turnID: "press", status: "failed",
                createdAt: "2026-09-04T13:03:00Z"
            )
        }
        let rows = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-09-04T00:00:00Z") }
        XCTAssertEqual(rows.map(\.turnID), ["reply-slack", "reply-jira", "reply-linear"])
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 3)
    }

    /// STRIP-01 narrowing: an Inbox card's target button proposes
    /// `create_target` on the `inbox` surface and waits for the owner's
    /// Approve (A Task 15) — strip and badge show it.
    func testStripShowsInboxTargetButtonProposals() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(
                db, tool: "create_target", surface: "inbox", conversationID: 0, turnID: "target-pending",
                status: "pending", createdAt: "2026-09-04T13:01:00Z"
            )
            _ = try TestDatabase.insertAgentAction(
                db, tool: "create_target", surface: "inbox", conversationID: 0, turnID: "target-failed",
                status: "failed", createdAt: "2026-09-04T13:00:00Z"
            )
        }
        let rows = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-09-04T00:00:00Z") }
        XCTAssertEqual(rows.map(\.turnID), ["target-pending", "target-failed"])
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 2)
    }

    /// #166: a Slack send proposed from a workbench terminal is External and
    /// only ever pending/failed for the owner — it shows on the strip and the
    /// badge, while the project's direct-apply audit rows stay hidden.
    func testStripShowsAProjectTerminalsExternalProposal() throws {
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(
                db, contextType: "project", contextID: "7", turnID: "project-applied", status: "applied",
                createdAt: "2026-09-04T13:00:00Z", decidedAt: "2026-09-04T13:00:05Z", appliedAt: "2026-09-04T13:00:05Z"
            )
            _ = try TestDatabase.insertAgentAction(
                db, tool: "send_slack_message", external: true, surface: "project", conversationID: 0,
                contextType: "project", contextID: "7", turnID: "slack-pending", status: "pending",
                createdAt: "2026-09-04T13:02:00Z"
            )
            _ = try TestDatabase.insertAgentAction(
                db, tool: "send_slack_message", external: true, surface: "project", conversationID: 0,
                contextType: "project", contextID: "7", turnID: "slack-failed", status: "failed",
                createdAt: "2026-09-04T13:01:00Z"
            )
        }
        let rows = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2026-09-04T00:00:00Z") }
        XCTAssertEqual(rows.map(\.turnID), ["slack-pending", "slack-failed"])
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 2)
    }

    /// A failed session-applied connector call is settled by the names the
    /// cards read (`ConnectorCallProposal`'s set and its stored floor, harness
    /// modules Task 10): an ordinary failure of one waits on nobody, an
    /// unknown outcome waits until dismissed, and a failed row of another
    /// tool still waits. A name other than the stored floor, kept after a
    /// registry replace, is covered by
    /// `testSettledClauseAndCardAgreeAfterAReplaceDropsAName`.
    func testSettledConnectorCallKeysOnTheCardsNames() throws {
        let names = (ConnectorCallProposal.connectorCallToolNames() ?? []).union([ConnectorCallProposal.tool])
        let tool = try XCTUnwrap(names.min())
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(db, tool: tool, turnID: "call-failed", status: "failed",
                                                   error: "the connector refused")
            _ = try TestDatabase.insertAgentAction(db, tool: tool, turnID: "call-unknown", status: "failed",
                                                   error: ConnectorCallProposal.sessionEndedWhileRunning)
            _ = try TestDatabase.insertAgentAction(db, tool: "other_call", turnID: "other-failed", status: "failed")
        }
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwner($0, limit: 10) }.map(\.turnID).sorted(),
                       ["call-unknown", "other-failed"])
    }

    /// The badge's settled clause reads the names the cards read
    /// (`ConnectorCallProposal.connectorCallToolNames`, which only grows): a
    /// registry replace that drops a connector-call name leaves a stored row
    /// of it settled for both, never a card with no Retry that the badge
    /// still counts.
    @MainActor
    func testSettledClauseAndCardAgreeAfterAReplaceDropsAName() throws {
        let saved = AgentRegistry.shared.snapshot
        let inboxNames = InboxListEntry.connectorCallToolNames()
        let chatNames = ConnectorCallProposal.connectorCallToolNames()
        defer {
            AgentRegistry.shared.replace(saved)
            InboxListEntry.resetConnectorCallToolNames()
            ConnectorCallProposal.resetConnectorCallToolNames()
            if let inboxNames { InboxListEntry.setConnectorCallToolNames(inboxNames) }
            if let chatNames { ConnectorCallProposal.setConnectorCallToolNames(chatNames) }
        }
        var grown = saved
        let index = try XCTUnwrap(grown.rows.firstIndex { !$0.toolClasses.isEmpty })
        grown.rows[index].toolClasses["other_connector_call"] = ConnectorCallProposal.connectorCallClass
        AgentRegistry.shared.replace(grown)
        AgentRegistryLoader.setConnectorCallToolNames(AgentRegistry.shared.connectorCallToolNames)
        AgentRegistry.shared.replace(saved)
        XCTAssertFalse(AgentRegistry.shared.connectorCallToolNames.contains("other_connector_call"))

        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(db, tool: "other_connector_call", turnID: "call-failed",
                                                   status: "failed", error: "the connector refused")
        }
        let card = try XCTUnwrap(try dbq.read { try AgentAction.fetchOne($0, sql: "SELECT * FROM agent_actions") })
        XCTAssertTrue(card.isSessionApplied, "the card still knows the stored name")
        XCTAssertFalse(card.canRetry)
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwner($0, limit: 10) }.map(\.turnID), [],
                       "the badge agrees: a settled call waits on nobody")
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 0)
    }

    /// A name with a quote can't break the clause; no names is a false
    /// predicate, never `IN (NULL)` (whose three-valued NOT hides every row).
    func testSettledClauseQuotesNames() {
        XCTAssertEqual(AgentActionQueries.toolIn(["a'b", "c"]), "tool IN ('a''b','c')")
        XCTAssertEqual(AgentActionQueries.toolIn([]), "0")
    }

    /// Go's stored floor (`db.ConnectorCallTools`): with no connector-call
    /// name in the registry, a failed row of another tool still waits on the
    /// owner, and a failed row under the stored connector-call name is still
    /// settled.
    @MainActor
    func testSettledConnectorCallKeepsTheStoredFloorWithAnEmptyRegistry() throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.init(rows: [], defaultAgent: ""))
        XCTAssertTrue(AgentRegistry.shared.connectorCallToolNames.isEmpty)
        let dbq = try TestDatabase.create()
        try dbq.write { db in
            _ = try TestDatabase.insertAgentAction(db, tool: SlackSendProposal.tool, turnID: "slack-failed",
                                                   status: "failed", error: "channel_not_found")
            _ = try TestDatabase.insertAgentAction(db, tool: ConnectorCallProposal.tool, turnID: "call-failed",
                                                   status: "failed", error: "the connector refused")
        }
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwner($0, limit: 10) }.map(\.turnID),
                       ["slack-failed"])
        XCTAssertEqual(try dbq.read { try AgentActionQueries.awaitingOwnerCount($0) }, 1)
        let strip = try dbq.read { try AgentActionQueries.fetchStrip($0, terminalSince: "2999-01-01T00:00:00Z") }
        XCTAssertEqual(strip.map(\.turnID), ["slack-failed"])
    }
}
