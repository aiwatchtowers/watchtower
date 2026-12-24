import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// Retry and Dismiss in the shared approval card (mobile Inbox spec §12.2–§12.4, board #2018): the card's own rule
/// decides where each shows, and a device that may not act gets the note in its place.
final class AgentActionCardDecisionTests: XCTestCase {
    private func action(
        tool: String = "create_jira_issue", status: String = "failed", error: String = "jira: 503", dismissedAt: String = ""
    ) -> ChatAgentAction {
        ChatAgentAction(id: 9, tool: tool, external: true, argsJSON: #"{"summary":"x"}"#, argsStored: false,
                        argsSHA256: "b2", status: status, error: error, dismissedAt: dismissedAt)
    }

    private var unknownOutcome: ChatAgentAction {
        action(tool: ConnectorCallProposal.tool, error: ConnectorCallProposal.sessionEndedWhileRunning)
    }

    private let wired = ChatApprovalServices(retry: { _ in }, dismiss: { _ in })

    /// Retry on a failed row (and a stuck approved one), never on a superseded Inbox-button row or a session call.
    func testSettledOfferRetry() {
        XCTAssertEqual(AgentActionCard.settledOffer(for: action()), .retry)
        XCTAssertEqual(AgentActionCard.settledOffer(for: action(status: "approved", error: "")), .retry)
        XCTAssertEqual(AgentActionCard.settledOffer(for: action(status: "applied", error: "")), .none)
        XCTAssertEqual(AgentActionCard.settledRow(for: action(), services: wired, offersRetry: true, state: nil), .offer(.retry))
        XCTAssertEqual(AgentActionCard.settledRow(for: action(), services: wired, offersRetry: false, state: nil), .none,
                       "a superseded button row offers no Retry")
    }

    /// Board #1237: a failed row that waits on a Retry also draws Reject, which closes it (Go `Registry.Reject`), on any
    /// screen that may answer; never a pending, approved, settled, no-retry or session-call row, nor a hidden row.
    func testFailedRowOffersRejectBesideRetry() {
        XCTAssertTrue(action().canRejectFailure)
        let offers = { (action: ChatAgentAction, state: ChatApprovalState?) in
            AgentActionCard.offersSettledReject(for: action, services: self.wired, state: state)
        }
        XCTAssertTrue(offers(action(), nil))
        XCTAssertFalse(offers(action(status: "approved", error: ""), nil))
        XCTAssertFalse(offers(action(status: "pending", error: ""), nil), "a pending row's Reject is in its pending buttons")
        XCTAssertFalse(offers(action(dismissedAt: "2026-12-08T09:00:00Z"), nil), "a settled failure is closed already")
        XCTAssertFalse(offers(action(tool: "propose_inbox_route"), nil))
        XCTAssertFalse(offers(unknownOutcome, nil))
        let hidden = ChatApprovalState(showsButtons: false, canAnswer: true, line: nil)
        XCTAssertFalse(offers(action(), hidden))
        var olderHub = wired
        olderHub.rejectsFailures = false
        XCTAssertFalse(AgentActionCard.offersSettledReject(for: action(), services: olderHub, state: nil),
                       "a side that would not take it offers none")
    }

    /// A dismissed failed row is settled (a workbench merge closed a chat proposal, Go `db.SettleAgentActionsTx`):
    /// no Retry, whatever its tool.
    func testDismissedFailedRowOffersNoRetry() {
        let settled = action(tool: "update_target", error: "workbench 2 (tools) was merged into workbench 1 (acme)",
                             dismissedAt: "2026-12-04T09:00:00Z")
        XCTAssertFalse(settled.canRetry)
        XCTAssertEqual(AgentActionCard.settledOffer(for: settled), .none)
    }

