import SwiftUI
import ViewInspector
import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// The decisions rows and list as views (board #2640): the exact copy, a
/// removed session, the target chip and the source.
@MainActor
final class SessionDecisionsListViewTests: XCTestCase {
    private func decision(
        sessionID: Int64? = 7,
        sessionTitle: String? = "Session 7",
        targetID: Int64? = 2617,
        targetTitle: String? = "Single-user lock file",
        askID: Int64? = nil,
        quote: String = "",
        by: SessionDecision.DecidedBy = .agent,
        why: String = "the app is single-user",
        ifWrong: String = "a second user gets a permission error"
    ) -> SessionDecision {
        SessionDecision(
            id: 1, workbenchID: 1, sessionID: sessionID, targetID: targetID, askID: askID, decidedBy: by,
            decision: "Lock file is created 0600", why: why, ifWrong: ifWrong, ownerQuote: quote,
            createdAt: "2026-12-04T10:42:00Z", sessionTitle: sessionTitle, targetTitle: targetTitle
        )
    }

    private func row(
        _ decision: SessionDecision,
        workbench: Bool = true,
        target: Bool = true,
        actions: SessionDecisionActions = SessionDecisionActions()
    ) -> SessionDecisionRow {
        SessionDecisionRow(decision: decision, showSession: workbench, showTarget: target, actions: actions)
    }

    func testSessionRemovedLabel() throws {
        let removed = row(decision(sessionID: nil, sessionTitle: nil))
        XCTAssertNoThrow(try removed.inspect().find(text: "session removed"))

        let named = row(decision())
        XCTAssertNoThrow(try named.inspect().find(text: "Session 7"))
        XCTAssertThrowsError(try named.inspect().find(text: "session removed"))

        let sessionTab = row(decision(sessionID: nil, sessionTitle: nil), workbench: false)
        XCTAssertThrowsError(try sessionTab.inspect().find(text: "session removed"),
                             "only the workbench list names a row's session")
    }

    func testTargetChipHiddenWithoutTarget() throws {
        XCTAssertNoThrow(try row(decision()).inspect().find(text: "#2617"))
        XCTAssertThrowsError(try row(decision(targetID: nil, targetTitle: nil)).inspect().find(text: "#2617"))
        XCTAssertThrowsError(try row(decision(), target: false).inspect().find(text: "#2617"),
                             "a target's own panel shows no target chip")
    }

    func testWhoChipAndReasonLines() throws {
        XCTAssertNoThrow(try row(decision(by: .owner)).inspect().find(text: "You"))
        XCTAssertNoThrow(try row(decision(by: .watchman)).inspect().find(text: "Watchman"))
        XCTAssertNoThrow(try row(decision(by: .agent)).inspect().find(text: "Agent"))
        // Each on its own line: a long why never hides if-wrong.
        let both = row(decision())
        XCTAssertNoThrow(try both.inspect().find(text: "why: the app is single-user"))
        XCTAssertNoThrow(try both.inspect().find(text: "if wrong: a second user gets a permission error"))
        XCTAssertEqual(SessionDecisionCopy.reasonLines(decision(why: "")),
                       ["if wrong: a second user gets a permission error"])
        XCTAssertEqual(SessionDecisionCopy.reasonLines(decision(why: "", ifWrong: "")), [])
    }

    func testAskSourceOpensTheAskAndQuoteShowsInQuotes() throws {
        var opened: [Int64] = []
        var askActions = SessionDecisionActions()
        askActions.openAsk = { opened.append($0) }
        let asked = row(decision(askID: 1801), actions: askActions)
        try asked.inspect().find(button: "ask #1801").tap()
        XCTAssertEqual(opened, [1801])

        let quoted = row(decision(quote: "skip linux, we do it later"))
        XCTAssertNoThrow(try quoted.inspect().find(text: "\u{201C}skip linux, we do it later\u{201D}"))
    }

    /// **Discuss** waits for its chat (plan Task 7): disabled until a
    /// place passes `onDiscuss`, then it hands that place the decision.
    func testDiscussIsDisabledUntilWired() throws {
        let placeholder = try row(decision()).inspect().find(button: "Discuss")
        XCTAssertTrue(placeholder.isDisabled())

        var discussed: [Int64] = []
        var discussActions = SessionDecisionActions()
        discussActions.onDiscuss = { discussed.append($0.id) }
        let wired = row(decision(), actions: discussActions)
        let button = try wired.inspect().find(button: "Discuss")
        XCTAssertFalse(button.isDisabled())
        try button.tap()
        XCTAssertEqual(discussed, [1])
    }

    /// The Discuss chat's card is the row without Discuss.
    func testCompactRowHasNoDiscuss() throws {
        var actions = SessionDecisionActions()
        actions.onDiscuss = { _ in }
        let card = SessionDecisionRow(decision: decision(), showSession: false, showTarget: true, actions: actions,
                                      compact: true)
        XCTAssertThrowsError(try card.inspect().find(button: "Discuss"))
        XCTAssertNoThrow(try card.inspect().find(text: decision().decision))
    }

    func testFilterChipsAndLineCopy() throws {
        let rows = [decision(by: .agent), decision(by: .owner)]
        let list = SessionDecisionsListContent(
            scope: .session(7), rows: rows, counts: [.agent: 2, .owner: 1], filter: .constant(nil),
            sessionFilter: .constant(nil), actions: SessionDecisionActions()
        )
        for title in ["All 3", "With you 1", "Watchman 0", "Agent itself 2"] {
            XCTAssertNoThrow(try list.inspect().find(text: title), title)
        }
        XCTAssertEqual(SessionDecisionCopy.line(total: 3, agent: 2), "Decisions: 3 — agent 2")
        XCTAssertNoThrow(try SessionDecisionsLine(total: 3, agent: 2) {}.inspect().find(text: "Decisions: 3 — agent 2"))
        XCTAssertThrowsError(try SessionDecisionsLine(total: 0, agent: 0) {}.inspect().find(ViewType.Button.self),
                             "no line when the session decided nothing")
    }

    /// A failed first read shows its error, never "No decisions yet".
    func testFirstReadFailureShowsOnlyTheError() throws {
        let list = SessionDecisionsListContent(
            scope: .workbench(1), rows: [], counts: [:], loadError: "Could not read the decisions: disk I/O error",
            filter: .constant(nil), sessionFilter: .constant(nil), actions: SessionDecisionActions(), hasRead: false
        )
        XCTAssertNoThrow(try list.inspect().find(text: "Could not read the decisions: disk I/O error"))
        XCTAssertThrowsError(try list.inspect().find(text: "No decisions yet"))
    }

    func testEmptyStateWhenNoDecisions() throws {
        let list = SessionDecisionsListContent(
            scope: .workbench(1), rows: [], counts: [:], filter: .constant(nil),
            sessionFilter: .constant(nil), actions: SessionDecisionActions()
        )
        XCTAssertNoThrow(try list.inspect().find(text: "No decisions yet"))
        XCTAssertThrowsError(try list.inspect().find(text: "All 0"), "no chips over nothing")
    }
}
