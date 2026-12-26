import XCTest
import SwiftUI
import GRDB
import ViewInspector
@testable import ChatUI
import ChatWire
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class TargetChatViewTests: XCTestCase {
    func testActionCardViewDescribesAction() throws {
        let action = ProposedAction(type: .updateStatus, reason: "all merged", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        // Card description is the single source of truth for the card body.
        XCTAssertTrue(card.action.cardDescription.contains("done"))
        XCTAssertTrue(card.action.cardDescription.contains("all merged"))
        // View constructs without crashing.
        _ = TargetActionCardView(card: card, currentTargetID: 1, onApprove: { _ in }, onReject: {})
    }

    /// An action addressing another task in the tree surfaces that address on
    /// the card; an un-addressed action (and link_target's endpoint id) do not.
    func testActionCardViewFlagsAddressedTarget() throws {
        let addressed = ProposedAction(type: .addSubItem, reason: "fill", text: "x", targetId: 41)
        let own = ProposedAction(type: .addSubItem, reason: "fill", text: "x")
        let link = ProposedAction(type: .linkTarget, reason: "dep", targetId: 41, relation: "blocks")

        func makeView(_ a: ProposedAction) -> TargetActionCardView {
            TargetActionCardView(card: TargetActionCard(messageID: UUID(), action: a, state: .pending),
                                 currentTargetID: 39, onApprove: { _ in }, onReject: {})
        }
        XCTAssertEqual(makeView(addressed).addressedTargetID, 41)
        XCTAssertNil(makeView(own).addressedTargetID)
        XCTAssertNil(makeView(link).addressedTargetID)
        // Addressing the chat's own task explicitly is not "another task".
        let selfAddressed = ProposedAction(type: .addSubItem, reason: "fill", text: "x", targetId: 39)
        XCTAssertNil(makeView(selfAddressed).addressedTargetID)
    }

    /// The section is now the tab bar plus the active tab's pane; both must
    /// construct from a real container.
    func testChatSectionConstructsFromAnAssistantContainer() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let id = try await manager.dbPool.write { db in
            try TargetQueries.create(db, text: "ship feature", intent: "x",
                                     periodStart: "2026-06-01", periodEnd: "2026-06-30")
        }
        let fetchByIDResult = try await manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
        let target = try XCTUnwrap(fetchByIDResult)
        let targets = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let assistant = TargetAssistantViewModel(
            target: target, viewModel: targets, dbManager: manager
        ) { conversationID in
            TargetChatViewModel(target: target, viewModel: targets, dbManager: manager,
                                conversationID: conversationID,
                                aiService: MockClaudeService())
        }

        let ready = await assistant.readyChat()
        XCTAssertEqual(assistant.conversations.count, 1)
        _ = TargetChatSection(assistant: assistant)
        _ = TargetChatPane(chatVM: try XCTUnwrap(ready))
    }

    // MARK: - Proposals under a reply

    private func chatWithReply(cards count: Int) throws -> (TargetChatViewModel, ChatThreadItem, () -> Void) {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: "ship feature", intent: "x",
                                     periodStart: "2026-06-01", periodEnd: "2026-06-30")
        }
        let target = try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
        let conv = try manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(id)).id
        }
        let replyID = try manager.dbPool.write { db in
            try ChatMessageQueries.insert(db, conversationID: conv, role: "assistant", text: "(proposed)", turnID: "t1")
        }
        let chat = TargetChatViewModel(target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                       dbManager: manager, conversationID: conv, aiService: MockClaudeService())
        chat.actionCards = (0..<count).map { index in
            TargetActionCard(messageID: UUID(chatRowID: replyID),
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "step \(index)"),
                             state: .pending)
        }
        let item = try XCTUnwrap(chat.engine.messages.first { $0.id == replyID })
        return (chat, item, {
            chat.stop()
            TestDatabase.cleanup(path: path)
        })
    }

    func testTwoPendingCardsUnderAReplyOfferApproveAll() async throws {
        let (chat, item, cleanup) = try chatWithReply(cards: 2)
        defer { cleanup() }
        let view = TargetChatProposals(chatVM: chat, item: item)
        XCTAssertNoThrow(try view.inspect().find(text: "2 proposals"))
        try view.inspect().find(ViewType.Button.self) { try $0.accessibilityIdentifier() == "chat.approveAll" }.tap()
        let applied = await eventually { chat.pendingActionCount == 0 }
        XCTAssertTrue(applied, "Approve all applied the reply's batch")
    }

    func testABigBatchCollapsesIntoOneBlock() throws {
        let (chat, item, cleanup) = try chatWithReply(cards: 5)
        defer { cleanup() }
        let view = TargetChatProposals(chatVM: chat, item: item)
        XCTAssertNoThrow(try view.inspect().find(text: "5 proposed changes"))
        XCTAssertNoThrow(try view.inspect().find(ViewType.Button.self) {
            try $0.accessibilityIdentifier() == "chat.batchReview"
        })
    }

    func testOneCardHasNoApproveAll() throws {
        let (chat, item, cleanup) = try chatWithReply(cards: 1)
        defer { cleanup() }
        XCTAssertThrowsError(try TargetChatProposals(chatVM: chat, item: item).inspect().find(ViewType.Button.self) {
            try $0.accessibilityIdentifier() == "chat.approveAll"
        })
    }

    /// Registry proposals of a turn render under its reply only, never a
    /// second time under the owner's row of the same turn.
    func testRegistryProposalsRenderOnceUnderTheReply() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: "ship feature", intent: "x",
                                     periodStart: "2026-06-01", periodEnd: "2026-06-30")
        }
        let target = try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
        let conv = try manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(id)).id
        }
        try manager.dbPool.write { db in
            _ = try ChatMessageQueries.beginEmbeddedTurn(db, conversationID: conv, ownerText: "file it", turnID: "t9",
                                                         provider: nil, now: Date().timeIntervalSince1970)
        }
        try TestDatabase.insertAgentActionSync(manager.dbPool, conversationID: conv, turnID: "t9")
        let chat = TargetChatViewModel(target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                       dbManager: manager, conversationID: conv, aiService: MockClaudeService())
        defer { chat.stop() }
        chat.actionFeed.refresh()
        let owner = try XCTUnwrap(chat.engine.messages.first { $0.message.isUser })
        let reply = try XCTUnwrap(chat.engine.messages.first { $0.message.isAssistant })
        XCTAssertEqual(try TargetChatProposals(chatVM: chat, item: owner).inspect().findAll(MacAgentActionCard.self).count, 0)
        XCTAssertEqual(try TargetChatProposals(chatVM: chat, item: reply).inspect().findAll(MacAgentActionCard.self).count, 1)
    }

    /// The target block of `AgentToolsContract` tells the model the owner can edit a Slack message on its card, so the
    /// target chat's cards — a turn's and an interrupted turn's alike — approve with the owner's edits: the shared card
    /// draws the message editor and the workspace picker, and **Approve & send** carries the edited text and the picked
    /// workspace in one `--patch`. **Approve all** leaves the Slack send to that button, so a turn whose other card is
    /// the only bulk-approvable one draws no Approve all.
    func testTargetChatCardsApproveWithTheOwnersEdits() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let (target, conv) = try Self.targetWithSlackProposal(manager)
        // An envelope error ends the approve on an observable row error.
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":false,"error":"stop here"}"#.utf8))
        let chat = TargetChatViewModel(target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                       dbManager: manager, conversationID: conv, aiService: MockClaudeService(),
                                       cliRunner: runner)
        defer { chat.stop() }
        chat.actionFeed.refresh()
        let reply = try XCTUnwrap(chat.engine.messages.first { $0.message.isAssistant })
        let proposals = try TargetChatProposals(chatVM: chat, item: reply).inspect()
        XCTAssertThrowsError(try proposals.find(button: "Approve all"), "the Slack send is not bulk-approved")
        let action = try XCTUnwrap(chat.actionFeed.rows.first { $0.tool == SlackSendProposal.tool })
        let found = try proposals.find(MacAgentActionCard.self) { (try? $0.actualView().action.id) == action.id }
        XCTAssertNoThrow(try found.find(viewWithAccessibilityIdentifier: "agentAction.slackText"), "the message editor")
        XCTAssertNoThrow(try found.find(ViewType.Picker.self), "the Send from workspace picker")
        let card = try found.actualView()
        XCTAssertTrue(MacAgentActionCard.targetChat(action, feed: chat.actionFeed).services.approveEdited,
                      "an interrupted turn's card is built the same way")

        // The shared card as the owner leaves it: the text edited and the second workspace picked (the editor writes
        // these drafts; ViewInspector cannot drive its @State).
        let edited = ChatUI.AgentActionCard(
            action: action, services: card.services, fallbackTitle: nil,
            drafts: .init(key: ChatUI.AgentActionCard.draftKey(action), slack: "Shipped today", pick: 1)
        )
        try edited.inspect().find(button: "Approve & send").tap()
        await untilObserved { chat.actionFeed.rowErrors[action.id] != nil }
        let call = try XCTUnwrap(runner.invocations.last)
        XCTAssertEqual(Array(call.prefix(3)), ["actions", "approve", String(action.id)])
        XCTAssertEqual(call.firstIndex(of: "--patch").map { call[$0 + 1] }, #"{"candidate":1,"text":"Shipped today"}"#)
    }

    /// A target, its chat and one reply turn carrying a pending `send_slack_message` proposal and a pending `create_target`. Sync, so the GRDB
    /// calls resolve to their sync overloads inside an async test.
    private static func targetWithSlackProposal(_ manager: DatabaseManager) throws -> (Target, Int64) {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: "ship feature", intent: "x",
                                     periodStart: "2026-06-01", periodEnd: "2026-06-30")
        }
        let target = try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
        let conv = try manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(id)).id
        }
        // The stored shape (docs/features/slack-send.md): #ops exists in two workspaces, so Normalize pinned
        // candidates and no target.
        let args = ##"{"text":"Shipped","reason":"r","candidates":["##
            + ##"{"account_id":1,"workspace":"Acme","channel_id":"C1","label":"#ops"},"##
            + ##"{"account_id":2,"workspace":"Beta","channel_id":"C2","label":"#ops"}]}"##
        try manager.dbPool.write { db in
            _ = try ChatMessageQueries.beginEmbeddedTurn(db, conversationID: conv, ownerText: "tell the team", turnID: "t9",
                                                         provider: nil, now: Date().timeIntervalSince1970)
            _ = try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true, argsJSON: args,
                                                   surface: "target", conversationID: conv, turnID: "t9")
            _ = try TestDatabase.insertAgentAction(db, surface: "target", conversationID: conv, turnID: "t9")
        }
        return (target, conv)
    }
}