    /// A failed propose_inbox_route offers Dismiss, never Retry (FOLDER-02, Go `Tool.NoRetry`), beside "Ask Tune to
    /// propose it again." — on the Mac and the phone alike (one shared rule); once dismissed it offers nothing. An
    /// approved one whose apply never started still runs.
    func testFailedRouteOffersDismissNotRetry() {
        let failed = action(tool: "propose_inbox_route", error: "the Inbox menu changed — reload it and try again")
        XCTAssertFalse(failed.canRetry)
        XCTAssertTrue(failed.awaitsNoRetryDismissal)
        XCTAssertEqual(AgentActionCard.settledOffer(for: failed), .dismiss)
        XCTAssertEqual(AgentActionCard.settledRow(for: failed, services: wired, offersRetry: true, state: nil),
                       .offer(.dismiss))
        XCTAssertEqual(AgentActionCard.dismissNote(for: failed), "Ask Tune to propose it again.")
        XCTAssertEqual(AgentActionCard.dismissNote(for: unknownOutcome), ConnectorCallProposal.dismissNote)
        let phoneNoGrant = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil,
                                             settledNote: "Dismiss on the Mac")
        XCTAssertEqual(AgentActionCard.settledRow(for: failed, services: wired, offersRetry: true, state: phoneNoGrant),
                       .note("Dismiss on the Mac"))
        let dismissed = action(tool: "propose_inbox_route", error: "x", dismissedAt: "2026-11-30T09:00:00Z")
        XCTAssertEqual(AgentActionCard.settledOffer(for: dismissed), .none)
        XCTAssertEqual(AgentActionCard.settledOffer(for: action(tool: "propose_inbox_route", status: "approved", error: "")),
                       .retry)
    }

    /// ChatAgentAction.noRetryTools equals Go's `internal/tools/testdata/no_retry_tools.json` (the registry's
    /// NoRetry tools, pinned in cmd), so the two never drift.
    func testNoRetryToolsMatchGoFixture() throws {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<4 { url.deleteLastPathComponent() }
        let names = try JSONDecoder().decode(
            [String].self, from: Data(contentsOf: url.appendingPathComponent("internal/tools/testdata/no_retry_tools.json")))
        XCTAssertEqual(ChatAgentAction.noRetryTools, Set(names))
    }

    /// ChatAgentAction.sessionAppliedTools equals Go's `internal/tools/testdata/session_applied_tools.json` (the
    /// registry's AppliedBySession tools, pinned in cmd), so the two never drift.
    func testSessionAppliedToolsMatchGoFixture() throws {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<4 { url.deleteLastPathComponent() }
        let names = try JSONDecoder().decode(
            [String].self,
            from: Data(contentsOf: url.appendingPathComponent("internal/tools/testdata/session_applied_tools.json")))
        XCTAssertEqual(ChatAgentAction.sessionAppliedTools, Set(names))
    }

    /// #2732 S7: the Watchman chat's tools are the `watchman_*` names of the same Go fixture (all three are NoRetry,
    /// Go `tools.SurfaceWatchman`), so a fourth tool added in Go fails here until the hand-kept set has it.
    func testWatchmanToolsMatchGoFixture() throws {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<4 { url.deleteLastPathComponent() }
        let names = try JSONDecoder().decode(
            [String].self, from: Data(contentsOf: url.appendingPathComponent("internal/tools/testdata/no_retry_tools.json")))
        XCTAssertEqual(ChatAgentAction.watchmanTools, Set(names.filter { $0.hasPrefix("watchman_") }))
    }

    /// Dismiss only on a session call whose outcome is unknown, the one row Go dismisses (ask #1549 Q1 = A); an ordinary
    /// failed row never offers it, and a dismissed call stops offering it.
    func testDismissOnlyOnUnknownOutcome() {
        XCTAssertEqual(AgentActionCard.settledRow(for: unknownOutcome, services: wired, offersRetry: true, state: nil),
                       .offer(.dismiss))
        XCTAssertNotEqual(AgentActionCard.settledRow(for: action(), services: wired, offersRetry: true, state: nil),
                          .offer(.dismiss))
        let otherSessionFailure = action(tool: ConnectorCallProposal.tool, error: ConnectorCallProposal.stopped)
        XCTAssertEqual(AgentActionCard.settledRow(for: otherSessionFailure, services: wired, offersRetry: true, state: nil), .none)
        let dismissed = action(tool: ConnectorCallProposal.tool, error: ConnectorCallProposal.sessionEndedWhileRunning,
                               dismissedAt: "2026-11-18T09:00:00Z")
        XCTAssertEqual(AgentActionCard.settledRow(for: dismissed, services: wired, offersRetry: true, state: nil), .none)
    }

    /// Without the grant (or on an older hub) the offer becomes its note; a row with nothing to offer gets no note.
    func testSettledNoteReplacesTheOffer() {
        let noGrant = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, settledNote: "Retry on the Mac")
        XCTAssertEqual(AgentActionCard.settledRow(for: action(), services: wired, offersRetry: true, state: noGrant),
                       .note("Retry on the Mac"))
        XCTAssertEqual(AgentActionCard.settledRow(for: action(), services: ChatApprovalServices(), offersRetry: true, state: noGrant),
                       .note("Retry on the Mac"), "the note shows whether or not the screen wired Retry")
        XCTAssertEqual(AgentActionCard.settledRow(for: action(status: "applied", error: ""), services: wired, offersRetry: true,
                                                  state: noGrant), .none)
        XCTAssertEqual(AgentActionCard.settledRow(for: action(), services: wired, offersRetry: false, state: noGrant), .none)
    }

    /// Not delivered wins over the screen's own row (an Inbox target button's Try again), so the one live button is
    /// the outbox's named Retry, never a press the center ignores (§12.4).
    func testNotDeliveredWinsOverTheScreensRow() {
        let undelivered = ChatApprovalState(showsButtons: true, canAnswer: false, line: nil,
                                            undelivered: .init(line: "Not delivered", retryTitle: "Retry Try again"))
        let stuck = action(tool: "create_target", status: "executing", error: "")
        XCTAssertEqual(AgentActionCard.decisionRowKind(for: stuck, state: undelivered, hasOverride: true), .undelivered)
        XCTAssertEqual(AgentActionCard.decisionRowKind(for: stuck, state: nil, hasOverride: true), .custom)
        XCTAssertEqual(AgentActionCard.decisionRowKind(for: stuck, state: nil, hasOverride: false), .standard)
        XCTAssertEqual(AgentActionCard.decisionRowKind(for: action(status: "applied", error: ""), state: undelivered,
                                                       hasOverride: false), .standard, "a settled row has nothing to resend")
    }

    /// The line shows on a pending row, and on a settled one only while it offers (or notes) Retry or Dismiss.
    func testLineShowsOnSettledRowsWithAnOffer() {
        let busy = ChatApprovalState(showsButtons: true, canAnswer: false, line: "Retrying…", inFlight: true)
        XCTAssertEqual(AgentActionCard.shownLine(for: action(), services: wired, offersRetry: true, state: busy), "Retrying…")
        XCTAssertNil(AgentActionCard.shownLine(for: action(status: "applied", error: ""), services: wired, offersRetry: true,
                                               state: busy))
        XCTAssertEqual(AgentActionCard.shownLine(for: action(status: "pending", error: ""), services: wired, offersRetry: true,
                                                 state: busy), "Retrying…")
        XCTAssertNil(AgentActionCard.shownLine(for: action(), services: wired, offersRetry: true, state: nil))
        XCTAssertEqual(AgentActionCard.availability(busy), .disabled, "a press on its way turns the settled row off too")
    }

    /// A chat's built-in call (#2595) keeps its own digest-pinned Approve; only a connector call waits on its session.
    func testBuiltinCallHasAnIndividualApprove() {
        let builtin = action(tool: ChatAgentAction.builtinToolCallTool, status: "pending", error: "")
        XCTAssertEqual(AgentActionCard.pendingApproval(for: builtin, editsSlack: false), .plain)
        XCTAssertEqual(AgentActionCard.statusLabel(for: builtin, sessionHolds: false), "Awaiting your approval")
        let connector = action(tool: ConnectorCallProposal.tool, status: "pending", error: "")
        XCTAssertEqual(AgentActionCard.pendingApproval(for: connector, editsSlack: false), .session)
    }

    private func proposal(_ tool: String, stored: Bool = false, complete: Bool) -> ChatAgentAction {
        ChatAgentAction(id: 9, tool: tool, external: true, argsJSON: #"{"text":"Run the tests"}"#, argsStored: stored,
                        argsSHA256: "b2", argsComplete: complete, status: "pending")
    }

    /// A goal, an instruction and an agent's line are approved word for word: the card never cuts their text, and one
    /// cut on its way here offers no Approve. Other tools keep their bound and their Approve.
    func testWatchmanProposalIsShownWholeOrNotApproved() {
        for tool in ChatAgentAction.watchmanTools {
            let whole = proposal(tool, complete: true)
            XCTAssertNil(AgentActionCard.bodyLineLimit(for: whole), tool)
            XCTAssertEqual(AgentActionCard.pendingApproval(for: whole, editsSlack: false), .plain, tool)
            XCTAssertEqual(AgentActionCard.pendingApproval(for: proposal(tool, complete: false), editsSlack: false), .none, tool)
            XCTAssertTrue(AgentActionCard.wholeTextCut(proposal(tool, complete: false)), "the card says why")
            let row = proposal(tool, stored: true, complete: true)
            XCTAssertEqual(AgentActionCard.pendingApproval(for: row, editsSlack: false), .plain, tool)
        }
        let jira = proposal("create_jira_issue", complete: false)
        XCTAssertEqual(AgentActionCard.bodyLineLimit(for: jira), AgentActionCard.payloadLineLimit)
        XCTAssertEqual(AgentActionCard.pendingApproval(for: jira, editsSlack: false), .plain)
        XCTAssertFalse(AgentActionCard.wholeTextCut(jira))
    }

    /// An artifact edit changes the owner's document: its card follows the same rule, every passage whole or no Approve.
    func testArtifactEditIsShownWholeOrNotApproved() {
        let whole = proposal("artifact_edit", complete: true)
        XCTAssertNil(AgentActionCard.bodyLineLimit(for: whole))
        XCTAssertEqual(AgentActionCard.pendingApproval(for: whole, editsSlack: false), .plain)
        let cut = proposal("artifact_edit", complete: false)
        XCTAssertEqual(AgentActionCard.pendingApproval(for: cut, editsSlack: false), .none)
        XCTAssertTrue(AgentActionCard.wholeTextCut(cut), "the card says why")
        let row = proposal("artifact_edit", stored: true, complete: true)
        XCTAssertEqual(AgentActionCard.pendingApproval(for: row, editsSlack: false), .plain)
    }

    /// A personal-target change is approved as its card shows it: never cut, and one cut on its way here offers no
    /// Approve. It stays out of `wholeTextTools`, so the Inbox row's Approve and the bulk approves still cover it.
    func testPersonalTargetChangeIsShownWholeOrNotApproved() {
        XCTAssertEqual(ChatAgentAction.personalTargetTools.count, 3)
        for tool in ChatAgentAction.personalTargetTools {
            XCTAssertTrue(ChatAgentAction.approvedAsShownTools.contains(tool), tool)
            XCTAssertFalse(ChatAgentAction.wholeTextTools.contains(tool), tool)
            let whole = proposal(tool, complete: true)
            XCTAssertNil(AgentActionCard.bodyLineLimit(for: whole), tool)
            XCTAssertEqual(AgentActionCard.pendingApproval(for: whole, editsSlack: false), .plain, tool)
            let cut = proposal(tool, complete: false)
            XCTAssertEqual(AgentActionCard.pendingApproval(for: cut, editsSlack: false), .none, tool)
            XCTAssertTrue(AgentActionCard.wholeTextCut(cut), "the card says why")
            let row = proposal(tool, stored: true, complete: true)
            XCTAssertEqual(AgentActionCard.pendingApproval(for: row, editsSlack: false), .plain, tool)
        }
        XCTAssertTrue(ChatAgentAction.wholeTextTools.isSubset(of: ChatAgentAction.approvedAsShownTools))
    }

    func testDismissNoteNamesTheToolsChat() {
        for tool in ChatAgentAction.watchmanTools {
            XCTAssertEqual(AgentActionCard.dismissNote(for: action(tool: tool)), "Ask Watchman to do it again.", tool)
        }
        XCTAssertEqual(AgentActionCard.dismissNote(for: action(tool: "propose_inbox_route")), "Ask Tune to propose it again.")
    }
}

