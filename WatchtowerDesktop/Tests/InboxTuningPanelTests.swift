import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Inbox's Tune panel (Inbox redesign spec §4, mockup `final.html` §4):
/// the empty state's figures and starters, the proposal cards a
/// conversation's `agent_actions` draw, Accept as the Inbox's own approve
/// (STRIP-03), the failure paths and the panel in the card pane's place.
/// Sample data only: acme, Colleague A.
@MainActor
final class InboxTuningPanelTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!
    private var chats: [InboxTuningChat] = []
    /// The decisions the Inbox's feed sent through the tower.
    private var decisions: [(AgentActionFeed.TowerDecision, Int64)] = []
    /// What the tower answers each decision: nil = it landed.
    private var towerAnswer: String?
    private var drafts: [SaveAutomationCardModel] = []

    /// 2026-10-08 00:00 UTC: the figures' "last 7 days" end here.
    private static let now = Date(timeIntervalSince1970: 1_791_417_600)

    override func setUp() async throws {
        try await super.setUp()
        ProviderCatalogFixture.seedShared()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        chats.forEach { $0.close() }
        chats = []
        ProviderCatalogFixture.seedShared()
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func chat(
        _ ai: ScriptedAIService = ScriptedAIService(),
        tools: @escaping @MainActor () -> Bool = { true }
    ) async throws -> InboxTuningChat {
        let pool = self.pool
        let center = EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
        let writes = ChatWrites.fake(pool)
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(
            dbPool: pool, writes: writes, folderID: 1)
        let chat = InboxTuningChat(folderID: 1, conversation: conversation, dbPool: pool, writes: writes,
                                   center: center, decideTools: tools) { Self.now }
        chats.append(chat)
        await chat.refreshCards()
        return chat
    }

    /// The Inbox's view model, its decisions answered by `towerAnswer`.
    private func inbox() -> ActionStripViewModel {
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        vm.actionFeed.towerDecide = { [weak self] decision, id in
            self?.decisions.append((decision, id))
            return self?.towerAnswer
        }
        return vm
    }

    private func panel(_ chat: InboxTuningChat, vm: ActionStripViewModel) -> InboxTuningPanel {
        InboxTuningPanel(chat: chat, vm: vm, onClose: {}, onOpenSaveDraft: { [weak self] in self?.drafts.append($0) })
    }

    private static let routeArgs = """
        {"automation_id":4,"folder_id":12,"reason":"Its cards belong with the release",\
        "expect_revision":7,"past_cards":6,"automation_name":"Release acme 2.0 — status",\
        "folder_title":"Release acme 2.0","folder_path":["Release acme 2.0"]}
        """

    private static let saveArgs = """
        {"name":"Morning brief","slug":"morning-brief","trigger_kind":"schedule",\
        "trigger_spec":{"schedule":"0 8 * * 1-5"},"permissions":[],"outputs":["inbox"],"path":"/tmp/acme/morning-brief.md",\
        "is_new":false,"recipe_text":"weekdays","previous_recipe_text":"daily"}
        """

    @discardableResult
    private func propose(
        _ chat: InboxTuningChat,
        tool: String = "propose_inbox_route",
        args: String = routeArgs,
        status: String = "pending",
        error: String = ""
    ) async throws -> Int64 {
        let conv = chat.conversationID
        let id = try await pool.write { db in
            try TestDatabase.insertAgentAction(
                db, tool: tool, argsJSON: args, reason: "Its cards belong with the release",
                surface: InboxTuningChatSurface.surface, conversationID: conv,
                contextType: InboxTuningChatSurface.contextType, contextID: "1", turnID: "turn-1",
                status: status, error: error)
        }
        await chat.refreshCards()
        return id
    }

    private func card(_ view: InboxTuningPanel, _ id: Int64) throws -> InspectableView<ViewType.View<InboxTuningProposalCard>> {
        try view.inspect().find(InboxTuningProposalCard.self) { (try? $0.actualView().card.id) == id }
    }

    // MARK: - Empty state

    func testEmptyStateFiguresAndStarters() async throws {
        try await pool.write { db in
            let brief = try TestDatabase.insertAutomation(db, slug: "morning-brief", name: "Morning brief")
            let mail = try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail roundup")
            let run = try TestDatabase.insertAutomationRun(db, automationID: brief)
            let mailRun = try TestDatabase.insertAutomationRun(db, automationID: mail)
            for day in 2...6 {
                _ = try TestDatabase.insertAutomationOutput(
                    db, automationID: brief, runID: run, createdAt: "2026-10-0\(day)T08:00:00Z",
                    readAt: day <= 3 ? "2026-10-0\(day)T09:00:00Z" : nil)
            }
            _ = try TestDatabase.insertAutomationOutput(
                db, automationID: mail, runID: mailRun, createdAt: "2026-10-05T09:00:00Z",
                readAt: "2026-10-05T10:00:00Z")
            // Older than the window: not counted.
            _ = try TestDatabase.insertAutomationOutput(db, automationID: mail, runID: mailRun,
                                                        createdAt: "2026-09-20T09:00:00Z")
        }
        let ai = ScriptedAIService()
        let chat = try await chat(ai)
        let figures = try XCTUnwrap(chat.figures)
        let expected = InboxTuningTexts.Figures(days: 7, cards: 6, opened: 3, neverOpened: 3, noisiest: "Morning brief")
        XCTAssertEqual(figures, expected)
        let line = "Last 7 days: 6 cards, 3 opened, 3 never opened; noisiest: Morning brief"
        XCTAssertEqual(InboxTuningTexts.figures(figures), line)

        let view = panel(chat, vm: inbox())
        XCTAssertNoThrow(try view.inspect().find(text: InboxTuningTexts.title))
        XCTAssertNoThrow(try view.inspect().find(text: line))
        let starters = InboxTuningTexts.starters(figures)
        XCTAssertEqual(starters.count, 4, "up to four, built from the figures")
        XCTAssertTrue(starters[0].title.contains("Morning brief"), "the noisiest automation first")
        for starter in starters {
            XCTAssertNoThrow(try view.inspect().find(text: starter.title))
        }
        try view.inspect().find(text: starters[0].title).find(ViewType.Button.self, relation: .parent).tap()
        await chat.engine.finished()
        let sent = await eventually { ai.calls.count == 1 }
        XCTAssertTrue(sent)
        XCTAssertEqual(ai.calls.first?.toolMode?.surface, "inbox_tuning", "the Tune surface's tools (AGENT-04)")
        XCTAssertEqual(ai.calls.first?.toolMode?.contextType, "inbox_tuning")
        XCTAssertEqual(ai.calls.first?.toolMode?.contextID, "1", "the folder open when the chat started")
    }

    func testStartersWithoutFiguresAndNoTools() async throws {
        XCTAssertEqual(InboxTuningTexts.starters(.init(days: 7, cards: 0, opened: 0, neverOpened: 0, noisiest: nil))
            .count, 2, "nothing written: only the general starters")
        let chat = try await chat { false }
        let view = panel(chat, vm: inbox())
        XCTAssertNil(ai(chat), "no tools: a draft-only turn")
        XCTAssertNoThrow(try view.inspect().find(TuningNoToolsCard.self))
        XCTAssertThrowsError(try view.inspect().find(text: InboxTuningTexts.starters(XCTUnwrap(chat.figures))[0].title))
    }

    /// The quiet tool lines of the Tune chat's own tools.
    func testQuietToolLines() {
        XCTAssertEqual(ChatToolCatalog.label(name: "inbox_overview", args: "{}"), "Read the Inbox")
        XCTAssertEqual(ChatToolCatalog.label(name: "inbox_presses", args: #"{"days":14}"#), "Read which cards you opened")
        XCTAssertEqual(ChatToolCatalog.label(name: "propose_inbox_route", args: "{}"), "Proposed: Move to a folder",
                       "ReactionToolCatalog names the write")
    }

    private func ai(_ chat: InboxTuningChat) -> ChatToolMode? {
        chat.engine.spec.toolAccess.toolMode(key: chat.engine.spec.key, turnID: "t")
    }

    // MARK: - Cards

    func testSaveAutomationProposalShowsAcceptEditDecline() async throws {
        let chat = try await chat()
        let vm = inbox()
        let id = try await propose(chat, tool: SaveAutomationCardModel.tool, args: Self.saveArgs)
        let view = panel(chat, vm: vm)
        let card = try card(view, id)
        XCTAssertNoThrow(try card.find(text: "Automation · Morning brief"))
        XCTAssertNoThrow(try card.find(text: "− daily"), "the edit's changed lines")
        XCTAssertNoThrow(try card.find(text: "+ weekdays"))
        XCTAssertNoThrow(try card.find(button: "Accept"))
        XCTAssertNoThrow(try card.find(button: "Edit…"))
        XCTAssertNoThrow(try card.find(button: "Decline"))

        // Edit… opens the automation editor on that draft; nothing is decided.
        try card.find(button: "Edit…").tap()
        XCTAssertEqual(drafts.map(\.recipeText), ["weekdays"])
        // Accept opens the review (STRIP-03: a save is read before it is approved), never approves inline.
        XCTAssertTrue(InboxTuningPanel.acceptOpensReview(SaveAutomationCardModel.tool))
        XCTAssertFalse(InboxTuningPanel.acceptOpensReview("propose_inbox_route"))
        let reviewing = InboxTuningPanel(chat: chat, vm: vm, onClose: {}, reviewing: [id])
        XCTAssertNoThrow(try reviewing.inspect().find(MacAgentActionCard.self), "the save card's own review")
        try card.find(button: "Decline").tap()
        let declined = await eventually { self.decisions.count == 1 }
        XCTAssertTrue(declined)
        XCTAssertEqual(decisions.first?.0, .reject)
        XCTAssertEqual(decisions.first?.1, id)
    }

    func testRouteProposalShowsPastCardsLine() async throws {
        let chat = try await chat()
        let id = try await propose(chat)
        let card = try card(panel(chat, vm: inbox()), id)
        XCTAssertNoThrow(try card.find(text: "Folder · Release acme 2.0"))
        XCTAssertNoThrow(try card.find(text: "Move “Release acme 2.0 — status” here, with its 6 past cards"))
        XCTAssertNoThrow(try card.find(button: "Accept"))
        XCTAssertNoThrow(try card.find(button: "Decline"))
        XCTAssertThrowsError(try card.find(button: "Edit…"))
        XCTAssertEqual(InboxTuningTexts.moveLine(automation: "A", pastCards: 1), "Move “A” here, with its 1 past card")
        XCTAssertEqual(InboxTuningTexts.moveLine(automation: "A", pastCards: 0), "Move “A” here; no past cards move")
    }

    func testAcceptSendsApproveOnly() async throws {
        let chat = try await chat()
        let vm = inbox()
        let id = try await propose(chat)
        try card(panel(chat, vm: vm), id).find(button: "Accept").tap()
        let sent = await eventually { !self.decisions.isEmpty && vm.actionFeed.inFlight.isEmpty }
        XCTAssertTrue(sent)
        XCTAssertEqual(decisions.count, 1, "one decision")
        XCTAssertEqual(decisions.first?.0, .approve(argsSHA256: AgentActionFeed.argsSHA256(Self.routeArgs), patch: nil),
                       "approve, pinned to the args the card drew")
        XCTAssertEqual(decisions.first?.1, id)
        XCTAssertTrue(drafts.isEmpty)
    }

    func testProposalAlsoListedInNeedsApproval() async throws {
        let chat = try await chat()
        let id = try await propose(chat)
        let waiting = try await pool.read { db in try AgentActionQueries.awaitingOwner(db, limit: 50) }
        XCTAssertTrue(waiting.contains { $0.id == id }, "the same row waits in Needs approval")
        XCTAssertEqual(chat.actions.map(\.id), [id])
    }

    // MARK: - Failure paths

    /// The send fails before the turn starts: the composer says why and the owner's text comes back.
    func testSendFailureKeepsTheTextAndShowsTheError() async throws {
        struct Down: LocalizedError { var errorDescription: String? { "the chat engine is not running" } }
        let ai = ScriptedAIService()
        ai.persistStartError = Down()
        let chat = try await chat(ai)
        chat.engine.draft = "Make the brief quieter"
        XCTAssertTrue(chat.engine.sendDraft())
        await chat.engine.finished()
        XCTAssertEqual(chat.engine.draft, "Make the brief quieter")
        let status = try XCTUnwrap(EmbeddedChatComposer.status(of: chat.engine))
        guard case let .error(text) = status else { return XCTFail("an error status, got \(status)") }
        XCTAssertTrue(text.contains("the chat engine is not running"))
        XCTAssertNoThrow(try panel(chat, vm: inbox()).inspect().find(EmbeddedChatComposer.self))
    }

    /// The chat could not be opened at all: the host says why and offers Retry.
    func testHostShowsOpenFailureWithRetry() throws {
        let close: () -> Void = {}
        let host = InboxTuningPanelHost(folderID: 1, makeChat: { _ in nil }, vm: inbox(), onClose: close)
        XCTAssertEqual(InboxTuningPanelHost.failure(InboxTuningError()), InboxTuningTexts.openFailed("down"))
        XCTAssertNoThrow(try host.inspect().find(ViewType.ProgressView.self), "loading until the chat is made")
    }

    private struct InboxTuningError: LocalizedError { var errorDescription: String? { "down" } }

    func testAcceptFailureShowsOnTheCard() async throws {
        let chat = try await chat()
        let vm = inbox()
        let id = try await propose(chat)
        towerAnswer = "The folders changed since this was proposed."
        try card(panel(chat, vm: vm), id).find(button: "Accept").tap()
        let failed = await eventually { vm.actionFeed.rowErrors[id] != nil }
        XCTAssertTrue(failed)
        let card = try card(panel(chat, vm: vm), id)
        XCTAssertNoThrow(try card.find(text: "The folders changed since this was proposed."))
        XCTAssertNoThrow(try card.find(button: "Accept"), "still pending: Accept again")
    }

    /// A failed route (a stale revision) waits until dismissed; there is no Retry (NoRetry).
    func testFailedRouteIsDismissibleWithoutRetry() async throws {
        let chat = try await chat()
        let id = try await propose(chat, status: "failed", error: "The Inbox folders changed. Check them again.")
        let card = try card(panel(chat, vm: inbox()), id)
        XCTAssertNoThrow(try card.find(text: "The Inbox folders changed. Check them again."))
        XCTAssertThrowsError(try card.find(button: "Retry"))
        try card.find(button: "Dismiss").tap()
        let sent = await eventually { self.decisions.count == 1 }
        XCTAssertTrue(sent)
        XCTAssertEqual(decisions.first?.0, .dismiss)
    }

    /// The row is deleted before the owner clicks: the card says it is gone, with no buttons.
    func testGoneProposal() async throws {
        let chat = try await chat()
        let id = try await propose(chat)
        try await pool.write { db in try db.execute(sql: "DELETE FROM agent_actions WHERE id = ?", arguments: [id]) }
        await chat.refreshCards()
        XCTAssertEqual(chat.gone.map(\.id), [id])
        let card = try card(panel(chat, vm: inbox()), id)
        XCTAssertNoThrow(try card.find(text: InboxTuningTexts.gone))
        XCTAssertThrowsError(try card.find(button: "Accept"))
    }

    /// Writers of a proposal's status: this panel, the Inbox card, the phone and `watchtower actions`.
    /// The first decision wins: a row decided elsewhere draws its outcome with no buttons, and a
    /// later Accept that still raced it shows the tower's refusal on the card.
    func testDecidedElsewhereFirstDecisionWins() async throws {
        let chat = try await chat()
        let vm = inbox()
        let id = try await propose(chat)
        let stale = panel(chat, vm: vm)
        // The phone rejects it first.
        try await pool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = 'rejected', decided_at = '2026-10-07T10:00:00Z' WHERE id = ?",
                           arguments: [id])
        }
        towerAnswer = "This card changed — check it again."
        try card(stale, id).find(button: "Accept").tap()
        let refused = await eventually { vm.actionFeed.rowErrors[id] != nil }
        XCTAssertTrue(refused)
        await chat.refreshCards()
        let card = try card(panel(chat, vm: vm), id)
        XCTAssertNoThrow(try card.find(text: InboxTuningTexts.declined))
        XCTAssertThrowsError(try card.find(button: "Accept"))

        // Applied on the Mac's Inbox card first: the panel shows the move.
        let other = try await propose(chat)
        try await pool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = 'applied' WHERE id = ?", arguments: [other])
        }
        await chat.refreshCards()
        XCTAssertNoThrow(try self.card(panel(chat, vm: vm), other)
            .find(text: InboxTuningTexts.moved(automation: "Release acme 2.0 — status", folder: "Release acme 2.0")))
    }

    // MARK: - Layout

    func testTunePanelReplacesTheCardPane() throws {
        let vm = inbox()
        let make: InboxTuningPanelHost.MakeChat = { _ in nil }
        let closed = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, makeTuneChat: make)
        XCTAssertNoThrow(try closed.inspect().find(viewWithAccessibilityIdentifier: "inbox.cardPane"))
        XCTAssertThrowsError(try closed.inspect().find(InboxTuningPanelHost.self))
        XCTAssertNoThrow(try closed.inspect().find(viewWithAccessibilityLabel: "Tune"), "the header's Tune icon")

        let open = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, makeTuneChat: make, tuneOpen: true)
        XCTAssertNoThrow(try open.inspect().find(InboxTuningPanelHost.self))
        XCTAssertThrowsError(try open.inspect().find(viewWithAccessibilityIdentifier: "inbox.cardPane"),
                             "Tune takes the card pane's place")

        let none = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, tuneOpen: true)
        XCTAssertNoThrow(try none.inspect().find(viewWithAccessibilityIdentifier: "inbox.cardPane"),
                         "no chat to make (tests, shots): no Tune")
        XCTAssertThrowsError(try none.inspect().find(viewWithAccessibilityLabel: "Tune"))
    }
}
