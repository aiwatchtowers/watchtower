import XCTest
import GRDB
import SwiftUI
import ChatUI
import ChatWire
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
    var dbPath: String!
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

    var pool: DatabasePool { dbManager.dbPool }

    /// Engines as the app's factory wires them: the remember hook is the
    /// production one (`EmbeddedChatEngineFactory.ownerMessageHandler`).
    func center(
        _ ai: ScriptedAIService, remember: RememberCenter? = nil, gate: EmbeddedStreamGate? = nil
    ) -> EmbeddedChatCenter {
        let pool = self.pool
        return EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, centerGate in
            let engine = makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate ?? centerGate)
            engine.onOwnerMessageStored = EmbeddedChatEngineFactory.ownerMessageHandler(
                spec: spec, remember: { remember }, knowledge: { nil })
            return engine
        }
    }

    func chat(
        _ ai: ScriptedAIService = ScriptedAIService(),
        center: EmbeddedChatCenter? = nil,
        feed: ActionStripViewModel? = nil,
        remember: RememberCenter? = nil,
        backstop: HandOpenedSleeps = HandOpenedSleeps(),
        gate: EmbeddedStreamGate? = nil,
        tools: @escaping @MainActor () -> Bool = { true }
    ) async throws -> InboxTuningChat {
        let writes = ChatWrites.fake(pool)
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(
            dbPool: pool, writes: writes, folderID: 1)
        let revision: (@MainActor () -> Int)? = feed.map { vm in { vm.feedRevision } }
        let chat = InboxTuningChat(folderID: 1, conversation: conversation, dbPool: pool, writes: writes,
                                   center: center ?? self.center(ai, remember: remember, gate: gate),
                                   decideTools: tools,
                                   feedRevision: revision, remember: remember,
                                   backstopWait: { await backstop.sleep() }, now: { Self.now })
        chats.append(chat)
        await chat.refreshCards()
        return chat
    }

    /// The Inbox's view model, its decisions answered by `towerAnswer`.
    func inbox() -> ActionStripViewModel {
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        vm.actionFeed.towerDecide = { [weak self] decision, id in
            self?.decisions.append((decision, id))
            return self?.towerAnswer
        }
        return vm
    }

    func panel(_ chat: InboxTuningChat, vm: ActionStripViewModel) -> InboxTuningPanel {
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
        "is_new":false,"recipe_text":"weekdays","previous_recipe_text":"daily","existing_content_hash":"c-daily"}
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
        XCTAssertNoThrow(try view.inspect().find(InboxTuningNoToolsCard.self))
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
        chat.engine.spec.toolAccess.toolMode(key: chat.engine.spec.key, turnID: "t", provider: "claude")
    }

    // MARK: - Cards

    /// A pending save offers Open Draft and Decline, as the Inbox's save pane
    /// and the phone do (STRIP-01/03): never Accept, never an inline Approve.
    func testSaveAutomationProposalShowsOpenDraftAndDecline() async throws {
        let chat = try await chat()
        let vm = inbox()
        let id = try await propose(chat, tool: SaveAutomationCardModel.tool, args: Self.saveArgs)
        let view = panel(chat, vm: vm)
        let card = try card(view, id)
        XCTAssertNoThrow(try card.find(text: "Automation · Morning brief"))
        XCTAssertNoThrow(try card.find(text: "− daily"), "the edit's changed lines")
        XCTAssertNoThrow(try card.find(text: "+ weekdays"))
        XCTAssertNoThrow(try card.find(button: "Open Draft"))
        XCTAssertNoThrow(try card.find(button: "Decline"))
        XCTAssertThrowsError(try card.find(button: "Accept"))
        XCTAssertThrowsError(try card.find(button: "Edit…"))
        XCTAssertThrowsError(try view.inspect().find(MacAgentActionCard.self), "no inline card with Approve")
        try card.find(button: "Decline").tap()
        let declined = await eventually { self.decisions.count == 1 }
        XCTAssertTrue(declined)
        XCTAssertEqual(decisions.first?.0, .reject)
        XCTAssertEqual(decisions.first?.1, id)
    }

    /// Open Draft is the Inbox's Open Draft — the owner saves in the editor —
    /// and never a decision.
    func testSaveOpenDraftOpensTheDraftAndDecidesNothing() async throws {
        let chat = try await chat()
        let id = try await propose(chat, tool: SaveAutomationCardModel.tool, args: Self.saveArgs)
        try card(panel(chat, vm: inbox()), id).find(button: "Open Draft").tap()
        XCTAssertEqual(drafts.map(\.recipeText), ["weekdays"], "the draft opened")
        XCTAssertEqual(drafts.first?.proposalLink,
                       SaveProposalLink(actionID: id, path: "/tmp/acme/morning-brief.md",
                                        existingContentHash: "c-daily", recipeText: "weekdays"),
                       "the draft carries the row and the hash the proposal pinned")
        await Task.yield()
        XCTAssertTrue(decisions.isEmpty, "no decision was sent")
    }

    /// A failed save may run again: Retry, the Inbox's retry; a failed route may not: Dismiss.
    func testFailedSaveOffersRetry() async throws {
        let chat = try await chat()
        let id = try await propose(chat, tool: SaveAutomationCardModel.tool, args: Self.saveArgs, status: "failed",
                                   error: "The recipe changed since the draft.")
        let card = try card(panel(chat, vm: inbox()), id)
        XCTAssertNoThrow(try card.find(text: "The recipe changed since the draft."))
        XCTAssertThrowsError(try card.find(button: "Dismiss"))
        try card.find(button: "Retry").tap()
        let sent = await eventually { self.decisions.count == 1 }
        XCTAssertTrue(sent)
        XCTAssertEqual(decisions.first?.0, .retry)
        XCTAssertEqual(decisions.first?.1, id)
    }

    // MARK: - Shared tools draw the shared card (spec 2026-12-03 §1)

    /// A proposal of a tool the Tune chat shares with the main chat draws the
    /// shared card — the one with the Slack workspace picker and the patched
    /// approve — never `InboxTuningProposalCard`'s summary with Accept.
    func testSlackSendProposalDrawsTheSharedCard() async throws {
        let chat = try await chat()
        let args = #"{"channel":"release","text":"Shipping today","reason":"r"}"#
        let id = try await propose(chat, tool: "send_slack_message", args: args)
        let view = panel(chat, vm: inbox())
        XCTAssertNoThrow(try view.inspect().find(MacAgentActionCard.self) { (try? $0.actualView().action.id) == id })
        XCTAssertThrowsError(try card(view, id), "no Tune card for a shared tool")
    }

    /// A Confluence edit draws the shared card with its word diff (and its
    /// reject-only rule for an unreadable preview), never the Tune card's
    /// title + base version with Accept.
    func testConfluenceEditProposalDrawsTheSharedCard() async throws {
        let chat = try await chat()
        let args = #"{"page_id":"1","base_version":3,"edits":[],"reason":"r"}"#
        let id = try await propose(chat, tool: "edit_confluence_page", args: args)
        let view = panel(chat, vm: inbox())
        XCTAssertNoThrow(try view.inspect().find(MacAgentActionCard.self) { (try? $0.actualView().action.id) == id })
        XCTAssertThrowsError(try card(view, id), "no Tune card for a shared tool")
    }

    /// The Inbox's hooks reach a shared tool's card in the panel, as they reach
    /// Needs approval's: Reconnect Slack (a send whose token lacks the grant)
    /// and the in-app Open of an applied row.
    func testSharedCardGetsReconnectAndOpen() async throws {
        let chat = try await chat()
        let id = try await propose(chat, tool: "send_slack_message", args: #"{"channel":"release","text":"Hi","reason":"r"}"#)
        let hooks = InboxTuningPanel.SharedCardHooks(
            onOpen: { _ in }, onReconnectSlack: { _ in .signedIn }, reconnectSlackWait: { _ in nil })
        let view = InboxTuningPanel(chat: chat, vm: inbox(), onClose: {}, sharedCardHooks: hooks)
        let found = try view.inspect().find(MacAgentActionCard.self) { (try? $0.actualView().action.id) == id }
        let shared = try found.actualView()
        XCTAssertNotNil(shared.onOpen)
        XCTAssertNotNil(shared.onReconnectSlack)
        XCTAssertNotNil(shared.reconnectSlackWait)
    }

    /// A chat's built-in call held in a Tune turn (#2595: the one-shot `ai query` is gated) draws the shared card with
    /// Allow always, which goes through the Inbox's feed as `inbox.act` approve with `always`.
    func testBuiltinCallDrawsSharedCard() async throws {
        let chat = try await chat()
        let args = #"{"tool":"Bash","input":{"command":"git log -5"},"cwd":"/work/acme","turn_id":"turn-1","#
            + #""always_key":"Bash\u0000git log","always_label":"Allow always “git log”","touches_credentials":false,"#
            + #""reason":"runs a command"}"#
        let id = try await propose(chat, tool: BuiltinCallProposal.tool, args: args)
        XCTAssertFalse(InboxTuningCard.drawsOwnCard(BuiltinCallProposal.tool))
        let vm = inbox()
        let view = panel(chat, vm: vm)
        let found = try view.inspect().find(MacAgentActionCard.self) { (try? $0.actualView().action.id) == id }
        XCTAssertThrowsError(try card(view, id), "no Tune card for a built-in call")
        let shared = try found.actualView()
        let always = try XCTUnwrap(shared.services.approveAlways, "the shared card offers Allow always")
        XCTAssertNotNil(shared.workbenchName, "a workbench-tool card names its workbench (#2595 carryover 6)")
        XCTAssertEqual(AgentActionCard.builtinButtons(for: shared.action,
                                                      proposal: BuiltinCallProposal(action: shared.action), canAlways: true),
                       [.deny, .allowAlways("Allow always “git log”"), .allow])
        always(shared.action)
        let sent = await eventually { !self.decisions.isEmpty && vm.actionFeed.inFlight.isEmpty }
        XCTAssertTrue(sent)
        XCTAssertEqual(decisions.first?.0, .approveAlways(argsSHA256: AgentActionFeed.argsSHA256(args)))
        XCTAssertEqual(decisions.first?.1, id)
    }

    /// The chat's own nine tools (Go `tools.InboxTuningOwnTools`) keep the Tune
    /// card; a route still draws it.
    func testOwnToolsKeepTheTuneCard() async throws {
        XCTAssertEqual(InboxTuningCard.ownTools, [
            "inbox_overview", "inbox_presses", "list_automations", "get_automation", "list_automation_runs",
            "list_inbox_folders", "draft_automation", "save_automation", "propose_inbox_route"
        ])
        XCTAssertFalse(InboxTuningCard.drawsOwnCard("create_target"))
        let chat = try await chat()
        let id = try await propose(chat)
        let view = panel(chat, vm: inbox())
        XCTAssertNoThrow(try card(view, id))
        XCTAssertThrowsError(try view.inspect().find(MacAgentActionCard.self))
    }

    func testRouteProposalShowsPastCardsLine() async throws {
        let chat = try await chat()
        let id = try await propose(chat)
        let card = try card(panel(chat, vm: inbox()), id)
        XCTAssertNoThrow(try card.find(text: "Folder · “Release acme 2.0”"), "each title quoted, as the shared card")
        XCTAssertNoThrow(try card.find(text: "Move “Release acme 2.0 — status” here, with its 6 past cards"))
        XCTAssertNoThrow(try card.find(button: "Accept"))
        XCTAssertNoThrow(try card.find(button: "Decline"))
        XCTAssertThrowsError(try card.find(button: "Edit…"))
        XCTAssertEqual(InboxTuningTexts.moved(automation: "A", path: ["Work", "Release / 2"]),
                       "Moved “A” to “Work” / “Release / 2”", "a title holding \" / \" stays one")
    }

    /// No open past cards when proposed: the card says so as the snapshot it
    /// is (not recounted on apply), the path still quoted.
    func testRouteWithoutPastCardsSaysNoneMove() async throws {
        let chat = try await chat()
        let none = Self.routeArgs.replacingOccurrences(of: #""past_cards":6"#, with: #""past_cards":0"#)
        let id = try await propose(chat, args: none)
        let card = try card(panel(chat, vm: inbox()), id)
        XCTAssertNoThrow(try card.find(text: "Folder · “Release acme 2.0”"))
        XCTAssertNoThrow(try card.find(text: "Move “Release acme 2.0 — status” here (no open past cards when proposed)"))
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

    /// The chat could not be opened: a throw says why with Retry and Close, nil says the database is not
    /// ready, and Retry builds it again.
    func testLoaderOpenFailureNotReadyAndRetry() async throws {
        var calls = 0
        let loader = InboxTuningPanelLoader()
        await loader.load(folderID: 1) { _ in
            calls += 1
            throw InboxTuningError()
        }
        XCTAssertEqual(loader.error, InboxTuningTexts.openFailed("down"))
        XCTAssertNil(loader.chat)
        let host = InboxTuningPanelHost(folderID: 1, makeChat: { _ in nil }, vm: inbox(), onClose: {},
                                        loader: loader)
        XCTAssertNoThrow(try host.inspect().find(text: InboxTuningTexts.openFailed("down")))
        XCTAssertNoThrow(try host.inspect().find(button: "Close"))
        try host.inspect().find(button: InboxTuningTexts.retry).tap()
        XCTAssertEqual(loader.attempt, 1, "Retry asks the host's task to build it again")

        await loader.load(folderID: 1) { _ in
            calls += 1
            return nil
        }
        XCTAssertEqual(calls, 2, "built again")
        XCTAssertEqual(loader.error, InboxTuningTexts.notReady)

        let made = try await chat()
        await loader.load(folderID: 1) { _ in made }
        XCTAssertNil(loader.error)
        XCTAssertTrue(loader.chat === made)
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
        XCTAssertNoThrow(try card.find(text: ChatAgentAction.askAgainNote))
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
        XCTAssertThrowsError(try card.find(text: "This card changed — check it again."),
                             "a settled card drops the refusal: its outcome says what happened")

        // Applied on the Mac's Inbox card first: the panel shows the move.
        let other = try await propose(chat)
        try await pool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = 'applied' WHERE id = ?", arguments: [other])
        }
        await chat.refreshCards()
        XCTAssertNoThrow(try self.card(panel(chat, vm: vm), other)
            .find(text: InboxTuningTexts.moved(automation: "Release acme 2.0 — status", path: ["Release acme 2.0"])))
    }

    // MARK: - Freshness

    /// A decision made elsewhere reaches the card with the next Inbox feed,
    /// with no click here and no manual re-read.
    func testNewInboxFeedRereadsTheCards() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let id = try await propose(chat)
        try await pool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = 'rejected' WHERE id = ?", arguments: [id])
        }
        XCTAssertEqual(chat.actions.first?.status, "pending", "nothing read yet")
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        let followed = await eventually { chat.actions.first?.status == "rejected" }
        XCTAssertTrue(followed)
    }

    private func setStatus(_ id: Int64, _ status: String) async throws {
        try await pool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = ? WHERE id = ?", arguments: [status, id])
        }
    }

    /// A feed that lands while a read is in flight asks for one more read:
    /// the held read publishes what it read, then the second read publishes
    /// the newer state — each checked on the card itself.
    func testFeedDuringAnInFlightReadIsNotMissed() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let id = try await propose(chat)
        try await setStatus(id, "approved")
        var held: CheckedContinuation<Void, Never>?
        var calls = 0
        var seenBySecond: String?
        chat.readLanded = { [weak chat] in
            calls += 1
            if calls == 1 {
                await withCheckedContinuation { held = $0 }
            } else if calls == 2 {
                // Before the second read publishes: the first one's result is on the card.
                seenBySecond = chat?.actions.first?.status
            }
        }
        defer { chat.readLanded = nil }
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        let inFlight = await eventually { held != nil }
        XCTAssertTrue(inFlight, "the first read is held after it read 'approved'")
        let reading = try XCTUnwrap(chat.pendingRead)
        try await setStatus(id, "rejected")
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        let asked = await eventually { chat.rereadPending }
        XCTAssertTrue(asked, "the second feed asked for another read while the first ran")
        XCTAssertEqual(chat.actions.first?.status, "pending", "nothing landed yet")
        held?.resume()
        await reading.value
        XCTAssertEqual(seenBySecond, "approved", "the held read published")
        XCTAssertEqual(chat.actions.first?.status, "rejected", "then the second read did")
        XCTAssertNil(chat.pendingRead)
    }

    /// Feeds keep arriving during reads: an awaited ask still returns once a
    /// read that started after it has landed, while the loop goes on, and the
    /// cards follow every read.
    func testSteadyFeedsDoNotHoldAnAwaitedAsk() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let id = try await propose(chat)
        try await setStatus(id, "rejected")
        var first: CheckedContinuation<Void, Never>?
        var third: CheckedContinuation<Void, Never>?
        var calls = 0
        chat.readLanded = { [weak chat] in
            calls += 1
            switch calls {
            case 1:
                await withCheckedContinuation { first = $0 }
            case 2, 3:
                vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
                _ = await eventually { chat?.rereadPending == true }
                if calls == 3 { await withCheckedContinuation { third = $0 } }
            default:
                break
            }
        }
        defer { chat.readLanded = nil }
        let start = chat.readsDone
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        let heldFirst = await eventually { first != nil }
        XCTAssertTrue(heldFirst)
        let ask = Task { await chat.refreshCards() }
        let asked = await eventually { chat.rereadPending }
        XCTAssertTrue(asked)
        first?.resume()
        await ask.value
        // The third read cannot land before it is released: the ask returned
        // while the loop was still reading.
        XCTAssertEqual(chat.readsDone, start + 2, "the ask returned after the read past it, not when the loop went clean")
        XCTAssertEqual(chat.actions.first?.status, "rejected")
        let reading = try XCTUnwrap(chat.pendingRead, "the loop goes on reading")
        let heldThird = await eventually { third != nil }
        XCTAssertTrue(heldThird)
        third?.resume()
        await reading.value
        XCTAssertEqual(chat.readsDone, start + 4, "one more read per feed that came in during the last")
    }

    /// A read that fails while a newer one was asked for never shows its
    /// error: checked while the newer read is itself held, before it could
    /// clear one.
    func testOlderFailedReadLeavesNoErrorOverNewerCards() async throws {
        struct Locked: LocalizedError { var errorDescription: String? { "database is locked" } }
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let id = try await propose(chat)
        var firstHeld: CheckedContinuation<Void, Never>?
        var secondHeld: CheckedContinuation<Void, Never>?
        var calls = 0
        chat.readLanded = {
            calls += 1
            if calls == 1 {
                await withCheckedContinuation { firstHeld = $0 }
                throw Locked()
            } else if calls == 2 {
                await withCheckedContinuation { secondHeld = $0 }
            }
        }
        defer { chat.readLanded = nil }
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        let inFlight = await eventually { firstHeld != nil }
        XCTAssertTrue(inFlight)
        let reading = try XCTUnwrap(chat.pendingRead)
        try await setStatus(id, "rejected")
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        _ = await eventually { chat.rereadPending }
        firstHeld?.resume()
        let secondRunning = await eventually { secondHeld != nil }
        XCTAssertTrue(secondRunning)
        XCTAssertNil(chat.loadError, "the failed read was not the newest: no error shown")
        secondHeld?.resume()
        await reading.value
        XCTAssertNil(chat.loadError)
        XCTAssertEqual(chat.actions.first?.status, "rejected")

        // Alone, a failed read does say so.
        chat.readLanded = { throw Locked() }
        await chat.refreshCards()
        XCTAssertEqual(chat.loadError, InboxTuningTexts.cardsReadFailed("database is locked"))
    }

    /// An awaited ask whose read fails while a newer read is pending is not
    /// released by that failure (it published nothing): it returns only after
    /// the next read publishes its cards.
    func testASupersededFailedReadDoesNotReleaseTheAwaitedAsk() async throws {
        struct Locked: LocalizedError { var errorDescription: String? { "database is locked" } }
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let id = try await propose(chat)
        try await setStatus(id, "rejected")
        var firstHeld: CheckedContinuation<Void, Never>?
        var secondHeld: CheckedContinuation<Void, Never>?
        var calls = 0
        chat.readLanded = {
            calls += 1
            if calls == 1 {
                await withCheckedContinuation { firstHeld = $0 }
                throw Locked()
            } else if calls == 2 {
                await withCheckedContinuation { secondHeld = $0 }
            }
        }
        defer { chat.readLanded = nil }
        let start = chat.readsDone
        var returned = false
        let ask = Task {
            await chat.refreshCards()
            returned = true
        }
        let inFlight = await eventually { firstHeld != nil }
        XCTAssertTrue(inFlight, "the ask's read is held")
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
        let asked = await eventually { chat.rereadPending }
        XCTAssertTrue(asked, "a newer read is pending")
        firstHeld?.resume()
        let secondRunning = await eventually { secondHeld != nil }
        XCTAssertTrue(secondRunning)
        XCTAssertFalse(returned, "the failed, superseded read released nothing")
        XCTAssertEqual(chat.waitingAsks, 1, "the ask still waits (checked on the loop itself)")
        XCTAssertEqual(chat.readsDone, start, "no read published")
        XCTAssertNil(chat.loadError)
        XCTAssertEqual(chat.actions.first?.status, "pending", "no cards published yet")
        secondHeld?.resume()
        await ask.value
        XCTAssertTrue(returned)
        XCTAssertEqual(chat.actions.first?.status, "rejected", "returned with the second read's cards")
        XCTAssertNil(chat.loadError)
    }

    /// A read that lands after the shown conversation changed publishes
    /// nothing: the ask made before the switch waits for the read of the
    /// conversation now shown.
    func testAReadForASwitchedAwayConversationPublishesNothing() async throws {
        let chat = try await chat()
        let other = try await pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                VALUES ('Other', 'inbox_tuning', '1', 1, 1)
                """)
            return db.lastInsertedRowID
        }
        _ = try await propose(chat)
        var firstHeld: CheckedContinuation<Void, Never>?
        var secondHeld: CheckedContinuation<Void, Never>?
        var calls = 0
        chat.readLanded = {
            calls += 1
            if calls == 1 {
                await withCheckedContinuation { firstHeld = $0 }
            } else if calls == 2 {
                await withCheckedContinuation { secondHeld = $0 }
            }
        }
        defer { chat.readLanded = nil }
        let start = chat.readsDone
        let ask = Task { await chat.refreshCards() }
        let inFlight = await eventually { firstHeld != nil }
        XCTAssertTrue(inFlight)
        chat.switchTo(other)
        let asked = await eventually { chat.rereadPending }
        XCTAssertTrue(asked, "the switch asked for a read of the shown conversation")
        firstHeld?.resume()
        let secondRunning = await eventually { secondHeld != nil }
        XCTAssertTrue(secondRunning)
        XCTAssertEqual(chat.readsDone, start, "the old conversation's read published nothing")
        XCTAssertGreaterThanOrEqual(chat.waitingAsks, 1, "the ask made before the switch still waits")
        XCTAssertTrue(chat.actions.isEmpty, "the old conversation's cards were not put back")
        secondHeld?.resume()
        await ask.value
        XCTAssertEqual(chat.readsDone, start + 1)
        XCTAssertEqual(chat.conversationID, other)
        XCTAssertTrue(chat.actions.isEmpty, "the shown conversation has no proposals")
    }

    /// A database that keeps failing under a steady stream of feeds: after
    /// `maxDeferredFailures` failed reads in a row the error is published
    /// anyway, and the waiting ask is released.
    func testPersistentFailureIsPublishedAfterThreeDeferrals() async throws {
        struct Locked: LocalizedError { var errorDescription: String? { "database is locked" } }
        let vm = inbox()
        let chat = try await chat(feed: vm)
        var fourthHeld: CheckedContinuation<Void, Never>?
        var calls = 0
        var beforeThird: (error: String?, waiting: Int)?
        chat.readLanded = { [weak chat] in
            calls += 1
            if calls == 4 {
                await withCheckedContinuation { fourthHeld = $0 }
            } else {
                // A feed during every read: a newer read is always pending.
                vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
                _ = await eventually { chat?.rereadPending == true }
                // Two failures held back so far: nothing published, the ask waits.
                if calls == 3 { beforeThird = (chat?.loadError, chat?.waitingAsks ?? 0) }
            }
            throw Locked()
        }
        defer { chat.readLanded = nil }
        let start = chat.readsDone
        let ask = Task { await chat.refreshCards() }
        let fourth = await eventually { fourthHeld != nil }
        XCTAssertTrue(fourth)
        XCTAssertEqual(InboxTuningChat.maxDeferredFailures, 3)
        XCTAssertEqual(chat.loadError, InboxTuningTexts.cardsReadFailed("database is locked"),
                       "the third failure in a row was published")
        XCTAssertEqual(chat.readsDone, start + 1)
        XCTAssertEqual(chat.waitingAsks, 0, "the ask was released by it")
        XCTAssertNil(beforeThird?.error, "the first two failures were held back")
        XCTAssertGreaterThanOrEqual(beforeThird?.waiting ?? 0, 1, "the ask still waited before the third")
        let reading = try XCTUnwrap(chat.pendingRead)
        // Released before awaiting the ask: a regression fails here, never hangs.
        fourthHeld?.resume()
        await ask.value
        await reading.value
    }

    /// `close()` lets go of the test hook.
    func testCloseClearsTheReadHook() async throws {
        let chat = try await chat()
        chat.readLanded = {}
        chat.close()
        XCTAssertNil(chat.readLanded)
    }

    /// Two panels on one conversation share its engine: closing the one
    /// attached last leaves the other hearing the turns (the engine's one
    /// callback is the fan-out's, never the last panel's own).
    func testTwoPanelsOneClosedTheOtherStillRefreshes() async throws {
        let ai = ScriptedAIService()
        let center = center(ai)
        let first = try await chat(ai, center: center)
        let second = try await chat(ai, center: center)
        XCTAssertEqual(first.conversationID, second.conversationID)
        XCTAssertTrue(first.engine === second.engine)
        second.close()
        XCTAssertTrue(first.engine.send("Make the brief quieter"))
        await first.engine.finished()
        _ = await eventually { ai.calls.count == 1 }
        let turn = try XCTUnwrap(first.engine.messages.last { $0.message.isUser }?.message.turnID)
        let conv = first.conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertAgentAction(
                db, tool: "propose_inbox_route", argsJSON: Self.routeArgs, surface: InboxTuningChatSurface.surface,
                conversationID: conv, contextType: InboxTuningChatSurface.contextType, contextID: "1", turnID: turn)
        }
        ai.emit(.text("ok"), .turnComplete("ok"), .done, call: 0)
        ai.finish(call: 0)
        let refreshed = await eventually { first.actions.count == 1 }
        XCTAssertTrue(refreshed)
        XCTAssertTrue(second.actions.isEmpty, "the closed panel stays as it was")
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