/// The state the screens hand the card (mobile Inbox spec §12.4): every new field defaults off, so the Mac and the
/// phone chat draw what they drew before.
final class ChatApprovalStateTests: XCTestCase {
    func testNewFieldsDefaultOff() {
        let state = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil)
        XCTAssertNil(state.approveNote)
        XCTAssertNil(state.settledNote)
        XCTAssertNil(state.undelivered)
        XCTAssertNil(ChatApprovalServices().resend)
        let failed = ChatAgentAction(id: 1, tool: "create_jira_issue", status: "failed", error: "x")
        let mac = ChatApprovalServices(retry: { _ in }, dismiss: { _ in })
        XCTAssertEqual(AgentActionCard.settledRow(for: failed, services: mac, offersRetry: true, state: state), .offer(.retry))
        XCTAssertNil(AgentActionCard.shownLine(for: failed, services: mac, offersRetry: true, state: state))
    }

    func testUndeliveredCarriesItsLineAndNamedRetry() {
        let undelivered = ChatApprovalState.Undelivered(line: "Not delivered — Acme Mac didn't get it.", retryTitle: "Retry Approve")
        let state = ChatApprovalState(showsButtons: true, canAnswer: true, line: nil, undelivered: undelivered)
        XCTAssertEqual(state.undelivered?.retryTitle, "Retry Approve")
        XCTAssertEqual(state.undelivered?.line, "Not delivered — Acme Mac didn't get it.")
    }
}
