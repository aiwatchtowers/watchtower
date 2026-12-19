import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A final reply's answered actions fold into its "Worked" list as one-line rows; a waiting card stays a card at the
/// bottom, titled with the action's headline, its long command clipped behind Show all (spec
/// 2026-12-06-chat-compact-action-cards).
final class CompactActionCardsTests: XCTestCase {
    private func approval(_ id: Int64, status: String, tool: String = "create_target") -> ChatPart {
        ChatPart(kind: ChatPartKind.approval, payload: .object([
            "id": .integer(id), "tool": .string(tool), "status": .string(status), "args_display": .string(#"{"text":"x"}"#)
        ]), fallback: ChatPartFallback(text: "card \(id)"))
    }

    private let text = ChatMessageParts.textPart("Done.", cut: false)
    private let steps = ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([
        .object(["name": .string("Read"), "ok": .bool(true)])
    ])]), fallback: ChatPartFallback(text: "1 step"))

    private func fold(
        _ parts: [ChatPart], final: Bool = true, keepsCard: (ChatAgentAction) -> Bool = { _ in false }
    ) -> ChatFeedLayout.Folded {
        ChatFeedLayout.fold(parts, final: final, resolve: { ChatAgentAction(payload: $0) }, keepsCard: keepsCard)
    }

    // MARK: - Layout

    func testFinalReplyFoldsSettledActionsIntoItsSteps() throws {
        let folded = fold([text, steps, approval(1, status: "applied"), approval(2, status: "pending"),
                           approval(3, status: "rejected")])
        XCTAssertEqual(folded.settled.map(\.id), [1, 3])
        XCTAssertEqual(folded.parts.map(\.kind), [ChatPartKind.text, ChatPartKind.steps, ChatPartKind.approval])
        let remaining = try XCTUnwrap(folded.parts[2].decodePayload(ChatApprovalPayload.self))
        XCTAssertEqual(remaining.id, 2, "the waiting card remains")
    }

    func testRunningReplyFoldsNothing() {
        let parts = [text, steps, approval(1, status: "applied"), approval(2, status: "pending")]
        let folded = fold(parts, final: false)
        XCTAssertEqual(folded.parts, parts, "CHAT-02: a running turn's cards stay in view")
        XCTAssertEqual(folded.settled, [])
    }

    func testNoStepsPartGetsAnEmptyOneWhereTheFirstCardWas() {
        let folded = fold([text, approval(1, status: "failed"), approval(2, status: "applied")])
        XCTAssertEqual(folded.parts.map(\.kind), [ChatPartKind.text, ChatPartKind.steps])
        XCTAssertEqual(folded.settled.map(\.id), [1, 2])
        let none = fold([text])
        XCTAssertEqual(none.parts, [text], "nothing to fold adds nothing")
    }

    func testApprovedExecutingAndStatuslessActionsStayCards() {
        let folded = fold([approval(1, status: "approved"), approval(2, status: "executing"), approval(3, status: "")])
        XCTAssertEqual(folded.settled, [])
        XCTAssertEqual(folded.parts.count, 3)
    }

    /// A row of a tool the catalog does not know keeps the engine's title, as its card did.
    func testFoldedActionKeepsThePartsTitle() {
        let part = ChatPart(kind: ChatPartKind.approval, payload: .object([
            "id": .integer(4), "tool": .string("frobnicate_widget"), "title": .string("Frobnicate the widget"),
            "status": .string("applied"), "args_display": .string("{}")
        ]), fallback: ChatPartFallback(text: "x"))
        let settled = fold([part]).settled
        XCTAssertEqual(settled.map(\.fallbackTitle), ["Frobnicate the widget"])
        let action = settled[0].action
        XCTAssertEqual(ActionHeadline.headline(for: action, proposal: nil,
                                               title: AgentActionCard.cardTitle(for: action, fallback: settled[0].fallbackTitle)),
                       "Frobnicate the widget")
    }

    /// A steps part that does not decode draws its fallback, which would hide the rows: the cards stay.
    func testUndecodableStepsKeepTheCards() {
        let broken = ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([.object(["ok": .bool(true)])])]),
                              fallback: ChatPartFallback(text: "1 step"))
        let parts = [text, broken, approval(1, status: "applied")]
        let folded = fold(parts)
        XCTAssertEqual(folded.parts, parts)
        XCTAssertEqual(folded.settled, [])
    }

    func testAMarkedCardStaysACard() {
        let folded = fold([steps, approval(1, status: "applied"), approval(2, status: "applied")]) { $0.id == 2 }
        XCTAssertEqual(folded.settled.map(\.id), [1])
        XCTAssertEqual(folded.parts.map(\.kind), [ChatPartKind.steps, ChatPartKind.approval])
    }

    func testTheResolvedRowDecidesSettledness() {
        let folded = ChatFeedLayout.fold([approval(1, status: "pending")], final: true) { payload in
            ChatAgentAction(id: payload.id, tool: payload.tool, status: "applied")
        }
        XCTAssertEqual(folded.settled.map(\.action.status), ["applied"], "the Mac's loaded row is newer than the payload")
    }

    /// A pending card keeps its view identity (and its unsent edits) when an earlier card folds.
    func testALaterCardKeepsItsIDWhenAnEarlierOneFolds() {
        let before = [text, steps, approval(1, status: "pending"), approval(2, status: "pending")]
        let after = fold([text, steps, approval(1, status: "applied"), approval(2, status: "pending")]).parts
        let idsBefore = ChatMessageRow.partIDs(before)
        let idsAfter = ChatMessageRow.partIDs(after)
        XCTAssertEqual(idsBefore, ["text#0", "steps#0", "a1", "a2"])
        XCTAssertEqual(idsAfter, ["text#0", "steps#0", "a2"])
        XCTAssertEqual(idsBefore.last, idsAfter.last, "B's id is unchanged after A folds")
        let noSteps = fold([text, approval(1, status: "applied"), approval(2, status: "pending")]).parts
        XCTAssertEqual(ChatMessageRow.partIDs(noSteps), ["text#0", "steps#0", "a2"])
    }

    /// The feed's wiring: finality from the message, the screen's row over the payload, a marked card kept.
    func testFeedFoldWiring() {
        let parts = [text, steps, approval(1, status: "applied"), approval(2, status: "applied")]
        let running = ChatUIFixtures.message(3, status: "pending", parts: parts)
        XCTAssertEqual(ChatFeedLayout.fold(parts, of: running, services: ChatApprovalServices()).settled, [],
                       "a reply still being written keeps its applied cards")
        let done = ChatUIFixtures.message(3, status: "complete", parts: parts)
        XCTAssertEqual(ChatFeedLayout.fold(parts, of: done, services: ChatApprovalServices()).settled.map(\.id), [1, 2])
        var marked = ChatApprovalServices()
        marked.highlighted = { $0.id == 2 }
        XCTAssertEqual(ChatFeedLayout.fold(parts, of: done, services: marked).settled.map(\.id), [1],
                       "a card under review stays a card")
        var rows = ChatApprovalServices()
        rows.resolve = { payload in
            ChatAgentAction(id: payload.id, tool: payload.tool, status: payload.id == 1 ? "pending" : "applied")
        }
        XCTAssertEqual(ChatFeedLayout.fold(parts, of: done, services: rows).settled.map(\.id), [2],
                       "the screen's row wins over the payload's status")
    }

    // MARK: - The Worked header

    func testHeaderCountsStepsAndActions() {
        XCTAssertEqual(StepsPartView.header(count: 9, actions: 5, running: false), "Worked · 9 steps · 5 actions")
        XCTAssertEqual(StepsPartView.header(count: 0, actions: 5, running: false), "Worked · 5 actions")
        XCTAssertEqual(StepsPartView.header(count: 1, actions: 1, running: false), "Worked · 1 step · 1 action")
        XCTAssertEqual(StepsPartView.header(count: 3, running: false), "Worked · 3 steps")
        XCTAssertEqual(StepsPartView.header(count: 3, running: true), "Working… · 3 steps")
    }

    /// Steps that carry their times (the Mac's embedded chats) say how long the turn worked, then the actions.
    func testTimedHeaderCountsActionsToo() throws {
        let part = ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([
            .object(["name": .string("Read"), "ok": .bool(true), "started_at": .double(1000), "ended_at": .double(1012)])
        ])]), fallback: ChatPartFallback(text: ""))
        let payload = try XCTUnwrap(part.decodePayload(ChatStepsPayload.self))
        XCTAssertEqual(StepsPartView.header(count: 1, actions: 2, running: false, steps: payload.steps),
                       "Worked for 12s · 1 step · 2 actions")
        XCTAssertEqual(StepsPartView.header(count: 1, running: false, steps: payload.steps), "Worked for 12s · 1 step")
    }

    func testWorkedOpensForAFailedAction() {
        let done = ChatAgentAction(id: 1, tool: "create_target", status: "applied")
        let failed = ChatAgentAction(id: 2, tool: "create_target", status: "failed", error: "db busy")
        XCTAssertFalse(StepsPartView.startsExpanded(running: false, actions: [done]))
        XCTAssertTrue(StepsPartView.startsExpanded(running: false, actions: [done, failed]))
        XCTAssertTrue(StepsPartView.startsExpanded(running: true, actions: []))
    }

    // MARK: - The row

    private func builtin(_ input: String, status: String, error: String = "", result: String = "") -> ChatAgentAction {
        ChatAgentAction(id: 7, tool: BuiltinCallProposal.tool, external: true,
                        argsJSON: #"{"tool":"Bash","input":\#(input),"cwd":"/Users/owner/IdeaProjects/acme"}"#,
                        status: status, resultJSON: result, error: error)
    }

    func testRowStatusKindAndExpansion() {
        let cases: [(ChatAgentAction, String, ChatApprovalHeader.Kind, Bool)] = [
            (builtin(#"{"command":"ls"}"#, status: "applied"), "Allowed", .done, false),
            (builtin(#"{"command":"ls"}"#, status: "rejected"), "Denied", .neutral, false),
            (builtin(#"{"command":"ls"}"#, status: "rejected", error: ConnectorCallProposal.notApprovedInTime), "Expired", .neutral, false),
            (builtin(#"{"command":"ls"}"#, status: "failed", error: "exit status 1"), "Failed", .failed, true),
            (builtin(#"{"command":"ls"}"#, status: "failed", error: ConnectorCallProposal.sessionEndedWhileRunning),
             "Interrupted", .failed, true),
            (ChatAgentAction(id: 8, tool: "create_target", status: "applied"), "Done", .done, false),
            (ChatAgentAction(id: 9, tool: "create_target", status: "rejected"), "Rejected", .neutral, false),
            (ChatAgentAction(id: 10, tool: "create_target", status: "failed", error: "db busy"), "Failed", .failed, true),
            (ChatAgentAction(id: 11, tool: "create_target", status: "failed", error: "db busy", dismissedAt: "2026-12-06"),
             "Failed", .neutral, false),
            (builtin(#"{"command":"ls"}"#, status: "failed", error: "exit status 1").dismissed, "Failed", .neutral, false),
            (ChatAgentAction(id: 12, tool: ConnectorCallProposal.tool, status: "failed",
                             error: ConnectorCallProposal.sessionEndedBeforeApproval),
             AgentActionCard.statusLabel(for: ChatAgentAction(id: 12, tool: ConnectorCallProposal.tool, status: "failed",
                                                              error: ConnectorCallProposal.sessionEndedBeforeApproval),
                                         sessionHolds: false), .neutral, false),
            (ChatAgentAction(id: 13, tool: ConnectorCallProposal.tool, status: "failed", error: ConnectorCallProposal.stopped),
             AgentActionCard.statusLabel(for: ChatAgentAction(id: 13, tool: ConnectorCallProposal.tool, status: "failed",
                                                              error: ConnectorCallProposal.stopped),
                                         sessionHolds: false), .neutral, false),
            (ChatAgentAction(id: 14, tool: ConnectorCallProposal.tool, status: "failed", error: "HTTP 500"),
             AgentActionCard.statusLabel(for: ChatAgentAction(id: 14, tool: ConnectorCallProposal.tool, status: "failed",
                                                              error: "HTTP 500"), sessionHolds: false), .failed, true)
        ]
        for (action, status, kind, open) in cases {
            let proposal = BuiltinCallProposal(action: action)
            XCTAssertEqual(ActionRow.status(for: action, proposal: proposal, sessionHolds: false), status, status)
            XCTAssertEqual(ActionRow.kind(for: action, proposal: proposal), kind, status)
            XCTAssertEqual(ActionRow.startsExpanded(action, proposal: proposal), open, status)
        }
    }

    func testRowDetailsShowTheWholeCallNotTheClosedLine() {
        let allowed = builtin(#"{"command":"git log --oneline -5","description":"List recent commits"}"#, status: "applied")
        XCTAssertEqual(AgentActionCard.builtinLines(for: allowed, proposal: BuiltinCallProposal(action: allowed),
                                                    diffShown: false, cutNote: "cut", home: "/Users/owner",
                                                    presentation: .details),
                       [.init(.code, "git log --oneline -5"), .init(.field("description"), "List recent commits"),
                        .init(.secondary, "in ~/IdeaProjects/acme")],
                       "the description is readable whole (the row's headline may cut it), the status says Allowed")
        let expired = builtin(#"{"command":"ls"}"#, status: "rejected", error: ConnectorCallProposal.notApprovedInTime)
        XCTAssertEqual(AgentActionCard.builtinLines(for: expired, proposal: BuiltinCallProposal(action: expired),
                                                    diffShown: false, cutNote: "cut", home: "/Users/owner",
                                                    presentation: .details),
                       [.init(.code, "ls"), .init(.secondary, "in ~/IdeaProjects/acme"),
                        .init(.secondary, BuiltinCallProposal.expiredTimeoutLine)])
    }

    /// The credentials warning is a safety line: it stays in a settled call's details.
    func testCredentialsLineStaysInSettledDetails() {
        let secret = ChatAgentAction(
            id: 7, tool: BuiltinCallProposal.tool, external: true,
            argsJSON: #"{"tool":"Bash","input":{"command":"cat ~/.config/watchtower/config.yaml"},"touches_credentials":true}"#,
            status: "applied")
        let lines = AgentActionCard.builtinLines(for: secret, proposal: BuiltinCallProposal(action: secret), diffShown: false,
                                                 cutNote: "cut", home: "/Users/owner", presentation: .details)
        XCTAssertTrue(lines.contains(.init(.warning, BuiltinCallProposal.credentialsLine)))
    }

    /// A row whose args reached this device clipped: its status, tone and details from what the clip left.
    func testClippedPayloadRow() {
        let clipped = ChatAgentAction(id: 7, tool: BuiltinCallProposal.tool, external: true,
                                      argsJSON: #"{"tool":"Bash","input":{"command":"aaa…"#, argsStored: false,
                                      argsSHA256: "abc", argsComplete: false, status: "applied", resultJSON: #"{"rule":"saved"}"#)
        XCTAssertNil(BuiltinCallProposal(action: clipped))
        XCTAssertEqual(ActionRow.status(for: clipped, proposal: nil, sessionHolds: false), "Allowed always")
        XCTAssertEqual(ActionRow.kind(for: clipped, proposal: nil), .done)
        XCTAssertFalse(ActionRow.startsExpanded(clipped, proposal: nil))
        XCTAssertEqual(AgentActionCard.builtinLines(for: clipped, proposal: nil, diffShown: false, cutNote: "cut",
                                                    presentation: .details),
                       [.init(.plain, "Allowed always")], "the closed line the clip still lets it say")
    }

    // MARK: - The pending card

    func testFeedCardTitleIsTheHeadlineAndDescriptionLeavesTheFields() {
        let pending = builtin(#"{"command":"git log --oneline -5","description":"List recent commits"}"#, status: "pending")
        let proposal = BuiltinCallProposal(action: pending)
        func lines(_ presentation: AgentActionCard.Presentation) -> [AgentActionCard.BuiltinLine] {
            AgentActionCard.builtinLines(for: pending, proposal: proposal, diffShown: false, cutNote: "cut",
                                         home: "/Users/owner", presentation: presentation)
        }
        XCTAssertEqual(lines(.feed), [.init(.code, "git log --oneline -5"), .init(.secondary, "in ~/IdeaProjects/acme"),
                                      .init(.secondary, BuiltinCallProposal.compoundLine)])
        XCTAssertTrue(lines(.standard).contains(.init(.field("description"), "List recent commits")),
                      "outside the feed the card keeps its look")
        let titles = AgentActionCard.headerTitles(presentation: .feed, cardTitle: "Run a command",
                                                  headline: ActionHeadline.headline(for: pending, proposal: proposal))
        XCTAssertEqual(titles.title, "List recent commits")
        XCTAssertEqual(titles.label, "Run a command")
        XCTAssertNil(AgentActionCard.headerTitles(presentation: .feed, cardTitle: "Remind me", headline: "Remind me").label)
        let multi = builtin(#"{"command":"ls","description":"List files\nthen count them"}"#, status: "pending")
        XCTAssertTrue(AgentActionCard.builtinLines(for: multi, proposal: BuiltinCallProposal(action: multi), diffShown: false,
                                                   cutNote: "cut", home: "/Users/owner", presentation: .feed)
                        .contains(.init(.field("description"), "List files\nthen count them")),
                      "a description the headline cuts to its first line stays a field on the feed's card")
        XCTAssertEqual(AgentActionCard.headerTitles(presentation: .standard, cardTitle: "Run a command", headline: "x").title,
                       "Run a command")
    }

    func testReasonLineOnlyWhereTheHeadlineCannotCarryIt() {
        let oneLine = ChatAgentAction(id: 1, tool: "remind_me", reason: "So you call back")
        let twoLines = ChatAgentAction(id: 2, tool: "remind_me", reason: "So you call back\nbefore Friday")
        XCTAssertNil(AgentActionCard.reasonLine(oneLine, presentation: .feed))
        XCTAssertEqual(AgentActionCard.reasonLine(oneLine, presentation: .details), oneLine.reason,
                       "the row's headline may cut it")
        XCTAssertEqual(AgentActionCard.reasonLine(oneLine, presentation: .standard), oneLine.reason)
        XCTAssertEqual(AgentActionCard.reasonLine(twoLines, presentation: .feed), twoLines.reason)
        XCTAssertNil(AgentActionCard.reasonLine(ChatAgentAction(id: 3, tool: "remind_me"), presentation: .standard))
    }

    /// A helper's connector call: the headline says the reason, the line under the body who asked; nothing twice.
    func testHelpersConnectorCallSaysItsReasonOnce() {
        let asker = "Asked by: Read the acme notes"
        func call(_ reason: String) -> ChatAgentAction {
            ChatAgentAction(id: 4, tool: ConnectorCallProposal.tool, external: true, reason: reason)
        }
        func headline(_ action: ChatAgentAction) -> String { ActionHeadline.headline(for: action, proposal: nil) }
        let one = call("Send the notes\n" + asker)
        XCTAssertEqual(headline(one), "Send the notes")
        XCTAssertEqual(AgentActionCard.reasonLine(one, presentation: .feed), asker)
        XCTAssertEqual(AgentActionCard.reasonLine(one, presentation: .details), one.reason)
        let alone = call(asker)
        XCTAssertEqual(headline(alone), headline(call("")), "the asker is no headline")
        XCTAssertEqual(AgentActionCard.reasonLine(alone, presentation: .feed), asker)
        let many = call("Send the notes\nto the team\n" + asker)
        XCTAssertEqual(headline(many), "Send the notes …")
        XCTAssertEqual(AgentActionCard.reasonLine(many, presentation: .feed), many.reason)
    }

    func testShowAllThresholds() {
        XCTAssertFalse(AgentActionCard.needsShowAll("git log --oneline -5"))
        XCTAssertFalse(AgentActionCard.needsShowAll("a\nb\nc"), "three lines fit")
        XCTAssertTrue(AgentActionCard.needsShowAll("a\nb\nc\nd"))
        XCTAssertFalse(AgentActionCard.needsShowAll(String(repeating: "x", count: 240)))
        XCTAssertTrue(AgentActionCard.needsShowAll(String(repeating: "x", count: 241)))
    }

    func testShowAllToggleOpensAndClosesTheLine() {
        let long = AgentActionCard.BuiltinLine(.code, "a\nb\nc\nd")
        let short = AgentActionCard.BuiltinLine(.code, "ls")
        XCTAssertNil(BuiltinCallDetails.clip(short, shownWhole: []), "a short line is never clipped")
        XCTAssertEqual(BuiltinCallDetails.clip(long, shownWhole: []), .init(lineLimit: 3, toggleLabel: "Show all ▸"))
        let opened = BuiltinCallDetails.toggling(long, in: [])
        XCTAssertEqual(BuiltinCallDetails.clip(long, shownWhole: opened), .init(lineLimit: nil, toggleLabel: "Show less"))
        XCTAssertEqual(BuiltinCallDetails.toggling(long, in: opened), [], "Show less clips it again")
        let closed = AgentActionCard.BuiltinLine(.plain, "a\nb\nc\nd")
        XCTAssertNotNil(BuiltinCallDetails.clip(closed, shownWhole: opened)?.lineLimit,
                        "a line is opened by its kind and text, not by its place")
    }

    func testCardBodyShowsTheReminderAsALocalTime() {
        let remind = ChatAgentAction(id: 4, tool: "remind_me", argsJSON: #"{"remind_at":"2026-12-07T10:00:00+01:00"}"#)
        let line = AgentActionCard.bodyLines(for: remind).first ?? ""
        XCTAssertTrue(line.hasPrefix("Remind at: "))
        XCTAssertFalse(line.contains("2026-12-07T"), "the raw ISO value is never shown: \(line)")
    }

    // MARK: - Views

    @MainActor
    func testRowsAndFoldedStepsRender() {
        let message = ChatUIFixtures.message(3, text: "Done.")
        var context = ChatPartContext(message: message)
        context.settledActions = [builtin(#"{"command":"ls","description":"List files"}"#, status: "applied"),
                                  builtin(#"{"command":"ls"}"#, status: "failed", error: "exit status 1")]
            .map { ChatFeedLayout.SettledAction(action: $0) }
        let view = ChatPartRegistry.view(for: ChatFeedLayout.emptyStepsPart, context: context)
        XCTAssertNotNil(ImageRenderer(content: view.frame(width: 480)).cgImage)
        let row = ActionRow(action: context.settledActions[1].action, services: ChatApprovalServices())
        XCTAssertNotNil(ImageRenderer(content: row.frame(width: 480)).cgImage)
        let long = builtin(#"{"command":"\#(String(repeating: "echo x; ", count: 60))","description":"Echo"}"#, status: "pending")
        let card = AgentActionCard(action: long, services: ChatApprovalServices(), fallbackTitle: nil, drafts: nil,
                                   presentation: .feed)
        XCTAssertNotNil(ImageRenderer(content: card.frame(width: 480)).cgImage)
    }
}

private extension ChatAgentAction {
    /// The same row, dismissed by the owner.
    var dismissed: Self {
        ChatAgentAction(id: id, tool: tool, external: external, argsJSON: argsJSON, status: status, resultJSON: resultJSON,
                        error: error, dismissedAt: "2026-12-06T10:00:00Z")
    }
}
