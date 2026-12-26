@testable import ChatUI
import ChatWire
import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The agent browser's chat cards on the Mac (#3215, mockup states 9 and 10): what they offer, the CLI call a press
/// makes, and the races with the phone, the agent's call and a second tap.
@MainActor
final class AgentActionCardBrowserTests: XCTestCase {
    private static let args = #"{"hosts":["app.example.com"],"instance_key":"chat:1","reason":"check the invoice export"}"#
    private static let applied = Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8)

    private func row(_ tool: String, status: String = "pending") -> AgentAction {
        AgentAction(id: 1, tool: tool, argsJSON: Self.args, reason: "check the invoice export", turnID: "t1", status: status)
    }

    private func services(
        _ feed: AgentActionFeed, openPanel: ((AgentAction) -> Void)? = nil
    ) -> ChatApprovalServices {
        .mac(feed: feed, reconnectSlack: { _ in .cancelled }, reconnectSlackWait: { _ in nil }, sessionHolds: { _ in false },
             openBrowserPanel: openPanel)
    }

    /// A started feed over one stored card, with a fake CLI.
    private func feed(
        _ tool: String, runner: FakeCLIRunner, file: StaticString = #filePath, line: UInt = #line
    ) async throws -> (feed: AgentActionFeed, pool: DatabasePool) {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db, tool: tool, argsJSON: Self.args, turnID: "t1") }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        addTeardownBlock { @MainActor in feed.stop() }
        feed.refresh()
        XCTAssertEqual(feed.rows.count, 1, file: file, line: line)
        return (feed, pool)
    }

    private func buttons(_ action: AgentAction, _ services: ChatApprovalServices) -> [AgentActionCard.BrowserButton] {
        AgentActionCard.browserButtons(for: action, proposal: BrowserCardProposal(action: action), services: services)
    }

    /// Waits for the press's own task to end: the fake saw the call, and the feed took the row out of flight, which it
    /// does in the same main-actor turn as the read back from disk. Both waits end on the event, never on a count of
    /// turns: a bounded yield loop ran out under a loaded runner and let the test read the rows before the press ended.
    private func settle(_ feed: AgentActionFeed, _ runner: FakeCLIRunner, calls: Int) async {
        await runner.untilInvocations(calls)
        await untilObserved { feed.inFlight.isEmpty }
    }

    func testGrantCardShowsHostsReasonAndFourOptions() async throws {
        let (feed, _) = try await feed("browser_grant", runner: FakeCLIRunner())
        let action = try XCTUnwrap(feed.rows.first)
        XCTAssertEqual(buttons(action, services(feed)),
                       [.allow(.savedLogins), .allow(.chromeCookies), .allow(.firefoxCookies), .allow(.noCookies), .reject])
        let proposal = try XCTUnwrap(BrowserCardProposal(action: action))
        XCTAssertEqual(proposal.hosts, ["app.example.com"])
        XCTAssertEqual(proposal.reason, "check the invoice export")
        XCTAssertEqual(BrowserCardProposal.headline(for: action), "Let the agent open these sites?")
    }

    func testSigninCardMacOffersPanel() async throws {
        let (feed, _) = try await feed("browser_signin", runner: FakeCLIRunner())
        let action = try XCTUnwrap(feed.rows.first)
        var opened: [Int64] = []
        let wired = services(feed) { opened.append($0.id) }
        XCTAssertEqual(buttons(action, wired), [.openPanel, .done, .reject])
        wired.openBrowserPanel?(action)
        XCTAssertEqual(opened, [1])
        XCTAssertEqual(buttons(action, services(feed)), [.done, .reject], "no panel wired: no dead button")
    }

    /// The press is one `actions approve`, pinned to the args shown, whose patch is the answer alone.
    func testGrantCardAnswerWritesAnswer() async throws {
        let runner = FakeCLIRunner(stdout: Self.applied)
        let (feed, _) = try await feed("browser_grant", runner: runner)
        let action = try XCTUnwrap(feed.rows.first)
        let answer = try XCTUnwrap(BrowserCardProposal(action: action)?.answer(.noCookies, sites: "example.net"))
        services(feed).decide(action, .answer(answer))
        await settle(feed, runner, calls: 1)
        XCTAssertEqual(runner.invocations, [[
            "actions", "approve", "1", "--args-sha256", AgentActionFeed.argsSHA256(Self.args), "--patch",
            #"{"answer":{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":"example.net"}]}}"#, "--json"
        ]])
    }

    func testSigninDoneAndCancel() async throws {
        let runner = FakeCLIRunner(stdout: Self.applied)
        let (feed, _) = try await feed("browser_signin", runner: runner)
        let action = try XCTUnwrap(feed.rows.first)
        services(feed).decide(action, .answer(.signinDone))
        await settle(feed, runner, calls: 1)
        services(feed).decide(action, .reject)
        await settle(feed, runner, calls: 2)
        XCTAssertEqual(runner.invocations.first?[6], #"{"answer":{"answers":[{"id":"signin","labels":["Done"],"other":""}]}}"#)
        XCTAssertEqual(runner.invocations.last, ["actions", "reject", "1", "--json"])
    }

    /// The standalone card (the Inbox pane, a target's chat) sends the same patch; one whose surface takes no patch
    /// offers Deny alone.
    func testStandaloneCardSendsThePatch() throws {
        var patches: [String] = []
        var card = MacAgentActionCard(action: row("browser_grant"), inFlight: false, onApprove: { XCTFail("bare approve") },
                                      onReject: {}, onRetry: {})
        XCTAssertEqual(buttons(card.action, card.services), [.reject])
        card.onApproveEdited = { patches.append($0) }
        XCTAssertEqual(buttons(card.action, card.services).count, 5)
        let answer = try XCTUnwrap(BrowserCardProposal(action: card.action)?.answer(.savedLogins, sites: nil))
        card.services.decide(card.action, .answer(answer))
        XCTAssertEqual(patches, [try XCTUnwrap(answer.patch)])
    }

    /// A second tap while the first is on its way sends nothing, whatever the button.
    func testSecondTapWhileTheFirstIsOnItsWay() async throws {
        let runner = FakeCLIRunner(stdout: Self.applied)
        let (feed, _) = try await feed("browser_grant", runner: runner)
        runner.onRun = { [weak feed, weak runner] _ in
            guard let feed, runner?.invocations.count == 1 else { return } // without the guard: no endless taps
            await feed.reject(1)
            await feed.approve(1, shownArgs: Self.args, patch: "{}")
        }
        await feed.approve(1, shownArgs: Self.args, patch: "{}")
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertTrue(feed.inFlight.isEmpty)
    }

    /// The phone answered first: the Mac's press is refused, and the card it reads back is settled, with no red line.
    func testAnsweredOnThePhoneFirst() async throws {
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":false,"applied_ok":false,"error":"action #1 is applied, not pending"}"#.utf8))
        let (feed, pool) = try await feed("browser_grant", runner: runner)
        let shown = try XCTUnwrap(feed.rows.first)
        // The observation's first read, taken before the phone's write, must land before the press: delivered after
        // the press read the row back, it would put the pending row back on the card.
        await untilObserved { feed.hasObserved }
        try await pool.write { db in try db.execute(sql: "UPDATE agent_actions SET status = 'applied' WHERE id = 1") }
        services(feed).decide(shown, .answer(try XCTUnwrap(BrowserCardProposal(action: shown)?.answer(.savedLogins, sites: nil))))
        await settle(feed, runner, calls: 1)
        let now = try XCTUnwrap(feed.rows.first)
        XCTAssertEqual(now.status, "applied")
        XCTAssertEqual(buttons(now, services(feed)), [])
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: now), "Allowed")
    }

    /// The agent's call ended and withdrew the card: after the next read it offers nothing, and it does not stay under
    /// the chat as a card that waits. A restart with a pending card draws it whole again.
    func testWithdrawnCardClosesAndAPendingOneSurvivesARestart() async throws {
        let (feed, pool) = try await feed("browser_grant", runner: FakeCLIRunner())
        feed.stop()
        feed.start(conversationID: 1)
        feed.refresh()
        XCTAssertEqual(buttons(try XCTUnwrap(feed.rows.first), services(feed)).count, 5)
        XCTAssertEqual(AgentActionFeed.unattached(rows: feed.rows, messageTurnIDs: []).count, 1)

        try await pool.write { db in
            try db.execute(sql: """
                UPDATE agent_actions SET status = 'failed', error = 'the agent no longer asks for this',
                dismissed_at = '2026-12-18T10:00:00Z' WHERE id = 1
                """)
        }
        feed.refresh()
        let closed = try XCTUnwrap(feed.rows.first)
        XCTAssertEqual(buttons(closed, services(feed)), [])
        XCTAssertEqual(MacAgentActionCard.rowButtons(for: closed, sessionHolds: false), [])
        XCTAssertTrue(AgentActionFeed.unattached(rows: feed.rows, messageTurnIDs: []).isEmpty)
    }

    /// Approve all and the Inbox row never approve one plainly: the row opens the card, which has the options.
    func testNoPlainApprove() async throws {
        let (feed, _) = try await feed("browser_grant", runner: FakeCLIRunner())
        XCTAssertTrue(feed.bulkApprovable(forTurn: "t1").isEmpty)
        for tool in ["browser_grant", "browser_signin"] {
            XCTAssertEqual(MacAgentActionCard.rowButtons(for: row(tool), sessionHolds: false), [.reject, .openCard])
        }
        XCTAssertEqual(InboxRowActionsContent.ActionButton.openCard.press, .edit, "it opens the native card")
        XCTAssertEqual(MacAgentActionCard.rowSummary(for: row("browser_grant")), "app.example.com · “check the invoice export”")
    }

    /// **Approve all** counts and approves the same rows with every kind of card in the turn: neither a browser card nor
    /// one approved word for word (an artifact edit) is among them.
    func testApproveAllCountsTheRowsItApproves() async throws {
        let (feed, pool) = try await feed("browser_grant", runner: FakeCLIRunner())
        let others = ["browser_signin", "artifact_edit", SlackSendProposal.tool, ChatAgentAction.builtinToolCallTool, "create_target"]
        try await pool.write { db in
            for tool in others { _ = try TestDatabase.insertAgentAction(db, tool: tool, argsJSON: "{}", turnID: "t1") }
        }
        feed.refresh()
        XCTAssertEqual(feed.rows.count, 6)
        XCTAssertEqual(feed.bulkApprovable(forTurn: "t1").map(\.tool), ["create_target"])
        XCTAssertNil(ApproveAllRow.turn(of: feed.rows), "one card is no bulk")

        try await pool.write { db in _ = try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", argsJSON: "{}", turnID: "t1") }
        feed.refresh()
        XCTAssertEqual(Set(feed.bulkApprovable(forTurn: "t1").map(\.tool)), ["create_target", "create_jira_issue"])
        XCTAssertEqual(ApproveAllRow.turn(of: feed.rows), "t1")
    }
}
