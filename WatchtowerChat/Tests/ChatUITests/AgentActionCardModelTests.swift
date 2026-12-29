import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The shared approval card's rules (unified chat T15, ask #1409), pure: what the card draws and offers on each device
/// for the state and the capabilities the screen injects.
final class AgentActionCardModelTests: XCTestCase {
    private static let slackArgs = ##"{"text":"hi","target":{"account_id":3,"workspace":"acme","channel_id":"C1","label":"#general"}}"##
    private static let connectorArgs = #"{"server":"Linear","tool":"create_issue","input":{"title":"x"}}"#

    private func payload(
        tool: String,
        args: String,
        status: String = "pending",
        sha: String = "abc",
        complete: Bool = true,
        turn: String = "t1"
    ) -> ChatApprovalPayload {
        ChatApprovalPayload(id: 9, tool: tool, title: "", argsDisplay: args, argsSHA256: sha, status: status,
                            turnID: turn, argsComplete: complete)
    }

    private func action(
        tool: String = "create_target",
        args: String = #"{"text":"Call"}"#,
        status: String = "pending",
        complete: Bool = true,
        error: String = ""
    ) -> ChatAgentAction {
        ChatAgentAction(id: 9, tool: tool, external: true, argsJSON: args, argsComplete: complete, turnID: "t1",
                        status: status, error: error)
    }

    // MARK: - The phone's states (P1–P5)

    /// Offline (or an answer on its way): the buttons stay, off, and the card's body does not change.
    func testApprovalOfflineDisablesButtonsKeepsCard() {
        let offline = ChatApprovalState(showsButtons: true, canAnswer: false, line: "Offline")
        XCTAssertEqual(AgentActionCard.availability(offline), .disabled)
        XCTAssertEqual(AgentActionCard.availability(nil), .live)
        XCTAssertEqual(AgentActionCard.availability(ChatApprovalState(showsButtons: false, canAnswer: false, line: "x")),
                       .hidden)
        XCTAssertEqual(AgentActionCard.availability(ChatApprovalState(showsButtons: true, canAnswer: true, line: nil,
                                                                      inFlight: true)), .disabled)
        let card = ChatAgentAction(payload: payload(tool: "create_target", args: #"{"text":"Call"}"#))
        XCTAssertEqual(AgentActionCard.summaryLines(for: card), ["Call"], "the body is the same online or off")
        XCTAssertEqual(AgentActionCard.pendingApproval(for: card, editsSlack: false), .plain)
    }

    /// Args that reached the phone clipped: no Slack editor, no Confluence diff, no Edit Input — the "too long" line
    /// instead — and Approve still pins the payload's digest.
    func testClippedArgsHideEditorsAndDiff() {
        let editing = ChatApprovalServices(approveEdited: true)
        let clippedSlack = ChatAgentAction(payload: payload(tool: SlackSendProposal.tool, args: "{\"text\":\"hi", complete: false))
        XCTAssertFalse(AgentActionCard.editsSlack(clippedSlack, services: editing))
        XCTAssertEqual(AgentActionCard.summaryLines(for: clippedSlack), [SlackSendProposal.clippedNote])
        // Whole args marked incomplete parse, but are still not edited.
        let incomplete = ChatAgentAction(payload: payload(tool: SlackSendProposal.tool, args: Self.slackArgs, complete: false))
        XCTAssertFalse(AgentActionCard.editsSlack(incomplete, services: editing))
        XCTAssertNil(AgentActionCard.confluenceEdit(for: ChatAgentAction(payload: payload(
            tool: ConfluenceEdit.tool, args: #"{"title":"T","changes":[{"before":"a","after":"b"}]}"#, complete: false))))
        let connector = ChatAgentAction(payload: payload(tool: ConnectorCallProposal.tool, args: "{\"server\":", complete: false))
        XCTAssertFalse(AgentActionCard.connectorEditable(connector, services: editing, sessionHolds: true))
        XCTAssertEqual(connector.approveDigest, "abc", "Approve pins the digest Go stored")
        let whole = ChatAgentAction(payload: payload(tool: SlackSendProposal.tool, args: Self.slackArgs))
        XCTAssertTrue(AgentActionCard.editsSlack(whole, services: editing))
    }

    /// A payload with no digest offers no Approve: its args are display text, which is never hashed (AGENT-07). The
    /// press itself is pinned on the Mac (`ChatUIMacRowTests.testApproveCarriesTheShownSnapshot`).
    func testUndigestedPayloadOffersNoApprove() {
        let undigested = ChatAgentAction(payload: payload(tool: "create_target", args: #"{"text":"Call"}"#, sha: ""))
        XCTAssertNil(undigested.approveDigest)
        XCTAssertEqual(AgentActionCard.pendingApproval(for: undigested, editsSlack: false), .none)
        let digested = ChatAgentAction(payload: payload(tool: "create_target", args: #"{"text":"Call"}"#, sha: "d1g"))
        XCTAssertEqual(digested.approveDigest, "d1g")
        XCTAssertEqual(AgentActionCard.pendingApproval(for: digested, editsSlack: false), .plain)
    }

    /// A capability the screen does not inject hides its control, on a row that would offer each (ask #1411).
    func testNilCapabilityHidesItsControl() {
        let none = ChatApprovalServices()
        let slack = action(tool: SlackSendProposal.tool, args: Self.slackArgs)
        XCTAssertFalse(AgentActionCard.editsSlack(slack, services: none))
        let failed = action(status: "failed")
        XCTAssertEqual(AgentActionCard.settledOffer(for: failed), .retry)
        XCTAssertEqual(AgentActionCard.shownSettledOffer(for: failed, services: none, offersRetry: true), .none)
        let unknown = action(tool: ConnectorCallProposal.tool, args: Self.connectorArgs, status: "failed",
                             error: ConnectorCallProposal.sessionEndedWhileRunning)
        XCTAssertEqual(AgentActionCard.settledOffer(for: unknown), .dismiss)
        XCTAssertEqual(AgentActionCard.shownSettledOffer(for: unknown, services: none, offersRetry: true), .none)
        let scope = action(tool: SlackSendProposal.tool, args: Self.slackArgs, status: "failed",
                           error: "not granted — " + SlackSendProposal.scopeHint)
        XCTAssertEqual(SlackSendProposal.reconnectAccountID(scope), 3)
        XCTAssertNil(AgentActionCard.reconnectAccount(scope, services: none))
        let connector = action(tool: ConnectorCallProposal.tool, args: Self.connectorArgs)
        XCTAssertFalse(AgentActionCard.connectorEditable(connector, services: none, sessionHolds: true))

        let all = ChatApprovalServices(approveEdited: true, retry: { _ in }, dismiss: { _ in },
                                       reconnectSlack: { _ in .signedIn })
        XCTAssertTrue(AgentActionCard.editsSlack(slack, services: all))
        XCTAssertEqual(AgentActionCard.shownSettledOffer(for: failed, services: all, offersRetry: true), .retry)
        XCTAssertEqual(AgentActionCard.shownSettledOffer(for: failed, services: all, offersRetry: false), .none)
        XCTAssertEqual(AgentActionCard.shownSettledOffer(for: unknown, services: all, offersRetry: true), .dismiss)
        XCTAssertEqual(AgentActionCard.reconnectAccount(scope, services: all), 3)
        XCTAssertTrue(AgentActionCard.connectorEditable(connector, services: all, sessionHolds: true))
    }

    /// The card a running turn waits on is outlined; a settled one, another turn's, or no running turn is not.
    func testAwaitedOutlineFollowsRunningTurn() {
        let pending = action()
        XCTAssertTrue(AgentActionCard.isAwaited(pending, runningTurnID: "t1"))
        XCTAssertFalse(AgentActionCard.isAwaited(pending, runningTurnID: "t2"))
        XCTAssertFalse(AgentActionCard.isAwaited(pending, runningTurnID: nil))
        XCTAssertFalse(AgentActionCard.isAwaited(action(status: "applied"), runningTurnID: "t1"))
    }

    /// **Approve all** covers two or more pending cards of one turn, never a session call's.
    func testApproveAllNeedsTwoBulkApprovableCards() {
        XCTAssertNil(ApproveAllRow.turn(of: [action()]))
        XCTAssertEqual(ApproveAllRow.turn(of: [action(), action(tool: "create_jira_issue")]), "t1")
        XCTAssertNil(ApproveAllRow.turn(of: [action(), action(tool: ConnectorCallProposal.tool, args: Self.connectorArgs)]))
        XCTAssertNil(ApproveAllRow.turn(of: [action(), action(tool: ChatAgentAction.builtinToolCallTool)]),
                     "a chat's built-in call is approved on its own card (#2595)")
        XCTAssertNil(ApproveAllRow.turn(of: [action(), action(status: "applied")]))
        XCTAssertNil(ApproveAllRow.turn(of: [action(), action(tool: SlackSendProposal.tool)]),
                     "a Slack send is approved on its own card, with the owner's edits")
        for tool in ChatAgentAction.wholeTextTools {
            XCTAssertNil(ApproveAllRow.turn(of: [action(), action(tool: tool)]), "\(tool) is approved as its card shows it")
            XCTAssertEqual(ApproveAllRow.turn(of: [action(), action(tool: tool), action(tool: "create_jira_issue")]), "t1")
        }
    }

    // MARK: - Moved from the part's own parsers (ChatPartRegistryTests)

    func testSlackApprovalReadsRecipientAndText() throws {
        let card = ChatAgentAction(payload: payload(
            tool: "send_slack_message", args: ##"{"target": {"label": "#general", "workspace": "acme"}, "text": "hi"}"##
        ))
        let slack = try XCTUnwrap(SlackSendProposal(action: card))
        XCTAssertEqual(slack.target?.label, "#general")
        XCTAssertEqual(slack.target?.workspace, "acme")
        XCTAssertEqual(slack.text, "hi")
        XCTAssertNil(ConnectorCallProposal(action: card))
    }

    /// No recipient: the card asks for a workspace in the app's own words (`ChatHostText`), never "the Mac" itself.
    func testSlackApprovalWithoutRecipientLeavesTheLineToTheApp() throws {
        let card = ChatAgentAction(payload: payload(tool: "send_slack_message", args: ##"{"text": "hi"}"##))
        XCTAssertEqual(AgentActionCard.slackChooseLine(card, editsSlack: false, hostText: .plain),
                       ChatHostText.plain.chooseSlackWorkspace)
        XCTAssertEqual(ChatHostText.plain.chooseSlackWorkspace, "Choose a workspace on your tower before approving")
        XCTAssertEqual(ChatHostText.plain.artifactCut, "This artifact is cut here; the whole text is on your tower.")
    }

    /// A Slack send that still needs a workspace pick, on a screen that cannot pick (the phone): the host's line and
    /// no Approve, as the Mac's Inbox row. With the editor (the Mac chat) Approve & send waits for the pick instead.
    func testSlackWithoutPickOffersNoApproveWhereNothingCanPick() {
        let candidates = ##"{"text":"hi","candidates":[{"account_id":1,"workspace":"A","label":"#g"},"##
            + ##"{"account_id":2,"workspace":"B","label":"#g"}]}"##
        let card = ChatAgentAction(payload: payload(tool: SlackSendProposal.tool, args: candidates))
        XCTAssertEqual(AgentActionCard.slackChooseLine(card, editsSlack: false, hostText: .plain),
                       "Choose a workspace on your tower before approving")
        XCTAssertEqual(AgentActionCard.pendingApproval(for: card, editsSlack: false), .none)
        XCTAssertNil(AgentActionCard.slackChooseLine(card, editsSlack: true, hostText: .plain))
        guard case .slack = AgentActionCard.pendingApproval(for: card, editsSlack: true) else {
            return XCTFail("the editor's card approves once a workspace is picked")
        }
        let pinned = ChatAgentAction(payload: payload(tool: SlackSendProposal.tool, args: Self.slackArgs))
        XCTAssertNil(AgentActionCard.slackChooseLine(pinned, editsSlack: false, hostText: .plain))
        XCTAssertEqual(AgentActionCard.pendingApproval(for: pinned, editsSlack: false), .plain)
    }

    /// A payload-drawn card of a tool the catalog does not know keeps the engine's title; a known tool, the catalog's.
    func testUnknownToolKeepsTheEnginesTitle() {
        let unknown = ChatAgentAction(payload: payload(tool: "frobnicate", args: "{}"))
        XCTAssertEqual(AgentActionCard.cardTitle(for: unknown, fallback: "Frobnicate the build"), "Frobnicate the build")
        XCTAssertEqual(AgentActionCard.cardTitle(for: unknown, fallback: ""), "frobnicate")
        let known = ChatAgentAction(payload: payload(tool: "create_target", args: "{}"))
        XCTAssertEqual(AgentActionCard.cardTitle(for: known, fallback: "Engine words"), "Create a target")
        let row = ChatAgentAction(id: 1, tool: "frobnicate", argsJSON: "{}")
        XCTAssertEqual(AgentActionCard.cardTitle(for: row, fallback: "Engine words"), "frobnicate", "the Mac's rows as before")
    }

    /// The header's tone: orange (waiting) only while the action waits for the owner (P5).
    func testHeaderWaitsOnlyWhilePending() {
        XCTAssertEqual(AgentActionCard.headerKind("pending"), .waiting)
        XCTAssertEqual(AgentActionCard.headerKind("applied"), .done)
        XCTAssertEqual(AgentActionCard.headerKind("failed"), .failed)
        XCTAssertEqual(AgentActionCard.headerKind("rejected"), .neutral)
        XCTAssertEqual(AgentActionCard.statusLabel(for: action(), sessionHolds: false), "Awaiting your approval")
    }

    /// The card of a line to an agent says what became of the line (#3950), in the card and in the "Worked" row; every
    /// other card, with the field or without it, shows its status word.
    func testLineToAnAgentShowsItsState() {
        func labels(_ tool: String, _ status: String, _ state: String) -> [String] {
            let card = ChatAgentAction(id: 7, tool: tool, argsJSON: "{}", surface: "watchman", status: status, stateText: state)
            return [AgentActionCard.statusLabel(for: card, sessionHolds: false),
                    ActionRow.status(for: card, proposal: nil, sessionHolds: false)]
        }
        for state in ["waiting: the agent is busy", "delivered 12:31", "not delivered: the session is closed"] {
            XCTAssertEqual(labels("watchman_agent_line", "applied", state), [state, state])
            XCTAssertEqual(labels("create_target", "applied", state), ["Done", "Done"])
        }
        XCTAssertEqual(labels("watchman_agent_line", "applied", ""), ["Done", "Done"], "its row is gone, or an older engine")
        XCTAssertEqual(labels("watchman_agent_line", "rejected", "waiting"), ["Rejected", "Rejected"])
        XCTAssertEqual(labels("create_target", "applied", ""), ["Done", "Done"])
    }

    /// The icon follows the line: an arrow while it waits, never the green check of "Done"; it waits for the agent, so
    /// not in the tone of the owner's turn.
    func testLineToAnAgentIconFollowsItsState() {
        let cases: [(ChatAgentAction.LineKind, ChatApprovalHeader.Kind, String)] = [
            (.waiting, .neutral, "arrow.right"), (.done, .done, "checkmark.circle"), (.failed, .failed, "xmark.octagon")
        ]
        let card = ChatAgentAction(id: 7, tool: "watchman_agent_line", argsJSON: "{}", status: "applied")
        for (line, kind, icon) in cases {
            let shown = card.withLine(text: "state", kind: line)
            XCTAssertEqual(AgentActionCard.headerKind(for: shown), kind)
            XCTAssertEqual(ActionRow.kind(for: shown, proposal: nil), kind)
            XCTAssertEqual(AgentActionCard.lineIcon(for: shown), icon)
        }
        XCTAssertNil(AgentActionCard.lineIcon(for: card), "its row is gone: the card's own icon")
        XCTAssertEqual(AgentActionCard.headerKind(for: card), .done)
    }

    /// The gesture error hides once the row settles or says the same; a `tracks start` failure outlives the row.
    func testGestureErrorRule() {
        let busy = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, gestureError: "SQLITE_BUSY",
                                     approveFailed: true)
        XCTAssertEqual(AgentActionCard.shownGestureError(busy, action: action()), "SQLITE_BUSY")
        XCTAssertNil(AgentActionCard.shownGestureError(busy, action: action(status: "applied")))
        XCTAssertNil(AgentActionCard.shownGestureError(busy, action: action(status: "failed", error: "SQLITE_BUSY")))
        let start = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, gestureError: "start failed",
                                      gestureErrorOutlivesRow: true)
        XCTAssertEqual(AgentActionCard.shownGestureError(start, action: action(status: "applied")), "start failed")
    }

    /// A daemon one version behind sends no `args_display` and no `args_complete`: the card draws no empty line.
    func testOldDaemonPayloadWithoutArgsShowsNoEmptyLine() {
        let card = ChatAgentAction(payload: payload(tool: "create_target", args: "", complete: false))
        XCTAssertTrue(card.argsClipped)
        XCTAssertEqual(AgentActionCard.bodyLines(for: card), [])
        let row = ChatAgentAction(id: 1, tool: "create_target", argsJSON: "{}")
        XCTAssertEqual(AgentActionCard.bodyLines(for: row), [""], "a row's lines are drawn as they are")
    }

    /// A Reconnect the Mac handed to its connect flow is not "done": the card says where to finish.
    func testReconnectNotes() {
        XCTAssertEqual(AgentActionCard.reconnectNote(.signedIn), AgentActionCard.reconnectDoneNote)
        XCTAssertEqual(AgentActionCard.reconnectNote(.handedOff),
                       "Finish connecting in your browser or in Connections → Slack, then press Retry.")
        XCTAssertEqual(AgentActionCard.reconnectNote(.failed("no CLI")), "Reconnect failed: no CLI")
    }

    /// #2132 S2: a cancelled sign-in leaves no note; the card offers Reconnect Slack again.
    func testCancelledReconnectHasNoNote() {
        XCTAssertNil(AgentActionCard.reconnectNote(.cancelled))
    }

    /// #2132 S2: while Reconnect Slack runs, the card draws the screen's waiting line (with its Cancel) in place of
    /// the button; a screen that gives none keeps the button and its spinner.
    func testReconnectWaitingLine() {
        var withoutLine = ChatApprovalServices()
        withoutLine.reconnectSlack = { _ in .cancelled }
        var withLine = withoutLine
        var running: Set<Int64> = [7]
        withLine.reconnectSlackWaiting = { id in running.contains(id) ? AnyView(Text("waiting")) : nil }
        XCTAssertNotNil(AgentActionCard.reconnectWaitLine(accountID: 7, services: withLine),
                        "the screen's sign-in for the card's account runs: the line, whatever the card's own state")
        XCTAssertNil(AgentActionCard.reconnectWaitLine(accountID: 8, services: withLine))
        running = []
        XCTAssertNil(AgentActionCard.reconnectWaitLine(accountID: 7, services: withLine), "ended: the button again")
        XCTAssertNil(AgentActionCard.reconnectWaitLine(accountID: 7, services: withoutLine))
    }

    /// #2132 S2: while the card's sign-in waits, the waiting line is its one action — the decision row (Retry) is
    /// hidden, and comes back when the wait ends; a card whose account has no running sign-in keeps it.
    func testWaitingSignInHidesTheDecisionRow() {
        let scope = action(tool: SlackSendProposal.tool, args: Self.slackArgs, status: "failed",
                           error: "not granted — " + SlackSendProposal.scopeHint)
        var services = ChatApprovalServices(retry: { _ in }, reconnectSlack: { _ in .cancelled })
        var running: Set<Int64> = [3]
        services.reconnectSlackWaiting = { id in running.contains(id) ? AnyView(Text("waiting")) : nil }
        XCTAssertTrue(AgentActionCard.signInWaits(scope, services: services))
        let waits = AgentActionCard.signInWaits(scope, services: services)
        XCTAssertFalse(AgentActionCard.showsRetryNote(scope, signInWaits: waits), "the retry note goes with Retry")
        running = []
        XCTAssertTrue(AgentActionCard.showsRetryNote(scope, signInWaits: AgentActionCard.signInWaits(scope, services: services)))
        XCTAssertFalse(AgentActionCard.signInWaits(scope, services: services), "ended: Retry again")
        running = [3]
        XCTAssertFalse(AgentActionCard.signInWaits(action(), services: services), "a card with no Slack account to reconnect")
        services.reconnectSlack = nil
        XCTAssertFalse(AgentActionCard.signInWaits(scope, services: services), "no Reconnect Slack on this screen")
    }
}
